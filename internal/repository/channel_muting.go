package repository

import (
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ChannelMutingRepository provides data access for channel muting.
type ChannelMutingRepository interface {
	Create(m *model.ChannelMuting) error
	Delete(userID, channelID string) error
	// ListByUser returns the user's *active* (non-expired) channel mutes.
	// Timed mutes whose expiresAt has passed are excluded (#1603), matching
	// upstream which treats an expired mute as not muting.
	ListByUser(userID string) ([]*model.ChannelMuting, error)
	// Exists reports whether the user has an *active* (non-expired) mute on
	// the channel.
	Exists(userID, channelID string) (bool, error)
	// DeleteExpired physically removes channel mutes whose expiresAt has
	// passed. Read paths already exclude them; this is the active prune run
	// by the checkExpiredMutings cron (#1603).
	//
	// Returns the userId of every deleted row — **one entry per row**, so
	// duplicates appear when a single user had several mutes expire at once
	// and len() equals the old RowsAffected return. 所有者を返す理由は
	// MutingRepository.DeleteExpired と同じ (#2453)。
	DeleteExpired(now time.Time) ([]string, error)
}

type channelMutingRepository struct {
	db *gorm.DB
	rc *RelationCache
}

// NewChannelMutingRepository creates a new ChannelMutingRepository.
func NewChannelMutingRepository(db *gorm.DB) ChannelMutingRepository {
	return NewChannelMutingRepositoryWithRelationCache(db, nil)
}

// NewChannelMutingRepositoryWithRelationCache creates a
// ChannelMutingRepository whose writes invalidate rc (the user's
// RelationChannelMuting entry, #3607).
func NewChannelMutingRepositoryWithRelationCache(db *gorm.DB, rc *RelationCache) ChannelMutingRepository {
	return &channelMutingRepository{db: db, rc: rc}
}

func (r *channelMutingRepository) Create(m *model.ChannelMuting) error {
	// 期限切れの行が掃除の前に残っていると再びミュートされるので (#1603)、同じ組の
	// 行があれば期限だけを書き換え、無ければ足す。
	//
	// **ON CONFLICT に列を書かない。** (userId, channelId) の一意制約は Elythia が
	// 作った DB にだけあり (migration 000032)、TS 版から移した DB には無い。列を書いた
	// ON CONFLICT は、合う一意 index が無いと行の重複に関わらず 42P10 で落ちる。列を
	// 書かない DO NOTHING はどちらの DB でも通り、制約がある DB で同時に足されたときの
	// 違反も防ぐ。制約の無い DB では同時の 2 回で行が 2 つになりうるが、本家と同じで、
	// 読み取りは組で見て、解除は組の行をすべて消す。
	res := r.db.Model(&model.ChannelMuting{}).
		Where(`"userId" = ? AND "channelId" = ?`, m.UserID, m.ChannelID).
		Update("expiresAt", m.ExpiresAt)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		if err := r.db.Clauses(clause.OnConflict{DoNothing: true}).Create(m).Error; err != nil {
			return err
		}
	}
	r.rc.Invalidate(RelationChannelMuting, m.UserID)
	return nil
}

func (r *channelMutingRepository) Delete(userID, channelID string) error {
	if err := r.db.Where(`"userId" = ? AND "channelId" = ?`, userID, channelID).
		Delete(&model.ChannelMuting{}).Error; err != nil {
		return err
	}
	r.rc.Invalidate(RelationChannelMuting, userID)
	return nil
}

func (r *channelMutingRepository) ListByUser(userID string) ([]*model.ChannelMuting, error) {
	var mutes []*model.ChannelMuting
	if err := r.db.
		Where(`"userId" = ?`, userID).
		Where(`"expiresAt" IS NULL OR "expiresAt" > ?`, time.Now()).
		Find(&mutes).Error; err != nil {
		return nil, err
	}
	return mutes, nil
}

func (r *channelMutingRepository) Exists(userID, channelID string) (bool, error) {
	var count int64
	err := r.db.Model(&model.ChannelMuting{}).
		Where(`"userId" = ? AND "channelId" = ?`, userID, channelID).
		Where(`"expiresAt" IS NULL OR "expiresAt" > ?`, time.Now()).
		Count(&count).Error
	return count > 0, err
}

func (r *channelMutingRepository) DeleteExpired(now time.Time) ([]string, error) {
	// mutingRepository.DeleteExpired と同じく DELETE ... RETURNING で 1 文にする。
	var deleted []model.ChannelMuting
	res := r.db.
		Clauses(clause.Returning{Columns: []clause.Column{{Name: "userId"}}}).
		Where(`"expiresAt" IS NOT NULL AND "expiresAt" < ?`, now).
		Delete(&deleted)
	if res.Error != nil {
		return nil, res.Error
	}
	userIDs := make([]string, 0, len(deleted))
	for _, m := range deleted {
		userIDs = append(userIDs, m.UserID)
	}
	r.rc.Invalidate(RelationChannelMuting, userIDs...)
	return userIDs, nil
}

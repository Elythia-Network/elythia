package repository

import (
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/plugin/dbresolver"
)

// NoteDraftRepository handles note_draft persistence.
type NoteDraftRepository interface {
	Create(draft *model.NoteDraft) error
	FindByIDAndUser(id, userID string) (*model.NoteDraft, error)
	// FindByID returns the draft by primary key without ownership check.
	// Used by internal worker paths (= scheduled note processor) that act on
	// behalf of the draft owner stored in the row (#1040)。
	FindByID(id string) (*model.NoteDraft, error)
	// ListByUser lists a user's drafts with keyset pagination. Ordering follows
	// paginationOrder, so a sinceID-only page comes back oldest-first.
	// sinceID/untilID page on the draft id (aidx, time-ordered) mirroring
	// upstream makePaginationQuery; scheduled, when non-nil, filters on
	// isActuallyScheduled. mk-go は他 repo と同様 id-based keyset のみで、
	// upstream の sinceDate/untilDate (NoteDraft に createdAt 列が無い) は
	// 非対応 (#1538)。
	ListByUser(userID, sinceID, untilID string, scheduled *bool, limit int) ([]*model.NoteDraft, error)
	// Update writes every column of an existing draft. It returns ErrNotFound
	// when the draft is already gone.
	Update(draft *model.NoteDraft) error
	// Delete returns the number of rows affected so callers can detect
	// "no such draft" without a separate FindByIDAndUser pre-check (single
	// SQL round-trip + no TOCTOU race)。0 = 該当 draft なし、1 = 削除成功。
	Delete(id, userID string) (int64, error)
	// DeleteReportingScheduled is Delete that also reports whether the deleted
	// draft was flagged with isActuallyScheduled.
	DeleteReportingScheduled(id, userID string) (deleted, scheduled bool, err error)
	// Unschedule clears the schedule of a draft that is still scheduled at
	// scheduledAt and reports whether it did. The draft itself is kept.
	Unschedule(id string, scheduledAt time.Time) (bool, error)
	CountByUser(userID string) (int64, error)
	// CountScheduledByUser returns the number of drafts owned by userID that
	// are flagged with isActuallyScheduled=true. Used to enforce
	// scheduledNoteLimit role policy (#1040)。
	CountScheduledByUser(userID string) (int64, error)
}

type noteDraftRepository struct {
	db *gorm.DB
}

// NewNoteDraftRepository creates a new NoteDraftRepository.
func NewNoteDraftRepository(db *gorm.DB) NoteDraftRepository {
	return &noteDraftRepository{db: db}
}

func (r *noteDraftRepository) Create(draft *model.NoteDraft) error {
	return r.db.Create(draft).Error
}

func (r *noteDraftRepository) FindByIDAndUser(id, userID string) (*model.NoteDraft, error) {
	if !storable(id) || !storable(userID) {
		return nil, ErrNotFound
	}
	var d model.NoteDraft
	// レプリカから読まない。更新は読んだ行を全列書き戻すので、複製の遅れた行を読むと、
	// 直前の予約が消える。
	if err := r.db.Clauses(dbresolver.Write).Where(`"id" = ? AND "userId" = ?`, id, userID).First(&d).Error; err != nil {
		return nil, err
	}
	return &d, nil
}

func (r *noteDraftRepository) ListByUser(userID, sinceID, untilID string, scheduled *bool, limit int) ([]*model.NoteDraft, error) {
	if limit <= 0 {
		limit = 30
	}
	q := r.db.Where(`"userId" = ?`, userID)
	// id は note_draft.id (aidx) で keyset pagination する。note_favorite と
	// 同じ向き: untilId は < cursor (DESC で次ページ)、sinceId は > cursor。
	if untilID != "" {
		q = q.Where(`"id" < ?`, untilID)
	}
	if sinceID != "" {
		q = q.Where(`"id" > ?`, sinceID)
	}
	if scheduled != nil {
		q = q.Where(`"isActuallyScheduled" = ?`, *scheduled)
	}
	var drafts []*model.NoteDraft
	// upstream notes/drafts/list.ts は makePaginationQuery を使う (#2713)。
	if err := q.Order(paginationOrder(sinceID, untilID, `"id"`)).Limit(limit).Find(&drafts).Error; err != nil {
		return nil, err
	}
	return drafts, nil
}

func (r *noteDraftRepository) Update(draft *model.NoteDraft) error {
	// **db.Save を使わない。** gorm の Save は 0 行の UPDATE を INSERT に切り替えるので、
	// 公開か削除の済んだ下書きが戻り、もう一度公開されうる。
	tx := r.db.Model(&model.NoteDraft{}).
		Where(`"id" = ? AND "userId" = ?`, draft.ID, draft.UserID).
		Select("*").Omit("id", "userId", clause.Associations).Updates(draft)
	if tx.Error == nil && tx.RowsAffected == 0 {
		return ErrNotFound
	}
	return tx.Error
}

func (r *noteDraftRepository) Delete(id, userID string) (int64, error) {
	tx := r.db.Where(`"id" = ? AND "userId" = ?`, id, userID).Delete(&model.NoteDraft{})
	return tx.RowsAffected, tx.Error
}

func (r *noteDraftRepository) DeleteReportingScheduled(id, userID string) (deleted, scheduled bool, err error) {
	var rows []model.NoteDraft
	tx := r.db.Clauses(clause.Returning{Columns: []clause.Column{{Name: "isActuallyScheduled"}}}).
		Where(`"id" = ? AND "userId" = ?`, id, userID).Delete(&rows)
	if tx.Error != nil || len(rows) == 0 {
		return false, false, tx.Error
	}
	return true, rows[0].IsActuallyScheduled, nil
}

func (r *noteDraftRepository) Unschedule(id string, scheduledAt time.Time) (bool, error) {
	// 読んだ後に予約し直されていたら、新しい予約は外さない。
	tx := r.db.Model(&model.NoteDraft{}).
		Where(`"id" = ? AND "isActuallyScheduled" = true AND "scheduledAt" = ?`, id, scheduledAt).
		Updates(map[string]any{"isActuallyScheduled": false, "scheduledAt": nil})
	return tx.RowsAffected > 0, tx.Error
}

func (r *noteDraftRepository) CountByUser(userID string) (int64, error) {
	var count int64
	if err := r.db.Model(&model.NoteDraft{}).Where(`"userId" = ?`, userID).Count(&count).Error; err != nil {
		return 0, err
	}
	return count, nil
}

func (r *noteDraftRepository) FindByID(id string) (*model.NoteDraft, error) {
	if !storable(id) {
		return nil, ErrNotFound
	}
	var d model.NoteDraft
	// レプリカから読まない。予約投稿の job が、発火したときに予約の有無と時刻と本文を
	// 確かめるのに使う。複製の遅れた行を読むと、取り消した予約や変える前の時刻と本文で
	// 公開する。
	if err := r.db.Clauses(dbresolver.Write).Where(`"id" = ?`, id).First(&d).Error; err != nil {
		return nil, err
	}
	return &d, nil
}

func (r *noteDraftRepository) CountScheduledByUser(userID string) (int64, error) {
	var count int64
	if err := r.db.Model(&model.NoteDraft{}).
		Where(`"userId" = ? AND "isActuallyScheduled" = true`, userID).
		Count(&count).Error; err != nil {
		return 0, err
	}
	return count, nil
}

package repository

import (
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"gorm.io/gorm"
)

// FederationErrorFilter narrows FederationErrorRepository.List. Empty fields
// do not filter.
type FederationErrorFilter struct {
	Host string
	// ActorURIs matches rows whose actorUri is any of them (none: no filter).
	ActorURIs   []string
	LocalUserID string
	Direction   string
	Reason      string
	SinceID     string
	UntilID     string
	Limit       int
}

// FederationErrorSummary is what FederationErrorRepository.Summarize counts.
type FederationErrorSummary struct {
	// Rows is how many records match.
	Rows int64
	// Failures is the sum of their counts.
	Failures int64
}

// FederationErrorRepository stores the recorded federation failures (#4419).
type FederationErrorRepository interface {
	// InsertFederationErrors inserts the rows a flush window coalesced.
	InsertFederationErrors(rows []model.FederationError) error
	// List returns the rows matching f, newest first (oldest first when only
	// SinceID is given, as upstream's makePaginationQuery does).
	List(f FederationErrorFilter) ([]model.FederationError, error)
	// Summarize counts the rows matching f (its cursor and limit are ignored)
	// first seen at or after since.
	Summarize(f FederationErrorFilter, since time.Time) (FederationErrorSummary, error)
	// DeleteCreatedBefore deletes the rows first seen before t.
	DeleteCreatedBefore(t time.Time) (int64, error)
	// KeyIDsOfUser returns the keyIds of userID's known public keys
	// (user_publickey and user_publickey_extra).
	KeyIDsOfUser(userID string) ([]string, error)
}

type federationErrorRepository struct {
	db *gorm.DB
}

// NewFederationErrorRepository creates a FederationErrorRepository.
func NewFederationErrorRepository(db *gorm.DB) FederationErrorRepository {
	return &federationErrorRepository{db: db}
}

// federationErrorInsertBatch は1文で書く行数。1分の窓の上限(federrlog.MaxPendingOutgoing
// など)より小さくして、窓が満杯でも1文の引数が膨らみすぎないようにする。
const federationErrorInsertBatch = 100

func (r *federationErrorRepository) InsertFederationErrors(rows []model.FederationError) error {
	if len(rows) == 0 {
		return nil
	}
	return r.db.CreateInBatches(rows, federationErrorInsertBatch).Error
}

// filtered builds the query for f's filters (not its cursor). ok is false
// when f cannot match any row.
func (r *federationErrorRepository) filtered(f FederationErrorFilter) (q *gorm.DB, ok bool) {
	// 列に入らない値はどの行とも一致しない(storable)。投げると DB が落ちるので、
	// 引く前に空の結果にする。
	for _, v := range []string{f.Host, f.LocalUserID, f.Direction, f.Reason} {
		if !storable(v) {
			return nil, false
		}
	}
	// actor の候補は 1 つずつ落とす (storableIDs)。指定があって全部落ちたら、どの行とも
	// 一致しない (絞り込みを外して全件を返さない)。
	actors := storableIDs(f.ActorURIs)
	if len(f.ActorURIs) > 0 && len(actors) == 0 {
		return nil, false
	}
	q = r.db.Model(&model.FederationError{})
	if f.Host != "" {
		q = q.Where(`"host" = ?`, f.Host)
	}
	if len(actors) > 0 {
		q = q.Where(`"actorUri" IN ?`, actors)
	}
	if f.LocalUserID != "" {
		q = q.Where(`"localUserId" = ?`, f.LocalUserID)
	}
	if f.Direction != "" {
		q = q.Where(`"direction" = ?`, f.Direction)
	}
	if f.Reason != "" {
		q = q.Where(`"reason" = ?`, f.Reason)
	}
	return q, true
}

func (r *federationErrorRepository) List(f FederationErrorFilter) ([]model.FederationError, error) {
	var rows []model.FederationError
	q, ok := r.filtered(f)
	if !ok || !storable(f.SinceID) || !storable(f.UntilID) {
		return rows, nil
	}
	if f.SinceID != "" {
		q = q.Where(`"id" > ?`, f.SinceID)
	}
	if f.UntilID != "" {
		q = q.Where(`"id" < ?`, f.UntilID)
	}
	err := q.Order(paginationOrder(f.SinceID, f.UntilID, `"id"`)).Limit(f.Limit).Find(&rows).Error
	return rows, err
}

func (r *federationErrorRepository) Summarize(f FederationErrorFilter, since time.Time) (FederationErrorSummary, error) {
	var sum FederationErrorSummary
	q, ok := r.filtered(f)
	if !ok {
		return sum, nil
	}
	// 行は 1 つの絞り込みにつき高々 7 日分 (相手ごと・理由ごと・1 分ごとに 1 行) なので、
	// 索引で絞った後に数える。
	err := q.Where(`"createdAt" >= ?`, since).
		Select(`COUNT(*) AS "rows", COALESCE(SUM("count"), 0) AS "failures"`).
		Scan(&sum).Error
	return sum, err
}

func (r *federationErrorRepository) DeleteCreatedBefore(t time.Time) (int64, error) {
	res := r.db.Where(`"createdAt" < ?`, t).Delete(&model.FederationError{})
	return res.RowsAffected, res.Error
}

func (r *federationErrorRepository) KeyIDsOfUser(userID string) ([]string, error) {
	var ids []string
	if !storable(userID) {
		return ids, nil
	}
	err := r.db.Raw(`SELECT "keyId" FROM "user_publickey" WHERE "userId" = ?
UNION SELECT "keyId" FROM "user_publickey_extra" WHERE "userId" = ?`, userID, userID).Scan(&ids).Error
	return ids, err
}

package repository

import (
	"github.com/elythia-network/elythia/internal/model"
	"gorm.io/gorm"
)

// AntennaUnreadRepository tracks which antennas have notes their owner has not
// read.
type AntennaUnreadRepository interface {
	// MarkUnread records that the antennas of marks have unread notes, in one
	// statement (#4589). It does nothing for an antenna that is already unread,
	// or that no longer exists.
	MarkUnread(marks []*model.AntennaUnread) error
	// HasAnyByUser reports whether the user has any unread antenna.
	// Used by /api/i to populate hasUnreadAntenna.
	HasAnyByUser(userID string) (bool, error)
	// DeleteByAntennaUser clears the unread mark of the user's antenna. Used
	// when a user reads an antenna timeline.
	DeleteByAntennaUser(userID, antennaID string) error
}

type antennaUnreadRepository struct{ db *gorm.DB }

// NewAntennaUnreadRepository constructs a repository backed by db.
func NewAntennaUnreadRepository(db *gorm.DB) AntennaUnreadRepository {
	return &antennaUnreadRepository{db: db}
}

func (r *antennaUnreadRepository) MarkUnread(marks []*model.AntennaUnread) error {
	if len(marks) == 0 {
		return nil
	}
	ids := make([]string, len(marks))
	for i, m := range marks {
		ids[i] = m.AntennaID
	}
	// 印はアンテナごとに 1 行だけ持つ (#4583)。ノートごとに行を足すと、開かれない
	// アンテナの行が増え続ける。
	//
	// 先に引いて無ければ入れる形にしない。既読にする DELETE が確定する前に引くと、
	// 消える行を見て「既に未読」と判断し、後から届いたノートの未読が付かない。
	// ON CONFLICT は、その DELETE の確定を待ってから入れる。
	//
	// 値を並べずに、今あるアンテナの行から入れる。届いたノートを照合するアンテナの
	// 一覧はキャッシュなので、消えたアンテナが混ざりうる。並べると外部キー違反で
	// 文ごと失敗し、ほかのアンテナの未読も付かない。FOR KEY SHARE は、読んでから
	// 入れるまでに消されるのを防ぐ。id の順に入れるのは、同時に届いたノートが
	// 互いを待ち合わないため。
	//
	// 消している最中のアンテナは待たずに飛ばす (SKIP LOCKED)。リストや利用者と
	// 一緒に複数のアンテナを消す文は id の順に消すとは限らず、待つとデッドロック
	// する。KEY SHARE と衝突するのは行を消す文だけなので、設定の変更とは衝突しない。
	return r.db.Exec(`INSERT INTO "antenna_unread" ("antennaId", "userId")
		SELECT "id", "userId" FROM "antenna" WHERE "id" IN ? ORDER BY "id" FOR KEY SHARE SKIP LOCKED
		ON CONFLICT DO NOTHING`, ids).Error
}

func (r *antennaUnreadRepository) HasAnyByUser(userID string) (bool, error) {
	var exists bool
	err := r.db.Raw(
		`SELECT EXISTS(SELECT 1 FROM "antenna_unread" WHERE "userId" = ?)`,
		userID,
	).Scan(&exists).Error
	return exists, err
}

func (r *antennaUnreadRepository) DeleteByAntennaUser(userID, antennaID string) error {
	return r.db.Where(`"userId" = ? AND "antennaId" = ?`, userID, antennaID).
		Delete(&model.AntennaUnread{}).Error
}

// NoteUnreadRepository tracks per-user-per-note unread rows for specified /
// mentioned notes. 本家 Misskey の note_unread 相当。
type NoteUnreadRepository interface {
	// Upsert inserts a row, or updates isSpecified / isMentioned by OR-ing
	// with any existing flags (so a row can be a specified DM and a mention
	// at the same time). ID is only used on first insert.
	Upsert(m *model.NoteUnread) error
	// HasAnySpecified reports whether the user has any unread note_unread row
	// with isSpecified = true. Used by /api/i for hasUnreadSpecifiedNotes.
	HasAnySpecified(userID string) (bool, error)
	// HasAnyMentioned reports whether the user has any unread note_unread row
	// with isMentioned = true. Available for future hasUnreadMentions wiring.
	HasAnyMentioned(userID string) (bool, error)
	// DeleteByUserNote removes the row for (userID, noteID). Invoked when the
	// user explicitly reads the note.
	DeleteByUserNote(userID, noteID string) error
	// DeleteAllByUser removes every note_unread row owned by userID. Invoked
	// by notification MarkAllAsRead / Flush so the unread indicator resets
	// when the user reads everything.
	DeleteAllByUser(userID string) error
}

type noteUnreadRepository struct{ db *gorm.DB }

// NewNoteUnreadRepository constructs a NoteUnreadRepository backed by db.
func NewNoteUnreadRepository(db *gorm.DB) NoteUnreadRepository {
	return &noteUnreadRepository{db: db}
}

func (r *noteUnreadRepository) Upsert(m *model.NoteUnread) error {
	// (userId, noteId) unique 制約に対して ON CONFLICT DO UPDATE で flag を
	// OR 集約する。isSpecified / isMentioned はそれぞれ一度 true になった
	// ら永続的に true のまま。
	return r.db.Exec(
		`INSERT INTO "note_unread" ("id", "userId", "noteId", "noteUserId", "isSpecified", "isMentioned")
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT ("userId", "noteId") DO UPDATE SET
		     "isSpecified" = "note_unread"."isSpecified" OR EXCLUDED."isSpecified",
		     "isMentioned" = "note_unread"."isMentioned" OR EXCLUDED."isMentioned"`,
		m.ID, m.UserID, m.NoteID, m.NoteUserID, m.IsSpecified, m.IsMentioned,
	).Error
}

func (r *noteUnreadRepository) HasAnySpecified(userID string) (bool, error) {
	var exists bool
	err := r.db.Raw(
		`SELECT EXISTS(SELECT 1 FROM "note_unread" WHERE "userId" = ? AND "isSpecified" = true)`,
		userID,
	).Scan(&exists).Error
	return exists, err
}

func (r *noteUnreadRepository) HasAnyMentioned(userID string) (bool, error) {
	var exists bool
	err := r.db.Raw(
		`SELECT EXISTS(SELECT 1 FROM "note_unread" WHERE "userId" = ? AND "isMentioned" = true)`,
		userID,
	).Scan(&exists).Error
	return exists, err
}

func (r *noteUnreadRepository) DeleteByUserNote(userID, noteID string) error {
	return r.db.Where(`"userId" = ? AND "noteId" = ?`, userID, noteID).
		Delete(&model.NoteUnread{}).Error
}

func (r *noteUnreadRepository) DeleteAllByUser(userID string) error {
	// 1 本の DELETE として送る (#4273)。GORM の Delete は既定で書き込みを
	// トランザクションで包み、BEGIN・DELETE・COMMIT の 3 往復になる。文が 1 つ
	// なら、それ自体が原子的なので包む意味が無い。i/notifications の暗黙既読で
	// 毎回通るので、往復の数がそのまま効く。
	return r.db.Exec(`DELETE FROM "note_unread" WHERE "userId" = ?`, userID).Error
}

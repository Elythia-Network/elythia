package repository

import (
	"errors"
	"fmt"

	"github.com/elythia-network/elythia/internal/model"
	"gorm.io/gorm"
	"gorm.io/plugin/dbresolver"
)

// hashtagRecordAttempts caps how many times recordImpl re-creates a hashtag
// row that was deleted between its insert and its row lock.
const hashtagRecordAttempts = 3

// errHashtagRowVanished is returned when the hashtag row kept disappearing
// for hashtagRecordAttempts attempts.
var errHashtagRowVanished = errors.New("hashtag row deleted concurrently")

// hashtagRecordAfterEnsure, when set, runs between recordImpl's insert and its
// row lock with recordImpl's transaction. Tests use it to reproduce a
// concurrent delete.
var hashtagRecordAfterEnsure func(tx *gorm.DB, name string)

// HashtagRepository は `hashtag` テーブルへのアクセスを提供する (#680)。
//
// Misskey TS の HashtagService.updateHashtag 相当を mk-go に移植するための
// repository 層。RecordMention / RecordAttach は冪等で、同じ user を二度
// 渡してもカウンタは増えない (hashtag_user の主キーで dedup する、#4333)。
type HashtagRepository interface {
	// FindByName は name で 1 行引く。見つからなければ gorm.ErrRecordNotFound。
	FindByName(name string) (*model.Hashtag, error)

	// RecordMention はユーザー `userID` がハッシュタグ `name` を **言及した**
	// 事実を記録する。冪等: 同じ user を再度渡しても count は増えない。
	// `isLocal` は user.Host == nil で判定して呼び出し側が渡す (このメソッド
	// 自体は user 行を fetch しない)。
	//
	// row が存在しなければ INSERT して count=1 で初期化する (id は idGen で
	// 採番)。hashtag_user に (name, mentioned, user) が入ったときだけ count を
	// 1 増やす (主キーで重複防止、#4333)。
	RecordMention(id, name, userID string, isLocal bool) error

	// RecordAttach は user の profile に hashtag を attached した記録を残す。
	// semantics は RecordMention と同じだが対象列が attached* 系。
	RecordAttach(id, name, userID string, isLocal bool) error

	// RecordDetach は RecordAttach の逆。user `userID` が hashtag `name` を
	// profile から外した際に hashtag_user から除去し count を減算する。
	// 該当 user が list に居ない場合は no-op (冪等)。upstream の
	// updateHashtag(inc=false) 相当。
	RecordDetach(name, userID string, isLocal bool) error
}

type hashtagRepository struct {
	db *gorm.DB
}

// NewHashtagRepository creates a new HashtagRepository.
func NewHashtagRepository(db *gorm.DB) HashtagRepository {
	return &hashtagRepository{db: db}
}

func (r *hashtagRepository) FindByName(name string) (*model.Hashtag, error) {
	if !storable(name) {
		return nil, ErrNotFound
	}
	var h model.Hashtag
	if err := r.db.Where("name = ?", name).First(&h).Error; err != nil {
		return nil, err
	}
	return &h, nil
}

// hashtagUserKindMentioned / hashtagUserKindAttached are hashtag_user.kind
// values (#4333).
const (
	hashtagUserKindMentioned = 0
	hashtagUserKindAttached  = 1
)

// RecordMention は「行確保 → 一覧へ 1 行入れる → 入ったときだけ count++」で
// 冪等に記録する (#4333)。
//
// 段階 1: INSERT ON CONFLICT DO NOTHING で「同名 hashtag 行が必ず 1 つ存在する」
// 状態を作る。並行 2 リクエストがあっても name UNIQUE 前提で 1 行に収束する。
// 新規 INSERT 時は count=0 で挿入し、count は段階 2 だけが増やす。
//
// 段階 2: hashtag_user に INSERT ... ON CONFLICT DO NOTHING する。主キー
// (hashtagName, kind, userId) が重複を防ぐので、1 行入ったときだけ count を増やせば、
// 多重 RecordMention でも count は user 種類数だけ増える。
//
// 以前は hashtag の行の配列 (mentionedUserIds など) に append しており、利用者が N 人
// いるタグでは 1 回の書き込みが N に比例し、その間ずっと行を握っていた。
//
// `local` / `remote` 列は isLocal フラグで分岐。total 列は常に更新する。
func (r *hashtagRepository) RecordMention(id, name, userID string, isLocal bool) error {
	return r.recordImpl(id, name, userID, isLocal, hashtagUserKindMentioned,
		"mentionedUsersCount", "mentionedLocalUsersCount", "mentionedRemoteUsersCount")
}

func (r *hashtagRepository) RecordAttach(id, name, userID string, isLocal bool) error {
	return r.recordImpl(id, name, userID, isLocal, hashtagUserKindAttached,
		"attachedUsersCount", "attachedLocalUsersCount", "attachedRemoteUsersCount")
}

// RecordDetach removes userID from a hashtag's attached users and decrements
// the counts. It is the inverse of RecordAttach and is idempotent: if the user
// is not present (or the row does not exist), it is a no-op.
func (r *hashtagRepository) RecordDetach(name, userID string, isLocal bool) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		// 一覧から消せたときだけ減算する。居なければ 0 行で、多重 detach は冪等。
		// 減らす列は、記録したときの isLocal で決める (引数の isLocal と食い違っても
		// ローカルとリモートの数をずらさないため)。
		var locals []bool
		if err := tx.Raw(`DELETE FROM "hashtag_user" WHERE "hashtagName" = ? AND "kind" = ? AND "userId" = ? RETURNING "isLocal"`,
			name, hashtagUserKindAttached, userID).Scan(&locals).Error; err != nil || len(locals) == 0 {
			return err
		}
		subCountCol := "attachedRemoteUsersCount"
		if locals[0] {
			subCountCol = "attachedLocalUsersCount"
		}
		// column 名は固定 const のみで injection 安全。
		return tx.Exec(`UPDATE "hashtag" SET "attachedUsersCount" = "attachedUsersCount" - 1, "`+
			subCountCol+`" = "`+subCountCol+`" - 1 WHERE name = ?`, name).Error
	})
}

// recordImpl は RecordMention / RecordAttach 共通実装。kind と count の列名だけ差し替え。
func (r *hashtagRepository) recordImpl(
	id, name, userID string, isLocal bool, kind int,
	totalCountCol, localCountCol, remoteCountCol string,
) error {
	// 同じ人が同じタグを使い続けるのがほとんどなので、記録済みならトランザクションを
	// 開かない (#4585)。一覧の行があれば hashtag の行もある (外部キー)。レプリカは
	// 遅れて、外したばかりの行を返しうるので、主 DB で見る。
	var known []int
	if err := r.db.Clauses(dbresolver.Write).Raw(
		`SELECT 1 FROM "hashtag_user" WHERE "hashtagName" = ? AND "kind" = ? AND "userId" = ?`,
		name, kind, userID).Scan(&known).Error; err != nil {
		return err
	}
	if len(known) > 0 {
		return nil
	}
	return r.db.Transaction(func(tx *gorm.DB) error {
		// 段階 1 は、行を押さえられるまでやり直す。INSERT が既存の行に当たって
		// DO NOTHING で済んだ後、押さえるまでの間に別の処理 (backfill
		// hashtag-mentions の DELETE など) が行を消すと、段階 2 の外部キーの確認で
		// 落ちるため。止めたいのは行の削除だけなので FOR KEY SHARE で足りる (同じタグの
		// 記録どうしは段階 2 の count の UPDATE で commit まで順番になるが、その間の処理は
		// 1 行の INSERT と数の更新だけで、以前のように配列を丸ごと書き直さない)。
		locked := false
		for attempt := 0; attempt < hashtagRecordAttempts && !locked; attempt++ {
			if err := tx.Exec(
				`INSERT INTO "hashtag" (id, name) VALUES (?, ?) ON CONFLICT (name) DO NOTHING`,
				id, name,
			).Error; err != nil {
				return err
			}
			if hashtagRecordAfterEnsure != nil {
				hashtagRecordAfterEnsure(tx, name)
			}
			lock := tx.Exec(`SELECT 1 FROM "hashtag" WHERE name = ? FOR KEY SHARE`, name)
			if lock.Error != nil {
				return lock.Error
			}
			locked = lock.RowsAffected > 0
		}
		if !locked {
			return fmt.Errorf("hashtag %q: %w", name, errHashtagRowVanished)
		}
		// 段階 2: 一覧に 1 行入ったときだけ total / (local|remote) を増やす。
		ins := tx.Exec(`INSERT INTO "hashtag_user" ("hashtagName", "kind", "userId", "isLocal") VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`,
			name, kind, userID, isLocal)
		if ins.Error != nil || ins.RowsAffected == 0 {
			return ins.Error
		}
		subCountCol := remoteCountCol
		if isLocal {
			subCountCol = localCountCol
		}
		// column 名は固定 const のみなので injection 安全。
		return tx.Exec(`UPDATE "hashtag" SET "`+totalCountCol+`" = "`+totalCountCol+`" + 1, "`+
			subCountCol+`" = "`+subCountCol+`" + 1 WHERE name = ?`, name).Error
	})
}

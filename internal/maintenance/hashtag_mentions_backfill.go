package maintenance

import (
	"github.com/elythia-network/elythia/internal/model"
	"gorm.io/gorm"
)

// HashtagMentionsSeen records the (author, tag) pairs a backfill run has
// already handled. Passing the same value to every batch of one run makes a
// pair that appears in several batches count once.
type HashtagMentionsSeen map[[2]string]struct{}

// HashtagMentionsBackfillResult reports the outcome of one keyset batch.
type HashtagMentionsBackfillResult struct {
	Scanned int    // followers / specified notes with tags inspected this batch
	Removed int    // (tag, user) entries dropped from the mentioned users (would be, when dryRun)
	Deleted int    // hashtag rows deleted because no user was left (0 when dryRun)
	LastID  string // greatest note id seen; "" when no rows remained
}

// hashtagMentionCondition selects the hashtag_user row (alias hu, kind 0 =
// mentioned in a note) recording a user as mentioning a tag while the user
// has no public / home note carrying the tag. Its placeholders take
// hashtagMentionArgs.
//
// 利用者の一覧は #4333 で hashtag の行の配列から hashtag_user へ移った。
const hashtagMentionCondition = `hu."hashtagName" = ? AND hu."kind" = 0 AND hu."userId" = ?
  AND NOT EXISTS (
    SELECT 1 FROM "note" n
    WHERE n."userId" = ? AND cardinality(n."tags") > 0 AND n."tags" @> ARRAY[?]::varchar[] AND n."visibility" IN ('public', 'home')
  )`

// hashtagMentionArgs returns the values for hashtagMentionCondition.
func hashtagMentionArgs(user, tag string) []any { return []any{tag, user, user, tag} }

// BackfillHashtagMentionsBatch removes, from the hashtag table's mentioned
// users (hashtag_user) and counts, the users that were recorded only through followers /
// specified notes. It walks one keyset batch of such notes (id ASC, after
// fromID) and, for every (author, tag) pair, drops the author from the tag's
// mentioned users unless the author has a public or home note with the tag.
// A hashtag row left with no mentioned and no attached user is deleted.
//
// 以前は公開範囲を限ったノートのタグも hashtag テーブルに数えていた。本家と同じく
// public / home のノートだけを数える形に揃える。消すのは「公開範囲を限ったノートが
// あり、public / home のノートが無い」組だけにする。hashtag テーブルはノートを消しても
// 減らない (本家も同じ) ので、ノートから数え直すと、消したノートの分まで落ちてしまう。
// public / home のノートを消していて、公開範囲を限ったノートだけが残っている利用者は、
// 本家より少なく数える側に倒れる。
//
// 判定は一覧から消す DELETE の 1 文で行うが、READ COMMITTED では副問い合わせ (NOT EXISTS) は文の
// 開始時点のスナップショットで評価される。このため、文が始まる前に commit された
// public / home のノートがある組は消さないが、文の実行中に同じ利用者が public の
// ノートでタグを使うと、外れることがある (次にそのタグを public / home のノートで
// 使えば、また数えられる)。
//
// seen は実行全体で 1 つを渡す (nil ならこのバッチの中だけで持つ)。同じ組が複数の
// バッチに出ても、dryRun の数を重複させないため。dryRun は消す組を数えるだけで
// 書き込まない。冪等なので、途中で止めても LastID から再開できる。
func BackfillHashtagMentionsBatch(db *gorm.DB, fromID string, batchSize int, dryRun bool, seen HashtagMentionsSeen) (HashtagMentionsBackfillResult, error) {
	if batchSize <= 0 {
		batchSize = 1000
	}
	var notes []*model.Note
	if err := db.Model(&model.Note{}).
		Select("id", "userId", "tags").
		Where(`id > ? AND "visibility" IN ('followers', 'specified') AND cardinality(tags) > 0`, fromID).
		Order("id ASC").
		Limit(batchSize).
		Find(&notes).Error; err != nil {
		return HashtagMentionsBackfillResult{}, err
	}
	res := HashtagMentionsBackfillResult{}
	if seen == nil {
		seen = HashtagMentionsSeen{}
	}
	for _, n := range notes {
		res.Scanned++
		res.LastID = n.ID
		for _, tag := range n.Tags {
			key := [2]string{n.UserID, tag}
			if _, done := seen[key]; tag == "" || done {
				continue
			}
			seen[key] = struct{}{}
			p := struct{ user, tag string }{user: n.UserID, tag: tag}
			if dryRun {
				var count int64
				if err := db.Raw(`SELECT count(*) FROM "hashtag_user" hu WHERE `+hashtagMentionCondition, hashtagMentionArgs(p.user, p.tag)...).Scan(&count).Error; err != nil {
					return res, err
				}
				res.Removed += int(count)
				continue
			}
			removed, deleted, err := removeHashtagMention(db, p.user, p.tag)
			if err != nil {
				return res, err
			}
			res.Removed += removed
			res.Deleted += deleted
		}
	}
	return res, nil
}

// removeHashtagMention drops one (user, tag) mention when hashtagMentionCondition
// holds, decrements the tag's counts and deletes the tag's row when no user is
// left. It returns how many mentions it removed (0 or 1) and how many hashtag
// rows it deleted.
func removeHashtagMention(db *gorm.DB, user, tag string) (removed, deleted int, err error) {
	err = db.Transaction(func(tx *gorm.DB) error {
		// 先にタグの行を FOR UPDATE で押さえ、同じタグの記録 (FOR KEY SHARE を取る) と
		// 順番にする。押さえずに進むと、記録が一覧へ入れた行 (未 commit) が見えないまま
		// 数を減らし、行を消そうとして記録の KEY SHARE を待ち、記録は数の UPDATE で
		// こちらを待つので、デッドロックになる。押さえた後の文は、記録の commit の後の
		// スナップショットで評価されるので、記録が入れた利用者を見て行を消さない。
		if err := tx.Exec(`SELECT 1 FROM "hashtag" WHERE "name" = ? FOR UPDATE`, tag).Error; err != nil {
			return err
		}
		// 一覧から消せた行だけ数を減らす。isLocal でローカルとリモートのどちらの数に
		// 数えたかが分かる。
		var locals []bool
		if err := tx.Raw(`DELETE FROM "hashtag_user" hu WHERE `+hashtagMentionCondition+` RETURNING hu."isLocal"`,
			hashtagMentionArgs(user, tag)...).Scan(&locals).Error; err != nil {
			return err
		}
		if len(locals) == 0 {
			return nil
		}
		removed = len(locals)
		subCountCol := "mentionedRemoteUsersCount"
		if locals[0] {
			subCountCol = "mentionedLocalUsersCount"
		}
		// 数が一覧とずれている行 (以前の版の並行な記録など) で負にしないよう、0 で止める。
		// column 名は固定 const のみで injection 安全。
		if err := tx.Exec(`UPDATE "hashtag" SET "mentionedUsersCount" = GREATEST("mentionedUsersCount" - 1, 0), "`+
			subCountCol+`" = GREATEST("`+subCountCol+`" - 1, 0) WHERE "name" = ?`, tag).Error; err != nil {
			return err
		}
		// 誰も使っていない行は名前ごと消す。名前そのものが一覧と検索に出るため。
		del := tx.Exec(`DELETE FROM "hashtag" h WHERE h."name" = ? AND NOT EXISTS (SELECT 1 FROM "hashtag_user" hu WHERE hu."hashtagName" = h."name")`, tag)
		if del.Error != nil {
			return del.Error
		}
		deleted = int(del.RowsAffected)
		return nil
	})
	return removed, deleted, err
}

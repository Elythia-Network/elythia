package repository

import (
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// likedParent is the `page`, `flash` or `gallery_post` row a like points at.
type likedParent struct {
	table string
	id    string
}

// lock takes the row lock of the parent and reports whether it exists.
//
// **いいねの行より先に取る。** 親の削除は親の行からいいねの行へ (CASCADE) と進む
// ので、逆の順で取るとデッドロックしうる。同じ親へのいいねと取り消しも、ここで
// 1つずつになる。
func (p likedParent) lock(tx *gorm.DB) (bool, error) {
	var id string
	err := tx.Table(p.table).Clauses(clause.Locking{Strength: "NO KEY UPDATE"}).
		Select("id").Where("id = ?", p.id).Take(&id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	return err == nil, err
}

// addLikedCount adds delta to the parent's likedCount, never going below 0.
//
// 下限は、以前の数え方でずれたまま残っている行のため。負の値を応答に出さない。
func (p likedParent) addLikedCount(tx *gorm.DB, delta int) error {
	return tx.Table(p.table).Where("id = ?", p.id).
		UpdateColumn("likedCount", gorm.Expr(`GREATEST("likedCount" + ?, 0)`, delta)).Error
}

// createLike inserts the like row and adds 1 to the parent's likedCount in one
// transaction. It returns ErrNotFound when the parent is gone.
//
// 行と数を別々に書くと、いいねと取り消しが重なったときに、行の追加、行の削除、
// 数の-1 (0で止まる)、数の+1の順になり、いいねが無いのに1が残る。片方だけが
// 失敗したときもずれる。
func createLike(db *gorm.DB, parent likedParent, like any) error {
	return db.Transaction(func(tx *gorm.DB) error {
		found, err := parent.lock(tx)
		if err != nil {
			return err
		}
		if !found {
			return ErrNotFound
		}
		if err := tx.Create(like).Error; err != nil {
			return err
		}
		return parent.addLikedCount(tx, 1)
	})
}

// deleteLike deletes the like row and subtracts 1 from the parent's likedCount
// in one transaction. The row is the one with like's primary key, or the one
// matching conds when given. It returns the number of deleted rows; when it is
// 0 the count is left alone.
func deleteLike(db *gorm.DB, parent likedParent, like any, conds ...any) (int64, error) {
	var deleted int64
	err := db.Transaction(func(tx *gorm.DB) error {
		if _, err := parent.lock(tx); err != nil {
			return err
		}
		res := tx.Delete(like, conds...)
		if res.Error != nil {
			return res.Error
		}
		if deleted = res.RowsAffected; deleted == 0 {
			return nil
		}
		return parent.addLikedCount(tx, -1)
	})
	if err != nil {
		return 0, err
	}
	return deleted, nil
}

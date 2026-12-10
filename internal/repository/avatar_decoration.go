package repository

import (
	"encoding/json"
	"github.com/elythia-network/elythia/internal/model"
	"gorm.io/gorm"
	"strings"
)

// AvatarDecorationRepository handles persistence for the `avatar_decoration`
// table. Avatar decorations are instance-wide assets administrators can attach
// to user profiles.
type AvatarDecorationRepository interface {
	Create(d *model.AvatarDecoration) error
	FindByID(id string) (*model.AvatarDecoration, error)
	List() ([]*model.AvatarDecoration, error)
	UpdateFields(id string, fields map[string]any) error
	Delete(id string) error
}

type avatarDecorationRepository struct {
	db *gorm.DB
}

// NewAvatarDecorationRepository returns a GORM-backed AvatarDecorationRepository.
func NewAvatarDecorationRepository(db *gorm.DB) AvatarDecorationRepository {
	return &avatarDecorationRepository{db: db}
}

func (r *avatarDecorationRepository) Create(d *model.AvatarDecoration) error {
	return r.db.Create(d).Error
}

func (r *avatarDecorationRepository) FindByID(id string) (*model.AvatarDecoration, error) {
	if !storable(id) {
		return nil, ErrNotFound
	}
	var d model.AvatarDecoration
	if err := r.db.Where(`"id" = ?`, id).First(&d).Error; err != nil {
		return nil, err
	}
	return &d, nil
}

func (r *avatarDecorationRepository) List() ([]*model.AvatarDecoration, error) {
	var rows []*model.AvatarDecoration
	if err := r.db.Order(`"id" DESC`).Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

func (r *avatarDecorationRepository) UpdateFields(id string, fields map[string]any) error {
	if len(fields) == 0 {
		return nil
	}
	return r.db.Model(&model.AvatarDecoration{}).Where(`"id" = ?`, id).Updates(fields).Error
}

func (r *avatarDecorationRepository) Delete(id string) error {
	return r.db.Where(`"id" = ?`, id).Delete(&model.AvatarDecoration{}).Error
}

// AvatarDecorationWearerFinder finds the local users who wear given
// decorations (#4262). It is implemented by the repository
// NewAvatarDecorationRepository returns.
type AvatarDecorationWearerFinder interface {
	// LocalUserIDsWearing returns the ids of the local, not deleted users whose
	// avatarDecorations has an element with one of ids (a catalog decoration
	// or an emoji worn as one, #2975).
	LocalUserIDsWearing(ids []string) ([]string, error)
}

// LocalUserIDsWearing implements AvatarDecorationWearerFinder.
//
// 絵文字を削除・センシティブ・ローカル限定にしたときにしか呼ばれないので、索引は
// 足さない (ローカルの利用者だけを jsonb の包含で走査する)。
func (r *avatarDecorationRepository) LocalUserIDsWearing(ids []string) ([]string, error) {
	conds := make([]string, 0, len(ids))
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		elem, err := json.Marshal([]map[string]string{{"id": id}})
		if err != nil {
			return nil, err
		}
		conds = append(conds, `"avatarDecorations" @> ?::jsonb`)
		args = append(args, string(elem))
	}
	if len(conds) == 0 {
		return nil, nil
	}
	var out []string
	err := r.db.Model(&model.User{}).
		Where(`"host" IS NULL AND "isDeleted" = false`).
		Where("("+strings.Join(conds, " OR ")+")", args...).
		Order(`"id"`).
		Pluck(`"id"`, &out).Error
	return out, err
}

package federation

import (
	"errors"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"gorm.io/gorm"
)

// UserMentionResolver implements activitypub.MentionResolver by looking up
// users via UserRepository and building the AS Mention tag data (name + href).
// ローカルユーザーは urls.UserURI を返し、リモートユーザーは user.URI を返す。
type UserMentionResolver struct {
	userRepo                repository.UserRepository
	urls                    *activitypub.URLBuilder
	localFederationObserver activitypub.LocalFederationObserver
	// findUser は WithUserLookup で差し替えた引き方。nil なら userRepo.FindByID。
	findUser func(userID string) (*model.User, error)
}

// ap の GET は要求の中で引いた利用者を使い回すために WithUserLookup を型の検査で探す。
// 実装が外れると黙って共有の引き方に戻るので、ここで固定する (#3989)。
var _ activitypub.UserLookupMentionResolver = (*UserMentionResolver)(nil)

var _ activitypub.BulkMentionResolver = (*UserMentionResolver)(nil)

// WithUsers returns a copy of r that has read userIDs at once (#4585). With
// WithUserLookup it returns r itself: その引き方は、要求の中で引いた利用者を
// 使い回している。
//
// まとめる読み取りはレプリカへ振られ、取り込んだばかりの利用者がまだ無いことがある。
// 宛先を落とさないよう、返らなかった人は 1 件ずつ引き直す (FindByID)。
func (r *UserMentionResolver) WithUsers(userIDs []string) (activitypub.MentionResolver, error) {
	if r.findUser != nil {
		return r, nil
	}
	users, err := r.userRepo.FindManyByIDs(userIDs)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*model.User, len(users))
	for _, u := range users {
		byID[u.ID] = u
	}
	return r.WithUserLookup(func(userID string) (*model.User, error) {
		if u := byID[userID]; u != nil {
			return u, nil
		}
		return r.userRepo.FindByID(userID)
	}), nil
}

func (r *UserMentionResolver) SetLocalFederationObserver(observer activitypub.LocalFederationObserver) {
	r.localFederationObserver = observer
}

// NewUserMentionResolver constructs a UserMentionResolver.
func NewUserMentionResolver(userRepo repository.UserRepository, urls *activitypub.URLBuilder) *UserMentionResolver {
	return &UserMentionResolver{userRepo: userRepo, urls: urls}
}

// WithUserLookup returns a copy of r that looks mentioned users up through
// find instead of the repository. find must return repository errors unchanged
// (gorm.ErrRecordNotFound for a missing user) so the not-found handling stays
// the same. The receiver is not modified.
func (r *UserMentionResolver) WithUserLookup(find func(userID string) (*model.User, error)) activitypub.MentionResolver {
	cp := *r
	cp.findUser = find
	return &cp
}

// ResolveMention looks up the user by ID and returns the mention name and URI.
//
// 戻り値:
//   - 成功: name, uri, nil
//   - ユーザー未存在 (削除済 / ID 不整合): "", "", activitypub.ErrMentionUserNotFound
//   - DB 障害: "", "", <生 error> (caller 側で log 出力)
//
// gorm.ErrRecordNotFound は明示的に not-found sentinel に変換し、それ以外の
// error は DB 障害として呼び出し元に伝える (#572 item 2)。
func (r *UserMentionResolver) ResolveMention(userID string) (name, uri string, err error) {
	var u *model.User
	if r.findUser != nil {
		u, err = r.findUser(userID)
	} else {
		u, err = r.userRepo.FindByID(userID)
	}
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", "", activitypub.ErrMentionUserNotFound
		}
		return "", "", err
	}
	if u == nil {
		return "", "", activitypub.ErrMentionUserNotFound
	}
	if u.IsLocal() {
		if r.localFederationObserver != nil && !r.localFederationObserver.IsExternallyAvailable(u) {
			return "", "", activitypub.ErrMentionUserNotFound
		}
		return "@" + u.Username, r.urls.UserURI(u.ID), nil
	}
	if u.URI == nil || *u.URI == "" {
		// リモートユーザーで URI が無いケース — 不整合として扱い、削除済 user
		// と同等の skip 動作にする。
		return "", "", activitypub.ErrMentionUserNotFound
	}
	// IsLocal() returns false here, so Host is non-nil and non-empty.
	return "@" + u.Username + "@" + *u.Host, *u.URI, nil
}

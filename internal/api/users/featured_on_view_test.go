package users

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"

	"github.com/elythia-network/elythia/internal/model"
)

type recordingFeaturedOnView struct{ requested []string }

func (r *recordingFeaturedOnView) Request(u *model.User) { r.requested = append(r.requested, u.ID) }

// users/show は、ログインしている人がリモートの人を開いたときだけ、ピン留めの取得を
// 頼む (#4436)。未ログインの閲覧とローカルの人、一括の取得では頼まない。
func TestShow_RequestsFeaturedOnView(t *testing.T) {
	h, repo := newTestHandler(t)
	addTestUser(repo) // user1 = local
	remoteHost := "remote.example"
	repo.Users["remote-alice"] = &model.User{ID: "remote-alice", Username: "alice", UsernameLower: "alice",
		Host: &remoteHost, AvatarDecorations: datatypes.JSON([]byte("[]"))}
	repo.Profiles["remote-alice"] = &model.UserProfile{UserID: "remote-alice"}
	view := &recordingFeaturedOnView{}
	h.SetFeaturedOnView(view)
	viewer := repo.Users["user1"]

	require.Equal(t, http.StatusOK, postStub(h.Show, `{"userId":"remote-alice"}`, viewer).Code)
	assert.Equal(t, []string{"remote-alice"}, view.requested)

	require.Equal(t, http.StatusOK, postStub(h.Show, `{"userId":"remote-alice"}`, nil).Code)
	require.Equal(t, http.StatusOK, postStub(h.Show, `{"userId":"user1"}`, viewer).Code)
	require.Equal(t, http.StatusOK, postStub(h.Show, `{"userIds":["remote-alice"]}`, viewer).Code)
	assert.Equal(t, []string{"remote-alice"}, view.requested, "未ログイン・ローカル・一括で頼んだ")
}

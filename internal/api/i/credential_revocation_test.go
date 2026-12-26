package i

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

type fakeRevocation struct {
	onWebhooks  func(call int)
	webhookErr  error
	subsErr     error
	webhooks    [][2]string
	subs        []string
	invalidated []string
}

func (f *fakeRevocation) DeactivateByAccessToken(userID, tokenID string) error {
	f.webhooks = append(f.webhooks, [2]string{userID, tokenID})
	if f.onWebhooks != nil {
		f.onWebhooks(len(f.webhooks))
	}
	return f.webhookErr
}

func (f *fakeRevocation) DeleteByUserID(userID string) error {
	f.subs = append(f.subs, userID)
	return f.subsErr
}

func (f *fakeRevocation) Invalidate(_ context.Context, userID string) {
	f.invalidated = append(f.invalidated, userID)
}

// 失効させたトークンで作られた webhook を無効にする。できなければトークンも残し、
// やり直せるようにする。
func TestRevokeToken_TurnsOffWebhooksOfTheToken(t *testing.T) {
	for _, fail := range []bool{false, true} {
		h, _ := newExtraHandler(t)
		tokens := testutil.NewMockAccessTokenRepository()
		tokens.Tokens["h1"] = &model.AccessToken{ID: "t1", Hash: "h1", UserID: stubUser.ID}
		h.accessTokenRepo = tokens
		f := &fakeRevocation{}
		if fail {
			f.webhookErr = errors.New("connection reset")
		}
		// 1 回目はトークンを消す前、2 回目は消した後。
		var remaining []int
		f.onWebhooks = func(int) { remaining = append(remaining, len(tokens.Tokens)) }
		h.SetCredentialRevocation(f, f, f)

		rec := postExtra(h.RevokeToken, `{"tokenId":"t1"}`, stubUser)
		if fail {
			assert.Equal(t, [][2]string{{stubUser.ID, "t1"}}, f.webhooks)
		} else {
			assert.Equal(t, [][2]string{{stubUser.ID, "t1"}, {stubUser.ID, "t1"}}, f.webhooks)
			assert.Equal(t, []int{1, 0}, remaining)
		}
		assert.Empty(t, f.subs)
		_, err := tokens.FindByID("t1")
		if fail {
			assert.Equal(t, http.StatusInternalServerError, rec.Code)
			assert.NoError(t, err)
		} else {
			assert.Equal(t, http.StatusNoContent, rec.Code)
			assert.Error(t, err)
		}
	}
}

// 他人のトークンを指しても、webhook に触れない。
func TestRevokeToken_ForeignTokenKeepsWebhooks(t *testing.T) {
	h, _ := newExtraHandler(t)
	tokens := testutil.NewMockAccessTokenRepository()
	tokens.Tokens["h1"] = &model.AccessToken{ID: "t1", Hash: "h1", UserID: "someone-else"}
	h.accessTokenRepo = tokens
	f := &fakeRevocation{}
	h.SetCredentialRevocation(f, f, f)
	assert.Equal(t, http.StatusNoContent, postExtra(h.RevokeToken, `{"tokenId":"t1"}`, stubUser).Code)
	assert.Empty(t, f.webhooks)
}

// トークンを作り直すと、プッシュ通知の購読も消す。購読を消せなくても、トークンは
// もう変わっているので成功として返す。
func TestRegenerateToken_DropsPushSubscriptions(t *testing.T) {
	for _, tt := range []struct {
		password string
		subsErr  error
		code     int
		want     []string
	}{
		{"pass", nil, http.StatusNoContent, []string{"u1"}},
		{"pass", errors.New("connection reset"), http.StatusNoContent, []string{"u1"}},
		{"wrong", nil, http.StatusBadRequest, nil},
	} {
		h, repo := newExtraHandler(t)
		user := setupUserWithPassword(repo, "u1", "pass")
		f := &fakeRevocation{subsErr: tt.subsErr}
		h.SetCredentialRevocation(f, f, f)
		rec := postExtra(h.RegenerateToken, `{"password":"`+tt.password+`"}`, user)
		assert.Equal(t, tt.code, rec.Code)
		assert.Equal(t, tt.want, f.subs)
		assert.Equal(t, tt.want, f.invalidated)
	}
}

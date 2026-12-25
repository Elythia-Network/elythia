package chat

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	corechat "github.com/elythia-network/elythia/internal/core/chat"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

type recordingAPDeliverer struct {
	recipients []string
	bodies     [][]byte
}

func (d *recordingAPDeliverer) DeliverToUser(_ string, recipient *model.User, body []byte) error {
	d.recipients = append(d.recipients, recipient.ID)
	d.bodies = append(d.bodies, body)
	return nil
}

// 画面からの承諾は rooms/join だけを通る。リモートのルームなら owner へ Accept を
// 送らないと、相手のサーバーではメンバーにならない。
func TestRoomsJoin_DeliversAcceptToRemoteOwner(t *testing.T) {
	remoteHost, ownerURI := "remote.example", "https://remote.example/users/owner"
	roomURI := "https://remote.example/chat/rooms/r1"
	for _, tc := range []struct {
		name  string
		owner *model.User
		room  *model.ChatRoom
		want  []string
	}{
		{"remote room", &model.User{ID: "owner", Username: "owner", Host: &remoteHost, URI: &ownerURI},
			&model.ChatRoom{ID: "r1", Name: "General", OwnerID: "owner", Host: &remoteHost, URI: &roomURI}, []string{"owner"}},
		{"local room", u2, &model.ChatRoom{ID: "r1", Name: "General", OwnerID: u2.ID}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, repo := newTestHandler()
			svc := corechat.NewService(repo, h.idGen, nil, nil, nil)
			users := testutil.NewMockUserRepository()
			users.Users[tc.owner.ID], users.Users[u1.ID] = tc.owner, u1
			urls := activitypub.NewURLBuilder("https://local.example")
			deliverer := &recordingAPDeliverer{}
			svc.SetAPDelivery(users, activitypub.NewRenderer(urls), urls, deliverer)
			h.SetService(svc)
			require.NoError(t, repo.CreateRoom(tc.room))
			require.NoError(t, repo.CreateInvitation(&model.ChatRoomInvitation{ID: "i1", UserID: u1.ID, RoomID: "r1"}))

			require.Equal(t, http.StatusNoContent, post(h.RoomsJoin, `{"roomId":"r1"}`, u1).Code)
			_, err := repo.FindMembership(u1.ID, "r1")
			require.NoError(t, err)
			assert.Equal(t, tc.want, deliverer.recipients)
			for _, body := range deliverer.bodies {
				var got struct {
					Type   string `json:"type"`
					Actor  string `json:"actor"`
					Object struct {
						Type   string `json:"type"`
						Target string `json:"target"`
					} `json:"object"`
				}
				require.NoError(t, json.Unmarshal(body, &got))
				assert.Equal(t, "Accept", got.Type)
				assert.Equal(t, "https://local.example/users/u1", got.Actor)
				assert.Equal(t, "Invite", got.Object.Type)
				assert.Equal(t, "https://local.example/users/u1", got.Object.Target)
			}
		})
	}
}

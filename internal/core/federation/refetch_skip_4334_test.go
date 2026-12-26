package federation_test

import (
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const refetchSkipActor4334 = `{ "@context": "https://www.w3.org/ns/activitystreams",
	"id": "https://mstdn.example/users/ivy",
	"type": "Person",
	"preferredUsername": "ivy",
	"inbox": "https://mstdn.example/users/ivy/inbox",
	"url": "https://mstdn.example/@ivy",
	"summary": "bio",
	"vcard:Address": "Osaka",
	"vcard:bday": "2001-12-24",
	"attachment": [{"type":"PropertyValue","name":"Site","value":"example.org"}],
	"publicKey": {"publicKeyPem": "REFRESHED"}
}`

// refetchProfileWrites refreshes the actor above over a stored profile and
// returns the columns the refresh passed to UpdateProfile.
func refetchProfileWrites(t *testing.T, profile *model.UserProfile) map[string]any {
	t.Helper()
	return refetchProfileWritesWith(t, refetchSkipActor4334, profile)
}

// refetchProfileWritesWith is refetchProfileWrites with the actor document given.
func refetchProfileWritesWith(t *testing.T, actor string, profile *model.UserProfile) map[string]any {
	t.Helper()
	repo := testutil.NewMockUserRepository()
	uri := "https://mstdn.example/users/ivy"
	old := time.Now().Add(-48 * time.Hour)
	repo.Users["existing-ivy"] = &model.User{ID: "existing-ivy", Username: "ivy", URI: &uri, LastFetchedAt: &old}
	profile.UserID = "existing-ivy"
	// この actor は following / followers を持たないので、どちらも非公開として書かれる。
	if profile.FollowingVisibility == "" {
		profile.FollowingVisibility = model.FollowingVisibilityPrivate
	}
	if profile.FollowersVisibility == "" {
		profile.FollowersVisibility = model.FollowingVisibilityPrivate
	}
	repo.Profiles["existing-ivy"] = profile
	written := map[string]any{}
	repo.UpdateProfileFn = func(_ string, fields map[string]any) error {
		require.NotEmpty(t, fields, "書く列が無いのに UpdateProfile を呼んだ")
		for k, v := range fields {
			written[k] = v
		}
		return nil
	}
	idGen, _ := id.NewGenerator("aidx")
	r := federation.NewResolverNilDeps(repo, testutil.NewMockNoteRepository(), activitypub.NewURLBuilder("https://example.com"),
		&stubFetcher{body: []byte(actor)}, idGen)
	_, err := r.ResolveActor(uri)
	require.NoError(t, err)
	return written
}

// TestRefreshActor_SkipsUnchangedProfileColumns checks that refreshing an
// actor whose profile did not change writes no user_profile column, even
// when the stored fields JSON differs only in key order and spacing (jsonb
// normalizes them), and that a changed column is still written alone (#4334).
func TestRefreshActor_SkipsUnchangedProfileColumns(t *testing.T) {
	desc, loc, bday, url := "bio", "Osaka", "2001-12-24", "https://mstdn.example/@ivy"
	written := refetchProfileWrites(t, &model.UserProfile{
		Description: &desc, Location: &loc, Birthday: &bday, URL: &url,
		Fields: []byte(`[{"value": "example.org", "name": "Site"}]`),
	})
	assert.Empty(t, written, "変わっていない列を書いた")

	oldDesc := "old bio"
	written = refetchProfileWrites(t, &model.UserProfile{
		Description: &oldDesc, Location: &loc, Birthday: &bday, URL: &url,
		Fields: []byte(`[{"name":"Site","value":"example.org"}]`),
	})
	require.Contains(t, written, "description", "変わった列を書いていない")
	assert.Equal(t, "bio", *written["description"].(*string))
	assert.Len(t, written, 1, "変わった列だけを書く")

	// 保存してある値が空 (nil) のとき、新しい値は書く。
	written = refetchProfileWrites(t, &model.UserProfile{Description: &desc, Fields: []byte(`[]`)})
	assert.Contains(t, written, "location")
	assert.Contains(t, written, "birthday")
	assert.Contains(t, written, "fields")
	assert.Contains(t, written, "url")

	// 一覧の公開範囲が変わったら書く。
	written = refetchProfileWrites(t, &model.UserProfile{
		Description: &desc, Location: &loc, Birthday: &bday, URL: &url,
		Fields:              []byte(`[{"name":"Site","value":"example.org"}]`),
		FollowingVisibility: model.FollowingVisibilityPublic,
		FollowersVisibility: model.FollowingVisibilityPublic,
	})
	assert.Equal(t, map[string]any{"followingVisibility": "private", "followersVisibility": "private"}, written)

	// actor から消えた値は、保存してある値を消す (nil を書く)。
	bare := `{ "@context": "https://www.w3.org/ns/activitystreams",
		"id": "https://mstdn.example/users/ivy",
		"type": "Person",
		"preferredUsername": "ivy",
		"inbox": "https://mstdn.example/users/ivy/inbox",
		"publicKey": {"publicKeyPem": "REFRESHED"}
	}`
	written = refetchProfileWritesWith(t, bare, &model.UserProfile{
		Description: &desc, Location: &loc, Birthday: &bday, URL: &url,
		Fields: []byte(`[{"name":"Site","value":"example.org"}]`),
	})
	for _, col := range []string{"description", "location", "birthday"} {
		require.Contains(t, written, col, "actor から消えた %s を消していない", col)
		assert.Nil(t, written[col].(*string), col)
	}
	assert.Equal(t, "[]", written["fields"])
}

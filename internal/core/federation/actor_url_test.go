package federation_test

import (
	"strings"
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

// The `url` of a remote actor is stored in user_profile.url, both when the
// actor is imported and when it is refreshed. A value that cannot be used is
// dropped without failing the import, and does not overwrite a stored one.
func TestResolveActor_ProfileURL(t *testing.T) {
	const good = "https://mstdn.example/@judy"
	for _, tt := range []struct {
		name string
		url  string // the JSON value of `url`; "" for none
		want string // "" when dropped
	}{
		{"string", `"` + good + `"`, good},
		{"link object", `{"type":"Link","href":"` + good + `"}`, good},
		{"first of an array", `["` + good + `","https://mstdn.example/other"]`, good},
		{"absent", "", ""},
		{"not http", `"javascript:alert(1)"`, ""},
		{"another host", `"https://other.example/@judy"`, ""},
		{"too long", `"https://mstdn.example/` + strings.Repeat("a", 512) + `"`, ""},
		{"nul", `"https://mstdn.example/a\u0000b"`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			uri := "https://mstdn.example/users/judy"
			prop := ""
			if tt.url != "" {
				prop = `"url": ` + tt.url + `,`
			}
			body := `{ "@context": "https://www.w3.org/ns/activitystreams",
				"id": "` + uri + `", "type": "Person", "preferredUsername": "judy", ` + prop + `
				"inbox": "` + uri + `/inbox", "publicKey": {"publicKeyPem": "PEM"} }`
			resolve := func(repo *testutil.MockUserRepository) *model.UserProfile {
				idGen, err := id.NewGenerator("aidx")
				require.NoError(t, err)
				r := federation.NewResolverNilDeps(repo, testutil.NewMockNoteRepository(),
					activitypub.NewURLBuilder("https://example.com"), &stubFetcher{body: []byte(body)}, idGen)
				user, err := r.ResolveActor(uri)
				require.NoError(t, err)
				require.NotNil(t, repo.Profiles[user.ID])
				return repo.Profiles[user.ID]
			}
			check := func(p *model.UserProfile, dropped string) {
				t.Helper()
				want := tt.want
				if want == "" {
					want = dropped
				}
				if want == "" {
					assert.Nil(t, p.URL)
					return
				}
				require.NotNil(t, p.URL)
				assert.Equal(t, want, *p.URL)
			}
			stale := func(profile *model.UserProfile) *testutil.MockUserRepository {
				repo := testutil.NewMockUserRepository()
				old := time.Now().Add(-48 * time.Hour)
				host := "mstdn.example"
				repo.Users["judy"] = &model.User{ID: "judy", Username: "judy", Host: &host, URI: &uri, LastFetchedAt: &old}
				if profile != nil {
					repo.Profiles["judy"] = profile
				}
				return repo
			}

			check(resolve(testutil.NewMockUserRepository()), "")
			check(resolve(stale(nil)), "")
			stored := "https://mstdn.example/@stored"
			check(resolve(stale(&model.UserProfile{UserID: "judy", URL: &stored})), stored)
		})
	}
}

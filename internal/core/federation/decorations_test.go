package federation_test

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

const (
	decoActorURI      = "https://remote.example/users/deco"
	decoCollectionURI = "https://remote.example/users/deco/collections/decorations"
)

// decoActor builds an actor document whose `_cheripia_decorations` is the raw
// JSON value given (omitted when empty).
func decoActor(decorations string) string {
	line := ""
	if decorations != "" {
		line = fmt.Sprintf("\t\"_cheripia_decorations\": %s,\n", decorations)
	}
	return fmt.Sprintf(`{
	"@context": "https://www.w3.org/ns/activitystreams",
	"id": %q,
	"type": "Person",
	"preferredUsername": "deco",
	"inbox": %q,
%s	"publicKey": {
		"id": %q,
		"owner": %q,
		"publicKeyPem": "-----BEGIN PUBLIC KEY-----\nFAKE\n-----END PUBLIC KEY-----"
	}
}`, decoActorURI, decoActorURI+"/inbox", line, decoActorURI+"#main-key", decoActorURI)
}

// decoItem is a Decoration item as cheripia renders it.
func decoItem(imageURL string, extra string) string {
	return fmt.Sprintf(`{"type":"Decoration","required_properties":[],"image":{"type":"Image","url":%q,"sensitive":false,"name":"deco","summary":""}%s}`, imageURL, extra)
}

func decoCollection(items ...string) string {
	return fmt.Sprintf(`{"@context":"https://www.w3.org/ns/activitystreams","id":%q,"type":"OrderedCollection","totalItems":%d,"orderedItems":[%s]}`,
		decoCollectionURI, len(items), strings.Join(items, ","))
}

func storedDecorations(t *testing.T, env *featuredEnv, userID string) []map[string]any {
	t.Helper()
	u, err := env.users.FindByID(userID)
	require.NoError(t, err)
	var out []map[string]any
	if len(u.AvatarDecorations) == 0 {
		return out
	}
	require.NoError(t, json.Unmarshal(u.AvatarDecorations, &out))
	return out
}

// cheripia's units (radians, the avatar side) come back as the stored ones
// (a turn, the image size), clamped to the ranges i/update accepts.
func TestUpdateDecorations_ImportsAndConvertsUnits(t *testing.T) {
	env := newFeaturedEnv(t, map[string]string{
		decoActorURI: decoActor(fmt.Sprintf("%q", decoCollectionURI)),
		decoCollectionURI: decoCollection(
			decoItem("https://remote.example/files/a.png", fmt.Sprintf(`,"angle":%v,"flipH":true,"offsetX":0.2,"offsetY":-0.2,"scale":2.4,"opacity":0.5`, math.Pi/2)),
			// 範囲の外は丸める。angle は 1 周で正規化する。
			decoItem("https://remote.example/files/b.png", fmt.Sprintf(`,"angle":%v,"offsetX":9,"offsetY":-9,"scale":100,"opacity":0`, 2*math.Pi+0.1)),
			// 値が無ければ既定 (scale 2 = 保存値 1) になり、既定は保存しない。
			decoItem("https://remote.example/files/c.png", ""),
		),
	})

	user, err := env.resolver.ResolveActor(decoActorURI)
	require.NoError(t, err)
	got := storedDecorations(t, env, user.ID)
	require.Len(t, got, 3)

	assert.Equal(t, "https://remote.example/files/a.png", got[0]["remoteUrl"])
	assert.True(t, strings.HasPrefix(got[0]["id"].(string), "remote:"), "the id never matches a catalog (aidx) id")
	assert.InDelta(t, 0.25, got[0]["angle"], 1e-9)
	assert.Equal(t, true, got[0]["flipH"])
	assert.InDelta(t, 0.1, got[0]["offsetX"], 1e-9)
	assert.InDelta(t, -0.1, got[0]["offsetY"], 1e-9)
	assert.InDelta(t, 1.2, got[0]["scale"], 1e-9)
	assert.InDelta(t, 0.5, got[0]["opacity"], 1e-9)

	assert.InDelta(t, 0.1/(2*math.Pi), got[1]["angle"], 1e-9)
	assert.InDelta(t, 0.25, got[1]["offsetX"], 1e-9)
	assert.InDelta(t, -0.25, got[1]["offsetY"], 1e-9)
	assert.InDelta(t, 1.5, got[1]["scale"], 1e-9)
	assert.InDelta(t, 0.1, got[1]["opacity"], 1e-9)

	assert.Equal(t, false, got[2]["flipH"])
	assert.NotContains(t, got[2], "scale")
	assert.NotContains(t, got[2], "opacity")
	assert.NotEqual(t, got[0]["id"], got[2]["id"])
}

// Items whose required_properties name something Elythia does not draw
// (flipV included), whose image URL is unusable, or that are not a
// Decoration are skipped; the rest is still imported.
func TestUpdateDecorations_SkipsUnusableItems(t *testing.T) {
	env := newFeaturedEnv(t, map[string]string{
		decoActorURI: decoActor(fmt.Sprintf("%q", decoCollectionURI)),
		decoCollectionURI: decoCollection(
			`{"type":"Decoration","required_properties":["flipV"],"image":{"url":"https://remote.example/v.png"}}`,
			`{"type":"Decoration","required_properties":["sparkle"],"image":{"url":"https://remote.example/s.png"}}`,
			`{"type":"Decoration","required_properties":["opacity","scale"],"image":{"url":"https://remote.example/ok.png"}}`,
			`{"type":"Note","image":{"url":"https://remote.example/n.png"}}`,
			decoItem("http://remote.example/http.png", ""),
			decoItem("https://user:pass@remote.example/cred.png", ""),
			decoItem("/relative.png", ""),
			decoItem("javascript:alert(1)", ""),
			decoItem("https://remote.example/"+strings.Repeat("a", 1100)+".png", ""),
			`null`,
			`{"type":"Decoration","required_properties":"image","image":"https://remote.example/bare.png"}`,
			`{"type":"Decoration","required_properties":"flipV","image":{"url":"https://remote.example/single-flipv.png"}}`,
		),
	})

	user, err := env.resolver.ResolveActor(decoActorURI)
	require.NoError(t, err)
	got := storedDecorations(t, env, user.ID)
	require.Len(t, got, 2)
	assert.Equal(t, "https://remote.example/ok.png", got[0]["remoteUrl"])
	assert.Equal(t, "https://remote.example/bare.png", got[1]["remoteUrl"], "a bare image URL and a single supported required_properties are accepted, as in cheripia")
}

// Only the first 16 items are read, as cheripia does.
func TestUpdateDecorations_StopsAtLimit(t *testing.T) {
	items := make([]string, 0, 20)
	for i := range 20 {
		items = append(items, decoItem(fmt.Sprintf("https://remote.example/files/%d.png", i), ""))
	}
	env := newFeaturedEnv(t, map[string]string{
		decoActorURI:      decoActor(fmt.Sprintf("%q", decoCollectionURI)),
		decoCollectionURI: decoCollection(items...),
	})
	user, err := env.resolver.ResolveActor(decoActorURI)
	require.NoError(t, err)
	assert.Len(t, storedDecorations(t, env, user.ID), 16)
}

// An inline collection, a first page that is part of the collection and items
// given by URI are all read. A URI item listed twice is used once.
func TestUpdateDecorations_InlinePagesAndURIItems(t *testing.T) {
	const page = decoCollectionURI + "?page=1"
	const itemURI = "https://remote.example/decorations/1"
	env := newFeaturedEnv(t, map[string]string{
		decoActorURI: decoActor(fmt.Sprintf(`{"id":%q,"type":"OrderedCollection","first":%q}`, decoCollectionURI, page)),
		page:         fmt.Sprintf(`{"id":%q,"type":"OrderedCollectionPage","partOf":%q,"orderedItems":[%q,%q]}`, page, decoCollectionURI, itemURI, itemURI),
		itemURI:      decoItem("https://remote.example/files/p.png", ""),
	})
	user, err := env.resolver.ResolveActor(decoActorURI)
	require.NoError(t, err)
	got := storedDecorations(t, env, user.ID)
	require.Len(t, got, 1)
	assert.Equal(t, "https://remote.example/files/p.png", got[0]["remoteUrl"])
}

// An embedded object that only refers to the collection (no orderedItems, no
// first) is fetched by its id, as cheripia always does, instead of being read
// as an empty collection.
func TestUpdateDecorations_ReferenceOnlyInlineIsFetched(t *testing.T) {
	for name, advertised := range map[string]string{
		"no first":   fmt.Sprintf(`{"id":%q,"type":"OrderedCollection","totalItems":1}`, decoCollectionURI),
		"first null": fmt.Sprintf(`{"id":%q,"type":"OrderedCollection","first":null}`, decoCollectionURI),
	} {
		t.Run(name, func(t *testing.T) {
			env := newFeaturedEnv(t, map[string]string{
				decoActorURI:      decoActor(advertised),
				decoCollectionURI: decoCollection(decoItem("https://remote.example/files/ref.png", "")),
			})
			user, err := env.resolver.ResolveActor(decoActorURI)
			require.NoError(t, err)
			got := storedDecorations(t, env, user.ID)
			require.Len(t, got, 1)
			assert.Equal(t, "https://remote.example/files/ref.png", got[0]["remoteUrl"])
		})
	}
}

// When anything cannot be fetched or checked, the current decorations stay:
// writing what was read would take decorations off whenever the remote
// server hiccups.
func TestUpdateDecorations_KeepsCurrentOnFailure(t *testing.T) {
	const other = "https://other.example/collections/decorations"
	const page = decoCollectionURI + "?page=1"
	for _, tc := range []struct {
		name string
		docs map[string]string
	}{
		{"collection fetch fails", map[string]string{decoActorURI: decoActor(fmt.Sprintf("%q", decoCollectionURI))}},
		{"collection on another host", map[string]string{
			decoActorURI: decoActor(fmt.Sprintf("%q", other)),
			other:        decoCollection(decoItem("https://other.example/x.png", "")),
		}},
		{"collection id of another origin", map[string]string{
			decoActorURI:      decoActor(fmt.Sprintf("%q", decoCollectionURI)),
			decoCollectionURI: strings.Replace(decoCollection(decoItem("https://remote.example/x.png", "")), `"id":"https://remote.example`, `"id":"https://other.example`, 1),
		}},
		{"unreadable collection id", map[string]string{
			decoActorURI:      decoActor(fmt.Sprintf("%q", decoCollectionURI)),
			decoCollectionURI: `{"id":42,"type":"OrderedCollection","orderedItems":[]}`,
		}},
		{"page not part of the collection", map[string]string{
			decoActorURI: decoActor(fmt.Sprintf(`{"id":%q,"type":"OrderedCollection","first":%q}`, decoCollectionURI, page)),
			page:         fmt.Sprintf(`{"id":%q,"type":"OrderedCollectionPage","partOf":%q,"orderedItems":[]}`, page, other),
		}},
		{"not an OrderedCollection", map[string]string{
			decoActorURI:      decoActor(fmt.Sprintf("%q", decoCollectionURI)),
			decoCollectionURI: `{"error":"not found"}`,
		}},
		{"an item URI on another host", map[string]string{
			decoActorURI:                          decoActor(fmt.Sprintf("%q", decoCollectionURI)),
			decoCollectionURI:                     fmt.Sprintf(`{"id":%q,"type":"OrderedCollection","orderedItems":[%q]}`, decoCollectionURI, "https://other.example/decorations/1"),
			"https://other.example/decorations/1": decoItem("https://other.example/x.png", ""),
		}},
		{"inline object that is not an OrderedCollection", map[string]string{decoActorURI: decoActor(`{"type":5,"orderedItems":[]}`)}},
		{"reference-only inline object that cannot be fetched", map[string]string{
			decoActorURI: decoActor(fmt.Sprintf(`{"id":%q,"type":"OrderedCollection","first":null}`, decoCollectionURI)),
		}},
		{"reference-only inline object whose fetched body is not an OrderedCollection", map[string]string{
			decoActorURI:      decoActor(fmt.Sprintf(`{"id":%q,"type":"OrderedCollection"}`, decoCollectionURI)),
			decoCollectionURI: `{"orderedItems":[]}`,
		}},
		{"reference-only inline object on another host", map[string]string{
			decoActorURI: decoActor(fmt.Sprintf(`{"id":%q,"type":"OrderedCollection","totalItems":1}`, other)),
			other:        decoCollection(decoItem("https://other.example/x.png", "")),
		}},
		{"an item URI cannot be fetched", map[string]string{
			decoActorURI:      decoActor(fmt.Sprintf("%q", decoCollectionURI)),
			decoCollectionURI: fmt.Sprintf(`{"id":%q,"type":"OrderedCollection","orderedItems":[%s,%q]}`, decoCollectionURI, decoItem("https://remote.example/ok.png", ""), "https://remote.example/decorations/missing"),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newFeaturedEnv(t, tc.docs)
			host := "remote.example"
			uri := decoActorURI
			current := `[{"id":"remote:keep","remoteUrl":"https://remote.example/keep.png","angle":0,"flipH":false,"offsetX":0,"offsetY":0}]`
			require.NoError(t, env.users.Create(&model.User{ID: "9decouser00000000000", Username: "deco", Host: &host, URI: &uri, AvatarDecorations: []byte(current)}))

			_, err := env.resolver.ResolveActor(decoActorURI)
			require.NoError(t, err)
			u, err := env.users.FindByID("9decouser00000000000")
			require.NoError(t, err)
			assert.JSONEq(t, current, string(u.AvatarDecorations))
		})
	}
}

// An actor without `_cheripia_decorations`, or with an empty collection, wears
// nothing. Elythia has no REST fallback (cheripia falls back to its legacy
// API).
func TestUpdateDecorations_ClearsWhenNoneAdvertised(t *testing.T) {
	for _, tc := range []struct {
		name string
		docs map[string]string
	}{
		{"not advertised", map[string]string{decoActorURI: decoActor("")}},
		{"empty collection", map[string]string{
			decoActorURI:      decoActor(fmt.Sprintf("%q", decoCollectionURI)),
			decoCollectionURI: decoCollection(),
		}},
		{"unusable collection URI", map[string]string{decoActorURI: decoActor(`"ftp://remote.example/decorations"`)}},
		{"reference-only inline object without an id", map[string]string{decoActorURI: decoActor(`{"type":"OrderedCollection","totalItems":1}`)}},
		{"reference-only inline object with an unusable id", map[string]string{decoActorURI: decoActor(`{"id":"ftp://remote.example/decorations","type":"OrderedCollection"}`)}},
		{"empty inline collection", map[string]string{decoActorURI: decoActor(fmt.Sprintf(`{"id":%q,"type":"OrderedCollection","orderedItems":[]}`, decoCollectionURI))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newFeaturedEnv(t, tc.docs)
			host := "remote.example"
			uri := decoActorURI
			require.NoError(t, env.users.Create(&model.User{ID: "9decouser00000000000", Username: "deco", Host: &host, URI: &uri,
				AvatarDecorations: []byte(`[{"id":"remote:old","remoteUrl":"https://remote.example/old.png"}]`)}))

			_, err := env.resolver.ResolveActor(decoActorURI)
			require.NoError(t, err)
			u, err := env.users.FindByID("9decouser00000000000")
			require.NoError(t, err)
			assert.JSONEq(t, `[]`, string(u.AvatarDecorations))
		})
	}
}

package federation_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/elythia-network/elythia/internal/model"
)

type visibilityFlags struct {
	requireSignin       bool
	followersOnlyBefore *int
	hiddenBefore        *int
}

func storedVisibilityFlags(t *testing.T, db *gorm.DB, uri string) visibilityFlags {
	t.Helper()
	var row model.User
	require.NoError(t, db.Where(`"uri" = ?`, uri).First(&row).Error)
	return visibilityFlags{row.RequireSigninToViewContents, row.MakeNotesFollowersOnlyBefore, row.MakeNotesHiddenBefore}
}

func intp(v int) *int { return &v }

// リモートの actor の「コンテンツの表示にログインを必須にする」と、ノートを過去の
// 分からフォロワー限定・非公開にする設定を、作るときに取り込む (本家 2026.12.0
// #18242)。
func TestResolveActor_DB_StoresVisibilityFlags(t *testing.T) {
	db := openResyncDB(t)
	for _, tc := range []struct {
		name  string
		extra string
		want  visibilityFlags
	}{
		{"all set",
			`"_misskey_requireSigninToViewContents":true,"_misskey_makeNotesFollowersOnlyBefore":-86400,"_misskey_makeNotesHiddenBefore":1767225600`,
			visibilityFlags{true, intp(-86400), intp(1767225600)}},
		{"none", ``, visibilityFlags{false, nil, nil}},
		{"null cutoffs", `"_misskey_makeNotesFollowersOnlyBefore":null,"_misskey_makeNotesHiddenBefore":null`, visibilityFlags{false, nil, nil}},
		// 列 (integer) に収まらない値は捨てる。書くと actor の保存がまるごと落ちる
		{"out of range", `"_misskey_makeNotesFollowersOnlyBefore":4294967296,"_misskey_makeNotesHiddenBefore":-2147483649`, visibilityFlags{false, nil, nil}},
		// 読めない値は 0 にせず捨てる。0 は「作成から 0 秒で隠す」= 全部隠すの意味になる
		{"unreadable", `"_misskey_makeNotesFollowersOnlyBefore":false,"_misskey_makeNotesHiddenBefore":"never"`, visibilityFlags{false, nil, nil}},
		{"unreadable objects", `"_misskey_makeNotesFollowersOnlyBefore":{},"_misskey_makeNotesHiddenBefore":[{"@value":-3600}]`, visibilityFlags{false, nil, nil}},
		{"zero is kept", `"_misskey_makeNotesHiddenBefore":0`, visibilityFlags{false, nil, intp(0)}},
		{"edge of range", `"_misskey_makeNotesFollowersOnlyBefore":2147483647,"_misskey_makeNotesHiddenBefore":-2147483648`, visibilityFlags{false, intp(2147483647), intp(-2147483648)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uri := "https://visibility-flags.example/users/vf_" + strings.ReplaceAll(tc.name, " ", "_")
			cleanupActor(t, db, uri)
			f := newRouteFetcher()
			f.bodies[uri] = actorDocWith(t, uri, "vf_user", tc.extra)
			r := newAccountCreatedAtResolver(t, db, f)

			u, err := r.ResolveActor(uri)
			require.NoError(t, err)
			assert.Equal(t, tc.want, visibilityFlags{u.RequireSigninToViewContents, u.MakeNotesFollowersOnlyBefore, u.MakeNotesHiddenBefore})
			assert.Equal(t, tc.want, storedVisibilityFlags(t, db, uri), "列に保存すること")
		})
	}
}

// 更新でも追従する。本家と同じく、無くなったら false / NULL で上書きする。
func TestResolveActor_DB_RefreshFollowsVisibilityFlags(t *testing.T) {
	db := openResyncDB(t)
	const uri = "https://visibility-flags.example/users/vf_refresh"
	cleanupActor(t, db, uri)
	f := newRouteFetcher()
	f.bodies[uri] = actorDocWith(t, uri, "vf_refresh", ``)
	r := newAccountCreatedAtResolver(t, db, f)
	_, err := r.ResolveActor(uri)
	require.NoError(t, err)

	set := visibilityFlags{true, intp(-3600), intp(1767225600)}
	f.bodies[uri] = actorDocWith(t, uri, "vf_refresh",
		`"_misskey_requireSigninToViewContents":true,"_misskey_makeNotesFollowersOnlyBefore":-3600,"_misskey_makeNotesHiddenBefore":1767225600`)
	u, err := r.ForceResolveActor(uri)
	require.NoError(t, err)
	assert.Equal(t, set, visibilityFlags{u.RequireSigninToViewContents, u.MakeNotesFollowersOnlyBefore, u.MakeNotesHiddenBefore})
	assert.Equal(t, set, storedVisibilityFlags(t, db, uri))

	f.bodies[uri] = actorDocWith(t, uri, "vf_refresh", ``)
	u, err = r.ForceResolveActor(uri)
	require.NoError(t, err)
	cleared := visibilityFlags{false, nil, nil}
	assert.Equal(t, cleared, visibilityFlags{u.RequireSigninToViewContents, u.MakeNotesFollowersOnlyBefore, u.MakeNotesHiddenBefore})
	assert.Equal(t, cleared, storedVisibilityFlags(t, db, uri), "無くなった設定を残さない")
}

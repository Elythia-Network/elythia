package notesfilter

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/elythia-network/elythia/internal/model"
)

func TestIsDeletedLocalAuthor(t *testing.T) {
	remote := "remote.example"
	empty := ""
	for _, tt := range []struct {
		name string
		user *model.User
		want bool
	}{
		{"nil user", nil, false},
		{"active local user", &model.User{ID: "u"}, false},
		{"suspended local user", &model.User{ID: "u", IsSuspended: true}, false},
		{"deleted local user", &model.User{ID: "u", IsDeleted: true}, true},
		{"deleted local user with empty host", &model.User{ID: "u", IsDeleted: true, Host: &empty}, true},
		{"deleted remote user", &model.User{ID: "u", IsDeleted: true, Host: &remote}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, IsDeletedLocalAuthor(tt.user))
		})
	}
}

func TestHasDeletedLocalAuthor(t *testing.T) {
	deleted := &model.User{ID: "gone", IsDeleted: true}
	active := &model.User{ID: "alive"}
	for _, tt := range []struct {
		name string
		note *model.Note
		want bool
	}{
		{"nil note", nil, false},
		{"active author", &model.Note{User: active}, false},
		{"author not loaded", &model.Note{}, false},
		{"deleted author", &model.Note{User: deleted}, true},
		{"reply to deleted author", &model.Note{User: active, Reply: &model.Note{User: deleted}}, true},
		{"renote of deleted author", &model.Note{User: active, Renote: &model.Note{User: deleted}}, true},
		{"reply and renote of active authors", &model.Note{User: active, Reply: &model.Note{User: active}, Renote: &model.Note{User: active}}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, HasDeletedLocalAuthor(tt.note))
		})
	}
}

func TestApplyDeletedLocalAuthors(t *testing.T) {
	deleted := &model.User{ID: "gone", IsDeleted: true}
	active := &model.User{ID: "alive"}
	keep1 := &model.Note{ID: "keep1", User: active}
	drop1 := &model.Note{ID: "drop1", User: deleted}
	drop2 := &model.Note{ID: "drop2", User: active, Renote: &model.Note{User: deleted}}
	keep2 := &model.Note{ID: "keep2", User: active}
	in := []*model.Note{keep1, drop1, drop2, keep2}

	out := ApplyDeletedLocalAuthors(in)

	assert.Equal(t, []*model.Note{keep1, keep2}, out)
	assert.Equal(t, []*model.Note{keep1, drop1, drop2, keep2}, in, "the input slice must not be overwritten")
	assert.Empty(t, ApplyDeletedLocalAuthors(nil))
}

// The suspended-author filters also drop notes of a local user who deleted
// their account, even when the suspension flag is not set (#4385). A deleted
// remote user is not affected.
func TestSuspendedFilters_CoverDeletedLocalAuthor(t *testing.T) {
	remote := "remote.example"
	gone := &model.User{ID: "gone", IsDeleted: true}
	goneRemote := &model.User{ID: "gone-remote", IsDeleted: true, Host: &remote}
	active := &model.User{ID: "alive"}

	notes := []*model.Note{
		{ID: "own", User: gone},
		{ID: "remote", User: goneRemote},
		{ID: "ok", User: active},
		// 活動中の利用者が、退会した利用者のノートへ返信・引用したもの。
		{ID: "reply", User: active, Reply: &model.Note{User: gone}},
		{ID: "quote", User: active, Renote: &model.Note{User: gone}},
	}
	out := ApplySuspended(notes)
	ids := make([]string, 0, len(out))
	for _, n := range out {
		ids = append(ids, n.ID)
	}
	assert.Equal(t, []string{"remote", "ok"}, ids)

	assert.True(t, HasSuspendedAuthor(&model.Note{User: active}, gone), "the explicit author")
	assert.True(t, HasSuspendedAuthor(&model.Note{User: active, Reply: &model.Note{User: gone}}, nil), "the reply target's author")
	assert.True(t, HasSuspendedAuthor(&model.Note{User: active, Renote: &model.Note{User: gone}}, nil), "the renote target's author")
	assert.False(t, HasSuspendedAuthor(&model.Note{User: goneRemote}, nil), "a deleted remote author")
}

package emojiapplications_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/elythia-network/elythia/internal/api/emojiapplications"
	"github.com/elythia-network/elythia/internal/model"
)

// previewRows answers the preview lookups from maps and counts the calls. An
// id or name that is not in the maps has no row.
type previewRows struct {
	files              map[string]*model.DriveFile
	emojis             []*model.Emoji
	fileReads, idReads int
	nameReads          int
	err                error
}

type previewFileRows struct{ *previewRows }

func (r previewFileRows) FindByID(id string) (*model.DriveFile, error) {
	rows, err := r.FindByIDs([]string{id})
	return first(rows, err)
}

func (r previewFileRows) FindByIDs(ids []string) ([]*model.DriveFile, error) {
	r.fileReads++
	var out []*model.DriveFile
	for _, id := range ids {
		if f := r.files[id]; f != nil && r.err == nil {
			out = append(out, f)
		}
	}
	return out, r.err
}

type previewEmojiRows struct{ *previewRows }

func (r previewEmojiRows) FindByID(id string) (*model.Emoji, error) {
	rows, err := r.FindManyByIDs([]string{id})
	return first(rows, err)
}

func (r previewEmojiRows) FindByNameAndHost(name string, host *string) (*model.Emoji, error) {
	r.nameReads++
	return first(r.match(func(e *model.Emoji) bool { return e.Host != nil && *e.Host == *host && e.Name == name }))
}

func (r previewEmojiRows) FindManyByIDs(ids []string) ([]*model.Emoji, error) {
	r.idReads++
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	return r.match(func(e *model.Emoji) bool { return want[e.ID] })
}

// FindManyByKeys treats an empty host as local, like the repository.
func (r previewEmojiRows) FindManyByKeys(keys []model.EmojiKey) ([]*model.Emoji, error) {
	r.nameReads++
	want := map[model.EmojiKey]bool{}
	for _, k := range keys {
		want[k] = true
	}
	return r.match(func(e *model.Emoji) bool {
		k := model.EmojiKey{Name: e.Name}
		if e.Host != nil {
			k.Host = *e.Host
		}
		return want[k]
	})
}

func (r previewEmojiRows) match(ok func(*model.Emoji) bool) ([]*model.Emoji, error) {
	var out []*model.Emoji
	for _, e := range r.emojis {
		if r.err == nil && ok(e) {
			out = append(out, e)
		}
	}
	return out, r.err
}

func first[T any](rows []*T, err error) (*T, error) {
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	return rows[0], nil
}

func listPreviews(t *testing.T, apps []model.EmojiApplication, rows *previewRows) []string {
	t.Helper()
	h := emojiapplications.NewHandler(nil, &stubApps{rows: apps}, previewFileRows{rows})
	h.SetEmojiLookup(previewEmojiRows{rows})
	rec := doPost(h.ListMine, `{}`, alice)
	require.Equal(t, http.StatusOK, rec.Code)
	var body []struct {
		ID      string
		Preview struct{ URL, State string }
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	out := []string{}
	for _, b := range body {
		out = append(out, b.ID+" "+b.Preview.State+" "+b.Preview.URL)
	}
	return out
}

// 申請の一覧は、ファイル・承認後の絵文字・リモートの絵文字を、件数によらず1回ずつで
// 引く (#4587)。消えたものは消えたと、引けなかったものは確認できなかったと返す。
func TestListMine_PreviewLookupsDoNotGrowWithApplications(t *testing.T) {
	seed := func(n int) ([]model.EmojiApplication, *previewRows, []string, []string) {
		rows := &previewRows{files: map[string]*model.DriveFile{}}
		var apps []model.EmojiApplication
		var want, unknown []string
		add := func(app model.EmojiApplication, state string) {
			apps = append(apps, app)
			want = append(want, app.ID+" "+state)
			unknown = append(unknown, app.ID+" unknown ")
		}
		for i := range n {
			s := fmt.Sprint(i)
			rows.files["f"+s] = &model.DriveFile{ID: "f" + s, URL: "file" + s}
			rows.emojis = append(rows.emojis,
				&model.Emoji{ID: "e" + s, Name: "same", PublicURL: "local" + s},
				&model.Emoji{ID: "r" + s, Name: "same", Host: strp("h" + s), PublicURL: "remote" + s},
			)
			add(model.EmojiApplication{ID: "own" + s, Status: "pending", FileID: strp("f" + s)}, "available file"+s)
			add(model.EmojiApplication{ID: "ok" + s, Status: "approved", EmojiID: strp("e" + s)}, "available local"+s)
			add(model.EmojiApplication{ID: "rem" + s, Status: "pending", RemoteName: strp("same"), RemoteHost: strp("h" + s)}, "available remote"+s)
			add(model.EmojiApplication{ID: "own-gone" + s, Status: "pending", FileID: strp("gone")}, "sourceGone ")
			add(model.EmojiApplication{ID: "ok-gone" + s, Status: "approved", EmojiID: strp("gone")}, "approvedEmojiGone ")
			add(model.EmojiApplication{ID: "rem-gone" + s, Status: "pending", RemoteName: strp("gone"), RemoteHost: strp("h" + s)}, "sourceGone ")
		}
		return apps, rows, want, unknown
	}
	for _, n := range []int{1, 5} {
		apps, rows, want, unknown := seed(n)
		assert.Equal(t, want, listPreviews(t, apps, rows))
		assert.Equal(t, [3]int{1, 1, 1}, [3]int{rows.fileReads, rows.idReads, rows.nameReads}, "%d組", n)

		rows.err = errors.New("db down")
		assert.Equal(t, unknown, listPreviews(t, apps, rows), "引けなかったことを、消えたと返さない")
	}

	// 1件も無ければ引かない。
	rows := &previewRows{}
	assert.Empty(t, listPreviews(t, nil, rows))
	assert.Zero(t, rows.fileReads+rows.idReads+rows.nameReads)
}

// ホストが空の行は、同名のローカルの絵文字を出さない。
func TestListMine_EmptyRemoteHostIsNotTheLocalEmoji(t *testing.T) {
	rows := &previewRows{emojis: []*model.Emoji{{ID: "e1", Name: "same", PublicURL: "local"}}}
	got := listPreviews(t, []model.EmojiApplication{
		{ID: "a", Status: "pending", RemoteName: strp("same"), RemoteHost: strp("")},
	}, rows)
	assert.Equal(t, []string{"a sourceGone "}, got)
}

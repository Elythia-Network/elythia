package federation_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// #4622: an edit that removed the text clears it, while an Update that does not
// say so, or that would leave an empty note, keeps the stored text.
func TestUpdateRemoteNote_ClearsRemovedText(t *testing.T) {
	const image = `, "attachment": [{"type":"Document","mediaType":"image/png","url":"https://remote.example/a.png"}]`
	const oldText = "old #kept"
	for _, tt := range []struct {
		name    string
		fields  string
		prepare func(*model.Note)
		cleared bool
	}{
		{name: "attachment", fields: `"content": ""` + image, cleared: true},
		{name: "empty paragraph", fields: `"content": "<p></p>"` + image, cleared: true},
		{name: "cw", fields: `"content": "", "summary": "cw"`, cleared: true},
		{name: "poll", fields: `"content": ""`, prepare: func(n *model.Note) { n.HasPoll = true }, cleared: true},
		{name: "quote", fields: `"content": ""`, prepare: func(n *model.Note) { q := "quoted"; n.RenoteID = &q }, cleared: true},
		{name: "nothing else", fields: `"content": ""`},
		{name: "no content", fields: `"sensitive": false` + image},
		{name: "null content", fields: `"content": null` + image},
		{name: "content of another type", fields: `"content": ["x"]` + image},
		{name: "unread source", fields: `"content": "", "source": {"content":"**x**","mediaType":"text/markdown"}` + image},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r, noteRepo, n := editedAtFixture(t, time.Now().Add(-time.Hour).UTC(), oldText, nil)
			n.Tags = model.StringArray{"kept"}
			if tt.prepare != nil {
				tt.prepare(n)
			}
			body := []byte(`{"id": "https://remote.example/notes/edited-at", "type": "Note",
				"attributedTo": "https://remote.example/users/alice", ` + tt.fields + `}`)

			got, err := r.UpdateRemoteNote(body, "")
			require.NoError(t, err)
			if !tt.cleared {
				require.NotNil(t, got.Text)
				assert.Equal(t, oldText, *got.Text)
				assert.Equal(t, []string{"kept"}, []string(got.Tags))
				return
			}
			assert.Nil(t, got.Text)
			assert.Empty(t, got.Tags)
			assert.NotNil(t, got.UpdatedAt, "本文が変わったので編集として数える")
			require.Len(t, noteRepo.UpdateFieldsCalls, 1)
			written, ok := noteRepo.UpdateFieldsCalls[0]["text"]
			assert.True(t, ok)
			assert.Nil(t, written)
		})
	}
}

// #4622: the checks read the note as it will be, so a word in the removed text
// does not drop the edit that removes it.
func TestUpdateRemoteNote_ChecksTheNoteWithoutTheRemovedText(t *testing.T) {
	r, noteRepo, _ := newProhibitedWordsUpdateResolver(t, []string{"original"})
	body := `{"id":"https://remote.example/notes/n1","type":"Note",
		"attributedTo":"https://remote.example/users/alice","content":"","summary":"cw"}`
	_, err := r.UpdateRemoteNote([]byte(body), "")
	require.NoError(t, err)
	assert.Nil(t, noteRepo.Notes["n1"].Text)
}

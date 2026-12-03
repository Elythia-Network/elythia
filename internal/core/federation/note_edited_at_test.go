package federation_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
)

// editedAtFixture builds a resolver with one stored remote note created at
// created, and returns the note so tests can read what UpdateRemoteNote wrote.
func editedAtFixture(t *testing.T, created time.Time, text string, updatedAt *time.Time) (*federation.Resolver, *testutil.MockNoteRepository, *model.Note) {
	t.Helper()
	repo := testutil.NewMockUserRepository()
	noteRepo := testutil.NewMockNoteRepository()
	urls := activitypub.NewURLBuilder("https://example.com")
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	r := federation.NewResolverNilDeps(repo, noteRepo, urls, &stubFetcher{body: []byte(sampleActor)}, idGen)

	host := "remote.example"
	uri := "https://remote.example/notes/edited-at"
	n := &model.Note{
		ID:        idGen.Generate(created),
		UserID:    "remote-alice",
		UserHost:  &host,
		URI:       &uri,
		Text:      &text,
		Mentions:  model.StringArray{},
		UpdatedAt: updatedAt,
	}
	noteRepo.Notes[n.ID] = n
	return r, noteRepo, n
}

func editedAtUpdateBody(content, updated string) []byte {
	extra := ""
	if updated != "" {
		extra = `, "updated": "` + updated + `"`
	}
	return []byte(`{ "@context": "https://www.w3.org/ns/activitystreams",
		"id": "https://remote.example/notes/edited-at",
		"type": "Note",
		"attributedTo": "https://remote.example/users/alice",
		"content": "` + content + `"` + extra + `
	}`)
}

// #4318: an Update carrying `updated` records that time as the edit time.
func TestUpdateRemoteNote_RecordsUpdatedAsEditTime(t *testing.T) {
	created := time.Now().Add(-time.Hour).UTC()
	r, noteRepo, _ := editedAtFixture(t, created, "before", nil)
	edited := created.Add(10 * time.Minute).Truncate(time.Millisecond)

	got, err := r.UpdateRemoteNote(editedAtUpdateBody("after", edited.Format(time.RFC3339Nano)), "")
	require.NoError(t, err)
	require.NotNil(t, got.UpdatedAt, "updated の日時を編集日時として持つ")
	assert.True(t, edited.Equal(*got.UpdatedAt), "got %v want %v", got.UpdatedAt, edited)
	require.NotNil(t, got.Text)
	assert.Equal(t, "after", *got.Text)
	require.Len(t, noteRepo.UpdateFieldsCalls, 1)
	assert.Equal(t, *got.UpdatedAt, noteRepo.UpdateFieldsCalls[0]["updatedAt"], "DB にも書く")
}

// #4318: an Update whose `updated` is older than the stored edit time is a
// reordered delivery, so it must not overwrite the newer text.
func TestUpdateRemoteNote_IgnoresOlderUpdated(t *testing.T) {
	created := time.Now().Add(-time.Hour).UTC()
	stored := created.Add(20 * time.Minute).Truncate(time.Millisecond)
	r, noteRepo, _ := editedAtFixture(t, created, "newest", &stored)

	got, err := r.UpdateRemoteNote(editedAtUpdateBody("stale", stored.Add(-5*time.Minute).Format(time.RFC3339Nano)), "")
	require.NoError(t, err)
	require.NotNil(t, got.Text)
	assert.Equal(t, "newest", *got.Text, "古い版で本文を上書きしない")
	assert.True(t, stored.Equal(*got.UpdatedAt))
	assert.Empty(t, noteRepo.UpdateFieldsCalls, "何も書かない")
}

// #4318: an Update re-sent with the same `updated` (Mastodon keeps it when it
// re-delivers an edited post, and its `updated` has one-second precision) is
// still applied.
func TestUpdateRemoteNote_AppliesSameUpdated(t *testing.T) {
	created := time.Now().Add(-time.Hour).UTC()
	stored := created.Add(20 * time.Minute).Truncate(time.Second)
	r, noteRepo, _ := editedAtFixture(t, created, "first", &stored)

	got, err := r.UpdateRemoteNote(editedAtUpdateBody("second", stored.Format(time.RFC3339)), "")
	require.NoError(t, err)
	require.NotNil(t, got.Text)
	assert.Equal(t, "second", *got.Text, "同じ日時の Update は反映する")
	assert.True(t, stored.Equal(*got.UpdatedAt))
	require.Len(t, noteRepo.UpdateFieldsCalls, 1, "DB にも書く")
}

// staleReadNoteRepo returns an older copy of the note on read, standing in for
// a concurrent worker that wrote a newer edit between this worker's read and
// its write.
type staleReadNoteRepo struct {
	*testutil.MockNoteRepository
	stale *model.Note
}

func (s *staleReadNoteRepo) FindByURI(string) (*model.Note, error) {
	c := *s.stale
	return &c, nil
}

// #4318: when a newer edit is written between the read and the write, the
// older edit must not overwrite it.
func TestUpdateRemoteNote_OlderEditLosesRaceToNewerWrite(t *testing.T) {
	created := time.Now().Add(-time.Hour).UTC()
	_, noteRepo, stored := editedAtFixture(t, created, "before", nil)
	stale := *stored

	newer := created.Add(30 * time.Minute).Truncate(time.Millisecond)
	newerText := "newer"
	stored.Text = &newerText
	stored.UpdatedAt = &newer

	repo := &staleReadNoteRepo{MockNoteRepository: noteRepo, stale: &stale}
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	r := federation.NewResolverNilDeps(testutil.NewMockUserRepository(), repo, activitypub.NewURLBuilder("https://example.com"), &stubFetcher{body: []byte(sampleActor)}, idGen)

	got, err := r.UpdateRemoteNote(editedAtUpdateBody("older", newer.Add(-10*time.Minute).Format(time.RFC3339Nano)), "")
	require.NoError(t, err)
	assert.Nil(t, got.UpdatedAt, "書けなかった編集日時を返さない (後ろの処理を続けない)")
	assert.Equal(t, "newer", *stored.Text, "先に書かれた新しい版を上書きしない")
	assert.True(t, newer.Equal(*stored.UpdatedAt))
	assert.Empty(t, noteRepo.UpdateFieldsCalls)
}

// #4318: without `updated`, the edit time is the receive time, but only when
// the text, CW or attachments changed. Updates that only refresh side data
// (quote approvals, #3234) carry no `updated` and must not mark the note edited.
func TestUpdateRemoteNote_EditTimeWithoutUpdated(t *testing.T) {
	created := time.Now().Add(-time.Hour).UTC()
	received := created.Add(30 * time.Minute)

	t.Run("text changed", func(t *testing.T) {
		r, noteRepo, _ := editedAtFixture(t, created, "before", nil)
		r.SetClock(func() time.Time { return received })
		got, err := r.UpdateRemoteNote(editedAtUpdateBody("after", ""), "")
		require.NoError(t, err)
		require.NotNil(t, got.UpdatedAt)
		assert.True(t, received.Truncate(time.Microsecond).Equal(*got.UpdatedAt))
		require.Len(t, noteRepo.UpdateFieldsCalls, 1)
		assert.Equal(t, repository.AdvanceNoteEditedAt(received.UTC().Truncate(time.Microsecond)),
			noteRepo.UpdateFieldsCalls[0]["updatedAt"], "受け取った日時は保存済みの値を戻さない形で書く")
	})
	// 保存済みの編集日時が受け取った日時より後 (`updated` は 5 分先まで受ける) でも、
	// `updated` の無い本文の変更は捨てず、編集日時も戻さない。
	t.Run("stored edit time is later", func(t *testing.T) {
		later := received.Add(3 * time.Minute)
		r, noteRepo, _ := editedAtFixture(t, created, "before", &later)
		r.SetClock(func() time.Time { return received })
		got, err := r.UpdateRemoteNote(editedAtUpdateBody("after", ""), "")
		require.NoError(t, err)
		require.NotNil(t, got.Text)
		assert.Equal(t, "after", *got.Text)
		require.Len(t, noteRepo.UpdateFieldsCalls, 1, "本文の変更を書く")
		assert.True(t, later.Equal(*got.UpdatedAt), "編集日時を戻さない")
	})
	t.Run("nothing changed", func(t *testing.T) {
		r, noteRepo, _ := editedAtFixture(t, created, "same", nil)
		r.SetClock(func() time.Time { return received })
		got, err := r.UpdateRemoteNote(editedAtUpdateBody("same", ""), "")
		require.NoError(t, err)
		assert.Nil(t, got.UpdatedAt, "中身が同じなら編集として数えない")
		for _, f := range noteRepo.UpdateFieldsCalls {
			assert.NotContains(t, f, "updatedAt")
		}
	})
}

// #4318: an `updated` that is not after the note's creation time is not an
// edit (some implementations always copy `published` into it).
func TestUpdateRemoteNote_UpdatedNotAfterCreationIsNotAnEdit(t *testing.T) {
	created := time.Now().Add(-time.Hour).UTC().Truncate(time.Millisecond)
	r, _, _ := editedAtFixture(t, created, "same", nil)

	got, err := r.UpdateRemoteNote(editedAtUpdateBody("same", created.Format(time.RFC3339Nano)), "")
	require.NoError(t, err)
	assert.Nil(t, got.UpdatedAt)
}

// #4318: the note ID keeps only milliseconds, so an `updated` within the same
// millisecond as the creation time is not after it.
func TestUpdateRemoteNote_UpdatedWithinCreationMillisecondIsNotAnEdit(t *testing.T) {
	created := time.Now().Add(-time.Hour).UTC().Truncate(time.Millisecond)
	r, _, _ := editedAtFixture(t, created, "same", nil)

	got, err := r.UpdateRemoteNote(editedAtUpdateBody("same", created.Add(456*time.Microsecond).Format(time.RFC3339Nano)), "")
	require.NoError(t, err)
	assert.Nil(t, got.UpdatedAt)
}

// #4318: an `updated` copied from a `published` that has microseconds is not an
// edit, although the time in the note ID only keeps milliseconds.
func TestUpdateRemoteNote_UpdatedCopiedFromMicrosecondPublished(t *testing.T) {
	published := time.Now().Add(-time.Hour).UTC().Truncate(time.Millisecond).Add(456 * time.Microsecond)
	r, _, _ := editedAtFixture(t, published, "same", nil)
	raw := published.Format(time.RFC3339Nano)
	body := []byte(`{ "@context": "https://www.w3.org/ns/activitystreams",
		"id": "https://remote.example/notes/edited-at",
		"type": "Note",
		"attributedTo": "https://remote.example/users/alice",
		"content": "same",
		"published": "` + raw + `",
		"updated": "` + raw + `"
	}`)
	got, err := r.UpdateRemoteNote(body, "")
	require.NoError(t, err)
	assert.Nil(t, got.UpdatedAt)
}

// #4318: a note fetched after it was edited keeps its edit time, and a note
// whose `updated` equals `published` is not marked edited.
func TestIngestNote_ReadsUpdated(t *testing.T) {
	published := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Millisecond)
	micro := published.Add(456 * time.Microsecond)
	for _, tc := range []struct {
		name      string
		id        string
		published time.Time
		updated   time.Time
		want      bool
	}{
		{"edited", "ingest-edited", published, published.Add(time.Hour), true},
		{"same as published", "ingest-same", published, published, false},
		{"same as microsecond published", "ingest-micro", micro, micro, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := testutil.NewMockUserRepository()
			noteRepo := testutil.NewMockNoteRepository()
			urls := activitypub.NewURLBuilder("https://example.com")
			idGen, err := id.NewGenerator("aidx")
			require.NoError(t, err)
			r := federation.NewResolverNilDeps(repo, noteRepo, urls, &stubFetcher{body: []byte(sampleActor)}, idGen)

			body := []byte(`{ "@context": "https://www.w3.org/ns/activitystreams",
				"id": "https://remote.example/notes/` + tc.id + `",
				"type": "Note",
				"attributedTo": "https://remote.example/users/alice",
				"content": "hi",
				"published": "` + tc.published.Format(time.RFC3339Nano) + `",
				"updated": "` + tc.updated.Format(time.RFC3339Nano) + `",
				"to": ["https://www.w3.org/ns/activitystreams#Public"]
			}`)
			got, err := r.IngestNote(body)
			require.NoError(t, err)
			if !tc.want {
				assert.Nil(t, got.UpdatedAt)
				return
			}
			require.NotNil(t, got.UpdatedAt)
			assert.True(t, tc.updated.Equal(*got.UpdatedAt))
		})
	}
}

func questionBody(content, updated string) []byte {
	extra := ""
	if updated != "" {
		extra = `, "updated": "` + updated + `"`
	}
	return []byte(`{ "@context": "https://www.w3.org/ns/activitystreams",
		"id": "https://remote.example/notes/edited-at",
		"type": "Question",
		"attributedTo": "https://remote.example/users/alice",
		"content": "` + content + `",
		"oneOf": [{"type": "Note", "name": "a", "replies": {"type": "Collection", "totalItems": 1}}]` + extra + `
	}`)
}

// #4320: a poll note is federated as a Question, so its edit arrives as an
// Update(Question). The text is applied only when `updated` is newer than the
// stored edit time; vote-count Updates (no or the same `updated`) do not run
// the note ingestion.
func TestApplyQuestionEdit(t *testing.T) {
	created := time.Now().Add(-time.Hour).UTC()
	stored := created.Add(10 * time.Minute).Truncate(time.Millisecond)
	for _, tc := range []struct {
		name    string
		updated string
		want    string
	}{
		{"newer updated", stored.Add(time.Minute).Format(time.RFC3339Nano), "after"},
		{"same updated", stored.Format(time.RFC3339Nano), "before"},
		{"no updated", "", "before"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := stored
			r, _, n := editedAtFixture(t, created, "before", &s)
			require.NoError(t, r.ApplyQuestionEdit(questionBody("after", tc.updated), ""))
			require.NotNil(t, n.Text)
			assert.Equal(t, tc.want, *n.Text)
		})
	}
}

// #4320: the vote-count Update(Question) of a never-edited poll (the common
// case) does not run the note ingestion.
func TestApplyQuestionEdit_VoteUpdateOfUneditedPoll(t *testing.T) {
	r, noteRepo, n := editedAtFixture(t, time.Now().Add(-time.Hour).UTC(), "before", nil)
	require.NoError(t, r.ApplyQuestionEdit(questionBody("after", ""), ""))
	assert.Equal(t, "before", *n.Text)
	assert.Empty(t, noteRepo.UpdateFieldsCalls)
}

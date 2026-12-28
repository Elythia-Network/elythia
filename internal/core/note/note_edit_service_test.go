package note_test

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/bgwork"
	"github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
)

type recordingNoteEvents struct {
	mu     sync.Mutex
	events []string
	bodies []any
}

func (r *recordingNoteEvents) PublishToNoteStream(noteID, eventType string, body any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, noteID+":"+eventType)
	r.bodies = append(r.bodies, body)
}

type editIndexHook struct {
	mu    sync.Mutex
	calls []string
}

func (h *editIndexHook) OnNoteCreated(n *model.Note) { h.record("index", n) }
func (h *editIndexHook) OnNoteDeleted(n *model.Note) { h.record("unindex", n) }
func (h *editIndexHook) record(op string, n *model.Note) {
	h.mu.Lock()
	defer h.mu.Unlock()
	text := "<nil>"
	if n.Text != nil {
		text = *n.Text
	}
	h.calls = append(h.calls, op+":"+n.ID+":"+string(n.Visibility)+":"+text)
}
func (h *editIndexHook) snapshot() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.calls...)
}

type editHashtagHook struct{ calls int }

func (h *editHashtagHook) OnNoteCreated(*model.Note, *model.User) { h.calls++ }

func strp(s string) *string { return &s }

// plantNote stores a local note owned by alice and returns it.
func plantNote(t *testing.T, noteRepo *testutil.MockNoteRepository, n *model.Note) *model.Note {
	t.Helper()
	if n.ID == "" {
		n.ID = "n-edit"
	}
	if n.UserID == "" {
		n.UserID = "alice"
	}
	if n.Visibility == "" {
		n.Visibility = model.NoteVisibilityPublic
	}
	if n.Tags == nil {
		n.Tags = model.StringArray{}
	}
	noteRepo.Notes[n.ID] = n
	return n
}

var alice = &model.User{ID: "alice", Username: "alice", UsernameLower: "alice"}

// #4319: editing replaces the text, CW, attachments and derived columns, and
// records the edit time.
func TestEdit_ReplacesContentAndRecordsEditTime(t *testing.T) {
	svc, noteRepo, _ := newCreateService(t)
	files := testutil.NewMockDriveFileRepository()
	files.Files["f1"] = &model.DriveFile{ID: "f1", UserID: strp("alice")}
	svc.SetDriveFileRepoForTest(files)
	plantNote(t, noteRepo, &model.Note{Text: strp("before #old"), Tags: model.StringArray{"old"}})

	before := time.Now().UTC()
	got, err := svc.Edit(note.EditInput{User: alice, NoteID: "n-edit", Text: strp("  after #new :wave:  "), CW: strp("cw"), FileIDs: []string{"f1"}})
	require.NoError(t, err)

	require.NotNil(t, got.Text)
	assert.Equal(t, "after #new :wave:", *got.Text, "作成と同じく前後の空白を削る")
	require.Len(t, noteRepo.UpdateFieldsCalls, 1)
	f := noteRepo.UpdateFieldsCalls[0]
	assert.Equal(t, got.Text, f["text"])
	assert.Equal(t, strp("cw"), f["cw"])
	assert.Equal(t, model.StringArray{"f1"}, f["fileIds"])
	assert.Equal(t, model.StringArray{"new"}, f["tags"])
	assert.Equal(t, model.StringArray{"wave"}, f["emojis"])
	require.NotNil(t, got.UpdatedAt)
	assert.False(t, got.UpdatedAt.Before(before.Truncate(time.Microsecond)))
	assert.Equal(t, repository.AdvanceLocalNoteEditedAt(*got.UpdatedAt), f["updatedAt"], "編集日時は前の値より必ず進める形で書く")
	assert.NotContains(t, f, "visibility", "公開範囲は変えない")
}

// #4319: only the author can edit, and only a local note.
func TestEdit_RejectsOtherUsersAndRemoteNotes(t *testing.T) {
	svc, noteRepo, _ := newCreateService(t)
	plantNote(t, noteRepo, &model.Note{ID: "n-bob", UserID: "bob", Text: strp("x")})
	host := "remote.example"
	plantNote(t, noteRepo, &model.Note{ID: "n-remote", UserHost: &host, Text: strp("x")})

	_, err := svc.Edit(note.EditInput{User: alice, NoteID: "n-bob", Text: strp("y")})
	require.ErrorIs(t, err, note.ErrNoteAccessDenied)
	_, err = svc.Edit(note.EditInput{User: alice, NoteID: "n-remote", Text: strp("y")})
	require.ErrorIs(t, err, note.ErrNoteAccessDenied)
	_, err = svc.Edit(note.EditInput{User: alice, NoteID: "missing", Text: strp("y")})
	require.ErrorIs(t, err, note.ErrNoteNotFound)
	assert.Empty(t, noteRepo.UpdateFieldsCalls)
}

// #4319: a pure renote has nothing of its own to edit, a quote can be edited,
// and an edit must not leave a note (or a quote) without content.
func TestEdit_ContentRules(t *testing.T) {
	svc, noteRepo, _ := newCreateService(t)
	target := "n-target"
	plantNote(t, noteRepo, &model.Note{ID: "n-renote", RenoteID: &target})
	plantNote(t, noteRepo, &model.Note{ID: "n-quote", RenoteID: &target, Text: strp("quote")})
	plantNote(t, noteRepo, &model.Note{ID: "n-plain", Text: strp("plain")})
	plantNote(t, noteRepo, &model.Note{ID: "n-poll", Text: strp("poll"), HasPoll: true})

	_, err := svc.Edit(note.EditInput{User: alice, NoteID: "n-renote", Text: strp("y")})
	require.ErrorIs(t, err, note.ErrCannotEditPureRenote)

	_, err = svc.Edit(note.EditInput{User: alice, NoteID: "n-quote", Text: strp("edited quote")})
	require.NoError(t, err)
	_, err = svc.Edit(note.EditInput{User: alice, NoteID: "n-quote", Text: strp("   ")})
	require.ErrorIs(t, err, note.ErrNoteContentRequired, "引用を中身の無いリノートにしない")

	_, err = svc.Edit(note.EditInput{User: alice, NoteID: "n-plain"})
	require.ErrorIs(t, err, note.ErrNoteContentRequired)

	_, err = svc.Edit(note.EditInput{User: alice, NoteID: "n-poll"})
	require.NoError(t, err, "投票があれば本文を消せる")
}

// #4319: the same checks as notes/create apply to the new content.
func TestEdit_AppliesCreateChecks(t *testing.T) {
	svc, noteRepo, _ := newCreateService(t)
	metaRepo := testutil.NewMockMetaRepository()
	metaRepo.Meta = &model.Meta{ID: "m1", ProhibitedWords: []string{"badword"}, SensitiveWords: []string{"spoiler"}}
	svc.SetMetaRepoForTest(metaRepo)
	files := testutil.NewMockDriveFileRepository()
	files.Files["bobs"] = &model.DriveFile{ID: "bobs", UserID: strp("bob")}
	svc.SetDriveFileRepoForTest(files)
	withMentionableUsers(svc, 3)
	svc.SetRolePolicyProvider(&stubRolePolicies{byUser: map[string]map[string]any{"alice": {"mentionLimit": 2}}})
	plantNote(t, noteRepo, &model.Note{Text: strp("before")})

	_, err := svc.Edit(note.EditInput{User: alice, NoteID: "n-edit", Text: strp("a badword")})
	require.ErrorIs(t, err, note.ErrContainsProhibitedWords)
	_, err = svc.Edit(note.EditInput{User: alice, NoteID: "n-edit", Text: strp("x"), FileIDs: []string{"bobs"}})
	require.ErrorIs(t, err, note.ErrNoSuchFile, "他人のファイルは貼れない")
	_, err = svc.Edit(note.EditInput{User: alice, NoteID: "n-edit", Text: strp("@user0 @user1 @user2")})
	require.ErrorIs(t, err, note.ErrContainsTooManyMentions)
	assert.Empty(t, noteRepo.UpdateFieldsCalls)

	got, err := svc.Edit(note.EditInput{User: alice, NoteID: "n-edit", Text: strp("a spoiler")})
	require.NoError(t, err)
	assert.Equal(t, model.NoteVisibilityHome, got.Visibility, "センシティブワードで public を home にする")
	require.Len(t, noteRepo.UpdateFieldsCalls, 1)
	assert.Equal(t, model.NoteVisibilityHome, noteRepo.UpdateFieldsCalls[0]["visibility"])
}

// #4319: mentions are rebuilt from the new text, keeping the implicit ones
// (the reply target's author), and viewers are told about the edit.
func TestEdit_RebuildsMentionsAndPublishesEvent(t *testing.T) {
	svc, noteRepo, _ := newCreateService(t)
	withMentionableUsers(svc, 2)
	events := &recordingNoteEvents{}
	svc.SetNoteEventPublisher(events)
	tags := &editHashtagHook{}
	svc.SetHashtagHook(tags)
	plantNote(t, noteRepo, &model.Note{ID: "n-parent", UserID: "carol", Text: strp("parent")})
	parent := "n-parent"
	plantNote(t, noteRepo, &model.Note{ReplyID: &parent, Text: strp("@user0 hi"), Mentions: model.StringArray{"id-user0", "carol"}})

	_, err := svc.Edit(note.EditInput{User: alice, NoteID: "n-edit", Text: strp("@user1 hi #tag")})
	require.NoError(t, err)
	require.Len(t, noteRepo.UpdateFieldsCalls, 1)
	assert.ElementsMatch(t, []string{"id-user1", "carol"}, []string(noteRepo.UpdateFieldsCalls[0]["mentions"].(model.StringArray)))
	assert.Equal(t, []string{"n-edit:edited"}, events.events)
	body, ok := events.bodies[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, []string{"updatedAt"}, mapKeys(body), "本文は載せない")
	assert.Equal(t, 1, tags.calls, "タグが変わったので集計する")

	_, err = svc.Edit(note.EditInput{User: alice, NoteID: "n-edit", Text: strp("@user1 again #tag")})
	require.NoError(t, err)
	assert.Equal(t, 1, tags.calls, "タグが変わらなければ集計しない")
}

func mapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// #4319: a silenced user (canPublicNote=false) cannot keep a public note
// public by editing it, the same narrowing notes/create applies.
func TestEdit_SilencedUserDemotesPublicNote(t *testing.T) {
	svc, noteRepo, _ := newCreateService(t)
	svc.SetSilencingProviderForTest(&silencingStub{silenced: true})
	plantNote(t, noteRepo, &model.Note{Text: strp("before")})

	got, err := svc.Edit(note.EditInput{User: alice, NoteID: "n-edit", Text: strp("after")})
	require.NoError(t, err)
	assert.Equal(t, model.NoteVisibilityHome, got.Visibility)
	assert.Equal(t, model.NoteVisibilityHome, noteRepo.UpdateFieldsCalls[0]["visibility"])
}

// #4319: the search document is removed before it is put back from the
// database, so a note whose text and CW were removed (which the index skips)
// does not stay findable by its old text.
func TestEdit_ReindexesFromDatabase(t *testing.T) {
	repo := &laterReadRepo{MockNoteRepository: testutil.NewMockNoteRepository(), later: "written by a later edit"}
	svc := newEditServiceWithRepo(t, repo)
	bg := bgwork.New()
	svc.SetBackgroundForTest(bg)
	index := &editIndexHook{}
	svc.SetIndexHook(index)
	files := testutil.NewMockDriveFileRepository()
	files.Files["f1"] = &model.DriveFile{ID: "f1", UserID: strp("alice")}
	svc.SetDriveFileRepoForTest(files)
	plantNote(t, repo.MockNoteRepository, &model.Note{Text: strp("regret")})

	_, err := svc.Edit(note.EditInput{User: alice, NoteID: "n-edit", FileIDs: []string{"f1"}})
	require.NoError(t, err)
	waitBackground(t, bg)
	assert.Equal(t, []string{
		"unindex:n-edit:public:written by a later edit",
		"index:n-edit:public:written by a later edit",
	}, index.snapshot(), "外してから、DB にある今の値で入れ直す")
}

// laterReadRepo returns the planted note on the first primary read and a copy
// with another text after that, standing in for the database as a later edit
// left it. Its replica reads (FindByID) see nothing, so a read that goes to the
// replica fails the test.
type laterReadRepo struct {
	*testutil.MockNoteRepository
	later string
	reads int
}

func (r *laterReadRepo) FindByIDWithUserOnPrimary(id string) (*model.Note, error) {
	r.reads++
	n, err := r.MockNoteRepository.FindByIDWithUserOnPrimary(id)
	if err != nil || r.reads == 1 {
		return n, err
	}
	c := *n
	c.Text = &r.later
	return &c, nil
}

func waitBackground(t *testing.T, bg *bgwork.Group) {
	t.Helper()
	require.Eventually(t, func() bool { return bg.Running() == 0 }, time.Second, time.Millisecond)
}

// goneAfterReadRepo returns the note on the first read and not found after
// that, standing in for a note deleted while it was being edited.
type goneAfterReadRepo struct {
	*testutil.MockNoteRepository
	reads int
	wrote bool
}

func (r *goneAfterReadRepo) FindByIDWithUserOnPrimary(id string) (*model.Note, error) {
	r.reads++
	if r.reads > 1 {
		return nil, testutil.ErrNotFound
	}
	return r.MockNoteRepository.FindByIDWithUserOnPrimary(id)
}

func (r *goneAfterReadRepo) UpdateFieldsIfExists(id string, f map[string]any) (bool, error) {
	if !r.wrote {
		return false, nil
	}
	return r.MockNoteRepository.UpdateFieldsIfExists(id, f)
}

// #4319: an edit of a note deleted after it was read reports the note as not
// found, and a note deleted before it is reindexed is only removed from the
// index.
func TestEdit_NoteDeletedWhileEditing(t *testing.T) {
	t.Run("before the write", func(t *testing.T) {
		repo := &goneAfterReadRepo{MockNoteRepository: testutil.NewMockNoteRepository()}
		plantNote(t, repo.MockNoteRepository, &model.Note{Text: strp("x")})
		svc := newEditServiceWithRepo(t, repo)
		events := &recordingNoteEvents{}
		svc.SetNoteEventPublisher(events)
		_, err := svc.Edit(note.EditInput{User: alice, NoteID: "n-edit", Text: strp("y")})
		require.ErrorIs(t, err, note.ErrNoteNotFound)
		assert.Empty(t, events.events, "書けなかった編集は知らせない")
	})
	t.Run("before the reindex", func(t *testing.T) {
		repo := &goneAfterReadRepo{MockNoteRepository: testutil.NewMockNoteRepository(), wrote: true}
		plantNote(t, repo.MockNoteRepository, &model.Note{Text: strp("x")})
		svc := newEditServiceWithRepo(t, repo)
		bg := bgwork.New()
		svc.SetBackgroundForTest(bg)
		index := &editIndexHook{}
		svc.SetIndexHook(index)
		_, err := svc.Edit(note.EditInput{User: alice, NoteID: "n-edit", Text: strp("y")})
		require.NoError(t, err)
		waitBackground(t, bg)
		assert.Equal(t, []string{"unindex:n-edit:public:<nil>"}, index.snapshot(), "消えたノートは外すだけ")
	})
}

func newEditServiceWithRepo(t *testing.T, repo repository.NoteRepository) *note.CreateService {
	t.Helper()
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	return note.NewCreateService(repo, testutil.NewMockPollRepository(), idGen, nil, nil, nil, nil, nil, nil, nil)
}

func (r *laterReadRepo) FindByID(string) (*model.Note, error) { return nil, testutil.ErrNotFound }

// laggingReplicaEditRepo answers replica reads as a replica that has not
// copied the note yet; the primary reads see it.
type laggingReplicaEditRepo struct{ *testutil.MockNoteRepository }

func (*laggingReplicaEditRepo) FindByID(string) (*model.Note, error) {
	return nil, testutil.ErrNotFound
}

// #4319: an edit right after the note was created reads the primary, so a
// replica that has not copied the note yet does not make it "not found".
func TestEdit_ReadsPrimary(t *testing.T) {
	repo := &laggingReplicaEditRepo{testutil.NewMockNoteRepository()}
	plantNote(t, repo.MockNoteRepository, &model.Note{Text: strp("x")})
	svc := newEditServiceWithRepo(t, repo)
	_, err := svc.Edit(note.EditInput{User: alice, NoteID: "n-edit", Text: strp("y")})
	require.NoError(t, err)
}

type editFederationRecorder struct {
	mu     sync.Mutex
	texts  []string
	before []note.EditedFrom
}

func (r *editFederationRecorder) OnNoteEdited(n *model.Note, _ *model.User, before note.EditedFrom) {
	r.mu.Lock()
	defer r.mu.Unlock()
	text := "<nil>"
	if n.Text != nil {
		text = *n.Text
	}
	r.texts = append(r.texts, n.ID+":"+text)
	r.before = append(r.before, before)
}

// #4320: the edit is federated with the note as the primary holds it, and not
// for users whose federation is pending or off, nor for local-only notes.
func TestEdit_FederatesTheStoredNote(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    model.FederationStatus
		localOnly bool
		want      []string
	}{
		{"federating", model.FederationStatusOn, false, []string{"n-edit:written by a later edit"}},
		{"pending", model.FederationStatusPending, false, nil},
		{"off", model.FederationStatusOff, false, nil},
		{"local only", model.FederationStatusOn, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &laterReadRepo{MockNoteRepository: testutil.NewMockNoteRepository(), later: "written by a later edit"}
			plantNote(t, repo.MockNoteRepository, &model.Note{Text: strp("x"), LocalOnly: tc.localOnly, Mentions: model.StringArray{"bob"}})
			svc := newEditServiceWithRepo(t, repo)
			bg := bgwork.New()
			svc.SetBackgroundForTest(bg)
			fed := &editFederationRecorder{}
			svc.SetEditFederationHook(fed)
			user := *alice
			user.FederationStatus = tc.status
			_, err := svc.Edit(note.EditInput{User: &user, NoteID: "n-edit", Text: strp("y")})
			require.NoError(t, err)
			waitBackground(t, bg)
			assert.Equal(t, tc.want, fed.texts)
			if len(fed.before) > 0 {
				assert.Equal(t, note.EditedFrom{Mentions: []string{"bob"}, Visibility: model.NoteVisibilityPublic}, fed.before[0], "編集前の宛先を渡す")
			}
		})
	}
}

// failingUserReads and failingPrimaryReads fail the first reads with err, after
// skipping the ones the edit itself makes.
type failingUserReads struct {
	*testutil.MockUserRepository
	failures, reads int
	err             error
}

func (r *failingUserReads) FindByID(id string) (*model.User, error) {
	if r.reads++; r.reads <= r.failures {
		return nil, r.err
	}
	return r.MockUserRepository.FindByID(id)
}

type failingPrimaryReads struct {
	*testutil.MockNoteRepository
	skip, failures, reads int
	err                   error
}

func (r *failingPrimaryReads) FindByIDWithUserOnPrimary(id string) (*model.Note, error) {
	if r.reads++; r.reads > r.skip && r.reads <= r.skip+r.failures {
		return nil, r.err
	}
	return r.MockNoteRepository.FindByIDWithUserOnPrimary(id)
}

// #4637: an edit is federated although the first reads before the delivery
// fail. A missing row is not read again.
func TestEdit_RetriesTheReadsBeforeFederating(t *testing.T) {
	t.Cleanup(note.SetEditReadRetryDelays(time.Millisecond, time.Millisecond))
	for _, tc := range []struct {
		name                         string
		userFailures, noteFailures   int
		err                          error
		federated                    bool
		wantUserReads, wantNoteReads int
	}{
		{"works", 0, 0, assert.AnError, true, 1, 3},
		{"author recovers", 2, 0, assert.AnError, true, 3, 3},
		{"author keeps failing", 3, 0, assert.AnError, false, 3, 2},
		{"author is gone", 1, 0, repository.ErrNotFound, false, 1, 2},
		{"note recovers", 0, 2, assert.AnError, true, 1, 5},
		{"note keeps failing", 0, 3, assert.AnError, false, 1, 5},
		{"note is gone", 0, 1, repository.ErrNotFound, false, 1, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// 最初の 2 回は、編集そのものがノートを読む (対象と、書いた後の編集日時)。
			notes := &failingPrimaryReads{MockNoteRepository: testutil.NewMockNoteRepository(), skip: 2, failures: tc.noteFailures, err: tc.err}
			users := &failingUserReads{MockUserRepository: testutil.NewMockUserRepository(), failures: tc.userFailures, err: tc.err}
			users.Users["alice"] = alice
			plantNote(t, notes.MockNoteRepository, &model.Note{Text: strp("x")})
			svc := newEditServiceWithRepo(t, notes)
			svc.SetUserRepo(users)
			bg := bgwork.New()
			svc.SetBackgroundForTest(bg)
			fed := &editFederationRecorder{}
			svc.SetEditFederationHook(fed)
			_, err := svc.Edit(note.EditInput{User: alice, NoteID: "n-edit", Text: strp("y")})
			require.NoError(t, err)
			waitBackground(t, bg)
			assert.Equal(t, tc.federated, len(fed.texts) == 1)
			assert.Equal(t, tc.wantUserReads, users.reads)
			assert.Equal(t, tc.wantNoteReads, notes.reads)
		})
	}
}

// #4320: the federation status is read from the database at delivery time,
// not from the request, like notes/create reads the locked row.
func TestEdit_FederationStatusFromDatabase(t *testing.T) {
	svc, noteRepo, _ := newCreateService(t)
	users := testutil.NewMockUserRepository()
	stored := *alice
	stored.FederationStatus = model.FederationStatusOff
	users.Users["alice"] = &stored
	svc.SetUserRepo(users)
	bg := bgwork.New()
	svc.SetBackgroundForTest(bg)
	fed := &editFederationRecorder{}
	svc.SetEditFederationHook(fed)
	plantNote(t, noteRepo, &model.Note{Text: strp("x")})

	requestUser := *alice
	requestUser.FederationStatus = model.FederationStatusOn
	_, err := svc.Edit(note.EditInput{User: &requestUser, NoteID: "n-edit", Text: strp("y")})
	require.NoError(t, err)
	waitBackground(t, bg)
	assert.Empty(t, fed.texts, "DB で連合をオフにした利用者の編集は配らない")
}

// #4320: the stream carries the stored edit time in UTC (a time read from the
// database comes in the session's time zone) and only when it is later than
// this edit's time, so a stale read does not move it back.
func TestEdit_StreamEditTimeFromStoredValue(t *testing.T) {
	jst := time.FixedZone("JST", 9*60*60)
	for _, tc := range []struct {
		name   string
		stored time.Time
		later  bool
	}{
		{"stored later in another zone", time.Now().Add(time.Hour).In(jst).Truncate(time.Millisecond), true},
		{"stored earlier", time.Now().Add(-time.Hour).UTC().Truncate(time.Millisecond), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, noteRepo, _ := newCreateService(t)
			events := &recordingNoteEvents{}
			svc.SetNoteEventPublisher(events)
			stored := tc.stored
			plantNote(t, noteRepo, &model.Note{Text: strp("x"), UpdatedAt: &stored})
			before := time.Now().UTC()
			_, err := svc.Edit(note.EditInput{User: alice, NoteID: "n-edit", Text: strp("y")})
			require.NoError(t, err)
			require.Len(t, events.bodies, 1)
			got := events.bodies[0].(map[string]any)["updatedAt"].(string)
			if tc.later {
				assert.Equal(t, stored.UTC().Format("2006-01-02T15:04:05.000Z"), got, "保存した値を UTC で出す")
				return
			}
			parsed, err := time.Parse("2006-01-02T15:04:05.000Z", got)
			require.NoError(t, err)
			assert.False(t, parsed.Before(before.Truncate(time.Millisecond)), "読み直した古い値に戻さない: %s", got)
		})
	}
}

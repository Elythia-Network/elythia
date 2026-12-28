package federation_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	corechat "github.com/elythia-network/elythia/internal/core/chat"
	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

type chatAttachmentEnv struct {
	processor *federation.Processor
	resolver  *federation.Resolver
	users     *testutil.MockUserRepository
	chats     *testutil.MockChatRepository
	files     *testutil.MockDriveFileRepository
	emojis    *testutil.MockEmojiRepository
}

// newChatAttachmentEnv wires the processor to the real chat service. bob is a
// local user and the owner of the local room "room1", which alice (remote) is
// a member of.
func newChatAttachmentEnv(t *testing.T) *chatAttachmentEnv {
	t.Helper()
	host, uri, inbox := "remote.example", "https://remote.example/users/alice", "https://remote.example/users/alice/inbox"
	users := testutil.NewMockUserRepository()
	users.Users["bob"] = &model.User{ID: "bob", Username: "bob", ChatScope: "everyone"}
	users.Users["alice"] = &model.User{ID: "alice", Username: "alice", Host: &host, URI: &uri, Inbox: &inbox}
	notes := testutil.NewMockNoteRepository()
	urls := activitypub.NewURLBuilder("https://example.com")
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	resolver := federation.NewResolverNilDeps(users, notes, urls, &stubFetcher{body: []byte(aliceActor)}, idGen)
	files := testutil.NewMockDriveFileRepository()
	resolver.SetDriveFileRepo(files)
	emojis := testutil.NewMockEmojiRepository()
	resolver.SetEmojiRepo(emojis)

	chats := testutil.NewMockChatRepository()
	require.NoError(t, chats.CreateRoom(&model.ChatRoom{ID: "room1", Name: "R", OwnerID: "bob"}))
	require.NoError(t, chats.CreateMembership(&model.ChatRoomMembership{ID: "mem1", UserID: "alice", RoomID: "room1"}))
	svc := corechat.NewService(chats, idGen, nil, nil, nil)
	svc.SetUserRepo(users)
	svc.SetAPDelivery(users, activitypub.NewRenderer(urls), urls, nil)

	p := federation.NewProcessorNilDeps(resolver, nil, nil, nil, users, notes)
	p.SetChatService(svc)
	p.SetChatRoomReceiver(svc)
	return &chatAttachmentEnv{processor: p, resolver: resolver, users: users, chats: chats, files: files, emojis: emojis}
}

// chatBodies are the forms a chat message arrives in. fields are extra JSON
// members of the message, starting with a comma.
var chatBodies = map[string]func(fields string) []byte{
	"direct": func(fields string) []byte {
		return []byte(`{"id":"https://remote.example/activities/1","type":"Create","actor":"https://remote.example/users/alice",
			"object":{"id":"https://remote.example/chat/messages/m1","type":"Note","attributedTo":"https://remote.example/users/alice",
			"to":["https://example.com/users/bob"],"_misskey_talk":true` + fields + `}}`)
	},
	"room": func(fields string) []byte {
		return []byte(`{"id":"https://remote.example/activities/1","type":"Create","actor":"https://remote.example/users/alice",
			"object":{"@context":"https://example.com/chat/rooms/room1",
			"id":"https://remote.example/chat/messages/m1","type":"Note","attributedTo":"https://remote.example/users/alice",
			"to":["https://example.com/users/bob"],"_misskey_talk":true` + fields + `}}`)
	},
	"ChatMessage": func(fields string) []byte {
		return []byte(`{"id":"https://remote.example/chat/messages/m1","type":"Misskey:ChatMessage","actor":"https://remote.example/users/alice",
			"attributedTo":"https://remote.example/users/alice","to":"https://example.com/users/bob"` + fields + `}`)
	},
}

func (e *chatAttachmentEnv) message(t *testing.T) *model.ChatMessage {
	t.Helper()
	msg, err := e.chats.FindMessageByURI("https://remote.example/chat/messages/m1")
	require.NoError(t, err)
	return msg
}

func TestProcess_Chat_StoresTheFirstAttachment(t *testing.T) {
	for form, body := range chatBodies {
		for name, tc := range map[string]struct {
			fields    string
			wantURL   string
			sensitive bool
		}{
			"file only": {fields: `,"attachment":[
				{"type":"Document","mediaType":"image/png","url":"https://remote.example/files/a.png","name":"a cat"},
				{"type":"Document","mediaType":"image/png","url":"https://remote.example/files/b.png"}]`,
				wantURL: "https://remote.example/files/a.png"},
			"single object": {fields: `,"attachment":{"type":"Image","mediaType":"image/png","url":"https://remote.example/files/a.png"}`,
				wantURL: "https://remote.example/files/a.png"},
			"skips an unusable one": {fields: `,"attachment":[1,{"type":"Link","href":"https://remote.example/"},
				{"type":"Document","mediaType":"image/png","url":"https://remote.example/files/b.png"}]`,
				wantURL: "https://remote.example/files/b.png"},
			"sensitive attachment": {fields: `,"attachment":[{"type":"Document","mediaType":"image/png","sensitive":true,"url":"https://remote.example/files/a.png"}]`,
				wantURL: "https://remote.example/files/a.png", sensitive: true},
			"sensitive message": {fields: `,"sensitive":true,"attachment":[{"type":"Document","mediaType":"image/png","url":"https://remote.example/files/a.png"}]`,
				wantURL: "https://remote.example/files/a.png", sensitive: true},
		} {
			t.Run(form+"/"+name, func(t *testing.T) {
				env := newChatAttachmentEnv(t)
				require.NoError(t, env.processor.Process(body(tc.fields)))
				msg := env.message(t)
				assert.Nil(t, msg.Text)
				require.NotNil(t, msg.FileID)
				require.Len(t, env.files.Files, 1, "only the first attachment is stored")
				f := env.files.Files[*msg.FileID]
				require.NotNil(t, f)
				assert.Equal(t, tc.wantURL, f.URL)
				assert.Equal(t, "alice", *f.UserID)
				assert.Equal(t, "remote.example", *f.UserHost)
				assert.True(t, f.IsLink)
				assert.Equal(t, tc.sensitive, f.IsSensitive)
			})
		}
	}
}

func TestProcess_Chat_MalformedAttachmentKeepsTheText(t *testing.T) {
	for form, body := range chatBodies {
		for name, attachment := range map[string]string{
			"string": `"x"`, "number": `1`, "null": `null`, "empty": `[]`,
			"bad url":  `[{"type":"Document","url":"javascript:alert(1)"}]`,
			"url type": `[{"type":"Document","url":{"a":[1]}}]`,
		} {
			t.Run(form+"/"+name, func(t *testing.T) {
				env := newChatAttachmentEnv(t)
				require.NoError(t, env.processor.Process(body(`,"content":"hello","attachment":`+attachment)))
				msg := env.message(t)
				require.NotNil(t, msg.Text)
				assert.Equal(t, "hello", *msg.Text)
				assert.Nil(t, msg.FileID)
				assert.Empty(t, env.files.Files)
			})
		}
	}
}

const chatImage = `,"attachment":[{"type":"Document","mediaType":"image/png","url":"https://remote.example/files/a.png"}]`

func TestProcess_Chat_RefusedMessageLeavesNoFile(t *testing.T) {
	for form, body := range chatBodies {
		t.Run(form, func(t *testing.T) {
			env := newChatAttachmentEnv(t)
			fetched := 0
			srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { fetched++ }))
			defer srv.Close()
			env.resolver.SetAttachmentProbeClient(srv.Client())
			env.users.Users["bob"].ChatScope = "none"
			clear(env.chats.Memberships)

			require.Error(t, env.processor.Process(body(`,"attachment":[{"type":"Document","url":"`+srv.URL+`/a.png"}]`)))
			assert.Empty(t, env.chats.Messages)
			assert.Empty(t, env.files.Files)
			assert.Zero(t, fetched)
		})
	}
}

func TestProcess_Chat_MediaSilencedHost(t *testing.T) {
	silenced := stubMediaSilenced{hosts: map[string]bool{"remote.example": true}}
	for form, body := range chatBodies {
		t.Run(form, func(t *testing.T) {
			env := newChatAttachmentEnv(t)
			env.resolver.SetMediaSilencedHostChecker(silenced)
			require.NoError(t, env.processor.Process(body(chatImage)))
			assert.True(t, env.files.Files[*env.message(t).FileID].IsSensitive)
		})
		t.Run(form+" when the file cannot be marked", func(t *testing.T) {
			env := newChatAttachmentEnv(t)
			env.resolver.SetMediaSilencedHostChecker(silenced)
			env.resolver.SetDriveFileRepo(failingUpdateDriveFiles{env.files})
			err := env.processor.Process(body(chatImage))
			require.Error(t, err)
			assert.NotErrorIs(t, err, federation.ErrUnsupportedActivity, "it is received again")
			assert.Empty(t, env.chats.Messages)
		})
	}
}

// A relay does not forward chats, and the author of what it forwards may have
// no row to own the file.
func TestProcess_Chat_RelayedMessageDoesNotStoreAFile(t *testing.T) {
	env := newChatAttachmentEnv(t)
	relayURI := "https://relay.example/actor"
	env.processor.SetRelayActorChecker(&stubRelayActorChecker{relayActorURI: relayURI})
	relay := &model.User{ID: "relay", URI: &relayURI}
	require.NoError(t, env.processor.ProcessWithSigner(chatBodies["direct"](chatImage), relay))
	assert.Nil(t, env.message(t).FileID)
	assert.Empty(t, env.files.Files)
}

// failingCreateDriveFiles fails every Create.
type failingCreateDriveFiles struct {
	*testutil.MockDriveFileRepository
}

func (failingCreateDriveFiles) Create(*model.DriveFile) error { return assert.AnError }

// Receiving the message without the file would lose it for good: a later copy
// of the message is dropped as a duplicate.
func TestProcess_Chat_UnstorableFileIsReceivedAgain(t *testing.T) {
	for form, body := range chatBodies {
		t.Run(form, func(t *testing.T) {
			env := newChatAttachmentEnv(t)
			env.resolver.SetDriveFileRepo(failingCreateDriveFiles{env.files})
			err := env.processor.Process(body(chatImage))
			require.Error(t, err)
			assert.NotErrorIs(t, err, federation.ErrUnsupportedActivity)
			assert.Empty(t, env.chats.Messages)
		})
	}
}

// The file is a link, so a server that does not serve it now does not cost the
// message its text or its attachment.
func TestProcess_Chat_KeepsAnAttachmentThatCannotBeFetched(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow.png" {
			<-release
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	defer close(release)
	for form, body := range chatBodies {
		for _, path := range []string{"/error.png", "/slow.png"} {
			t.Run(form+path, func(t *testing.T) {
				env := newChatAttachmentEnv(t)
				env.resolver.SetAttachmentProbeClient(srv.Client())
				env.resolver.SetProbeBudget(50 * time.Millisecond)
				require.NoError(t, env.processor.Process(body(`,"content":"hello","attachment":[
					{"type":"Document","mediaType":"image/png","url":"`+srv.URL+path+`"}]`)))
				msg := env.message(t)
				require.NotNil(t, msg.Text)
				assert.Equal(t, "hello", *msg.Text)
				require.NotNil(t, msg.FileID)
				assert.Equal(t, srv.URL+path, env.files.Files[*msg.FileID].URL)
			})
		}
	}
}

const chatEmoji = `,"content":"hi :blob:","tag":[{"type":"Emoji","name":":blob:","icon":{"type":"Image","url":"https://remote.example/blob.png"}}]`

// #4638: the custom emoji that came with a message are stored for the host of
// the sender.
func TestProcess_Chat_StoresTheEmoji(t *testing.T) {
	single := `,"content":"hi :blob:","tag":{"type":"Emoji","name":":blob:","icon":{"type":"Image","url":"https://remote.example/blob.png"}}`
	for form, body := range chatBodies {
		for name, fields := range map[string]string{"list": chatEmoji, "single object": single, "with an attachment": chatEmoji + chatImage} {
			t.Run(form+"/"+name, func(t *testing.T) {
				env := newChatAttachmentEnv(t)
				require.NoError(t, env.processor.Process(body(fields)))
				require.Contains(t, env.emojis.Emojis, "blob@remote.example")
				assert.Equal(t, "https://remote.example/blob.png", env.emojis.Emojis["blob@remote.example"].OriginalURL)
				msg := env.message(t)
				assert.Equal(t, "hi :blob:", *msg.Text)
				assert.Equal(t, name == "with an attachment", msg.FileID != nil)
			})
		}
	}
}

func TestProcess_Chat_EmojiNotStored(t *testing.T) {
	for form, body := range chatBodies {
		t.Run(form+"/refused", func(t *testing.T) {
			env := newChatAttachmentEnv(t)
			env.users.Users["bob"].ChatScope = "none"
			clear(env.chats.Memberships)
			require.Error(t, env.processor.Process(body(chatEmoji)))
			assert.Empty(t, env.emojis.Emojis)
		})
		// 絵文字を保存できなくても、メッセージは受け取る。
		t.Run(form+"/unwritable", func(t *testing.T) {
			env := newChatAttachmentEnv(t)
			env.emojis.CreateErr = assert.AnError
			require.NoError(t, env.processor.Process(body(chatEmoji)))
			assert.Equal(t, "hi :blob:", *env.message(t).Text)
		})
		t.Run(form+"/malformed tag", func(t *testing.T) {
			env := newChatAttachmentEnv(t)
			require.NoError(t, env.processor.Process(body(`,"content":"hi","tag":"x"`+chatImage)))
			assert.Empty(t, env.emojis.Emojis)
			assert.NotNil(t, env.message(t).FileID)
		})
		t.Run(form+"/attachment received again", func(t *testing.T) {
			env := newChatAttachmentEnv(t)
			env.resolver.SetDriveFileRepo(failingCreateDriveFiles{env.files})
			require.Error(t, env.processor.Process(body(chatEmoji+chatImage)))
			assert.Empty(t, env.emojis.Emojis)
		})
	}
}

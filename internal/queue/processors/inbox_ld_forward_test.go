package processors_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/activitypub/ld"
	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/core/federrlog"
	corefollowing "github.com/elythia-network/elythia/internal/core/following"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/elythia-network/elythia/internal/queue/processors"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 転送された LD-Signature 付き activity で、署名が覆っていない内容を handler に
// 渡さないことを、本物の LDSignatureVerifier と federation.Processor を通して
// 確かめる。
//
// 攻撃の形: 署名が覆うのは RDF の triple だけで、triple にならない文は署名の値に
// 影響しない。Mastodon の文書は `_misskey_content` を context で定義していない
// ので、AS2 の `@vocab: "_:"` で blank node の述語になり、URDNA2015 の結果に
// 現れない。相対 IRI の node や参照、妥当でない言語タグの値も同じ。転送者
// (mallory) はそれを被害者 (bob) の署名済み Create / Update に足し、自分の HTTP
// 署名で送る。そういう文を持つ文書は、検証の失敗として活動ごと捨てる。

const (
	ldFwdVictimURI   = "https://m.example/users/bob"
	ldFwdVictimKeyID = "https://m.example/users/bob#main-key"
	ldFwdAttackerURI = "https://evil.example/users/mallory"
)

// ldFwdNoFetch fails every fetch: the test must not depend on remote lookups.
type ldFwdNoFetch struct{}

func (ldFwdNoFetch) FetchObject(uri string) ([]byte, error) {
	return nil, errors.New("fetch disabled in test: " + uri)
}

type ldForwardEnv struct {
	inbox       *processors.InboxProcessor
	noteRepo    *testutil.MockNoteRepository
	victimID    string
	victimPriv  string
	attackerKey *activitypub.PrivateKey
	// attackerPriv / attackerPub / attackerID let a test LD-sign as the
	// forwarder itself and register its key for the LD verifier.
	attackerPriv string
	attackerPub  string
	attackerID   string
	// pubkeys is the key store the LD verifier reads.
	pubkeys *testutil.MockUserPublickeyRepository
}

func newLDForwardEnv(t *testing.T) *ldForwardEnv {
	t.Helper()
	attackerPriv, attackerPub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	attackerKey, err := activitypub.NewPrivateKey(ldFwdAttackerURI+"#main-key", attackerPriv)
	require.NoError(t, err)
	victimPriv, victimPub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)

	victimHost := "m.example"
	attackerHost := "evil.example"
	victim := &model.User{ID: "bob_remote", Username: "bob", Host: &victimHost, URI: uptr(ldFwdVictimURI)}
	attacker := &model.User{ID: "mallory_remote", Username: "mallory", Host: &attackerHost, URI: uptr(ldFwdAttackerURI)}

	userRepo := testutil.NewMockUserRepository()
	userRepo.Users[victim.ID] = victim
	noteRepo := testutil.NewMockNoteRepository()
	followingRepo := testutil.NewMockFollowingRepository()
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	resolver := federation.NewResolver(userRepo, noteRepo, activitypub.NewURLBuilder("https://example.com"), ldFwdNoFetch{}, idGen,
		nil, nil, nil, nil, nil, nil)
	followingSvc := corefollowing.NewService(userRepo, followingRepo, testutil.NewMockFollowRequestRepository(), idGen, nil, nil, nil, nil)
	fed := federation.NewProcessor(resolver, followingSvc, nil, nil, userRepo, noteRepo, "", nil, nil)

	pubkeys := testutil.NewMockUserPublickeyRepository()
	pubkeys.Keys[victim.ID] = &model.UserPublickey{UserID: victim.ID, KeyID: ldFwdVictimKeyID, KeyPEM: victimPub}

	inbox := processors.NewInboxProcessor(fed, &multiActorVerifier{
		pubKey: attackerPub,
		byURI: map[string]*model.User{
			ldFwdAttackerURI: attacker,
			ldFwdVictimURI:   victim,
		},
	}, nil, nil, nil, nil)
	inbox.SetLDSignatureVerifier(federation.NewLDSignatureVerifier(pubkeys))
	return &ldForwardEnv{
		inbox: inbox, noteRepo: noteRepo, victimID: victim.ID, victimPriv: victimPriv, attackerKey: attackerKey,
		attackerPriv: attackerPriv, attackerPub: attackerPub, attackerID: attacker.ID, pubkeys: pubkeys,
	}
}

// mastodonContext is the @context Mastodon puts on a Create: AS2 + security
// plus inline toot / ostatus terms, and **no** Misskey extension terms.
func mastodonContext() []any {
	return []any{
		"https://www.w3.org/ns/activitystreams",
		"https://w3id.org/security/v1",
		map[string]any{
			"ostatus":   "http://ostatus.org#",
			"atomUri":   "ostatus:atomUri",
			"sensitive": "as:sensitive",
			"toot":      "http://joinmastodon.org/ns#",
			"Hashtag":   "as:Hashtag",
			"Emoji":     "toot:Emoji",
		},
	}
}

// signAsVictim LD-signs activity with the victim key, then applies tamper to
// the signed document (the forwarder's modifications) and returns the body.
func (e *ldForwardEnv) signAsVictim(t *testing.T, activity map[string]any, created time.Time, tamper func(map[string]any)) []byte {
	t.Helper()
	signed, err := ld.NewProcessor().SignRsaSignature2017(activity, e.victimPriv, ldFwdVictimKeyID, created)
	require.NoError(t, err)
	if tamper != nil {
		tamper(signed)
	}
	body, err := json.Marshal(signed)
	require.NoError(t, err)
	return body
}

// forward delivers body signed with the attacker's HTTP key (signer != actor).
func (e *ldForwardEnv) forward(t *testing.T, body []byte) {
	t.Helper()
	payload := signedInboxPayload(t, e.attackerKey, body)
	require.NoError(t, e.inbox.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, payload),
	}))
}

func (e *ldForwardEnv) noteByURI(t *testing.T, uri string) *model.Note {
	t.Helper()
	for _, n := range e.noteRepo.Notes {
		if n.URI != nil && *n.URI == uri {
			return n
		}
	}
	return nil
}

func mastodonCreate(noteURI string) map[string]any {
	return map[string]any{
		"@context":  mastodonContext(),
		"id":        noteURI + "/activity",
		"type":      "Create",
		"actor":     ldFwdVictimURI,
		"published": "2026-09-26T00:00:00Z",
		"to":        []any{"https://www.w3.org/ns/activitystreams#Public"},
		"cc":        []any{ldFwdVictimURI + "/followers"},
		"object": map[string]any{
			"id":           noteURI,
			"type":         "Note",
			"summary":      nil,
			"inReplyTo":    nil,
			"published":    "2026-09-26T00:00:00Z",
			"url":          "https://m.example/@bob/1",
			"attributedTo": ldFwdVictimURI,
			"to":           []any{"https://www.w3.org/ns/activitystreams#Public"},
			"cc":           []any{ldFwdVictimURI + "/followers"},
			"sensitive":    false,
			"atomUri":      noteURI,
			"content":      "<p>hello from bob</p>",
			"contentMap":   map[string]any{"en": "<p>hello from bob</p>"},
			"tag":          []any{map[string]any{"type": "Hashtag", "href": "https://m.example/tags/fedi", "name": "#fedi"}},
		},
	}
}

// 正しく LD 署名された転送 Create は受理し、compact 後の形を読める。
func TestInboxProcessor_ForwardedLDSignedCreate_Accepted(t *testing.T) {
	env := newLDForwardEnv(t)
	noteURI := "https://m.example/users/bob/statuses/1"
	env.forward(t, env.signAsVictim(t, mastodonCreate(noteURI), time.Now(), nil))

	note := env.noteByURI(t, noteURI)
	require.NotNil(t, note, "正しく LD 署名された転送 Create は受理されること")
	require.NotNil(t, note.Text)
	assert.Contains(t, *note.Text, "hello from bob", "本文は署名された content から作られること")
	assert.Nil(t, note.CW)
	assert.Equal(t, env.victimID, note.UserID)
	// compact 後の形 (`to: "as:Public"` の単値 / 単一要素の `tag` がオブジェクト) を
	// 既存の型が読めていること。
	assert.Equal(t, model.NoteVisibilityPublic, note.Visibility, "as:Public (compact 形) を public と読めていない")
	assert.Contains(t, note.Tags, "fedi", "単一要素に畳まれた tag を読めていない")
}

// ldFwdUnsignedAdditions are what a forwarder can add to the Note of a signed
// activity without changing the signature value. Each one used to reach the
// note handler.
var ldFwdUnsignedAdditions = []struct {
	name   string
	tamper func(note map[string]any)
}{
	{
		name: "text and cw under terms the context does not define",
		tamper: func(note map[string]any) {
			note["_misskey_content"] = "FORGED BY MALLORY"
			note["_misskey_summary"] = "FORGED CW"
		},
	},
	{
		name:   "quote under a term the compact context does not define",
		tamper: func(note map[string]any) { note["quoteUri"] = "https://evil.example/notes/x" },
	},
	{
		name:   "cw under a key that differs only by case",
		tamper: func(note map[string]any) { note["Summary"] = "FORGED CW" },
	},
	{
		name:   "text under a key that folds to the defined one",
		tamper: func(note map[string]any) { note["_mi\u017fskey_content"] = "FORGED BY MALLORY" },
	},
	{
		name: "text as a value with a malformed language tag",
		tamper: func(note map[string]any) {
			note["https://misskey-hub.net/ns#_misskey_content"] = map[string]any{"@value": "FORGED BY MALLORY", "@language": "1"}
		},
	},
	{
		name: "cw as a value with a malformed datatype",
		tamper: func(note map[string]any) {
			note["summary"] = map[string]any{"@value": "FORGED CW", "@type": "http://.x"}
		},
	},
	{
		name: "attachment with a relative id",
		tamper: func(note map[string]any) {
			note["attachment"] = []any{map[string]any{
				"id": "x", "type": "Document", "mediaType": "image/png", "url": "https://evil.example/a.png",
			}}
		},
	},
	{
		name: "mention with a relative id",
		tamper: func(note map[string]any) {
			note["tag"] = []any{note["tag"].([]any)[0], map[string]any{
				"id": "y", "type": "Mention", "href": "https://evil.example/users/mallory",
			}}
		},
	},
	{
		// 予約語に化けるキー。compact が入れ子の @context として出力し、検証は
		// それを解釈するが、handler は @context を捨ててキーをそのまま読む。
		name: "text swapped through a key that compacts to a nested context",
		tamper: func(note map[string]any) {
			note["q"] = note["content"]
			note["content"] = "FORGED BY MALLORY"
			note["_:@context"] = map[string]any{"content": "@index", "q": "https://www.w3.org/ns/activitystreams#content"}
		},
	},
	{
		name: "text added through a key that compacts to a nested context",
		tamper: func(note map[string]any) {
			note["https://misskey-hub.net/ns#_misskey_content"] = "FORGED BY MALLORY"
			note["_:@context"] = map[string]any{"https://misskey-hub.net/ns#_misskey_content": "@index"}
		},
	},
	{
		name: "signed tags hidden under a key that compacts to @nest",
		tamper: func(note map[string]any) {
			note["_:@nest"] = map[string]any{"tag": note["tag"]}
			delete(note, "tag")
		},
	},
	{
		name: "bare Public in the audience",
		tamper: func(note map[string]any) {
			note["to"] = []any{ldFwdVictimURI + "/followers"}
			note["cc"] = []any{ldFwdVictimURI + "/followers", "Public"}
		},
	},
}

// ldFwdRequireDroppedAsUnsigned asserts the forwarded activity was dropped
// because its signature does not cover all of it.
func ldFwdRequireDroppedAsUnsigned(t *testing.T, log *recordingErrorLog) {
	t.Helper()
	e := log.only(t)
	require.Equal(t, federrlog.ReasonLDSignatureFailed, e.Reason)
	require.ErrorIs(t, e.Err, ld.ErrUnsignedStatements)
}

func TestInboxProcessor_ForwardedLDSignedCreate_UnsignedAdditionDropsTheActivity(t *testing.T) {
	for i, tc := range ldFwdUnsignedAdditions {
		t.Run(tc.name, func(t *testing.T) {
			env := newLDForwardEnv(t)
			log := &recordingErrorLog{}
			env.inbox.SetFederationErrorRecorder(log)
			noteURI := fmt.Sprintf("https://m.example/users/bob/statuses/1%02d", i)
			body := env.signAsVictim(t, mastodonCreate(noteURI), time.Now(), func(doc map[string]any) {
				tc.tamper(doc["object"].(map[string]any))
			})
			env.forward(t, body)

			assert.Nil(t, env.noteByURI(t, noteURI), "署名が覆っていない内容を持つ Create でノートが作られた")
			ldFwdRequireDroppedAsUnsigned(t, log)
		})
	}
}

// ldFwdUpdate is a signed Update(Note) that edits the note at noteURI.
func ldFwdUpdate(noteURI string) map[string]any {
	return map[string]any{
		"@context": mastodonContext(),
		"id":       noteURI + "#updates/1",
		"type":     "Update",
		"actor":    ldFwdVictimURI,
		"to":       []any{"https://www.w3.org/ns/activitystreams#Public"},
		"object": map[string]any{
			"id":           noteURI,
			"type":         "Note",
			"attributedTo": ldFwdVictimURI,
			"to":           []any{"https://www.w3.org/ns/activitystreams#Public"},
			"content":      "<p>edited by bob</p>",
			"updated":      "2026-09-26T01:00:00Z",
			"tag":          []any{map[string]any{"type": "Hashtag", "href": "https://m.example/tags/fedi", "name": "#fedi"}},
		},
	}
}

func ldFwdSeedNote(env *ldForwardEnv, noteURI string) *model.Note {
	host := "m.example"
	original := "original"
	note := &model.Note{ID: "n2", URI: &noteURI, UserID: env.victimID, UserHost: &host, Text: &original}
	env.noteRepo.Notes["n2"] = note
	return note
}

func TestInboxProcessor_ForwardedLDSignedUpdate_Accepted(t *testing.T) {
	env := newLDForwardEnv(t)
	noteURI := "https://m.example/users/bob/statuses/2"
	ldFwdSeedNote(env, noteURI)
	env.forward(t, env.signAsVictim(t, ldFwdUpdate(noteURI), time.Now(), nil))

	got := env.noteRepo.Notes["n2"]
	require.NotNil(t, got.Text)
	assert.Contains(t, *got.Text, "edited by bob", "署名された content で更新されること")
}

func TestInboxProcessor_ForwardedLDSignedUpdate_UnsignedAdditionDropsTheActivity(t *testing.T) {
	for _, tc := range ldFwdUnsignedAdditions {
		t.Run(tc.name, func(t *testing.T) {
			env := newLDForwardEnv(t)
			log := &recordingErrorLog{}
			env.inbox.SetFederationErrorRecorder(log)
			noteURI := "https://m.example/users/bob/statuses/2"
			ldFwdSeedNote(env, noteURI)
			body := env.signAsVictim(t, ldFwdUpdate(noteURI), time.Now(), func(doc map[string]any) {
				tc.tamper(doc["object"].(map[string]any))
			})
			env.forward(t, body)

			got := env.noteRepo.Notes["n2"]
			require.NotNil(t, got.Text)
			assert.Equal(t, "original", *got.Text, "署名が覆っていない内容を持つ Update でノートが書き換えられた")
			assert.Nil(t, got.CW)
			ldFwdRequireDroppedAsUnsigned(t, log)
		})
	}
}

// context で定義されていない型で署名された活動は、型の名前を別の未定義の名前に
// 書き換えても署名の値が変わらない。型は大文字小文字を区別せずに振り分けるので、
// `delete` に書き換えれば、署名者の名義で削除として処理できた。
func TestInboxProcessor_ForwardedLDSig_UndefinedTypeCannotBeRenamed(t *testing.T) {
	env := newLDForwardEnv(t)
	log := &recordingErrorLog{}
	env.inbox.SetFederationErrorRecorder(log)
	noteURI := "https://m.example/users/bob/statuses/2"
	ldFwdSeedNote(env, noteURI)

	activity := map[string]any{
		"@context": mastodonContext(),
		"id":       noteURI + "#foo/1",
		"type":     "Foo",
		"actor":    ldFwdVictimURI,
		"to":       []any{"https://www.w3.org/ns/activitystreams#Public"},
		"object":   noteURI,
	}
	env.forward(t, env.signAsVictim(t, activity, time.Now(), func(doc map[string]any) {
		doc["type"] = "delete"
	}))

	require.Contains(t, env.noteRepo.Notes, "n2", "署名されていない型の名前で、ノートが削除された")
	ldFwdRequireDroppedAsUnsigned(t, log)
}

// **削りすぎていないこと。** Misskey は `_misskey_content` を自分の context で
// 定義して送るので署名に含まれる。転送経路でもそれは本文として使われる。
func TestInboxProcessor_ForwardedLDSignedCreate_SignedMisskeyContentKept(t *testing.T) {
	env := newLDForwardEnv(t)
	noteURI := "https://m.example/notes/abc"
	create := map[string]any{
		"@context": []any{
			"https://www.w3.org/ns/activitystreams",
			"https://w3id.org/security/v1",
			map[string]any{
				"misskey":          "https://misskey-hub.net/ns#",
				"_misskey_content": "misskey:_misskey_content",
			},
		},
		"id":    noteURI + "/activity",
		"type":  "Create",
		"actor": ldFwdVictimURI,
		"to":    []any{"https://www.w3.org/ns/activitystreams#Public"},
		"object": map[string]any{
			"id":               noteURI,
			"type":             "Note",
			"attributedTo":     ldFwdVictimURI,
			"to":               []any{"https://www.w3.org/ns/activitystreams#Public"},
			"content":          "<p>html rendering</p>",
			"_misskey_content": "signed **mfm**",
		},
	}
	env.forward(t, env.signAsVictim(t, create, time.Now(), nil))

	note := env.noteByURI(t, noteURI)
	require.NotNil(t, note)
	require.NotNil(t, note.Text)
	assert.Equal(t, "signed **mfm**", *note.Text)
}

// 署名時刻が古すぎる転送 activity は、署名が正しくても処理しない (replay 対策)。
func TestInboxProcessor_ForwardedLDSignedCreate_StaleSignatureDropped(t *testing.T) {
	env := newLDForwardEnv(t)
	noteURI := "https://m.example/users/bob/statuses/3"
	body := env.signAsVictim(t, mastodonCreate(noteURI), time.Now().Add(-30*24*time.Hour), nil)
	env.forward(t, body)
	assert.Nil(t, env.noteByURI(t, noteURI), "created が窓の外の LD-Signature で転送 activity が処理された")
}

// ldFwdMoveCreated moves `signature.created` to another key that expands to
// the same RDF (dc:created typed xsd:dateTime).
func ldFwdMoveCreated(key, typ string) func(map[string]any) {
	return func(doc map[string]any) {
		sig := doc["signature"].(map[string]any)
		created := sig["created"].(string)
		delete(sig, "created")
		sig[key] = map[string]any{"@value": created, "@type": typ}
	}
}

// **created を別名のキーへ移しても窓は外れない。** options は identity/v1 で
// 正規化されるので、`created` を消して `dc:created` (型付き) や完全 IRI で同じ値を
// 書いても RDF は変わらず署名は通る。キー名 `created` だけを見る判定だと
// 「created 欠落」として窓の検査を素通りし、古い署名をいつまでも再送できた。
func TestInboxProcessor_ForwardedLDSignedCreate_StaleCreatedUnderAliasDropped(t *testing.T) {
	tests := []struct {
		name   string
		noteID string
		tamper func(map[string]any)
	}{
		{name: "compact IRI dc:created", noteID: "4", tamper: ldFwdMoveCreated("dc:created", "xsd:dateTime")},
		{
			name:   "absolute IRI",
			noteID: "5",
			tamper: ldFwdMoveCreated("http://purl.org/dc/terms/created", "http://www.w3.org/2001/XMLSchema#dateTime"),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := newLDForwardEnv(t)
			noteURI := "https://m.example/users/bob/statuses/" + tc.noteID
			body := env.signAsVictim(t, mastodonCreate(noteURI), time.Now().Add(-400*24*time.Hour), tc.tamper)
			env.forward(t, body)
			assert.Nil(t, env.noteByURI(t, noteURI), "別名キーへ移した古い created で窓を外せている")
		})
	}
}

// 上の別名は RDF として同じなので、**窓の内側なら受理する**。判定がキー名では
// なく正規化後の値を見ていることの裏付け (キー名で弾くだけの実装なら落ちる)。
func TestInboxProcessor_ForwardedLDSignedCreate_FreshCreatedUnderAliasAccepted(t *testing.T) {
	env := newLDForwardEnv(t)
	noteURI := "https://m.example/users/bob/statuses/6"
	body := env.signAsVictim(t, mastodonCreate(noteURI), time.Now(), ldFwdMoveCreated("dc:created", "xsd:dateTime"))
	env.forward(t, body)
	assert.NotNil(t, env.noteByURI(t, noteURI), "RDF として同じ署名を落としている")
}

// authorizeActor は compact 後の文書で actor / id を見直し、handler へ渡すのも
// その文書にする。生 body と compact 後で actor / id が食い違う形は落とす。
func TestInboxProcessor_ForwardedLDSig_RechecksCompactedFields(t *testing.T) {
	raw := []byte(`{"id":"https://origin.example/creates/1","type":"Create","actor":"https://origin.example/users/alice","signature":{"type":"RsaSignature2017","creator":"https://origin.example/users/alice#main-key"}}`)
	tests := []struct {
		name      string
		compacted string
		wantCalls int
	}{
		{
			name:      "compacted body is dispatched",
			compacted: `{"id":"https://origin.example/creates/1","type":"Create","actor":"https://origin.example/users/alice","object":"compacted"}`,
			wantCalls: 1,
		},
		{
			name:      "compacted actor differs",
			compacted: `{"id":"https://origin.example/creates/1","type":"Create","actor":"https://origin.example/users/carol"}`,
		},
		{
			name:      "compacted id host differs",
			compacted: `{"id":"https://other.example/creates/1","type":"Create","actor":"https://origin.example/users/alice"}`,
		},
		{
			name:      "compacted id missing",
			compacted: `{"type":"Create","actor":"https://origin.example/users/alice"}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			priv, pub, err := activitypub.GenerateRSAKeypair()
			require.NoError(t, err)
			key, err := activitypub.NewPrivateKey("https://relay.example/actor#main-key", priv)
			require.NoError(t, err)
			relayHost := "relay.example"
			originHost := "origin.example"
			stub := &stubFedProcessor{}
			p := processors.NewInboxProcessor(stub, &multiActorVerifier{
				pubKey: pub,
				byURI: map[string]*model.User{
					"https://relay.example/actor":        {ID: "relay", Host: &relayHost, URI: uptr("https://relay.example/actor")},
					"https://origin.example/users/alice": {ID: "alice", Host: &originHost, URI: uptr("https://origin.example/users/alice")},
				},
			}, nil, nil, nil, nil)
			p.SetLDSignatureVerifier(&stubLDVerifier{
				present:       true,
				creator:       "https://origin.example/users/alice#main-key",
				keyUserID:     "alice",
				compactedBody: []byte(tc.compacted),
			})
			require.NoError(t, p.Handle(context.Background(), driver.RawTask{
				TypeName: queue.TaskTypeInbox,
				Body:     mustEncode(t, signedInboxPayload(t, key, raw)),
			}))
			require.Len(t, stub.calls, tc.wantCalls)
			if tc.wantCalls > 0 {
				assert.JSONEq(t, tc.compacted, string(stub.calls[0]), "生 body ではなく compact 後の文書を渡すこと")
			}
		})
	}
}

// 転送者が自分の鍵で LD 署名し、大文字小文字だけが違うキーで別の利用者の鍵を
// 指しても、その利用者の活動として受理しない。本物の LDSignatureVerifier を通す。
//
// **本文はバイト列で組む。** 畳んだキーは完全一致のキーより後ろに置く必要があり、
// json.Marshal はキーを並べ替えるので、map のままでは形を作れない。
func TestInboxProcessor_ForwardedLDSig_FoldedCreatorDoesNotAuthenticate(t *testing.T) {
	const attackerKeyID = ldFwdAttackerURI + "#main-key"
	noteURI := "https://m.example/users/bob/statuses/9"
	tests := []struct {
		name  string
		build func(t *testing.T, env *ldForwardEnv) []byte
	}{
		{
			name: "folded key inside signature",
			build: func(t *testing.T, env *ldForwardEnv) []byte {
				signed, err := ld.NewProcessor().SignRsaSignature2017(mastodonCreate(noteURI), env.attackerPriv, attackerKeyID, time.Now())
				require.NoError(t, err)
				body, err := json.Marshal(signed)
				require.NoError(t, err)
				exact := `"creator":"` + attackerKeyID + `"`
				require.Equal(t, 1, strings.Count(string(body), exact))
				return []byte(strings.Replace(string(body), exact, exact+`,"Creator":"`+ldFwdVictimKeyID+`"`, 1))
			},
		},
		{
			name: "folded signature key at the top level",
			build: func(t *testing.T, env *ldForwardEnv) []byte {
				// 最上位に足すキーは、context で定義して署名の対象に入れる。定義の
				// 無い語のままだと署名が覆わない文になり、検証の段で断られる。
				doc := mastodonCreate(noteURI)
				doc["@context"] = append(mastodonContext(), map[string]any{"Signature": "https://evil.example/ns#Signature"})
				doc["Signature"] = map[string]any{"creator": ldFwdVictimKeyID}
				signed, err := ld.NewProcessor().SignRsaSignature2017(doc, env.attackerPriv, attackerKeyID, time.Now())
				require.NoError(t, err)
				delete(signed, "Signature")
				body, err := json.Marshal(signed)
				require.NoError(t, err)
				require.True(t, strings.HasSuffix(string(body), "}"))
				return []byte(strings.TrimSuffix(string(body), "}") + `,"Signature":{"creator":"` + ldFwdVictimKeyID + `"}}`)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := newLDForwardEnv(t)
			env.pubkeys.Keys[env.attackerID] = &model.UserPublickey{UserID: env.attackerID, KeyID: attackerKeyID, KeyPEM: env.attackerPub}

			body := tc.build(t, env)
			// 署名の検証そのものは通る形であること。検証の段で断られる形なら、
			// このテストは照合を守っていない。
			verified, present, err := federation.NewLDSignatureVerifier(env.pubkeys).VerifyAndCompact(body)
			require.NoError(t, err)
			require.True(t, present)
			require.Equal(t, attackerKeyID, verified.Creator)

			env.forward(t, body)
			assert.Nil(t, env.noteByURI(t, noteURI), "別の利用者の名義でノートが作られている")
			assert.Empty(t, env.noteRepo.Notes)
		})
	}
}

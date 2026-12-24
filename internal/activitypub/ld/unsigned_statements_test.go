package ld

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	mrand "math/rand/v2"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// forgedMarker is the value the tampering cases add. It must never be part
// of the canonical form, which is what makes the statement unsigned.
const forgedMarker = "forged-by-the-forwarder"

// signedNote is a Create(Note) as Mastodon renders it: every term is defined
// by its context, so every statement is part of the canonical form.
func signedNote() map[string]any {
	return map[string]any{
		"@context": []any{
			"https://www.w3.org/ns/activitystreams",
			map[string]any{"sensitive": "as:sensitive", "toot": "http://joinmastodon.org/ns#", "Emoji": "toot:Emoji"},
		},
		"id":    "https://origin.example/notes/n1/activity",
		"type":  "Create",
		"actor": "https://origin.example/users/alice",
		"to":    []any{"https://www.w3.org/ns/activitystreams#Public"},
		"object": map[string]any{
			"id":           "https://origin.example/notes/n1",
			"type":         "Note",
			"attributedTo": "https://origin.example/users/alice",
			"content":      "<p>signed</p>",
			"sensitive":    false,
			"to":           []any{"https://origin.example/users/alice/followers"},
		},
	}
}

func noteOf(doc map[string]any) map[string]any { return doc["object"].(map[string]any) }

// unsignedStatementCases are the ways a forwarder can add content to a signed
// document without changing its canonical form. lenientFails marks the one
// shape the lenient conversion cannot canonicalize at all.
var unsignedStatementCases = []struct {
	name         string
	tamper       func(doc map[string]any)
	lenientFails bool
}{
	{
		name:   "term the context does not define",
		tamper: func(doc map[string]any) { noteOf(doc)["quoteUri"] = forgedMarker },
	},
	{
		name:   "term that differs from a defined one only by case",
		tamper: func(doc map[string]any) { noteOf(doc)["Summary"] = forgedMarker },
	},
	{
		name:   "term that folds to a defined one",
		tamper: func(doc map[string]any) { noteOf(doc)["_mi\u017fskey_content"] = forgedMarker },
	},
	{
		name:   "undefined term on the activity",
		tamper: func(doc map[string]any) { doc["Signature"] = map[string]any{"creator": forgedMarker} },
	},
	{
		name: "node with a relative id",
		tamper: func(doc map[string]any) {
			noteOf(doc)["attachment"] = []any{map[string]any{"id": "x", "type": "Document", "name": forgedMarker}}
		},
	},
	{
		name: "nested node with a relative id",
		tamper: func(doc map[string]any) {
			noteOf(doc)["tag"] = []any{map[string]any{
				"id": "https://origin.example/emojis/blob", "type": "Emoji", "name": ":blob:",
				"icon": map[string]any{"id": "w", "type": "Image", "name": forgedMarker},
			}}
		},
	},
	{
		name:   "relative reference",
		tamper: func(doc map[string]any) { noteOf(doc)["cc"] = []any{forgedMarker} },
	},
	{
		name: "value with a malformed language tag",
		tamper: func(doc map[string]any) {
			noteOf(doc)["https://misskey-hub.net/ns#_misskey_content"] = map[string]any{"@value": forgedMarker, "@language": "1"}
		},
	},
	{
		name: "value with a malformed datatype",
		tamper: func(doc map[string]any) {
			noteOf(doc)["summary"] = map[string]any{"@value": forgedMarker, "@type": "http://.x"}
		},
	},
	{
		name: "reference with a malformed url",
		tamper: func(doc map[string]any) {
			noteOf(doc)["inReplyTo"] = "http://." + forgedMarker
		},
	},
	{
		name: "relative reference inside a list",
		tamper: func(doc map[string]any) {
			noteOf(doc)["orderedItems"] = []any{forgedMarker, "https://origin.example/notes/n2"}
		},
		lenientFails: true,
	},
	{
		name: "statements in a graph with a relative name",
		tamper: func(doc map[string]any) {
			noteOf(doc)["attachment"] = []any{map[string]any{
				"id":     "g",
				"@graph": []any{map[string]any{"id": "https://origin.example/x", "name": forgedMarker}},
			}}
		},
	},
	{
		// graph の名前だけが相対で、ほかに落ちる文が無い形。
		name: "document that is a graph with a relative name",
		tamper: func(doc map[string]any) {
			inner := map[string]any{}
			for k, v := range doc {
				if k != "@context" && k != "signature" {
					inner[k] = v
					delete(doc, k)
				}
			}
			inner["name"] = forgedMarker
			doc["id"] = "g"
			doc["@graph"] = []any{inner}
		},
	},
}

// The lenient conversion leaves every one of these statements out of the
// canonical form, so a signature does not cover them. NormalizeStrict refuses
// the document instead.
func TestNormalizeStrict_RejectsStatementsLeftOutOfTheCanonicalForm(t *testing.T) {
	for _, tc := range unsignedStatementCases {
		t.Run(tc.name, func(t *testing.T) {
			doc := signedNote()
			tc.tamper(doc)

			nq, err := NewProcessor().Normalize(doc)
			if tc.lenientFails {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.NotContains(t, nq, forgedMarker, "the case must add a statement the canonical form leaves out")
			}

			_, err = NewProcessor().NormalizeStrict(doc)
			require.ErrorIs(t, err, ErrUnsignedStatements)
		})
	}
}

// A verified document is handed to the activity handlers as is, so a
// signature over a document with uncovered statements must not verify.
func TestVerifyRsaSignature2017_RejectsUnsignedStatements(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	pub := rsaPubPEM(t, priv)

	for _, tc := range unsignedStatementCases {
		t.Run(tc.name, func(t *testing.T) {
			signed, err := NewProcessor().SignRsaSignature2017(signedNote(), rsaPrivPEMPKCS1(t, priv), "https://origin.example/users/alice#main-key", time.Now())
			require.NoError(t, err)
			require.NoError(t, NewProcessor().VerifyRsaSignature2017(signed, pub), "the untouched document verifies")

			tc.tamper(signed)
			require.ErrorIs(t, NewProcessor().VerifyRsaSignature2017(signed, pub), ErrUnsignedStatements)
		})
	}
}

// The signature options are checked the same way. identity/v1 types `owner`
// as an IRI, so a relative value is left out of the canonical options and the
// signature value still matches.
func TestVerifyRsaSignature2017_RejectsUnsignedStatementInOptions(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	signed, err := NewProcessor().SignRsaSignature2017(signedNote(), rsaPrivPEMPKCS1(t, priv), "https://origin.example/users/alice#main-key", time.Now())
	require.NoError(t, err)

	signed["signature"].(map[string]any)["owner"] = forgedMarker
	require.ErrorIs(t, NewProcessor().VerifyRsaSignature2017(signed, rsaPubPEM(t, priv)), ErrUnsignedStatements)
}

// Signing stays lenient: a document of our own with an undefined term is a
// rendering bug, and refusing to sign it would stop the delivery. A strict
// receiver refuses the result.
func TestSignRsaSignature2017_SignsDocumentWithUncoveredStatement(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	doc := signedNote()
	noteOf(doc)["quoteUri"] = "https://origin.example/notes/n0"
	signed, err := NewProcessor().SignRsaSignature2017(doc, rsaPrivPEMPKCS1(t, priv), "https://origin.example/users/alice#main-key", time.Now())
	require.NoError(t, err)

	require.ErrorIs(t, NewProcessor().VerifyRsaSignature2017(signed, rsaPubPEM(t, priv)), ErrUnsignedStatements)
}

// The signature options are normalized strictly as well: `creator` is an
// IRI-typed term, so a relative value is left out of the canonical options.
func TestSignedCreated_RejectsUnsignedStatement(t *testing.T) {
	options := map[string]any{
		"type":    LDSignatureType,
		"creator": "https://origin.example/users/alice#main-key",
		"created": "2026-12-24T00:00:00Z",
	}
	created, err := NewProcessor().SignedCreated(options)
	require.NoError(t, err)
	require.Equal(t, []string{"2026-12-24T00:00:00Z"}, created)

	options["creator"] = "relative"
	_, err = NewProcessor().SignedCreated(options)
	require.ErrorIs(t, err, ErrUnsignedStatements)
}

// json-gold keeps a relative reference inside a list as a statement without
// an object, which the canonicalization cannot read. The lenient path reports
// an error instead of panicking.
func TestNormalize_ListWithRelativeItemIsAnError(t *testing.T) {
	doc := map[string]any{
		"@context":     "https://www.w3.org/ns/activitystreams",
		"id":           "https://origin.example/c/1",
		"type":         "OrderedCollection",
		"orderedItems": []any{"x", "https://origin.example/n/1"},
	}
	var err error
	require.NotPanics(t, func() { _, err = NewProcessor().Normalize(doc) })
	require.ErrorIs(t, err, errJSONLDPanic)
}

// Documents whose statements are all part of the canonical form normalize to
// the same n-quads with and without the check.
func TestNormalizeStrict_MatchesNormalizeOnCoveredDocuments(t *testing.T) {
	as2 := "https://www.w3.org/ns/activitystreams"
	cases := map[string]map[string]any{
		"create note": signedNote(),
		"lists": {
			"@context": as2, "id": "https://origin.example/c/1", "type": "OrderedCollection",
			"orderedItems": []any{"https://origin.example/n/1", "https://origin.example/n/2", "https://origin.example/n/1"},
		},
		"empty list": {
			"@context": as2, "id": "https://origin.example/c/1", "type": "OrderedCollection",
			"orderedItems": []any{},
		},
		"list of nodes without ids": {
			"@context": as2, "id": "https://origin.example/c/1", "type": "OrderedCollection",
			"orderedItems": []any{
				map[string]any{"type": "Note", "content": "a"},
				map[string]any{"type": "Note", "content": "b"},
			},
		},
		"nested lists": {
			"@context": []any{as2, map[string]any{"@version": 1.1, "grid": map[string]any{"@id": "https://origin.example/ns#grid", "@container": "@list"}}},
			"id":       "https://origin.example/c/1",
			"grid":     []any{[]any{"a", "b"}, []any{}, []any{"c"}},
		},
		"language map and typed values": {
			"@context": []any{as2, map[string]any{"votersCount": "http://joinmastodon.org/ns#votersCount"}},
			"id":       "https://origin.example/q/1", "type": "Question",
			"contentMap":  map[string]any{"en": "hello", "ja": "こんにちは"},
			"published":   "2026-12-24T00:00:00Z",
			"votersCount": float64(3),
			"oneOf": []any{
				map[string]any{"type": "Note", "name": "a", "replies": map[string]any{"type": "Collection", "totalItems": float64(1)}},
				map[string]any{"type": "Note", "name": "b", "replies": map[string]any{"type": "Collection", "totalItems": float64(2)}},
			},
		},
		"numbers and booleans": {
			"@context": []any{as2, map[string]any{"x": "https://origin.example/ns#"}},
			"id":       "https://origin.example/o/1",
			"x:int":    float64(7), "x:float": 1.5, "x:big": 1e21, "x:bool": true,
			"x:typed": map[string]any{"@value": "1", "@type": "http://www.w3.org/2001/XMLSchema#integer"},
		},
		"repeated values and nodes": {
			"@context": as2, "id": "https://origin.example/notes/n1", "type": []any{"Note", "Note", "Article"},
			"to":  []any{"https://origin.example/a", "https://origin.example/a"},
			"cc":  []any{"https://origin.example/a"},
			"tag": []any{"https://origin.example/t/1", map[string]any{"id": "https://origin.example/t/1", "name": "#one"}},
			"attachment": []any{
				map[string]any{"id": "https://origin.example/f/1", "name": "a"},
				map[string]any{"id": "https://origin.example/f/1", "mediaType": "image/png"},
			},
		},
		"blank node ids": {
			"@context": as2, "id": "https://origin.example/notes/n1", "type": "Note",
			"attachment": []any{
				map[string]any{"id": "_:a", "name": "a"},
				map[string]any{"id": "_:a", "mediaType": "image/png"},
				map[string]any{"name": "b"},
			},
		},
		// @index は展開で node や値の注釈になり、どの triple にもならない。ここでは
		// 通るが、compact 後の文書に残っていれば CheckCompactedKeys が断る。
		"value with an index": {
			"@context": as2, "id": "https://origin.example/notes/n1", "type": "Note",
			"name": map[string]any{"@value": "a", "@index": "i"},
		},
		"signature options": signedOptions(map[string]any{
			"type": LDSignatureType, "creator": "https://origin.example/users/alice#main-key",
			"created": "2026-12-24T00:00:00Z", "nonce": "abc", "domain": "example.com",
		}),
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			want, err := NewProcessor().Normalize(doc)
			require.NoError(t, err)
			require.NotEmpty(t, want)

			got, err := NewProcessor().NormalizeStrict(doc)
			require.NoError(t, err)
			assert.Equal(t, want, got)
		})
	}
}

func TestCountStatements_MalformedNodeMap(t *testing.T) {
	_, err := countStatements(map[string]any{"https://origin.example/n": "not a node"})
	require.ErrorIs(t, err, ErrUnsignedStatements)

	_, err = countStatements(map[string]any{"https://origin.example/n": map[string]any{"https://origin.example/p": "not an array"}})
	require.ErrorIs(t, err, ErrUnsignedStatements)

	n, err := countStatements(map[string]any{"https://origin.example/n": map[string]any{
		"@id":                      "https://origin.example/n",
		"@index":                   "i",
		"@type":                    []any{"https://origin.example/T"},
		"https://origin.example/p": []any{map[string]any{"@value": "a"}, map[string]any{"@list": []any{map[string]any{"@value": "b"}, map[string]any{"@list": []any{}}}}},
	}})
	require.NoError(t, err)
	// type 1 + 値 1 + リストへの参照 1 + 要素 2 つ分の first / rest 4。
	assert.Equal(t, 7, n)
}

// markedDoc builds random documents out of shapes the canonical form covers
// and shapes it leaves out. Every value it places carries a unique marker.
type markedDoc struct {
	rng  *mrand.Rand
	next int
}

func (g *markedDoc) marker() string {
	g.next++
	return fmt.Sprintf("m%04dz", g.next)
}

var markerPattern = regexp.MustCompile(`m\d{4}z`)

// markersOf returns the markers that ended up in doc (the generator may
// overwrite a property it has already set).
func markersOf(t *testing.T, doc map[string]any) []string {
	t.Helper()
	raw, err := json.Marshal(doc)
	require.NoError(t, err)
	return markerPattern.FindAllString(string(raw), -1)
}

func (g *markedDoc) pick(n int) int { return g.rng.IntN(n) }

// ref returns a reference that is usually absolute and sometimes one the
// conversion leaves out.
func (g *markedDoc) ref() string {
	switch g.pick(8) {
	case 0:
		return g.marker()
	case 1:
		return "http://." + g.marker()
	default:
		return "https://g.example/r/" + g.marker()
	}
}

func (g *markedDoc) node(depth int) map[string]any {
	n := map[string]any{}
	switch g.pick(6) {
	case 0:
		n["id"] = g.marker()
	case 1, 2:
		// id の無い node (blank node)。
	default:
		n["id"] = "https://g.example/n/" + g.marker()
	}
	switch g.pick(6) {
	case 0:
		n["type"] = "https://g.example/t#" + g.marker()
	case 1:
		// context に定義の無い型。
		n["type"] = g.marker()
	default:
		n["type"] = "Note"
	}
	for range 1 + g.pick(4) {
		switch g.pick(12) {
		case 0:
			n["content"] = g.marker()
		case 1:
			lang := []string{"en", "en-US", "1"}[g.pick(3)]
			n["name"] = map[string]any{"@value": g.marker(), "@language": lang}
		case 2:
			dt := []string{"http://www.w3.org/2001/XMLSchema#string", "https://g.example/dt", "http://.x"}[g.pick(3)]
			n["summary"] = map[string]any{"@value": g.marker(), "@type": dt}
		case 3:
			n["to"] = []any{g.ref(), g.ref()}
		case 4:
			n["orderedItems"] = []any{g.ref(), "https://g.example/r/" + g.marker()}
		case 5:
			n[fmt.Sprintf("undefined%d", g.pick(3))] = g.marker()
		case 6:
			n["https://g.example/p#"+g.marker()] = g.marker()
		case 7:
			n["Content"] = g.marker()
		case 8:
			// 値の無い、定義の無い述語。名前だけが残る。
			n[g.marker()] = []any{}
		default:
			if depth < 3 {
				n["attachment"] = []any{g.node(depth + 1), g.node(depth + 1)}
			} else {
				n["inReplyTo"] = g.ref()
			}
		}
	}
	return n
}

// Whatever shape a document has, one that NormalizeStrict accepts has every
// value in its canonical form. The table above lists the shapes known to be
// left out; this guards against a shape nobody listed.
func TestNormalizeStrict_EveryValueOfAnAcceptedDocumentIsInTheCanonicalForm(t *testing.T) {
	rng := mrand.New(mrand.NewPCG(20261224, 4539))
	accepted, rejected := 0, 0
	for i := range 3000 {
		g := &markedDoc{rng: rng}
		doc := map[string]any{
			"@context": "https://www.w3.org/ns/activitystreams",
			"id":       "https://g.example/doc",
			"type":     "Create",
			"object":   g.node(0),
		}

		nq, err := NewProcessor().NormalizeStrict(doc)
		if errors.Is(err, ErrTooComplex) {
			// 作業量の見積もりで断られた文書は、この検査の対象ではない。
			continue
		}
		if err != nil {
			require.ErrorIs(t, err, ErrUnsignedStatements, "document %d: %v", i, doc)
			rejected++
			continue
		}
		accepted++
		markers := markersOf(t, doc)
		require.NotEmpty(t, markers)
		for _, m := range markers {
			if !strings.Contains(nq, m) {
				t.Fatalf("document %d was accepted but %s is not in its canonical form\ndoc: %v\nn-quads:\n%s", i, m, doc, nq)
			}
		}
		lenient, err := NewProcessor().Normalize(doc)
		require.NoError(t, err)
		require.Equal(t, lenient, nq, "document %d", i)
	}
	// どちらの側も十分に踏んでいること (生成器が片寄ると、何も確かめない)。
	assert.Greater(t, accepted, 300, "accepted documents")
	assert.Greater(t, rejected, 300, "rejected documents")
}

// A covered document passes; one with a predicate the signature does not
// cover fails, whatever its name compacts to.
func TestCheckStatementsCovered(t *testing.T) {
	require.NoError(t, NewProcessor().CheckStatementsCovered(signedNote()))

	for _, key := range []string{"_:@context", "_:@nest", "_:as:summary", "quoteUri"} {
		t.Run(key, func(t *testing.T) {
			doc := signedNote()
			noteOf(doc)[key] = map[string]any{"summary": forgedMarker}
			require.ErrorIs(t, NewProcessor().CheckStatementsCovered(doc), ErrUnsignedStatements)
		})
	}

	// 作業量の見積もりは、厳しくない正規化と同じに掛かる。
	deep := any("x")
	for range maxComplexityDepth + 1 {
		deep = map[string]any{"attachment": deep}
	}
	require.ErrorIs(t, NewProcessor().CheckStatementsCovered(map[string]any{"@context": "https://www.w3.org/ns/activitystreams", "attachment": deep}), ErrTooComplex)
}

// A predicate named `_:@context` comes out of compaction as a nested @context,
// which the verification interprets and the handlers do not.
func TestCompact_BlankNodePredicateBecomesAKeyword(t *testing.T) {
	doc := signedNote()
	noteOf(doc)["_:@context"] = map[string]any{"content": "@index"}
	out, err := NewProcessor().Compact(doc, InboxCompactContext())
	require.NoError(t, err)
	require.Contains(t, out["object"], "@context", "compact が予約語のキーを出力しなくなったら、このテストと CheckCompactedKeys の前提を見直す")
	require.ErrorIs(t, CheckCompactedKeys(out), ErrUnsignedStatements)
}

func TestCheckCompactedKeys(t *testing.T) {
	accepted := map[string]map[string]any{
		"top-level context": {"@context": []any{"https://www.w3.org/ns/activitystreams", map[string]any{"@vocab": "_:"}}, "id": "https://origin.example/n"},
		"value objects": {
			"name":    map[string]any{"@value": "a", "@language": "en"},
			"summary": []any{map[string]any{"@value": "1", "type": "xsd:integer"}},
		},
		"list": {
			"items": map[string]any{"@list": []any{"a", map[string]any{"id": "https://origin.example/n", "type": "Note"}}},
		},
		"keys that only contain @": {"a@b": "x", "": "y"},
	}
	for name, doc := range accepted {
		t.Run("accepts "+name, func(t *testing.T) {
			require.NoError(t, CheckCompactedKeys(doc))
		})
	}

	rejected := map[string]map[string]any{
		"@nest at the top level":    {"@nest": map[string]any{"summary": "cw"}},
		"nested @context":           {"object": map[string]any{"@context": map[string]any{"content": "@index"}}},
		"nested @context in a list": {"object": []any{"x", map[string]any{"tag": []any{map[string]any{"@context": "https://origin.example/c"}}}}},
		"@index":                    {"object": map[string]any{"name": map[string]any{"@value": "a", "@index": "i"}}},
		"@direction":                {"object": map[string]any{"name": map[string]any{"@value": "a", "@direction": "rtl"}}},
		"unknown keyword":           {"object": map[string]any{"@foo": "x"}},
		// InboxCompactContext は @id / @type を別名で出すので、残っているのは
		// compact が作ったものではない。
		"@id":   {"object": map[string]any{"@id": "https://origin.example/n"}},
		"@type": {"object": map[string]any{"@type": []any{}}},
		"@set":  {"tag": map[string]any{"@set": []any{"a"}}},
	}
	for name, doc := range rejected {
		t.Run("rejects "+name, func(t *testing.T) {
			require.ErrorIs(t, CheckCompactedKeys(doc), ErrUnsignedStatements)
		})
	}
}

// What compaction into InboxCompactContext puts out for values, references
// and lists that have no shorter form stays within what CheckCompactedKeys
// accepts, and a nested @context of the source document is not carried over.
func TestCheckCompactedKeys_AcceptsWhatCompactionPutsOut(t *testing.T) {
	doc := map[string]any{
		"@context": []any{"https://www.w3.org/ns/activitystreams", map[string]any{"x": "https://origin.example/ns#"}},
		"id":       "https://origin.example/notes/n1",
		"type":     "Note",
		"content":  map[string]any{"@value": "typed", "@type": "https://origin.example/ns#T"},
		"x:lang":   map[string]any{"@value": "hello", "@language": "en"},
		"x:num":    float64(3),
		"x:ref":    map[string]any{"@id": "https://origin.example/r"},
		"x:list":   map[string]any{"@list": []any{"a", map[string]any{"@id": "https://origin.example/r"}}},
		"nameMap":  map[string]any{"en": "name", "ja": "名前"},
		"attachment": []any{map[string]any{
			"@context":  map[string]any{"caption": "https://www.w3.org/ns/activitystreams#name"},
			"type":      "Document",
			"caption":   "scoped",
			"mediaType": "image/png",
		}},
	}
	p := NewProcessor()
	require.NoError(t, p.CheckStatementsCovered(doc))
	out, err := p.Compact(doc, InboxCompactContext())
	require.NoError(t, err)
	require.NoError(t, CheckCompactedKeys(out), "compacted: %v", out)

	// 検査が素通りではないこと: 値・言語・リストの形が実際に出力にある。
	raw, err := json.Marshal(out)
	require.NoError(t, err)
	for _, key := range []string{`"@value"`, `"@language"`, `"@list"`} {
		assert.Contains(t, string(raw), key)
	}
	attachment, ok := out["attachment"].(map[string]any)
	require.True(t, ok, "attachment: %v", out["attachment"])
	assert.Equal(t, "scoped", attachment["name"], "入れ子の @context の語は、受信用の語に揃う")
	assert.NotContains(t, attachment, "@context")
}

// A type or a predicate the context does not define becomes a blank node. A
// blank node type is a triple, but its name is not part of the canonical
// form; a blank node predicate with no value leaves no statement out. Both
// are refused although the statement counts match.
func TestNormalizeStrict_RejectsNamesTheSignatureDoesNotCover(t *testing.T) {
	cases := map[string]func(doc map[string]any){
		"undefined type":                    func(doc map[string]any) { doc["type"] = "delete" },
		"undefined type next to a defined":  func(doc map[string]any) { noteOf(doc)["type"] = []any{"Note", "note"} },
		"undefined predicate without value": func(doc map[string]any) { noteOf(doc)["Sensitive"] = []any{} },
		"keyword-like predicate without value": func(doc map[string]any) {
			noteOf(doc)["_:@type"] = []any{}
		},
	}
	for name, tamper := range cases {
		t.Run(name, func(t *testing.T) {
			doc := signedNote()
			tamper(doc)
			_, err := NewProcessor().NormalizeStrict(doc)
			require.ErrorIs(t, err, ErrUnsignedStatements)
		})
	}

	// 定義された述語の空の配列は、正当な文書が普通に送る (`"tag": []`)。
	doc := signedNote()
	noteOf(doc)["tag"] = []any{}
	_, err := NewProcessor().NormalizeStrict(doc)
	require.NoError(t, err)
}

// Two undefined type names canonicalize to the same n-quads, which is why the
// name must not reach the handlers.
func TestNormalize_UndefinedTypeNameIsNotInTheCanonicalForm(t *testing.T) {
	a, b := signedNote(), signedNote()
	a["type"], b["type"] = "Foo", "delete"
	na, err := NewProcessor().Normalize(a)
	require.NoError(t, err)
	nb, err := NewProcessor().Normalize(b)
	require.NoError(t, err)
	require.Equal(t, na, nb)
}

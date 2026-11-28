package mkqdriver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/elythia-network/elythia/internal/queue"
)

// benchActivity returns a Create activity whose Japanese note content makes
// the JSON about size bytes, written by json.Marshal like DeliverService does.
func benchActivity(tb testing.TB, size int) []byte {
	tb.Helper()
	note := map[string]any{
		"id":               "https://local.example/notes/9zzzzzzzzz",
		"type":             "Note",
		"attributedTo":     "https://local.example/users/9yyyyyyyyy",
		"to":               []string{"https://www.w3.org/ns/activitystreams#Public"},
		"cc":               []string{"https://local.example/users/9yyyyyyyyy/followers"},
		"published":        "2026-11-29T00:00:00.000Z",
		"_misskey_content": "",
		"content":          "",
	}
	act := map[string]any{
		"@context": []any{"https://www.w3.org/ns/activitystreams", "https://w3id.org/security/v1"},
		"id":       "https://local.example/notes/9zzzzzzzzz/activity",
		"type":     "Create",
		"actor":    "https://local.example/users/9yyyyyyyyy",
		"object":   note,
	}
	base, err := json.Marshal(act)
	if err != nil {
		tb.Fatal(err)
	}
	// 本文と MFM の 2 か所に同じ日本語を入れる (Misskey の Note と同じ)。
	const unit = "今日はいい天気ですね。散歩に行きました。"
	n := (size - len(base)) / (2*len(unit) + 7)
	text := strings.Repeat(unit, n)
	note["_misskey_content"] = text
	note["content"] = "<p>" + text + "</p>"
	out, err := json.Marshal(act)
	if err != nil {
		tb.Fatal(err)
	}
	return out
}

func benchDeliverPayload(tb testing.TB, size int) []byte {
	tb.Helper()
	p := queue.DeliverPayload{
		Inbox:        "https://remote.example/inbox",
		Body:         benchActivity(tb, size),
		KeyID:        "https://local.example/users/9yyyyyyyyy#main-key",
		SignerUserID: "9yyyyyyyyy",
		Digest:       "SHA-256=47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU=",
	}
	b, err := p.MarshalJSON()
	if err != nil {
		tb.Fatal(err)
	}
	return b
}

func benchInboxPayload(tb testing.TB, size int) []byte {
	tb.Helper()
	p := queue.InboxPayload{
		Body: benchActivity(tb, size),
		Headers: map[string]string{
			"Signature": `keyId="https://remote.example/users/a#main-key",algorithm="rsa-sha256",headers="(request-target) host date digest",signature="AAAA"`,
			"Digest":    "SHA-256=47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU=",
			"Date":      "Sun, 29 Nov 2026 00:00:00 GMT",
			"Host":      "local.example",
		},
	}
	b, err := p.MarshalJSON()
	if err != nil {
		tb.Fatal(err)
	}
	return b
}

// benchEncodeJobData / benchDecodeJobData write and read the job data the way
// mkq does (MarshalJobData / UnmarshalJobData, #4274).
func benchEncodeJobData(f framedPayload) ([]byte, error) { return f.MarshalJobData() }

func benchDecodeJobData(raw string) (framedPayload, error) {
	var f framedPayload
	// mkq は Redis から読んだ文字列を []byte にして渡す。
	err := f.UnmarshalJobData([]byte(raw))
	return f, err
}

var benchSizes = []struct {
	name string
	size int
}{{"5.7KB", 5700}, {"16KB", 16384}}

// BenchmarkJobDataStages measures each stage of a deliver / inbox job that
// reads or writes the whole payload (#4274): the job data mkq writes, the job
// data mkq reads back, and the task payload decode.
//
// `go test -run '^$' -bench BenchmarkJobDataStages -cpu 1 ./internal/queue/driver/mkqdriver/`。
// #4274 の前 (mkq の json.Marshal / json.Unmarshal と、payload の json.Unmarshal) は、
// 日本語の 16KB の本文で 52µs / 64µs / 54µs だった。
func BenchmarkJobDataStages(b *testing.B) {
	for _, s := range benchSizes {
		deliver := benchDeliverPayload(b, s.size)
		inbox := benchInboxPayload(b, s.size)
		framed := trustedFramedPayload(queue.TaskTypeDeliver, deliver)
		data, err := benchEncodeJobData(framed)
		if err != nil {
			b.Fatal(err)
		}
		inboxData, err := benchEncodeJobData(trustedFramedPayload(queue.TaskTypeInbox, inbox))
		if err != nil {
			b.Fatal(err)
		}
		b.Run("deliver/enqueue/"+s.name, func(b *testing.B) {
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			for b.Loop() {
				if _, err := benchEncodeJobData(framed); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("deliver/buildJob/"+s.name, func(b *testing.B) {
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			for b.Loop() {
				if _, err := benchDecodeJobData(string(data)); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("deliver/decodePayload/"+s.name, func(b *testing.B) {
			b.SetBytes(int64(len(deliver)))
			b.ReportAllocs()
			for b.Loop() {
				if _, err := queue.DecodeDeliverPayload(deliver); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("inbox/buildJob/"+s.name, func(b *testing.B) {
			b.SetBytes(int64(len(inboxData)))
			b.ReportAllocs()
			for b.Loop() {
				if _, err := benchDecodeJobData(string(inboxData)); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("inbox/decodePayload/"+s.name, func(b *testing.B) {
			b.SetBytes(int64(len(inbox)))
			b.ReportAllocs()
			for b.Loop() {
				if _, err := queue.DecodeInboxPayload(inbox); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

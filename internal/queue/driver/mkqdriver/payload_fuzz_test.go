package mkqdriver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/elythia-network/elythia/internal/queue"
)

// FuzzActivityBodyRoundTrip passes an inbox activity through every writer
// shape (the payload as this release writes it, and the #3614 compact shape),
// frames it the way mkq stores job data (MarshalJobData / UnmarshalJobData),
// and checks that the worker reads the
// same bytes back.
//
// **queue が付ける driver.WithVerbatimJSONPayload の印の裏付けもここで取る。**
// 印の付いた payload は検査せずに埋め込むので、配送・受信の payload がどの形でも
// encoding/json と同じ書き方であることが要る。書き方が違えば、埋め込んだ本文が
// 書いた data が json.Marshal の書くものと変わって落ちる (mkq は印の付いた
// payload を MarshalJobData で検査せずに書く、#4274。以前は mkq の json.Marshal が
// 書き直した)。
//
// **encoding/json の json.RawMessage の書き方に依存している** (空白を詰める・
// HTML の文字をエスケープする以外は書き直さない)。Go の版を上げてそれが変わった
// ときに落ちるよう、種 (testdata/fuzz/FuzzActivityBodyRoundTrip) には #3614 の
// レビューで試した壊れ方 (エスケープ列・数値の表記・重複したキー・NUL・
// U+2028 / U+2029・BOM・空白・壊れた JSON・深さの境目) を入れてある。CI では種
// だけが走る。広く回すときは
// `go test -run '^$' -fuzz FuzzActivityBodyRoundTrip ./internal/queue/driver/mkqdriver/`。
func FuzzActivityBodyRoundTrip(f *testing.F) {
	f.Fuzz(func(t *testing.T, body []byte) {
		ip := queue.InboxPayload{
			Body:    body,
			Method:  "POST",
			Path:    "/inbox?a=1&b=<x>",
			Headers: map[string]string{"Digest": "SHA-256=x", "Signature": `keyId="https://remote.example/u#k&<>"`},
		}
		current, err := ip.MarshalJSON()
		if err != nil {
			t.Fatalf("MarshalJSON: %v", err)
		}
		compact, err := ip.MarshalCompactJSON()
		if err != nil {
			t.Fatalf("MarshalCompactJSON: %v", err)
		}
		dp := queue.DeliverPayload{Inbox: "https://remote.example/inbox?a=1&b=<x>", Body: body, KeyID: "k&<>", SignerUserID: "u1"}
		deliverCompact, err := dp.MarshalCompactJSON()
		if err != nil {
			t.Fatalf("deliver MarshalCompactJSON: %v", err)
		}
		deliverCurrent, err := dp.MarshalJSON()
		if err != nil {
			t.Fatalf("deliver MarshalJSON: %v", err)
		}
		for name, payload := range map[string][]byte{"current": current, "compact": compact} {
			for _, frame := range []func(string, []byte) framedPayload{newFramedPayload, compactFramedPayload, trustedFramedPayload} {
				// mkq と同じく data を MarshalJobData で書き、失敗は包んで返す。
				var data []byte
				err := addFramed(frame(queue.TaskTypeInbox, payload), queue.TaskTypeInbox, payload, func(fp framedPayload) error {
					b, err := fp.MarshalJobData()
					if err != nil {
						return fmt.Errorf("mkq: marshal payload: %w", err)
					}
					assertWritesWhatJSONMarshalWrites(t, name, fp, b)
					data = b
					return nil
				})
				if err != nil {
					t.Fatalf("%s: add: %v", name, err)
				}
				var back framedPayload
				if err := back.UnmarshalJobData(data); err != nil || back.readErr != nil {
					t.Fatalf("%s: unmarshal data %q: %v / %v", name, data, err, back.readErr)
				}
				if !bytes.Equal(back.payload(), payload) {
					t.Fatalf("%s: payload changed:\n got %q\nwant %q", name, back.payload(), payload)
				}
				got, err := queue.DecodeInboxPayload(back.payload())
				if err != nil {
					t.Fatalf("%s: decode: %v", name, err)
				}
				if !bytes.Equal(got.Body, body) || (got.Body == nil) != (body == nil) {
					t.Fatalf("%s: body changed:\n got %q\nwant %q", name, got.Body, body)
				}
				if got.Path != ip.Path || got.Method != ip.Method || got.Headers["Signature"] != ip.Headers["Signature"] {
					t.Fatalf("%s: fields changed: %+v", name, got)
				}
			}
		}

		// 配送の payload も、印を付けて埋め込んだまま元のバイト列に戻ること。
		for name, payload := range map[string][]byte{"deliver current": deliverCurrent, "deliver compact": deliverCompact} {
			fp := trustedFramedPayload(queue.TaskTypeDeliver, payload)
			data, err := fp.MarshalJobData()
			if err != nil {
				t.Fatalf("%s: marshal data: %v", name, err)
			}
			assertWritesWhatJSONMarshalWrites(t, name, fp, data)
			var back framedPayload
			if err := back.UnmarshalJobData(data); err != nil || back.readErr != nil {
				t.Fatalf("%s: unmarshal data %q: %v / %v", name, data, err, back.readErr)
			}
			if !bytes.Equal(back.payload(), payload) {
				t.Fatalf("%s: a marked payload changed:\n got %q\nwant %q", name, back.payload(), payload)
			}
			got, err := queue.DecodeDeliverPayload(back.payload())
			if err != nil {
				t.Fatalf("%s: decode: %v", name, err)
			}
			if !bytes.Equal(got.Body, body) || (got.Body == nil) != (body == nil) {
				t.Fatalf("%s: body changed:\n got %q\nwant %q", name, got.Body, body)
			}
		}
	})
}

// FuzzFramedPayloadRoundTrip frames an arbitrary task payload (plugins may
// enqueue any bytes) in every unmarked writer shape, stores it the way mkq
// stores job data, and checks that the worker reads the same bytes back.
//
// 包みの側は、本文と違ってプラグインが任意のバイト列を積める。埋め込めないものは
// 以前の形に戻すので、どんな入力でも読み戻したバイト列が一致すること。種
// (testdata/fuzz/FuzzFramedPayloadRoundTrip) は FuzzActivityBodyRoundTrip と同じ
// 壊れ方に、包みの深さの境目 (driver.MaxFramedJSONDepth) と、オブジェクトでない
// JSON を足したもの。広く回すときは
// `go test -run '^$' -fuzz FuzzFramedPayloadRoundTrip ./internal/queue/driver/mkqdriver/`。
func FuzzFramedPayloadRoundTrip(f *testing.F) {
	f.Fuzz(func(t *testing.T, payload []byte) {
		for name, frame := range map[string]func(string, []byte) framedPayload{
			"current": newFramedPayload,
			"compact": compactFramedPayload,
		} {
			var data []byte
			err := addFramed(frame("plugin:x", payload), "plugin:x", payload, func(fp framedPayload) error {
				b, err := fp.MarshalJobData()
				if err != nil {
					return fmt.Errorf("mkq: marshal payload: %w", err)
				}
				assertWritesWhatJSONMarshalWrites(t, name, fp, b)
				data = b
				return nil
			})
			if err != nil {
				t.Fatalf("%s: add: %v", name, err)
			}
			var back framedPayload
			if err := back.UnmarshalJobData(data); err != nil || back.readErr != nil {
				t.Fatalf("%s: unmarshal data %q: %v / %v", name, data, err, back.readErr)
			}
			if back.Type != "plugin:x" {
				t.Fatalf("%s: type changed: %q", name, back.Type)
			}
			if !bytes.Equal(back.payload(), payload) {
				t.Fatalf("%s: payload changed:\n got %q\nwant %q", name, back.payload(), payload)
			}
		}
	})
}

// assertWritesWhatJSONMarshalWrites fails the test unless data, written by
// fp.MarshalJobData, is what json.Marshal writes for fp: the BullMQ data field
// keeps its shape, and a marked payload is valid JSON.
func assertWritesWhatJSONMarshalWrites(t *testing.T, name string, fp framedPayload, data []byte) {
	t.Helper()
	want, err := json.Marshal(fp)
	if err != nil {
		t.Fatalf("%s: json.Marshal rejects data MarshalJobData wrote (%q): %v", name, data, err)
	}
	if !bytes.Equal(want, data) {
		t.Fatalf("%s: MarshalJobData wrote\n%q\njson.Marshal writes\n%q", name, data, want)
	}
}

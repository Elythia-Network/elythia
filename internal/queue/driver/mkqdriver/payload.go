// Package mkqdriver implements queue/driver against mkq
// (github.com/elythia-network/mkq), a BullMQ-compatible Go-native job queue.
//
// Wire format note: every job mkqdriver enqueues carries a small
// framing wrapper {type, bodyJson} ({type, body} when the payload cannot be
// embedded as JSON, #3614) as its mkq payload. The wrapper is
// what the worker dispatches on; the BullMQ Job.name field is set to
// the same task type for ad-hoc Add calls (so bull-board / Misskey
// admin UI sees the task type natively), but mkq schedule API does
// not currently allow overriding the per-fire job name and will use
// the queue name there. The dispatch logic ignores Job.name for that
// reason.
package mkqdriver

import (
	"encoding/json"
	"slices"

	"github.com/elythia-network/mkq"

	"github.com/elythia-network/elythia/internal/queue/driver"
)

// mkq は data の読み書きにこの 2 つのメソッドを使い、json.Marshal /
// json.Unmarshal を通さない (#4274)。名前が変わって黙って使われなくなるのを
// ここで止める。
var (
	_ mkq.JobDataMarshaler   = framedPayload{}
	_ mkq.JobDataUnmarshaler = (*framedPayload)(nil)
)

// framedPayload wraps the driver-level (taskType, []byte) tuple into
// a single value so mkq.Queue[framedPayload] can carry every flavour
// of mk-go job without per-task generic explosion.
//
// The payload is opaque bytes: callers may pass arbitrary payloads
// (including non-JSON test inputs). It is stored in one of two fields:
//
//   - BodyJSON ("bodyJson") holds JSON that survives being embedded
//     verbatim (driver.IsVerbatimJSON)
//   - Body ("body", base64) holds everything else, and every job
//     written before #3614
//
// Use newFramedPayload to build one and payload to read it back. The reader
// accepts both shapes, so jobs enqueued by an older process (retries stay in
// Redis for about 32 hours, longer when held by the delivery breaker) keep
// working after an upgrade. Writers use the BodyJSON shape while
// driver.CompactJobPayloads is enabled.
//
// Body (base64) だけでは、配送と受信の payload はそれ自体が JSON で、中の本文も
// すでに base64 なので、Redis に本文の約 1.86 倍で載る (#3614)。
//
// **新しい形は別の key (bodyJson) に置く。** body の値を文字列からオブジェクトに
// 変えると、古い版の Elythia が []byte として読もうとして job の組み立て
// (mkq の buildJob) ごと失敗し、管理画面の一覧も 1 件のせいで全体が読めなくなる。
// 別の key なら古い版は知らない key として無視し、本文の無い job として扱う
// (どうなるかは docs/divergence/config.md)。
//
// **JSON のメソッド (MarshalJSON / UnmarshalJSON) を持たせない。** json.Marshal は
// メソッドの出力をもう一度走査する。mkq が data を読み書きする口は、mkq の
// JobDataMarshaler / JobDataUnmarshaler (MarshalJobData / UnmarshalJobData) で
// 受ける (#4274)。
type framedPayload struct {
	Type string `json:"type"`
	// Delayed marks a job enqueued with a delay (driver.WithProcessIn), whose
	// wait is not congestion (newDispatchHandler). mkq は Job に delay を出さず、
	// Redis の delay も wait へ移すときに 0 になるので、積む側で印を付ける。
	// 知らない版は無視する。bodyJson を最後の欄に保つため、その前に置く。
	Delayed  bool            `json:"delayed,omitempty"`
	Body     []byte          `json:"body,omitempty"`
	BodyJSON json.RawMessage `json:"bodyJson,omitempty"`

	// trusted marks a BodyJSON the caller promised to be valid JSON written
	// the way encoding/json writes it (driver.WithVerbatimJSONPayload), so
	// MarshalJobData embeds it without the check json.Marshal makes.
	trusted bool

	// readErr is the error json.Unmarshal returned for job data that
	// UnmarshalJobData could not read. The worker fails the job with it
	// (newDispatchHandler); the inspector lists the job without its data
	// (unreadableJobData).
	readErr error
}

// MarshalJobData implements mkq.JobDataMarshaler. It writes the same bytes as
// json.Marshal(f).
//
// **約束された payload だけ、検査せずに継ぎ足す** (#4274)。配送と受信の payload は
// MarshalCompactJSON が encoding/json と同じ書き方で組み立て、本文は投稿ごとに
// 1 度 json.Valid を通している。json.Marshal に渡すと、宛先の数だけ全体を
// 検査し直す (日本語の 16KB の本文で 1 件あたり約 60µs)。約束の無い payload は
// 今までどおり json.Marshal に任せ、失敗したら addFramed が以前の形に戻す。
func (f framedPayload) MarshalJobData() ([]byte, error) {
	if !f.trusted || !f.embedded() || len(f.Body) > 0 {
		return json.Marshal(f)
	}
	typ, err := json.Marshal(f.Type)
	if err != nil {
		return nil, err
	}
	out := append([]byte(`{"type":`), typ...)
	if f.Delayed {
		out = append(out, `,"delayed":true`...)
	}
	out = append(out, `,"bodyJson":`...)
	// 容量を足し算で求めると CodeQL が overflow を指摘する
	// (go/allocation-size-overflow、queue の appendActivityBody と同じ)。
	out = slices.Grow(out, len(f.BodyJSON))
	out = append(out, f.BodyJSON...)
	return append(out, '}'), nil
}

// UnmarshalJobData implements mkq.JobDataUnmarshaler. Data json.Unmarshal
// reads gives the same result; the bodyJson value is not validated, so data
// json.Unmarshal rejects only inside bodyJson is read as well. Data that
// cannot be read at all is kept as is in Body, with the error in readErr, and
// UnmarshalJobData returns nil.
//
// MarshalJobData と json.Marshal は bodyJson を最後の欄に書くので、その中身は
// 検査せずに切り出す (driver.SplitTrailingField)。それ以外の形 (以前の base64 の
// 形、BullMQ など他の書き手のジョブ) と、途中で切れた data は json.Unmarshal で
// 読む。中身は task の payload で、配送と受信は自分の UnmarshalJSON で読む。
//
// **読めない data でもエラーを返さない** (#4274)。mkq v1.7.0 までの
// ListJobs は 1 件の失敗で全体を返さず、管理画面の一覧のそのページが丸ごと
// 読めなくなった。v1.8.0 からは ListedJob.Err に入れて一覧を返すが、Data は
// ゼロ値になり、一覧に出すバイト数も分からない。一覧には、その 1 件を中身を
// 出さずに載せる (unreadableJobData。task type は Job.name に落ちる)。worker は
// readErr で job を再試行せずに失敗にする (#4407)。
func (f *framedPayload) UnmarshalJobData(data []byte) error {
	if head, _, value, ok := driver.SplitTrailingField(data, "bodyJson"); ok {
		// head が読めなければ data 全体も読めないので、下の json.Unmarshal に
		// 任せる。
		if json.Unmarshal(head, f) == nil {
			f.BodyJSON = value
			return nil
		}
	}
	if err := json.Unmarshal(data, f); err != nil {
		*f = framedPayload{Body: data, readErr: err}
	}
	return nil
}

// newFramedPayload frames payload for writing: the #3614 shape when
// driver.CompactJobPayloads is enabled, the pre-#3614 base64 shape otherwise.
//
// 書く側の切り替えはこの関数と queue の activity_body.go の 2 か所で、どちらも
// driver.CompactJobPayloads だけを見る (#3614 は 2 段に分けて出した)。
func newFramedPayload(taskType string, payload []byte) framedPayload {
	return framePayload(taskType, payload, false)
}

// framePayload is newFramedPayload for a payload the caller may have marked
// with driver.WithVerbatimJSONPayload.
func framePayload(taskType string, payload []byte, verbatim bool) framedPayload {
	if !driver.CompactJobPayloads {
		return legacyFramedPayload(taskType, payload)
	}
	if verbatim {
		return trustedFramedPayload(taskType, payload)
	}
	return compactFramedPayload(taskType, payload)
}

// trustedFramedPayload is compactFramedPayload without the byte-for-byte
// check, for a payload the caller marked with driver.WithVerbatimJSONPayload.
//
// 検査は飛ばすが、オブジェクトの形かどうかだけは見る (1 バイト目で足りる)。
// **mkq も検査し直さない** (MarshalJobData、#4274)。約束が破れていれば、壊れた
// data がそのまま Redis に載る。印を付けるのは、どの枝でも encoding/json が書くか
// json.Valid を通した値を継ぎ足す配送と受信の payload (MarshalJSON) だけで、
// FuzzActivityBodyRoundTrip がそれを確かめる。
func trustedFramedPayload(taskType string, payload []byte) framedPayload {
	if len(payload) > 0 && payload[0] == '{' {
		return framedPayload{Type: taskType, BodyJSON: json.RawMessage(payload), trusted: true}
	}
	return compactFramedPayload(taskType, payload)
}

// compactFramedPayload frames payload in the #3614 shape, embedding it
// verbatim when it is JSON that round-trips byte for byte. The embedded shape
// is only a candidate: when mkq fails to marshal it (not valid JSON), retry
// with legacyFramedPayload (addFramed).
func compactFramedPayload(taskType string, payload []byte) framedPayload {
	// オブジェクトと配列に限る (task の payload はどれもオブジェクト)。"hello" の
	// ような文字列も形の検査は通るので、ここで外して Marshal の失敗を減らす。
	// 深さは本文の上限より数段多く見る (driver.MaxFramedJSONDepth の doc)。
	if len(payload) > 0 && (payload[0] == '{' || payload[0] == '[') &&
		driver.IsVerbatimJSONWithin(payload, driver.MaxFramedJSONDepth) {
		return framedPayload{Type: taskType, BodyJSON: json.RawMessage(payload)}
	}
	return legacyFramedPayload(taskType, payload)
}

// addFramed hands framed to add, and retries with the legacy shape when add
// fails because the embedded payload turned out not to be valid JSON.
//
// 印の無い payload の文法の検査は、MarshalJobData の json.Marshal に任せている
// (driver.ClassifyJSONEmbedding) ので、埋め込みの候補が JSON として読めなければ、
// ここで以前の形に戻す。Marshal は Redis に触る前に失敗するので、二重に積むことは
// 無い。
func addFramed(framed framedPayload, taskType string, payload []byte, add func(framedPayload) error) error {
	err := add(framed)
	if err != nil && framed.embedded() && driver.IsInvalidRawJSON(err) {
		return add(legacyFramedPayload(taskType, payload))
	}
	return err
}

// legacyFramedPayload frames payload in the pre-#3614 base64 shape.
func legacyFramedPayload(taskType string, payload []byte) framedPayload {
	return framedPayload{Type: taskType, Body: payload}
}

// embedded reports whether f carries its payload in BodyJSON.
func (f framedPayload) embedded() bool {
	return len(f.BodyJSON) > 0
}

// payload returns the framed bytes from either shape.
func (f framedPayload) payload() []byte {
	// null は「無い」と同じに扱う (RawMessage は null をそのまま持つ)。
	if len(f.BodyJSON) > 0 && string(f.BodyJSON) != "null" {
		return f.BodyJSON
	}
	return f.Body
}

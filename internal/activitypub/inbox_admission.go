package activitypub

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"
)

// InboxDateSkew bounds how far the signed Date may be from our clock.
//
// **これが無いと、署名済みリクエストを永久に再投函できる。** host が署名対象
// かつ自ホスト一致なので他所へは転用できず、各ハンドラも冪等なので単発の再送は
// ほぼ無害だが、Undo(Follow) / Undo(Block) のような**古い活動を後から差し込む**
// 形で連合の状態を巻き戻せる。
//
// 300 秒は upstream (@peertube/http-signature の parseRequest 既定 clockSkew)
// と同値。ここを詰めると時刻がずれている peer からの配送を落とすので揃える。
const InboxDateSkew = 5 * time.Minute

// nowFuncForAdmission is time.Now, replaced in tests.
var nowFuncForAdmission = time.Now

// Inbox admission errors mirror the 401 conditions Misskey's
// ActivityPubServerService.inbox enforces before queueing an inbound activity.
var (
	// ErrInboxRequestTargetUnsigned is returned when `(request-target)` is not
	// part of the signed header set. upstream の parseRequest は
	// `headers: ['(request-target)', 'host', 'date']` を必須にするため、これが
	// 署名されていないと 401 になる。署名が HTTP method/path に束縛されない
	// 非準拠署名を弾く (#2087)。
	ErrInboxRequestTargetUnsigned = errors.New("inbox: (request-target) is not signed")
	// ErrInboxDateUnsigned is returned when `date` is not part of the signed
	// header set (upstream parseRequest の必須 header、#2087)。
	ErrInboxDateUnsigned = errors.New("inbox: date header is not signed")
	// ErrInboxHostUnsigned is returned when `host` is not part of the signed
	// header set. Upstream requires the Host header to be covered by the
	// signature so it cannot be swapped after signing.
	ErrInboxHostUnsigned = errors.New("inbox: host header is not signed")
	// ErrInboxHostMismatch is returned when the Host header does not equal the
	// configured host. This binds the signature to this server's own inbox.
	ErrInboxHostMismatch = errors.New("inbox: host header does not match configured host")
	// ErrInboxDigestUnsigned is returned when `digest` is not part of the
	// signed header set. Without it the Digest value is not authenticated and
	// the body could be replaced while the signature still verifies.
	ErrInboxDigestUnsigned = errors.New("inbox: digest header is not signed")
	// ErrInboxDigestMissing is returned when the request carries no Digest header.
	ErrInboxDigestMissing = errors.New("inbox: digest header is missing")
	// ErrInboxDigestMalformed is returned when the Digest header is not of the
	// form `algorithm=value`.
	ErrInboxDigestMalformed = errors.New("inbox: digest header is malformed")
	// ErrInboxDigestAlgo is returned when the Digest algorithm is not SHA-256.
	ErrInboxDigestAlgo = errors.New("inbox: unsupported digest algorithm")
	// ErrInboxDigestMismatch is returned when the SHA-256 of the body does not
	// match the Digest value (body integrity violation).
	ErrInboxDigestMismatch = errors.New("inbox: digest does not match request body")
	// ErrInboxDateSkew is returned when the signed Date is further from our
	// clock than InboxDateSkew allows (replay window).
	ErrInboxDateSkew = errors.New("inbox: date is outside the accepted clock skew")
	// ErrInboxCreatedSkew is returned when (created) is signed and the created
	// parameter is further from our clock than InboxDateSkew allows (#4438).
	ErrInboxCreatedSkew = errors.New("inbox: signature created time is outside the accepted clock skew")
	// ErrInboxSignatureExpired is returned when (expires) is signed and the
	// expires parameter is in the past (#4438).
	ErrInboxSignatureExpired = errors.New("inbox: signature has expired")
	// ErrInboxSignatureTimeMissing is returned when (created) or (expires) is
	// signed but the Signature header has no readable parameter for it.
	ErrInboxSignatureTimeMissing = errors.New("inbox: signed (created) or (expires) has no parameter")
)

// VerifyInboxAdmission performs the body-integrity and host-binding checks that
// Misskey applies to every inbound activity before it is queued (see
// ActivityPubServerService.inbox). It is the authoritative Digest verification
// for mk-go: the generic signature verifier only validates the Digest header
// *format*, while this function recomputes SHA-256(body) and compares it.
//
// The checks, mirroring upstream:
//   - host must be signed and equal expectedHost (skipped when expectedHost is
//     empty, e.g. unit tests / unconfigured callers that cannot compare);
//   - digest must be signed;
//   - the Digest header must be `SHA-256=<base64>` and its value must equal
//     base64(sha256(body)), compared in constant time;
//   - the Date must be within InboxDateSkew of our clock, so a captured request
//     cannot be re-posted indefinitely.
//
// parsed is the parsed Signature header (parsed.Headers is the signed header
// set), hostHeader is the request Host, dateHeader is the Date as signed (use
// InboxDateHeader to resolve it), digestHeader is the Digest as signed (use
// SignedHeaderValue: repeated values joined, #4438), and body is the raw
// request body. A non-nil error means the request must be
// rejected with 401.
func VerifyInboxAdmission(parsed *ParsedSignature, hostHeader, expectedHost, dateHeader, digestHeader string, body []byte) error {
	if parsed == nil {
		return errors.New("inbox: missing parsed signature")
	}

	if err := verifySignedTarget(parsed, hostHeader, expectedHost, dateHeader); err != nil {
		return err
	}

	// digest: 署名対象であること。署名されていないと Digest 値が認証されず、
	// 署名を保ったまま body を差し替えられる。
	if !containsHeaderFold(parsed.Headers, "digest") {
		return ErrInboxDigestUnsigned
	}

	algo, value, ok := splitDigestHeader(digestHeader)
	if !ok {
		if strings.TrimSpace(digestHeader) == "" {
			return ErrInboxDigestMissing
		}
		return ErrInboxDigestMalformed
	}
	if !strings.EqualFold(algo, "SHA-256") {
		return ErrInboxDigestAlgo
	}

	sum := sha256.Sum256(body)
	want := base64.StdEncoding.EncodeToString(sum[:])
	if subtle.ConstantTimeCompare([]byte(want), []byte(value)) != 1 {
		return ErrInboxDigestMismatch
	}
	return nil
}

// verifySignedTarget checks the parts of the admission that bind a signature
// to this request: the signed (request-target), date and host, the Date's clock
// skew, and that Host is this server. It is shared by VerifyInboxAdmission and
// VerifyFetchAdmission.
func verifySignedTarget(parsed *ParsedSignature, hostHeader, expectedHost, dateHeader string) error {
	// (request-target) / date: 署名対象であること (upstream parseRequest の必須
	// header ['(request-target)', 'host', 'date'] 相当、#2087)。host と違い configured
	// host への依存が無いので expectedHost に関わらず必須。production の正規 peer
	// (Misskey/Mastodon 等) も mk-go 自身の deliver も 4 header を署名する。
	if !containsHeaderFold(parsed.Headers, "(request-target)") {
		return ErrInboxRequestTargetUnsigned
	}
	if !containsHeaderFold(parsed.Headers, "date") {
		return ErrInboxDateUnsigned
	}
	if err := verifyDateSkew(dateHeader); err != nil {
		return err
	}
	if err := verifySignatureTimes(parsed); err != nil {
		return err
	}

	// host: 署名対象 + 自ホスト一致。expectedHost が未設定の呼び出し元
	// (config 非配線のテスト等) では比較対象が無いため host check 全体を skip する。
	// production では router が config.Host を必ず配線するので upstream と等価。
	if expectedHost != "" {
		if !containsHeaderFold(parsed.Headers, "host") {
			return ErrInboxHostUnsigned
		}
		if !strings.EqualFold(strings.TrimSpace(hostHeader), expectedHost) {
			return ErrInboxHostMismatch
		}
	}
	return nil
}

// ErrFetchHostNotConfigured is returned by VerifyFetchAdmission when the caller
// has no host to bind the signature to.
var ErrFetchHostNotConfigured = errors.New("fetch: expected host is not configured")

// ErrFetchDateUnreadable is returned by VerifyFetchAdmission when the Date is
// missing or cannot be parsed, so its clock skew cannot be checked.
var ErrFetchDateUnreadable = errors.New("fetch: date is missing or unreadable")

// VerifyFetchAdmission performs the checks a signed GET must pass before its
// signer is trusted to read a non-public object (#3914): (request-target),
// date and host must be signed, Host must equal expectedHost, and the Date must
// be readable and within InboxDateSkew. There is no body, so there is no Digest
// check.
//
// Unlike VerifyInboxAdmission, an empty expectedHost is an error rather than a
// skipped check.
func VerifyFetchAdmission(parsed *ParsedSignature, hostHeader, expectedHost, dateHeader string) error {
	if parsed == nil {
		return errors.New("fetch: missing parsed signature")
	}
	// **自ホストとの一致を飛ばさない。** 受信と違い、ここを通ると見せない投稿を
	// 返す。host を縛らないと、ある人が他のサーバーへ送った署名付き GET を、
	// 受け取ったサーバーがこちらへ送り直すだけで、その人として読める。
	if expectedHost == "" {
		return ErrFetchHostNotConfigured
	}
	if err := verifySignedTarget(parsed, hostHeader, expectedHost, dateHeader); err != nil {
		return err
	}
	// **読めない Date は通さない。** 受信は upstream に合わせて素通しにしている
	// (verifyDateSkew) が、それでは読めない Date を署名した GET を期限なく使い
	// 回せる。正規の peer は HTTP-date を送るので、落としても困るのはここで見せる
	// 投稿だけで、公開の投稿は署名を見ずに返る。
	if _, ok := parseSignatureDate(strings.TrimSpace(dateHeader)); !ok {
		return ErrFetchDateUnreadable
	}
	return nil
}

// InboxDateHeader resolves the date value to check the clock skew against.
//
// upstream の parser は `X-Date` を `Date` より優先するが、**署名されている
// ときだけ優先させる (#3037)。**
//
// `date` は署名必須にしてあるのに対し、`x-date` は普通どの peer も署名しない。
// 無条件に優先すると、**捕まえたリクエストに新しい `X-Date` を足すだけで
// clockSkew 検査を迂回できる** — 署名は元の `Date` に対して作られているので
// そのまま通り、`Digest` も body も変わらないので他の検査も全部通る。
// つまり、一度盗聴できた配送を**永久に再投函**できる。skew 検査はその窓を
// 閉じるためにあるので、迂回できるなら意味が無い。
//
// **`x-date` を署名している peer は今までどおり。** その場合は値を差し替え
// られない (署名が壊れる) ので、優先しても窓は閉じたまま。
//
// **値は署名と同じくつないで読む (#4438)。** 署名の対象は同じ名前のヘッダーの値を
// `, ` でつなぐので、最初の値だけで時刻を見ると、署名済みの Date を `, ` の位置で
// 2 行に分けて送り直すだけで (1 行目は `Tue` のような読めない値になり、読めない値は
// 通すので) ずれの検査を迂回して再投函できる。
func InboxDateHeader(h http.Header, signedHeaders []string) string {
	if v := SignedHeaderValue(h, "X-Date"); v != "" && containsHeaderFold(signedHeaders, "x-date") {
		return v
	}
	return SignedHeaderValue(h, "Date")
}

// SignedHeaderValue returns the value of header name as an HTTP signature
// signs it: every value joined with ", " in the order received (Cavage draft
// 12, 2.3; #4438). The Signature header itself keeps its first value.
//
// 受付で中身を見るヘッダー (Date・Digest) も、この値で見る。署名の対象と違う値を
// 見ると、署名を保ったまま検査だけをすり抜けられる。
func SignedHeaderValue(h http.Header, name string) string {
	if strings.EqualFold(name, "Signature") {
		return h.Get(name)
	}
	return strings.Join(h.Values(name), ", ")
}

// verifySignatureTimes checks the hs2019 (created) / (expires) of parsed
// when the signature covers them (#4438): created must be within
// InboxDateSkew of our clock, and expires must not be in the past.
//
// date の署名は今までどおり必須 (upstream の parseRequest と同じ)。(created) /
// (expires) は、署名に入っているときだけ追加で見る。署名に入っていない値は相手が
// 書き換えられるので見ない。
func verifySignatureTimes(parsed *ParsedSignature) error {
	now := nowFuncForAdmission()
	if containsHeaderFold(parsed.Headers, "(created)") {
		if !parsed.HasCreated {
			return ErrInboxSignatureTimeMissing
		}
		if !withinSkew(now, parsed.Created) {
			return ErrInboxCreatedSkew
		}
	}
	if containsHeaderFold(parsed.Headers, "(expires)") {
		if !parsed.HasExpires {
			return ErrInboxSignatureTimeMissing
		}
		if now.After(time.Unix(parsed.Expires, 0)) {
			return ErrInboxSignatureExpired
		}
	}
	return nil
}

// verifyDateSkew rejects a Date too far from our clock.
//
// **読めない値と空は通す。** upstream も `new Date(...)` が Invalid Date に
// なると `Math.abs(NaN) > skew` が false になって素通りする。ここだけ厳しく
// すると、JS では解釈できて Go では解釈できない書式を送ってくる peer からの
// 配送を落とす。値を差し替えれば署名が壊れる (date は署名対象を必須にして
// ある) ので、緩くても再投函の穴にはならない。
func verifyDateSkew(dateHeader string) error {
	raw := strings.TrimSpace(dateHeader)
	if raw == "" {
		return nil
	}
	t, ok := parseSignatureDate(raw)
	if !ok {
		return nil
	}
	if !withinSkew(nowFuncForAdmission(), t.Unix()) {
		return ErrInboxDateSkew
	}
	return nil
}

// withinSkew reports whether the Unix time unix is within InboxDateSkew of
// now.
//
// **秒の整数で比べる (#4438)。** time.Time の Sub は範囲の外で最小の Duration に
// 飽和し、符号を反転しても負のまま残る。そのため約 292 年より先の時刻が、ずれの
// 検査を素通りしていた (Date: ... 2400 や created=20000000000)。
func withinSkew(now time.Time, unix int64) bool {
	limit := int64(InboxDateSkew / time.Second)
	n := now.Unix()
	// 差を取る前に範囲を見る (差そのものが int64 を溢れないように)。
	return unix >= n-limit && unix <= n+limit
}

// parseSignatureDate accepts the HTTP-date forms Go knows, plus the two forms
// upstream's `new Date()` accepts that Go's http.ParseTime does not.
//
// **「読めない値は通す」は upstream と同じ寛容さのときだけ成立する。**
// `http.ParseTime` が読むのは RFC1123 (GMT) / RFC850 / ANSIC の 3 つだけで、
// **RFC1123Z (`... +0000`) と ISO8601 (`2009-11-10T23:00:00Z`) は失敗する**
// 一方、JS の `new Date()` は両方読む。この差があると、そういう Date を出す
// peer からの署名付きリクエストは**30 日前のものでも skew 検査を丸ごと飛ばして
// 通る** — replay guard の記録 (processors.InboxReplayRecordTTL) が切れた後は、同じ
// activity を無期限に再投函できる。`InboxDateSkew` が存在する理由そのものの層。
func parseSignatureDate(raw string) (time.Time, bool) {
	if t, err := http.ParseTime(raw); err == nil {
		return t, true
	}
	// http.ParseTime が扱わないが `new Date()` は解釈する書式。
	for _, layout := range []string{time.RFC1123Z, time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t, true
		}
	}
	// **ゾーン名が UTC / GMT のときだけ RFC1123 を受ける (2 周目レビュー H1)。**
	// Go は未知の略称を**オフセット 0 の捏造ゾーン**として受けるので、`JST` を
	// `TZ=UTC` のホストで読むと 9 時間ずれ、**ずれ方がサーバーの TZ 設定に
	// 依存する**。だからといって RFC1123 を丸ごと外すと、今度は
	// `Date: ... UTC` (Go の `t.UTC().Format(time.RFC1123)` や Python の `%Z` が
	// 出す綴り) が読めなくなり、**その peer からの署名付き POST を無期限に
	// 再投函できる**ようになる — skew 検査が存在する理由そのものの層。
	//
	// **オフセットでは判定できない。** `off != 0` を条件にすると、`TZ=Asia/Tokyo`
	// のホストでは `JST` が +09:00 に解決されて通ってしまう (= 捏造ゾーンの
	// 問題を別経路で持ち込む)。ゾーン**名**で見る。
	if t, err := time.Parse(time.RFC1123, raw); err == nil {
		if name, _ := t.Zone(); name == "UTC" || name == "GMT" {
			return t, true
		}
	}
	return time.Time{}, false
}

// containsHeaderFold reports whether name appears in the signed header set,
// case-insensitively. Signature headers are conventionally lowercase, but we
// compare case-insensitively for robustness.
func containsHeaderFold(headers []string, name string) bool {
	for _, h := range headers {
		if strings.EqualFold(h, name) {
			return true
		}
	}
	return false
}

// IsSignedSHA256Digest reports whether digestHeader is a `SHA-256=<value>`
// Digest header and the signature covers it: the shape VerifyInboxAdmission
// requires before it compares the value with the body. It does not look at
// the body, so it does not prove that the value matches one.
func IsSignedSHA256Digest(parsed *ParsedSignature, digestHeader string) bool {
	if parsed == nil || !containsHeaderFold(parsed.Headers, "digest") {
		return false
	}
	algo, _, ok := splitDigestHeader(digestHeader)
	return ok && strings.EqualFold(algo, "SHA-256")
}

// splitDigestHeader parses a `algorithm=value` Digest header, mirroring
// upstream's `^([a-zA-Z0-9\-]+)=(.+)$` regex by splitting on the first `=`
// (base64 values can themselves contain `=` padding, so only the first
// separator is significant). Returns ok=false when there is no `=` or either
// side is empty.
func splitDigestHeader(header string) (algo, value string, ok bool) {
	header = strings.TrimSpace(header)
	idx := strings.IndexByte(header, '=')
	if idx <= 0 || idx == len(header)-1 {
		return "", "", false
	}
	return header[:idx], header[idx+1:], true
}

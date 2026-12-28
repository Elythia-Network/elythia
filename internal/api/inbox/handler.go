// Package inbox provides the ActivityPub inbox endpoint.
package inbox

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/core/federrlog"
	corelocalfederation "github.com/elythia-network/elythia/internal/core/localfederation"
	"github.com/elythia-network/elythia/internal/misc/colfit"
	"github.com/elythia-network/elythia/internal/misc/ipnorm"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/labstack/echo/v5"
)

// HostBlockChecker reports whether a host is on the blocked list and whether
// the federation mode allows ingesting from it. Used by the inbox handler to
// reject activities from blocked / disallowed instances (#536).
type HostBlockChecker interface {
	IsBlocked(host string) bool
	// IsAllowed returns true when federation with host is permitted under
	// the current admin federation mode (none / specified / all) and the
	// host is not in blockedHosts.
	IsAllowed(host string) bool
	// FederationDisabled reports whether the instance federation mode is
	// "none". upstream ActivityPubServerService.inbox は federation==='none' の
	// とき body を読む前に 403 を即返す (#1959)。per-actor の IsAllowed は actor が
	// local 扱い (host nil) のとき素通る余地があるため、最前段の mode gate を別途置く。
	FederationDisabled() bool
}

// InstanceTracker is invoked after a successfully verified inbound request so
// that the instance row's latestRequestReceivedAt can be updated. パッケージ
// 間の循環依存を避けるため interface で受け取る。
type InstanceTracker interface {
	MarkRequestReceived(host string) error
}

// SignatureCapabilityRecorder is invoked after a successfully verified inbound
// request so the remote host's signature capability can be recorded (#2393).
// パッケージ間の循環依存を避けるため interface で受け取る (実装は
// core/instance.CapabilityBuffer)。
type SignatureCapabilityRecorder interface {
	ObserveInboundAlg(host, alg string)
}

// ChartHook is invoked after a successfully verified inbound request
// so the chart subsystem can record ApRequest.Inbox / FederationChart.
// Inbox / InstanceChart.RequestReceived. パッケージ間の循環依存を
// 避けるため interface で受け取る (実装は core/chart/charthook)。
type ChartHook interface {
	OnInboxReceived(host string)
}

// InboxEnqueuer is the narrow subset of queue.Enqueuer the inbox handler
// uses to dispatch verified activities to the worker pool (#534). Falling
// back to nil disables async dispatch — the handler then runs Process in
// the request goroutine (legacy synchronous behaviour, used in tests that
// don't wire a queue client).
type InboxEnqueuer interface {
	EnqueueInbox(ctx context.Context, payload queue.InboxPayload) error
}

// Handler accepts incoming activities and dispatches them to the federation
// processor after verifying their HTTP signature.
type Handler struct {
	resolver  *federation.Resolver
	processor *federation.Processor
	// hostBlocker はシグネチャ検証成功後の actor が属するホストが blocked
	// リストに含まれる (または federation 設定が許さない) 場合に 403 を返して
	// 以降の処理をスキップする判定。**nil だと `federation: none` 設定でも inbox が
	// 受け付ける。** 構築子の必須の引数 (#3833。以前は setter と起動時の検査、
	// #2683)。テストは nil を渡せる。
	hostBlocker     HostBlockChecker
	instanceTracker InstanceTracker
	chartHook       ChartHook
	capabilities    SignatureCapabilityRecorder
	// enqueuer は署名を検証した activity を worker へ渡す queue (#534)。nil だと
	// processor.Process をリクエストの goroutine で同期に呼ぶ legacy な経路へ落ちる。
	// **その経路は worker 側の actor-authorization gate (署名者 != activity.actor の
	// なりすまし検出)・LD-Signature 検証・inbox replay guard を通らない。** 本番は
	// async 一択である前提で、同期の経路はテストのためだけに残してある。構築子の
	// 必須の引数 (#3833。以前は setter と起動時の検査、#2682)。
	enqueuer InboxEnqueuer
	// ipBlocker は管理者が指定した IP からの受信を断る (#4340)。nil なら何も断らない。
	ipBlocker InboundIPBlocker
	// keyCache は同期 fallback 経路 (enqueuer が nil のとき) の HTTP Signature
	// verify で公開鍵パースをメモ化する (#1426)。worker 側 InboxProcessor と
	// 同じ最適化を、enqueue せず inline verify する構成にも適用する。
	keyCache *activitypub.PublicKeyCache
	// expectedHost は config 由来の自ホスト (host:port)。inbox admission の
	// host 署名必須 + 一致チェックに使う (upstream の
	// `request.headers.host !== this.config.host`、#1949)。**空文字だと
	// VerifyInboxAdmission の host 検査が丸ごと skip され、host ヘッダが署名対象に
	// 含まれているかの確認と、自ホストとの一致確認の 2 つが飛ぶ。** 構築子の必須の
	// 引数 (#3833。以前は setter と起動時の検査、#2682)。
	expectedHost            string
	localFederationObserver activitypub.LocalFederationObserver
	userRepo                repository.UserRepository
	noteRepo                repository.NoteRepository
	// errorLog は受付で断った受信を連合の失敗として残す (#4419)。nil なら残さない。
	errorLog federrlog.Recorder
}

func (h *Handler) SetLocalFederationObserver(observer activitypub.LocalFederationObserver) {
	h.localFederationObserver = observer
	if h.resolver != nil {
		h.resolver.SetLocalFederationObserver(observer)
	}
}

func (h *Handler) SetUserRepo(repo repository.UserRepository) {
	h.userRepo = repo
	if h.resolver != nil {
		h.resolver.SetUserRepo(repo)
	}
}

func (h *Handler) SetNoteRepo(repo repository.NoteRepository) {
	h.noteRepo = repo
	if h.resolver != nil {
		h.resolver.SetNoteRepo(repo)
	}
}

// NewHandler constructs a Handler.
//
// expectedHost / enqueuer / hostBlocker はテストでは空文字か nil を渡せる
// (それぞれのフィールドの説明のとおりに検査が外れるか、同期の経路になる)。
func NewHandler(
	resolver *federation.Resolver,
	processor *federation.Processor,
	expectedHost string,
	enqueuer InboxEnqueuer,
	hostBlocker HostBlockChecker,
) *Handler {
	return &Handler{
		resolver:     resolver,
		processor:    processor,
		keyCache:     activitypub.NewPublicKeyCache(0),
		expectedHost: expectedHost,
		enqueuer:     enqueuer,
		hostBlocker:  hostBlocker,
	}
}

// SetInstanceTracker attaches an InstanceTracker. 設定されると、署名検証に
// 成功するたびに対応 instance row の latestRequestReceivedAt が更新される。
func (h *Handler) SetInstanceTracker(t InstanceTracker) {
	h.instanceTracker = t
}

// InboundIPBlocker decides whether a delivery comes from an IP address the
// administrator blocked, and logs the refusals (inboundipblock.Checker, #4340).
type InboundIPBlocker interface {
	Blocked(ip string) bool
	LogBlocked(ip, claimedHost string)
}

// SetInboundIPBlocker wires the check of blocked source IPs (#4340). nil
// refuses nothing.
func (h *Handler) SetInboundIPBlocker(b InboundIPBlocker) {
	h.ipBlocker = b
}

// SetFederationErrorRecorder wires the log of federation failures (#4419).
// nil records nothing.
func (h *Handler) SetFederationErrorRecorder(r federrlog.Recorder) {
	h.errorLog = r
}

// SetChartHook attaches a ChartHook invoked after each successfully
// verified inbound request.
func (h *Handler) SetChartHook(c ChartHook) {
	h.chartHook = c
}

// SetSignatureCapabilityRecorder attaches the recorder that tracks which
// signature scheme each remote host actually uses (#2393).
func (h *Handler) SetSignatureCapabilityRecorder(r SignatureCapabilityRecorder) {
	h.capabilities = r
}

// signatureRelevantHeaders is the small set of HTTP headers worker-side
// verification needs to reconstruct the signed request. Capturing the
// full Header map would needlessly bloat the queue payload.
var signatureRelevantHeaders = []string{
	"Signature",
	"Date",
	// **`X-Date` も運ぶ (#3037 レビュー)。** `x-date` を署名対象に入れて
	// くる peer のリクエストは handler の admission を通るが、worker 側の
	// `buildSigningString` がこのヘッダを持たないと
	// `missing required header "x-date"` で落ち、**署名が正しいのに drop
	// される**。同じ PR で「署名している peer は今までどおり」と書いたのに、
	// 本番の非同期経路ではそうなっていなかった。
	"X-Date",
	"Host",
	"Digest",
	"Content-Type",
	"Content-Length",
	"Accept",
}

// Limits on what is carried to the worker besides the body.
const (
	// maxCapturedRequestBytes caps the total size (queuedLen) of the request
	// target (path and query) and the values of signatureRelevantHeaders. A
	// legitimate delivery needs a small fraction of it.
	maxCapturedRequestBytes = 32 << 10
	// maxSignedExtraHeaders is how many extra headers named in the
	// Signature's headers= list are carried to the worker.
	maxSignedExtraHeaders = 16
	// maxSignedExtraHeaderBytes caps the total size (queuedLen) of their
	// values.
	maxSignedExtraHeaderBytes = 8 << 10
)

// queuedLen returns the length of v in the queue payload, which is JSON.
// 引用符や`&`などはエスケープで長くなる(最大6倍)ので、元の長さで数えると、上限より
// 大きなものがキューに載る。
func queuedLen(v string) int {
	// 文字列の Marshal は失敗しない (不正な UTF-8 は置き換わる)。
	b, _ := json.Marshal(v)
	return len(b) - len(`""`)
}

// captureSignatureHeaders extracts the headers needed to re-verify the
// HTTP signature in the inbox worker: the allowlist above, plus every header
// the Signature's headers= list names (within the limits above), so that the
// worker rebuilds the same signing string the sender signed.
//
// Host は net/http で req.Host に格納される (Header map には入らない) た
// め、明示的に補完してから capture する。これが無いと worker 側 verify が
// `host: ""` で署名再構築して RSA verify が失敗する。
//
// **署名の headers= に挙がったヘッダーも運ぶ (#3498)。** 決め打ちの一覧だけを
// 運ぶと、一覧に無いヘッダーを署名に含める相手の配送が、署名が正しいのに worker で
// `missing required header` になって捨てられる。Mastodon はフォロワー限定の投稿の
// 配送に `Collection-Synchronization` を付けて署名するので、フォロワー限定だけが
// 届かなかった (#3037 の `X-Date` も同じ形だった)。
//
// 上限はキューの payload を相手の申告で膨らませないためのもの。正規の送り手が
// そこまで多くのヘッダーを署名することは無い。決め打ちの一覧の値と、一緒に積む
// 送り先 (path + query) も合計で縛る。上限で積みきれなかったときは complete が
// false になる。呼び出し側はそれを受付で
// 401 にする (積まずに 202 を返すと、worker で黙って捨てることになり、相手には
// 成功に見える)。
func captureSignatureHeaders(req *http.Request) (headers map[string]string, complete bool) {
	out := make(map[string]string, len(signatureRelevantHeaders))
	for _, h := range signatureRelevantHeaders {
		if v := activitypub.SignedHeaderValue(req.Header, h); v != "" {
			out[h] = v
		}
	}
	if out["Host"] == "" && req.Host != "" {
		out["Host"] = req.Host
	}
	captured := queuedLen(req.URL.RequestURI())
	for _, v := range out {
		captured += queuedLen(v)
	}
	if captured > maxCapturedRequestBytes {
		return nil, false
	}
	parsed, err := activitypub.ParseSignatureHeader(out["Signature"])
	if err != nil {
		// 受付の admitInbox が先に 401 で弾くので、ここには来ない。
		return out, true
	}
	extra, size := 0, 0
	for _, name := range parsed.Headers {
		if strings.HasPrefix(name, "(") {
			// (request-target) などの疑似ヘッダーは、method と path から作る。
			continue
		}
		key := http.CanonicalHeaderKey(name)
		if _, ok := out[key]; ok {
			continue
		}
		v := activitypub.SignedHeaderValue(req.Header, key)
		if v == "" {
			continue
		}
		n := queuedLen(v)
		if extra >= maxSignedExtraHeaders || size+n > maxSignedExtraHeaderBytes {
			return out, false
		}
		out[key] = v
		extra++
		size += n
	}
	return out, true
}

// Inbox handles POST /inbox and POST /users/:id/inbox.
//
// User ごとの inbox であっても処理は同じ (現状のシンプル実装では shared
// inbox と同様に activity を dispatch するだけ)。
//
// #565 で signature 検証 / host block / instance touch / chart hook を
// すべて inbox worker (queue/processors) 側に移し、handler は body+
// signature 関連 header を payload に詰めて 202 即返しする「fast write」
// 設計に変更した。これにより HTTP handler の同期 RSA-2048 verify (~1-2ms)
// が消え、faker.send rps が ~2x 改善する (#564 bench)。Misskey TS と同じ
// アーキテクチャ (read-and-enqueue + verify-in-worker)。
//
// enqueuer が nil のときは legacy synchronous mode に fallback し、handler
// 内で従来通り verify + block + track + chart + process を実行する。これは
// 単体テスト / 旧来配線を維持するためのもので、production 配線では
// 構築子で渡す enqueuer 経由の async path を踏む。
func (h *Handler) Inbox(c *echo.Context) error {
	c.Response().Header().Set("Cache-Control", "no-store")
	// upstream ActivityPubServerService.inbox と同じく、federation mode が "none" なら
	// body を読む前に 403 を即返す (#1959)。per-actor の IsAllowed gate は actor が
	// local 扱い (host nil) や async enqueue 後にしか効かない経路があるため、最前段で弾く。
	if h.hostBlocker != nil && h.hostBlocker.FederationDisabled() {
		return c.NoContent(http.StatusForbidden)
	}
	// 管理者が指定した IP からの受信は、このハンドラで本文を読む前に断る (#4340)。ドメインを変えて
	// 立て直してくる相手でも、同じマシンから送ってくる限り止まる。IP は記録 (#4339) と
	// 同じく trustProxy に沿って求める。
	if h.ipBlocker != nil {
		if ip, ok := ipnorm.Normalize(c.RealIP()); ok && h.ipBlocker.Blocked(ip) {
			parsed, _ := activitypub.ParseSignatureHeader(c.Request().Header.Get("Signature"))
			h.ipBlocker.LogBlocked(ip, signerHostOf(parsed))
			return c.NoContent(http.StatusForbidden)
		}
	}

	body, err := io.ReadAll(c.Request().Body)
	if err != nil {
		// BodyLimit (#1958) が wrap した limitedReader は 64KB 超過時に 413 のエラーを
		// 返す。ContentLength での即時 reject は handler に到達しないが、chunked 超過は
		// ここで read error になるため、そのエラーを伝播して upstream fastify と同じ
		// 413 を返す (それ以外の read error は従来通り 400)。
		if he := apierr.HTTPStatusError(err); he != nil {
			return he
		}
		return c.NoContent(http.StatusBadRequest)
	}
	parsedForObservation, _ := activitypub.ParseSignatureHeader(c.Request().Header.Get("Signature"))
	if err := h.observeLocalInboxPathTarget(c, signerHostOf(parsedForObservation)); err != nil {
		if errors.Is(err, corelocalfederation.ErrFederationDisabled) || errors.Is(err, errLocalInboxTargetUnavailable) {
			return c.NoContent(http.StatusNotFound)
		}
		slog.Error("inbox local path target observation failed", "err", err)
		return c.NoContent(http.StatusInternalServerError)
	}

	// Echo の Request からはホストヘッダが空のことがあるため、明示的に補完する。
	if c.Request().Header.Get("Host") == "" {
		c.Request().Header.Set("Host", c.Request().Host)
	}

	// upstream ActivityPubServerService.inbox と同じく、queue/処理に回す前に
	// host 署名+一致・digest 署名・digest 値 (sha256(body)) を検証する。RSA は
	// 走らない O(body) の安価なチェックで、fast write / legacy 両 path 共通。
	// Signature ヘッダ欠落/malformed もここで 401 になる (#1949 body integrity)。
	parsed, err := h.admitInbox(c.Request(), body)
	if err != nil && parsed == nil {
		// **RFC 9421 の署名だけで送ってきた要求を、送り手のホストで数える (#4438)。**
		// Signature ヘッダーが RFC 9421 の形なので読めず、keyId からホストが取れない。
		// Signature-Input の keyid から読む。どれだけの相手がこの形で送ってくるかを、
		// 連合の失敗の記録で見られるようにする (対応するかを決める材料)。
		if keyID := activitypub.HTTPMessageSignatureKeyID(c.Request().Header); keyID != "" {
			rfc9421 := &activitypub.ParsedSignature{KeyID: keyID}
			slog.Warn("inbox admission rejected (RFC 9421 signature only)",
				"host", signerHostOf(rfc9421), "keyId", signerKeyIDOf(rfc9421), "err", err)
			h.recordRejected(c, rfc9421, federrlog.ReasonHTTPMessageSignature, err)
			return c.NoContent(http.StatusUnauthorized)
		}
	}
	if err != nil {
		// **相手を出す。** activity を捨てる経路なので、誤って落としていた場合に
		// 気付く手段がこのログしか無い (#2725。worker 側の同じ盲点は #2716)。
		//
		// 出せるのは keyId 由来の値だけ。ここは署名検証を通る前で actor は
		// 解決していないし、**body は読まない** — この経路は無認証で誰でも
		// 到達できるので、parse 回数がそのまま攻撃者に押せる CPU になる。
		//
		// worker 側 (#2716) の `signer` は解決済み actor の URI なので、同じ名前は
		// 使わない。ここで出せるのは相手の申告した keyId でしかない。
		slog.Warn("inbox admission rejected",
			"host", signerHostOf(parsed), "keyId", signerKeyIDOf(parsed), "err", err)
		h.recordRejected(c, parsed, federrlog.AdmissionReason(err), err)
		return c.NoContent(http.StatusUnauthorized)
	}

	// upstream ActivityPubServerService.inbox (#17558): actor を持たない activity は
	// authenticate 不能なので enqueue せず 400 で弾く。mk-go は actor 欠落で worker 側が
	// drop する (crash はしない) が、無駄な enqueue/retry を避けるため早期 reject する。
	//
	// actor の有無と、本文が名指すローカルの参照は 1 回の走査で読む (#4276)。以前は
	// actor のためだけに本文全体をもう 1 回 decode していた。参照を使う (DB を引く)
	// のは、actor の検査を通った後の observeLocalInboxBodyTargets だけで、順序は
	// 変わらない。
	hasActor, bodyUserIDs, bodyNoteIDs := h.resolver.ScanInboxBody(body)
	if !hasActor {
		// admitInbox を通っているので parsed は非 nil。body の actor は読めない
		// から捨てているので出しようが無く、相手を示せるのは署名側だけ (#2725)。
		slog.Warn("inbox rejected: activity has no actor",
			"host", signerHostOf(parsed), "keyId", signerKeyIDOf(parsed))
		h.recordRejected(c, parsed, federrlog.ReasonNoActor, nil)
		return c.NoContent(http.StatusBadRequest)
	}

	if err := h.observeLocalInboxBodyTargets(bodyUserIDs, bodyNoteIDs, signerHostOf(parsed)); err != nil {
		if errors.Is(err, errLocalInboxTooManyReferences) {
			return c.NoContent(http.StatusBadRequest)
		}
		if errors.Is(err, corelocalfederation.ErrFederationDisabled) || errors.Is(err, errLocalInboxTargetUnavailable) {
			return c.NoContent(http.StatusNotFound)
		}
		slog.Error("inbox local body target observation failed", "err", err)
		return c.NoContent(http.StatusInternalServerError)
	}

	if h.enqueuer != nil {
		// Fast write path. signature の crypto 検証は worker 側で再現する。
		// admitInbox を上で通しているので handler 側の presence check は不要。
		// Path には query 込みの RequestURI を積む。送信側は `(request-target)` を
		// path + query で署名するので (本家 7c9c38c04a / 同期経路の
		// VerifyRequestCached も同じ)、URL.Path だと `/inbox?x=1` 宛ての署名が
		// worker 側でだけ合わなくなる。
		headers, complete := captureSignatureHeaders(c.Request())
		if !complete {
			// 署名の確認に要るものを積みきれないと、worker が必ず検証に失敗する。
			// 202 で受けて黙って捨てるより、ここで 401 にして相手に失敗を見せる (#3498)。
			// 捨てる経路なので相手を出す (#2725)。
			slog.Warn("inbox: rejecting a request with too many or too large headers or a too long target",
				"host", signerHostOf(parsed), "keyId", signerKeyIDOf(parsed))
			h.recordRejected(c, parsed, federrlog.ReasonSignedHeadersTooLarge, nil)
			return c.NoContent(http.StatusUnauthorized)
		}
		payload := queue.InboxPayload{
			Body:    body,
			Method:  c.Request().Method,
			Path:    c.Request().URL.RequestURI(),
			Headers: headers,
		}
		// 送り元の IP を載せる (#4339)。記録は worker が署名を確かめた後に行う。
		// RealIP は trustProxy に沿って X-Forwarded-For を読む。正規化できない値は載せない。
		if ip, ok := ipnorm.Normalize(c.RealIP()); ok {
			payload.RemoteIP = ip
		}
		if err := h.enqueuer.EnqueueInbox(c.Request().Context(), payload); err != nil {
			// queue 障害時は 500 を返して上流に retry させる (best-effort
			// を装って 202 で握りつぶすと activity が黙って消える)。
			slog.Error("inbox enqueue failed", "err", err)
			return c.NoContent(http.StatusInternalServerError)
		}
		return c.NoContent(http.StatusAccepted)
	}

	// Legacy synchronous fallback (enqueuer 未配線時)。テストや旧来配線を
	// 維持するために残してある。production では setupRoutes が構築子で必ず
	// enqueuer を渡すため到達しない。なお本経路は worker 側 InboxProcessor が持つ
	// actor-authorization gate (署名者 != activity.actor のなりすまし検出,
	// #parity review AUTH-1/AUTH-4) を通らない。production が async 一択である
	// 前提のため許容しているが、将来この fallback を残すなら同 gate の適用
	// (または fallback 自体の撤去) が必要。
	actor, keyType, err := h.verifySignature(c.Request())
	if err != nil {
		slog.Warn("inbox signature verification failed", "err", err)
		return c.NoContent(http.StatusUnauthorized)
	}

	if h.isHostBlocked(actor) {
		return c.NoContent(http.StatusForbidden)
	}

	h.touchInstance(actor)
	h.recordSignatureCapability(actor, keyType)
	h.commitChart(actor)

	return h.processSynchronously(c, body)
}

var errLocalInboxTargetUnavailable = errors.New("local inbox target is not externally available")
var errLocalInboxTooManyReferences = errors.New("too many local inbox references")

const maxInboxBodyReferences = 64

// observeLocalInboxPathTarget preserves the path-only target policy before
// admission. It does not parse or inspect the request body.
func (h *Handler) observeLocalInboxPathTarget(c *echo.Context, host string) error {
	id := c.Param("id")
	if id == "" || h.userRepo == nil || h.localFederationObserver == nil {
		return nil
	}
	if err := h.resolver.ObserveLocalInboxPathTarget(id, host); errors.Is(err, federation.ErrInboundLocalReferenceUnavailable) {
		return errLocalInboxTargetUnavailable
	} else {
		return err
	}
}

// observeLocalInboxBodyTargets validates all semantic body references first,
// then records availability. Body-derived identities are not inspected until
// inbox admission and the required actor check have both succeeded. userIDs
// and noteIDs are the references ScanInboxBody read from the body.
func (h *Handler) observeLocalInboxBodyTargets(userIDs, noteIDs []string, host string) error {
	if h.userRepo == nil || h.localFederationObserver == nil || h.resolver == nil {
		return nil
	}
	if len(userIDs)+len(noteIDs) > maxInboxBodyReferences {
		return errLocalInboxTooManyReferences
	}
	if err := h.resolver.ObserveLocalInboxBodyReferences(userIDs, noteIDs, host); errors.Is(err, federation.ErrInboundLocalReferenceUnavailable) {
		return errLocalInboxTargetUnavailable
	} else {
		return err
	}
}

// processSynchronously runs federation.Processor.Process inline and maps
// the outcome to an HTTP status code. Kept as a fallback for tests and
// configurations that pass no enqueuer.
func (h *Handler) processSynchronously(c *echo.Context, body []byte) error {
	if err := h.processor.Process(body); err != nil {
		if errors.Is(err, federation.ErrUnsupportedActivity) {
			// 未対応typeでも 202 Accepted を返す。
			return c.NoContent(http.StatusAccepted)
		}
		if errors.Is(err, federation.ErrUnrelatedActivity) {
			// 関係の無い投稿として捨てたもの (#4433)。キューを通す経路と同じく受け取ったと返す。
			return c.NoContent(http.StatusAccepted)
		}
		slog.Warn("inbox process failed", "err", err)
		return c.NoContent(http.StatusBadRequest)
	}
	return c.NoContent(http.StatusAccepted)
}

// admitInbox enforces the upstream inbox admission checks before the activity
// is queued or processed: the Host header must be signed and match the
// configured host, the Digest header must be signed, and its SHA-256 value must
// equal the body hash. Returns an error to reject with 401 (#1949). The Signature
// header must parse; a missing/malformed Signature also fails here.
//
// 破棄ログに相手を出すため、parse できた ParsedSignature は admission が失敗した
// ときも返す (#2725)。nil になるのは Signature ヘッダ自体が欠落 / malformed の
// ときだけ。**認可には使わない** — 署名検証を通る前の申告値でしかない。
func (h *Handler) admitInbox(req *http.Request, body []byte) (*activitypub.ParsedSignature, error) {
	parsed, err := activitypub.ParseSignatureHeader(req.Header.Get("Signature"))
	if err != nil {
		return nil, err
	}
	return parsed, activitypub.VerifyInboxAdmission(parsed, req.Host, h.expectedHost,
		activitypub.InboxDateHeader(req.Header, parsed.Headers), activitypub.SignedHeaderValue(req.Header, "Digest"), body)
}

// maxLoggedSignerLen bounds the attacker-controlled strings the discard logs
// emit.
//
// keyId は署名検証の前に読む申告値で、ヘッダ上限 (internal/server の
// serverMaxHeaderBytes = 1MiB) まで長くできる。そのまま出すとリクエスト 1 本で
// ログを膨らませられる。実在の keyId は URL なのでこの長さに収まる。
//
// colfit からは**数え方 (rune 単位の切り詰め) だけ**を借りている。列に入れる値の
// 規則 (URL は切らずに値ごと捨てる) はここには当てはまらない — ログは表示先で、
// 切れた keyId を保存も参照もしない。
const maxLoggedSignerLen = 200

// signerHostOf returns the host the request's keyId claims to belong to.
//
// **認可には使わない。** 署名検証を通る前の値なので信用できず、破棄したときに
// 相手を示すためだけに使う (worker 側 hostFromSignatureKeyID と同じ位置づけ)。
// parsed が nil (Signature ヘッダ欠落 / malformed) なら空文字を返す。
func signerHostOf(parsed *activitypub.ParsedSignature) string {
	if parsed == nil {
		return ""
	}
	u, err := url.Parse(parsed.KeyID)
	if err != nil {
		return ""
	}
	return colfit.TruncateRunes(u.Host, maxLoggedSignerLen)
}

// recordRejected records an inbox request refused before its signature was
// verified (#4419).
//
// 相手は keyId から読んだ actor の URI とホストで残す。**確かめた値ではない** (誰でも
// 名乗れる)。本文は読まない (この経路は無認証で誰でも届くので、解析の回数を相手に
// 押させない。破棄のログと同じ)。宛先が個人の inbox なら、こちらの利用者として残す。
func (h *Handler) recordRejected(c *echo.Context, parsed *activitypub.ParsedSignature, reason string, err error) {
	if h.errorLog == nil || parsed == nil {
		return
	}
	actorURI, host := federrlog.FromKeyID(parsed.KeyID)
	// 連合しないホスト (ブロック・許可リストの外) と自ホストを名乗る受信は残さない
	// (worker と鍵の取得も、これらは取りに行かず残さない)。
	if host == "" || h.isClaimedHostExcluded(host) {
		return
	}
	localUserID := ""
	// path の id は相手が好きに書けるので、確かめたローカルの利用者だけを残す。無認証の
	// 経路なので DB は引かず、observeLocalInboxPathTarget が確かめた参照のキャッシュに
	// あるときだけ残す。
	if id := c.Param("id"); id != "" && h.resolver.KnownLocalUser(id) {
		localUserID = id
	}
	h.errorLog.Record(federrlog.Entry{
		Direction:   federrlog.DirectionInbound,
		Host:        host,
		ActorURI:    actorURI,
		LocalUserID: localUserID,
		Reason:      reason,
		Err:         err,
	})
}

// isClaimedHostExcluded reports whether the host a keyId claims is one this
// server does not federate with (blocked, or outside the allowlist) or this
// server itself.
func (h *Handler) isClaimedHostExcluded(host string) bool {
	if h.expectedHost != "" && strings.EqualFold(strings.TrimSuffix(h.expectedHost, "."), host) {
		return true
	}
	if h.hostBlocker == nil {
		return false
	}
	return h.hostBlocker.IsBlocked(host) || !h.hostBlocker.IsAllowed(host)
}

// signerKeyIDOf returns the keyId the request signed with, bounded for logging.
// parsed が nil なら空文字。
func signerKeyIDOf(parsed *activitypub.ParsedSignature) string {
	if parsed == nil {
		return ""
	}
	return colfit.TruncateRunes(parsed.KeyID, maxLoggedSignerLen)
}

// verifySignature parses the Signature header, resolves the actor, and
// validates the request signature against the actor's stored public key.
// 戻り値の actor は後続の host block チェックに再利用される。KeyType は検証に
// 成功した鍵の種別で、署名方式の観測記録に使う (#2393、err != nil のとき無意味)。
func (h *Handler) verifySignature(req *http.Request) (*model.User, activitypub.KeyType, error) {
	parsed, err := activitypub.ParseSignatureHeader(req.Header.Get("Signature"))
	if err != nil {
		return nil, 0, err
	}
	actorURI := activitypub.ResolveKeyURL(parsed.KeyID)
	actor, err := h.resolver.ResolveActor(actorURI)
	if err != nil {
		return nil, 0, err
	}
	// keyId fragment ベースで Ed25519 / RSA を dispatch する (#1067 / #1070)。
	pem, err := h.resolver.PublicKeyForKeyID(actor.ID, parsed.KeyID)
	if err != nil {
		return nil, 0, err
	}
	// keyCache 経由で verify し、同一 (keyId, PEM) の x509 パースをメモ化する
	// (#1426)。挙動は VerifyRequest と等価。
	kt, err := h.keyCache.VerifyRequestCached(req, parsed.KeyID, pem)
	if err != nil {
		return nil, 0, err
	}
	return actor, kt, nil
}

// isHostBlocked reports whether the actor's host is rejected by the local
// federation policy — either on the blocklist, or excluded by the
// federation mode (none / specified). hostBlocker が未設定 / actor が
// ローカル / Host nil なら false (#536)。
func (h *Handler) isHostBlocked(actor *model.User) bool {
	if h.hostBlocker == nil || actor == nil || actor.Host == nil {
		return false
	}
	host := *actor.Host
	if h.hostBlocker.IsBlocked(host) {
		return true
	}
	return !h.hostBlocker.IsAllowed(host)
}

// touchInstance is a best-effort hook into the InstanceTracker. tracker が
// 未設定 / actor がローカル / Host nil の場合は no-op。エラーは握りつぶす。
func (h *Handler) touchInstance(actor *model.User) {
	if h.instanceTracker == nil || actor == nil || actor.Host == nil {
		return
	}
	_ = h.instanceTracker.MarkRequestReceived(*actor.Host)
}

// recordSignatureCapability is a best-effort hook that records which signature
// scheme the remote host used (#2393). recorder 未設定 / actor がローカル /
// Host nil の場合は no-op。
//
// host block チェックの後に呼ぶ: 署名自体は valid でも、連合しない相手の行を
// 作っても表示先が無い (touchInstance と同じ位置づけ)。
func (h *Handler) recordSignatureCapability(actor *model.User, kt activitypub.KeyType) {
	if h.capabilities == nil || actor == nil || actor.Host == nil {
		return
	}
	h.capabilities.ObserveInboundAlg(*actor.Host, activitypub.KeyTypeName(kt))
}

// commitChart fires the chart hook for one inbound request. Chart hook
// が未設定 / actor がローカル / Host nil の場合は no-op。
func (h *Handler) commitChart(actor *model.User) {
	if h.chartHook == nil || actor == nil || actor.Host == nil {
		return
	}
	h.chartHook.OnInboxReceived(*actor.Host)
}

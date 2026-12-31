package reversi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/api/jsnum"
	"github.com/elythia-network/elythia/internal/api/pagination"
	corelocalfederation "github.com/elythia-network/elythia/internal/core/localfederation"
	corereversi "github.com/elythia-network/elythia/internal/core/reversi"
	"github.com/elythia-network/elythia/internal/core/userpack"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/server/middleware"
	"github.com/labstack/echo/v5"
	"gorm.io/datatypes"
)

// FederationDeliverer delivers AP activities to remote users.
// 循環依存を避けるため interface で定義。実装は core/federation.DeliverService。
type FederationDeliverer interface {
	DeliverToUser(signerUserID string, recipient *model.User, body []byte) error
}

// ReversiStreamPublisher publishes `invited` and `matched` events to a local
// user's reversi stream topic (#417 P2、#3946)。実装は
// internal/stream.ReversiGamePublisher。
type ReversiStreamPublisher interface {
	PublishInvited(targetUserID string, inviter *model.User)
	PublishMatched(targetUserID string, game map[string]any)
}

// InviteObserver is told about invitations to local users, with the game
// (#3942). プラグインが管理するアカウントへの通知 (core/pluginnotify) が実装する。
// stream の `invited` と違い、対局の ID を渡す。
type InviteObserver interface {
	ReversiInvited(ctx context.Context, inviteeID, inviterID, gameID string)
}

// Handler handles reversi/* endpoints.
type Handler struct {
	repo         repository.ReversiRepository
	svc          *corereversi.Service
	idGen        id.Generator
	baseURL      string
	deliverer    FederationDeliverer
	fedCache     *corereversi.FederationIDCache
	userRepo     repository.UserRepository
	streamPub    ReversiStreamPublisher
	inviteObs    InviteObserver
	fedChecker   FederationAvailabilityChecker
	remoteLookup RemoteUserLookup
	// lites は reversi/invitations の招待者 (UserLite) の instance と絵文字を
	// まとめて埋める (本家 packMany(invitations, me)、#3330)。連合対戦では
	// リモートの招待者が混ざる。
	lites userpack.LiteFiller
	// entityPacker は利用者を包むときの依存 (role 由来の値、メディアのプロキシ等) を
	// 持つ (#3794)。組み立てで渡す。
	entityPacker *entity.Packer
}

// FederationAvailabilityChecker determines whether a remote host advertises
// a compatible reversiVersion via its nodeinfo.
// 実装は core/reversi.FederationChecker。
type FederationAvailabilityChecker interface {
	Available(ctx context.Context, host string) bool
}

// RemoteUserLookup resolves an uncached remote user identified by acct
// (`@user@host`) via WebFinger + ActivityPub Person fetch.
// 実装は core/federation.RemoteUserResolver。
type RemoteUserLookup interface {
	ResolveByUsernameHost(username, host string) (*model.User, error)
}

// NewHandler creates a new reversi handler.
//
// entityPacker is the Packer this Handler packs entities with (#3794); lites
// is the batch resolver of instance / emojis for the inviters of
// reversi/invitations (#3330). どちらも無いと黙って劣化する (メディアの URL が
// 生のまま / リモートの招待者に instance と絵文字が載らない) ので、構築子の必須の
// 引数で受ける (#3823)。
func NewHandler(repo repository.ReversiRepository, idGen id.Generator, entityPacker *entity.Packer, lites userpack.LiteFiller) *Handler {
	return &Handler{repo: repo, idGen: idGen, entityPacker: entityPacker, lites: lites}
}

// SetService attaches the core reversi service. 必須ではないが設定されていれば
// Surrender 等の player action が service 経由で動く (IsStarted バリデーション +
// WebSocket 通知が効くようになる)。nil の場合は従来の repo 直接操作にフォール
// バックするので既存テスト互換。
func (h *Handler) SetService(svc *corereversi.Service) {
	h.svc = svc
}

// SetFederationChecker attaches a FederationAvailabilityChecker used to
// gate outbound Invite delivery when the remote host does not advertise a
// compatible reversiVersion (#417 P3)。未設定なら常に送信を許可する
// (従来互換)。
func (h *Handler) SetFederationChecker(c FederationAvailabilityChecker) {
	h.fedChecker = c
}

// SetRemoteUserLookup attaches a webfinger-capable remote user resolver so
// that /match can accept `@user@host` acct for users not yet cached locally
// (#417 P3 Enhancement)。
func (h *Handler) SetRemoteUserLookup(r RemoteUserLookup) {
	h.remoteLookup = r
}

// SetStreamPublisher attaches a per-user reversi stream publisher used for
// local-side `invited` events (#417 P2)。
//
// NOTE: local invite 経路でこのパブリッシャを使うには userRepo が必要で、
// userRepo は SetFederation で設定される。プロダクションは router.go で
// 両方同時に配線するので問題無いが、片方だけ呼んだ場合 publish は skip
// される (Match 側で h.userRepo != nil guard がある)。
func (h *Handler) SetStreamPublisher(p ReversiStreamPublisher) {
	h.streamPub = p
}

// SetInviteObserver attaches the observer told about local invitations
// (#3942).
func (h *Handler) SetInviteObserver(o InviteObserver) {
	h.inviteObs = o
}

// SetFederation attaches federation support.
func (h *Handler) SetFederation(baseURL string, deliverer FederationDeliverer, fedCache *corereversi.FederationIDCache, userRepo repository.UserRepository) {
	h.baseURL = baseURL
	h.deliverer = deliverer
	h.fedCache = fedCache
	h.userRepo = userRepo
}

func packGame(pk *entity.Packer, g *model.ReversiGame, idGen id.Generator) map[string]any {
	result := map[string]any{
		"id":         g.ID,
		"user1Id":    g.User1ID,
		"user2Id":    g.User2ID,
		"user1Ready": g.User1Ready,
		"user2Ready": g.User2Ready,
		"black":      g.Black,
		"isStarted":  g.IsStarted,
		"isEnded":    g.IsEnded,
		// form1 / form2 は upstream packDetail が `optional:false, nullable:true`
		// で常に出力する (ReversiGameEntityService.packDetail / json-schema
		// reversi-game.ts form1/form2)。frontend のゲーム設定 UI が form を
		// 参照するため欠落させない。空 (nil) は JSON で null になる (#1553)。
		"form1":                jsonOrNull(g.Form1),
		"form2":                jsonOrNull(g.Form2),
		"winnerId":             g.WinnerID,
		"surrenderedUserId":    g.SurrenderedUserID,
		"timeoutUserId":        g.TimeoutUserID,
		"timeLimitForEachTurn": g.TimeLimitForEachTurn,
		"noIrregularRules":     g.NoIrregularRules,
		"isLlotheo":            g.IsLlotheo,
		"canPutEverywhere":     g.CanPutEverywhere,
		"loopedBoard":          g.LoopedBoard,
		"map":                  g.Map,
		"bw":                   g.BW,
		// startedAt / endedAt は upstream ReversiGameEntityService が toISOString()
		// で常にミリ秒 3 桁固定の ISO8601 を返す。*time.Time を生で map に入れると
		// encoding/json が RFC3339Nano (小数 0 秒は .000 無し、pg microsecond は 6 桁)
		// で出力し createdAt 等の .000Z 正規化と不一致になるため明示フォーマットする
		// (nil は null、#1774)。
		"startedAt": isoOrNull(g.StartedAt),
		"endedAt":   isoOrNull(g.EndedAt),
		"logs":      g.Logs,
		"crc32":     g.CRC32,
	}
	if t, err := idGen.ParseTime(g.ID); err == nil {
		result["createdAt"] = t.UTC().Format("2006-01-02T15:04:05.000Z")
	}
	if g.User1 != nil {
		result["user1"] = pk.PackUserLite(g.User1)
	}
	if g.User2 != nil {
		result["user2"] = pk.PackUserLite(g.User2)
	}
	// winner は upstream Misskey TS の ReversiGameEntityService.packDetail と
	// 同じく winnerId から UserLite を派生させる (#649)。frontend は
	// `v-if="game.winner"` で勝敗表示を切り替えるため、winnerId だけでは
	// draw に倒れる。json-schema は optional:false, nullable:true なので
	// winnerId が無い (対局中 / draw) ときもキー自体は null で常に出す (#1553)。
	result["winner"] = nil
	if g.WinnerID != nil {
		if g.User1 != nil && g.User1.ID == *g.WinnerID {
			result["winner"] = pk.PackUserLite(g.User1)
		} else if g.User2 != nil && g.User2.ID == *g.WinnerID {
			result["winner"] = pk.PackUserLite(g.User2)
		}
	}
	return result
}

// jsonOrNull normalizes a datatypes.JSON column into a value safe for
// json.Marshal: a nil or empty byte slice becomes a nil json.RawMessage so it
// serializes to `null`, otherwise the raw JSON bytes are emitted verbatim.
// 非 nil だが長さ 0 の datatypes.JSON をそのまま map に入れると
// json.Marshal がレスポンス全体を失敗させる (encoding/json は空 JSON を
// 不正とみなす) ため、ここで null に正規化しておく。
func jsonOrNull(j datatypes.JSON) any {
	if len(j) == 0 {
		return nil
	}
	return json.RawMessage(j)
}

// isoOrNull renders an optional timestamp as the millisecond-fixed ISO8601
// string used across mk-go packers (toISOString-compatible), or null when the
// pointer is nil. Used for ReversiGame startedAt / endedAt (#1774)。
func isoOrNull(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// 標準8x8盤面
var defaultMap = model.StringArray{
	"--------",
	"--------",
	"--------",
	"---wb---",
	"---bw---",
	"--------",
	"--------",
	"--------",
}

// resolveAcct converts an acct form (`@user` or `@user@host`) into a local
// user id。最初に UserRepository を引き、remote でキャッシュ未取込ならば
// RemoteUserLookup (WebFinger + AP Person fetch) にフォールバックする
// (#417 P3 Enhancement: リモートユーザーを招待できるようにする)。
func (h *Handler) resolveAcct(acct string) (string, error) {
	trimmed := strings.TrimPrefix(acct, "@")
	if trimmed == "" {
		return "", errors.New("empty acct")
	}
	username := trimmed
	var host string
	if at := strings.IndexByte(trimmed, '@'); at >= 0 {
		username = trimmed[:at]
		host = strings.ToLower(trimmed[at+1:])
	}
	// DB 側は username_lower 比較、WebFinger は RFC 7033 case-insensitive、
	// AP resolver も canonical username を再取得するので username を一度だけ
	// 小文字化して両経路で同じ値を使う (#417 P3 Devin review)。
	username = strings.ToLower(username)
	var hostPtr *string
	if host != "" {
		hostPtr = &host
	}
	if u, err := h.userRepo.FindByUsernameLower(username, hostPtr); err == nil {
		return u.ID, nil
	}
	// ローカル DB に無い remote user → WebFinger で取り込む。
	if host != "" && h.remoteLookup != nil {
		if u, err := h.remoteLookup.ResolveByUsernameHost(username, host); err == nil && u != nil {
			return u.ID, nil
		}
	}
	return "", errors.New("user not found")
}

// Games handles POST /api/reversi/games — list games.
// CherryPick 本家互換で sinceId / untilId / my の keyset pagination を受ける。
// my=true (要認証) は自分が User1 or User2 のゲーム、それ以外は isStarted=true
// のゲームを返す。pagination を無視すると frontend の無限スクロールが同じ
// ページを繰り返しロードするので必須 (#417 P1 UDS 検証で発覚)。
func (h *Handler) Games(c *echo.Context) error {
	var req struct {
		Limit     *jsnum.Int `json:"limit"`
		SinceID   string     `json:"sinceId"`
		UntilID   string     `json:"untilId"`
		SinceDate *jsnum.Int `json:"sinceDate"`
		UntilDate *jsnum.Int `json:"untilDate"`
		My        bool       `json:"my"`
	}
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	// 本家の paramDef は limit を 1〜100 (既定 10) とし、範囲外は丸めずに拒否する。
	// 検証器が飛ばす入力でも同じに見る (#3843)。
	limit, limitOK := pagination.ResolveLimit(req.Limit.IntPtr(), 10, 100)
	if !limitOK {
		return apierr.JSONInvalidParam(c)
	}
	// sinceDate / untilDate を ID のカーソルに正規化 (#1173)。
	sinceID, untilID, cursorOK := id.NormalizeCursorIDFirst(h.idGen, req.SinceID, req.UntilID, req.SinceDate.Int64Ptr(), req.UntilDate.Int64Ptr())
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}
	viewer := middleware.GetUser(c)
	var games []*model.ReversiGame
	var err error
	if req.My && viewer != nil {
		games, err = h.repo.ListByUserCursor(viewer.ID, sinceID, untilID, limit)
	} else {
		games, err = h.repo.ListStartedCursor(sinceID, untilID, limit)
	}
	if err != nil {
		// **DB の障害を空の一覧にしない** (#4666)。
		slog.Error("reversi/games: list failed", "my", req.My, "err", err)
		return apierr.JSONInternalError(c)
	}
	// #2106 L15 (cherrypick-lineage divergence): vanilla の reversi/games は ReversiGameLite
	// (form1/form2/logs/map を含まない) を返すが、mk-go は cherrypick 系統 + 連合対戦拡張
	// (crc32 等) を持ち全 endpoint で Detailed packGame を共有する。追加 field は加算的で
	// misskey-js は未知 field を無視するため drop-in client は壊れない。vanilla golden では
	// なく cherrypick + 連合拡張を権威とする (MEMORY: reversi_cherrypick_lineage)。
	out := make([]map[string]any, len(games))
	for i, g := range games {
		out[i] = packGame(h.entityPacker, g, h.idGen)
	}
	return c.JSON(http.StatusOK, out)
}

// Invitations handles POST /api/reversi/invitations — list pending invitations.
// レスポンス shape は CherryPick 本家と同じ UserLite[] (招待者一覧)。Game[] を
// 返すと Misskey フロントエンドの matching UI が期待値と食い違って無限 loading
// になる (#417 P1 deploy で発覚)。viewer が User2 (招待される側) となっている
// 未開始 / 未終了 game の User1 を UserLite として返す。
func (h *Handler) Invitations(c *echo.Context) error {
	user := middleware.GetUser(c)
	inviters := make([]entity.UserLite, 0)
	users := make([]*model.User, 0)
	seen := make(map[string]struct{})
	// 招待を受けている側 (User2) のみ対象。自分が招待側 (User1) のゲームは
	// invitations UI の文脈的に表示しない。
	err := h.eachPendingInvitation(user.ID, "", func(g *model.ReversiGame) bool {
		if g.User1 == nil {
			return true
		}
		if _, dup := seen[g.User1.ID]; dup {
			return true
		}
		// Elythia: 受けた対局は招待として出さない (#3949)。本家は受けた時点で招待を
		// 消す。受けた後に招待した人が去っても対局は残すので、ここで除かないと
		// 招待一覧に出続ける
		if h.svc != nil && h.svc.WasInvitationAccepted(c.Request().Context(), g) {
			return true
		}
		seen[g.User1.ID] = struct{}{}
		inviters = append(inviters, h.entityPacker.PackUserLite(g.User1))
		users = append(users, g.User1)
		return len(users) < maxListedInviters
	})
	if err != nil {
		return c.JSON(http.StatusInternalServerError, apierr.InternalError())
	}
	if h.lites != nil {
		ptrs := make([]*entity.UserLite, len(users))
		for i := range users {
			ptrs[i] = &inviters[i]
		}
		h.lites.FillLites(users, ptrs)
	}
	return c.JSON(http.StatusOK, inviters)
}

// pendingInvitationPage and pendingInvitationMaxPages bound how many pending
// invitations one request reads. maxListedInviters bounds the response of
// reversi/invitations.
//
// 同じ相手への招待は multiple=true でいくつでも作れるので、1 人が積んだだけで
// 他の人からの招待が見えなくならないよう、1 ページで止めずに続きを読む。
// それでも読むのは新しい順に 1000 件 (100 件 x 10 ページ) までで、それより古い
// 招待は見えない (一覧に出ず、受けることも取り消すこともできない)。
const (
	pendingInvitationPage     = 100
	pendingInvitationMaxPages = 10
	maxListedInviters         = 100
)

// eachPendingInvitation calls visit for the pending invitations addressed to
// inviteeID, newest first, until visit returns false. A non-empty inviterID
// keeps only the ones that user sent.
func (h *Handler) eachPendingInvitation(inviteeID, inviterID string, visit func(*model.ReversiGame) bool) error {
	untilID := ""
	for range pendingInvitationMaxPages {
		games, err := h.repo.ListPendingInvitations(inviteeID, inviterID, untilID, pendingInvitationPage)
		if err != nil {
			return err
		}
		for _, g := range games {
			if !visit(g) {
				return nil
			}
		}
		if len(games) < pendingInvitationPage {
			return nil
		}
		untilID = games[len(games)-1].ID
	}
	return nil
}

// ShowGame handles POST /api/reversi/show-game.
func (h *Handler) ShowGame(c *echo.Context) error {
	var req struct {
		GameID string `json:"gameId"`
	}
	if err := c.Bind(&req); err != nil || req.GameID == "" {
		return apierr.JSONInvalidParam(c)
	}
	game, err := h.repo.FindByID(req.GameID)
	if err != nil && !repository.IsNotFound(err) {
		// **DB 障害を not-found に丸めない** (#2792)。
		return c.JSON(http.StatusInternalServerError, apierr.InternalError())
	}
	if err != nil {
		// show-game の noSuchGame は upstream で endpoint 固有 UUID
		// (show-game.ts:19)。surrender / verify とは別値なので使い回さない。
		return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_GAME", "No such game.", "f13a03db-fae1-46c9-87f3-43c8165419e1"))
	}
	// ユーザーが invitations UI からではなく「自分の対局」一覧などから
	// pending game に直接入った場合、/match が呼ばれないままなので相手側が
	// ゲームを作成できない (Join が飛ばない)。viewer が User2 (招待された
	// 側) で game が pre-start、かつ User1 がリモートなら Join を自動配信
	// する (#417 P1 UDS 検証で発覚)。deliver は idempotent。
	viewer := middleware.GetUser(c)
	if viewer != nil && !game.IsStarted && !game.IsEnded && game.User2ID == viewer.ID {
		if err := h.sendJoinForAcceptedInvite(c, viewer, game); errors.Is(err, corelocalfederation.ErrFederationDisabled) {
			return federationDisabledResponse(c)
		}
		h.acceptInvitation(c, game)
	}
	return c.JSON(http.StatusOK, packGame(h.entityPacker, game, h.idGen))
}

// Match handles POST /api/reversi/match — create or join a game.
// userId は本家互換で local user id を受け付けるが、CherryPick 拡張として
// `@user` / `@user@host` 形式 (acct) も受け入れる。これは vanilla Misskey
// フロントエンドが「対戦相手選択画面」を持たず、リモートユーザーを選択で
// きない制約を緩和するための backend-side workaround。
func (h *Handler) Match(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req struct {
		UserID string `json:"userId"`
		// upstream match.ts paramDef の noIrregularRules / multiple (既定 false)。
		// noIrregularRules は specific-match では upstream も matched() で false 固定
		// (ReversiService.ts:125) で、ランダムマッチ (matchAny) でだけ効く。multiple は
		// 下の outbound dedup をスキップするのに使う (#1774)。
		NoIrregularRules bool `json:"noIrregularRules"`
		Multiple         bool `json:"multiple"`
	}
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}

	// acct 形式 (@user / @user@host) を local user id に解決する
	if strings.HasPrefix(req.UserID, "@") && h.userRepo != nil {
		resolved, err := h.resolveAcct(req.UserID)
		if err != nil {
			// match の noSuchUser は upstream match.ts:22 の endpoint 固有 UUID。
			return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_USER", "No such user.", "0b4f0559-b484-4e31-9581-3f73cee89b28"))
		}
		req.UserID = resolved
	}

	// 自分自身を相手指定したら upstream match.ts:57 と同じ TARGET_IS_YOURSELF。
	// acct (`@自分`) が self に解決されるケースも弾くため resolve の後で判定する。
	if req.UserID != "" && req.UserID == user.ID {
		return c.JSON(http.StatusBadRequest, apierr.Error("TARGET_IS_YOURSELF", "Target user is yourself.", "96fd7bd6-d2bc-426c-a865-d055dcd2828e"))
	}

	// ランダムマッチ (userId 無し) は相手が確定するまで成立しない。upstream は
	// meta.res が optional:true で、matchAnyUser がマッチ未成立時に null を返す
	// と endpoint も空ボディ (204) になる (match.ts:33-37,68)。従来の
	// 「user1=user2 の仮置き game 行を作って 200 で返す」実装は frontend を
	// 即ゲーム画面 (自分 vs 自分) に遷移させてしまう上、仮置き行が invitations
	// に自分自身として出るため、行を作らず本家と同じ空レスポンスを返す (#1553)。
	// any-match の実ペアリングは待機列 (Redis ZSET) で行う (#2407)。
	if req.UserID == "" {
		return h.matchAny(c, user, req.NoIrregularRules, req.Multiple)
	}

	// target user を一度だけ引いて pre-check と deliver 両方で使い回す
	// (#417 P3 Devin review: 元実装では pre-check と delivery で 2 回
	// FindByID していた)。本家 match.ts は相手を引けなければ招待より先に
	// NO_SUCH_USER を返す。以前は引けないまま game 行を作り、FK 違反の 500 に
	// なっていた (#3843)。DB の障害は not-found に丸めない (#2792)。
	var targetUser *model.User
	if h.userRepo != nil {
		u, err := h.userRepo.FindByID(req.UserID)
		if err != nil {
			if !repository.IsNotFound(err) {
				return c.JSON(http.StatusInternalServerError, apierr.InternalError())
			}
			return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_USER", "No such user.", "0b4f0559-b484-4e31-9581-3f73cee89b28"))
		}
		targetUser = u
	}

	// 既に相手から招待を受けている pending game があれば、それを accept 扱いで
	// 再利用する (#417 P1)。CherryPick 本家の matchSpecificUser と同じ動作:
	// inbound Invite 経由で作成された reversi_game 行 (User1=相手, User2=自分)
	// を流用し、相手に Join を返すだけにする。これをやらないと /match が毎回
	// 新しいゲーム + 新しい session_id を作って二重招待になり、state 伝播が
	// 噛み合わなくなる。
	if existing := h.findInvitationFrom(c, user.ID, req.UserID); existing != nil {
		if err := h.sendJoinForAcceptedInvite(c, user, existing); errors.Is(err, corelocalfederation.ErrFederationDisabled) {
			return federationDisabledResponse(c)
		}
		h.acceptInvitation(c, existing)
		return c.JSON(http.StatusOK, packGame(h.entityPacker, existing, h.idGen))
	}

	// upstream matchSpecificUser: multiple=false なら直近 3 分以内の未開始 pending
	// game を再利用して二重招待を防ぐ (ReversiService.ts:99-112)。mk-go では招待が
	// 実 game 行なので、自分発 (User1=me, User2=target) の未開始 game が 3 分以内に
	// あればそれを返す (再 Invite はしない = upstream も返すだけ)。相手発の再利用は
	// 上の inbound-accept (mk-go 独自の Join 送信) が既に担うのでここでは扱わない。
	// multiple=true は upstream 同様このスキップで毎回新規作成する (#1774)。
	if !req.Multiple {
		existing := h.findPendingInvitationFrom(req.UserID, user.ID)
		// Elythia: 相手が受けた自分発の招待は、本家と同じく対局を返す (#3946)。本家は
		// 受けた時点で行を作り、作られてから 3 分以内の対局を返す (ReversiService.ts:
		// 103-112)。こちらは受けてから 3 分で数える。作られてからの 3 分で切ると、
		// 招待から 3 分を過ぎて受けられたときに新しい招待を作ってしまう。stream の
		// matched を取りこぼしても、画面は次の heartbeat で対局へ移れる
		if existing != nil && h.svc != nil && h.svc.InvitationAcceptedRecently(c.Request().Context(), existing.ID) {
			return c.JSON(http.StatusOK, packGame(h.entityPacker, existing, h.idGen))
		}
		if existing != nil && h.withinMatchDedupWindow(existing) {
			// まだ相手が accept していない自分発の招待。upstream は招待を
			// Redis にしか置かず、対局成立まで null (= 204) を返す
			// (match.ts:68 `if (game == null) return;`)。200 で game を返すと
			// フロントが即ゲーム画面に遷移してしまう (#1553 と同じ罠)。
			h.markInviterWaiting(c, existing)
			return c.NoContent(http.StatusNoContent)
		}
	}

	// 新規招待で remote target の場合は reversiVersion 互換性を先に確認する
	// (#417 P3)。非対応ホストへの招待は silent に握りつぶされるだけで UI が
	// 「待機中」のまま動かないので、ゲーム行作成前に 400 エラーで弾く。
	if targetUser != nil && h.fedChecker != nil && targetUser.Host != nil && *targetUser.Host != "" {
		if !h.fedChecker.Available(c.Request().Context(), *targetUser.Host) {
			return c.JSON(http.StatusBadRequest, apierr.Error(
				"NO_REVERSI_FEDERATION",
				"The target user's server does not support reversi federation.",
				"3c9d76c8-8d40-4f6e-9bea-e4e57ae02fed"))
		}
	}
	if targetUser != nil && !targetUser.IsLocal() && !corelocalfederation.IsExternallyAvailable(user) {
		return federationDisabledResponse(c)
	}

	now := time.Now()
	game := &model.ReversiGame{
		ID:                   h.idGen.Generate(now),
		User1ID:              user.ID,
		User2ID:              req.UserID,
		Map:                  defaultMap,
		BW:                   "random",
		TimeLimitForEachTurn: 90,
		Logs:                 datatypes.JSON("[]"),
	}

	if err := h.repo.Create(game); err != nil {
		return c.JSON(http.StatusInternalServerError, apierr.Error("INTERNAL_ERROR", "Internal error.", "5d37dbcb-891e-41ca-a3d6-e690c97775ac"))
	}
	h.markInviterWaiting(c, game)

	// ターゲット種別によって挙動分岐:
	//   - remote: federation session を Redis に保存 + Invite 送信
	//            (Host != nil かつ URI != nil の両方を要求するのは remote
	//             branch で AP Invite の targetURI として URI が必要なため)
	//   - local : 招待された側の reversi stream に `invited` イベントを push
	//            (CherryPick 互換。フロントが polling 無しで招待を検知できる)
	//   - host はあるが URI が nil の degenerate state は理論上起こらない
	//     (resolver が両方セットする) のでここで local 扱いに落ちても
	//     Redis publish は subscriber 無しで no-op となり実害なし。
	if targetUser != nil {
		if targetUser.Host != nil && targetUser.URI != nil {
			// remote: AP Invite を配信 (reversiVersion 互換性は
			// ゲーム行作成前の pre-check 済み)。
			if h.deliverer != nil && h.fedCache != nil {
				sessionID := h.idGen.Generate(now) + "-fed"
				h.fedCache.Set(c.Request().Context(), sessionID, game.ID)
				invite := corereversi.RenderInvite(h.baseURL, sessionID,
					h.baseURL+"/users/"+user.ID, *targetUser.URI, now.UTC().Format(time.RFC3339))
				if body, jerr := json.Marshal(invite); jerr == nil {
					_ = h.deliverer.DeliverToUser(user.ID, targetUser, body)
				}
			}
		} else {
			// local: stream に invited イベントを push (#417 P2)
			if h.streamPub != nil {
				h.streamPub.PublishInvited(targetUser.ID, user)
			}
			// Elythia: プラグインが管理するアカウントへも知らせる (#3942)
			if h.inviteObs != nil {
				h.inviteObs.ReversiInvited(c.Request().Context(), targetUser.ID, user.ID, game.ID)
			}
		}
	}

	// 新規招待は対局未成立。upstream matchSpecificUser が null を返す経路なので
	// 204 + 空ボディで揃える。mk-go は招待を reversi_game 行として持つ設計だが、
	// それは連合 (AP Invite の target) の都合であって API 契約ではない。
	return c.NoContent(http.StatusNoContent)
}

// findPendingInvitationFrom scans viewer's recent reversi_game rows and
// returns the pending game where User1=inviter, User2=viewer, not started / ended.
// inbound Invite によって作られた受信待ち招待を「ゲーム成立」として消費する
// ために使う。corereversi.FindPendingInvitation に共有実装。
func (h *Handler) findPendingInvitationFrom(viewerID, inviterID string) *model.ReversiGame {
	return corereversi.FindPendingInvitation(h.repo, viewerID, inviterID)
}

// withinMatchDedupWindow reports whether a pending game was created recently
// enough to be reused by the multiple=false dedup. Upstream gates the dedup on
// a 3-minute window (ReversiService.ts:103) so stale invites fall through to a
// fresh game/invite (#1774)。idGen.ParseTime 不能なら安全側で false。
func (h *Handler) withinMatchDedupWindow(g *model.ReversiGame) bool {
	t, err := h.idGen.ParseTime(g.ID)
	if err != nil {
		return false
	}
	return time.Since(t) < 3*time.Minute
}

// sendJoinForAcceptedInvite delivers a Join activity to the remote inviter so
// both sides agree the match has started. local-only の招待の場合 (User1 が
// ローカル) は federation 不要なので何もしない。
func (h *Handler) sendJoinForAcceptedInvite(c *echo.Context, accepter *model.User, game *model.ReversiGame) error {
	if h.userRepo == nil || h.deliverer == nil || h.fedCache == nil {
		return nil
	}
	inviter, err := h.userRepo.FindByID(game.User1ID)
	if err != nil || inviter == nil || inviter.Host == nil || inviter.URI == nil {
		return nil
	}
	if !corelocalfederation.IsExternallyAvailable(accepter) {
		return corelocalfederation.ErrFederationDisabled
	}
	ctx := c.Request().Context()
	sessionID, ok := h.fedCache.GetSessionByGame(ctx, game.ID)
	if !ok {
		return nil
	}
	// show-game 経由で User2 が pending game を表示するたびに呼ばれる
	// 経路があるため、session ごとに 1 回だけ送るよう guard する
	// (#417 Devin review)。相手側 (CherryPick) でも zset idempotent なので
	// 重複しても実害は無いが、無駄な deliver job を抑える。
	if h.fedCache.IsJoinSent(ctx, sessionID) {
		return nil
	}
	join := corereversi.RenderJoin(h.baseURL, sessionID,
		h.baseURL+"/users/"+accepter.ID, *inviter.URI, time.Now().UTC().Format(time.RFC3339))
	body, err := json.Marshal(join)
	if err != nil {
		return nil
	}
	if err := h.deliverer.DeliverToUser(accepter.ID, inviter, body); err != nil {
		return nil
	}
	h.fedCache.MarkJoinSent(ctx, sessionID)
	return nil
}

// findInvitationFrom returns the newest pending invitation from inviterID to
// viewerID that still counts as an invitation (not staleAccepted, #3949).
//
// 最も新しい 1 件だけを見ると、それが受けてから 3 分を過ぎた対局のとき、より古い
// 受けられていない招待 (招待一覧には出る) があっても逆向きの招待になる。一覧と
// 同じく、招待として扱える対局を探す
func (h *Handler) findInvitationFrom(c *echo.Context, viewerID, inviterID string) *model.ReversiGame {
	newest := h.findPendingInvitationFrom(viewerID, inviterID)
	if newest == nil || !h.staleAccepted(c, newest) {
		return newest
	}
	return h.firstLiveInvitation(c, viewerID, inviterID)
}

// firstLiveInvitation returns the newest pending invitation addressed to
// viewerID that is not staleAccepted, or nil when there is none or the lookup
// fails. An empty inviterID matches any inviter.
func (h *Handler) firstLiveInvitation(c *echo.Context, viewerID, inviterID string) *model.ReversiGame {
	var found *model.ReversiGame
	err := h.eachPendingInvitation(viewerID, inviterID, func(g *model.ReversiGame) bool {
		if h.staleAccepted(c, g) {
			return true
		}
		found = g
		return false
	})
	if err != nil {
		return nil
	}
	return found
}

// staleAccepted reports whether the game no longer counts as an invitation
// (Service.AcceptedLongAgo, #3949).
func (h *Handler) staleAccepted(c *echo.Context, g *model.ReversiGame) bool {
	return h.svc != nil && h.svc.AcceptedLongAgo(c.Request().Context(), g)
}

// acceptInvitation records that the caller (User2) accepted the pending game,
// so the inviter's screen moves to the game (#3946).
func (h *Handler) acceptInvitation(c *echo.Context, game *model.ReversiGame) {
	if h.svc != nil {
		h.svc.AcceptInvitation(c.Request().Context(), game)
	}
}

// markInviterWaiting records that the caller is waiting for their invitation
// to be accepted, so the `matched` reaches them (#3946). 画面は待っている間
// 5 秒ごとに reversi/match を呼ぶので、そのたびに付け直す。
func (h *Handler) markInviterWaiting(c *echo.Context, game *model.ReversiGame) {
	if h.svc != nil {
		h.svc.MarkInviterWaiting(c.Request().Context(), game.ID)
	}
}

// ReversiMatched implements core/reversi.MatchedNotifier: it publishes
// `matched` with the game to the inviter's reversi stream (#3946). 対局は
// reversi/match が返すのと同じ形 (本家の packDetail) で包む。
func (h *Handler) ReversiMatched(inviterID string, game *model.ReversiGame) {
	if h.streamPub == nil {
		return
	}
	h.streamPub.PublishMatched(inviterID, packGame(h.entityPacker, game, h.idGen))
}

func federationDisabledResponse(c *echo.Context) error {
	return c.JSON(http.StatusBadRequest, apierr.Error("FEDERATION_DISABLED", "This account is not available for federation.", "ff6844bb-b2d5-4e8c-a3d1-14e0ac15d5a1"))
}

// CancelMatch handles POST /api/reversi/cancel-match.
// Service.CancelGame 経由で: Leave をリモート相手に配信 + canceled
// イベントを WebSocket に publish + fedCache の session mapping も
// 片付く。svc 未配線な旧テスト互換のため repo.Delete フォールバックも残す。
func (h *Handler) CancelMatch(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req struct {
		UserID string `json:"userId"`
	}
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	ctx := c.Request().Context()
	// userId 未指定 = ランダムマッチの取り消し。待機列から自分を外す (#2407)。
	// upstream matchAnyUserCancel に対応する。ここで外さないと、取り消した
	// つもりの利用者が他人にマッチされ続ける。
	//
	// 本家の matchAnyUserCancel は待機列から外すだけなので、未開始の対局には触らない
	// (#3369)。以前は自分の未開始の対局 (受けた招待を含む) を最大10件まで取り消して
	// いたので、ランダムマッチを取り消すと他人からの招待まで黙って消えていた。
	if req.UserID == "" {
		if h.svc != nil {
			if err := h.svc.CancelMatchAny(ctx, user.ID); err != nil {
				slog.Warn("reversi cancel-match: dequeue from match-any failed",
					"userId", user.ID, "err", err)
			}
		}
		return c.NoContent(http.StatusNoContent)
	}
	// upstream matchSpecificUserCancel 互換 (cancel-match.ts:33-38): 自分が
	// その相手に送った招待 (User1=自分, User2=相手) だけを取り消す。multiple=true
	// で同じ相手に複数送れるので、最も新しい 1 件ではなくすべてを対象にする。
	var games []*model.ReversiGame
	if err := h.eachPendingInvitation(req.UserID, user.ID, func(g *model.ReversiGame) bool {
		games = append(games, g)
		return true
	}); err != nil {
		return c.JSON(http.StatusInternalServerError, apierr.InternalError())
	}
	// 取り消せなかったものがあっても残りは続け、最後に 500 で知らせる。
	failed := false
	for _, g := range games {
		// Elythia: 受けられた対局は取り消さない (#3949)。待機画面は離れるとき (リロード・
		// 移動・タブを閉じる) に必ずここを呼ぶ。本家は招待を Redis にだけ置き、取り消しは
		// それを消すだけで、受けた時点で作られた対局には触らない。Elythia は招待の時点で
		// 対局の行を作るので、受けられた後の対局まで消し、連合では相手の対局も Undo(Invite)
		// で消していた。招待した人は「自分の対局」から開ける
		// 一覧を取った後に受けられていないかも見るため、取り消す直前に読み直した対局で
		// 判定する (窓を狭めるだけで、完全には閉じない)
		if h.svc != nil {
			fresh, err := h.svc.Get(ctx, g.ID)
			if err != nil {
				// 読み直せないときは取り消さない (受けられた対局を壊さない側に倒す)。
				// 行が消えていれば、取り消すものも無い
				if !errors.Is(err, corereversi.ErrGameNotFound) {
					slog.Warn("reversi cancel-match: reload failed", "gameId", g.ID, "userId", user.ID, "err", err)
					failed = true
				}
				continue
			}
			if h.svc.WasInvitationAccepted(ctx, fresh) {
				continue
			}
		}
		if h.svc != nil {
			// 一覧を読んだ後に相手が ready / start させた場合、
			// ErrAlreadyStarted で失敗する。その場合は進行中のゲームを
			// 潰さないよう fedCache の掃除もせず skip する
			// (#417 Devin review: TOCTOU)。行が消えていれば、取り消すものは無い。
			// それ以外の想定外エラー (DB障害等) は WARN して 500 にする。
			if err := h.svc.CancelGame(ctx, g.ID, user.ID); err != nil {
				if !errors.Is(err, corereversi.ErrAlreadyStarted) && !errors.Is(err, corereversi.ErrGameNotFound) {
					slog.Warn("reversi cancel-match: cancel failed",
						"gameId", g.ID, "userId", user.ID, "err", err)
					failed = true
				}
				continue
			}
		} else if err := h.repo.Delete(g.ID); err != nil {
			slog.Warn("reversi cancel-match: delete failed", "gameId", g.ID, "userId", user.ID, "err", err)
			failed = true
		}
		// fedCache 片付けは Service.CancelGame が既に実行済み (#417 Devin
		// review で全終了経路に統一)。
	}
	if failed {
		return c.JSON(http.StatusInternalServerError, apierr.InternalError())
	}
	return c.NoContent(http.StatusNoContent)
}

// Surrender handles POST /api/reversi/surrender.
// 対局中 (IsStarted かつ not IsEnded) のみ許可する。service.Surrender を経由
// することで WebSocket チャネルに `ended` イベントを publish するので、両
// プレイヤーのクライアントが即座に終局状態を検出できる。
func (h *Handler) Surrender(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req struct {
		GameID string `json:"gameId"`
	}
	if err := c.Bind(&req); err != nil || req.GameID == "" {
		return apierr.JSONInvalidParam(c)
	}

	// federation Leave を送るために winner (= 相手) を先に引いておく。
	// service.Surrender は repo 越しに game を読むが、federation session の
	// lookup は handler のタイミングで必要なので preload する。
	game, err := h.repo.FindByID(req.GameID)
	if err != nil && !repository.IsNotFound(err) {
		// **DB 障害を not-found に丸めない** (#2792)。
		return c.JSON(http.StatusInternalServerError, apierr.InternalError())
	}
	if err != nil {
		return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_GAME", "No such game.", "ace0b11f-e0a6-4076-a30d-e8284c81b2df"))
	}
	// #2106 L16: upstream surrender.ts は isEnded(ALREADY_ENDED) を player 判定(ACCESS_DENIED)
	// より先に評価する。終了済 game への非プレイヤー surrender は ALREADY_ENDED(400) を返す。
	if game.IsEnded {
		return c.JSON(http.StatusBadRequest, apierr.Error("ALREADY_ENDED", "Game has already ended.", "6c2ad4a6-cbf1-4a5b-b187-b772826cfc6d"))
	}
	if game.User1ID != user.ID && game.User2ID != user.ID {
		return c.JSON(http.StatusBadRequest, apierr.Error("ACCESS_DENIED", "Access denied.", "6e04164b-a992-4c93-8489-2123069973e1"))
	}

	// service が注入されていればそちらを経由する (本来のパス)。
	// フォールバックは従来の repo 直接操作 (service 未注入の古いテスト互換)。
	if h.svc != nil {
		if err := h.svc.Surrender(c.Request().Context(), req.GameID, user.ID); err != nil {
			return surrenderErrorResponse(c, err)
		}
	} else {
		// svc 未配線 path は legacy test 互換。winnerID もここで計算する。
		var winnerID string
		if game.User1ID == user.ID {
			winnerID = game.User2ID
		} else {
			winnerID = game.User1ID
		}
		now := time.Now()
		game.IsEnded = true
		game.EndedAt = &now
		game.WinnerID = &winnerID
		game.SurrenderedUserID = &user.ID
		_ = h.repo.Update(game)
	}

	// Leave 配信 + fedCache cleanup は Service.Surrender が実行済み
	// (#417 Devin review で全終了経路を Service 側に統一)。
	return c.NoContent(http.StatusNoContent)
}

// surrenderErrorResponse maps core/reversi service errors to Misskey-
// compatible HTTP error bodies. Unknown errors fall back to 500.
//
// 本 helper は Surrender ハンドラ専用なので NO_SUCH_GAME / ACCESS_DENIED /
// ALREADY_ENDED はすべて upstream surrender.ts:20,26,32 の endpoint 固有
// UUID を使う (#1553)。NOT_STARTED は upstream surrender に存在しない
// cherrypick 由来 code のため独自 UUID を維持する。
func surrenderErrorResponse(c *echo.Context, err error) error {
	switch {
	case errors.Is(err, corereversi.ErrGameNotFound):
		return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_GAME", "No such game.", "ace0b11f-e0a6-4076-a30d-e8284c81b2df"))
	case errors.Is(err, corereversi.ErrNotPlayer):
		return c.JSON(http.StatusBadRequest, apierr.Error("ACCESS_DENIED", "Access denied.", "6e04164b-a992-4c93-8489-2123069973e1"))
	case errors.Is(err, corereversi.ErrAlreadyEnded):
		return c.JSON(http.StatusBadRequest, apierr.Error("ALREADY_ENDED", "Game has already ended.", "6c2ad4a6-cbf1-4a5b-b187-b772826cfc6d"))
	case errors.Is(err, corereversi.ErrNotStarted):
		return c.JSON(http.StatusBadRequest, apierr.Error("NOT_STARTED", "Game has not started yet.", "ac4bb45f-ea81-44d3-a5b3-fe5f30be2c8d"))
	}
	return c.JSON(http.StatusInternalServerError, apierr.Error("INTERNAL_ERROR", "Internal error.", "5d37dbcb-891e-41ca-a3d6-e690c97775ac"))
}

// Verify handles POST /api/reversi/verify — verify game integrity.
// クライアントが送ってくる `crc32` を保存済みの game.crc32 と比較し、
// 不一致なら `{desynced: true, game}` を返してフロント側で restoreGame を
// 走らせる。一致なら `{desynced: false}` のみ。
func (h *Handler) Verify(c *echo.Context) error {
	var req struct {
		GameID string  `json:"gameId"`
		CRC32  *string `json:"crc32"`
	}
	// crc32 は upstream verify.ts:38-41 で required (gameId と同列)。欠落を
	// 黙って desynced=false にすると client 側の desync が一生検出されない。
	// 本家は required の string とするだけなので、空文字は通して保存済みの値と
	// 比べる (#3843)。
	if err := c.Bind(&req); err != nil || req.GameID == "" || req.CRC32 == nil {
		return apierr.JSONInvalidParam(c)
	}
	game, err := h.repo.FindByID(req.GameID)
	if err != nil && !repository.IsNotFound(err) {
		// **DB 障害を not-found に丸めない** (#2792)。
		return c.JSON(http.StatusInternalServerError, apierr.InternalError())
	}
	if err != nil {
		// verify の noSuchGame は upstream verify.ts:17 の endpoint 固有 UUID。
		return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_GAME", "No such game.", "8fb05624-b525-43dd-90f7-511852bdfeee"))
	}

	// upstream checkCrc は DB 保存済みの game.crc32 と直接比較する
	// (ReversiService.ts:618)。ログ再生で都度再計算すると保存値と別ソースに
	// なり desync 判定が本家と乖離するため、StartGame / PutStone が更新する
	// 保存値をそのまま使う (#1553)。保存値が無い (開始前) 場合は本家同様
	// 不一致 = desynced 扱いになり、client は game から状態を復元する。
	desynced := game.CRC32 == nil || *game.CRC32 != *req.CRC32
	resp := map[string]any{"desynced": desynced}
	if desynced {
		resp["game"] = packGame(h.entityPacker, game, h.idGen)
	}
	return c.JSON(http.StatusOK, resp)
}

// matchAny implements the random-opponent path of /api/reversi/match (#2407).
//
// upstream `ReversiService.matchAnyUser` と同じ順序で 3 段階に分かれる。
//
//  1. 既に成立している未開始の対局があればそれを返す (multiple=false のとき)
//  2. 自分宛ての招待があれば、それを受ける
//  3. 待機列で相手を探す。居なければ自分が待機列に入って 204
//
// 順序が意味を持つ。2 を 3 より先に見ないと、自分を名指しで誘っている相手が
// 居るのに無関係な相手とマッチしてしまう。
//
// # 連合はしない
//
// 待機列 (3) に載るのは **このインスタンスで認証を通した local user だけ**なので、
// ランダムマッチの相手がリモートになることはない。upstream Misskey も
// yojo-art/cherrypick も連合ランダムマッチは持っていないので、意図的に揃えている。
//
// ただし (2) の招待は inbound AP Invite 由来 = リモートからのものがありうる。
// そちらは specific-match と同じ accept 経路 (`sendJoinForAcceptedInvite`) を
// 通るので、連合対局として正しく成立する。
func (h *Handler) matchAny(c *echo.Context, user *model.User, noIrregularRules, multiple bool) error {
	ctx := c.Request().Context()

	// 1. 直近の未開始対局の再利用。upstream は multiple=true でこれを飛ばして
	//    毎回新しく探す (ReversiService.ts:146)。
	if !multiple {
		if g := h.findPendingGameFor(user.ID); g != nil && !(g.User2ID == user.ID && g.User1ID != user.ID) {
			return c.JSON(http.StatusOK, packGame(h.entityPacker, g, h.idGen))
		}
	}

	// 2. 自分宛ての招待を消費する。mk-go では招待が reversi_game 行なので、
	//    「自分が User2 の未開始 game」がそれにあたる。specific-match の
	//    accept 経路と同じ扱いにして、相手に Join を返す。
	if g := h.findPendingInvitationTo(c, user.ID); g != nil {
		if err := h.sendJoinForAcceptedInvite(c, user, g); errors.Is(err, corelocalfederation.ErrFederationDisabled) {
			return federationDisabledResponse(c)
		}
		h.acceptInvitation(c, g)
		return c.JSON(http.StatusOK, packGame(h.entityPacker, g, h.idGen))
	}

	// 3. 待機列。
	if h.svc == nil {
		return c.NoContent(http.StatusNoContent)
	}
	res, err := h.svc.EnqueueMatchAny(ctx, user.ID, noIrregularRules)
	if err != nil {
		return c.JSON(http.StatusInternalServerError, apierr.Error("INTERNAL_ERROR", "Internal error.", "5d37dbcb-891e-41ca-a3d6-e690c97775ac"))
	}
	if !res.Matched() {
		// 待機列に入った。frontend の matchHeatbeat が再呼び出しする。
		return c.NoContent(http.StatusNoContent)
	}

	// 相手を確保できたので対局を作る。**待機列から取れた時点で相手は確定して
	// いる** (ZRem の戻り値で排他済み) ので、ここで作った game が二重になる
	// ことはない。
	now := time.Now()
	game := &model.ReversiGame{
		ID:                   h.idGen.Generate(now),
		User1ID:              res.OpponentID,
		User2ID:              user.ID,
		Map:                  defaultMap,
		BW:                   "random",
		NoIrregularRules:     res.NoIrregularRules,
		TimeLimitForEachTurn: 90,
		Logs:                 datatypes.JSON("[]"),
	}
	if err := h.repo.Create(game); err != nil {
		// 対局を作れなかったら相手を待機列に戻す。ここで戻さないと、確保だけ
		// して対局が無い「消えた待機者」になる。
		if h.svc != nil {
			_, _ = h.svc.EnqueueMatchAny(ctx, res.OpponentID, res.NoIrregularRules)
		}
		return c.JSON(http.StatusInternalServerError, apierr.Error("INTERNAL_ERROR", "Internal error.", "5d37dbcb-891e-41ca-a3d6-e690c97775ac"))
	}

	// 相手側は heartbeat を待たずに対局へ入れるよう stream で知らせる。
	// specific-match の invited と同じ経路。
	if h.streamPub != nil {
		h.streamPub.PublishInvited(res.OpponentID, user)
	}
	// Elythia: 待っていたのがプラグインの管理するアカウントなら、組まれた対局を
	// 知らせる (#3942)。bot は stream の invited を受けられないので、これで対局を知る
	if h.inviteObs != nil {
		h.inviteObs.ReversiInvited(ctx, res.OpponentID, user.ID, game.ID)
	}
	return c.JSON(http.StatusOK, packGame(h.entityPacker, game, h.idGen))
}

// findPendingGameFor returns the caller's most recent unstarted game within the
// dedup window, regardless of who invited whom. upstream matchAnyUser の
// 「既にマッチしている対局が無いか探す(3分以内)」に対応する。
func (h *Handler) findPendingGameFor(userID string) *model.ReversiGame {
	games, err := h.repo.ListByUser(userID, 20)
	if err != nil {
		return nil
	}
	for _, g := range games {
		if g.IsStarted || g.IsEnded {
			continue
		}
		if !h.withinMatchDedupWindow(g) {
			continue
		}
		return g
	}
	return nil
}

// findPendingInvitationTo returns any pending invitation addressed to userID
// (= unstarted game where the caller is User2), regardless of the inviter.
//
// specific-match は相手が分かっているので FindPendingInvitation を使うが、
// any-match は「誰でもいいから自分宛ての招待」を探す。
func (h *Handler) findPendingInvitationTo(c *echo.Context, userID string) *model.ReversiGame {
	return h.firstLiveInvitation(c, userID, "")
}

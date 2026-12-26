package reversi

import (
	"context"
	crand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"strconv"
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/redis/go-redis/v9"
)

// --- Federation ID cache (existing) ---

// FederationIDTTL is how long a reversi federation session mapping lives in
// Redis. 長時間ゲーム (持ち時間無制限) でも 1 日余り持てば十分というトレードオフ。
//
// 25時間にしているのは、未開始の対局を消す掃除(#3956)が対応を使って相手に知らせるため。
// 掃除は毎日0時に、作られてから10分を過ぎた対局を消すので、前日の23時50分より後に
// 作られた対局は翌々日の0時(作られてから24時間〜24時間10分)まで残る。24時間だと
// その前に対応が切れて知らせられない。acceptedTTL(accept.go)と同じ考え方。
const FederationIDTTL = 25 * time.Hour

// FederationIDCache manages federationId ↔ gameId mapping in Redis.
// This is the PRIMARY store for reversi federation session mapping — there
// is no DB column backing it (so `reversi_game` stays本家 Misskey互換)。
// Server restart risks: Redis AOF/RDB 永続化に依存する。flush 時は進行中の
// 連合ゲームが inbox から辿れなくなる (ゲーム行自体はローカルで残る)。
type FederationIDCache struct {
	redis redis.Cmdable
}

// NewFederationIDCache creates a new cache.
func NewFederationIDCache(r redis.Cmdable) *FederationIDCache {
	return &FederationIDCache{redis: r}
}

// sessionToGameKey / gameToSessionKey は Redis 上の key 構成。前者が双方向
// lookup の primary、後者は "このゲームは連合ゲームか" を判定する reverse。
func sessionToGameKey(sessionID string) string { return "reversi:fed:session:" + sessionID }
func gameToSessionKey(gameID string) string    { return "reversi:fed:game:" + gameID }

// Set stores a bidirectional federationId ↔ gameId mapping.
func (c *FederationIDCache) Set(ctx context.Context, federationID, gameID string) {
	if c.redis == nil {
		return
	}
	c.redis.Set(ctx, sessionToGameKey(federationID), gameID, FederationIDTTL)
	c.redis.Set(ctx, gameToSessionKey(gameID), federationID, FederationIDTTL)
}

// Get retrieves a gameId from a federationId.
func (c *FederationIDCache) Get(ctx context.Context, federationID string) (string, error) {
	if c.redis == nil {
		return "", redis.Nil
	}
	return c.redis.Get(ctx, sessionToGameKey(federationID)).Result()
}

// GetSessionByGame returns the federation session id that maps to gameID, or
// ("", false) when the game is not federated (or the mapping has expired).
// 用途: api/reversi/handler が Surrender / Leave 時にリモートへ送信要否を判定する。
func (c *FederationIDCache) GetSessionByGame(ctx context.Context, gameID string) (string, bool) {
	if c.redis == nil {
		return "", false
	}
	v, err := c.redis.Get(ctx, gameToSessionKey(gameID)).Result()
	if err != nil || v == "" {
		return "", false
	}
	return v, true
}

// Delete removes both directions of the mapping. 呼び出しは明示的な削除が
// 必要な場面 (ゲーム終了時、CancelMatch 時) に限る。
func (c *FederationIDCache) Delete(ctx context.Context, federationID, gameID string) {
	if c.redis == nil {
		return
	}
	if federationID != "" {
		c.redis.Del(ctx, sessionToGameKey(federationID))
	}
	if gameID != "" {
		c.redis.Del(ctx, gameToSessionKey(gameID))
	}
}

// joinSentKey / IsJoinSent / MarkJoinSent は accept 時の Join が既に
// 送信済みかを追跡する。/reversi/show-game で User2 が pending game を
// 表示するたびに Join を再送してしまう問題の軽減 (#417 Devin review)。
// delivery 自体は相手側で idempotent だが、無駄なネットワーク呼び出しと
// log ノイズを減らす。
func joinSentKey(federationID string) string { return "reversi:fed:join-sent:" + federationID }

// IsJoinSent reports whether Join has already been delivered for the session.
func (c *FederationIDCache) IsJoinSent(ctx context.Context, federationID string) bool {
	if c.redis == nil || federationID == "" {
		return false
	}
	n, err := c.redis.Exists(ctx, joinSentKey(federationID)).Result()
	return err == nil && n > 0
}

// MarkJoinSent records that Join has been delivered. TTL は federation 本体
// の mapping (FederationIDTTL) と合わせる。
func (c *FederationIDCache) MarkJoinSent(ctx context.Context, federationID string) {
	if c.redis == nil || federationID == "" {
		return
	}
	c.redis.Set(ctx, joinSentKey(federationID), "1", FederationIDTTL)
}

// ValidUpdateKeys lists the keys that can be changed via federation Update.
var ValidUpdateKeys = map[string]bool{
	"map":                  true,
	"bw":                   true,
	"isLlotheo":            true,
	"canPutEverywhere":     true,
	"loopedBoard":          true,
	"timeLimitForEachTurn": true,
	"noIrregularRules":     true,
}

// IsValidUpdateKey checks if a key is allowed for federation settings updates.
func IsValidUpdateKey(key string) bool {
	return ValidUpdateKeys[key]
}

// --- Errors returned by Service methods ---

var (
	// ErrGameNotFound is returned when the referenced game does not exist.
	ErrGameNotFound = errors.New("reversi game not found")
	// ErrNotPlayer is returned when a non-player attempts a player-only action.
	ErrNotPlayer = errors.New("user is not a player in this game")
	// ErrAlreadyStarted is returned when attempting pre-start changes on a
	// running game.
	ErrAlreadyStarted = errors.New("reversi game already started")
	// ErrAlreadyEnded is returned when attempting any action on a concluded game.
	ErrAlreadyEnded = errors.New("reversi game already ended")
	// ErrNotStarted is returned when attempting in-game actions on a pre-start
	// game.
	ErrNotStarted = errors.New("reversi game not yet started")
	// ErrNotYourTurn is returned when a player tries to move out of turn.
	ErrNotYourTurn = errors.New("not your turn")
	// ErrInvalidMove is returned when a move violates game rules.
	ErrInvalidMove = errors.New("invalid move")
	// ErrInvalidSetting is returned when an updateSettings key/value is refused.
	ErrInvalidSetting = errors.New("invalid setting")
	// ErrTooManyChanges is returned when a player changes their ready state or
	// the settings of a game more often than preStartChangeLimit allows.
	ErrTooManyChanges = errors.New("too many changes to the game before it starts")
)

// preStartChangeLimit and preStartChangeWindow bound how often one player may
// change their ready state or the settings of one game before it starts.
//
// Elythia: 変更のたびに、相手の画面への配信、プラグインのキュー (相手が bot のとき)、
// 連合の対局なら相手への配送が 1 本ずつ積まれる。準備完了を切り替え続けるだけで、
// bot のほかの通知を遅らせられた (2026-11-22 の監査)。画面から押す回数なら届かない量にする。
// カスタムのマップは 1 マスのクリックごとに 1 回の変更になり、1 マスは 4 つの状態を
// 巡るので、8x8 を作り直すと 1 分で 200 回ほどになる。
const (
	preStartChangeLimit  = 300
	preStartChangeWindow = time.Minute
	// preStartChangeLimitFederated is the limit for the changes the federated
	// opponent sends (WithFederatedChange). 送る側の Elythia も同じ上限を持つが、窓の
	// 始まりが違い、配送の再試行や相手の障害の後には届く時刻が固まるので、送る側が
	// 通した変更を受ける側が捨てないよう、余裕を持たせる (捨てると再試行しないので、
	// 両方のサーバーで対局がずれたまま戻らない)。
	preStartChangeLimitFederated = 3 * preStartChangeLimit
)

type federatedChangeKey struct{}

// WithFederatedChange marks ctx as carrying a change the federated opponent
// sent, which preStartChangeLimitFederated bounds instead of
// preStartChangeLimit.
func WithFederatedChange(ctx context.Context) context.Context {
	return context.WithValue(ctx, federatedChangeKey{}, true)
}

// allowPreStartChange counts one change by userID to gameID before it starts,
// and returns ErrTooManyChanges past the limit. Without Redis, or when Redis
// fails, the change is allowed (the limit only keeps a player from flooding
// the notifications).
func (s *Service) allowPreStartChange(ctx context.Context, gameID, userID string) error {
	if s.redis == nil {
		return nil
	}
	key := fmt.Sprintf("reversi:game:preStartChanges:%s:%s", gameID, userID)
	// 数えるのと期限を付けるのを 1 つのトランザクションにする。分けると、期限を付ける
	// 前に失敗したときに期限の無い数が残り、その対局ではずっと断られる。
	var incr *redis.IntCmd
	_, err := s.redis.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		incr = pipe.Incr(ctx, key)
		pipe.ExpireNX(ctx, key, preStartChangeWindow)
		return nil
	})
	if err != nil {
		slog.Warn("reversi: count a pre-start change failed", "gameId", gameID, "err", err)
		return nil
	}
	limit := int64(preStartChangeLimit)
	if federated, _ := ctx.Value(federatedChangeKey{}).(bool); federated {
		limit = preStartChangeLimitFederated
	}
	if incr.Val() > limit {
		return ErrTooManyChanges
	}
	return nil
}

// --- PubSub publisher interface ---

// GamePublisher is the minimal interface the Service uses to push events to
// the reversi WebSocket channel. 循環依存を避けるため interface で受ける。
type GamePublisher interface {
	PublishGameEvent(gameID, eventType string, body any)
}

// FederationDeliverer is the minimal interface used by the Service to send AP
// activities to a remote opponent when state changes (UpdateReady /
// UpdateSettings / PutStone / CancelGame / Surrender)。循環依存を避けるため
// interface で受ける (実装は core/federation.DeliverService)。
type FederationDeliverer interface {
	DeliverToUser(signerUserID string, recipient *model.User, body []byte) error
}

// GameObserver is told about every event the Service publishes for a game,
// with the game itself (#3942). プラグインが管理するアカウントへの通知
// (core/pluginnotify) が実装する。stream と違い対局者を知る必要があるので、
// gameID でなく行を渡す。
type GameObserver interface {
	ReversiGameEvent(ctx context.Context, game *model.ReversiGame, event string)
}

// UserLookup is the minimal interface used by the Service to resolve the
// opposing player during federation delivery. repository.UserRepository が
// そのまま満たすので実体実装の追加は不要。
type UserLookup interface {
	FindByID(id string) (*model.User, error)
}

// --- Core service ---

// Service manages reversi game state transitions and publishes updates to
// the matching WebSocket channel.
type Service struct {
	repo      repository.ReversiRepository
	publisher GamePublisher
	redis     redis.Cmdable
	fedCache  *FederationIDCache
	// Federation delivery (#417)。未設定時は state 変化時の outbound を何も
	// 送らない = ローカル同士の対戦や非連合セッションではそもそも deliver 不要。
	deliverer FederationDeliverer
	userRepo  UserLookup
	baseURL   string
	// stream で配る UserLite の avatarUrl を決める関数。core は entity を import
	// できないので、メディアプロキシを通す (*entity.Packer).IdenticonURL を server から渡す。
	avatarURL func(*model.User) string
	// observer は stream に出すイベントを、対局の行と一緒に受ける (#3942)。nil なら呼ばない。
	observer GameObserver
	// matched は招待が受けられたことを招待した人に知らせる (#3946)。nil なら知らせない。
	matched MatchedNotifier
	// lockWait は手のロックを待つ上限。0 なら putStoneLockWait (テストが短くする)。
	lockWait time.Duration
}

// NewService constructs a Service with the required dependencies.
func NewService(
	repo repository.ReversiRepository,
	publisher GamePublisher,
	r redis.Cmdable,
) *Service {
	return &Service{repo: repo, publisher: publisher, redis: r}
}

// SetFederationCache attaches a FederationIDCache so that federated
// Invite/Join/Leave messages can resolve the game id.
func (s *Service) SetFederationCache(c *FederationIDCache) {
	s.fedCache = c
}

// SetFederationDeliverer attaches a deliverer used to push reversi Update /
// Leave activities to a remote opponent on state changes (#417 P1)。deliverer
// が nil のときは連合外 Service として動作する (既存互換)。
func (s *Service) SetFederationDeliverer(d FederationDeliverer) {
	s.deliverer = d
}

// SetUserRepo attaches a user lookup used by federation delivery to resolve
// actor / opponent Host / URI。
func (s *Service) SetUserRepo(r UserLookup) {
	s.userRepo = r
}

// SetGameObserver sets the observer told about every published game event
// (#3942).
func (s *Service) SetGameObserver(o GameObserver) {
	s.observer = o
}

// SetAvatarURLFunc sets the function that resolves the avatarUrl of the
// UserLite maps embedded in stream events. Without it, remote users get their
// identicon URL and local users keep their stored avatarUrl.
func (s *Service) SetAvatarURLFunc(f func(*model.User) string) {
	s.avatarURL = f
}

// fallbackAvatarURL is the avatarUrl used when SetAvatarURLFunc was not called.
//
// リモートの人の avatarUrl は相手のサーバーを指す。プロキシを通さずに返すと、
// 対局を見ている人のブラウザが相手のサーバーへ直接取りに行くので、配線されて
// いないときは identicon にする。avatar が空なら identicon URL を返すのは本家互換。
func fallbackAvatarURL(u *model.User) string {
	remote := u.Host != nil && *u.Host != ""
	if !remote && u.AvatarURL != nil && *u.AvatarURL != "" {
		return *u.AvatarURL
	}
	host := ""
	if remote {
		host = "@" + *u.Host
	}
	return "/identicon/" + u.Username + host
}

// SetBaseURL records the local instance base URL (https://<host>) used to
// build actor URIs in outbound Reversi activities.
func (s *Service) SetBaseURL(u string) {
	s.baseURL = u
}

// deliverStateToOpponent renders an Update(Game) activity for the state change
// and delivers it to the remote opponent when federation is wired and the
// opponent is actually remote。
//
// actor が remote のとき (inbox 受信経由で Service を呼んだケース) は、相手に
// echo back しないよう skip する。CherryPick は同じ guard を ApGameService 側
// で effectively 入れているが、mk-go では Service 内部で判定して呼び出し元を
// 軽くしている。
func (s *Service) deliverStateToOpponent(ctx context.Context, game *model.ReversiGame, actorUserID string, state APGameState) {
	// skip 経路はローカル対戦でも毎ターン踏むので log しない
	// (#417 Devin review: Info だと busy instance でノイジー)。
	if s.deliverer == nil || s.userRepo == nil || s.fedCache == nil || s.baseURL == "" {
		return
	}
	actor, err := s.userRepo.FindByID(actorUserID)
	if err != nil || actor == nil || actor.Host != nil {
		return
	}
	oppID := opponent(game, actorUserID)
	opp, err := s.userRepo.FindByID(oppID)
	if err != nil || opp == nil || opp.Host == nil || opp.URI == nil {
		return
	}
	sessionID, ok := s.fedCache.GetSessionByGame(ctx, game.ID)
	if !ok {
		return
	}
	state.GameSessionID = sessionID
	activity := RenderUpdate(s.baseURL, s.baseURL+"/users/"+actor.ID, *opp.URI, state)
	body, err := json.Marshal(activity)
	if err != nil {
		return
	}
	slog.Info("reversi deliver: sending update", "gameId", game.ID, "type", state.Type, "session", sessionID, "to", oppID)
	_ = s.deliverer.DeliverToUser(actor.ID, opp, body)
}

// deliverLeaveToOpponent renders a Leave(Game) activity and delivers it to
// the remote opponent on Surrender / CancelGame by a local player。
func (s *Service) deliverLeaveToOpponent(ctx context.Context, game *model.ReversiGame, actorUserID string) {
	if s.deliverer == nil || s.userRepo == nil || s.fedCache == nil || s.baseURL == "" {
		return
	}
	actor, err := s.userRepo.FindByID(actorUserID)
	if err != nil || actor == nil || actor.Host != nil {
		return
	}
	oppID := opponent(game, actorUserID)
	opp, err := s.userRepo.FindByID(oppID)
	if err != nil || opp == nil || opp.Host == nil || opp.URI == nil {
		return
	}
	sessionID, ok := s.fedCache.GetSessionByGame(ctx, game.ID)
	if !ok {
		return
	}
	activity := RenderLeave(s.baseURL, s.baseURL+"/users/"+actor.ID, *opp.URI, sessionID)
	body, err := json.Marshal(activity)
	if err != nil {
		return
	}
	_ = s.deliverer.DeliverToUser(actor.ID, opp, body)
}

// deliverUndoInviteToOpponent renders an Undo(Invite) and delivers it to the
// remote invitee when the local inviter cancels a pre-start game. CherryPick
// protocol-wise Leave is reserved for started games, Undo(Invite) is the
// correct form for retracting a pending invitation (#417 P4)。
// invitee 側 (User2 = local) がキャンセルする経路では Undo(Invite) ではなく
// 従来の Leave を送る (Undo は invitee からは投げないのが CherryPick 仕様)。
func (s *Service) deliverUndoInviteToOpponent(ctx context.Context, game *model.ReversiGame, actorUserID string) {
	if s.deliverer == nil || s.userRepo == nil || s.fedCache == nil || s.baseURL == "" {
		return
	}
	actor, err := s.userRepo.FindByID(actorUserID)
	if err != nil || actor == nil || actor.Host != nil {
		return
	}
	// Undo(Invite) は「招待者が招待を取り消す」セマンティクスなので、
	// キャンセル実行者が招待側 (User1) でない場合は Leave にフォールバック。
	if game.User1ID != actorUserID {
		s.deliverLeaveToOpponent(ctx, game, actorUserID)
		return
	}
	oppID := opponent(game, actorUserID)
	opp, err := s.userRepo.FindByID(oppID)
	if err != nil || opp == nil || opp.Host == nil || opp.URI == nil {
		return
	}
	sessionID, ok := s.fedCache.GetSessionByGame(ctx, game.ID)
	if !ok {
		return
	}
	actorURI := s.baseURL + "/users/" + actor.ID
	original := RenderInvite(s.baseURL, sessionID, actorURI, *opp.URI, "")
	// ActivityPub 慣習では @context は outer activity にのみ付く。
	// CherryPick の normalizer は nested を許容するが strict な peer
	// 向けに inner Invite の Context を空にする (#417 P4 Devin review)。
	original.Context = nil
	undo := RenderUndo(s.baseURL, actorURI, original)
	undo.To = *opp.URI
	body, err := json.Marshal(undo)
	if err != nil {
		return
	}
	slog.Info("reversi deliver: sending undo(invite)", "gameId", game.ID, "session", sessionID, "to", oppID)
	_ = s.deliverer.DeliverToUser(actor.ID, opp, body)
}

// --- Queries ---

// Get fetches a game by id.
func (s *Service) Get(_ context.Context, gameID string) (*model.ReversiGame, error) {
	game, err := s.repo.FindByID(gameID)
	if err != nil {
		// **DB 障害を not-found に丸めない** (#2799)。
		if !repository.IsNotFound(err) {
			return nil, err
		}
		return nil, ErrGameNotFound
	}
	return game, nil
}

// --- Pre-start transitions ---

// UpdateReady toggles the per-user ready flag. When both players are ready,
// StartGame is fired automatically.
func (s *Service) UpdateReady(ctx context.Context, gameID, userID string, ready bool) error {
	game, err := s.Get(ctx, gameID)
	if err != nil {
		return err
	}
	if game.IsStarted {
		return ErrAlreadyStarted
	}
	if game.IsEnded {
		return ErrAlreadyEnded
	}
	if !isPlayer(game, userID) {
		return ErrNotPlayer
	}
	if err := s.allowPreStartChange(ctx, gameID, userID); err != nil {
		return err
	}
	// ローカルWS経由のreadyと連合inbox経由の相手readyが並行して走ると、
	// Get→full-row Saveのread-modify-writeでは相手のready=trueをstale値で
	// 上書きするlost updateが起きる (#1626)。自分のカラムだけをguard付き
	// 単一UPDATEで書き、読み直した最新行で以降の判定を行う。
	game, err = s.repo.UpdateReadyState(gameID, game.User1ID == userID, ready)
	if err != nil {
		return err
	}
	if game == nil {
		// guard不成立: pre-checkとUPDATEの間にstarted/ended/削除へ遷移した
		fresh, ferr := s.Get(ctx, gameID)
		if ferr != nil {
			return ferr
		}
		if fresh.IsEnded {
			return ErrAlreadyEnded
		}
		return ErrAlreadyStarted
	}
	s.publish(ctx, game, "changeReadyStates", map[string]any{
		"user1": game.User1Ready,
		"user2": game.User2Ready,
	})
	// 連合対戦の場合は ready_states Update を相手に配信 (#417 P1)。
	readyVal := ready
	s.deliverStateToOpponent(ctx, game, userID, APGameState{
		Type:  "ready_states",
		Ready: &readyVal,
	})
	if game.User1Ready && game.User2Ready {
		// 両者 ready=true を並行送信すると、もう一方の UpdateReady が先に
		// StartGame を完了させ、こちらの再 read が isStarted=true の game を
		// 観測することがある。その状態で StartGame を呼ぶと冒頭 guard が
		// ErrAlreadyStarted を返すが、両者 ready で game が開始済み =
		// 望む終状態に到達しているので idempotent success として nil に倒す
		// (#1636)。MarkStarted の atomic claim は started イベントを 1 回に
		// 抑えており、後勝ち側に spurious な ALREADY_STARTED を返さない。
		// 非並行の「既に開始済み game への ready 操作」は本関数冒頭の
		// game.IsStarted guard が引き続き ErrAlreadyStarted を返す。
		if err := s.StartGame(ctx, game); err != nil && !errors.Is(err, ErrAlreadyStarted) {
			return err
		}
		return nil
	}
	return nil
}

// UpdateSettings mutates a single pre-start setting (map, bw, isLlotheo, etc.)
// and broadcasts the change so both clients can re-render.
func (s *Service) UpdateSettings(ctx context.Context, gameID, userID, key string, value json.RawMessage) error {
	game, err := s.Get(ctx, gameID)
	if err != nil {
		return err
	}
	if game.IsStarted || game.IsEnded {
		return ErrAlreadyStarted
	}
	if !isPlayer(game, userID) {
		return ErrNotPlayer
	}
	if !IsValidUpdateKey(key) {
		return ErrInvalidSetting
	}
	if err := applySetting(game, key, value); err != nil {
		return err
	}
	// 読める設定だけを数える (拒んだ変更は配信を起こさない)。
	if err := s.allowPreStartChange(ctx, gameID, userID); err != nil {
		return err
	}
	// 設定変更は ready 状態をリセットする (本家挙動)
	game.User1Ready = false
	game.User2Ready = false
	// 読んでから書くまでに始まった対局を未開始に戻さないよう、未開始の間だけ、
	// 変えた列だけを書く。
	updated, err := s.repo.UpdateSetting(game, key)
	if err != nil {
		return err
	}
	if !updated {
		// 始まったか、終わったか、取り消された
		if _, err := s.Get(ctx, gameID); err != nil {
			return err
		}
		return ErrAlreadyStarted
	}
	var valueAny any
	_ = json.Unmarshal(value, &valueAny)
	s.publish(ctx, game, "updateSettings", map[string]any{
		"userId": userID,
		"key":    key,
		"value":  valueAny,
	})
	s.publish(ctx, game, "changeReadyStates", map[string]any{
		"user1": false, "user2": false,
	})
	// 連合対戦の場合は settings Update を相手に配信 (#417 P1)。
	s.deliverStateToOpponent(ctx, game, userID, APGameState{
		Type:  "settings",
		Key:   key,
		Value: valueAny,
	})
	return nil
}

// CancelGame aborts a pre-start game. Both players receive `canceled` and the
// game row is deleted.
func (s *Service) CancelGame(ctx context.Context, gameID, userID string) error {
	game, err := s.Get(ctx, gameID)
	if err != nil {
		return err
	}
	if game.IsStarted {
		return ErrAlreadyStarted
	}
	if !isPlayer(game, userID) {
		return ErrNotPlayer
	}
	// 先に行を消し、消せたときだけ知らせる。読んでから消すまでに始まった対局を
	// 消したり、続いている対局の取り消しを相手に送ったりしないため。
	deleted, err := s.repo.DeleteNotStarted(gameID)
	if err != nil {
		return err
	}
	if !deleted {
		if _, err := s.Get(ctx, gameID); err != nil {
			// 並行した取り消しが先に消した。知らせるのもそちらが済ませるので、
			// 取り消しは成功として扱う。
			if errors.Is(err, ErrGameNotFound) {
				return nil
			}
			return err
		}
		return ErrAlreadyStarted
	}
	// 終了 AP activity の配信は fedCache を片付ける前に行う (配信に必要な
	// session マッピングが残っているうちに送る)。
	// CherryPick protocol-wise: pre-start + actor が招待側は Undo(Invite)、
	// それ以外は Leave (#417 P4)。CancelGame は pre-start 用 API なので
	// Undo(Invite) 分岐、Surrender 経路は引き続き Leave。
	s.deliverUndoInviteToOpponent(ctx, game, userID)
	s.cleanupFedCache(ctx, gameID)
	s.publish(ctx, game, "canceled", map[string]any{"userId": userID})
	return nil
}

// CancelOutdatedFederatedGames removes up to limit abandoned pre-start games
// older than thresholdID that have a remote player, telling the remote side
// the same way CancelGame does (#3956). It returns how many games were listed
// and how many were removed; a game started or canceled after it was listed is
// left alone and not counted as removed.
func (s *Service) CancelOutdatedFederatedGames(ctx context.Context, thresholdID string, limit int) (listed, removed int, err error) {
	games, err := s.repo.ListOutdatedFederatedGames(thresholdID, limit)
	if err != nil {
		return 0, 0, fmt.Errorf("list outdated federated reversi games: %w", err)
	}
	for _, game := range games {
		// 先に行を消し、消せたものだけ知らせる。読んでから消すまでに始まった対局や、
		// 利用者が取り消した対局(CancelGameが知らせ済み)には送らない。配送に要る
		// 相手との対応はRedisにあり、行を消しても残っている。
		ok, err := s.repo.DeleteNotStarted(game.ID)
		if err != nil {
			return len(games), removed, fmt.Errorf("delete outdated reversi game %s: %w", game.ID, err)
		}
		if !ok {
			continue
		}
		removed++
		// 送り手はローカルの側の利用者。招待した側(User1)がローカルならUndo(Invite)、
		// 招待された側だけがローカルならLeaveになる(CancelGameと同じ分岐)。
		if actorID := localPlayerID(game); actorID != "" {
			s.deliverUndoInviteToOpponent(ctx, game, actorID)
		}
		s.cleanupFedCache(ctx, game.ID)
	}
	return len(games), removed, nil
}

// localPlayerID returns the id of the local player of a preloaded game,
// preferring User1, or "" when neither preloaded player is local.
func localPlayerID(game *model.ReversiGame) string {
	if game.User1 != nil && game.User1.Host == nil {
		return game.User1ID
	}
	if game.User2 != nil && game.User2.Host == nil {
		return game.User2ID
	}
	return ""
}

// --- Start ---

// StartGame transitions the game to in-progress state. It does nothing when the
// stored row no longer has both players ready. color 割り当ては
// game.BW ("random" | "1" | "2") に従い、Redis に最初のターンタイマーをセット
// してから `started` イベントを publish する。
func (s *Service) StartGame(ctx context.Context, game *model.ReversiGame) error {
	if game.IsStarted {
		return ErrAlreadyStarted
	}
	if game.IsEnded {
		return ErrAlreadyEnded
	}

	// 連合対戦の場合は session id から決定論的に black を算出する
	// (両サイドで同じ値になる必要がある)。CherryPick startGame と一致。
	sessionID := ""
	if s.fedCache != nil {
		if sid, ok := s.fedCache.GetSessionByGame(ctx, game.ID); ok {
			sessionID = sid
		}
	}
	black := pickBlack(game.BW, sessionID)
	game.Black = &black
	game.IsStarted = true
	now := time.Now()
	game.StartedAt = &now

	// 開始時点の盤面 CRC32 を保存する (#1553)。upstream startGame は fresh
	// engine の calcCrc32 を crc32 カラムに書き、以降 /reversi/verify は
	// この保存値とクライアント申告値を比較する (ReversiService.ts:321,618)。
	// 開始時は logs が空なので EngineFromGame は初期盤面の engine を返す。
	if engine, err := EngineFromGame(game); err == nil {
		crc := strconv.FormatUint(uint64(engine.CalcCRC32()), 10)
		game.CRC32 = &crc
	}

	// 初期ターンタイマー: logsCount=0 (まだ一手も置かれていない)。
	// Elythia: 始まった印を書く前に置く (#3942)。後に置くと、その間に時間切れを申告
	// されて、始まった直後の先手が負けになる (キーが無いと時間切れとみなすため)。
	// 取り合いに負けても、勝った側と同じキーを置き直すだけ。
	s.setTurnTimer(ctx, game.ID, 0, game.TimeLimitForEachTurn)

	// 並行UpdateReadyの両者がboth-readyを観測すると、StartGameに二重到達
	// する (#1626)。isStarted=falseをguardにしたatomic claimで先勝ちを決め、
	// 負けた側はstarted publishもせず静かに成功扱いにする。両者のreadyを読んだ後に
	// 設定が変わってreadyが戻ったときも同じで、対局は始めず、readyのやり直しを待つ。
	claimed, err := s.repo.MarkStarted(game)
	if err != nil {
		return err
	}
	if !claimed {
		return nil
	}
	s.publish(ctx, game, "started", map[string]any{"game": s.packGame(game)})
	return nil
}

// --- In-game actions ---

// PutStone validates and applies a move, publishes the log, and ends the game
// if the engine reports terminal state.
// PutStone places a stone at pos for userID. opID is the client-supplied
// operation id (stream putStone の body.id); echoed back in the "log" event so
// the client can reconcile its optimistic move (upstream putStoneToGame の id、
// #1549)。federation 経由など op id が無い経路は空文字を渡す。
func (s *Service) PutStone(ctx context.Context, gameID, userID string, pos int, opID string) error {
	// Elythia: 同じ対局の手を直列にする (#3942)。読んでから行ごと書き戻すので、並行した
	// 2 手が同じ盤面を見て両方とも通り、後から書いた方だけが残る。人の UI では起きにくいが、
	// プラグインの bot は通知を並行に処理する (プラグインのキューは同時に 2 本)。後から来た
	// 手は、ロックが空いてから最新の盤面で手番を確かめ直す。対局者でない人にはロックを
	// 取らせない (他人の対局のロックを占有して手を待たせられる)
	if g, err := s.Get(ctx, gameID); err != nil {
		return err
	} else if !isPlayer(g, userID) {
		return ErrNotPlayer
	}
	defer s.lockGame(ctx, gameID)()
	game, err := s.Get(ctx, gameID)
	if err != nil {
		return err
	}
	if !game.IsStarted {
		return ErrNotStarted
	}
	if game.IsEnded {
		return ErrAlreadyEnded
	}
	if !isPlayer(game, userID) {
		return ErrNotPlayer
	}
	engine, err := EngineFromGame(game)
	if err != nil {
		return err
	}
	myColor, err := playerColor(game, userID)
	if err != nil {
		return err
	}
	if engine.Turn == nil || *engine.Turn != myColor {
		return ErrNotYourTurn
	}
	if !engine.CanPut(myColor, pos) {
		return ErrInvalidMove
	}
	engine.PutStone(pos)

	// logs format は misskey-reversi の SerializedLog と一致させる:
	// [timeDelta, player(0|1), operation(0=put), pos]。フロントエンドの
	// Reversi.Serializer.deserializeLogs がこの shape を要求するため、他の
	// 形式だと restoreGame が空の engine を返し盤面が消える (#417 P1 UDS
	// 検証で発覚)。player は Black=1 / White=0。operation は put のみ。
	var logs [][]int
	if len(game.Logs) > 0 {
		_ = json.Unmarshal(game.Logs, &logs)
	}
	now := time.Now().UnixMilli()
	var timeDelta int64
	if len(logs) == 0 {
		timeDelta = now
	} else {
		// CherryPick: timeDelta = log.time - logs[i-1].time。過去の
		// timeDelta を全部積み上げれば前回 log の絶対時刻になる。
		var prevTotal int64
		for _, e := range logs {
			if len(e) > 0 {
				prevTotal += int64(e[0])
			}
		}
		timeDelta = now - prevTotal
	}
	playerInt := 0
	if myColor { // true == Black
		playerInt = 1
	}
	colorInt := 1
	if !myColor {
		colorInt = 2
	}
	logs = append(logs, []int{int(timeDelta), playerInt, 0, pos})
	raw, _ := json.Marshal(logs)
	game.Logs = raw

	// 一手ごとに盤面 CRC32 を保存する (#1553)。upstream putStoneToGame が
	// engine.calcCrc32() を都度 game.crc32 に書くのと同じ
	// (ReversiService.ts:489-493)。/reversi/verify の desync 判定はこの
	// 保存値に対して行われるため、更新を怠ると対局中の verify が常に
	// desynced になる。
	crc := strconv.FormatUint(uint64(engine.CalcCRC32()), 10)
	game.CRC32 = &crc

	if engine.Turn == nil {
		// ゲーム終了
		if err := s.finalizeGame(ctx, game, engine); err != nil {
			return err
		}
	} else {
		// Elythia: 次の手番のタイマーは、手を書く前に置く (#3942)。後に置くと、その間に
		// 時間切れを申告されて相手が負けになる (手数が進んだのにキーが無い瞬間ができる。
		// 打った本人が申告の時機を選べる。レビューで実測)。書けなかったときは、使われない
		// キーが残るだけ
		s.setTurnTimer(ctx, game.ID, len(logs), game.TimeLimitForEachTurn)
		if err := s.repo.Update(game); err != nil {
			return err
		}
	}

	// upstream putStoneToGame は log event に client op id を含める
	// (`{...log, id: id ?? null}`、#1549)。空 opID は null で返す。
	var logID any
	if opID != "" {
		logID = opID
	}
	s.publish(ctx, game, "log", map[string]any{
		"pos":       pos,
		"color":     colorInt,
		"player":    myColor,
		"time":      time.Now().UnixMilli(),
		"operation": "put",
		"id":        logID,
	})
	if engine.Turn == nil {
		s.publish(ctx, game, "ended", map[string]any{
			"winnerId": game.WinnerID,
			"game":     s.packGame(game),
		})
	}
	// 連合対戦の場合は putstone Update を相手に配信 (#417 P1)。ゲーム終了
	// (engine.Turn == nil) でも相手側で同じ engine を回すため最後の手を送る。
	// fedCache 参照に session mapping が必要なので、必ず配信後に cleanup する
	// (#417 Devin review: 逆順だと mapping が既に消えていて deliver が skip
	// されていた)。
	posVal := pos
	s.deliverStateToOpponent(ctx, game, userID, APGameState{
		Type: "putstone",
		Pos:  &posVal,
	})
	if engine.Turn == nil {
		s.cleanupFedCache(ctx, game.ID)
	}
	return nil
}

// cleanupFedCache removes the federation session mapping for a terminated
// game。ゲーム終了 / キャンセル時にすべての経路 (PutStone 自然終了 /
// Surrender / CancelGame / CheckTimeout) から呼び出して Redis の mapping
// が FederationIDTTL で切れるまで残り続けるのを防ぐ。
func (s *Service) cleanupFedCache(ctx context.Context, gameID string) {
	if s.fedCache == nil {
		return
	}
	if sessionID, ok := s.fedCache.GetSessionByGame(ctx, gameID); ok {
		s.fedCache.Delete(ctx, sessionID, gameID)
	}
}

// Surrender marks the opposing user as the winner and ends the game.
func (s *Service) Surrender(ctx context.Context, gameID, userID string) error {
	// Elythia: 手と同じロックの中で終局させる (#3942)。どちらも行ごと書き戻すので、
	// 交差すると後から書いた方が投了か手を消す (投了は stream と連合には配られたのに、
	// DB では対局が続く)。断る投了はロックを取らずに返す
	if _, err := s.surrenderable(ctx, gameID, userID); err != nil {
		return err
	}
	defer s.lockGame(ctx, gameID)()
	game, err := s.surrenderable(ctx, gameID, userID)
	if err != nil {
		return err
	}
	winnerID := opponent(game, userID)
	now := time.Now()
	game.IsEnded = true
	game.EndedAt = &now
	game.WinnerID = &winnerID
	game.SurrenderedUserID = &userID
	if err := s.repo.Update(game); err != nil {
		return err
	}
	s.publish(ctx, game, "ended", map[string]any{
		"winnerId": winnerID,
		"reason":   "surrender",
		"game":     s.packGame(game),
	})
	// 連合対戦の場合は Leave を相手に配信 (#417 P1)。配信後に fedCache を
	// 片付ける (session mapping 参照が Leave 配信側に必要)。
	s.deliverLeaveToOpponent(ctx, game, userID)
	s.cleanupFedCache(ctx, gameID)
	return nil
}

// surrenderable reads the game and reports why userID cannot surrender it.
func (s *Service) surrenderable(ctx context.Context, gameID, userID string) (*model.ReversiGame, error) {
	game, err := s.Get(ctx, gameID)
	if err != nil {
		return nil, err
	}
	// PutStone 等と同じ順序でガードする。未スタートの対局に対する surrender は
	// 「勝ち逃げ」と区別が付かなくなるので、開始前は拒否する。
	// #2106 L17 (intentional divergence): vanilla/cherrypick の surrender は IsStarted を
	// ガードせず pending game も終局させられるが、mk-go は勝ち逃げ防止のため未開始を
	// NOT_STARTED で弾く意図的拡張。除去せず明文化する。
	if !game.IsStarted {
		return nil, ErrNotStarted
	}
	if game.IsEnded {
		return nil, ErrAlreadyEnded
	}
	if !isPlayer(game, userID) {
		return nil, ErrNotPlayer
	}
	return game, nil
}

// CheckTimeout is invoked when a client claims the opponent's turn timer has
// expired. If the matching Redis key is gone, the opponent wins by timeout.
func (s *Service) CheckTimeout(ctx context.Context, gameID string) error {
	// Elythia: 時間切れにするときだけロックを取り、読み直して確かめる (#3942)。手を打つ
	// 処理と行ごとの書き戻しが交差しないようにする。ほとんどの申告 (時間が残っている) は
	// ロックを取らずに返すので、誰でも呼べる申告でロックを占有されない
	if expired, err := s.turnExpired(ctx, gameID); err != nil || !expired {
		return err
	}
	defer s.lockGame(ctx, gameID)()
	return s.checkTimeout(ctx, gameID)
}

// turnExpired reports whether the game is in progress and its current turn
// timer is gone.
func (s *Service) turnExpired(ctx context.Context, gameID string) (bool, error) {
	game, err := s.Get(ctx, gameID)
	if err != nil {
		return false, err
	}
	if !game.IsStarted || game.IsEnded || !hasTurnTimeLimit(game) {
		return false, nil
	}
	var logs [][]int
	if len(game.Logs) > 0 {
		_ = json.Unmarshal(game.Logs, &logs)
	}
	exists, err := s.turnTimerExists(ctx, gameID, len(logs))
	if err != nil {
		return false, err
	}
	return !exists, nil
}

// hasTurnTimeLimit reports whether the turns of game have a time limit.
//
// Elythia: 0 秒 (API からだけ設定できる。frontend の選択肢には無い) は時間制限なしとして
// 扱い、時間切れにしない。setTurnTimer は 0 秒ではタイマーを置かないので、本家と同じく
// 「タイマーが無い = 時間切れ」と読むと、手を打った直後に時間切れを申告するだけで相手を
// 負けにできる (#3942 で REST の申告の入口ができ、打つ処理と続けて送れる)。
func hasTurnTimeLimit(game *model.ReversiGame) bool {
	return game.TimeLimitForEachTurn > 0
}

func (s *Service) checkTimeout(ctx context.Context, gameID string) error {
	game, err := s.Get(ctx, gameID)
	if err != nil {
		return err
	}
	if !game.IsStarted || game.IsEnded || !hasTurnTimeLimit(game) {
		return nil
	}
	var logs [][]int
	if len(game.Logs) > 0 {
		_ = json.Unmarshal(game.Logs, &logs)
	}
	exists, err := s.turnTimerExists(ctx, gameID, len(logs))
	if err != nil {
		return err
	}
	if exists {
		// タイマー未期限: タイムアウト主張は無効。
		return nil
	}
	// タイムアウト発生: 現在のターンプレイヤー (logs 末尾 + 1) を敗者にする。
	engine, err := EngineFromGame(game)
	if err != nil {
		return err
	}
	if engine.Turn == nil {
		return nil
	}
	loserID := playerIDForColor(game, *engine.Turn)
	if loserID == "" {
		return nil
	}
	winnerID := opponent(game, loserID)
	now := time.Now()
	game.IsEnded = true
	game.EndedAt = &now
	game.WinnerID = &winnerID
	game.TimeoutUserID = &loserID
	if err := s.repo.Update(game); err != nil {
		return err
	}
	s.publish(ctx, game, "ended", map[string]any{
		"winnerId": winnerID,
		"reason":   "timeout",
		"game":     s.packGame(game),
	})
	s.cleanupFedCache(ctx, gameID)
	return nil
}

// --- helpers ---

// publish pushes an event to the game's stream and tells the observer.
//
// Elythia: 観測者 (プラグインへの通知、#3942) にも同じ時機で知らせる。stream に
// 出すイベントと 1 対 1 にしておくと、プラグインが受け取るイベントの名前と時機を
// フロントエンドと同じにできる。
func (s *Service) publish(ctx context.Context, game *model.ReversiGame, eventType string, body any) {
	if s.publisher != nil {
		s.publisher.PublishGameEvent(game.ID, eventType, body)
	}
	if s.observer != nil {
		s.observer.ReversiGameEvent(ctx, game, eventType)
	}
}

func (s *Service) setTurnTimer(ctx context.Context, gameID string, turnIndex, seconds int) {
	if s.redis == nil || seconds <= 0 {
		return
	}
	key := turnTimerKey(gameID, turnIndex)
	// Elythia: 置けなかったら記録する (#3942)。タイマーが無いと、相手は時間切れをすぐに
	// 申告できる (CheckTimeout はキーが無ければ時間切れとみなす)
	if err := s.redis.Set(ctx, key, "1", time.Duration(seconds)*time.Second).Err(); err != nil {
		slog.Warn("reversi: set turn timer failed", "gameId", gameID, "turn", turnIndex, "err", err)
	}
}

// putStoneLockTTL bounds how long one move holds the game's lock (a crashed
// holder releases it by expiry). putStoneLockWait is how long a move waits for it.
const (
	putStoneLockTTL  = 10 * time.Second
	putStoneLockWait = 3 * time.Second
)

var releaseGameLock = redis.NewScript(`
if redis.call("get", KEYS[1]) == ARGV[1] then
    return redis.call("del", KEYS[1])
else
    return 0
end
`)

func gameLockKey(gameID string) string {
	return "reversi:game:putLock:" + gameID
}

// lockGame takes the game's lock for one move and returns the release.
//
// **取れなくても手は止めない。** Redis の障害と、待ちの上限を過ぎたとき (持っている
// 処理が止まったときなど) は、ロック無しで従来どおり進める。手が打てなくなる方が、
// まれに 1 手が失われるより害が大きい。
func (s *Service) lockGame(ctx context.Context, gameID string) func() {
	if s.redis == nil {
		return func() {}
	}
	key := gameLockKey(gameID)
	token := crand.Text()
	wait := s.lockWait
	if wait <= 0 {
		wait = putStoneLockWait
	}
	deadline := time.Now().Add(wait)
	for {
		ok, err := s.redis.SetNX(ctx, key, token, putStoneLockTTL).Result()
		if err != nil {
			slog.Warn("reversi: game lock failed; moving without it", "gameId", gameID, "err", err)
			return func() {}
		}
		if ok {
			return func() {
				_ = releaseGameLock.Run(context.WithoutCancel(ctx), s.redis, []string{key}, token).Err()
			}
		}
		if time.Now().After(deadline) {
			slog.Warn("reversi: game lock wait timed out; moving without it", "gameId", gameID)
			return func() {}
		}
		select {
		case <-ctx.Done():
			return func() {}
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (s *Service) turnTimerExists(ctx context.Context, gameID string, turnIndex int) (bool, error) {
	if s.redis == nil {
		return true, nil
	}
	key := turnTimerKey(gameID, turnIndex)
	n, err := s.redis.Exists(ctx, key).Result()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func turnTimerKey(gameID string, turnIndex int) string {
	return fmt.Sprintf("reversi:game:turnTimer:%s:%d", gameID, turnIndex)
}

func (s *Service) finalizeGame(_ context.Context, game *model.ReversiGame, engine *Game) error {
	now := time.Now()
	game.IsEnded = true
	game.EndedAt = &now
	crc := strconv.FormatUint(uint64(engine.CalcCRC32()), 10)
	game.CRC32 = &crc
	if winnerColor := engine.Winner(); winnerColor != nil {
		winnerID := playerIDForColor(game, *winnerColor)
		if winnerID != "" {
			game.WinnerID = &winnerID
		}
	}
	return s.repo.Update(game)
}

// isPlayer returns true when userID matches one of the game's two players.
func isPlayer(game *model.ReversiGame, userID string) bool {
	return game.User1ID == userID || game.User2ID == userID
}

// opponent returns the other player's id given userID.
func opponent(game *model.ReversiGame, userID string) string {
	if game.User1ID == userID {
		return game.User2ID
	}
	return game.User1ID
}

// playerColor computes a user's stone color from game.Black (1 | 2).
func playerColor(game *model.ReversiGame, userID string) (Color, error) {
	if game.Black == nil {
		return false, errors.New("game.Black not set")
	}
	user1IsBlack := *game.Black == 1
	switch userID {
	case game.User1ID:
		return colorFromBool(user1IsBlack), nil
	case game.User2ID:
		return colorFromBool(!user1IsBlack), nil
	}
	return false, ErrNotPlayer
}

// playerIDForColor is the inverse of playerColor — returns the user id that
// plays the given color.
func playerIDForColor(game *model.ReversiGame, color Color) string {
	if game.Black == nil {
		return ""
	}
	user1IsBlack := *game.Black == 1
	if color == Black {
		if user1IsBlack {
			return game.User1ID
		}
		return game.User2ID
	}
	if user1IsBlack {
		return game.User2ID
	}
	return game.User1ID
}

func colorFromBool(black bool) Color {
	if black {
		return Black
	}
	return White
}

// pickBlack returns 1 or 2 per the BW setting. For federated games
// (sessionID != ""), bw == "random" を session id の先頭コードポイントから
// 決定論的に導く (CherryPick startGame と一致させて両サイドで同じ bw を
// 得るため)。ローカル対戦では従来通り rand.Intn を使う。
func pickBlack(bw, sessionID string) int {
	switch bw {
	case "1":
		return 1
	case "2":
		return 2
	}
	// "random" など
	if sessionID != "" {
		// CherryPick: codePointAt(0) % 2 === 0 ? 1 : 2
		var cp rune
		for _, r := range sessionID {
			cp = r
			break
		}
		if cp%2 == 0 {
			return 1
		}
		return 2
	}
	//nolint:gosec // G404 — UX randomness, non-cryptographic is fine
	if rand.Intn(2) == 0 {
		return 1
	}
	return 2
}

// applySetting writes the typed raw JSON value into the matching game column.
func applySetting(game *model.ReversiGame, key string, raw json.RawMessage) error {
	switch key {
	case "map":
		var m []string
		if err := json.Unmarshal(raw, &m); err != nil {
			return ErrInvalidSetting
		}
		if !ValidMap(m) {
			return ErrInvalidSetting
		}
		game.Map = m
	case "bw":
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return ErrInvalidSetting
		}
		game.BW = fmt.Sprint(v)
	case "isLlotheo":
		var b bool
		if err := json.Unmarshal(raw, &b); err != nil {
			return ErrInvalidSetting
		}
		game.IsLlotheo = b
	case "canPutEverywhere":
		var b bool
		if err := json.Unmarshal(raw, &b); err != nil {
			return ErrInvalidSetting
		}
		game.CanPutEverywhere = b
	case "loopedBoard":
		var b bool
		if err := json.Unmarshal(raw, &b); err != nil {
			return ErrInvalidSetting
		}
		game.LoopedBoard = b
	case "timeLimitForEachTurn":
		var n int
		if err := json.Unmarshal(raw, &n); err != nil {
			return ErrInvalidSetting
		}
		if n < 0 {
			return ErrInvalidSetting
		}
		game.TimeLimitForEachTurn = n
	case "noIrregularRules":
		var b bool
		if err := json.Unmarshal(raw, &b); err != nil {
			return ErrInvalidSetting
		}
		game.NoIrregularRules = b
	default:
		return ErrInvalidSetting
	}
	return nil
}

// maxMapSide bounds the width and the height of a reversi map. upstream の
// 組み込みの盤面で最も大きいものより十分に大きい。
const maxMapSide = 64

// ValidMap reports whether m is a board the engine can play: at least one row,
// every row the same length, both sides within maxMapSide, and only the cell
// characters the map format uses ('-' empty, 'b' / 'w' stones, ' ' no cell).
//
// **行の長さが揃わない盤面は engine を panic させる。** 幅は先頭の行、盤面は
// 全行を連結した長さで作るので、座標の検査を通った位置が盤面の外を指す。対局者
// (自分の別アカウントでもよい) とリモートの対局者の `settings` から入るので、
// 受け取るときに確かめる。upstream (JS) は範囲外の読み出しが undefined になる
// だけで落ちないので、検査を持たない。
func ValidMap(m []string) bool {
	if len(m) == 0 || len(m) > maxMapSide {
		return false
	}
	width := len(m[0])
	if width == 0 || width > maxMapSide {
		return false
	}
	for _, row := range m {
		if len(row) != width {
			return false
		}
		for i := 0; i < len(row); i++ {
			switch row[i] {
			case '-', 'b', 'w', ' ':
			default:
				return false
			}
		}
	}
	return true
}

// ErrInvalidMap is returned when a stored game carries a map ValidMap refuses
// (saved before the check existed).
var ErrInvalidMap = errors.New("reversi: invalid map")

// EngineFromGame restores a reversi.Game engine from the persisted state by
// replaying the move log against the original map.
func EngineFromGame(game *model.ReversiGame) (*Game, error) {
	// 空の盤面は NewGame が既定の盤面にする (従来どおり)。
	if len(game.Map) > 0 && !ValidMap([]string(game.Map)) {
		return nil, ErrInvalidMap
	}
	opts := Options{
		IsLlotheo:        game.IsLlotheo,
		CanPutEverywhere: game.CanPutEverywhere,
		LoopedBoard:      game.LoopedBoard,
	}
	engine := NewGame([]string(game.Map), opts)
	if len(game.Logs) == 0 {
		return engine, nil
	}
	var logs [][]int
	if err := json.Unmarshal(game.Logs, &logs); err != nil {
		return nil, fmt.Errorf("decode logs: %w", err)
	}
	// Log shape: [timeDelta, player, operation(0=put), pos]。過去の
	// 2要素 [pos, color] 形式との互換も残す (旧データ移行中のフォールバック)。
	for _, entry := range logs {
		switch {
		case len(entry) >= 4 && entry[2] == 0: // put operation
			engine.PutStone(entry[3])
		case len(entry) == 2: // legacy [pos, color]
			engine.PutStone(entry[0])
		}
	}
	return engine, nil
}

// packGame is a minimal JSON projection used by event bodies. 詳細ペイロード
// は api ハンドラ側の packGame を使うため、ここでは stream 配信に必要な最小の
// フィールドのみ含める。
func (s *Service) packGame(game *model.ReversiGame) map[string]any {
	out := map[string]any{
		"id":                   game.ID,
		"user1Id":              game.User1ID,
		"user2Id":              game.User2ID,
		"user1Ready":           game.User1Ready,
		"user2Ready":           game.User2Ready,
		"black":                game.Black,
		"isStarted":            game.IsStarted,
		"isEnded":              game.IsEnded,
		"winnerId":             game.WinnerID,
		"surrenderedUserId":    game.SurrenderedUserID,
		"timeoutUserId":        game.TimeoutUserID,
		"timeLimitForEachTurn": game.TimeLimitForEachTurn,
		"logs":                 game.Logs,
		"map":                  game.Map,
		"bw":                   game.BW,
		"isLlotheo":            game.IsLlotheo,
		"canPutEverywhere":     game.CanPutEverywhere,
		"loopedBoard":          game.LoopedBoard,
		"noIrregularRules":     game.NoIrregularRules,
		"startedAt":            game.StartedAt,
		"endedAt":              game.EndedAt,
	}
	// user1 / user2 (UserLite 互換) はフロントエンドの GameBoard が対戦
	// 相手のアバター描画などで必要とする。preload 済みなら埋め、nil なら
	// キー省略。entity パッケージに依存せず最小限のフィールドだけ手で組み
	// 立てる (#417 のレビューでこの形にした)。
	if game.User1 != nil {
		out["user1"] = s.userLiteMap(game.User1)
	}
	if game.User2 != nil {
		out["user2"] = s.userLiteMap(game.User2)
	}
	// winner は upstream Misskey TS の ReversiGameEntityService.packDetail と
	// 同じく winnerId から派生させて UserLite として埋める。frontend
	// (game.board.vue) は `v-if="game.winner"` で勝敗表示を切り替えるため、
	// winnerId だけでは draw に倒れて #649 の症状になる。
	if game.WinnerID != nil {
		if game.User1 != nil && game.User1.ID == *game.WinnerID {
			out["winner"] = s.userLiteMap(game.User1)
		} else if game.User2 != nil && game.User2.ID == *game.WinnerID {
			out["winner"] = s.userLiteMap(game.User2)
		}
	}
	return out
}

// userLiteMap builds a UserLite-compatible map without importing the
// entity package (core layer must not depend on presentation layer).
// フィールドは (*entity.Packer).PackUserLite の必須部分のみ (optional な TS 互換
// フィールドは省略)。avatarUrl は SetAvatarURLFunc で渡された関数で決める。
func (s *Service) userLiteMap(u *model.User) map[string]any {
	var avatarURL string
	if s != nil && s.avatarURL != nil {
		avatarURL = s.avatarURL(u)
	} else {
		avatarURL = fallbackAvatarURL(u)
	}
	return map[string]any{
		"id":                u.ID,
		"name":              u.Name,
		"username":          u.Username,
		"host":              u.Host,
		"avatarUrl":         &avatarURL,
		"avatarBlurhash":    u.AvatarBlurhash,
		"avatarDecorations": u.AvatarDecorations,
		"isBot":             u.IsBot,
		"isCat":             u.IsCat,
		"emojis":            map[string]string{},
		"onlineStatus":      "unknown",
		"badgeRoles":        []any{},
	}
}

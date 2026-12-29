// Package chat provides a thin service layer over ChatRepository that
// dispatches real-time delivery events to the matching WebSocket channel.
//
// Phase 9.8 — メッセージ送信 / 削除 / 編集 / 既読マークの各 API はこの service
// を経由することで、(a) DB への永続化と (b) Redis pubsub 経由の WebSocket
// 配信を同時に行う。本家 Misskey の ChatService.createMessageToUser /
// createMessageToRoom / deleteMessage の挙動を移植している。
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/activitypub/mfm"
	corelocalfederation "github.com/elythia-network/elythia/internal/core/localfederation"
	"github.com/elythia-network/elythia/internal/core/userpack"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/colfit"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/misc/idnhost"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"

	"github.com/forPelevin/gomoji"
)

// AP 由来の値を書く chat 列の上限 (migration/000022_chat.up.sql)。溢れると
// INSERT ごと落ちて、その配送が retry を使い切って dead になる (#2726)。
//
// 判断は docs/divergence/security.md の「リモート由来の文字列を列に入れるときの規則」
// どおり: 本文 (name / description / text) は切る、身元 (id / uri) は
// document ごと拒否する。
const (
	chatRoomNameMaxRunes        = 256
	chatRoomDescriptionMaxRunes = 2048
	chatMessageTextMaxRunes     = 4096
	chatMessageURIMaxRunes      = 512
	// chatRoomURIMaxRunes is `chat_room.uri` (migration/000090_chat_room_host.up.sql).
	//
	// **room の身元は URI であって room id ではない (#2994)。** id は行を作るときに
	// こちらで採番するので相手の値は入らない。収まらない URI は room として
	// 認識しない (身元は切れない)。
	chatRoomURIMaxRunes = 512
	// chatRoomHostMaxRunes is `chat_room.host`.
	chatRoomHostMaxRunes = 128
)

// Errors returned by Service.
var (
	// ErrNotFound is returned when a referenced message or room does not exist.
	ErrNotFound = errors.New("chat resource not found")
	// ErrForbidden is returned when the acting user cannot modify the target
	// resource (e.g. deleting someone else's message, posting to a room they
	// are not a member of).
	ErrForbidden = errors.New("chat action forbidden")
	// ErrInvalidTarget is returned when neither toUserId nor toRoomId is
	// provided to CreateMessage helpers.
	ErrInvalidTarget = errors.New("chat target is required")
	// ErrRoomOwnerMismatch is returned by EnsureRoomViaAP when a room with the
	// requested ID already exists locally but is owned by a different user. It
	// signals a permanent (non-retryable) condition: the federated room ID
	// collides with an unrelated local room, so the inbound activity can never
	// be applied. Callers should not retry.
	ErrRoomOwnerMismatch = errors.New("chat room federation: room owner mismatch")
	// ErrChatBlocked is returned by CreateMessageToUser when the recipient has
	// blocked the sender. Mirrors upstream ChatService's 'blocked' error
	// (YOU_HAVE_BEEN_BLOCKED).
	ErrChatBlocked = errors.New("you have been blocked by the recipient")
	// ErrMessageAccess is returned by React and Unreact when the target message
	// does not exist, is the actor's own message, is a 1-on-1 message not
	// addressed to the actor, or belongs to a room the actor is not a member of.
	// Mirrors upstream ChatMessageAccessError (2026.10.0), which the API maps to
	// NO_SUCH_MESSAGE so that these cases are indistinguishable to the caller.
	ErrMessageAccess = errors.New("chat message not accessible")
	// ErrTooManyReactions is returned by React when the message already has the
	// maximum number of reactions (upstream MAX_REACTIONS_PER_MESSAGE).
	ErrTooManyReactions = errors.New("too many reactions")
	// ErrNoSuchEmoji is returned by React when a custom emoji reaction references
	// a local emoji that does not exist (upstream 'no such emoji').
	ErrNoSuchEmoji = errors.New("no such emoji")
	// ErrInvalidReaction is returned by React when the reaction is neither a
	// `:name:` custom emoji nor a unicode emoji (upstream throws 'invalid emoji').
	ErrInvalidReaction = errors.New("invalid reaction")
	// ErrRoomFull is returned by CreateInvitationViaAP when the room's members
	// plus its pending invitations already fill maxRoomMembers, and by
	// AddMemberViaAP when the members alone do. Mirrors upstream
	// createRoomInvitation's 'room is full' (upstream counts memberships only).
	// Permanent: callers must not retry.
	ErrRoomFull = errors.New("chat room is full")
	// ErrRemoteInviteLimit is returned by EnsureRoomViaAP and
	// CreateInvitationViaAP when the remote inviter has already brought in
	// remoteRoomsPerDay rooms or remoteInvitationsPerDay invitations in the
	// last remoteInviteWindow. Permanent: callers drop the activity and must
	// not retry.
	ErrRemoteInviteLimit = errors.New("chat room federation: too many invitations from the inviter")
	// ErrFederationDisabled is returned before persisting an outbound chat
	// interaction when its remote peer would require federation.
	ErrFederationDisabled = corelocalfederation.ErrFederationDisabled
)

// maxReactionsPerMessage caps the reactions on a single chat message
// (upstream MAX_REACTIONS_PER_MESSAGE = 100).
const maxReactionsPerMessage = 100

// maxRoomMembers mirrors upstream ChatService.MAX_ROOM_MEMBERS (= 50).
//
// owner は membership 行を持たないので、数えるのは owner を除いたメンバー数
// (upstream countBy({roomId}) と同じ)。api 層 (`internal/api/chat/handler.go`)
// が同じ値を自前で持っており、片側だけ動かすと AP 経路とローカル API で定員が
// 食い違う。`TestMaxRoomMembersMatchesAPILayer` が両者の一致を固定する。
const maxRoomMembers = 50

// remoteRoomsPerDay and remoteInvitationsPerDay bound the room copies and
// invitations one remote inviter (the room owner) can bring in within
// remoteInviteWindow, like the local API's limits on chat/rooms/create and
// chat/rooms/invitations/create (internal/server/middleware/ratelimit_defs.go).
//
// Elythia: リモートの招待は署名が通れば誰でも送れて、1 通ごとに room の写し・
// 招待・通知が 1 つずつ増える。ローカルの API と同じく招待した人ごとに数える。
// ホストごとに数えると、同じホストの 1 人が他の人の正当な招待まで止められる。
// 招待された人ごとに数えると、送りつける側が上限を使い切って、その人への正当な
// 招待を止められる。actor を作り替えれば外れるので、悪意のあるサーバーからの
// 量そのものは抑えられない (docs/divergence/security.md)。数えてから作るまでは
// アトミックでなく、並行の受信ワーカーの数だけ上限を少し超えうる。上限は
// おおよその目安で足りるので、ロックは取らない。
const (
	remoteRoomsPerDay       = 10
	remoteInvitationsPerDay = 50
	remoteInviteWindow      = 24 * time.Hour
)

// remoteInviteCutoff returns the smallest id the last remoteInviteWindow can
// hold. id は採番の時刻で並ぶ (どの方式でも時刻が先頭) ので、`id > cutoff` で
// 窓の中の行を数えられる。
func (s *Service) remoteInviteCutoff() string {
	return s.idGen.Generate(time.Now().Add(-remoteInviteWindow))
}

// chatCustomEmojiPattern matches a local custom-emoji reaction (`:name:` or the
// canonical `:name@.:` form). upstream isCustomEmojiRegexp は local emoji だけを
// 対象とするため host 付き (`:name@host:`) は unicode として扱う。
var chatCustomEmojiPattern = regexp.MustCompile(`^:([\w+\-]+)(?:@\.)?:$`)

// StreamingPublisher is the Redis pub/sub dispatch interface the service uses
// to broadcast chat events. Implementations live in internal/stream so the
// concrete pub/sub bus can be injected without creating a cycle.
//
// 本家 Misskey の GlobalEventService.publishChatUserStream /
// publishChatRoomStream に対応する。
type StreamingPublisher interface {
	PublishUserMessage(ctx context.Context, fromUserID, toUserID, eventType string, body any)
	PublishRoomMessage(ctx context.Context, roomID, eventType string, body any)
}

// APDeliverer delivers a pre-rendered activity body to a single remote user's
// inbox. Implemented by federation.DeliverService.DeliverToUser.
type APDeliverer interface {
	DeliverToUser(signerUserID string, recipient *model.User, body []byte) error
}

// MainStreamPublisher emits real-time events to a single target user's `main`
// WebSocket channel. Used here to deliver `newChatMessage` events to message
// recipients so the frontend can surface unread-chat indicators immediately.
// 循環依存を避けるため interface で受け取る (実装は internal/stream)。
type MainStreamPublisher interface {
	PublishMainEvent(userID, eventType string, body any)
}

// Event types mirrored by the WebSocket channel. 本家と同名。
const (
	EventMessage = "message"
	EventDeleted = "deleted"
	EventEdited  = "edited"
	EventRead    = "read"
	EventReact   = "react"
	EventUnreact = "unreact"
)

// ModeratorChecker reports whether a given user has moderator privileges.
// パッケージ間の循環依存を避けるため interface で受け取る (実装は core/role.Service)。
type ModeratorChecker interface {
	IsModerator(userID string) bool
}

// Service implements chat message CRUD + streaming fan-out.
type Service struct {
	repo                repository.ChatRepository
	idGen               id.Generator
	publisher           StreamingPublisher
	userRepo            repository.UserRepository
	followingRepo       repository.FollowingRepository
	renderer            *activitypub.Renderer
	urls                *activitypub.URLBuilder
	deliverer           APDeliverer
	mainStreamPublisher MainStreamPublisher
	chatPusher          ChatPusher
	// lites は stream / push の fromUser・toUser (UserLite) の instance と絵文字を
	// payload ごとに 1 回で埋める (#3438)。未配線なら埋めない。
	lites userpack.LiteFiller
	// moderatorChecker: chat/rooms/show 等の権限 gate で「moderator は閲覧可」
	// を判定するために使う (upstream 2026.5.4 互換)。nil 安全。
	moderatorChecker ModeratorChecker
	// roomAccessRepo は CanViewRoomTimeline だけが読む repository。nil なら repo。
	roomAccessRepo repository.ChatRepository
	// blockingRepo: 1-on-1 DM 送信時に recipient が sender を block して
	// いないか判定する (upstream ChatService の YOU_HAVE_BEEN_BLOCKED gate)。
	// nil なら block check は skip。
	blockingRepo repository.BlockingRepository
	// invitationNotifier: AP 経由で受け取った招待を local invitee へ通知する
	// (#1559)。未配線なら通知しない。
	invitationNotifier ChatInvitationNotifier
	// emojiRepo: React で custom emoji (`:name:`) reaction の存在検証に使う
	// (#1541)。nil の場合は custom emoji を検証せず `:name:` をそのまま採用する
	// (legacy/test path)。
	emojiRepo repository.EmojiRepository
	// approvalRepo: 1-on-1 DM の chatApproval bypass に使う (#1748)。相手が過去に
	// 自分へ送ってきている (otherApprovedMe) なら chatScope チェックを skip し、
	// 送信後に自分→相手の approval を挿入する。nil なら従来どおり scope のみで判定。
	approvalRepo repository.ChatApprovalRepository
	// messageObserver は 1:1 のメッセージを保存した後に呼ぶ (#3469)。
	// プラグインが管理するアカウント宛のメッセージを、そのプラグインへ届ける
	// のに使う。未配線なら呼ばない。
	messageObserver MessageObserver
	// policies はロールで決まるチャットの可否 (chatAvailability) を引く。連合で届いた
	// 1:1 のメッセージの受信者に使う。API から送る経路は handler が同じ値を見る。
	// 未配線なら確かめない。
	policies PolicyResolver
	// entityPacker は利用者を包むときの依存 (role 由来の値、メディアのプロキシ等) を
	// 持つ (#3794)。組み立てで渡す。
	entityPacker *entity.Packer
}

// PolicyResolver resolves a user's role policies and reports a failure instead
// of falling back to the base policies. Satisfied by *core/role.Service.
type PolicyResolver interface {
	GetUserPoliciesCheckedForKeys(userID string, keys ...string) (map[string]any, error)
}

// SetPolicyResolver wires the role policies that decide whether a local
// recipient may receive chats over ActivityPub.
func (s *Service) SetPolicyResolver(p PolicyResolver) { s.policies = p }

// MessageObserver is told about each direct (1:1) chat message after it has
// been stored (#3469).
//
// **保存できたものだけ。** chatScope・ブロックで拒否したメッセージと、AP の
// 再送で既存のものを返したときは呼ばない。メッセージの作成を止めないよう、
// 実装は重い処理をせず (queue に積むなど) すぐ戻ること。
//
// recipient は送信の検査のために既に引いてあれば渡す (無ければ nil)。observer が
// 宛先を引き直さずに済むようにするため。
type MessageObserver interface {
	DirectMessageCreated(ctx context.Context, msg *model.ChatMessage, recipient *model.User)
}

// SetMessageObserver attaches the observer told about new direct messages.
// nil disables it.
func (s *Service) SetMessageObserver(o MessageObserver) {
	s.messageObserver = o
}

// notifyMessageObserver hands a stored direct message to the observer.
func (s *Service) notifyMessageObserver(ctx context.Context, msg *model.ChatMessage, recipient *model.User) {
	if s.messageObserver != nil {
		s.messageObserver.DirectMessageCreated(ctx, msg, recipient)
	}
}

// ChatInvitationNotifier records a 'chatRoomInvitationReceived' notification on
// the invitee's stream (#1559)。実装は core/notification.Hook。
type ChatInvitationNotifier interface {
	OnChatRoomInvitationReceived(inviteeID, inviterID, invitationID string)
}

// SetInvitationNotifier wires the notifier used by CreateInvitationViaAP to
// notify local invitees of inbound (federated) chat room invitations (#1559)。
func (s *Service) SetInvitationNotifier(n ChatInvitationNotifier) {
	s.invitationNotifier = n
}

// SetEmojiRepo wires the emoji repository so React can validate custom-emoji
// reactions against the local emoji table (#1541). nil disables the check.
func (s *Service) SetEmojiRepo(r repository.EmojiRepository) {
	s.emojiRepo = r
}

// SetApprovalRepo wires the chat-approval repository so CreateMessageToUser can
// apply the upstream chatApproval bypass: skip the chatScope check when the
// recipient previously messaged the sender, and record an approval after a
// successful send (#1748). nil disables the bypass (scope-only behaviour).
func (s *Service) SetApprovalRepo(r repository.ChatApprovalRepository) {
	s.approvalRepo = r
}

// NewService constructs a chat Service.
//
// entityPacker is the Packer this Service packs entities with (#3794). lites
// is the batch resolver of instance / emojis for the UserLite values
// (fromUser / toUser) of stream and push payloads (#3438). blockingRepo lets
// CreateMessageToUser reject DMs to a recipient who has blocked the sender;
// nil disables the block check.
//
// どれも無いと黙って劣化する (メディアの URL が生のまま / リモートの利用者に
// instance と絵文字が載らない / 自分をブロックしている相手へ DM を送れる) ので、
// 構築子の必須の引数で受ける (#3823)。
func NewService(repo repository.ChatRepository, idGen id.Generator, entityPacker *entity.Packer, lites userpack.LiteFiller, blockingRepo repository.BlockingRepository) *Service {
	return &Service{repo: repo, idGen: idGen, entityPacker: entityPacker, lites: lites, blockingRepo: blockingRepo}
}

// SetStreamingPublisher wires a StreamingPublisher so state-changing methods
// can dispatch to the WebSocket channel. nil 渡しで配信は無効になる (既存の
// DB 処理は変わらない)。
func (s *Service) SetStreamingPublisher(p StreamingPublisher) {
	s.publisher = p
}

// ChatPusher delivers the Web Push half of a `newChatMessage` event.
//
// upstream ChatService.ts は main stream への publish と Web Push を**必ず同じ
// 場所で対にして**送る (1:1 チャットと room の 2 箇所)。mk-go は publish 側しか
// 持っておらず、`PushNewChatMessage` は実装も SW の受け口も揃っているのに
// **呼ぶ側が存在しなかった** (#2840)。エラーもログも出ないので、ブラウザを
// 閉じている利用者に通知が届かないだけだった。
type ChatPusher interface {
	PushNewChatMessage(userID string, body map[string]any)
}

// SetChatPusher attaches the Web Push sender used alongside `newChatMessage`.
func (s *Service) SetChatPusher(p ChatPusher) {
	s.chatPusher = p
}

// SetUserRepo attaches the user repository used to resolve the sender for the
// Web Push body.
//
// **SetAPDelivery とは別に持つ。** push は AP 配送とは無関係なので、AP が
// 未配線の構成でも sender を引けるようにする。
func (s *Service) SetUserRepo(r repository.UserRepository) {
	s.userRepo = r
}

// pushNewChatMessage sends the Web Push half. **main stream の publish と必ず
// 対で呼ぶこと** — 片方だけになると、タブを開いている利用者にしか届かない。
//
// **body は publish と同じでは足りない。** SW の newChatMessage ハンドラ
// (packages/sw/src/scripts/create-notification.ts) は `fromUser.name` /
// `fromUser.avatarUrl` を無条件で読み、room なら `toRoom.name` も読む。
// packed (packMessageDetailedStream) は sender / room を引けなかったときに
// fromUser / toRoom を落とすので、ここでも補う。欠けたまま渡すと SW が
// TypeError を投げ、**通知が 1 件も出ない** — publish 側は body を読まない
// (main-boot.ts は引数を捨てる) ので気付けない。
func (s *Service) pushNewChatMessage(userID string, packed map[string]any, sender *model.User, room *model.ChatRoom) {
	if s.chatPusher == nil {
		return
	}
	// **sender を引けなければ送らない。** fromUser の無い body を送ると SW が
	// TypeError で落ち、通知が出ないうえに push の枠だけ消費する。無通知に
	// 倒すほうが安全。
	if sender == nil {
		slog.Warn("chat: skipping newChatMessage push (sender unresolved)", "userId", userID)
		return
	}
	s.chatPusher.PushNewChatMessage(userID, s.packMessagePush(packed, sender, room))
}

// packMessagePush builds the Web Push body of `newChatMessage` from the main
// stream payload: the message fields as is, fromUser narrowed to what the
// service worker reads, toRoom narrowed to {id, name}, and no toUser or file.
//
// **main stream の payload をそのまま送らない。** Web Push は本文が実質 3800 B
// まで (webpush.maxPushBodyBytes) で、超えると送られずに消える。packMessageDetailed
// の形 (UserLite 3 人分 + room の description) をそのまま載せると、本文 1000 文字の
// room や description の長い room で上限を超える (#3438 のレビューで実測)。SW
// (packages/sw の create-notification.ts / operations.ts) が読むのは fromUser の
// name / username / avatarUrl、toRoom の name、text、fromUserId / toUserId /
// toRoomId だけなので、それ以外を落とす。添付の file (DriveFile。URL と blurhash で
// 1KB 前後になる) も SW は読まないので落とし、fileId だけを残す (#4538)。本家は packMessageDetailed をそのまま
// 送る (docs/divergence/security.md の「`newChatMessage` の Web Push」の行)。本文が長すぎる分は webpush の fitChatPayload が
// 切り詰める。
func (s *Service) packMessagePush(packed map[string]any, sender *model.User, room *model.ChatRoom) map[string]any {
	out := make(map[string]any, len(packed))
	for k, v := range packed {
		switch k {
		case "fromUser", "toUser", "toRoom", "file":
			continue
		}
		out[k] = v
	}
	out["fromUser"] = map[string]any{
		"id":        sender.ID,
		"username":  sender.Username,
		"host":      sender.Host,
		"name":      sender.Name,
		"avatarUrl": s.entityPacker.IdenticonURL(sender),
	}
	// **text キーを必ず持たせる。** packMessage は msg.Text が nil だとキーごと
	// 落とすが、SW は `${name}: ${body.text}` を無条件に組むので添付のみの
	// メッセージが「alice: undefined」になる。upstream は null を送る。
	if _, ok := out["text"]; !ok {
		out["text"] = nil
	}
	if room != nil {
		// **toRoom が無いと DM 分岐に落ちる。** tag が chat:room:<id> ではなく
		// chat:user:<senderId> になり、別 room の通知が同じ tag で潰れる。
		out["toRoom"] = map[string]any{"id": room.ID, "name": room.Name}
	}
	return out
}

// SetMainStreamPublisher attaches a publisher used to emit `newChatMessage`
// on the recipient(s)' main channel. Optional — nil disables main-stream emit
// but chat-stream `message` events remain unaffected.
func (s *Service) SetMainStreamPublisher(p MainStreamPublisher) {
	s.mainStreamPublisher = p
}

// SetAPDelivery wires the AP federation layer for chat message delivery to
// remote users. All parameters are required; pass nil to disable federation.
func (s *Service) SetAPDelivery(userRepo repository.UserRepository, renderer *activitypub.Renderer, urls *activitypub.URLBuilder, deliverer APDeliverer) {
	s.userRepo = userRepo
	s.renderer = renderer
	s.urls = urls
	s.deliverer = deliverer
}

// SetModeratorChecker wires a ModeratorChecker so chat/rooms/show 等の権限
// gate で moderator role を持つ user が閲覧できることを判定できる。
// nil なら moderator bypass は無効化 (= owner / member / 招待のみ true)。
func (s *Service) SetModeratorChecker(m ModeratorChecker) {
	s.moderatorChecker = m
}

// SetRoomAccessRepo wires the repository CanViewRoomTimeline reads. It should
// read the primary (repository.OnPrimary). Without it the service's own
// repository is used.
//
// レプリカから読むと、入った直後のメンバーの購読を断ってしまう。クライアントは断られた
// ことを知らないので、開き直すまでメッセージが届かない (#4648)。
func (s *Service) SetRoomAccessRepo(r repository.ChatRepository) {
	s.roomAccessRepo = r
}

// HasPermissionToViewRoomInfo は room のメタ情報を閲覧できる権限を持つか判定する
// (upstream Misskey TS 2026.5.4 `ChatService.hasPermissionToViewRoomInfo` 互換)。
// 返り値 true の条件:
//   - room の owner である
//   - room の member である
//   - room への招待を受け取っている (chat_room_invitation 行が存在する)
//   - 自身が moderator (ModeratorChecker 設定時のみ)
//
// 旧 mk-go の chat/rooms/show は権限 check 無しで誰でも room メタ情報を取得できる
// drop-in regression 状態だったため、本 helper を新設して /api/chat/rooms/show
// 等で gate する (#1164 Phase C)。
func (s *Service) HasPermissionToViewRoomInfo(meID string, room *model.ChatRoom) (bool, error) {
	if room == nil {
		return false, nil
	}
	if room.OwnerID == meID {
		return true, nil
	}
	// **DB 障害を「メンバーでない」「招待が無い」に丸めない** (#2792)。
	if _, err := s.repo.FindMembership(meID, room.ID); err == nil {
		return true, nil
	} else if !repository.IsNotFound(err) {
		return false, err
	}
	if _, err := s.repo.FindInvitation(meID, room.ID); err == nil {
		return true, nil
	} else if !repository.IsNotFound(err) {
		return false, err
	}
	if s.moderatorChecker != nil && s.moderatorChecker.IsModerator(meID) {
		return true, nil
	}
	return false, nil
}

// SetFollowingRepo wires the following repository so chatScope=followers /
// following / mutual checks can be enforced (#692). 未配線のままで granular
// scope を持つ recipient へ送信しようとすると `canChat` が fail-closed で
// reject する (旧実装の silent allow は意図しない open relay を作るため
// PR #708 review で改めた)。production では必ず配線する。
func (s *Service) SetFollowingRepo(repo repository.FollowingRepository) {
	s.followingRepo = repo
}

// ErrChatScopeViolation is returned when a chat message is rejected because
// the recipient's chatScope does not allow the sender. CherryPick の
// `Error('recipient is cannot chat (...)')` 相当 (#692)。
var ErrChatScopeViolation = errors.New("chat scope violation")

// ErrRecipientChatUnavailable is returned when a chat message arrives over
// ActivityPub for a local user whose role does not allow receiving chats.
var ErrRecipientChatUnavailable = errors.New("recipient cannot use chat")

// ErrChatScopeUnconfigured is returned when canChat() needs to consult the
// following graph (chatScope = followers / following / mutual) but no
// FollowingRepository was wired. Treated as fail-closed (= reject) instead
// of silently degrading to everyone, which would be an open relay (#708 review)。
var ErrChatScopeUnconfigured = errors.New("chat scope check unconfigured: followingRepo missing")

// canChat reports whether `sender` is allowed to send a 1-on-1 chat to
// `recipient` based on recipient.chatScope. Returns nil when allowed.
//
// scope semantics (CherryPick / Misskey TS と一致):
//   - "everyone": 誰からでも受信
//   - "followers": 受信者を follow している人だけ (sender が recipient の follower)
//   - "following": 受信者が follow している人だけ (recipient が sender を follow)
//   - "mutual": 双方向
//   - "none": 完全拒否
//
// remote recipient の場合は、AP に expose されるのは `_misskey_canChat`
// (boolean) だけなので chatScope は "everyone" / "none" の二値しか取り得ない
// (resolver で翻訳済み, #692)。granular な判定は受信側 instance に委ねる。
//
// followingRepo 未配線で granular scope を判定しないといけない局面では
// `ErrChatScopeUnconfigured` を返して fail-closed する (#708 review #2)。
// silent に everyone 降格すると production の wiring 忘れが open relay に
// なり、chatScope 設定が黙って無効化される。
func (s *Service) canChat(sender, recipient *model.User) error {
	if recipient == nil || sender == nil {
		return nil
	}
	if recipient.ChatScope == "none" {
		return ErrChatScopeViolation
	}
	if !recipient.IsLocal() {
		// 連合先のスコープは "everyone" / "none" の二値。connection grain の
		// followers/following/mutual は remote 側で評価されるので mk-go では
		// 'none' だけ事前 reject すれば十分。
		return nil
	}
	switch recipient.ChatScope {
	case "", "everyone":
		return nil
	}
	// granular scope (followers / following / mutual) は follow graph 必須。
	// 未配線なら fail-closed する。
	if s.followingRepo == nil {
		return ErrChatScopeUnconfigured
	}
	switch recipient.ChatScope {
	case "followers":
		ok, err := s.followingRepo.Exists(sender.ID, recipient.ID)
		if err == nil && ok {
			return nil
		}
		return ErrChatScopeViolation
	case "following":
		ok, err := s.followingRepo.Exists(recipient.ID, sender.ID)
		if err == nil && ok {
			return nil
		}
		return ErrChatScopeViolation
	case "mutual":
		ok1, e1 := s.followingRepo.Exists(sender.ID, recipient.ID)
		ok2, e2 := s.followingRepo.Exists(recipient.ID, sender.ID)
		if e1 == nil && e2 == nil && ok1 && ok2 {
			return nil
		}
		return ErrChatScopeViolation
	}
	return nil
}

// recordChatApproval records a (fromUserID -> toUserID) chat approval after a
// successful 1-on-1 send so the recipient can later reply regardless of the
// sender's chatScope (upstream ChatService.createMessageToUser の送信後 approval
// 挿入)。冪等: 既に存在すれば挿入しない。best-effort で error はログのみ (#1748)。
func (s *Service) recordChatApproval(fromUserID, toUserID string) {
	if s.approvalRepo == nil {
		return
	}
	// iApprovedOther: 自分が既に相手を許可済みなら重複挿入しない。
	if ok, err := s.approvalRepo.Exists(fromUserID, toUserID); err != nil || ok {
		return
	}
	if err := s.approvalRepo.Create(&model.ChatApproval{
		ID:      s.idGen.Generate(time.Now()),
		UserID:  fromUserID,
		OtherID: toUserID,
	}); err != nil {
		slog.Warn("chat: failed to record chat approval", "from", fromUserID, "to", toUserID, "err", err)
	}
}

// --- Message lifecycle ---

// CreateMessageToUser persists a direct-message row and fires the
// `message` event on both conversation directions so that either user's
// connected WebSocket subscribers see the message immediately.
//
// chatScope を強制する (#692)。recipient が local なら granular な
// followers/following/mutual まで判定し、remote なら `_misskey_canChat`
// 由来の "none" だけ事前 reject する (canChat() が分岐)。
func (s *Service) CreateMessageToUser(ctx context.Context, fromUserID, toUserID, text, fileID string) (*model.ChatMessage, error) {
	if fromUserID == "" || toUserID == "" {
		return nil, ErrInvalidTarget
	}
	// upstream は scope チェックの前に chatApprovals を見て、相手 (toUser) が過去に
	// 自分 (fromUser) へ送ってきている (otherApprovedMe) 場合は chatScope を bypass
	// する (#1748)。approvalRepo 未配線なら従来どおり scope のみで判定する。
	otherApprovedMe := false
	if s.approvalRepo != nil {
		if ok, err := s.approvalRepo.Exists(toUserID, fromUserID); err == nil {
			otherApprovedMe = ok
		}
	}
	// recipient は observer (#3469) にも渡す。引けていなければ nil。
	var recipient, sender *model.User
	if s.userRepo != nil {
		users, lookupErr := s.userRepo.FindManyByIDs([]string{fromUserID, toUserID})
		if lookupErr != nil {
			return nil, fmt.Errorf("chat participants lookup: %w", lookupErr)
		}
		for _, user := range users {
			switch user.ID {
			case fromUserID:
				sender = user
			case toUserID:
				recipient = user
			}
		}
		if recipient != nil && !recipient.IsLocal() {
			if err := ensureFederationAvailable(sender); err != nil {
				return nil, err
			}
		}
		if s.deliverer != nil && s.renderer != nil && s.urls != nil && (sender == nil || recipient == nil) {
			return nil, errors.New("chat federation: participants are unavailable")
		}
		if !otherApprovedMe && sender != nil && recipient != nil {
			if err := s.canChat(sender, recipient); err != nil {
				return nil, err
			}
		}
	}
	// recipient が sender を block している場合は DM を拒否する (upstream
	// ChatService.createMessageToUser の checkBlocked(toUser, fromUser) 相当)。
	// DB error は fail-closed で扱う (canChat の granular check と同方針)。
	if s.blockingRepo != nil {
		blocked, err := s.blockingRepo.Exists(toUserID, fromUserID)
		if err != nil {
			return nil, fmt.Errorf("chat block check: %w", err)
		}
		if blocked {
			return nil, ErrChatBlocked
		}
	}
	msg := &model.ChatMessage{
		ID:         s.idGen.Generate(time.Now()),
		FromUserID: fromUserID,
		ToUserID:   &toUserID,
	}
	// upstream は text.trim() を保存する (ChatService.createMessageToUser)。
	text = strings.TrimSpace(text)
	if text != "" {
		msg.Text = &text
	}
	if fileID != "" {
		msg.FileID = &fileID
	}
	if err := s.repo.CreateMessage(msg); err != nil {
		return nil, fmt.Errorf("create user message: %w", err)
	}
	s.attachMessageFile(msg)
	// upstream は送信後、自分が相手をまだ許可していなければ (iApprovedOther でなければ)
	// 自分→相手の approval を挿入する (= 以降、相手は自分へ scope に依らず返信できる)。
	// best-effort: 失敗してもメッセージ送信は成功扱い (#1748)。
	s.recordChatApproval(fromUserID, toUserID)
	if s.publisher != nil {
		s.publisher.PublishUserMessage(ctx, fromUserID, toUserID, EventMessage, s.packMessageStream(msg))
	}
	// Misskey 本家の ChatService.createMessageToUser は、3 秒後に未読判定して
	// newChatMessage を publishMainStream する。本実装では未読判定を省略し、
	// 作成と同時に recipient (toUserID) の main に emit する (sender には
	// 送らない: TS と同じ fan-out 方針)。
	if s.mainStreamPublisher != nil {
		// 本家は newChatMessage を packMessageDetailed で組む (fromUser / toUser が
		// UserLite)。前段の参加者照合で取得した値を使い、再検索しない (#3438)。
		packed := s.packMessageDetailedStream(msg, sender, recipient, nil)
		s.mainStreamPublisher.PublishMainEvent(toUserID, "newChatMessage", packed)
		s.pushNewChatMessage(toUserID, packed, sender, nil)
	}
	// リモートユーザー宛ならAP配送 (best-effort)
	s.tryDeliverToRemoteUser(msg, fromUserID, toUserID)
	s.notifyMessageObserver(ctx, msg, recipient)
	return msg, nil
}

// tryDeliverToRemoteUser attempts AP delivery for a 1-on-1 chat message when
// the recipient is a remote user. Errors are logged and swallowed (DB commit
// is already done).
func (s *Service) tryDeliverToRemoteUser(msg *model.ChatMessage, fromUserID, toUserID string) {
	if s.deliverer == nil || s.userRepo == nil || s.renderer == nil || s.urls == nil {
		return
	}
	recipient, err := s.userRepo.FindByID(toUserID)
	if err != nil || recipient.IsLocal() {
		return
	}
	sender, err := s.userRepo.FindByID(fromUserID)
	if err != nil || !sender.IsLocal() {
		return
	}
	senderURI := s.urls.UserURI(sender.ID)
	recipientURI := ""
	if recipient.URI != nil {
		recipientURI = *recipient.URI
	}
	if recipientURI == "" {
		return
	}
	_ = s.repo.UpdateDeliveryStatus(msg.ID, true, false)
	// CherryPick 互換 wire format: Create + Note(_misskey_talk:true) (#692)。
	// published は ChatMessage.ID (ULID/aidx) のタイムスタンプから導出する。
	published := time.Now().UTC().Format(time.RFC3339)
	if t, err := s.idGen.ParseTime(msg.ID); err == nil {
		published = t.UTC().Format(time.RFC3339)
	}
	cm, err := s.renderer.RenderChatMessage(msg, senderURI, recipientURI, published)
	if err != nil {
		_ = s.repo.UpdateDeliveryStatus(msg.ID, false, true)
		slog.Warn("chat: failed to render ChatMessage activity", "msgID", msg.ID, "err", err)
		return
	}
	body, err := json.Marshal(cm)
	if err != nil {
		_ = s.repo.UpdateDeliveryStatus(msg.ID, false, true)
		slog.Warn("chat: failed to marshal ChatMessage activity", "msgID", msg.ID, "err", err)
		return
	}
	if err := s.deliverer.DeliverToUser(sender.ID, recipient, body); err != nil {
		_ = s.repo.UpdateDeliveryStatus(msg.ID, false, true)
		slog.Warn("chat: failed to deliver ChatMessage to remote user", "msgID", msg.ID, "err", err)
		return
	}
	_ = s.repo.UpdateDeliveryStatus(msg.ID, false, false)
}

// FederateInvitation delivers an Invite activity to a remote invitee so the
// remote instance can surface the chat room invitation (CherryPick group chat
// federation). Best-effort: no-op when AP delivery is unwired or the invitee
// is local; delivery failures are logged and swallowed (the local invitation
// row has already been committed, matching the 1-on-1 delivery policy). The
// activity is signed by the room owner (the inviter).
func (s *Service) FederateInvitation(roomID, inviteeID string) {
	if s.deliverer == nil || s.userRepo == nil || s.renderer == nil || s.urls == nil {
		return
	}
	invitee, err := s.userRepo.FindByID(inviteeID)
	if err != nil || invitee == nil || invitee.IsLocal() {
		return
	}
	inviteeURI := ""
	if invitee.URI != nil {
		inviteeURI = *invitee.URI
	}
	if inviteeURI == "" {
		return
	}
	room, err := s.repo.FindRoomByID(roomID)
	if err != nil || room == nil {
		slog.Warn("chat: invitation federation: room not found", "roomID", roomID, "err", err)
		return
	}
	// owner が remote の room は本インスタンスから Invite を署名配送できない
	// (秘密鍵が無い)。federation するのは local owner の room のみ。
	owner, err := s.userRepo.FindByID(room.OwnerID)
	if err != nil || owner == nil || !owner.IsLocal() {
		return
	}
	group := s.renderer.RenderChatRoom(room)
	invite := s.renderer.RenderInvite(room.OwnerID, group, inviteeURI)
	body, err := json.Marshal(invite)
	if err != nil {
		slog.Warn("chat: invitation federation: marshal failed", "roomID", roomID, "err", err)
		return
	}
	if err := s.deliverer.DeliverToUser(room.OwnerID, invitee, body); err != nil {
		slog.Warn("chat: invitation federation: deliver failed", "roomID", roomID, "inviteeID", inviteeID, "err", err)
	}
}

// EnsureRoomViaAP creates a local copy of a remote chat room, keyed by its
// canonical AP URI. Idempotent: an existing room with a matching owner is a
// no-op. An existing room with a different owner fails so federated
// invitations never attach to a room somebody else controls.
//
// **キーは URI で、room id ではない (#2994)。** room id は相手が自由に決められる
// 値なので ID 空間はホストをまたいで共有されている。id で keying していた頃は、
// あるホストが先に同じ id の room を作ると、別のホストの正規の room からの Invite が
// owner 不一致で**恒久的に drop されて**いた。取り込む行の `id` はこちらで採番する。
func (s *Service) EnsureRoomViaAP(roomURI, name, summary, ownerUserID string) error {
	if roomURI == "" || ownerUserID == "" {
		return ErrInvalidTarget
	}
	// 身元なので切れない。収まらなければ room として受け取らない (#2726)。
	if !colfit.Fits(roomURI, chatRoomURIMaxRunes) {
		return ErrInvalidTarget
	}
	// **自ホストの URI を名乗る Invite は取り込まない。** federation 側の
	// sameDeliveryHost が先に落とすが、判断を書き込みの隣にも置く — 取り込むと
	// 「ローカルの room なのに uri が付いた行」ができ、以後その room への Accept が
	// URI 経路と id 経路のどちらでも引けてしまう。
	if s.isLocalRoomURI(roomURI) {
		return ErrInvalidTarget
	}
	// **綴りを畳んでから身元にする。** 比較側 (`sameDeliveryHost`) は punycode と
	// 既定ポートを畳むので、`https://パイ.example/...` と
	// `https://xn--eckve.example/...`、`:443` の有無はどれも gate を通る。畳まずに
	// 保存すると**同じ room が別々の identity になり**、Invite で作った行に本文が
	// 届かなくなる (#1850 が同じ形を報告している)。
	canonical := idnhost.CanonicalURI(roomURI)
	if canonical == "" {
		return ErrInvalidTarget
	}
	if !colfit.Fits(canonical, chatRoomURIMaxRunes) {
		return ErrInvalidTarget
	}
	host := apURIHost(canonical)
	if host == "" || !colfit.Fits(host, chatRoomHostMaxRunes) {
		return ErrInvalidTarget
	}

	// **DB 障害を「その room は無い」に丸めない (#2792)。** 丸めると一過性の
	// エラーの間だけ二重取り込みへ進み、UNIQUE index に当たって job が dead になる。
	existing, err := s.repo.FindRoomByURI(canonical)
	if err != nil && !repository.IsNotFound(err) {
		return err
	}
	if err == nil && existing != nil {
		if existing.OwnerID != ownerUserID {
			return fmt.Errorf("%w: room %s", ErrRoomOwnerMismatch, canonical)
		}
		return nil
	}
	// 招待した人ごとの上限。数えられないまま作ると上限を素通りするので、
	// 数え損ねたら作らない (一過性の障害として再試行させる)。
	rooms, err := s.repo.CountRemoteRoomsByOwnerSince(ownerUserID, s.remoteInviteCutoff())
	if err != nil {
		return fmt.Errorf("chat remote room count: %w", err)
	}
	if rooms >= remoteRoomsPerDay {
		return ErrRemoteInviteLimit
	}
	// name / description は表示用の本文なので切って NUL を落とす。
	return s.repo.CreateRoom(&model.ChatRoom{
		ID:          s.idGen.Generate(time.Now()),
		Name:        colfit.Text(name, chatRoomNameMaxRunes),
		Description: colfit.Text(summary, chatRoomDescriptionMaxRunes),
		OwnerID:     ownerUserID,
		Host:        &host,
		URI:         &canonical,
	})
}

// resolveRoomByAPURI resolves the room an inbound activity refers to.
//
// **URI が指す先は 2 通りある。** 取り込んだ copy (`uri` を持つ) か、こちらの room
// (`uri` は NULL)。片方しか見ないと、自分の room への Accept (相手がこちらの招待を
// 受けた形) か、相手の room からの本文のどちらかが丸ごと落ちる。
//
// **URI で引いてから id へ落ちる順序が要点。** 先に id で引くと、他ホストの URI に
// 含まれる id がたまたま取り込んだ copy の id と一致したときにその copy を掴む。
func (s *Service) resolveRoomByAPURI(roomURI string) (*model.ChatRoom, error) {
	if roomURI == "" || !colfit.Fits(roomURI, chatRoomURIMaxRunes) {
		return nil, ErrInvalidTarget
	}
	// 保存側と同じ正規形にしてから引く (綴り違いで取り違えない)。
	//
	// **host を持たない URI は room の身元にならない。** `@context` に
	// `/chat/rooms/<id>` のような相対形を書かれると、host の判定を通らないまま
	// id だけでローカル room に届いてしまう。
	canonical := idnhost.CanonicalURI(roomURI)
	if canonical == "" || !colfit.Fits(canonical, chatRoomURIMaxRunes) {
		return nil, ErrInvalidTarget
	}
	room, err := s.repo.FindRoomByURI(canonical)
	if err != nil && !repository.IsNotFound(err) {
		return nil, err
	}
	if err == nil && room != nil {
		return room, nil
	}

	// **ここから先はこちらの room。** 取り込んだ copy は上で引けている。
	//
	// **相手が返してくる URI の綴りには賭けない。** こちらが送った URI をそのまま
	// 返す実装 (mk-go 同士) なら自ホストの URI で来るが、自分の copy から
	// `${config.url}/chat/rooms/${room.id}` を組み立て直す実装は**相手の host +
	// こちらの room id** を送ってくる。id 一致で引いていた #2994 以前はそれで
	// 通っていたので、host の一致まで求めると interop の回帰になる。
	//
	// **安全性はここに依存していない。** Accept は保留中の招待、Reject / Remove は
	// 本人の行、group message はメンバー判定で、いずれも呼び出し先が独立に認可する。
	// 行を**作る** `EnsureRoomViaAP` だけが URI に厳格である必要があり、そこが
	// #2994 の穴だった。
	id := apRoomIDFromURI(roomURI)
	if id == "" {
		return nil, ErrNotFound
	}
	room, err = s.repo.FindRoomByID(id)
	if err != nil && !repository.IsNotFound(err) {
		return nil, err
	}
	// **取り込んだ copy を id で掴まない。** ローカルで採番した id が URI の id と
	// 一致する余地があるので、`uri` を持つ行はここでは返さない。
	if err != nil || room == nil || (room.URI != nil && *room.URI != "") {
		return nil, ErrNotFound
	}
	return room, nil
}

// isLocalRoomURI reports whether roomURI is this instance's own room URI.
func (s *Service) isLocalRoomURI(roomURI string) bool {
	return s.localRoomIDFromAPURI(roomURI) != ""
}

// localRoomIDFromAPURI returns the room id when roomURI is this instance's own
// canonical room URI, else "".
//
// **自前の URL builder で組み立て直して突き合わせる。** 両辺を正規形にしてから
// 比べるので、`:443` や大小文字の揺れでは外れない。
//
// **URL builder が未配線なら "" を返す = 「自ホストではない」と答える。**
// これは fail-open 側で、唯一の利用者である `EnsureRoomViaAP` の拒否が効かなく
// なる。本番では `internal/server/wiring_streaming.go` が必ず配線するうえ、実際の防波堤は federation 側の
// `sameDeliveryHost` と local actor の除外なので、ここは多層防御の 1 枚目。
func (s *Service) localRoomIDFromAPURI(roomURI string) string {
	if s.urls == nil {
		return ""
	}
	id := apRoomIDFromURI(roomURI)
	if id == "" {
		return ""
	}
	mine := idnhost.CanonicalURI(s.urls.ChatRoomURI(id))
	theirs := idnhost.CanonicalURI(roomURI)
	if mine == "" || mine != theirs {
		return ""
	}
	return id
}

// CreateInvitationViaAP records a pending chat room invitation for a local
// user received from a remote room. Idempotent.
//
// AP 経路は署名が通る remote actor なら誰でも叩けるので、ローカル API
// (`chat/rooms/invitations/create`) が強制している条件をここでも通す:
// room の実在 / owner 自身への招待でない / 既存メンバーでない / 既存招待で
// ない / 定員 (upstream MAX_ROOM_MEMBERS)。
//
// 加えて **invitee と room owner (= 招待者) のどちらかが相手を block していれば
// 招待ごと拒否する** (本家 createRoomInvitation と同じく両方の向きを見る)。
//
// **chatScope (canChat) は見ない。** upstream で chatScope を評価するのは
// createMessageToUser だけで、room の招待は対象外 (createRoomInvitation にも
// ローカル API にも無い)。招待に広げると「chatScope=followers の利用者が
// 非 follower の room に呼ばれなくなる」形で AP 経路だけ挙動が変わり、ローカル
// API との非対称も増える。block は「その相手を既に拒否している」という invitee
// 自身の意思表示なので、こちらだけを適用する。
//
// ErrChatBlocked / ErrRoomFull / ErrNotFound はいずれも retry では解決しない条件なので、
// 呼び出し側 (federation の inbox handler) はこれらを non-retry に落とす。
func (s *Service) CreateInvitationViaAP(roomURI, inviteeUserID string) error {
	if roomURI == "" || inviteeUserID == "" {
		return ErrInvalidTarget
	}
	// room は block 判定の相手 (= inviter = owner) と定員判定に要る。
	// `chat_room_invitation.roomId` は `chat_room(id)` への FK (000022_chat.up.sql)
	// なので、room 不在で行だけ作ることはそもそもできない。
	room, err := s.resolveRoomByAPURI(roomURI)
	if err != nil {
		return err
	}
	roomID := room.ID
	// 既存招待は冪等 no-op (通知も再送しない)。**DB 障害を「招待が無い」に
	// 丸めない** (#2792) — 丸めると一過性のエラーの間だけ UNIQUE 違反まで進む。
	existing, ierr := s.repo.FindInvitation(inviteeUserID, roomID)
	if ierr != nil && !repository.IsNotFound(ierr) {
		return ierr
	}
	if ierr == nil && existing != nil {
		return nil
	}
	// owner 自身への招待は行を作らない (upstream 'yourself')。owner は暗黙の
	// メンバーなので、残しても AddMemberViaAP が消費するだけ (#2858)。
	if room.OwnerID == inviteeUserID {
		return nil
	}
	// 既にメンバーなら招待不要 (upstream 'already member')。
	// ここでも DB 障害を not-found に丸めない。
	if _, err := s.repo.FindMembership(inviteeUserID, roomID); err == nil {
		return nil
	} else if !repository.IsNotFound(err) {
		return err
	}
	// invitee と owner のどちらかが相手を block していれば招待を作らない (通知も
	// 出さない)。本家 createRoomInvitation が両方の向きを見るのと揃える。
	blocked, berr := s.BlockedEitherWay(inviteeUserID, room.OwnerID)
	if berr != nil {
		// fail-closed: block 判定が引けない間は招待を作らない。
		return fmt.Errorf("chat block check: %w", berr)
	}
	if blocked {
		return ErrChatBlocked
	}
	// 定員 (upstream MAX_ROOM_MEMBERS)。列挙の失敗は fail-closed にする
	// (数えられないまま作ると定員判定が素通りする)。
	members, err := s.repo.ListMembersByRoom(roomID)
	if err != nil {
		return fmt.Errorf("chat room member count: %w", err)
	}
	// **未消化の招待も定員に数える** (AP 経路のみの硬化)。upstream は membership
	// しか数えないので、誰も accept しない限り 1 つの room で invitation 行と
	// chatRoomInvitationReceived 通知を無制限に作れてしまう。room の収容人数は
	// maxRoomMembers なので、それを超える招待はどのみち全部は通らない。
	// membership だけで定員に達している upstream の 'room is full' も同じ式で落ちる。
	// limit は maxRoomMembers+1 で打ち切る (全件数える必要は無く、repository 側の
	// ページ上限 100 にも収まる)。
	pending, err := s.repo.ListInvitationsByRoom(roomID, "", "", maxRoomMembers+1)
	if err != nil {
		return fmt.Errorf("chat room invitation count: %w", err)
	}
	if len(members)+len(pending) >= maxRoomMembers {
		return ErrRoomFull
	}
	// 招待した人 (= room の owner) ごとの上限。数え損ねたら作らない。
	invited, err := s.repo.CountInvitationsByRoomOwnerSince(room.OwnerID, s.remoteInviteCutoff())
	if err != nil {
		return fmt.Errorf("chat room invitation count by owner: %w", err)
	}
	if invited >= remoteInvitationsPerDay {
		return ErrRemoteInviteLimit
	}
	inv := &model.ChatRoomInvitation{
		ID: s.idGen.Generate(time.Now()), UserID: inviteeUserID, RoomID: roomID,
	}
	if err := s.repo.CreateInvitation(inv); err != nil {
		return err
	}
	// local invitee へ chatRoomInvitationReceived 通知を送る (#1559)。notifier
	// は招待者 (= room owner)。
	if s.invitationNotifier != nil {
		s.invitationNotifier.OnChatRoomInvitationReceived(inviteeUserID, room.OwnerID, inv.ID)
	}
	return nil
}

// AddMemberViaAP records a chat room membership for a (typically remote) user
// who accepted an invitation to our room. A pending invitation for the
// user+room is required: this prevents a remote actor from pushing itself into
// an arbitrary local room via a forged Accept. The invitation is consumed on
// success. Idempotent when membership already exists.
func (s *Service) AddMemberViaAP(roomURI, userID string) error {
	if roomURI == "" || userID == "" {
		return ErrInvalidTarget
	}
	room, rerr := s.resolveRoomByAPURI(roomURI)
	if rerr != nil {
		return rerr
	}
	roomID := room.ID
	inv, err := s.repo.FindInvitation(userID, roomID)
	if err != nil && !repository.IsNotFound(err) {
		// **DB 障害を「招待が無い」に丸めない** (#2792)。丸めると inbox の job が
		// 成功扱いで retry されず、membership が永久に作られないまま相手だけが
		// 「参加した」と認識する。下の room lookup と判断を揃える。
		return err
	}
	if err != nil || inv == nil {
		// 招待が無い相手の Accept は無視する (なりすまし membership 防止)。
		return nil
	}
	// **owner の招待は行を作らずに消費する** (#2858)。owner は暗黙のメンバーで
	// membership 行を持たないので、譲渡で残った招待をここで実体化させない。
	if room.OwnerID == userID {
		_ = s.repo.DeleteInvitation(inv.ID)
		return nil
	}
	// owner とのあいだにどちらかの向きのブロックがあれば参加させない (ローカルの
	// invitations/accept・rooms/join と同じ)。招待は残し、ErrChatBlocked は再送しない。
	// 判定が引けないときは参加させずに返す (再送で直りうるので生のエラーのまま)。
	blocked, berr := s.BlockedEitherWay(userID, room.OwnerID)
	if berr != nil {
		return fmt.Errorf("chat block check: %w", berr)
	}
	if blocked {
		return ErrChatBlocked
	}
	if _, err := s.repo.FindMembership(userID, roomID); err != nil {
		// **DB 障害を「まだメンバーでない」に丸めない** (#2792)。丸めると満員の
		// 判定と参加の作成へ進み、障害の間の判断を誤る。
		if !repository.IsNotFound(err) {
			return err
		}
		// **人数の上限を見る** (chat/invitations/accept と同じ)。招待を作るときは
		// その時点の人数しか数えないので、見ないと、上限の近い room で招待を
		// 並べて承諾させるだけで上限を超えて参加させられた。満員なら招待は残す
		// (空いたら次の Accept で入れる)。ErrRoomFull は再送しない。
		members, lerr := s.repo.ListMembersByRoom(roomID)
		if lerr != nil {
			return lerr
		}
		if len(members) >= maxRoomMembers {
			return ErrRoomFull
		}
		if cerr := s.repo.CreateMembership(&model.ChatRoomMembership{
			ID: s.idGen.Generate(time.Now()), UserID: userID, RoomID: roomID,
		}); cerr != nil {
			return cerr
		}
	}
	_ = s.repo.DeleteInvitation(inv.ID)
	return nil
}

// RemoveInvitationViaAP deletes a pending invitation when a remote invitee
// rejects our room invitation. No-op when none exists.
func (s *Service) RemoveInvitationViaAP(roomURI, userID string) error {
	if roomURI == "" || userID == "" {
		return ErrInvalidTarget
	}
	room, rerr := s.resolveRoomByAPURI(roomURI)
	if rerr != nil {
		return rerr
	}
	if inv, err := s.repo.FindInvitation(userID, room.ID); err == nil && inv != nil {
		return s.repo.DeleteInvitation(inv.ID)
	}
	return nil
}

// FederateInvitationResponse delivers an Accept / Reject activity to the owner
// of a remote chat room when a local user responds to that room's invitation
// (accept=true → Accept, accept=false → Reject). This lets the remote instance
// record (or drop) the local user's membership. Best-effort: no-op when AP
// delivery is unwired, the room is unknown, or the room is locally owned (own
// room → no federation needed). Delivery failures are logged and swallowed.
// The activity is signed by the responding local user.
func (s *Service) FederateInvitationResponse(roomID, localUserID string, accept bool) {
	if s.deliverer == nil || s.userRepo == nil || s.renderer == nil || s.urls == nil {
		return
	}
	room, err := s.repo.FindRoomByID(roomID)
	if err != nil || room == nil {
		return
	}
	owner, err := s.userRepo.FindByID(room.OwnerID)
	if err != nil || owner == nil || owner.IsLocal() {
		// 自前の room (local owner) は federation 不要。
		return
	}
	if owner.URI == nil || *owner.URI == "" {
		return
	}
	roomURI := s.roomAPURI(room, owner)
	if roomURI == "" {
		return
	}
	inviteeURI := s.urls.UserURI(localUserID)
	inviteRef := s.renderer.RenderChatRoomInviteRef(*owner.URI, roomURI, room.Name, inviteeURI)

	var activity any
	if accept {
		activity = s.renderer.RenderAccept(localUserID, inviteRef)
	} else {
		activity = s.renderer.RenderReject(localUserID, inviteRef)
	}
	body, err := json.Marshal(activity)
	if err != nil {
		slog.Warn("chat: invitation response federation: marshal failed", "roomID", roomID, "err", err)
		return
	}
	if err := s.deliverer.DeliverToUser(localUserID, owner, body); err != nil {
		slog.Warn("chat: invitation response federation: deliver failed", "roomID", roomID, "accept", accept, "err", err)
	}
}

// apRoomIDFromURI returns the room id embedded in a chat room URI, or "".
// 形式は URI を組み立てる側 (`activitypub.URLBuilder.ChatRoomURI`) の隣にある。
func apRoomIDFromURI(uri string) string { return activitypub.ChatRoomIDFromURI(uri) }

// apURIHost returns the authority of uri, or "" when it has none.
//
// **正規形の URI を渡すこと** (`idnhost.CanonicalURI`)。`chat_room.host` は
// `user.host` / `emoji.host` と突き合わせうる値なので、punycode と既定ポートが
// 畳まれていないと同じサーバーが別物として並ぶ。
func apURIHost(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Host
}

// roomAPURI returns the AP URI to put on activities about room.
//
// **取り込んだ room は保存済みの URI をそのまま使う (#2994)。** 行の `id` は
// こちらで採番するので、owner の URI から `id` で組み立て直す旧来の導出は
// **別の room を指す**。その導出は削除した。
//
// **`uri` を持たない room はローカルのものだけ** — #2994 の migration が取り込み
// 済みの room をすべて埋め、`rooms/transfer-ownership` はローカル利用者にしか
// 譲れない。それでも owner がリモートな行を見たら身元が分からないので**名乗らない** —
// ローカルの正規 URI を返すと「その room はうちのもの」と主張することになる。
func (s *Service) roomAPURI(room *model.ChatRoom, owner *model.User) string {
	if room == nil {
		return ""
	}
	if room.URI != nil && *room.URI != "" {
		return *room.URI
	}
	if (room.Host != nil && *room.Host != "") || (owner != nil && !owner.IsLocal()) {
		return ""
	}
	if s.urls == nil {
		return ""
	}
	return s.urls.ChatRoomURI(room.ID)
}

// remoteChatText converts an inbound ActivityPub `content` payload into the MFM
// text mk-go stores, then clips it to `chat_message.text`.
//
// **連合で届く chat の本文は HTML。** upstream の note 取り込み
// (`ApNoteService`) も mk-go の `IngestNote` (`internal/core/federation/resolver_note.go`)
// も `content` を `mfm.FromHTML` で MFM に戻してから保存しており、chat だけが
// 生のまま保存していた。frontend は本文を MFM として描画するので、HTML のまま
// だと `<` や `&` が `&lt;` / `&amp;` とリテラル表示され、`<p>` などのタグは
// 本文として残る。mk-go 同士でも往復で壊れる。
//
// **変換してから切る。** 先に切ると tag の途中で切れた壊れた HTML を parser に
// 渡すことになる (`extractRemoteDescription` と同じ順序)。`colfit.Text` は
// NUL も落とす。
//
// **note 取り込みと同じ 3 段** (source → _misskey_content → content) で拾う。
// 前 2 つは `internal/core/federation/processor_create.go` の probe が読み取って
// `mfmSource` として渡してくるので、この層では「原文があるか」だけを見る。
func remoteChatText(content, mfmSource string) string {
	// **原文があれば HTML から戻さない。** `mfm.Parse` -> `ToHTML` -> `FromHTML`
	// は往復で情報が落ちる (装飾 `$[shake x]` / 色 / `<center>` / 引用の改行 /
	// 数式が失われ、絵文字の前後にゼロ幅文字が入る)。note 取り込みと同じ扱い。
	if mfmSource != "" {
		return colfit.Text(remoteNoNUL(mfmSource), chatMessageTextMaxRunes)
	}
	return colfit.Text(mfm.FromHTML(content), chatMessageTextMaxRunes)
}

// remoteNoNUL drops NUL bytes the way mfm.FromHTML does for the content path.
//
// `source` / `_misskey_content` は FromHTML を通らないので、ここで落とさないと
// PostgreSQL の text 列が 22021 で落ちる (note 側の `remoteText` と同じ判断)。
func remoteNoNUL(s string) string {
	return strings.ReplaceAll(s, "\x00", "")
}

// RemoteAttachment stores what came with an inbound message (the attachment
// and the custom emoji) and returns the id of the drive file of the
// attachment, or "" when there is none that can be stored. An
// error means that the message should be received again later.
//
// 保存は相手のサーバーへの取得を伴うので、値ではなく関数で受け、メッセージを受け取ると
// 決めてから呼ぶ。先に済ませると、断るメッセージでも取得が走り、行が残る。
type RemoteAttachment func() (fileID string, err error)

// storeRemoteAttachment runs attachment and sets the file of msg. It returns
// the message already stored for uri when the same activity was received again
// in the meantime.
//
// 添付の取得には数秒かかることがある。ルームのメッセージは同じものが宛先の人数だけ並行に
// 届くので、取得の前の重複の確認だけでは、どれも通って二重に保存される。並行に取得した分の
// リンクだけの行は、使われないまま残ることがある。
func (s *Service) storeRemoteAttachment(msg *model.ChatMessage, uri string, attachment RemoteAttachment) (*model.ChatMessage, error) {
	if attachment == nil {
		return nil, nil
	}
	fileID, err := attachment()
	if err != nil {
		return nil, fmt.Errorf("chat attachment: %w", err)
	}
	if fileID != "" {
		msg.FileID = &fileID
	}
	if uri != "" {
		existing, err := s.repo.FindMessageByURI(uri)
		if err == nil {
			return existing, nil
		}
		if !repository.IsNotFound(err) {
			return nil, fmt.Errorf("chat attachment: look for the same message: %w", err)
		}
	}
	return nil, nil
}

// CreateMessageViaAP persists a chat message received via ActivityPub from a
// remote user. The uri parameter is the activity's canonical ID. AP retries
// are common so URI-based dedup is performed (IngestNote と同じパターン).
//
// recipient の chatScope を必ず強制する (#692)。連合受信時は AP retry でこの
// path が複数回踏まれるが、scope 違反は最初の試行で拒絶し、retry でも同じ
// 結果になるので peer 側は dead letter で処理する。
//
// attachment is called only once the message is accepted; nil means none.
func (s *Service) CreateMessageViaAP(ctx context.Context, uri string, fromUser *model.User, toUserID, text, mfmSource string, attachment RemoteAttachment) (*model.ChatMessage, error) {
	if fromUser == nil || toUserID == "" {
		return nil, ErrInvalidTarget
	}
	// uri は dedup の鍵なので、収まらなければ message ごと拒否する
	// (CreateRoomMessageViaAP と同じ判断、#2726)。
	if !colfit.Fits(uri, chatMessageURIMaxRunes) {
		return nil, ErrInvalidTarget
	}
	// AP retry による重複メッセージ作成を防ぐ
	if uri != "" {
		existing, err := s.repo.FindMessageByURI(uri)
		if err == nil {
			return existing, nil
		}
		if !repository.IsNotFound(err) {
			return nil, fmt.Errorf("chat: look for the same message: %w", err)
		}
	}
	// 受信者がロールでチャットを使えないなら受け取らない。API から送る経路
	// (chat/messages/create-to-user) と同じく、chatApproval でも通さない。
	// ロールを読めなかったときは、断らずにエラーを返して再試行に任せる。
	if s.policies != nil {
		policies, err := s.policies.GetUserPoliciesCheckedForKeys(toUserID, "chatAvailability")
		if err != nil {
			return nil, fmt.Errorf("chat recipient policy: %w", err)
		}
		// 判定は middleware.ChatAvailabilityAllows(…, "write") と同じ。
		if v, _ := policies["chatAvailability"].(string); v == "readonly" || v == "unavailable" {
			return nil, ErrRecipientChatUnavailable
		}
	}
	// inbound でも chatApproval bypass を適用する: local recipient が過去に remote
	// sender へ送っていれば (otherApprovedMe) scope チェックを skip する (#1748)。
	otherApprovedMe := false
	if s.approvalRepo != nil {
		if ok, err := s.approvalRepo.Exists(toUserID, fromUser.ID); err == nil {
			otherApprovedMe = ok
		}
	}
	var recipient *model.User
	if !otherApprovedMe && s.userRepo != nil {
		if r, err := s.userRepo.FindByID(toUserID); err == nil {
			recipient = r
			if r.IsLocal() {
				if err := s.canChat(fromUser, r); err != nil {
					return nil, err
				}
			}
		}
	}
	// inbound (連合) DM でも、recipient が sender を block していれば拒否する。
	// CreateMessageToUser と同じ checkBlocked(toUser, fromUser) gate を AP 経路
	// にも適用する (#parity review chat-block-1)。
	if s.blockingRepo != nil {
		blocked, err := s.blockingRepo.Exists(toUserID, fromUser.ID)
		if err != nil {
			return nil, fmt.Errorf("chat block check: %w", err)
		}
		if blocked {
			return nil, ErrChatBlocked
		}
	}
	msg := &model.ChatMessage{
		ID:         s.idGen.Generate(time.Now()),
		FromUserID: fromUser.ID,
		ToUserID:   &toUserID,
	}
	// text は HTML で届くので MFM に戻してから切る (CreateRoomMessageViaAP と同じ)。
	if text = remoteChatText(text, mfmSource); text != "" {
		msg.Text = &text
	}
	if uri != "" {
		msg.URI = &uri
	}
	if existing, err := s.storeRemoteAttachment(msg, uri, attachment); err != nil || existing != nil {
		return existing, err
	}
	if err := s.repo.CreateMessage(msg); err != nil {
		return nil, fmt.Errorf("create AP message: %w", err)
	}
	s.attachMessageFile(msg)
	// inbound 受信後、remote sender -> local recipient の approval を記録する
	// (= 以降 local recipient は scope に依らず remote sender へ返信できる、#1748)。
	s.recordChatApproval(fromUser.ID, toUserID)
	if s.publisher != nil {
		// 本家の ChatMessageLiteFor1on1 は createdAt が必須。fromUser を持たない形
		// なので、msg.FromUser を入れずに packMessageStream を通す (#3438)。
		s.publisher.PublishUserMessage(ctx, fromUser.ID, toUserID, EventMessage, s.packMessageStream(msg))
	}
	// Remote → local DM を受信した場合も、CreateMessageToUser と同じく
	// recipient の main チャネルに newChatMessage を emit してフロントの
	// 未読インジケータを更新させる。sender は remote なので emit 対象外。
	if s.mainStreamPublisher != nil {
		packed := s.packMessageDetailedStream(msg, fromUser, s.resolveUser(recipient, toUserID), nil)
		s.mainStreamPublisher.PublishMainEvent(toUserID, "newChatMessage", packed)
		// **引数の fromUser をそのまま使う。** remote sender は user 表に
		// 居ないこともあるので、引き直すと sender 未解決で push を落とす。
		s.pushNewChatMessage(toUserID, packed, fromUser, nil)
	}
	s.notifyMessageObserver(ctx, msg, recipient)
	return msg, nil
}

// CreateMessageToRoom persists a room-message row and fires the `message`
// event on the room topic so every subscribed member receives it.
func (s *Service) CreateMessageToRoom(ctx context.Context, fromUserID, roomID, text, fileID string) (*model.ChatMessage, error) {
	if fromUserID == "" || roomID == "" {
		return nil, ErrInvalidTarget
	}
	// ルームが存在し、送信者がメンバーであることを確認する。
	// 取得した room は後段の emitRoomNewChatMessage にも渡し、重複 fetch を避ける。
	room, err := s.repo.FindRoomByID(roomID)
	if err != nil {
		// **DB 障害を not-found に丸めない** (#2792)。handler の mapChatErr は
		// ErrNotFound を 400 にするので、ここで潰すと接続断が
		// 「そんなメッセージは無い」として返る。
		if !repository.IsNotFound(err) {
			return nil, err
		}
		return nil, ErrNotFound
	}
	isMember, err := s.isRoomMemberWith(room, fromUserID, roomID)
	if err != nil {
		return nil, err
	}
	if !isMember {
		return nil, ErrForbidden
	}
	sender, err := s.ensureRoomFederationAvailable(fromUserID, room)
	if err != nil {
		return nil, err
	}
	msg := &model.ChatMessage{
		ID:         s.idGen.Generate(time.Now()),
		FromUserID: fromUserID,
		ToRoomID:   &roomID,
	}
	// upstream は text.trim() を保存する (ChatService.createMessageToRoom)。
	text = strings.TrimSpace(text)
	if text != "" {
		msg.Text = &text
	}
	if fileID != "" {
		msg.FileID = &fileID
	}
	if err := s.repo.CreateMessage(msg); err != nil {
		return nil, fmt.Errorf("create room message: %w", err)
	}
	s.attachMessageFile(msg)
	// 本家の room の message (ChatMessageLiteForRoom) は fromUser が必須。行は素で
	// 組んだので、送信者を 1 回だけ引いて載せる。newChatMessage にも同じものを
	// 使う (#3438)。
	if s.publisher != nil || s.mainStreamPublisher != nil {
		msg.FromUser = sender
	}
	if s.publisher != nil {
		s.publisher.PublishRoomMessage(ctx, roomID, EventMessage, s.packMessageStream(msg))
	}
	// Room 宛も同様に、sender と **mute した member** を除く全 member
	// (owner 含む) の main に newChatMessage を emit する。Misskey 本家
	// ChatService.createMessageToRoom と同じ fan-out 方針。
	members, membersLoaded := s.emitRoomNewChatMessage(room, fromUserID, msg, sender)
	// remote member が居れば group Create を AP 配送する (best-effort)。
	s.tryDeliverRoomMessage(msg, room, fromUserID, members, membersLoaded)
	return msg, nil
}

func ensureFederationAvailable(actor *model.User) error {
	if actor == nil {
		return errors.New("chat federation: actor is unavailable")
	}
	if !corelocalfederation.IsExternallyAvailable(actor) {
		return ErrFederationDisabled
	}
	return nil
}

// ensureRoomFederationAvailable checks the actor before a room message is
// persisted if the room itself or any room participant is remote.
func (s *Service) ensureRoomFederationAvailable(actorID string, room *model.ChatRoom) (*model.User, error) {
	if room == nil || s.userRepo == nil {
		return nil, nil
	}
	actor, err := s.userRepo.FindByID(actorID)
	if err != nil {
		return nil, fmt.Errorf("chat federation actor lookup: %w", err)
	}
	if actor == nil {
		return nil, errors.New("chat federation actor is unavailable")
	}
	if corelocalfederation.IsExternallyAvailable(actor) {
		return actor, nil
	}
	remote := room.Host != nil && *room.Host != ""
	if !remote && s.deliverer != nil && s.renderer != nil && s.urls != nil {
		members, err := s.repo.ListMembersByRoom(room.ID)
		if err != nil {
			return nil, fmt.Errorf("chat room federation participants: %w", err)
		}
		participants, missing, err := s.roomParticipants(room, members)
		if err != nil {
			return nil, fmt.Errorf("chat room federation participant lookup: %w", err)
		}
		if missing > 0 {
			return nil, errors.New("chat room federation participant lookup: a participant is missing")
		}
		for _, participant := range participants {
			if participant.ID != actorID && !participant.IsLocal() {
				remote = true
				break
			}
		}
	}
	if !remote {
		return actor, nil
	}
	return nil, ErrFederationDisabled
}

// roomParticipants returns the owner of room and its members, each once.
// missing is the number of users without a row.
//
// 一覧と一緒に読んだ行を使い、メンバーの数だけ引き直さない (#4585)。一緒に読めて
// いない人 (部屋の主など) は 1 人ずつ引く。FindByID は利用者のキャッシュに当たる。
func (s *Service) roomParticipants(room *model.ChatRoom, members []*model.ChatRoomMembership) (users []*model.User, missing int, err error) {
	users = make([]*model.User, 0, len(members)+1)
	seen := make(map[string]struct{}, len(members)+1)
	add := func(id string, loaded *model.User) error {
		if _, dup := seen[id]; dup {
			return nil
		}
		seen[id] = struct{}{}
		if loaded == nil || loaded.ID != id {
			u, err := s.userRepo.FindByID(id)
			if repository.IsNotFound(err) || (err == nil && u == nil) {
				missing++
				return nil
			}
			if err != nil {
				return err
			}
			loaded = u
		}
		users = append(users, loaded)
		return nil
	}
	for _, m := range members {
		if err := add(m.UserID, m.User); err != nil {
			return nil, 0, err
		}
	}
	if err := add(room.OwnerID, room.Owner); err != nil {
		return nil, 0, err
	}
	return users, missing, nil
}

// tryDeliverRoomMessage federates a room message as a CherryPick group chat
// Create to every remote member of the room. The note lists all members in
// `to` and carries the room URI as its `@context`. Best-effort: no-op when AP
// delivery is unwired, the sender is remote, or the room has no remote members.
// Per-recipient failures are logged and swallowed.
func (s *Service) tryDeliverRoomMessage(msg *model.ChatMessage, room *model.ChatRoom, fromUserID string, streamMembers []*model.ChatRoomMembership, streamMembersLoaded bool) {
	if s.deliverer == nil || s.userRepo == nil || s.renderer == nil || s.urls == nil || room == nil {
		return
	}
	sender, err := s.userRepo.FindByID(fromUserID)
	if err != nil || sender == nil || !sender.IsLocal() {
		// remote sender が起点のメッセージは本インスタンスからは配送しない。
		return
	}
	// member 集合 = owner (暗黙メンバー) + membership 行。重複は set で除外する。
	members := streamMembers
	if !streamMembersLoaded {
		// stream 側で取得できなかった場合も、AP 側で独立して再取得する。
		members, _ = s.repo.ListMembersByRoom(room.ID)
	}
	users, _, err := s.roomParticipants(room, members)
	if err != nil {
		slog.Warn("chat: room message federation: load members failed", "roomID", room.ID, "err", err)
		return
	}
	memberURIs := make([]string, 0, len(users))
	remoteRecipients := make([]*model.User, 0)
	var owner *model.User
	for _, u := range users {
		if u.ID == room.OwnerID {
			owner = u
		}
		if u.IsLocal() {
			// **連合 OFF・未確定のメンバーは `to` に載せない (2026-10-31 の監査)。**
			// 載せると deliver の preflight が「利用不可の参照がある」としてメッセージ
			// 全体の配送を止め、ルームのリモート配送が黙って全部止まっていた。
			// 参加と招待の API でも組み合わせを断るが、既にある行の分はここで除く。
			if !corelocalfederation.IsExternallyAvailable(u) {
				continue
			}
			memberURIs = append(memberURIs, s.urls.UserURI(u.ID))
		} else if u.URI != nil && *u.URI != "" {
			memberURIs = append(memberURIs, *u.URI)
			remoteRecipients = append(remoteRecipients, u)
		}
	}
	if len(remoteRecipients) == 0 {
		return
	}

	// room URI: local 所有なら local の正規 URI、取り込んだ copy なら保存済みの
	// URI。owner は member ループで既に解決済みなので使い回す。
	//
	// **空なら配送しない。** `@context` は `omitempty` なので、空のまま送ると
	// room の印が落ちて**受信側が 1-on-1 DM として取り込む** (`to` の先頭 1 人宛の
	// 私信になる)。届かないほうがまだ良い。
	roomURI := s.roomAPURI(room, owner)
	if roomURI == "" {
		slog.Warn("chat: room message federation: room uri is unknown", "roomID", room.ID)
		return
	}

	published := time.Now().UTC().Format(time.RFC3339)
	if t, terr := s.idGen.ParseTime(msg.ID); terr == nil {
		published = t.UTC().Format(time.RFC3339)
	}
	create, err := s.renderer.RenderChatRoomMessage(msg, s.urls.UserURI(sender.ID), memberURIs, roomURI, published)
	if err != nil {
		slog.Warn("chat: room message federation: render failed", "msgID", msg.ID, "err", err)
		return
	}
	body, err := json.Marshal(create)
	if err != nil {
		slog.Warn("chat: room message federation: marshal failed", "msgID", msg.ID, "err", err)
		return
	}
	for _, recipient := range remoteRecipients {
		if derr := s.deliverer.DeliverToUser(sender.ID, recipient, body); derr != nil {
			slog.Warn("chat: room message federation: deliver failed", "msgID", msg.ID, "recipient", recipient.ID, "err", derr)
		}
	}
}

// LeaveRoom removes the user's membership and, when the leaving user is local,
// federates a Remove activity to the room's remote members (and remote owner)
// so their membership lists stay in sync. Mirrors cherrypick
// ChatService.leaveRoom. Membership deletion is best-effort-independent of
// federation: the row is always removed.
func (s *Service) LeaveRoom(_ context.Context, userID, roomID string) error {
	if userID == "" || roomID == "" {
		return ErrInvalidTarget
	}
	// room を先に引いて federation の recipient/roomURI 構築に使う。room が無くても
	// membership 削除は冪等に試みる (drift cleanup)。
	room, _ := s.repo.FindRoomByID(roomID)
	// **メンバーでないなら何もしない。** 検査が無いと、任意の利用者が room ID を
	// 指定するだけで、その room の remote メンバー全員へ自分の署名付き Remove を
	// 配送させられる (受信側は冪等 no-op なので実害は配送量だが、増幅になる)。
	// upstream の leaveRoom も membership を findOneByOrFail で要求する
	// (owner は membership 行を持たないので leave ではなく room 削除を使う)。
	if _, err := s.repo.FindMembership(userID, roomID); err != nil {
		if !repository.IsNotFound(err) {
			// **DB 障害を not-found に丸めない** (#2792)。
			return err
		}
		return nil
	}
	if err := s.repo.DeleteMembership(userID, roomID); err != nil {
		return err
	}
	if room != nil {
		s.tryDeliverRoomLeave(room, userID)
	}
	return nil
}

// tryDeliverRoomLeave federates a chat room leave as a Remove activity to the
// room's remote members and remote owner. Best-effort: no-op when AP delivery
// is unwired, the leaving user is remote, or there are no remote recipients.
// Per-recipient failures are logged and swallowed.
func (s *Service) tryDeliverRoomLeave(room *model.ChatRoom, leavingUserID string) {
	if s.deliverer == nil || s.userRepo == nil || s.renderer == nil || s.urls == nil || room == nil {
		return
	}
	leaver, err := s.userRepo.FindByID(leavingUserID)
	if err != nil || leaver == nil || !leaver.IsLocal() {
		// remote user の leave は当人の instance から配送される (我々は受信側)。
		return
	}
	// recipient = owner + 残り membership のうち remote な者 (leaving user は除外)。
	memberIDs := map[string]struct{}{room.OwnerID: {}}
	if members, merr := s.repo.ListMembersByRoom(room.ID); merr == nil {
		for _, m := range members {
			memberIDs[m.UserID] = struct{}{}
		}
	}
	delete(memberIDs, leavingUserID)
	remoteRecipients := make([]*model.User, 0)
	var owner *model.User
	for uid := range memberIDs {
		u, uerr := s.userRepo.FindByID(uid)
		if uerr != nil || u == nil {
			continue
		}
		if uid == room.OwnerID {
			owner = u
		}
		if !u.IsLocal() && u.URI != nil && *u.URI != "" {
			remoteRecipients = append(remoteRecipients, u)
		}
	}
	if len(remoteRecipients) == 0 {
		return
	}
	// room URI: local 所有なら local 正規 URI、取り込んだ copy なら保存済みの URI。
	// **空なら配送しない** (どの room の Remove か伝わらない)。
	roomURI := s.roomAPURI(room, owner)
	if roomURI == "" {
		slog.Warn("chat: room leave federation: room uri is unknown", "roomID", room.ID)
		return
	}
	body, err := json.Marshal(s.renderer.RenderChatRoomRemove(s.urls.UserURI(leaver.ID), roomURI))
	if err != nil {
		slog.Warn("chat: room leave federation: marshal failed", "roomID", room.ID, "err", err)
		return
	}
	for _, recipient := range remoteRecipients {
		if derr := s.deliverer.DeliverToUser(leaver.ID, recipient, body); derr != nil {
			slog.Warn("chat: room leave federation: deliver failed", "roomID", room.ID, "recipient", recipient.ID, "err", derr)
		}
	}
}

// RemoveMemberViaAP removes a (typically remote) user's membership in response
// to an inbound Remove activity targeting the chat room. Idempotent: a no-op
// when the membership does not exist. Mirrors cherrypick ApInboxService.remove
// (deletes the membership of the activity actor).
func (s *Service) RemoveMemberViaAP(roomURI, userID string) error {
	if roomURI == "" || userID == "" {
		return ErrInvalidTarget
	}
	room, rerr := s.resolveRoomByAPURI(roomURI)
	if rerr != nil {
		return rerr
	}
	return s.repo.DeleteMembership(userID, room.ID)
}

// CreateRoomMessageViaAP persists a group chat (room) message received via
// ActivityPub and streams it to local members. The sender must be a member of
// the room (owner or membership) — this rejects messages injected by a remote
// actor that is not part of the room. URI-based dedup handles AP retries.
// Returns ErrNotFound when the room is unknown locally and ErrForbidden when
// the sender is not a member, both of which the caller treats as permanent.
// attachment is called only once the message is accepted; nil means none.
func (s *Service) CreateRoomMessageViaAP(uri string, sender *model.User, roomURI, text, mfmSource string, attachment RemoteAttachment) error {
	if sender == nil || roomURI == "" {
		return ErrInvalidTarget
	}
	// uri は dedup の鍵。捨てて行だけ作ると **AP retry のたびに同じ message が
	// 増える**ので、収まらなければ message ごと拒否する (note.uri と同じ判断)。
	// ErrInvalidTarget は呼び出し側で non-retry に落ちる (#2726)。
	if !colfit.Fits(uri, chatMessageURIMaxRunes) {
		return ErrInvalidTarget
	}
	if uri != "" {
		_, err := s.repo.FindMessageByURI(uri)
		if err == nil {
			return nil
		}
		if !repository.IsNotFound(err) {
			return fmt.Errorf("chat: look for the same message: %w", err)
		}
	}
	room, err := s.resolveRoomByAPURI(roomURI)
	if err != nil {
		return err
	}
	roomID := room.ID
	isMember, err := s.isRoomMemberWith(room, sender.ID, roomID)
	if err != nil {
		return err
	}
	if !isMember {
		return ErrForbidden
	}
	msg := &model.ChatMessage{
		ID:         s.idGen.Generate(time.Now()),
		FromUserID: sender.ID,
		ToRoomID:   &roomID,
	}
	// text は HTML で届くので MFM に戻してから切る (CreateMessageViaAP と同じ)。
	// 空になったら列を NULL のままにする (生値が空だったときと同じ形にする)。
	if text = remoteChatText(text, mfmSource); text != "" {
		msg.Text = &text
	}
	if uri != "" {
		msg.URI = &uri
	}
	if existing, err := s.storeRemoteAttachment(msg, uri, attachment); err != nil || existing != nil {
		return err
	}
	if err := s.repo.CreateMessage(msg); err != nil {
		return fmt.Errorf("create AP room message: %w", err)
	}
	s.attachMessageFile(msg)
	// room の message は fromUser が必須 (本家 ChatMessageLiteForRoom、#3438)。
	msg.FromUser = sender
	if s.publisher != nil {
		s.publisher.PublishRoomMessage(context.Background(), roomID, EventMessage, s.packMessageStream(msg))
	}
	// sender は remote なので emitRoomNewChatMessage で local member の main に
	// newChatMessage を流す (sender 自身は対象外、未読インジケータ更新)。
	s.emitRoomNewChatMessage(room, sender.ID, msg, sender)
	return nil
}

// isRoomMemberWith reports whether userID is a member of the given room,
// reusing an already-fetched room object to avoid a second FindRoomByID.
// The owner is treated as an implicit member even without a membership row.
// A failed lookup is returned as an error.
//
// **DB 障害を「メンバーでない」に丸めない** (#2792)。連合で届いたルームの
// メッセージは、メンバーでない送り手のものを再試行せずに捨てるので、丸めると
// 一時的な障害の間に届いたものが二度と戻らない。
func (s *Service) isRoomMemberWith(room *model.ChatRoom, userID, roomID string) (bool, error) {
	if room != nil && room.OwnerID == userID {
		return true, nil
	}
	if _, err := s.repo.FindMembership(userID, roomID); err != nil {
		if repository.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// emitRoomNewChatMessage fans out `newChatMessage` to every room member
// except the sender and those who muted the room. Room membership 列挙失敗時は警告ログを残して emit を
// スキップする (message 自体の作成は成功として返される前に呼ばれる)。
// sender は分かっていれば渡す (nil なら fromUserID で引き直す)。**remote sender は
// user 表に居ないことがある**ので、AP 経路は必ず渡すこと。
// 取得できた membership 一覧を返し、AP 準備でも同じ snapshot を使う。
// 未取得なら loaded=false とし、AP 側の独立取得を残す。
func (s *Service) emitRoomNewChatMessage(room *model.ChatRoom, fromUserID string, msg *model.ChatMessage, sender *model.User) ([]*model.ChatRoomMembership, bool) {
	if s.mainStreamPublisher == nil || room == nil {
		return nil, false
	}
	members, err := s.repo.ListMembersByRoom(room.ID)
	if err != nil {
		slog.Warn("chat: ListMembersByRoom failed, skipping newChatMessage emit", "roomID", room.ID, "err", err)
		return nil, false
	}
	// 本家は newChatMessage を packMessageDetailed で組む (fromUser と toRoom を
	// 含む)。宛先ごとではなくメッセージごとに 1 回だけ組む (#3438)。
	sender = s.resolveUser(sender, fromUserID)
	packed := s.packMessageDetailedStream(msg, sender, nil, room)
	// 重複 emit を防ぐため set 相当で ID を管理する (membership + owner)。
	emitted := make(map[string]bool, len(members)+1)
	// **owner は never-muted として扱う** (mute 判定より前に seed する)。
	// upstream ChatService.ts は owner を `concat({isMuted: false})` で足すし、
	// mk-go 自身も packRoomDetailed が owner に `isMuted: false` を固定で返し、
	// フロントは owner にミュートのスイッチを出さない
	// (`room.info.vue` の `v-if="!isOwner"`)。
	//
	// **owner は membership 行を持たない**ので、そもそも読む先が無い
	// (transfer-ownership も #2858 で行を入れ替えるようにした)。不整合データで
	// 行が残っていても、ここだけ mute を尊重すると **API もフロントも
	// 「ミュートしていない」と表示するのに通知だけ来ない**状態になり、
	// 解除する手段が UI に無いので利用者は原因に辿り着けない。
	if room.OwnerID != fromUserID {
		emitted[room.OwnerID] = true
	}
	for _, m := range members {
		if emitted[m.UserID] {
			continue
		}
		// **mute した member は除外する。** upstream ChatService.ts は
		// `if (membership.isMuted) continue;` で marker を張らず、publish も
		// push も行かない。mk-go は publish 側でこれを見ていなかったが、
		// Web Push を足すと**利用者が明示的に切った設定が OS 通知として
		// 破られる**ので、ここで揃える (#2840)。
		if m.UserID == fromUserID || m.IsMuted {
			continue
		}
		emitted[m.UserID] = true
	}
	for uid := range emitted {
		s.mainStreamPublisher.PublishMainEvent(uid, "newChatMessage", packed)
		s.pushNewChatMessage(uid, packed, sender, room)
	}
	return members, true
}

// DeleteMessage removes a message and fans out a `deleted` event on the
// appropriate topic (user DM or room). Only the author may delete.
func (s *Service) DeleteMessage(ctx context.Context, userID, messageID string) error {
	msg, err := s.repo.FindMessageByID(messageID)
	if err != nil {
		// **DB 障害を not-found に丸めない** (#2792)。handler の mapChatErr は
		// ErrNotFound を 400 にするので、ここで潰すと接続断が
		// 「そんなメッセージは無い」として返る。
		if !repository.IsNotFound(err) {
			return err
		}
		return ErrNotFound
	}
	if msg.FromUserID != userID {
		return ErrForbidden
	}
	if err := s.repo.DeleteMessage(messageID); err != nil {
		return fmt.Errorf("delete message: %w", err)
	}
	if s.publisher != nil {
		body := map[string]any{"id": messageID}
		if msg.ToRoomID != nil {
			s.publisher.PublishRoomMessage(ctx, *msg.ToRoomID, EventDeleted, body)
		} else if msg.ToUserID != nil {
			s.publisher.PublishUserMessage(ctx, msg.FromUserID, *msg.ToUserID, EventDeleted, body)
		}
	}
	return nil
}

// UpdateMessage edits a message text and fires `edited`. Author-only. A nil
// text leaves the message unchanged and fires nothing.
func (s *Service) UpdateMessage(ctx context.Context, userID, messageID string, text *string) (*model.ChatMessage, error) {
	msg, err := s.repo.FindMessageByID(messageID)
	if err != nil {
		// **DB 障害を not-found に丸めない** (#2792)。handler の mapChatErr は
		// ErrNotFound を 400 にするので、ここで潰すと接続断が
		// 「そんなメッセージは無い」として返る。
		if !repository.IsNotFound(err) {
			return nil, err
		}
		return nil, ErrNotFound
	}
	if msg.FromUserID != userID {
		return nil, ErrForbidden
	}
	if text == nil {
		return msg, nil
	}
	msg.Text = text
	if err := s.repo.UpdateMessage(msg); err != nil {
		return nil, fmt.Errorf("update message: %w", err)
	}
	if s.publisher != nil {
		body := s.packMessageStream(msg)
		if msg.ToRoomID != nil {
			s.publisher.PublishRoomMessage(ctx, *msg.ToRoomID, EventEdited, body)
		} else if msg.ToUserID != nil {
			s.publisher.PublishUserMessage(ctx, msg.FromUserID, *msg.ToUserID, EventEdited, body)
		}
	}
	return msg, nil
}

// MarkReadByMessageID records that userID has read messageID. Misskey 本家は
// 既読を redis cache のみで持ち配信しないが、マルチ端末/タブ同期のため軽微な
// 拡張として `read` イベントを発行する。
func (s *Service) MarkReadByMessageID(ctx context.Context, userID, messageID string) error {
	msg, err := s.repo.FindMessageByID(messageID)
	if err != nil {
		// **DB 障害を not-found に丸めない** (#2792)。handler の mapChatErr は
		// ErrNotFound を 400 にするので、ここで潰すと接続断が
		// 「そんなメッセージは無い」として返る。
		if !repository.IsNotFound(err) {
			return err
		}
		return ErrNotFound
	}
	// **当事者でなければ既読にしない。** 検査が無いと、非参加者が他人の
	// `reads` を汚したうえ、下の publish で相手の topic に read イベントを
	// 注入できる。購読側 (ChatUserChannel / ChatRoomChannel) は閉じているのに、
	// publish 側だけが開いている状態だった。
	//
	// upstream にこの endpoint は無い (readUserChatMessage /
	// readRoomChatMessage / readAllChatMessages しか無く、per-message read は
	// mk-go 独自) ので、判定は他の chat 経路と同じ形に揃える。
	//
	// **応答は not-found に倒す** (ErrForbidden = ACCESS_DENIED ではなく)。
	// 区別すると messageId を総当たりして「その id が存在するか」を引き出せる。
	// messages/show も同じ判断にしてある。
	if msg.ToRoomID != nil {
		member, merr := s.IsRoomMember(userID, *msg.ToRoomID)
		if merr != nil {
			return merr
		}
		if !member {
			return ErrNotFound
		}
	} else if msg.FromUserID != userID && (msg.ToUserID == nil || *msg.ToUserID != userID) {
		return ErrNotFound
	}
	if err := s.repo.MarkRead(userID, messageID); err != nil {
		return fmt.Errorf("mark read: %w", err)
	}
	if s.publisher != nil {
		body := map[string]any{"id": messageID, "userId": userID}
		if msg.ToRoomID != nil {
			s.publisher.PublishRoomMessage(ctx, *msg.ToRoomID, EventRead, body)
		} else if msg.ToUserID != nil {
			// DM の場合、両端末に既読状態を通知するため双方向へ送る。
			s.publisher.PublishUserMessage(ctx, msg.FromUserID, *msg.ToUserID, EventRead, body)
		}
	}
	return nil
}

// React adds a reaction to a chat message and publishes a `react` stream event
// to the room (or both DM peers) so clients update reactions live (#1549,
// upstream ChatService.react)。reaction は reactor.ID+"/"+emoji で永続化し、
// stream event には raw emoji + reactor (UserLite) を載せる。
func (s *Service) React(ctx context.Context, messageID string, reactor *model.User, emoji string) error {
	// upstream ChatService.react は emoji の正規化/存在検証を最初に行い、未存在の
	// custom emoji は 'no such emoji' を投げる (message 検索より前)。
	reaction, err := s.normalizeChatReaction(emoji)
	if err != nil {
		return err
	}
	msg, err := s.findReactableMessage(messageID, reactor.ID, false)
	if err != nil {
		return err
	}
	// reaction 上限 (upstream MAX_REACTIONS_PER_MESSAGE)。
	// **アクセス検査より後に見る。** 先に見ると、参加していない利用者でも
	// 上限に達したメッセージだけ別のエラーになり、存在が分かってしまう。
	if len(msg.Reactions) >= maxReactionsPerMessage {
		return ErrTooManyReactions
	}
	added, err := s.repo.AddReaction(messageID, reactor.ID+"/"+reaction)
	if err != nil {
		return fmt.Errorf("add reaction: %w", err)
	}
	// **実際に足したときだけ publish する (#4537)。** 既に付けているリアクションを
	// もう一度送っても行は変わらないのに、毎回 react を流していたので、画面には
	// 送った回数だけ同じリアクションが並んだ (読み込み直すと 1 つに戻る)。
	// Unreact と対称。応答は成功のまま (本家も重ねて送った要求を断らない)。
	// 上限に達したメッセージでは、重ねて送った要求も上の検査で本家どおりエラーになる。
	if added {
		s.publishReaction(ctx, msg, EventReact, reactor, reaction)
	}
	return nil
}

// findReactableMessage loads the message and checks that userID may react to
// (or unreact from) it. Every access failure, including a missing message, is
// reported as ErrMessageAccess; database failures are returned unchanged.
func (s *Service) findReactableMessage(messageID, userID string, unreact bool) (*model.ChatMessage, error) {
	msg, err := s.repo.FindMessageByID(messageID)
	if err != nil {
		// **DB 障害をアクセスエラーに丸めない** (#2792)。handler はアクセス
		// エラーを 400 にするので、ここで潰すと接続断が「そんなメッセージは
		// 無い」として返る。
		if !repository.IsNotFound(err) {
			return nil, err
		}
		return nil, ErrMessageAccess
	}
	// 自分のメッセージには react できない。unreact は本家どおり見ない (DM の
	// 参加者なら、送った側も自分のリアクションを外せる)。
	if !unreact && msg.FromUserID == userID {
		return nil, ErrMessageAccess
	}
	if msg.ToRoomID != nil && *msg.ToRoomID != "" {
		// room メッセージは member でなければ触れない。
		room, err := s.repo.FindRoomByID(*msg.ToRoomID)
		if err != nil {
			// **DB 障害を not-found に丸めない** (#2792)。
			if !repository.IsNotFound(err) {
				return nil, err
			}
			return nil, ErrMessageAccess
		}
		isMember, err := s.isRoomMemberWith(room, userID, *msg.ToRoomID)
		if err != nil {
			return nil, err
		}
		if !isMember {
			return nil, ErrMessageAccess
		}
		return msg, nil
	}
	// 1-on-1 の react は受信者だけ (upstream: toRoomId === null && toUserId !== userId)、
	// unreact は送った側と受け取った側の両方 (upstream: fromUserId !== userId &&
	// toUserId !== userId で拒否)。
	isRecipient := msg.ToUserID != nil && *msg.ToUserID == userID
	if unreact && (isRecipient || msg.FromUserID == userID) {
		return msg, nil
	}
	if !isRecipient {
		return nil, ErrMessageAccess
	}
	return msg, nil
}

// normalizeChatReaction validates and canonicalises a chat reaction string,
// mirroring upstream ChatService.react: a `:name:` custom-emoji reaction is
// looked up in the local emoji table (ErrNoSuchEmoji if absent) and stored as
// `:name:`, while anything else is treated as a unicode emoji with its
// variation selector (U+FE0F) stripped. emojiRepo 未配線時は custom emoji を
// 検証せず `:name:` をそのまま採用する (legacy/test path)。
func (s *Service) normalizeChatReaction(raw string) (string, error) {
	if m := chatCustomEmojiPattern.FindStringSubmatch(raw); m != nil {
		name := m[1]
		if s.emojiRepo != nil {
			if _, err := s.emojiRepo.FindByNameAndHost(name, nil); err != nil {
				// **DB 障害を not-found に丸めない** (#2799)。
				if !repository.IsNotFound(err) {
					return "", err
				}
				return "", ErrNoSuchEmoji
			}
		}
		return ":" + name + ":", nil
	}
	// **最初の絵文字 1 つだけを保存する。** upstream の normalizeEmojiString は
	// emojiRegex.exec (アンカー無し) で最初に見つかった絵文字を取り、無ければ
	// 'invalid emoji' を投げる。以前は入力をそのまま保存しており、会話の相手の
	// メッセージに任意の文字列 (約 1000 文字まで) をリアクションとして保存し、
	// 相手と room の全員へ配れた。
	first, ok := firstEmoji(raw)
	if !ok {
		return "", ErrInvalidReaction
	}
	return first, nil
}

// firstEmoji returns the first unicode emoji in s with its variation selectors
// (U+FE0F) stripped, the canonical form upstream stores.
func firstEmoji(s string) (string, bool) {
	all := gomoji.CollectAll(s)
	if len(all) == 0 {
		return "", false
	}
	e := all[0].Character
	// upstream normalizeEmojiString は ZWJ を含む絵文字では FE0F を残す
	// (取ると合字が崩れる表示系がある)。TS 版から引き継いだ行とも一致させる。
	if !strings.ContainsRune(e, '\u200d') {
		e = strings.ReplaceAll(e, "\ufe0f", "")
	}
	// 1 つの絵文字 (ZWJ の合字や肌の色の修飾を含む) は十分この長さに収まる。
	if e == "" || utf8.RuneCountInString(e) > maxChatReactionRunes {
		return "", false
	}
	return e, true
}

// maxChatReactionRunes bounds a unicode chat reaction.
const maxChatReactionRunes = 32

// normalizeChatReactionForm canonicalises a chat reaction string WITHOUT validating
// custom emoji existence: a `:name:` custom-emoji reaction is kept as `:name:`,
// anything else is treated as a unicode emoji with its variation selector (U+FE0F)
// stripped. normalizeChatReaction (react、存在検証あり) と Unreact (#2106 N4、検証不要)
// で同じ canonical form を使い、array_append と array_remove を一致させる。
func normalizeChatReactionForm(raw string) string {
	if m := chatCustomEmojiPattern.FindStringSubmatch(raw); m != nil {
		return ":" + m[1] + ":"
	}
	// React と同じく最初の絵文字だけを取る (保存した形と一致させる)。
	if e, ok := firstEmoji(raw); ok {
		return e
	}
	return strings.ReplaceAll(raw, "\ufe0f", "")
}

// Unreact removes a reaction and publishes an `unreact` stream event (#1549)。
func (s *Service) Unreact(ctx context.Context, messageID string, reactor *model.User, emoji string) error {
	// #2106 N4: React と同じく emoji を canonical form に正規化してから array_remove する。
	// React は VS strip / custom `:name:` 化して保存するため、raw emoji (VS 付き等) のままだと
	// 厳密一致 array_remove で取り消せず silent fail する。custom emoji の存在検証は unreact
	// では不要なので form だけ揃える (upstream ChatService.unreact も同様)。
	reaction := normalizeChatReactionForm(emoji)
	// **消す前に、upstream 2026.10.0 の unreact と同じアクセス検査を通す。**
	// 失敗はすべて ErrMessageAccess にまとめる (存在しない id と同じ応答にする)。
	msg, err := s.findReactableMessage(messageID, reactor.ID, true)
	if err != nil {
		return err
	}
	removed, err := s.repo.RemoveReaction(messageID, reactor.ID+"/"+reaction)
	if err != nil {
		return fmt.Errorf("remove reaction: %w", err)
	}
	// 最初の絵文字だけを保存するようになる前の行 (入力から FE0F を落とした
	// だけの形) も、付けた本人が外せるようにする。
	if raw := strings.ReplaceAll(emoji, "\ufe0f", ""); !removed && raw != reaction && !chatCustomEmojiPattern.MatchString(emoji) {
		removed, err = s.repo.RemoveReaction(messageID, reactor.ID+"/"+raw)
		if err != nil {
			return fmt.Errorf("remove reaction: %w", err)
		}
		if removed {
			reaction = raw
		}
	}
	// **実際に消えたときだけ publish する (#3037)。** 参加者でも、付けて
	// いないリアクションを指定されたときにイベントを流さない。upstream
	// (`ChatService.unreact`) にも同じ趣旨の TODO がある。
	if removed {
		// #2106 N4: stream event も正規化済 reaction で publish し React と対称にする。
		s.publishReaction(ctx, msg, EventUnreact, reactor, reaction)
	}
	return nil
}

func (s *Service) publishReaction(ctx context.Context, msg *model.ChatMessage, eventType string, reactor *model.User, emoji string) {
	if s.publisher == nil {
		return
	}
	body := map[string]any{
		"messageId": msg.ID,
		"reaction":  emoji,
		"user":      s.entityPacker.PackUserLite(reactor),
	}
	switch {
	case msg.ToRoomID != nil && *msg.ToRoomID != "":
		s.publisher.PublishRoomMessage(ctx, *msg.ToRoomID, eventType, body)
	case msg.ToUserID != nil && *msg.ToUserID != "":
		s.publisher.PublishUserMessage(ctx, msg.FromUserID, *msg.ToUserID, eventType, body)
	}
}

// ReadUserChat marks the whole DM conversation with otherID as read for readerID
// (#1549, upstream readUserChatMessage)。stream channel の `read` (id 無し) が
// 会話全体既読にするために使う。
func (s *Service) ReadUserChat(_ context.Context, readerID, otherID string) error {
	return s.repo.MarkAllReadFromUser(readerID, otherID)
}

// ReadRoomChat marks the whole room conversation as read for readerID (#1549,
// upstream readRoomChatMessage)。
func (s *Service) ReadRoomChat(_ context.Context, readerID, roomID string) error {
	return s.repo.MarkAllReadInRoom(readerID, roomID)
}

// --- Queries used by the WebSocket channel for membership / auth checks ---

// IsRoomMember reports whether userID is a member of roomID. The room owner
// is implicitly a member even if no explicit chat_room_membership row exists.
func (s *Service) IsRoomMember(userID, roomID string) (bool, error) {
	return isRoomMember(s.repo, userID, roomID)
}

func isRoomMember(repo repository.ChatRepository, userID, roomID string) (bool, error) {
	room, err := repo.FindRoomByID(roomID)
	if err == nil && room.OwnerID == userID {
		return true, nil
	}
	// **DB障害を「メンバーでない」に丸めない。** chatRoomチャンネルはイベントの
	// たびにここを引き、メンバーでなければ購読を外すので、丸めると一時的な障害で
	// 開いている部屋の配信が止まる。
	if err != nil && !repository.IsNotFound(err) {
		return false, err
	}
	if _, err := repo.FindMembership(userID, roomID); err != nil {
		if !repository.IsNotFound(err) {
			return false, err
		}
		return false, nil
	}
	return true, nil
}

// CanViewRoomTimeline reports whether userID may subscribe to the room's timeline
// stream: a room member (owner/member) or a moderator (#2106 L57, mirrors upstream
// hasPermissionToViewRoomTimeline = isRoomMember || isModerator)。It reads the
// repository given to SetRoomAccessRepo.
func (s *Service) CanViewRoomTimeline(userID, roomID string) (bool, error) {
	repo := s.repo
	if s.roomAccessRepo != nil {
		repo = s.roomAccessRepo
	}
	member, err := isRoomMember(repo, userID, roomID)
	if err != nil {
		return false, err
	}
	if member {
		return true, nil
	}
	if s.moderatorChecker != nil && s.moderatorChecker.IsModerator(userID) {
		return true, nil
	}
	return false, nil
}

// packMessage produces a JSON-serializable projection of a ChatMessage for
// outbound WebSocket events. フロント互換のため本家 ChatMessageLite と同じ
// 主要フィールドを含める。createdAt は idGen の初期化未完了時 (テスト等)
// に欠落することがあるが、上位の Service.packMessage 経由なら必ず付く (#692)。
func packMessage(msg *model.ChatMessage) map[string]any {
	out := map[string]any{
		"id":         msg.ID,
		"fromUserId": msg.FromUserID,
	}
	if msg.Text != nil {
		out["text"] = *msg.Text
	}
	if msg.ToUserID != nil {
		out["toUserId"] = *msg.ToUserID
	}
	if msg.ToRoomID != nil {
		out["toRoomId"] = *msg.ToRoomID
	}
	if msg.FileID != nil {
		out["fileId"] = *msg.FileID
	}
	if msg.URI != nil {
		out["uri"] = *msg.URI
	}
	if msg.Reads != nil {
		out["reads"] = []string(msg.Reads)
	}
	// misskey_dart の ChatMessage.fromJson は reactions を ChatMessageReaction
	// (Map) の非null配列として cast するため、"<userId>/<reaction>" 文字列配列を
	// {reaction} object 配列に変換し、空でも [] を出す (#1246 streaming 版)。
	out["reactions"] = packStreamReactions(msg.Reactions)
	return out
}

// packStreamReactions converts stored "<userId>/<reaction>" reaction strings
// into the misskey_dart ChatMessageReaction object shape (`[{reaction}]`).
// api/chat.packChatReactions の streaming 版 (layering 上 api を import できない
// ため重複)。
func packStreamReactions(reactions []string) []map[string]any {
	out := make([]map[string]any, 0, len(reactions))
	for _, r := range reactions {
		reaction := r
		if i := strings.Index(r, "/"); i >= 0 {
			reaction = r[i+1:]
		}
		out = append(out, map[string]any{"reaction": reaction})
	}
	return out
}

// packMessageWithFile is packMessage plus createdAt and, when the message has
// an attachment that is loaded, file (DriveFile).
//
// **file が無いと、届いたメッセージの添付が表示されない (#4538)。** 画面は
// file があるときだけメディアを描くので、fileId だけを流すと、読み込み直して
// 履歴から取り直すまで画像が出なかった。本家は配信にも file を入れる。
func (s *Service) packMessageWithFile(msg *model.ChatMessage) map[string]any {
	out := packMessage(msg)
	if s.idGen != nil {
		if t, err := s.idGen.ParseTime(msg.ID); err == nil {
			out["createdAt"] = t.UTC().Format("2006-01-02T15:04:05.000Z")
		}
	}
	if msg.File != nil && s.idGen != nil {
		out["file"] = s.entityPacker.PackDriveFile(msg.File, s.idGen)
	}
	return out
}

// attachMessageFile loads the attachment of a message that was just created,
// so that the stream events and the response of the send carry it.
//
// 保存した直後の行は、添付を id でしか持たない。添付のあるメッセージのときだけ
// 1 回読み直す。読めなくても送信は成功のままにする (配信が fileId だけになる)。
func (s *Service) attachMessageFile(msg *model.ChatMessage) {
	if msg.FileID == nil || msg.File != nil {
		return
	}
	stored, err := s.repo.FindMessageByID(msg.ID)
	if err != nil {
		slog.Warn("chat: cannot load the attachment of a new message", "messageId", msg.ID, "err", err)
		return
	}
	msg.File = stored.File
}

// packMessageStream is the service-level packer that adds createdAt + fromUser
// on top of packMessage. WebSocket streaming や mainStream の `newChatMessage`
// 配信に使う。createdAt 欠落だと FE 側の MkTime が NaN/NaN を表示する (#692)。
func (s *Service) packMessageStream(msg *model.ChatMessage) map[string]any {
	out := s.packMessageWithFile(msg)
	// fromUser と toUser は 1 回でまとめて埋める (利用者ごとに引かない)。
	lites := s.packUsersStream(msg.FromUser, msg.ToUser)
	if lites[0] != nil {
		out["fromUser"] = lites[0]
	}
	if lites[1] != nil {
		out["toUser"] = lites[1]
	}
	return out
}

// packMessageDetailedStream packs msg as upstream's ChatMessage
// (ChatEntityService.packMessageDetailed) for the main stream `newChatMessage`
// and its Web Push: fromUser, toUser (direct message) and toRoom (room
// message, as ChatRoom with owner) on top of packMessage + createdAt. The
// UserLite values are resolved with one FillLites call.
//
// 本家は viewer 無しで toRoom を packRoom する。そのとき membership も invitation
// も null になるので、isMuted / invitationExists は常に false になる。閲覧者に
// 依らない固定値なので、ここでも false を出す。sender / toUser を引けなかった
// ときは該当キーを落とす (push 側は sender が無ければ送らない)。
func (s *Service) packMessageDetailedStream(msg *model.ChatMessage, sender, toUser *model.User, room *model.ChatRoom) map[string]any {
	out := s.packMessageWithFile(msg)
	var owner *model.User
	if room != nil {
		owner = s.resolveUser(room.Owner, room.OwnerID)
	}
	if msg.ToUserID == nil {
		toUser = nil
	}
	lites := s.packUsersStream(sender, toUser, owner)
	if lites[0] != nil {
		out["fromUser"] = lites[0]
	}
	if lites[1] != nil {
		out["toUser"] = lites[1]
	}
	if room != nil {
		r := map[string]any{
			"id":          room.ID,
			"name":        room.Name,
			"description": room.Description,
			"ownerId":     room.OwnerID,
			// 本家 packRoom の me 無しの値 (上の説明)。
			"isMuted":          false,
			"invitationExists": false,
		}
		if s.idGen != nil {
			if t, err := s.idGen.ParseTime(room.ID); err == nil {
				r["createdAt"] = t.UTC().Format("2006-01-02T15:04:05.000Z")
			}
		}
		if lites[2] != nil {
			r["owner"] = lites[2]
		}
		out["toRoom"] = r
	}
	return out
}

// resolveUser returns known when it is non-nil, and otherwise loads the user
// by id. It returns nil when the repository is not wired or the lookup fails.
func (s *Service) resolveUser(known *model.User, id string) *model.User {
	if known != nil {
		return known
	}
	if s.userRepo == nil || id == "" {
		return nil
	}
	u, err := s.userRepo.FindByID(id)
	if err != nil {
		slog.Warn("chat: user lookup for stream payload failed", "userId", id, "err", err)
		return nil
	}
	return u
}

// packUsersStream packs users as upstream's UserLite (the same
// (*entity.Packer).PackUserLite the REST API uses) and resolves instance / emojis of all
// of them with one FillLites call. out[i] is nil when users[i] is nil.
//
// 本家の stream / push の fromUser・toUser は userEntityService.pack の UserLite。
// 以前は chat だけの縮めた形で、avatarDecorations / emojis / onlineStatus が
// 欠けていた (#3438)。
func (s *Service) packUsersStream(users ...*model.User) []*entity.UserLite {
	out := make([]*entity.UserLite, len(users))
	present := make([]*model.User, 0, len(users))
	lites := make([]*entity.UserLite, 0, len(users))
	for i, u := range users {
		if u == nil {
			continue
		}
		l := s.entityPacker.PackUserLite(u)
		out[i] = &l
		present = append(present, u)
		lites = append(lites, &l)
	}
	if s.lites != nil && len(present) > 0 {
		s.lites.FillLites(present, lites)
	}
	return out
}

// BlockedEitherWay reports whether either user blocks the other. It is false
// when the blocking repository is unwired.
//
// 本家 createRoomInvitation は招待を作る前に、招待される側が招待する側を
// ブロックしているか (blocked)、招待する側が招待される側をブロックしているか
// (blocking) の両方を見る。どちらも素の Error で、応答は同じ 500 になるので、
// 向きを区別せずに返す。
func (s *Service) BlockedEitherWay(userA, userB string) (bool, error) {
	if s.blockingRepo == nil {
		return false, nil
	}
	blocked, err := s.blockingRepo.Exists(userB, userA)
	if err != nil || blocked {
		return blocked, err
	}
	return s.blockingRepo.Exists(userA, userB)
}

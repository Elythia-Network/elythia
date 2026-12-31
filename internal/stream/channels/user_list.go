package channels

import (
	"encoding/json"
	"log/slog"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/stream"
)

// UserListMembershipLookup fetches a list's memberships so the channel can
// snapshot per-member withReplies at Init (#2020、upstream user-list.ts の
// membershipsMap)。
type UserListMembershipLookup interface {
	ListMembers(listID string) ([]*model.UserListMembership, error)
}

// UserListOwnerLookup resolves a list by id for the channel-side ownership
// gate. repository.UserListRepository satisfies it (FindByID).
type UserListOwnerLookup interface {
	FindByID(id string) (*model.UserList, error)
}

// UserListLookup bundles the owner and membership lookups a production userList
// channel needs. repository.UserListRepository satisfies it.
type UserListLookup interface {
	UserListOwnerLookup
	UserListMembershipLookup
}

// UserListChannel forwards notes from members of a user list.
//
// upstream `user-list.ts` は Init で `membershipsMap[userId] = {withReplies}` を
// snapshot し、reply を per-member の withReplies で gate する。mk-go も
// membershipLookup が配線されていれば同じく Init snapshot を取って per-member
// gate する (#2020)。読めなければ、読めるまで裏で読み直す (#4660)。lookup 未配線時は従来どおり reply gate を skip する
// (後方互換、test 経路)。
type UserListChannel struct {
	ctx         stream.ChannelContext
	topic       string
	streamTopic string
	filter      noteFilter
	owners      UserListOwnerLookup
	memberships UserListMembershipLookup
	// withRepliesByUser は member userID → withReplies の snapshot。Init で構築し、
	// userAdded/userRemoved event で live 更新する (#2051)。nil の間は per-member
	// reply gate を skip する。note 配信 (userListTimeline:) と membership event
	// (userListStream:) は別 topic で並行 fanout されうるため mu で保護する。
	mu                sync.RWMutex
	withRepliesByUser map[string]bool
	// eventsWhileLoading は、memberships を読んでいる間に届いた membership event。
	// 読んでいない間は nil。mu で保護する (以下も同じ)。
	eventsWhileLoading []listMembershipChange
	// reloadDelay は、次に読み取りが失敗したときに待つ時間。0 はまだ失敗していない印。
	reloadDelay time.Duration
	reloadTimer *time.Timer
	disposed    bool
}

// membershipReloadMin and membershipReloadMax bound the wait before the
// memberships of a list are read again after a failure. The wait doubles with
// every failure.
const (
	membershipReloadMin = 3 * time.Second
	membershipReloadMax = time.Minute
)

// listMembershipChange is one membership event as applied to the snapshot.
type listMembershipChange struct {
	userID      string
	removed     bool
	withReplies bool
}

func (m listMembershipChange) applyTo(snapshot map[string]bool) {
	if m.removed {
		delete(snapshot, m.userID)
		return
	}
	snapshot[m.userID] = m.withReplies
}

// UserListFactory carries the owner lookup used by the Init ownership gate and
// the membership lookup used for per-member withReplies gating (#2020)。
type UserListFactory struct {
	owners      UserListOwnerLookup
	memberships UserListMembershipLookup
}

// NewUserListFactory constructs a UserListFactory with the given lookup. owners
// and memberships are both served by it; a nil lookup fails closed (every
// subscription rejected).
func NewUserListFactory(l UserListLookup) *UserListFactory {
	// nil interface を代入すると owners / memberships も nil interface になるので、
	// Init 側の nil check がそのまま fail-closed として効く。
	return &UserListFactory{owners: l, memberships: l}
}

// New builds a new UserListChannel. Usable as a stream.ChannelFactory.
func (f *UserListFactory) New(ctx stream.ChannelContext) stream.Channel {
	return &UserListChannel{ctx: ctx, owners: f.owners, memberships: f.memberships}
}

func (c *UserListChannel) Init(params json.RawMessage) error {
	// TS Misskey: 認証欠如もlistId欠如もinitでfalseを返す
	user, ok := c.ctx.User().(*model.User)
	if !ok || user == nil {
		return stream.ErrInvalidParams
	}
	var p struct {
		ListID      string `json:"listId"`
		WithReplies *bool  `json:"withReplies"`
	}
	if len(params) > 0 {
		_ = json.Unmarshal(params, &p)
	}
	if p.ListID == "" {
		return stream.ErrInvalidParams
	}
	// Ownership gate: 接続中の user が所有する list でなければ購読を拒否する。
	// 本家 user-list.ts の `userListsRepository.exists({id, userId})` に相当し、
	// REST notes/user-list-timeline の owner check とも揃えている。isPublic な
	// list も owner 以外は購読させない (本家 / REST と同じ)。
	// owners 未配線時は fail-closed で購読拒否 (antenna #1569 と同方針)。
	if c.owners == nil {
		return stream.ErrInvalidParams
	}
	list, err := c.owners.FindByID(p.ListID)
	if err != nil || list == nil || list.UserID != user.ID {
		return stream.ErrInvalidParams
	}
	c.filter = parseNoteFilter(params)
	// withRepliesパラメータがtrueなら上書き
	if p.WithReplies != nil && *p.WithReplies {
		c.filter.WithReplies = true
	}
	c.topic = "userListTimeline:" + p.ListID
	// membership event (userAdded/userRemoved) は別 topic で届く (#1549, upstream
	// userListStream:${listId})。note 配信 (userListTimeline:) とは分離されている。
	c.streamTopic = "userListStream:" + p.ListID
	// per-member withReplies を Init で snapshot する (upstream membershipsMap、#2020)。
	// lookup 未配線時は nil のまま = reply gate skip (後方互換)。
	//
	// **membership event を購読してから読む。** 逆にすると、読んでから購読するまでの
	// 間の変更を取りこぼし、購読し直すまで古い設定のままになる (#4660)。
	if c.memberships != nil {
		c.withRepliesByUser = map[string]bool{}
	}
	c.ctx.Subscribe(c.streamTopic)
	if c.memberships != nil {
		c.loadMemberships(p.ListID)
	}
	c.ctx.Subscribe(c.topic)
	return nil
}

// loadMemberships reads the withReplies of every member into the snapshot. On
// failure it schedules itself again until a read succeeds or the channel is
// disposed.
//
// 失敗しても購読は断らない。断ってもクライアントには伝わらず、返信以外のノートも
// 届かなくなる。読めるまでの間は、全員の withReplies を無効として扱う (#4660)。
func (c *UserListChannel) loadMemberships(listID string) {
	c.mu.Lock()
	if c.disposed {
		c.mu.Unlock()
		return
	}
	c.eventsWhileLoading = []listMembershipChange{}
	c.mu.Unlock()

	members, err := c.memberships.ListMembers(listID)

	c.mu.Lock()
	defer c.mu.Unlock()
	events := c.eventsWhileLoading
	c.eventsWhileLoading = nil
	if c.disposed {
		return
	}
	if err != nil {
		// 記録は購読ごとに1回にする。DBが止まっている間、読み直すたびに出さない。
		if c.reloadDelay == 0 {
			c.reloadDelay = membershipReloadMin
			slog.Warn("user list channel: cannot read the memberships; retrying", "listId", listID, "err", err)
		}
		// 同時に失敗した購読が、同時に読み直さないようにずらす。
		wait := c.reloadDelay + rand.N(c.reloadDelay/2)
		c.reloadDelay = min(c.reloadDelay*2, membershipReloadMax)
		c.reloadTimer = time.AfterFunc(wait, func() { c.loadMemberships(listID) })
		return
	}
	clear(c.withRepliesByUser)
	for _, m := range members {
		c.withRepliesByUser[m.UserID] = m.WithReplies
	}
	// 読んでいる間に届いた変更は、読んだ結果に入っていないことがあるので、上から当てる。
	for _, ev := range events {
		ev.applyTo(c.withRepliesByUser)
	}
}

func (c *UserListChannel) OnRedisEvent(payload []byte) {
	// payload は配信1回につき1回だけ解析し、membership event の判別と各判定は
	// その結果を読む (#3986)。
	note := newNoteView(payload)
	// userListStream: topic からの membership event は {type, body} envelope で
	// 届く (#1549)。note 配信 (userListTimeline:) は raw note payload なので
	// top-level type を持たず、ここで分岐できる。
	if typ, body, ok := note.membershipEvent(); ok {
		c.applyMembershipEvent(typ, body)
		// userUpdated は snapshot 更新専用の internal event。upstream に無く frontend も
		// 解さないので client へは流さない (#2051)。
		if typ != "userUpdated" {
			_ = c.ctx.Send(typ, body)
		}
		return
	}

	viewerID := viewerIDFromCtx(c.ctx)
	// 未ログインの viewer には meta.ugcVisibilityForVisitor を適用する
	// (upstream NoteStreamingHidingService.filter)。
	if note.anonUGCVisibilityDrop(c.ctx, viewerID) {
		return
	}
	if !note.shouldEmit(&c.filter, c.ctx.HardMuteRules(), viewerID) {
		return
	}
	if note.mutedOrBlocked(c.ctx.MuteBlockSnapshot()) {
		return
	}
	// followers visibility note の defense-in-depth filter (#1465)。fanout 段
	// で list owner の follow 関係を check してから push する設計だが、過去に
	// stream へ滞留した entry や fanout の設定ミスに対して WS 側でも 1 段
	// gate する。本人 (`viewerID == note.userId`) は CanSeeNote の semantics
	// と同じく無条件 pass、それ以外は FollowingSnapshot で `note.userId` を
	// follow しているか確認する。snapshot が nil (= anonymous は Init で
	// 弾く設計なので来ない / lookup 未配線) の場合は fail-closed で drop する。
	// public / home / specified は fanout 段で適切に gate 済 (specified は
	// shouldFanoutToFollowers が除外) のためここでは何もしない。
	if !note.userListVisibilityShouldEmit(viewerID, c.ctx.FollowingSnapshot()) {
		return
	}
	// per-member withReplies gate (#2020)。snapshot 配線時のみ適用。投稿者の
	// withReplies を mu 下で 1 件 lookup してから gate に渡す (#2051)。
	if c.withRepliesByUser != nil {
		authorID := note.userID()
		c.mu.RLock()
		authorWithReplies := c.withRepliesByUser[authorID]
		c.mu.RUnlock()
		if !note.userListReplyShouldEmit(viewerID, authorWithReplies, c.ctx.FollowingSnapshot()) {
			return
		}
	}
	// 埋め込みを隠し、pure renote の renote.myReaction を viewer 毎に inject する
	// (#1536 / #2058)。書き換えが要らなければ元の bytes を送る。
	_ = c.ctx.Send("note", note.message(note.forViewer(c.ctx, viewerID)))
}

// applyMembershipEvent live-updates the withReplies snapshot on membership
// events (#2051):
//   - userAdded: body は UserLite (id のみ、withReplies を持たない) なので新規 member は
//     withReplies=false default で追加 (upstream の membership 作成時 default と一致)。
//   - userUpdated: update-membership による withReplies 変更と、インポートで足した member の
//     withReplies (#4664) を body の値で反映。
//   - userRemoved: snapshot から除去。
//
// upstream user-list.ts は変更の event のたびに一覧を読み直すが、mk-go は event の
// 中身を当てるだけで済ませる。
func (c *UserListChannel) applyMembershipEvent(eventType string, body json.RawMessage) {
	if c.withRepliesByUser == nil {
		return // gate 未配線時は snapshot を保持しない
	}
	var u struct {
		ID          string `json:"id"`
		WithReplies bool   `json:"withReplies"`
	}
	if json.Unmarshal(body, &u) != nil || u.ID == "" {
		return
	}
	change := listMembershipChange{userID: u.ID}
	switch eventType {
	case "userAdded":
		// UserLite body は withReplies を持たない (新規 default false)
	case "userUpdated":
		change.withReplies = u.WithReplies // body の withReplies を反映 (#2051)
	case "userRemoved":
		change.removed = true
	default:
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	change.applyTo(c.withRepliesByUser)
	if c.eventsWhileLoading != nil {
		c.eventsWhileLoading = append(c.eventsWhileLoading, change)
	}
}

func (c *UserListChannel) OnClientMessage(string, json.RawMessage) {}

func (c *UserListChannel) Dispose() {
	c.mu.Lock()
	c.disposed = true
	if c.reloadTimer != nil {
		c.reloadTimer.Stop()
	}
	c.mu.Unlock()
	if c.topic != "" {
		c.ctx.Unsubscribe(c.topic)
	}
	if c.streamTopic != "" {
		c.ctx.Unsubscribe(c.streamTopic)
	}
}

// userListVisibilityPayload は userList channel の visibility gate が
// 参照する最小 fields。`visibility` と `userId` (author) があれば判定できる。
type userListVisibilityPayload struct {
	UserID     string `json:"userId"`
	Visibility string `json:"visibility"`
}

// userListReplyPayload は reply gate が参照する最小 fields。
type userListReplyPayload struct {
	UserID string               `json:"userId"`
	Reply  *userListReplyTarget `json:"reply"`
}

// userListReplyTarget is the embedded `note.reply` with what the user list
// channel needs to tell whether the viewer can see it (upstream
// Channel.isNoteVisibleForMe).
type userListReplyTarget struct {
	UserID         string   `json:"userId"`
	Visibility     string   `json:"visibility"`
	VisibleUserIDs []string `json:"visibleUserIds"`
	Mentions       []string `json:"mentions"`
	// Reply は返信先の返信先。本家の判定 (「自分の投稿への返信」) と同じ形で見るが、
	// 埋め込みは返信先までなので (internal/entity の packNoteAtDepth)、今は届かない。
	Reply *struct {
		UserID string `json:"userId"`
	} `json:"reply"`
}

// userListReplyShouldEmit applies upstream user-list.ts の返信の判定
// (2026.11.1、#18166):
//   - 「接続主への返信」「接続主の返信」「投稿者の自分への返信」は、投稿者の
//     withReplies にかかわらず pass。
//   - それ以外は、投稿者 (note.userId) の withReplies が有効で、かつ返信先が
//     接続主に見える (userListReplyVisible) ときだけ pass。
//
// reply でない note / parse 失敗は pass (visibility gate 側で fail-closed 済)。
// authorWithReplies は投稿者の membership withReplies (呼び出し側で lookup 済)。
func userListReplyShouldEmit(payload []byte, viewerID string, authorWithReplies bool, following map[string]bool) bool {
	var note userListReplyPayload
	if err := decodeStreamPayload(payload, &note); err != nil || note.Reply == nil {
		return true
	}
	return userListReplyAllows(&note, viewerID, authorWithReplies, following)
}

// userListReplyAllows is the decision of userListReplyShouldEmit over an
// already decoded note whose Reply is non-nil.
func userListReplyAllows(note *userListReplyPayload, viewerID string, authorWithReplies bool, following map[string]bool) bool {
	// リストのチャンネルは未ログインでは購読できない (Init で断る)。viewerID が空のまま
	// 来たら、返信先の userId が欠けた埋め込みと「接続主への返信」を取り違えないよう、
	// 例外を当てない。
	if viewerID != "" && (note.Reply.UserID == viewerID || note.UserID == viewerID || note.Reply.UserID == note.UserID) {
		return true
	}
	if !authorWithReplies {
		return false
	}
	return userListReplyVisible(note.Reply, viewerID, following)
}

// userListReplyVisible reports whether the viewer can see the reply target,
// in the shape of upstream Channel.isNoteVisibleForMe: a specified note needs
// the viewer in visibleUserIds, a followers note needs the viewer to follow
// its author, be its author, be replied to by it, or be mentioned in it.
//
// following は接続主のフォローの一覧。nil (取れなかった) なら followers の返信先は
// 見えないものとして落とす。
func userListReplyVisible(r *userListReplyTarget, viewerID string, following map[string]bool) bool {
	switch r.Visibility {
	case "specified":
		if viewerID == "" {
			return false
		}
		return viewerID == r.UserID || slices.Contains(r.VisibleUserIDs, viewerID)
	case "followers":
		if viewerID == "" {
			return false
		}
		if viewerID == r.UserID || (r.Reply != nil && r.Reply.UserID == viewerID) || slices.Contains(r.Mentions, viewerID) {
			return true
		}
		if following == nil {
			return false
		}
		_, follows := following[r.UserID]
		return follows
	}
	return true
}

// userListVisibilityShouldEmit returns false when a `followers` visibility note
// is being delivered to a viewer who does not follow the author (and is not the
// author themselves). For `public` / `home` / `specified` payloads it returns
// true unconditionally — fanout already filters those (specified is excluded by
// shouldFanoutToFollowers, public / home reach every list member by design).
//
// Defensive behaviour:
//   - payload parse 失敗 → conservative に drop (= 既存 reply gate と逆の方針
//     だが、visibility 不明 note は IDOR fail-closed が安全)。
//   - snapshot=nil + viewer ≠ author → drop (anonymous は Init で弾くが、
//     followingSnapshot lookup が未配線 / 取得失敗で nil 返却の場合に備える)。
func userListVisibilityShouldEmit(payload []byte, viewerID string, snap map[string]bool) bool {
	var note userListVisibilityPayload
	if err := decodeStreamPayload(payload, &note); err != nil {
		return false
	}
	return userListVisibilityAllows(note, viewerID, snap)
}

// userListVisibilityAllows is the decision of userListVisibilityShouldEmit over
// an already decoded note.
func userListVisibilityAllows(note userListVisibilityPayload, viewerID string, snap map[string]bool) bool {
	if note.Visibility != "followers" {
		return true
	}
	if viewerID == "" {
		return false
	}
	if note.UserID == viewerID {
		return true
	}
	if snap == nil {
		return false
	}
	_, follows := snap[note.UserID]
	return follows
}

package stream

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/elythia-network/elythia/internal/core/role"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/gorilla/websocket"
)

// HardMuteRulesLookup returns the persisted hardMutedWords (raw jsonb) for
// the given user, or nil when the lookup fails / user has no rules. The
// streaming Manager calls this once at connection setup so timeline channels
// can drop matching notes per-publish (#787).
type HardMuteRulesLookup interface {
	HardMutedWordsForUser(userID string) []byte
}

// FollowingSnapshotLookup returns a map of `followeeID -> withReplies` for the
// given user. Used by the streaming Manager to snapshot the viewer's followee
// list at connection setup so timeline channels can gate reply notes per
// upstream Misskey の `this.following[note.userId]?.withReplies` semantics
// (#1063)。lookup 失敗 / anonymous は nil を返す。snapshot は接続確立時に
// 1 回 fetch し、以降は follow / unfollow / フォロー承認、および block が
// follow を解除したときに `RelationReloadTopic` から取り直す (#2400)。
type FollowingSnapshotLookup interface {
	FollowingSnapshotForUser(userID string) map[string]bool
}

// Manager owns the set of live streaming connections. Channel registry と
// PubSub bus を握り、各 connection に Dispatcher を割り当てて pubsub →
// channel のルーティングを行う。
type Manager struct {
	mu              sync.RWMutex
	conns           map[string]*Connection
	nextID          atomic.Uint64
	registry        *Registry
	bus             PubSubBus
	notifReader     NotificationReader
	hardMute        HardMuteRulesLookup
	followingLookup FollowingSnapshotLookup
	muteBlockLookup MuteBlockSnapshotLookup
	noteVisibility  NoteVisibilityChecker
	policyProvider  role.PolicyProvider
	ugcVisibility   UGCVisibilityLookup
	lastActive      LastActiveRecorder
	// lastActiveEvery は接続中に lastActiveDate を更新する間隔。0 以下なら既定値
	// (lastActiveInterval) を使う。テストが 5 分を待たずに ticker の経路を通すため。
	lastActiveEvery time.Duration

	// revokeSettle は失効 event を受けてから実際に接続を閉じるまでの猶予。
	// 0 以下なら既定値 (defaultRevokeSettle) を使う。stream_revoke.go 参照。
	revokeSettle time.Duration
	// revokeRecheck は 1 回目の閉じ処理から 2 回目までの間隔 (0 以下なら既定値)。
	// revokeObservers は失効 event を受けた直後に呼ぶ callback (tokenCache の
	// 無効化)。どちらも stream_revoke.go 参照。起動時に配線し、event の処理は
	// 別 goroutine で読むので revokeMu で守る。
	revokeMu        sync.RWMutex
	revokeRecheck   time.Duration
	revokeObservers []func(userID string)

	// **bus の解除は名前ではなくハンドルで行う** (#H-4)。Manager が張る
	// プロセス唯一の購読も、名前で閉じると同名トピックを購読している接続を
	// 巻き込むため。
	busCancelMu sync.Mutex
	busCancels  map[string]func()

	// closing は CloseAll が呼ばれた印。以後に Accept した接続はすぐ閉じる。
	// メンテナンスに入るとき (#3463)、ハンドラーを差し替える前に upgrade を
	// 終えていた接続が、CloseAll の後に登録されて残るのを防ぐ。
	closing atomic.Bool
}

// ServiceRestartCloseCode is the WebSocket close code (1012, Service Restart)
// CloseAll sends when the server stops a generation.
const ServiceRestartCloseCode = 1012

// LastActiveRecorder bumps a user's `lastActiveDate`. upstream の
// StreamingApiServerService は WebSocket 接続時と 5 分ごとにこれを呼ぶ。
// 「オンライン」の定義が WebSocket 接続なので、REST リクエストでは更新しない。
//
// hibernated reports whether the connecting user was hibernated when the
// connection was accepted; only then does the recorder wake the user (#4270).
type LastActiveRecorder interface {
	RecordActive(userID string, hibernated bool)
}

// lastActiveInterval mirrors upstream の setInterval(1000 * 60 * 5)。
const lastActiveInterval = 5 * time.Minute

// SetLastActiveRecorder wires the recorder used to bump lastActiveDate while a
// WebSocket connection is alive. nil keeps the column untouched.
func (m *Manager) SetLastActiveRecorder(r LastActiveRecorder) {
	m.lastActive = r
}

// trackLastActive bumps lastActiveDate on connect and every 5 minutes until the
// returned stop func is called. 匿名接続 / 未配線では no-op。
func (m *Manager) trackLastActive(user *model.User) (stop func()) {
	if m.lastActive == nil || user == nil {
		return func() {}
	}
	// 休眠の印は接続を受けた時点の行で決め、5 分ごとの更新でもそれを使う。本家の
	// StreamingApiServerService も接続時の user を持ったまま updateLastActiveDate を
	// 呼び、その行の isHibernated で起こすかどうかを分ける。休眠していない利用者に
	// 休眠の解除の文を流しても 0 行に当たるだけなので、流さない (#4270)。印が立って
	// いた接続では、解除に失敗しても 5 分ごとにやり直す (外せた後は 0 行に当たる)。
	// 5 分ごとに DB から引き直さないのは、本家と同じ形にし、往復を増やさないため
	hibernated := user.IsHibernated
	m.lastActive.RecordActive(user.ID, hibernated)
	every := m.lastActiveEvery
	if every <= 0 {
		every = lastActiveInterval
	}
	ticker := time.NewTicker(every)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-ticker.C:
				m.lastActive.RecordActive(user.ID, hibernated)
			case <-done:
				return
			}
		}
	}()
	return func() {
		ticker.Stop()
		close(done)
	}
}

// NewManager constructs a Manager with no live connections. registry / bus が
// nil でも動作する (channel framework を一切使わないテスト用)。
//
// The remaining arguments are the per-publish filters, all read at connection
// setup or per event:
//
//   - hardMute returns the viewer's persisted hardMutedWords (#787)
//   - muteBlock returns the viewer's mute/block snapshot (muting / blocking-me
//     / renote-muting / muted-instances / muting-channels), which the main /
//     notifications channels use to gate notification / mention delivery
//     (#1711)
//   - policyProvider lets timeline channels gate ltlAvailable / gtlAvailable
//     at connect time (#1942)
//   - ugcVisibility is the live meta.ugcVisibilityForVisitor lookup for
//     anonymous connections on note channels and noteUpdated events (upstream
//     NoteStreamingHidingService / Connection)
//
// **どれも nil だと fail-open。** ハードミュート、ミュート/ブロック、ltl/gtl の
// 可視性 gate、匿名接続への visitor policy が黙って素通しになる。以前は setter で
// 入れ、入れ忘れを起動時の検査 (#2683) が見ていた。渡し忘れをコンパイルで落とす
// ため、構築子の必須の引数で受ける (#3827)。nil を渡したテストでは filter が掛から
// ない (旧挙動)。
//
// **`SetFollowingSnapshotLookup` と `SetNoteVisibilityChecker` は対象外 (setter のまま)。**
// `SetNoteVisibilityChecker` は未配線で全 subNote を拒否する = 素直に
// fail-closed (`dispatcher.go` の `if d.noteVisibility == nil { return }`)。
// `SetFollowingSnapshotLookup` は**支配的には fail-closed**
// (`channels/note_filter.go` の `followsFromSnap` / `renotedReplyVisibleTo` /
// `streamNoteVisibleForViewer`、`channels/user_list.go` の
// `userListVisibilityShouldEmit` はいずれも `snap == nil` で落とす) だが、**1 経路だけ緩む**: `replyShouldEmit` の
// home / hybrid では `followee.withReplies` が false 扱いになる結果、
// mention hatch (#1195) を通って 1 通余分に流れうる。reply embed 自体は
// `hideEmbeds` が別 gate で blank 化するので実害は軽微と判断して対象外にした
// (#2683 review M-1 / round 2 M-2)。**この判断を変えるならここも直すこと。**
func NewManager(registry *Registry, bus PubSubBus, hardMute HardMuteRulesLookup, muteBlock MuteBlockSnapshotLookup,
	policyProvider role.PolicyProvider, ugcVisibility UGCVisibilityLookup) *Manager {
	return &Manager{
		conns:           make(map[string]*Connection),
		registry:        registry,
		bus:             bus,
		hardMute:        hardMute,
		muteBlockLookup: muteBlock,
		policyProvider:  policyProvider,
		ugcVisibility:   ugcVisibility,
	}
}

// SetNotificationReader wires a NotificationReader so readNotification
// messages from clients are handled.
func (m *Manager) SetNotificationReader(nr NotificationReader) {
	m.notifReader = nr
}

// SetFollowingSnapshotLookup wires a lookup that returns the viewer's followee
// map (followeeID -> withReplies). Called at connection setup so timeline
// channels can apply upstream Misskey の reply gate (#1063). nil disables
// the per-publish followee gate and channels fall back to the 3 escape
// hatches only.
func (m *Manager) SetFollowingSnapshotLookup(l FollowingSnapshotLookup) {
	m.followingLookup = l
}

// SetNoteVisibilityChecker wires a NoteVisibilityChecker so per-connection
// Dispatcher can refuse subNote subscriptions to non-visible notes
// (#1460 IDOR fix)。未配線時は fail-closed で全 subNote が subscribe しない
// (= production の internal/server/wiring_streaming.go は必ず wire する、notifications #1444 と同 doctrine)。
func (m *Manager) SetNoteVisibilityChecker(c NoteVisibilityChecker) {
	m.noteVisibility = c
}

// UGCVisibilityLookup returns the current meta.ugcVisibilityForVisitor. It is
// called per event for anonymous connections, so it must be cheap (backed by
// the cached meta repository) and must reflect admin changes without a
// restart.
type UGCVisibilityLookup func() string

// Accept implements api/streaming.ConnectionAcceptor. *websocket.Conn から
// Connection を組み立て、Dispatcher 経由で channel framework に橋渡しする。
//
// credential は認証に使った資格情報の鍵 (internal/misc/credkey)。匿名は ""。
// 失効 (RevokeStreams) 時に対象の接続を特定するために保持する。
func (m *Manager) Accept(ws *websocket.Conn, user *model.User, scopes []string, credential string) {
	id := m.allocateID()
	c := NewConnection(id, user, ws)
	c.SetCredential(credential)
	// scope 制限のある接続 (app access_token) だけ attach する。nil のままだと
	// HasPermission が全許可になるので、**channel の RequiredPermission が
	// 効くのはここを通ったときだけ**。
	if scopes != nil {
		c.SetPermissions(scopes)
	}
	if m.policyProvider != nil {
		// timeline channel の ltlAvailable / gtlAvailable gate 用に role policy を
		// 接続確立時に 1 回 fetch (#1942)。anon (user==nil) は base policy
		// (GetUserPolicies("")) を引く (upstream getUserPolicies(null) 相当)。
		uid := ""
		if user != nil {
			uid = user.ID
		}
		c.SetPolicies(m.policyProvider.GetUserPolicies(uid))
	}
	dispatcher := NewDispatcher(c, m.registry, m.bus)
	if m.notifReader != nil {
		dispatcher.SetNotificationReader(m.notifReader)
	}
	if m.noteVisibility != nil {
		dispatcher.SetNoteVisibilityChecker(m.noteVisibility)
	}
	// 接続時に値を焼き込まず lookup ごと渡す。運営者が管理画面で締めたら、
	// 張りっぱなしの匿名接続にも次の event から効かせるため。
	dispatcher.SetUGCVisibilityLookup(m.ugcVisibility)
	// upstream StreamingApiServerService と同じく、接続中は lastActiveDate を
	// 5 分ごとに更新する (= onlineStatus の source)。
	stopLastActive := m.trackLastActive(user)
	c.SetMessageHandler(dispatcher.HandleClientMessage)
	c.SetCloseHandler(func() {
		stopLastActive()
		dispatcher.CloseAll()
		m.unregister(id)
	})
	m.register(c)
	if m.closing.Load() {
		// CloseAll の後に登録された。register の後で見るので、CloseAll の
		// 一覧の取得と入れ違っても、どちらかで必ず閉じられる。
		c.CloseWithCode(ServiceRestartCloseCode, "server restarting")
	}
	// **登録の後、読み取りの前に読む** (#4580)。登録の前に読むと、読んでから登録する
	// までの間に届いた変更の通知がこの接続を見つけられず、つなぎ直すまで古いままに
	// なる。登録の後なら、読んだ後の変更は必ず通知から取り直される。クライアントの
	// メッセージはStartまで処理しないので、読み終わる前にchannelが動くことは無い。
	m.loadSnapshots(c)
	// Start ブロックするので呼び出し元 goroutine 上で読み続ける。
	c.Start()
}

// loadSnapshots reads the per-viewer filters of a connection that was just
// registered: the hardMutedWords rules (#787), the followees (#1063) and the
// mutes / blocks (#1711). A lookup that fails returns nil, which leaves its
// filter off (hardMute / muteBlock) or passes replies through the escape
// hatches only (following).
func (m *Manager) loadSnapshots(c *Connection) {
	user := c.User()
	if user == nil || c.isClosing() {
		return
	}
	if m.hardMute != nil {
		apply := c.beginHardMuteLoad() // 読む前に始める
		apply(m.hardMute.HardMutedWordsForUser(user.ID))
	}
	if m.followingLookup != nil {
		apply := c.beginFollowingLoad()
		apply(m.followingLookup.FollowingSnapshotForUser(user.ID))
	}
	if m.muteBlockLookup != nil {
		apply := c.beginMuteBlockLoad()
		apply(m.muteBlockLookup.MuteBlockSnapshotForUser(user.ID))
	}
}

// connectionsOf returns the registered connections of userID.
func (m *Manager) connectionsOf(userID string) []*Connection {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var targets []*Connection
	for _, c := range m.conns {
		if u := c.User(); u != nil && u.ID == userID {
			targets = append(targets, c)
		}
	}
	return targets
}

// Count returns the number of currently registered connections. 主にテストと
// 運用メトリクス用。
func (m *Manager) Count() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.conns)
}

// Get returns the connection for id, or nil if not registered.
func (m *Manager) Get(id string) *Connection {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.conns[id]
}

// RefreshHardMuteRules re-fetches userID's hardMutedWords from the wired
// lookup and pushes the result to every active connection owned by that
// user (#791). Called by the wordmute reload subscriber when i/update
// publishes a change.
//
// hardMute lookup が未配線 / userID が空 の場合は no-op。線形 scan だが
// reload 頻度は word mute 編集の瞬間のみで O(N) で十分。
func (m *Manager) RefreshHardMuteRules(userID string) {
	if m.hardMute == nil || userID == "" {
		return
	}
	// lookup と反映は lock 外で行う — Connection の internal mutex があるので
	// thread-safe、Manager の mu は早めに release してデッドロック経路を作らない。
	targets := m.connectionsOf(userID)
	applies := make([]func([]byte), 0, len(targets))
	for _, c := range targets {
		applies = append(applies, c.beginHardMuteLoad())
	}
	if len(applies) == 0 {
		return
	}
	rules := m.hardMute.HardMutedWordsForUser(userID)
	for _, apply := range applies {
		apply(rules)
	}
}

// Shutdown closes every registered connection. サーバー停止時に呼ぶ。
func (m *Manager) Shutdown() {
	// pubsub subscriber goroutine を先に停止して、停止中の connection に
	// reload signal が届かないようにする (#791)。
	m.UnsubscribeWordMuteReload()
	m.UnsubscribeBroadcast()
	m.UnsubscribeStreamRevoke()
	m.mu.Lock()
	conns := make([]*Connection, 0, len(m.conns))
	for _, c := range m.conns {
		conns = append(conns, c)
	}
	m.conns = map[string]*Connection{}
	m.mu.Unlock()
	for _, c := range conns {
		c.Close()
	}
}

// CloseAll stops every process-wide bus subscription the Manager holds, sends
// a close frame with code / reason to every live connection and waits until
// they have all unregistered or ctx is done. Connections accepted afterwards
// are closed the same way. It returns the number of connections still
// registered when it gave up (0 on success).
//
// Shutdown と違い、close frame を送る (Shutdown の Close は送らないので、相手には
// 1006 に見える)。購読も、Shutdown が外していない relation reload を含めて全部外す。
// 本家の Stream は閉じられると再接続するので、メンテナンスを抜けた後に
// クライアントが自分で繋ぎ直す (#3463)。
func (m *Manager) CloseAll(ctx context.Context, code int, reason string) int {
	m.closing.Store(true)
	m.busCancelMu.Lock()
	cancels := make([]func(), 0, len(m.busCancels))
	for topic, cancel := range m.busCancels {
		if cancel != nil {
			cancels = append(cancels, cancel)
		}
		delete(m.busCancels, topic)
	}
	m.busCancelMu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}

	m.mu.RLock()
	conns := make([]*Connection, 0, len(m.conns))
	for _, c := range m.conns {
		conns = append(conns, c)
	}
	m.mu.RUnlock()
	for _, c := range conns {
		c.CloseWithCode(code, reason)
	}

	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		n := m.Count()
		if n == 0 {
			return 0
		}
		select {
		case <-ctx.Done():
			return n
		case <-ticker.C:
		}
	}
}

func (m *Manager) register(c *Connection) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.conns[c.ID()] = c
}

func (m *Manager) unregister(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.conns, id)
}

// allocateID returns a fresh sequential id for a new connection. WebSocket は
// プロセスローカルなので uint64 で十分。
func (m *Manager) allocateID() string {
	n := m.nextID.Add(1)
	return formatID(n)
}

// formatID converts the numeric counter to a short hex string.
func formatID(n uint64) string {
	const digits = "0123456789abcdef"
	if n == 0 {
		return "0"
	}
	var buf [16]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = digits[n&0xf]
		n >>= 4
	}
	return string(buf[i:])
}

// Registry returns the channel registry the manager's dispatchers look
// channels up in. It exists for the server's wiring tests (#3692): the
// channels are registered on a registry the server holds separately, and only
// the manager's own registry shows whether a client can connect to them.
func (m *Manager) Registry() *Registry { return m.registry }

// subscribeManaged registers a process-wide bus handler and remembers how to
// remove it again.
func (m *Manager) subscribeManaged(topic string, handler func([]byte)) {
	if m.bus == nil {
		return
	}
	cancel := m.bus.Subscribe(topic, handler)
	m.busCancelMu.Lock()
	if m.busCancels == nil {
		m.busCancels = map[string]func(){}
	}
	// 二重購読になったら古い方を外す (再入は想定していないが、残すと漏れる)。
	if old, ok := m.busCancels[topic]; ok && old != nil {
		m.busCancelMu.Unlock()
		old()
		m.busCancelMu.Lock()
	}
	m.busCancels[topic] = cancel
	m.busCancelMu.Unlock()
}

// unsubscribeManaged removes the handler registered by subscribeManaged.
func (m *Manager) unsubscribeManaged(topic string) {
	m.busCancelMu.Lock()
	cancel, ok := m.busCancels[topic]
	delete(m.busCancels, topic)
	m.busCancelMu.Unlock()
	if ok && cancel != nil {
		cancel()
	}
}

package transfer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	coreblocking "github.com/elythia-network/elythia/internal/core/blocking"
	corefederation "github.com/elythia-network/elythia/internal/core/federation"
	corefollowing "github.com/elythia-network/elythia/internal/core/following"
	coremuting "github.com/elythia-network/elythia/internal/core/muting"
	"github.com/elythia-network/elythia/internal/core/role"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/idnhost"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"golang.org/x/net/publicsuffix"
)

// RemoteUserResolver fetches a remote user that is not in the database yet
// (WebFinger, then the actor). Implemented by
// core/federation.RemoteUserResolver.
type RemoteUserResolver interface {
	ResolveByUsernameHost(username, host string) (*model.User, error)
}

// ResolveEnqueuer queues one ResolveRequest as its own job.
type ResolveEnqueuer interface {
	EnqueueImportResolve(req ResolveRequest) error
}

// ListProxyFollower makes the proxy account follow remote users added to a
// list, so their notes reach this instance (#1704).
type ListProxyFollower interface {
	EnqueueProxyFollow(remoteUserIDs []string)
}

// ListEventPublisher publishes an event to a list's stream. Implemented by
// stream.UserListStreamPublisher.
type ListEventPublisher interface {
	PublishUserListEvent(listID, eventType string, body any)
}

// ListMemberEvents reports a user added to a list.
type ListMemberEvents interface {
	ListMemberAdded(listID string, member *model.User, withReplies bool)
}

// NewListMemberEvents returns the ListMemberEvents that publishes the same
// events as users/lists/push and users/lists/update-membership.
func NewListMemberEvents(pub ListEventPublisher, packer *entity.Packer) ListMemberEvents {
	return &listMemberEvents{pub: pub, packer: packer}
}

type listMemberEvents struct {
	pub    ListEventPublisher
	packer *entity.Packer
}

func (e *listMemberEvents) ListMemberAdded(listID string, member *model.User, withReplies bool) {
	e.pub.PublishUserListEvent(listID, "userAdded", e.packer.PackUserLite(member))
	// userAdded の body は UserLite で「返信を含める」を持たず、受け手は無効として足す。
	// 有効なら、設定の変更として続けて知らせる。順を逆にすると userAdded が無効へ戻す。
	if withReplies {
		e.pub.PublishUserListEvent(listID, "userUpdated", map[string]any{
			"id":          member.ID,
			"withReplies": true,
		})
	}
}

// PolicyReader reads a user's effective role policies.
type PolicyReader interface {
	GetUserPolicies(userID string) map[string]any
}

// ResolveRequest is one import row whose remote user was not in the
// database. It is applied later by ResolveAndApply.
type ResolveRequest struct {
	UserID      string
	Type        string
	Username    string
	Host        string
	ListID      string
	WithReplies bool
	// QueuedAt is when the row was queued. It bounds how long the row is put
	// back while its domain is remembered as timed out (resolveMaxAge). The
	// zero time means no bound.
	QueuedAt time.Time
}

// ErrPermanent marks a ResolveAndApply failure that will not change when the
// same request is tried again.
var ErrPermanent = errors.New("transfer: permanent import failure")

// errNoSuchUser is a row whose local user does not exist.
var errNoSuchUser = errors.New("no such user")

// errSelf is a row that points at the importing user.
var errSelf = errors.New("target is the importing user")

// errAlreadyApplied is a row whose relation already exists.
var errAlreadyApplied = errors.New("already applied")

// errListFull is a list row whose list already has userEachUserListsLimit
// members.
var errListFull = errors.New("the list has reached userEachUserListsLimit")

// HostBackoffError is returned without a request while the registrable
// domain of the host timed out recently (hostTimeouts). The job should be
// put back until Until without using up an attempt.
type HostBackoffError struct {
	Host  string
	Until time.Time
}

func (e *HostBackoffError) Error() string {
	return fmt.Sprintf("the domain of %s timed out recently; waiting until %s", e.Host, e.Until.Format(time.RFC3339))
}

// hostTimeoutTTL is how long a domain that timed out is skipped.
//
// 応答しないホスト (パケットを捨てる) は 1 件ごとに WebFinger の timeout まで
// worker を握る。同じドメインの acct を何千行も並べたファイルで relationship の
// worker がふさがらないよう、時間切れになったドメインを覚え、その間のジョブは
// 問い合わせずに、試行を使わずに後へ回す (HostBackoffError)。
const hostTimeoutTTL = 10 * time.Minute

// resolveMaxAge bounds how long a queued row may keep being put back while
// its domain is remembered as timed out. Past it, the row is dropped.
//
// 後へ回すのは試行を使わないので、相手が落ち続けている間は回り続ける。ジョブが
// 永久に残らないよう、積んでからの時間で打ち切る。
const resolveMaxAge = 24 * time.Hour

// hostTimeoutsMax caps how many domains are remembered.
const hostTimeoutsMax = 10000

// hostTimeouts remembers registrable domains whose resolution timed out
// recently. It is per process.
//
// キーはホストではなく登録できるドメイン (eTLD+1) にする。ワイルドカードの DNS で
// サブドメインを 1 行ずつ変えたファイルでも、1 つのドメインとして覚える。同じ
// ドメインの別のサーバーも、覚えている間は後へ回る。応答しない行が少なければ数十分
// 遅れるだけだが、同じドメインで応答しない行が大量に積まれていると覚え直しが続き、
// 別のサーバーの行も 24 時間 (resolveMaxAge) で捨てられることがある。
type hostTimeouts struct {
	mu    sync.Mutex
	until map[string]time.Time
	now   func() time.Time
}

// timeoutKey is the registrable domain of host (without a port), or host
// itself when it has none (an IP address, a single label).
func timeoutKey(host string) string {
	h := host
	if hp, _, err := net.SplitHostPort(host); err == nil {
		h = hp
	}
	// IP アドレスは EffectiveTLDPlusOne がエラーを返すので、アドレスそのものが
	// キーになる (x/net v0.64.0 で確かめた。TestResolveAndApply_IPHostsAreRememberedAlone)。
	if d, err := publicsuffix.EffectiveTLDPlusOne(h); err == nil {
		return d
	}
	return strings.Trim(h, "[]")
}

// blockedUntil returns when the domain of host may be asked again, or the
// zero time when it is not remembered.
func (h *hostTimeouts) blockedUntil(host string) time.Time {
	key := timeoutKey(host)
	h.mu.Lock()
	defer h.mu.Unlock()
	t, ok := h.until[key]
	if !ok {
		return time.Time{}
	}
	if h.now().Before(t) {
		return t
	}
	delete(h.until, key)
	return time.Time{}
}

func (h *hostTimeouts) remember(host string) {
	key := timeoutKey(host)
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	if h.until == nil {
		h.until = make(map[string]time.Time)
	}
	if len(h.until) >= hostTimeoutsMax {
		for k, t := range h.until {
			if !now.Before(t) {
				delete(h.until, k)
			}
		}
		// 期限内のドメインで埋まっているときは覚えない (覚えなくても正しさは変わらず、
		// 問い合わせが減らないだけ)。
		if len(h.until) >= hostTimeoutsMax {
			return
		}
	}
	h.until[key] = now.Add(hostTimeoutTTL)
}

// isTimeout reports whether err is a network timeout talking to the remote
// server (as opposed to a refused connection or an HTTP answer, which come
// back quickly).
//
// 外向きの HTTP の失敗 (*url.Error) の時間切れだけを見る。context.DeadlineExceeded
// も net.Error の Timeout を満たすが、こちら側の DB の時間切れでも返るので、
// 相手のドメインを覚える理由にならない。
func isTimeout(err error) bool {
	var ue *url.Error
	return errors.As(err, &ue) && ue.Timeout()
}

// acctRef is a remote acct to resolve, with the host in punycode.
type acctRef struct {
	username string
	host     string
}

// lookupTarget finds the user an import row points at.
//
// It returns the user when it is in the database. A remote acct that is not
// in the database comes back as acctRef when remote resolution is wired, so
// the caller can queue it. Everything else is an error (the row is skipped).
func (i *Importer) lookupTarget(acct string) (*model.User, *acctRef, error) {
	username, host, err := parseAcct(acct)
	if err != nil {
		return nil, nil, err
	}
	// 自ホストの判定は両辺を punycode にしてから比べる。設定の host と行の host の
	// どちらかが Unicode の IDN で書かれていても、ローカルとして引く。
	if host != nil && i.deps.SelfHost != "" && idnhost.Puny(*host) == idnhost.Puny(i.deps.SelfHost) {
		host = nil
	}
	u, err := i.deps.UserRepo.FindByUsernameLower(username, host)
	if err == nil && u != nil {
		return u, nil, nil
	}
	if err != nil && !repository.IsNotFound(err) {
		return nil, nil, fmt.Errorf("find user: %w", err)
	}
	if host == nil || i.deps.Resolver == nil || i.deps.ResolveQueue == nil {
		return nil, nil, errNoSuchUser
	}
	return nil, &acctRef{username: username, host: idnhost.Puny(*host)}, nil
}

// deferResolve queues req once per import: a later row with the same type,
// list and acct is counted as skipped.
func (i *Importer) deferResolve(res *ImportResult, seen map[string]struct{}, req ResolveRequest) {
	key := req.Type + "\x00" + req.ListID + "\x00" + req.Username + "@" + req.Host
	if _, dup := seen[key]; dup {
		res.Skipped++
		return
	}
	seen[key] = struct{}{}
	req.QueuedAt = i.timeouts.now()
	if err := i.deps.ResolveQueue.EnqueueImportResolve(req); err != nil {
		res.Skipped++
		logSkip(req.Type, req.Username+"@"+req.Host, fmt.Errorf("enqueue resolve: %w", err))
		return
	}
	res.Deferred++
}

// ResolveAndApply resolves the remote user of a queued import row and
// applies the row (follow, block, mute or list membership).
//
// A failure that will not change on another try is wrapped with
// ErrPermanent; any other error is transient. A relation that already exists
// is a success.
//
// 取り込めた後の適用の失敗は、DB にいた行を同期で処理するときと同じく再試行しない
// (同期の側も行を飛ばして続ける)。取り込みの失敗だけを、恒久的か一時的かで分ける。
func (i *Importer) ResolveAndApply(_ context.Context, req ResolveRequest) error {
	if req.UserID == "" || req.Username == "" || req.Host == "" {
		return fmt.Errorf("import resolve: userId, username and host are required: %w", ErrPermanent)
	}
	switch req.Type {
	case ImportFollowing, ImportBlocking, ImportMuting, ImportUserLists:
	default:
		return fmt.Errorf("import resolve: %w: %s: %w", ErrUnsupportedType, req.Type, ErrPermanent)
	}
	if i.deps.Resolver == nil {
		return fmt.Errorf("import resolve: resolver not configured: %w", ErrPermanent)
	}
	user, err := i.deps.UserRepo.FindByID(req.UserID)
	if err != nil {
		if repository.IsNotFound(err) {
			return fmt.Errorf("import resolve: user %s: %w", req.UserID, ErrPermanent)
		}
		return fmt.Errorf("import resolve: find user: %w", err)
	}
	if user.IsDeleted {
		return fmt.Errorf("import resolve: user %s is deleted: %w", req.UserID, ErrPermanent)
	}
	acct := req.Username + "@" + req.Host
	// 積んだ後に、同じ相手が別のジョブや受信で DB に入っていれば、問い合わせずに
	// 使う (本家 resolveUser も DB を先に引く)。相手が落ちている間でも適用できる。
	target, err := i.deps.UserRepo.FindByUsernameLower(req.Username, &req.Host)
	if err == nil && target != nil {
		return i.applyQueued(user, req, acct, target)
	}
	if err != nil && !repository.IsNotFound(err) {
		return fmt.Errorf("import resolve %s: find user: %w", acct, err)
	}
	if until := i.timeouts.blockedUntil(req.Host); !until.IsZero() {
		if !req.QueuedAt.IsZero() && i.timeouts.now().Sub(req.QueuedAt) > resolveMaxAge {
			logSkip(req.Type, acct, fmt.Errorf("the domain kept timing out for %s", resolveMaxAge))
			return fmt.Errorf("import resolve %s: the domain kept timing out: %w", acct, ErrPermanent)
		}
		return &HostBackoffError{Host: req.Host, Until: until}
	}
	target, err = i.deps.Resolver.ResolveByUsernameHost(req.Username, req.Host)
	if err != nil && isTimeout(err) {
		i.timeouts.remember(req.Host)
	}
	if err != nil {
		if corefederation.IsPermanentRemoteUserResolveError(err) {
			logSkip(req.Type, acct, err)
			return fmt.Errorf("import resolve %s: %w: %w", acct, err, ErrPermanent)
		}
		return fmt.Errorf("import resolve %s: %w", acct, err)
	}
	if target == nil {
		logSkip(req.Type, acct, errNoSuchUser)
		return fmt.Errorf("import resolve %s: %w: %w", acct, errNoSuchUser, ErrPermanent)
	}
	return i.applyQueued(user, req, acct, target)
}

// applyQueued applies a queued row to its resolved target.
func (i *Importer) applyQueued(user *model.User, req ResolveRequest, acct string, target *model.User) error {
	err := i.apply(user, req.Type, req.ListID, target, req.WithReplies)
	switch {
	case err == nil, errors.Is(err, errAlreadyApplied), errors.Is(err, errSelf):
		return nil
	default:
		logSkip(req.Type, acct, err)
		return fmt.Errorf("import resolve %s: %w: %w", acct, err, ErrPermanent)
	}
}

// apply applies one import row to user. errSelf and errAlreadyApplied mean
// nothing was changed.
func (i *Importer) apply(user *model.User, importType, listID string, target *model.User, withReplies bool) error {
	// 自分自身は、リスト以外では飛ばす (本家も同じ。リストには自分を入れられる)。
	if target.ID == user.ID && importType != ImportUserLists {
		return errSelf
	}
	switch importType {
	case ImportFollowing:
		if i.deps.Following == nil {
			return errors.New("following service not configured")
		}
		// 本家 ImportFollowingProcessorService は silent: true でフォローを積む
		// (取り込んだ件数だけ本人の main stream と Webhook に follow を出さない)。
		_, err := i.deps.Following.Follow(user.ID, target.ID, FollowOptions{WithReplies: withReplies, Silent: true})
		if errors.Is(err, corefollowing.ErrAlreadyFollowing) || errors.Is(err, corefollowing.ErrAlreadyRequested) {
			return fmt.Errorf("%w: %w", errAlreadyApplied, err)
		}
		return err
	case ImportBlocking:
		if i.deps.Blocking == nil {
			return errors.New("blocking service not configured")
		}
		_, err := i.deps.Blocking.BlockSilent(user.ID, target.ID)
		if errors.Is(err, coreblocking.ErrAlreadyBlocking) {
			return fmt.Errorf("%w: %w", errAlreadyApplied, err)
		}
		return err
	case ImportMuting:
		if i.deps.Muting == nil {
			return errors.New("muting service not configured")
		}
		// 本家と同様に ExpiresAt は nil (無期限) で作成する。
		_, err := i.deps.Muting.Mute(user.ID, target.ID, nil)
		if errors.Is(err, coremuting.ErrAlreadyMuting) {
			return fmt.Errorf("%w: %w", errAlreadyApplied, err)
		}
		return err
	case ImportUserLists:
		return i.addListMember(user, listID, target, withReplies)
	default:
		return fmt.Errorf("%w: %s", ErrUnsupportedType, importType)
	}
}

// addListMember adds target to the list, as upstream
// UserListService.addMember does from the import: the owner is recorded on
// the membership, withReplies is kept, the open list timelines are told,
// and a remote member is followed by the proxy account.
func (i *Importer) addListMember(owner *model.User, listID string, target *model.User, withReplies bool) error {
	if listID == "" {
		return errors.New("list id is required")
	}
	// 本家 UserListService.addMember と同じく、持ち主のポリシーの人数の上限で止める
	// (users/lists/push と同じ判定。負の値は 1 人も入れられない)。
	if i.deps.Policies != nil {
		if limit, ok := role.PolicyNumber(i.deps.Policies.GetUserPolicies(owner.ID)["userEachUserListsLimit"]); ok {
			count, err := i.deps.UserListRepo.CountMembers(listID)
			if err != nil {
				return fmt.Errorf("count list members: %w", err)
			}
			if count >= int64(limit) {
				return errListFull
			}
		}
	}
	m := &model.UserListMembership{
		ID:             i.deps.IDGen.Generate(time.Now()),
		UserListID:     listID,
		UserID:         target.ID,
		WithReplies:    withReplies,
		UserListUserID: &owner.ID,
	}
	if err := i.deps.UserListRepo.AddMember(m); err != nil {
		if errors.Is(err, repository.ErrUserListDuplicateMember) {
			return fmt.Errorf("%w: %w", errAlreadyApplied, err)
		}
		return err
	}
	// 開いているリストのタイムラインに反映する。インポートは裏のジョブで進むので、
	// その間にリストを開いていることがある (#4664)。書いてから知らせるまでに
	// 設定を変えられると古い値で上書きするので、間に他の処理を挟まない。
	if i.deps.ListEvents != nil {
		i.deps.ListEvents.ListMemberAdded(listID, target, withReplies)
	}
	if !target.IsLocal() && i.deps.ListProxyFollow != nil {
		i.deps.ListProxyFollow.EnqueueProxyFollow([]string{target.ID})
	}
	return nil
}

// logApplyResult counts the outcome of apply on res and logs a skip.
func logApplyResult(res *ImportResult, importType, acct string, err error) {
	switch {
	case err == nil:
		res.Applied++
	case errors.Is(err, errSelf), errors.Is(err, errAlreadyApplied):
		res.Skipped++
	default:
		res.Skipped++
		logSkip(importType, acct, err)
	}
}

// withRepliesField reads an optional `withReplies=bool` among the
// comma-separated fields after the ones a row starts with.
func withRepliesField(fields []string) (bool, bool) {
	for _, kv := range fields {
		k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if !ok {
			continue
		}
		if k == "withReplies" {
			return v == "true", true
		}
	}
	return false, false
}

// logDeferred records how many rows an import handed to resolve jobs.
func logDeferred(importType, userID string, res *ImportResult) {
	if res.Deferred == 0 {
		return
	}
	slog.Info("transfer import: queued remote users to resolve",
		"type", importType, "user", userID, "deferred", res.Deferred)
}

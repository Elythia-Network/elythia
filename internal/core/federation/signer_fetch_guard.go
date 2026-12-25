package federation

import (
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

const (
	// signerFetchPerDomain is how many fetches needed to check signatures may
	// run at once for one registrable domain.
	//
	// 署名を確かめる前の取得は、送り主を確かめられていない要求が起こす。応答の遅い
	// 1 つの相手が inbox の worker (既定 16) を占めないよう、その 1/4 までにする。
	signerFetchPerDomain = 4
	// signerFetchWait is how long a caller waits for a domain that has just
	// become full. 応答の速い相手から知らない actor がまとまって届いたときは、
	// この間に枠が空くので、後回しにしなくて済む。
	signerFetchWait = time.Second
)

// ErrSignerFetchBusy is returned when the domain of a signer already has
// signerFetchPerDomain fetches running.
//
// **ErrLookupUnavailable を包む。** 署名が合わないのではなく確かめられなかった
// だけなので、inbox の worker は活動を捨てずに、間を空けて再試行する。こちらの障害
// ではないので、記録では分けて扱う。
var ErrSignerFetchBusy = fmt.Errorf("%w: too many fetches from the signer's domain in progress", ErrLookupUnavailable)

// signerFetchGuard bounds the concurrent fetches per registrable domain. The
// zero value is ready to use.
type signerFetchGuard struct {
	mu      sync.Mutex
	domains map[string]*signerFetchSlots
}

// signerFetchSlots are the slots of one domain, guarded by signerFetchGuard.mu.
// The entry exists while a slot is in use.
type signerFetchSlots struct {
	used int
	// waiters は枠を待つ呼び出し (先に来た順)。使用中の枠を渡すときに close する。
	// 枠が全部埋まっている間だけ居る。
	waiters []chan struct{}
	// fullSince は最後の枠が埋まった時刻。待つ側は、ここから signerFetchWait を
	// 過ぎたら待たない (応答の遅い相手だと分かった後は、待つ worker を増やさない)。
	fullSince time.Time
}

// acquire takes a slot of domain, waiting until the domain has been full for
// signerFetchWait. ok is false when no slot came free; then release is nil.
func (g *signerFetchGuard) acquire(domain string) (release func(), ok bool) {
	release = func() { g.release(domain) }
	g.mu.Lock()
	s := g.domains[domain]
	if s == nil {
		s = &signerFetchSlots{}
		if g.domains == nil {
			g.domains = make(map[string]*signerFetchSlots)
		}
		g.domains[domain] = s
	}
	if s.used < signerFetchPerDomain {
		s.used++
		// 枠を取るのと同じロックの中で書く。分けると、その間に来た呼び出しが前の
		// 時刻を読み、待たずに諦める。
		if s.used == signerFetchPerDomain {
			s.fullSince = time.Now()
		}
		g.mu.Unlock()
		return release, true
	}
	wait := signerFetchWait - time.Since(s.fullSince)
	if wait <= 0 {
		g.mu.Unlock()
		return nil, false
	}
	granted := make(chan struct{})
	s.waiters = append(s.waiters, granted)
	g.mu.Unlock()

	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-granted:
		return release, true
	case <-t.C:
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if i := slices.Index(s.waiters, granted); i >= 0 {
		s.waiters = slices.Delete(s.waiters, i, i+1)
		return nil, false
	}
	// 時間切れと同時に枠を渡されていた。
	return release, true
}

// release hands the slot to the caller that has waited longest, or frees it.
func (g *signerFetchGuard) release(domain string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.domains[domain]
	if len(s.waiters) > 0 {
		close(s.waiters[0])
		s.waiters = slices.Delete(s.waiters, 0, 1)
		s.fullSince = time.Now()
		return
	}
	s.used--
	if s.used == 0 {
		delete(g.domains, domain)
	}
}

// signerFetchDomain returns the registrable domain of uri's host under the
// ICANN suffixes, or the host itself when there is none (an IP address, a
// single label).
//
// ホストで数えると、サブドメインを変えるだけで別の相手になる。利用者にサブドメインを
// 配る事業者の接尾辞 (公開接尾辞の一覧の PRIVATE の節) も、名前を無料で増やせるので
// 1 つのドメインとして数える。無関係な相手と枠を分け合うことになるが、枠を使うのは
// 初めて知る actor と期限の切れた actor の取得と、検証に失敗した後の鍵の取り直し
// だけ。溢れた活動は再試行されるが、回数には上限がある (inboxJobMaxAttempts) ので、
// 混雑が最後の試行まで続けば失われる。
func signerFetchDomain(uri string) string {
	u, err := url.Parse(uri)
	if err != nil {
		return ""
	}
	host := strings.TrimSuffix(punyHost(strings.ToLower(u.Hostname())), ".")
	if _, err := netip.ParseAddr(host); err == nil {
		return host
	}
	suffix, icann := publicsuffix.PublicSuffix(host)
	for !icann {
		_, parent, ok := strings.Cut(suffix, ".")
		if !ok {
			break
		}
		suffix, icann = publicsuffix.PublicSuffix(parent)
	}
	rest, ok := strings.CutSuffix(host, "."+suffix)
	if !ok {
		return host
	}
	return rest[strings.LastIndexByte(rest, '.')+1:] + "." + suffix
}

// ResolveSigner is ResolveActor for checking a signature: the actor document
// is asked for by a sender that has not been authenticated yet, so the
// fetches are bounded per domain (signerFetchGuard).
//
// 取得の要らない相手 (行があり、期限の内で、鍵もある) は枠を使わない。枠が空かない
// とき、行と鍵のある相手は期限切れでも手元の行で確かめ (ResolveActor も取得に失敗すれば
// 同じ行を返す)、残りを ErrSignerFetchBusy で後回しにする。
//
// 転送された活動の LD-Signature の creator も同じ枠を通る。購読中のリレーが届けた
// ものは ResolveActorViaRelay から入る。
func (r *Resolver) ResolveSigner(uri string) (*model.User, error) {
	return r.resolveSignerWith(uri, r.ResolveActor)
}

// resolveSignerWith is ResolveSigner with the function that fetches the actor.
func (r *Resolver) resolveSignerWith(uri string, resolve func(string) (*model.User, error)) (*model.User, error) {
	known := r.knownSigner(uri)
	noKey := known != nil && r.lacksPublicKey(known.ID)
	if known != nil && !noKey && !r.shouldRefreshActor(known) {
		return known, nil
	}
	release, ok := r.signerFetches.acquire(signerFetchDomain(uri))
	if !ok {
		// 鍵の無い行を返しても確かめられない。LD-Signature の経路には鍵の取り直しが
		// 無く、そのまま捨てられるので、ここで後回しにする。
		if known != nil && !noKey {
			return known, nil
		}
		return nil, ErrSignerFetchBusy
	}
	defer release()
	// 鍵の URL で見つけた actor は、actor の URI で取り直す。鍵の URL のままでは行の
	// 期限が更新されず、取得に失敗したときに手元の行も使えない。
	if known != nil && known.URI != nil {
		uri = *known.URI
	}
	return resolve(uri)
}

// knownSigner returns the stored actor that uri, a keyId without its fragment,
// names, or nil. Lookup errors count as unknown; the resolve that follows
// reports them.
func (r *Resolver) knownSigner(uri string) *model.User {
	if strings.Contains(uri, "#") || r.isSelfHostURI(uri) {
		return nil
	}
	u, err := r.userRepo.FindByURI(uri)
	if err == nil {
		return u
	}
	if !repository.IsNotFound(err) || r.publickeyRepo == nil {
		return nil
	}
	// fragment の無い keyId (`…/main-key` の形) は、actor の URI ではなく鍵の URL
	// なので、保存した鍵の keyId で引く。keyId のホストは、保存するときに持ち主の
	// actor のホストに縛ってある (UserPublickeyRepository.FindByKeyID)。
	pk, err := r.publickeyRepo.FindByKeyID(uri)
	if err != nil {
		return nil
	}
	if u, err = r.userRepo.FindByID(pk.UserID); err != nil {
		return nil
	}
	return u
}

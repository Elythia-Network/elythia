package federation

import (
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// keyRefetchInterval is how long a refetch of one actor's public key after a
// failed signature check is not repeated (#4437).
const keyRefetchInterval = keyFetchBackoff

// keyRefetchGuard bounds the refetches of public keys after failed signature
// checks: one fetch at a time per actor, and one per keyRefetchInterval.
type keyRefetchGuard struct {
	group singleflight.Group
	mu    sync.Mutex
	last  map[string]keyRefetch // actor id -> the last refetch
	// lastSweep is when pruneLocked last walked last.
	lastSweep time.Time
}

// keyRefetch is the last refetch of one actor's key.
type keyRefetch struct {
	at time.Time
	ok bool // the actor document was fetched and its keys stored
	// fetching は取得の途中の印。
	fetching bool
}

// RefetchPublicKey fetches the actor document at actorURI again and stores its
// public keys, after a signature of actorID failed to verify with the stored
// key (#4437). It reports whether the key may have changed since, that is,
// whether verifying again is worth it.
//
// **相手が鍵を作り直すと、こちらの鍵は actor の有効期限 (24 時間) まで古いままになる。**
// そのあいだの活動は検証に失敗して捨てていた。検証に失敗したら 1 回だけ取り直す。
//
// 取得は actor ごとに keyRefetchInterval に 1 回まで。偽の署名を送り付けて、相手の
// サーバーへの取得を繰り返させないため。同じ actor の取り直しが同時に来たら 1 回に
// まとめる。間隔の中では取得しないが、直前の取り直しが成功していれば true を返す。
// 同じ相手の活動が同時に届いたとき、取り直しの前に古い鍵で失敗した側も、新しい鍵で
// 確かめ直せるようにするため (確かめ直すのは DB とメモリの鍵だけで、外へは出ない)。
//
// 取得と、実行中の取得への相乗りは、ResolveSigner と同じ枠の中で行う。枠が空かなければ
// ErrSignerFetchBusy を返す (鍵が変わったかは分からないので、署名の失敗と決めない)。
func (r *Resolver) RefetchPublicKey(actorID, actorURI string) (bool, error) {
	if actorID == "" || actorURI == "" {
		return false, nil
	}
	g := &r.keyRefetch
	g.mu.Lock()
	prev, seen := g.last[actorID]
	g.mu.Unlock()
	if seen && !prev.fetching && r.clock().Sub(prev.at) < keyRefetchInterval {
		return prev.ok, nil
	}
	release, free := r.signerFetches.acquire(signerFetchDomain(actorURI))
	if !free {
		return false, ErrSignerFetchBusy
	}
	defer release()
	v, _, _ := g.group.Do(actorID, func() (any, error) {
		now := r.clock()
		g.mu.Lock()
		if prev, ok := g.last[actorID]; ok && now.Sub(prev.at) < keyRefetchInterval {
			g.mu.Unlock()
			return prev.ok, nil
		}
		if g.last == nil {
			g.last = make(map[string]keyRefetch)
		}
		g.pruneLocked(now)
		// 取得の前に記録する。取得の途中に来た呼び出しは group で待つが、取得の後に
		// 来た呼び出しがもう一度取りに行かないように。
		g.last[actorID] = keyRefetch{at: now, fetching: true}
		g.mu.Unlock()

		ok := r.refreshPublicKey(actorID, actorURI)
		g.mu.Lock()
		// 失敗で上書きするのは、成功の記録が無いときだけ。同時に走った別の経路 (actor の
		// 取り直し) が新しい鍵を保存して記録を残していたら、そちらを残し、その鍵で確かめ
		// 直させる。成功の記録を書くのは remember と、actor ごとに 1 本のこの関数だけ。
		if cur := g.last[actorID]; ok || !cur.ok {
			g.last[actorID] = keyRefetch{at: now, ok: ok}
		} else {
			ok = true
		}
		g.mu.Unlock()
		return ok, nil
	})
	ok, _ := v.(bool)
	return ok, nil
}

// remember records that the keys of actorID were fetched at at, so that a
// refetch after a failed signature check within keyRefetchInterval does not
// fetch again (#4437).
func (g *keyRefetchGuard) remember(actorID string, at time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.last == nil {
		g.last = make(map[string]keyRefetch)
	}
	// actor を取り込むたびに呼ばれるので、取り直しが起きなくても溜まる。多くなったら
	// 間隔を過ぎたものを落とす (落とすのは記録が多いときだけ)。
	if len(g.last) >= keyRefetchPruneAt {
		g.pruneLocked(at)
	}
	g.last[actorID] = keyRefetch{at: at, ok: true}
}

// keyRefetchPruneAt is the number of records at which remember drops the
// expired ones.
const keyRefetchPruneAt = 4096

// pruneLocked drops the records older than keyRefetchInterval, at most once
// per keyRefetchInterval. Callers hold g.mu.
//
// 間隔を過ぎた記録は用済み。上限は間隔のあいだに取り込んだリモートの actor の数。
// **掃くのは間隔に 1 回まで。** 間隔のうちに取り込んだ actor が多いと、掃いても件数は
// 減らないので、毎回掃くと mutex を握ったまま全件を走査し続ける (missingExtraKeys と
// 同じ理由)。
func (g *keyRefetchGuard) pruneLocked(now time.Time) {
	if !g.lastSweep.IsZero() && now.Sub(g.lastSweep) < keyRefetchInterval {
		return
	}
	g.lastSweep = now
	for id, prev := range g.last {
		if now.Sub(prev.at) >= keyRefetchInterval {
			delete(g.last, id)
		}
	}
}

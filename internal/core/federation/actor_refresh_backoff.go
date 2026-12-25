package federation

import (
	"errors"
	"net"
	"sync"
	"time"

	"github.com/elythia-network/elythia/internal/model"
)

const (
	// actorRefreshRetryAfter bounds how often an expired actor is fetched again
	// after a failed refresh.
	//
	// 期限切れの行は、取得に失敗しても lastFetchedAt を進めない (refreshActorInMove)
	// ので、間を空けないと、相手が直るまで受信 1 件につき 2〜3 回の取得を続ける。
	// その間は保存した行と鍵で処理するので、待つのは相手が直ってから更新に気付く
	// までの時間だけ。相手が送ってくる Update と、署名が合わないときの鍵の取り直し
	// (RefetchPublicKey) は、この間隔を待たない。長さは keyFetchBackoff に揃える。
	actorRefreshRetryAfter = keyFetchBackoff
	// actorRefreshFailuresMax bounds the remembered failures.
	actorRefreshFailuresMax = 10000
)

// actorRefreshBackoff remembers the actors whose refresh just failed, and the
// hosts that did not answer. The zero value is ready to use.
type actorRefreshBackoff struct {
	mu sync.Mutex
	// failedAt のキーは actorRefreshKeys が作る。
	failedAt map[string]time.Time
}

// actorRefreshKeys returns the keys of the user and of its host.
func actorRefreshKeys(u *model.User) (user, host string) {
	if u.Host != nil && *u.Host != "" {
		host = "host:" + *u.Host
	}
	return "user:" + u.ID, host
}

// active reports whether u should not be refreshed again yet.
func (b *actorRefreshBackoff) active(u *model.User, now time.Time) bool {
	user, host := actorRefreshKeys(u)
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, key := range []string{user, host} {
		if at, ok := b.failedAt[key]; ok && now.Sub(at) < actorRefreshRetryAfter {
			return true
		}
	}
	return false
}

// record remembers the outcome of fetching u's actor document: err is nil on
// success.
//
// 応答しない (接続できない・時間切れ) ときは、ホストでも覚える。actor ごとだけだと、
// 同じホストの期限切れの actor の数だけ、取得の期限いっぱいまで待つ。
func (b *actorRefreshBackoff) record(u *model.User, now time.Time, err error) {
	// 連合しないホストと自ホストは取りに行っていないので、失敗に数えない。
	if errors.Is(err, ErrHostNotAllowed) || errors.Is(err, ErrLocalActor) {
		return
	}
	user, host := actorRefreshKeys(u)
	b.mu.Lock()
	defer b.mu.Unlock()
	if err == nil {
		delete(b.failedAt, user)
		delete(b.failedAt, host)
		return
	}
	if b.failedAt == nil {
		b.failedAt = make(map[string]time.Time)
	}
	b.putLocked(user, now)
	if host != "" && isUnreachable(err) {
		b.putLocked(host, now)
	}
}

// putLocked records key, dropping the expired records, or an arbitrary one
// when none has expired, once the map is full. The caller holds mu.
func (b *actorRefreshBackoff) putLocked(key string, now time.Time) {
	if _, ok := b.failedAt[key]; !ok && len(b.failedAt) >= actorRefreshFailuresMax {
		for k, at := range b.failedAt {
			if now.Sub(at) >= actorRefreshRetryAfter {
				delete(b.failedAt, k)
			}
		}
		for k := range b.failedAt {
			if len(b.failedAt) < actorRefreshFailuresMax {
				break
			}
			delete(b.failedAt, k)
		}
	}
	b.failedAt[key] = now
}

// isUnreachable reports whether err says that the host could not be connected
// to or did not answer in time, as opposed to an answer we could not use.
func isUnreachable(err error) bool {
	var opErr *net.OpError
	return isTimeout(err) || errors.As(err, &opErr)
}

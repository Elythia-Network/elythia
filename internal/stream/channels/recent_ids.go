package channels

import "sync"

// recentIDsCap bounds how many ids recentIDs remembers. 同じノートの 2 通の間には、
// フォロワーへの fan-out の時間だけほかのノートが挟まりうるので、余裕を持たせる。
const recentIDsCap = 512

// recentIDs remembers the last recentIDsCap ids it was given. The zero value is
// ready to use, and it is safe for concurrent use.
type recentIDs struct {
	mu   sync.Mutex
	seen map[string]struct{}
	ring []string // seen の id を入れた順に持つ。埋まったら古いものから上書きする
	next int
}

// add records id and reports whether it was not among the remembered ones.
func (r *recentIDs) add(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.seen[id]; dup {
		return false
	}
	if r.seen == nil {
		r.seen = make(map[string]struct{})
	}
	if len(r.ring) < recentIDsCap {
		r.ring = append(r.ring, id)
	} else {
		delete(r.seen, r.ring[r.next])
		r.ring[r.next] = id
		r.next = (r.next + 1) % recentIDsCap
	}
	r.seen[id] = struct{}{}
	return true
}

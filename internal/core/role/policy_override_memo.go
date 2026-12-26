package role

import (
	"bytes"
	"sync"

	"github.com/elythia-network/elythia/internal/model"
)

// maxPolicyOverrideMemoEntries caps policyOverrideMemo. ロールの数より十分に大きく
// 取る。削除したロールの分は、届いたときにまとめて捨てる。
const maxPolicyOverrideMemoEntries = 1024

// policyOverrideMemo keeps the decoded `policies` of each role, so resolving
// the policies of a user does not decode the JSON of every role again. The
// zero value is ready to use.
//
// **無効化は要らない。** 生の JSON が覚えたものと同じときだけ使うので、ロールを
// 変えれば解析し直す。
type policyOverrideMemo struct {
	mu      sync.RWMutex
	entries map[string]decodedRolePolicies
}

// decodedRolePolicies is the decoded policies of one role and the JSON they
// were decoded from.
type decodedRolePolicies struct {
	raw       []byte
	overrides map[string]rolePolicyOverride
}

// of returns the decoded policies of r. The map and its values are shared by
// every caller and must not be modified.
//
// 集約 (aggregatePolicyValues) は、一覧の値を新しいスライスに作り直して返すので、
// 解決した policy を呼び出し側が書き換えても、ここの値には届かない。
func (m *policyOverrideMemo) of(r *model.Role) map[string]rolePolicyOverride {
	if len(r.Policies) == 0 {
		return nil
	}
	m.mu.RLock()
	e, ok := m.entries[r.ID]
	m.mu.RUnlock()
	if ok && bytes.Equal(e.raw, r.Policies) {
		return e.overrides
	}
	// r は呼び出し側のものなので、鍵にする生の JSON は写しを持つ。
	e = decodedRolePolicies{raw: bytes.Clone(r.Policies), overrides: parseRolePolicies(r.Policies)}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.entries == nil || len(m.entries) >= maxPolicyOverrideMemoEntries {
		m.entries = make(map[string]decodedRolePolicies)
	}
	m.entries[r.ID] = e
	return e.overrides
}

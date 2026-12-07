package selfcheck

import (
	"fmt"
	"slices"
	"strings"

	"github.com/elythia-network/elythia/internal/config"
)

// CheckConfigConsistency reports the settings that load without error but
// have no effect (#3056).
//
// **警告であって失敗ではない。** どれも起動はでき、効いていない設定が既定の
// 動きに倒れているだけなので、doctor の終了コードを 1 にしない。
func CheckConfigConsistency(deps LocalDeps) Result {
	const name = "config.consistency"
	if deps.ConfigWarnings == nil {
		return skipResult(name, "未配線")
	}
	warnings := deps.ConfigWarnings()
	if len(warnings) == 0 {
		return okResult(name, "効いていない設定は無い")
	}
	details := make([]string, 0, len(warnings))
	var hints []string
	for _, w := range warnings {
		details = append(details, w.Detail)
		if !slices.Contains(hints, w.Hint) {
			hints = append(hints, w.Hint)
		}
	}
	return warnResult(name, fmt.Sprintf("%d 件: %s", len(warnings), joinLimited(details)), strings.Join(hints, " / "))
}

// configWarningsFunc is the type of LocalDeps.ConfigWarnings.
type configWarningsFunc = func() []config.Warning

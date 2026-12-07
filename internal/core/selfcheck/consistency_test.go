package selfcheck

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/elythia-network/elythia/internal/config"
)

func TestCheckConfigConsistency(t *testing.T) {
	assert.Equal(t, StatusSkip, CheckConfigConsistency(LocalDeps{}).Status)

	got := CheckConfigConsistency(LocalDeps{ConfigWarnings: func() []config.Warning { return nil }})
	assert.Equal(t, StatusOK, got.Status)
	assert.Equal(t, "config.consistency", got.Name)

	got = CheckConfigConsistency(LocalDeps{ConfigWarnings: func() []config.Warning {
		return []config.Warning{
			{Key: "MK_A", Detail: "環境変数 MK_A は効いていない", Hint: "env hint"},
			{Key: "MK_B", Detail: "環境変数 MK_B は効いていない", Hint: "env hint"},
			{Key: "url", Detail: "url が http", Hint: "url hint"},
		}
	}})
	assert.Equal(t, StatusWarn, got.Status, "a setting with no effect is a warning, not a failure")
	assert.Equal(t, "3 件: 環境変数 MK_A は効いていない, 環境変数 MK_B は効いていない, url が http", got.Detail)
	assert.Equal(t, "env hint / url hint", got.Hint, "each hint once")
}

// Run の結果に載り、警告があっても全体の OK は落とさない。
func TestRun_IncludesConfigConsistency(t *testing.T) {
	report := Run(context.Background(), NewChecker(""), LocalDeps{ConfigWarnings: func() []config.Warning {
		return []config.Warning{{Key: "url", Detail: "d", Hint: "h"}}
	}})
	var found bool
	for _, r := range report.Results {
		if r.Name == "config.consistency" {
			found = true
			assert.Equal(t, StatusWarn, r.Status)
		}
	}
	assert.True(t, found)
}

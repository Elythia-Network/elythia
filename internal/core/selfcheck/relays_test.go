package selfcheck

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/elythia-network/elythia/internal/core/relay"
	"github.com/elythia-network/elythia/internal/core/relayhealth"
	"github.com/elythia-network/elythia/internal/model"
)

// 7 日以上何も届いていない accepted のリレーを警告にする (#3059)。
func TestCheckRelays(t *testing.T) {
	tracking := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	rel := func(inbox, status string, stale bool) relayhealth.RelayStatus {
		return relayhealth.RelayStatus{Relay: &model.Relay{ID: inbox, Inbox: inbox, Status: status}, Stale: stale}
	}
	deps := func(r relayhealth.Report, err error) LocalDeps {
		return LocalDeps{Relays: func(context.Context) (relayhealth.Report, error) { return r, err }}
	}
	many := relayhealth.Report{TrackingSince: &tracking}
	for i := 0; i < 7; i++ {
		many.Relays = append(many.Relays, rel(fmt.Sprintf("https://r%d.example/inbox", i), relay.StatusAccepted, true))
	}
	cases := map[string]struct {
		deps   LocalDeps
		status Status
		detail []string
	}{
		"unwired":     {LocalDeps{}, StatusSkip, nil},
		"read fail":   {deps(relayhealth.Report{}, errors.New("redis down")), StatusWarn, []string{"redis down"}},
		"no relays":   {deps(relayhealth.Report{Relays: []relayhealth.RelayStatus{rel("https://x.example/inbox", relay.StatusRequesting, false)}}, nil), StatusOK, []string{"無い"}},
		"not tracked": {deps(relayhealth.Report{Relays: []relayhealth.RelayStatus{rel("https://a.example/inbox", relay.StatusAccepted, false)}}, nil), StatusSkip, nil},
		"all fine": {deps(relayhealth.Report{TrackingSince: &tracking, Relays: []relayhealth.RelayStatus{rel("https://a.example/inbox", relay.StatusAccepted, false)}}, nil),
			StatusOK, []string{"1 件"}},
		"stale": {deps(relayhealth.Report{TrackingSince: &tracking, Relays: []relayhealth.RelayStatus{
			rel("https://a.example/inbox", relay.StatusAccepted, true), rel("https://b.example/inbox", relay.StatusAccepted, false),
			rel("https://c.example/inbox", relay.StatusRejected, true),
		}}, nil), StatusWarn, []string{"7 日以上", "https://a.example/inbox"}},
		"names are capped": {deps(many, nil), StatusWarn, []string{"ほか 2 件"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := CheckRelays(context.Background(), tc.deps)
			assert.Equal(t, "relays", got.Name)
			assert.Equal(t, tc.status, got.Status)
			for _, d := range tc.detail {
				assert.Contains(t, got.Detail, d)
			}
			assert.NotContains(t, got.Detail, "c.example", "accepted でないリレーは見ない")
			if tc.status == StatusWarn {
				assert.NotEmpty(t, got.Hint)
			}
		})
	}
}

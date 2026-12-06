package selfcheck

import (
	"context"
	"fmt"
	"strings"

	"github.com/elythia-network/elythia/internal/core/relay"
	"github.com/elythia-network/elythia/internal/core/relayhealth"
)

// relaysFunc is the type of LocalDeps.Relays.
type relaysFunc = func(ctx context.Context) (relayhealth.Report, error)

// CheckRelays warns about accepted relays that delivered nothing for
// relayhealth.StaleAfter (#3059).
//
// **警告であって失敗ではない。** リレーが止まっても、このサーバーは動く
// (リレー経由の投稿が来なくなるだけ)。
func CheckRelays(ctx context.Context, deps LocalDeps) Result {
	const name = "relays"
	if deps.Relays == nil {
		return skipResult(name, "未配線")
	}
	report, err := deps.Relays(ctx)
	if err != nil {
		return warnResult(name, fmt.Sprintf("リレーの受信の記録を読めない: %v", err),
			"DB と Redis に接続できるか確認する")
	}
	accepted := 0
	var stale []string
	for _, st := range report.Relays {
		if st.Relay == nil || st.Relay.Status != relay.StatusAccepted {
			continue
		}
		accepted++
		if st.Stale {
			stale = append(stale, st.Relay.Inbox)
		}
	}
	if accepted == 0 {
		return okResult(name, "購読しているリレーは無い")
	}
	if report.TrackingSince == nil {
		return skipResult(name, "リレーからの受信をまだ数えていない (queue を回すプロセスが起動していない)")
	}
	if len(stale) == 0 {
		return okResult(name, fmt.Sprintf("購読している %d 件のリレーから届いている", accepted))
	}
	days := int(relayhealth.StaleAfter.Hours() / 24)
	return warnResult(name, fmt.Sprintf("%d 日以上何も届いていない: %s", days, joinLimitedRelays(stale)),
		"リレーが止まっているか、購読が切れている。リレーの運営の告知を確かめ、管理画面の「リレー」で登録し直すか外す")
}

func joinLimitedRelays(inboxes []string) string {
	const limit = 5
	if len(inboxes) <= limit {
		return strings.Join(inboxes, ", ")
	}
	return strings.Join(inboxes[:limit], ", ") + fmt.Sprintf(" ほか %d 件", len(inboxes)-limit)
}

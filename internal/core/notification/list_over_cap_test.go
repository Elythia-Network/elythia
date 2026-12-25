package notification

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The stream is trimmed approximately (MAXLEN ~), so it can hold more than
// MaxPerUser entries. List must reach every one of them with a cursor or a type
// filter.
//
// 近似の trim がどれだけ残すかは Redis の設定に依るので、MAXLEN を付けずに積んで
// 超えた状態を作る。
func TestList_StreamLongerThanMaxPerUser(t *testing.T) {
	svc := newTestSvc(t)
	ctx := context.Background()
	const total = MaxPerUser + 10
	id := func(i int) string { return fmt.Sprintf("n%04d", i) }
	for i := 1; i <= total; i++ {
		typ := TypeFollow
		if i == 1 {
			typ = TypeMention
		}
		data, err := json.Marshal(&Notification{ID: id(i), Type: typ})
		require.NoError(t, err)
		require.NoError(t, testRedis.Client.XAdd(ctx, &redis.XAddArgs{
			Stream: svc.streamKey("alice"),
			ID:     fmt.Sprintf("%d-1", i),
			Values: map[string]any{"data": string(data)},
		}).Err())
	}
	list := func(sinceID, untilID string, include []string) []string {
		t.Helper()
		got, err := svc.List(ctx, "alice", sinceID, untilID, 5, include, nil)
		require.NoError(t, err)
		out := make([]string, 0, len(got))
		for _, n := range got {
			out = append(out, n.ID)
		}
		return out
	}

	assert.Equal(t, []string{id(total - 2), id(total - 1), id(total)}, list(id(total-3), "", nil),
		"sinceId だけの取得は、最も新しい側まで届く")
	assert.Equal(t, []string{id(1)}, list("", id(2), nil), "untilId は最も古い側まで届く")
	assert.Equal(t, []string{id(1)}, list("", "", []string{string(TypeMention)}), "type filter も最も古い側まで届く")
	assert.Equal(t, []string{id(total), id(total - 1), id(total - 2), id(total - 3), id(total - 4)}, list("", "", nil))
}

package admin

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TZ を設定していない構成では time.Local の名前が "Local" になるので、略称と
// オフセットを返す (#3050)。time.Local は書き換えない。同じパッケージの
// database/sql の後片付けが別の goroutine から読むので、-race で落ちる (#4368)。
func TestLocalZoneName(t *testing.T) {
	now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)

	assert.Equal(t, "Local +09:00", localZoneName(now, time.FixedZone("Local", 9*60*60)), "名前が Local でも略称とオフセットを出す")
	assert.Equal(t, "UTC", localZoneName(now, time.UTC))

	loc, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Skip("tzdata が無い")
	}
	assert.Equal(t, "Asia/Tokyo", localZoneName(now, loc))
}

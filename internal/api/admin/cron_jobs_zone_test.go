package admin

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TZ を設定していない構成では time.Local の名前が "Local" になるので、略称と
// オフセットを返す (#3050)。
func TestLocalZoneName(t *testing.T) {
	orig := time.Local
	t.Cleanup(func() { time.Local = orig })
	now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)

	time.Local = time.FixedZone("Local", 9*60*60)
	assert.Equal(t, "Local +09:00", localZoneName(now), "名前が Local でも略称とオフセットを出す")

	loc, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Skip("tzdata が無い")
	}
	time.Local = loc
	assert.Equal(t, "Asia/Tokyo", localZoneName(now))
}

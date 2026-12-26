package jsdate

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestValidMillis(t *testing.T) {
	cases := []struct {
		name string
		ms   int64
		want bool
	}{
		{"zero", 0, true},
		{"max", MaxMillis, true},
		{"min", -MaxMillis, true},
		{"above max", MaxMillis + 1, false},
		{"below min", -MaxMillis - 1, false},
		{"int64 max", math.MaxInt64, false},
		{"int64 min", math.MinInt64, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, ValidMillis(tc.ms))
		})
	}
}

// Both bounds keep a four-digit year from 1 on in every time zone, and a time
// one day beyond either does not.
func TestStorableMillis(t *testing.T) {
	cases := []struct {
		name string
		ms   int64
		want bool
	}{
		{"zero", 0, true},
		{"max", MaxStorableMillis, true},
		{"min", MinStorableMillis, true},
		{"above max", MaxStorableMillis + 1, false},
		{"below min", MinStorableMillis - 1, false},
		{"largest JavaScript Date", MaxMillis, false},
		{"int64 max", math.MaxInt64, false},
		{"int64 min", math.MinInt64, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, StorableMillis(tc.ms))
		})
	}
	east, west := time.FixedZone("", 14*60*60), time.FixedZone("", -12*60*60)
	assert.Equal(t, 9999, time.UnixMilli(MaxStorableMillis).In(east).Year())
	assert.Equal(t, 1, time.UnixMilli(MinStorableMillis).In(west).Year())
	assert.Equal(t, 10000, time.UnixMilli(MaxStorableMillis+1).Add(24*time.Hour).In(east).Year())
	_, err := json.Marshal(time.UnixMilli(MaxStorableMillis).In(east))
	assert.NoError(t, err)
}

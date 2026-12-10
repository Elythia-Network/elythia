package federation

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// PostgreSQL returns jsonb with its own spacing and key order, so the stored
// value is compared decoded; otherwise every refresh would rewrite the row
// (#4262).
func TestSameDecorations(t *testing.T) {
	next := []byte(`[{"angle":0,"flipH":false,"id":"remote:ab","offsetX":0,"offsetY":0,"remoteUrl":"https://r.example/a.png"}]`)
	assert.True(t, sameDecorations([]byte(`[{"id": "remote:ab", "angle": 0, "flipH": false, "offsetX": 0, "offsetY": 0, "remoteUrl": "https://r.example/a.png"}]`), next))
	assert.False(t, sameDecorations([]byte(`[{"id": "remote:ab", "angle": 0.1, "flipH": false, "offsetX": 0, "offsetY": 0, "remoteUrl": "https://r.example/a.png"}]`), next))
	assert.True(t, sameDecorations(nil, []byte(`[]`)), "an empty column is []")
	assert.True(t, sameDecorations([]byte(" [] "), []byte(`[]`)))
	assert.False(t, sameDecorations([]byte(`{`), []byte(`[]`)))
}

// required_properties is read as cheripia's toArray does: a single value is a
// one-element list, and an element that is not a supported name skips the
// item (#4262).
func TestDecorationRequirementsSupported(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{name: "missing", raw: ``, want: true},
		{name: "null", raw: `null`, want: true},
		{name: "empty list", raw: `[]`, want: true},
		{name: "supported list", raw: `["image","opacity"]`, want: true},
		{name: "supported single", raw: `"scale"`, want: true},
		{name: "unsupported single", raw: `"flipV"`, want: false},
		{name: "unknown in list", raw: `["image","sparkle"]`, want: false},
		{name: "number single", raw: `1`, want: false},
		{name: "object single", raw: `{"a":1}`, want: false},
		{name: "null in list", raw: `[null]`, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, decorationRequirementsSupported([]byte(tc.raw)))
		})
	}
}

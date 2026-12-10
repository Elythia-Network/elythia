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

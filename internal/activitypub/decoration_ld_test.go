package activitypub

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub/ld"
	"github.com/elythia-network/elythia/internal/model"
)

func toLDDoc(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	return doc
}

// An LD signature covers the normalized RDF, so a term missing from the
// context would be dropped from what is signed and from what the receiver
// sees. The decoration terms survive normalization in Update(Person) and in
// the collection (#4262).
func TestCheripiaDecorations_SurviveLDNormalization(t *testing.T) {
	r := NewRenderer(NewURLBuilder("https://example.com"))
	update := r.RenderUpdate(r.RenderPerson(&model.User{ID: "u1", Username: "alice"}, nil, "PUB", nil))
	p := ld.NewProcessor()

	nq, err := p.Normalize(toLDDoc(t, update))
	require.NoError(t, err)
	assert.Contains(t, nq, `<https://activitypub.kzkr.xyz/ns#_cheripia_decorations> "https://example.com/users/u1/collections/decorations"`)

	col := r.RenderDecorationCollection("u1", []DecorationSource{{URL: "https://example.com/d.png", Name: "deco", Angle: 0.25, FlipH: true, Scale: 1, Opacity: 1}})
	AddContext(col)
	nq, err = p.Normalize(toLDDoc(t, col))
	require.NoError(t, err)
	// required_properties は空の配列なので、JSON-LD では述語が出ない (cheripia も同じ)。
	for _, term := range []string{"Decoration", "angle", "flipH", "offsetX", "offsetY", "scale", "opacity"} {
		assert.Contains(t, nq, "<https://activitypub.kzkr.xyz/ns#"+term+">", term)
	}
	assert.Contains(t, nq, `<https://activitypub.kzkr.xyz/ns#angle> "1.570796326794897E0"^^<http://www.w3.org/2001/XMLSchema#double>`, "angle is typed as xsd:double")
}

// An LD-signed activity is compacted into InboxCompactContext before the
// handlers read it, so `_cheripia_decorations` must come out under its short
// name (#4262).
func TestCheripiaDecorations_SurviveInboxCompaction(t *testing.T) {
	r := NewRenderer(NewURLBuilder("https://example.com"))
	update := r.RenderUpdate(r.RenderPerson(&model.User{ID: "u1", Username: "alice"}, nil, "PUB", nil))

	out, err := ld.NewProcessor().Compact(toLDDoc(t, update), ld.InboxCompactContext())
	require.NoError(t, err)
	object, _ := out["object"].(map[string]any)
	require.NotNil(t, object)
	assert.Equal(t, "https://example.com/users/u1/collections/decorations", object["_cheripia_decorations"])
}

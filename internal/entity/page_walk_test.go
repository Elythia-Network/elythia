package entity

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
)

// imageBlocks is a content of n image blocks with file ids f0, f1, ...
func imageBlocks(n int) []byte {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = fmt.Sprintf(`{"type":"image","fileId":"f%d"}`, i)
	}
	return []byte("[" + strings.Join(parts, ",") + "]")
}

// nestedImage is an image block under depth-1 sections (the image at depth).
func nestedImage(depth int) []byte {
	inner := `{"type":"image","fileId":"deep"}`
	for i := 1; i < depth; i++ {
		inner = `{"type":"section","children":[` + inner + `]}`
	}
	return []byte("[" + inner + "]")
}

// A content saved before the limits is walked only up to model.PageMaxBlocks
// blocks and model.PageMaxBlockDepth levels.
func TestCollectPageImageFileIDs_Limits(t *testing.T) {
	ids := CollectPageImageFileIDs(imageBlocks(model.PageMaxBlocks + 5))
	assert.Len(t, ids, model.PageMaxBlocks)
	assert.Equal(t, fmt.Sprintf("f%d", model.PageMaxBlocks-1), ids[len(ids)-1])

	assert.Equal(t, []string{"deep"}, CollectPageImageFileIDs(nestedImage(model.PageMaxBlockDepth)))
	assert.Empty(t, CollectPageImageFileIDs(nestedImage(model.PageMaxBlockDepth+1)))
}

// Legacy input blocks are migrated within the limits. When the walk stops
// early the stored content is returned as it is.
func TestMigratePageContent_Limits(t *testing.T) {
	legacy := `{"type":"input","inputType":"text"}`
	small := []byte("[" + legacy + "]")
	got, err := json.Marshal(migratePageContent(small))
	assert.NoError(t, err)
	assert.Contains(t, string(got), "textInput")

	parts := make([]string, model.PageMaxBlocks+1)
	for i := range parts {
		parts[i] = legacy
	}
	big := []byte("[" + strings.Join(parts, ",") + "]")
	assert.Equal(t, json.RawMessage(big), migratePageContent(big), "a truncated walk returns the stored content")
}

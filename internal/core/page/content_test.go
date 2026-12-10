package page_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/elythia-network/elythia/internal/core/page"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// flatBlocks is a content of n text blocks.
func flatBlocks(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = `{"type":"text","text":"x"}`
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// limitPlusNested is a content of model.PageMaxBlocks top-level blocks, the
// last of which has one child (one block over the limit in total).
func limitPlusNested() string {
	parts := make([]string, model.PageMaxBlocks)
	for i := range parts {
		parts[i] = `{"type":"text","text":"x"}`
	}
	parts[len(parts)-1] = `{"type":"section","title":"t","children":[{"type":"text","text":"x"}]}`
	return "[" + strings.Join(parts, ",") + "]"
}

// nestedBlocks is a content of depth nested blocks of type typ, innermost leaf
// a text block when leaf is true.
func nestedBlocks(depth int, typ string, leaf bool) string {
	inner := ""
	if leaf {
		inner = `{"type":"text","text":"x"}`
	}
	for i := 0; i < depth; i++ {
		inner = `{"type":"` + typ + `","title":"t","children":[` + inner + `]}`
	}
	return "[" + inner + "]"
}

// sectionAt is a content whose innermost block, at depth, is a section without
// children.
func sectionAt(depth int) string {
	inner := `{"type":"section","title":"t"}`
	for i := 1; i < depth; i++ {
		inner = `{"type":"section","title":"t","children":[` + inner + `]}`
	}
	return "[" + inner + "]"
}

func TestCheckContent(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
		want    error
	}{
		{"empty", `[]`, nil},
		{"at the block limit", flatBlocks(model.PageMaxBlocks), nil},
		{"over the block limit at the top level", flatBlocks(model.PageMaxBlocks + 1), page.ErrContentTooManyBlocks},
		{"over the block limit with nesting", limitPlusNested(), page.ErrContentTooManyBlocks},
		// 5 段のセクションの中の text が 6 段目。
		{"at the depth limit", nestedBlocks(model.PageMaxBlockDepth-1, "section", true), nil},
		// 6 段目のセクションは children を持たなくても、見出しが h7 になるので拒否する。
		{"a section at the depth limit", sectionAt(model.PageMaxBlockDepth), page.ErrContentTooManyBlocks},
		{"a section above the depth limit", sectionAt(model.PageMaxBlockDepth - 1), nil},
		{"over the depth limit", nestedBlocks(model.PageMaxBlockDepth, "unknown", true), page.ErrContentTooManyBlocks},
		{"null children", `[{"type":"section","children":null}]`, nil},
		{"a block that is not an object", `[{"type":"text"},"x"]`, page.ErrContentInvalid},
		{"a nested block that is not an object", `[{"type":"section","children":[1]}]`, page.ErrContentInvalid},
		{"children that are not an array", `[{"type":"section","children":{}}]`, page.ErrContentInvalid},
		{"not an array", `{"type":"text"}`, page.ErrContentInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.True(t, json.Valid([]byte(tc.content)))
			assert.Equal(t, tc.want, page.CheckContent(json.RawMessage(tc.content)))
		})
	}
}

func TestCreate_RejectsTooLargeContent(t *testing.T) {
	svc, repo, _ := newSvc(t)
	_, err := svc.Create(page.CreateInput{OwnerID: "u1", Title: "t", Name: "big", Content: json.RawMessage(nestedBlocks(model.PageMaxBlockDepth, "unknown", true))})
	assert.ErrorIs(t, err, page.ErrContentTooManyBlocks)
	_, err = svc.Create(page.CreateInput{OwnerID: "u1", Title: "t", Name: "bad", Content: json.RawMessage(`[1]`)})
	assert.ErrorIs(t, err, page.ErrContentInvalid)
	assert.Empty(t, repo.Pages, "nothing is saved")
}

// An update that sends the stored content again is not checked and does not
// rewrite it, so a page saved before the limits can still be edited. A changed
// content is checked.
func TestUpdate_ContentCheckedOnlyWhenChanged(t *testing.T) {
	svc, repo, _ := newSvc(t)
	legacy := flatBlocks(model.PageMaxBlocks + 10)
	repo.Pages["p1"] = &model.Page{ID: "p1", UserID: "u1", Name: "alpha", Content: []byte(legacy)}

	// 同じ値をキーの順と空白を変えて送る。
	same := strings.ReplaceAll(legacy, `{"type":"text","text":"x"}`, `{ "text": "x", "type": "text" }`)
	title := "renamed"
	_, err := svc.Update("u1", "p1", page.UpdateInput{Title: &title, Content: json.RawMessage(same)})
	require.NoError(t, err)
	last := repo.UpdateFieldsCalls[len(repo.UpdateFieldsCalls)-1]
	assert.Equal(t, "renamed", last["title"])
	_, rewritten := last["content"]
	assert.False(t, rewritten, "the unchanged content is not written")

	_, err = svc.Update("u1", "p1", page.UpdateInput{Content: json.RawMessage(flatBlocks(model.PageMaxBlocks + 11))})
	assert.ErrorIs(t, err, page.ErrContentTooManyBlocks)
	_, err = svc.Update("u1", "p1", page.UpdateInput{Content: json.RawMessage(`[{"type":"section","children":"x"}]`)})
	assert.ErrorIs(t, err, page.ErrContentInvalid)

	_, err = svc.Update("u1", "p1", page.UpdateInput{Content: json.RawMessage(flatBlocks(2))})
	require.NoError(t, err)
	assert.JSONEq(t, flatBlocks(2), repo.UpdateFieldsCalls[len(repo.UpdateFieldsCalls)-1]["content"].(string))
}

func TestTooManyTopLevelBlocks(t *testing.T) {
	assert.False(t, page.TooManyTopLevelBlocks(json.RawMessage(flatBlocks(model.PageMaxBlocks))))
	assert.True(t, page.TooManyTopLevelBlocks(json.RawMessage(flatBlocks(model.PageMaxBlocks+1))))
	assert.False(t, page.TooManyTopLevelBlocks(json.RawMessage(limitPlusNested())), "nested blocks are not counted here")
	assert.False(t, page.TooManyTopLevelBlocks(json.RawMessage(`{"a":1}`)))
}

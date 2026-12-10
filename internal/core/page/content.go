package page

import (
	"encoding/json"
	"errors"
	"reflect"

	"github.com/elythia-network/elythia/internal/model"
)

var (
	// ErrContentTooManyBlocks is returned when a page content has more than
	// model.PageMaxBlocks blocks or nests deeper than model.PageMaxBlockDepth.
	ErrContentTooManyBlocks = errors.New("page content has too many blocks or nests too deeply")
	// ErrContentInvalid is returned when a page content is not an array of
	// block objects whose children are arrays.
	ErrContentInvalid = errors.New("page content is invalid")
)

// CheckContent validates the shape and size of a page content.
//
// 本文は表示のたびに読んでたどるので、保存する前に数と深さを縛る。数え方と順序は
// 本家と同じ: 深さが上限を超えたら、または数が上限を超えたら too many、object で
// ないブロックと配列でない children は invalid、上限の深さのセクションは見出しが
// h7 になるので too many。
func CheckContent(content json.RawMessage) error {
	var blocks []any
	if err := json.Unmarshal(content, &blocks); err != nil {
		return ErrContentInvalid
	}
	count := 0
	var walk func(xs []any, depth int) error
	walk = func(xs []any, depth int) error {
		if depth > model.PageMaxBlockDepth {
			return ErrContentTooManyBlocks
		}
		for _, x := range xs {
			count++
			if count > model.PageMaxBlocks {
				return ErrContentTooManyBlocks
			}
			m, ok := x.(map[string]any)
			if !ok {
				return ErrContentInvalid
			}
			if t, _ := m["type"].(string); t == "section" && depth >= model.PageMaxBlockDepth {
				return ErrContentTooManyBlocks
			}
			children, present := m["children"]
			if !present || children == nil {
				continue
			}
			ch, ok := children.([]any)
			if !ok {
				return ErrContentInvalid
			}
			if err := walk(ch, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(blocks, 1)
}

// TooManyTopLevelBlocks reports whether content is an array of more than
// model.PageMaxBlocks elements.
//
// 本家は pages/create の paramDef にだけ最上位の数 (maxItems) を書いているので、
// pages/create はこれを引数の誤り (INVALID_PARAM) として先に返す。pages/update は
// 本家と同じく CheckContent に任せる (TOO_MANY_BLOCKS / INVALID_CONTENT)。
func TooManyTopLevelBlocks(content json.RawMessage) bool {
	var blocks []json.RawMessage
	return json.Unmarshal(content, &blocks) == nil && len(blocks) > model.PageMaxBlocks
}

// sameContent reports whether two page contents hold the same JSON value.
func sameContent(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

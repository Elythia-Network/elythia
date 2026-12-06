package activitypub

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestActivityKind(t *testing.T) {
	cases := map[string]struct {
		body string
		want string
	}{
		"create note":          {`{"type":"Create","object":{"type":"Note","content":"x"}}`, "Create/Note"},
		"update question":      {`{"type":"Update","object":{"type":"Question"}}`, "Update/Question"},
		"undo follow":          {`{"type":"Undo","object":{"type":"Follow","object":"https://remote.example/u"}}`, "Undo/Follow"},
		"delete by uri":        {`{"type":"Delete","object":"https://local.example/users/1"}`, "Delete"},
		"delete tombstone":     {`{"type":"Delete","object":{"type":"Tombstone"}}`, "Delete/Tombstone"},
		"follow keeps object":  {`{"type":"Follow","object":{"type":"Person"}}`, "Follow"},
		"accept follow":        {`{"type":"Accept","object":{"type":"Follow"}}`, "Accept/Follow"},
		"reject quote request": {`{"type":"Reject","object":{"type":"QuoteRequest"}}`, "Reject/QuoteRequest"},
		"announce":             {`{"type":"Announce","object":"https://remote.example/n"}`, "Announce"},
		"object without type":  {`{"type":"Update","object":{"id":"x"}}`, "Update"},
		"object type invalid":  {`{"type":"Create","object":{"type":"Note/x"}}`, "Create"},
		"object type array":    {`{"type":"Create","object":{"type":["Note"]}}`, "Create"},
		"object not json":      {`{"type":"Create","object":{]}`, "other"},
		"type array":           {`{"type":["Create"]}`, "other"},
		"type missing":         {`{"object":{"type":"Note"}}`, "other"},
		"type empty":           {`{"type":""}`, "other"},
		"type with separator":  {`{"type":"Up|date"}`, "other"},
		"type too long":        {`{"type":"` + strings.Repeat("A", 33) + `"}`, "other"},
		"type at length limit": {`{"type":"` + strings.Repeat("A", 32) + `"}`, strings.Repeat("A", 32)},
		"not json":             {`not json`, "other"},
		"not an object":        {`"Create"`, "other"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, ActivityKind([]byte(tc.body)))
		})
	}
}

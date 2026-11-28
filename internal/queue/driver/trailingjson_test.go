package driver

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestSplitTrailingField_Splits(t *testing.T) {
	for _, tc := range []struct {
		name, data, head, key, value string
	}{
		{"only member", `{"body":{"a":1}}`, `{}`, "body", `{"a":1}`},
		{"after other members", `{"inbox":"https://remote.example/inbox","n":-1.5e3,"ok":true,"z":null,"body":{"a":[1,{"b":"c"}]}}`,
			`{"inbox":"https://remote.example/inbox","n":-1.5e3,"ok":true,"z":null}`, "body", `{"a":[1,{"b":"c"}]}`},
		{"second key", `{"type":"t","bodyEscaped":{"a":"<"}}`, `{"type":"t"}`, "bodyEscaped", `{"a":"<"}`},
		{"array value", `{"type":"t","body":[1,2]}`, `{"type":"t"}`, "body", `[1,2]`},
		// 文字列の中の引用符と括弧は数えない。
		{"quotes and brackets in strings", `{"k":"a\"}{,","body":{"s":"\\","t":"\\\"}","u":"]"}}`,
			`{"k":"a\"}{,"}`, "body", `{"s":"\\","t":"\\\"}","u":"]"}`},
		{"nested objects before", `{"h":{"body":{"x":1}},"body":{"y":2}}`, `{"h":{"body":{"x":1}}}`, "body", `{"y":2}`},
		{"japanese", `{"body":{"content":"今日はいい天気"}}`, `{}`, "body", `{"content":"今日はいい天気"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head, key, value, ok := SplitTrailingField([]byte(tc.data), "body", "bodyEscaped")
			if !assert.True(t, ok) {
				return
			}
			assert.Equal(t, tc.head, string(head))
			assert.Equal(t, tc.key, key)
			assert.Equal(t, tc.value, string(value))
			assert.Equal(t, len(value), cap(value), "appending to the value must not overwrite data")
		})
	}
}

// 形が違うときは ok を返さず、呼び出し側を encoding/json へ戻す。
func TestSplitTrailingField_RejectsOtherShapes(t *testing.T) {
	deep := `{"body":` + strings.Repeat(`[`, MaxFramedJSONDepth+1) + strings.Repeat(`]`, MaxFramedJSONDepth+1) + `}`
	for name, data := range map[string]string{
		"empty":                       ``,
		"not an object":               `["body",{}]`,
		"truncated value":             `{"type":"t","body":{"a":{"b":1}}`,
		"truncated string":            `{"type":"t","body":{"a":"b}}`,
		"unterminated head string":    `{"type":"t,"body":{}}`,
		"member after the value":      `{"body":{"a":1},"type":"t"}`,
		"object member after":         `{"body":{"a":1},"x":{}}`,
		"scalar value":                `{"type":"t","body":"eyJhIjoxfQ=="}`,
		"null value":                  `{"type":"t","body":null}`,
		"other last key":              `{"body":{},"bodyText":{}}`,
		"no matching key":             `{"type":"t","x":{}}`,
		"escaped key":                 "{\"bod\\u0079\":{}}",
		"key in another case":         `{"Body":{}}`,
		"space after colon":           `{"body": {}}`,
		"space before member":         `{ "body":{}}`,
		"space in head":               `{"type": "t","body":{}}`,
		"trailing space":              `{"body":{}} `,
		"not closed by a brace":       `{"body":{}]`,
		"mismatched brackets":         `{"body":{"a":[1}]}`,
		"closes early":                `{"body":{}}}`,
		"too deep":                    deep,
		"missing colon":               `{"type","body":{}}`,
		"missing comma":               `{"type":"t""body":{}}`,
		"scalar running to the end":   `{"n":1`,
		"value of the key is missing": `{"body":}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, _, _, ok := SplitTrailingField([]byte(data), "body", "bodyEscaped")
			assert.False(t, ok)
		})
	}
}

// 入れ子の上限ちょうどは切り出す (配送の payload は本文の上限 + 1 段)。
func TestSplitTrailingField_AcceptsMaxDepth(t *testing.T) {
	data := `{"body":` + strings.Repeat(`[`, MaxFramedJSONDepth) + strings.Repeat(`]`, MaxFramedJSONDepth) + `}`
	_, _, value, ok := SplitTrailingField([]byte(data), "body")
	assert.True(t, ok)
	assert.Len(t, value, 2*MaxFramedJSONDepth)
}

// fuzzWithin fails the test when fn does not return within 5 seconds.
func fuzzWithin(t *testing.T, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("did not return within 5s")
	}
}

// FuzzSplitTrailingField checks that, for valid JSON, the split agrees with
// encoding/json: the value is what json.Unmarshal reads for the key, and the
// head holds every other member with the same value.
//
// 読み直さずに切り出す (#4274) ので、正しい JSON では encoding/json と同じ値を
// 返すことだけが拠り所になる。広く回すときは
// `go test -run '^$' -fuzz FuzzSplitTrailingField ./internal/queue/driver/`。
func FuzzSplitTrailingField(f *testing.F) {
	for _, s := range []string{
		`{"type":"t","bodyJson":{"a":1}}`,
		`{"inbox":"x","body":{"a":"\"}"}}`,
		`{"body":"x","body":{"a":1}}`,
		`{"a":{"body":[1]},"body":[{"b":"\\"}]}`,
		`{"a":1,"body":{}}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzWithin(t, func() {
			head, key, value, ok := SplitTrailingField(data, "body", "bodyJson")
			if !ok {
				return
			}
			if !bytes.HasPrefix(data[len(data)-len(value)-1:], value) {
				t.Fatalf("value %q is not the end of %q", value, data)
			}
			if !json.Valid(data) {
				return
			}
			var whole, rest map[string]json.RawMessage
			if err := json.Unmarshal(data, &whole); err != nil {
				t.Fatalf("unmarshal data: %v", err)
			}
			if err := json.Unmarshal(head, &rest); err != nil {
				t.Fatalf("head %q of valid data is invalid: %v", head, err)
			}
			if !bytes.Equal(whole[key], value) {
				t.Fatalf("value %q, encoding/json reads %q", value, whole[key])
			}
			for k, v := range rest {
				if k != key && !bytes.Equal(whole[k], v) {
					t.Fatalf("member %q: head has %q, data has %q", k, v, whole[k])
				}
			}
			for k := range whole {
				if _, inHead := rest[k]; !inHead && k != key {
					t.Fatalf("member %q is missing from head %q", k, head)
				}
			}
		})
	})
}

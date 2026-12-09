package pluginjson

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type target struct {
	Value  string `json:"value"`
	Nested *struct {
		I string `json:"i"`
	} `json:"nested,omitempty"`
}

func TestDecodeStrict(t *testing.T) {
	for _, tt := range []struct {
		name       string
		body       string
		wantErr    error
		wantErrMsg string
		want       target
	}{
		{name: "valid", body: `{"value":"ok"}`, want: target{Value: "ok"}},
		{name: "trailing whitespace", body: "{\"value\":\"ok\"} \n\t", want: target{Value: "ok"}},
		{name: "top-level access token is ignored", body: `{"i":"tok","value":"ok"}`, want: target{Value: "ok"}},
		{name: "access token only", body: `{"i":"tok"}`, want: target{}},
		{name: "access token with surrounding whitespace", body: " \n{\"value\":\"ok\",\"i\":\"tok\"}", want: target{Value: "ok"}},
		{name: "nested i is kept", body: `{"value":"ok","nested":{"i":"x"}}`, want: target{Value: "ok", Nested: &struct {
			I string `json:"i"`
		}{I: "x"}}},
		{name: "empty", body: "", wantErr: ErrEmptyBody},
		{name: "whitespace only", body: " \n", wantErr: ErrEmptyBody},
		{name: "unknown field", body: `{"unexpected":true}`, wantErrMsg: `unknown field "unexpected"`},
		{name: "unknown field next to the access token", body: `{"i":"tok","unexpected":true}`, wantErrMsg: `unknown field "unexpected"`},
		{name: "malformed", body: `{"value":`, wantErrMsg: "unexpected EOF"},
		{name: "wrong type", body: `{"value":1}`, wantErrMsg: "cannot unmarshal"},
		{name: "trailing value", body: `{"value":"ok"} {}`, wantErr: ErrTrailingValue},
		{name: "trailing malformed", body: `{"value":"ok"} !`, wantErrMsg: "invalid character"},
		{name: "array is not an object", body: `[1]`, wantErrMsg: "cannot unmarshal array"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got target
			err := DecodeStrict(strings.NewReader(tt.body), &got)
			switch {
			case tt.wantErr != nil:
				require.True(t, errors.Is(err, tt.wantErr), "got %v", err)
			case tt.wantErrMsg != "":
				require.ErrorContains(t, err, tt.wantErrMsg)
			default:
				require.NoError(t, err)
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

// A non-object value passes through dropAccessToken untouched and is judged
// by the strict decoder.
func TestDecodeStrict_NonObjectValues(t *testing.T) {
	var s string
	require.NoError(t, DecodeStrict(strings.NewReader(`"text"`), &s))
	assert.Equal(t, "text", s)

	var m map[string]string
	require.NoError(t, DecodeStrict(strings.NewReader(`{"i":"tok","k":"v"}`), &m))
	assert.Equal(t, map[string]string{"k": "v"}, m, "the token never reaches a map target either")
}

// Dropping the access token rewrites the object, so the numbers in the other
// fields must keep their exact values through the rewrite.
//
// i を外すときは object を読み直して書き戻すので、その途中で数の値が変わらない
// ことを固定する。map[string]any で読み直すと、大きな整数は float64 に丸められ、
// 2.50 は 2.5 になる。書き戻しは空白を詰めるので、raw のバイト列は空白を含まない
// 形で比べる。
func TestDecodeStrict_DropKeepsNumbers(t *testing.T) {
	type values struct {
		ID  json.Number     `json:"id"`
		Raw json.RawMessage `json:"raw"`
	}
	var got values
	body := `{"i":"tok","id":12345678901234567891,"raw":{"b":[1,2.50,null]}}`
	require.NoError(t, DecodeStrict(strings.NewReader(body), &got))
	assert.Equal(t, json.Number("12345678901234567891"), got.ID)
	assert.Equal(t, `{"b":[1,2.50,null]}`, string(got.Raw))
}

// Every top-level "i" is dropped whatever its value is, including a
// duplicated one, and a target that declares its own top-level "i" never
// receives the token.
func TestDecodeStrict_DropsEveryTopLevelI(t *testing.T) {
	for _, body := range []string{
		`{"i":"a","value":"ok","i":"b"}`,
		`{"i":{"x":1},"value":"ok"}`,
		`{"i":null,"value":"ok"}`,
	} {
		var got target
		require.NoError(t, DecodeStrict(strings.NewReader(body), &got), body)
		assert.Equal(t, target{Value: "ok"}, got, body)
	}

	var own struct {
		I     string `json:"i"`
		Value string `json:"value"`
	}
	require.NoError(t, DecodeStrict(strings.NewReader(`{"i":"tok","value":"ok"}`), &own))
	assert.Empty(t, own.I, "the access token must not reach a plugin field named i")
	assert.Equal(t, "ok", own.Value)
}

package pluginjson

import (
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

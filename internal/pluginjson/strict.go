// Package pluginjson decodes plugin request bodies the same way in the host
// and in plugintest.
package pluginjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// ErrEmptyBody is returned by DecodeStrict when the body holds no JSON value.
var ErrEmptyBody = errors.New("リクエストボディが空です")

// ErrTrailingValue is returned by DecodeStrict when a second JSON value
// follows the first one.
var ErrTrailingValue = errors.New("trailing JSON value")

// DecodeStrict decodes exactly one JSON value from r into v, rejecting unknown
// fields and trailing values. A top-level "i" (the access token the frontend
// puts in every request body) is dropped before the check.
//
// **トップレベルの `i` だけを外す。** frontend の `misskeyApi` は認証のトークンを
// body の `i` に入れて送り、本体の認証は `i` を読んだ後の body をそのまま渡す。
// 本家もパラメータを検証する前に `i` を外すので、それに合わせる。入れ子の `i` は
// プラグインの値なので外さない。
//
// **本体の `plugin.Request.BindStrict` と plugintest の両方がこれを呼ぶ。** 判定を
// 1 か所に置き、プラグインのテストが通るのに本番だけで断られる形を作らない。
func DecodeStrict(r io.Reader, v any) error {
	dec := json.NewDecoder(r)
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		if errors.Is(err, io.EOF) {
			return ErrEmptyBody
		}
		return err
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return ErrTrailingValue
		}
		return err
	}
	raw = dropAccessToken(raw)
	strict := json.NewDecoder(bytes.NewReader(raw))
	strict.DisallowUnknownFields()
	return strict.Decode(v)
}

// dropAccessToken returns raw without its top-level "i" when raw is a JSON
// object. Any other value is returned as is.
//
// raw は 1 つ目の Decode が JSON の値として読めたものなので、map への読み直しと
// 書き戻しは失敗しない。読み直せない形があっても、元の raw のまま厳しい検査へ
// 回るだけなので、安全側に倒れる。
func dropAccessToken(raw json.RawMessage) json.RawMessage {
	if trimmed := bytes.TrimLeft(raw, " \t\r\n"); len(trimmed) == 0 || trimmed[0] != '{' {
		return raw
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw
	}
	if _, ok := fields["i"]; !ok {
		return raw
	}
	delete(fields, "i")
	out, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return out
}

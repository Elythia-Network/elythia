// Package redact removes credentials from strings that leave the process,
// such as access log lines and error-reporting payloads.
//
// 秘密パラメータの一覧をここに集約しているのは、記録先ごとに別々の一覧を
// 持つと片方だけ直して片方が漏れ続ける事故が起きるため。新しく秘密を query
// で受ける endpoint を足したら SensitiveQueryParams に追加すれば、
// アクセスログと Sentry の両方が同時に守られる。
package redact

import (
	"net/url"
	"regexp"
	"strings"
)

// Placeholder replaces the value of a sensitive parameter.
const Placeholder = "REDACTED"

// SensitiveQueryParams lists query parameter names whose values must never
// leave the process.
//
// `i` は Misskey の API token そのもの。同梱クライアントは WebSocket を
// `/streaming?i=<token>` で開くので、query を素通しすると有効な credential
// がアクセスログや Sentry イベントに平文で残る。ログ閲覧権限だけで
// アカウントを乗っ取れる状態になる。
//
// OAuth 系 (`code` / `*_token` / `client_secret`) も同じ理由で伏せる。
//
// `loginToken` は Matrix の旧来の SSO のログインで、homeserver が戻り先の query に
// 付けて返す 1 回だけ使えるトークン (#4497)。Matrix のプラグインは戻り先を
// `/plugin/matrix/callback` にするので、Elythia に届く。使われずに残ったものは、
// homeserver が決めた期限までログインに使える。
var SensitiveQueryParams = map[string]struct{}{
	"i":             {},
	"token":         {},
	"code":          {},
	"access_token":  {},
	"refresh_token": {},
	"client_secret": {},
	"secret":        {},
	"password":      {},
	"logintoken":    {},
}

// Query returns rawQuery with the values of sensitive parameters replaced by
// Placeholder. ok reports whether the query could be parsed; when it is false
// the returned string is empty and callers must not fall back to the original
// (that would leak the very values this function exists to remove).
//
// 解析できないクエリを「そのまま出す」形の fallback にしないのは、失敗が
// 漏らす方向に倒れるため。呼び出し側は捨てるか path だけを残す。
func Query(rawQuery string) (redacted string, ok bool) {
	if rawQuery == "" {
		return "", true
	}
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return "", false
	}
	changed := false
	for key, vals := range values {
		if _, sensitive := SensitiveQueryParams[strings.ToLower(key)]; !sensitive {
			continue
		}
		for i := range vals {
			vals[i] = Placeholder
		}
		changed = true
	}
	if !changed {
		return rawQuery, true
	}
	// Encode は key 順にソートするので元の並びは保たれないが、記録の用途
	// (どの endpoint に何が来たか) では問題にならない。
	return values.Encode(), true
}

// sensitivePathSegment matches the path prefixes whose next segment is a
// one-time credential: the pages opened from e-mail, and MiAuth sessions
// (including /api/miauth/:session/check).
//
// ページは frontend の router.definition.ts にある。足したらここと
// deploy/uds/nginx/mkgo.conf の map の両方に足す。/auth/:token (古いアプリ認証) は
// 入れない。引き換えに appSecret も要るので、これだけでは使えない。
var sensitivePathSegment = regexp.MustCompile(`(/(?:reset-password|signup-complete|verify-email|miauth)/)[^/#]+`)

// miauthGenToken matches the one fixed route under /miauth/. It takes no session
// in the path, so there is nothing to redact.
//
// 伏せると `/api/miauth/REDACTED` になり、アクセスログから通ったエンドポイントを数える
// 検査 (docs/ci.md の api-coverage) が、叩いたのに通っていないと読む。パス全体が一致した
// ときだけ外す。frontend の `/miauth/gen-token` や `/api/miauth/gen-token/check` では、
// この区切りがセッション ID になるので伏せる。Go の正規表現に先読みが無いので、
// sensitivePathSegment には混ぜずに先に見る。
//
// nginx の map には入れていない。検査が読むのは Elythia のログだけで、nginx の側は
// 伏せすぎるだけで済む。
var miauthGenToken = regexp.MustCompile(`^(?:https?://[^/?#]*)?/api/miauth/gen-token$`)

// URI returns rawURI with one-time credentials in the path and the values of
// sensitive query parameters replaced.
// When the query cannot be parsed only the path is returned.
func URI(rawURI string) string {
	path, query, found := strings.Cut(rawURI, "?")
	if !miauthGenToken.MatchString(path) {
		path = sensitivePathSegment.ReplaceAllString(path, "${1}"+Placeholder)
	}
	if !found {
		return path
	}
	redacted, ok := Query(query)
	if !ok {
		return path
	}
	return path + "?" + redacted
}

// HasSensitive reports whether rawQuery carries a parameter listed in
// SensitiveQueryParams. A query that cannot be parsed counts as one.
//
// 解析できないものを「含む」側に倒すのは、Query と同じく、失敗が漏らす方向に
// 倒れないようにするため。
func HasSensitive(rawQuery string) bool {
	if rawQuery == "" {
		return false
	}
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return true
	}
	for key := range values {
		if _, sensitive := SensitiveQueryParams[strings.ToLower(key)]; sensitive {
			return true
		}
	}
	return false
}

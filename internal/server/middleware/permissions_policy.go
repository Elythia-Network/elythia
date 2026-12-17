package middleware

import (
	"strings"

	"github.com/labstack/echo/v5"
)

// permissionsPolicyValue disables browser features the UI never uses.
//
// **落とすものだけを列挙する。** 未指定の機能は既定 (`self`) のままなので、
// ここに書かないことが「許可」になる。使っている機能を誤って落とすと、原因の
// 分かりにくい形で壊れる。
//
// **ソースの grep だけで判断しない。** frontend は npm 依存経由でブラウザ機能を
// 使う。実際 `camera` は当初落とす予定だったが、`/qr` の読み取りタブが
// `qr-scanner` パッケージ経由で `getUserMedia` を呼ぶ (`pages/qr.read.vue`)。
// 落とすと許可を求める前に `NotAllowedError` になり、タブを開くたびにエラー
// ダイアログが出て機能が死ぬ。**判断する前に `node_modules` と
// `frontend/built/` も見ること。**
//
// 実際に確認したうえで選んだ (ソース・`node_modules`・ビルド成果物を grep):
//
//   - `microphone`: 音声を取る経路が無い。`qr-scanner` も `audio:false` で呼ぶ
//   - `geolocation`: note に位置情報を載せる機能が無い。バンドルにも 0 件
//   - `payment`: `new PaymentRequest` / `window.PaymentRequest` はバンドルに
//     0 件 (`property-information` の HTML 属性表に `allowPaymentRequest` が
//     載っているだけ)
//
// **落とさないもの:**
//
//   - `camera`: 上記のとおり `/qr` が使う
//   - `fullscreen`: `MkUrlPreview` / `MkYouTubePlayer` の iframe が `allow` に
//     載せ、`useNativeUiForVideoAudioPlayer` ではネイティブ `<video controls>` の
//     全画面ボタンが使う
//   - `display-capture`: Sentry のフィードバック用スクリーンショットが
//     `getDisplayMedia` を呼ぶ (ビルド成果物で確認)
//
// マイクは、使うと宣言したプラグイン (plugin.BrowserAllowances.Microphone) が有効な
// ときだけ `microphone=(self)` にする (#4477。Matrix の通話など)。`/embed/` は緩めない。
// 第三者のページに iframe で埋め込まれる唯一の経路で、プラグインの画面も無い。
const permissionsPolicyValue = "microphone=(), geolocation=(), payment=()"

// permissionsPolicyWithMicrophone is permissionsPolicyValue with the
// microphone allowed for this origin.
const permissionsPolicyWithMicrophone = "microphone=(self), geolocation=(), payment=()"

// PermissionsPolicy returns a GLOBAL middleware that sets `Permissions-Policy`.
// allowMicrophone allows the microphone for this origin; it is true only when
// an enabled plugin declares that it needs it (#4477).
//
// **upstream には無い mk-go 独自の hardening** (#2782)。upstream の backend に
// `Permissions-Policy` を付ける箇所は無い。XSS が別途成立したときに、攻撃者が
// カメラやマイクへ手を伸ばす余地を先に潰しておく。
func PermissionsPolicy(allowMicrophone bool) echo.MiddlewareFunc {
	value := permissionsPolicyValue
	if allowMicrophone {
		value = permissionsPolicyWithMicrophone
	}
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			v := value
			if strings.HasPrefix(c.Request().URL.Path, "/embed/") {
				v = permissionsPolicyValue
			}
			c.Response().Header().Set("Permissions-Policy", v)
			return next(c)
		}
	}
}

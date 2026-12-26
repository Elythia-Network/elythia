package server

import (
	"net/http"
	urlpkg "net/url"
	"path/filepath"

	"github.com/elythia-network/elythia/internal/frontendutil"
	"github.com/labstack/echo/v5"
)

// staticAssetCacheControl is the Cache-Control header value used for
// long-lived browser-cached static asset routes (/twemoji, /fluent-emoji).
// 30 days matches upstream Misskey TS `ClientServerService.ts` `ms('30 days')`.
// `immutable` enables aggressive cache: the browser SKIPS revalidation
// entirely until the entry expires, eliminating repeat HTTP requests for
// already-fetched assets. Safe because the assets are content-addressed by
// hex codepoint and never mutate in place (a new emoji set ships with new
// filenames).
const staticAssetCacheControl = "public, max-age=2592000, immutable"

// assetCSP is the Content-Security-Policy upstream Misskey TS attaches to its
// asset routes (`ClientServerService.ts` / `ServerService.ts`)。
//
// `default-src 'none'` で script / frame / connect 等を全面禁止し、SVG や PNG が
// 単体で開かれたときに何も実行できないようにする。`style-src 'unsafe-inline'` は
// SVG が持つ inline style を壊さないための upstream 由来の緩和。
//
// 値は upstream の文字列そのまま。**独自に強めない。** mk-go でだけ厳しくすると、
// TS から切り替えたときに「mk-go に載せると表示が壊れる」形の差になる。
const assetCSP = "default-src 'none'; style-src 'unsafe-inline'"

// weekCacheControl is the Cache-Control upstream sends with /static-assets and
// /client-assets (`ClientServerService.ts`, `ms('7 days')` without immutable).
//
// 名前を変えずに中身を差し替えることがあるファイルなので、immutable は付けない。
const weekCacheControl = "public, max-age=604800"

// cacheOnSuccess sets Cache-Control on the 2xx and 304 responses of the routes
// it wraps.
//
// 404 などのエラーには付けない (#4590)。付けると、ファイルを足した後も、前に
// 404 を受け取ったブラウザや CDN が 7 日間それを使い続ける。
func cacheOnSuccess(value string) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			if res := echoResponse(c); res != nil {
				res.Before(func() {
					if (res.Status >= 200 && res.Status < 300) || res.Status == http.StatusNotModified {
						res.Header().Set(echo.HeaderCacheControl, value)
					}
				})
			}
			return next(c)
		}
	}
}

// serveStaticAssetDir mirrors echo.Echo.Static(prefix, root) but attaches
// the long-lived `Cache-Control` header. Used for /twemoji and
// /fluent-emoji to align with upstream Misskey TS browser cache policy.
//
// Echo's built-in `Static` does not accept middleware or response-header
// hooks, so this helper duplicates Echo's tiny `prefix+"/*"` + `c.File`
// pattern (path traversal is rejected via `filepath.Clean` per Echo's
// own implementation) and adds the header before serving.
func serveStaticAssetDir(e *echo.Echo, prefix, root string) {
	e.GET(prefix+"/*", func(c *echo.Context) error {
		p, err := urlpkg.PathUnescape(c.Param("*"))
		if err != nil {
			// malformed URL escape は client 起因なので 400 にする。echo.Static
			// は raw error を返して 500 になるが、本 helper では proper HTTP
			// semantics を優先する。
			return echo.NewHTTPError(http.StatusBadRequest, "invalid path escape")
		}
		c.Response().Header().Set("Cache-Control", staticAssetCacheControl)
		c.Response().Header().Set("Content-Security-Policy", assetCSP)
		return frontendutil.ServeFile(c, filepath.Join(root, filepath.Clean("/"+p)))
	})
}

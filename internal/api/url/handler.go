// Package url provides the /api/url endpoint for URL preview.
package url

import (
	"errors"
	"net/http"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/core/urlpreview"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/labstack/echo/v5"
)

// MaxPreviewURLBytes is the longest `url` the preview endpoint accepts.
//
// ブラウザが扱う URL の上限 (概ね 2KiB〜8KiB) に収まり、抽出した URL を切る
// 2048 バイト (parser) より少し広い。LRU の 1 件あたりの上限でもある。
const MaxPreviewURLBytes = 4096

// Handler handles the URL preview endpoint.
type Handler struct {
	fetcher *urlpreview.Fetcher
	// entityPacker は entity を包むときの依存 (role 由来の値、メディアのプロキシ等) を
	// 持つ (#3798)。組み立てで渡す。
	entityPacker *entity.Packer
}

// NewHandler creates a new URL preview handler. entityPacker is the Packer
// this Handler packs entities with (#3798); 無いとプレビューの画像の URL を
// media proxy に通さずに返すので、構築子の必須の引数で受ける (#3823)。
func NewHandler(fetcher *urlpreview.Fetcher, entityPacker *entity.Packer) *Handler {
	return &Handler{fetcher: fetcher, entityPacker: entityPacker}
}

// Preview handles GET /url (matches Misskey's endpoint path).
// フロントエンドがリンクプレビューカード表示のために呼ぶ。
func (h *Handler) Preview(c *echo.Context) error {
	// #2106 L44: upstream は lang query を summaly に渡し OGP の言語別 alternate を選ぶが、
	// mk-go は HTML を直接 parse する設計のため lang を honor できず無視する (preview の
	// 言語選択のみ乖離、実害は軽微)。
	rawURL := c.QueryParam("url")
	if rawURL == "" {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "url is required.", apierr.UUIDInvalidParam))
	}
	// **長さは取りに行く前に見る (2026-10-31 の監査)。** 応答が HTML でないとき
	// fetcher は渡された URL をそのまま結果に載せ、結果は 1 時間の LRU (1000 件)
	// に載る。上限が無いと、header に収まる約 1MiB の URL を 1000 回送るだけで
	// 約 1GiB の heap を積める (実測: 400KiB × 500 で RSS +168MiB)。title や
	// 抽出した URL は切っているのに、入力の URL だけ切っていなかった。
	if len(rawURL) > MaxPreviewURLBytes {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "url is too long.", apierr.UUIDInvalidParam))
	}

	result, err := h.fetcher.Fetch(c.Request().Context(), rawURL)
	if err != nil {
		// #2106 N18: upstream UrlPreviewService は disabled で 403 URL_PREVIEW_DISABLED、
		// 取得失敗で 422 URL_PREVIEW_FAILED を固有 UUID 付きで返す。以前は両方 200+null
		// preview を返しており frontend MkUrlPreview の !res.ok 分岐が機能しなかった。
		if errors.Is(err, urlpreview.ErrDisabled) {
			return c.JSON(http.StatusForbidden, apierr.Error("URL_PREVIEW_DISABLED",
				"URL preview is disabled", "58b36e13-d2f5-0323-b0c6-76aa9dabefb8"))
		}
		// upstream は失敗も 1 日キャッシュさせる。こちらは失敗をサーバーで 1 分覚えて
		// 使い回す (urlpreview.Fetcher、#4590) ので、同じ長さにする。1 日のままだと、
		// 1 回の失敗が、その 1 分に見た全員のブラウザに 1 日残る。
		c.Response().Header().Set("Cache-Control", "max-age=60")
		return c.JSON(http.StatusUnprocessableEntity, apierr.Error("URL_PREVIEW_FAILED",
			"Failed to get preview", "09d01cb5-53b9-4856-82e5-38a50c290a3b"))
	}

	// thumbnail (OGP og:image) / icon (favicon) は外部サイトの画像。frontend
	// (MkUrlPreview) がこれらを直接描画するため、proxy 経由に書き換えて閲覧者の
	// IP が外部サイトへ漏洩するのを防ぐ (issue #1529)。player.url は iframe embed
	// なので対象外。
	//
	// **署名は期限付きにする (#3037)。** ここで包むのは**利用者が渡した
	// URL のページに書いてあった URL**、つまり攻撃者が自由に決められる値。
	// 無期限の署名を出すと、それを貼るだけで media proxy の allowlist を
	// 恒久的に迂回できる (allowlist は mk-go 独自の硬化で、upstream の
	// `/proxy` は元から open proxy なので「退化」の概念が無い)。
	result.Thumbnail = h.entityPacker.ProxyUserSuppliedMediaURLPtr(result.Thumbnail)
	result.Icon = h.entityPacker.ProxyUserSuppliedMediaURLPtr(result.Icon)
	// #2106 N18: upstream は成功 preview を 1 日キャッシュさせる。
	c.Response().Header().Set("Cache-Control", "max-age=86400, immutable")
	return c.JSON(http.StatusOK, result)
}

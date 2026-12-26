package federation

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/labstack/echo/v5"
)

// Peers handles GET /api/v1/instance/peers.
//
// Mastodon-compatible peer listing: a flat JSON array of the hosts this
// instance knows about, excluding suspended ones. Used by fediverse crawlers
// and statistics sites (fediverse.observer など) to map federation topology.
//
// upstream Misskey は endpoints/ 配下ではなく ApiServerService.ts で fastify に
// 直接登録している (#2245)。実装も `select: {host: true}` /
// `where: {suspensionState: 'none'}` の全件走査のみで、blocked / silenced や
// isNotResponding では絞らず limit も持たない。ここで独自のフィルタを足すと
// 統計サイトから見たピア一覧が TS 実装と食い違うので、同じ条件のままにする。
//
// federation/instances (Misskey 独自 API) とは別物で、あちらは instance
// オブジェクトの詳細を返す。こちらは host 文字列のみ。
func (h *Handler) Peers(c *echo.Context) error {
	if h.svc == nil {
		return c.JSON(http.StatusOK, []string{})
	}
	// 一覧は instance の全行なので、符号化した本文ごと publicTotalsTTL の間使い回す
	// (#4584)。
	body, err := h.peers.get(h.now, func() ([]byte, error) {
		hosts, err := h.svc.PeerHosts()
		if err != nil {
			return nil, err
		}
		// nil を返すと JSON が null になる。upstream は必ず配列を返すので
		// 空でも [] になるよう正規化する。
		if hosts == nil {
			hosts = []string{}
		}
		body, err := json.Marshal(hosts)
		// c.JSON と同じ本文にする (末尾に改行が付く)。
		return append(body, '\n'), err
	})
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	// ?pretty は c.JSON と同じ字下げで返す (/api/meta と同じ扱い、#4239)。
	if _, pretty := c.QueryParams()["pretty"]; pretty {
		var buf bytes.Buffer
		if err := json.Indent(&buf, body, "", "  "); err == nil {
			body = buf.Bytes()
		}
	}
	return c.JSONBlob(http.StatusOK, body)
}

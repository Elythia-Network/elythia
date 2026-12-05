package admin

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/labstack/echo/v5"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/api/jsnum"
	"github.com/elythia-network/elythia/internal/api/pagination"
	"github.com/elythia-network/elythia/internal/core/inboundipblock"
	coreinstance "github.com/elythia-network/elythia/internal/core/instance"
	"github.com/elythia-network/elythia/internal/misc/ipnorm"
	"github.com/elythia-network/elythia/internal/misc/jsdate"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// FederationInboundIPReader reads the recorded source IPs of remote servers
// (repository.FederationInboundIPRepository, #4339).
type FederationInboundIPReader interface {
	ListByHost(host string, limit int) ([]model.FederationInboundIP, error)
	ListByIP(ip string, limit int) ([]model.FederationInboundIP, error)
	ListByPrefix(prefix string, limit int) ([]model.FederationInboundIP, error)
}

// SetFederationInboundIPReader wires the reader of admin/federation/inbound-ips.
func (h *Handler) SetFederationInboundIPReader(r FederationInboundIPReader) {
	h.inboundIPReader = r
}

const (
	inboundIPDefaultLimit = 30
	inboundIPMaxLimit     = 100
)

type inboundIPItem struct {
	Host        string      `json:"host"`
	IP          string      `json:"ip"`
	FirstSeenAt jsdate.Time `json:"firstSeenAt"`
	LastSeenAt  jsdate.Time `json:"lastSeenAt"`
	Count       int64       `json:"count"`
}

type inboundIPResponse struct {
	// RetentionDays is how long a record is kept after it was last seen, so
	// the page can say that older deliveries are not listed.
	RetentionDays int `json:"retentionDays"`
	// LoggingEnabled is whether IP logging (meta.enableIpLogging) is on. When
	// it is off, nothing new is recorded and only the rows left are listed.
	LoggingEnabled bool            `json:"loggingEnabled"`
	Items          []inboundIPItem `json:"items"`
}

// FederationInboundIPs handles POST /api/admin/federation/inbound-ips.
//
// **Elythia 独自 endpoint** (#4339)。受信の署名を確かめた配送の送り元の IP を、
// `host` を渡せばそのサーバーの IP の一覧を、`ip` を渡せばその IP から送ってきた
// サーバーの一覧を、最後に見た順に返す。どちらか 1 つだけを渡す。`ip` には、受信を
// 止める一覧 (#4340) と同じ広さまでの CIDR の範囲も渡せる (止める前の確認に使う)。
//
// **同じ IP から送ってきたことは、同じ運営者であることを意味しない。** 配送を中継する
// サービスや大きなホスティングでは、多くのサーバーが同じ IP から送ってくる。
func (h *Handler) FederationInboundIPs(c *echo.Context) error {
	if h.inboundIPReader == nil || h.metaRepo == nil {
		// **空の結果を返さない。** 「記録が無い」という誤った事実になる (#2792)。
		slog.Error("admin/federation/inbound-ips: dependencies are not wired")
		return apierr.JSONInternalError(c)
	}
	var req struct {
		Host  string     `json:"host"`
		IP    string     `json:"ip"`
		Limit *jsnum.Int `json:"limit"`
	}
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	limit, ok := pagination.ResolveLimit(req.Limit.IntPtr(), inboundIPDefaultLimit, inboundIPMaxLimit)
	if !ok {
		return apierr.JSONInvalidParam(c)
	}
	if req.Host != "" && req.IP != "" {
		// 宣言 (anyOf、elythia_paramdefs.json) は「どちらかがある」までしか表せず、両方
		// あっても通すので、INVALID_PARAM ではなく専用のエラーにする (本家の
		// BOTH_WITH_REPLIES_AND_WITH_FILES と同じ形)。
		return c.JSON(http.StatusBadRequest, apierr.Error("BOTH_HOST_AND_IP", "Specify either host or ip, not both.", "4d25329d-c5c6-4d5d-94ea-ffdf58752668"))
	}
	if req.Host == "" && req.IP == "" {
		// どちらも無い・空文字は宣言が先に弾く。宣言を通らない経路 (テストなど) のための守り。
		return apierr.JSONInvalidParam(c)
	}

	var rows []model.FederationInboundIP
	var err error
	if req.Host != "" {
		host := normalizeRequestHost(req.Host)
		if host == "" {
			// 宣言は通る値 (空白だけなど) なので、INVALID_PARAM にしない (宣言が受け入れる
			// 値に INVALID_PARAM を返さない、param-shadow.md)。
			return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_HOST", "The host is not a host name.", "6a81edc6-994b-4e52-a223-a39dbd261512"))
		}
		rows, err = h.inboundIPReader.ListByHost(host, limit)
	} else if strings.Contains(req.IP, "/") {
		// CIDR の範囲 (#4340)。受信を止める前に、その範囲から送ってきたサーバーを見るため。
		// 広さの上限は、止める一覧と同じ規則 (inboundipblock.ParseEntry) にする。
		p, err2 := inboundipblock.ParseEntry(req.IP)
		if err2 != nil {
			return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_IP", "The ip is not an IP address or a CIDR range no wider than /16 (IPv4) or /32 (IPv6).", "c6e3aa97-a2bc-4097-bc0a-535202441e20"))
		}
		rows, err = h.inboundIPReader.ListByPrefix(p.String(), limit)
	} else {
		// 記録側は正規形しか書かないので、正規化して完全一致で引く。
		ip, ok := ipnorm.Normalize(req.IP)
		if !ok {
			// 宣言は文字列なら通すので、INVALID_PARAM にしない (理由は INVALID_HOST と同じ)。
			return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_IP", "The ip is not an IP address or a CIDR range no wider than /16 (IPv4) or /32 (IPv6).", "c6e3aa97-a2bc-4097-bc0a-535202441e20"))
		}
		rows, err = h.inboundIPReader.ListByIP(ip, limit)
	}
	if err != nil {
		slog.Error("admin/federation/inbound-ips: lookup failed", "error", err)
		return apierr.JSONInternalError(c)
	}
	// **記録が有効かと、記録があるかを別々に返す** (admin/ip/accounts と同じ)。無効にした後も
	// 残っている記録は出せる。読めなければ 500 にする — false を返すと「記録は無効です」と
	// 確かめていない事実を画面に出すことになる。
	m, err := h.metaRepo.Fetch()
	if err != nil || m == nil {
		slog.Error("admin/federation/inbound-ips: meta fetch failed", "error", err)
		return apierr.JSONInternalError(c)
	}
	out := inboundIPResponse{
		LoggingEnabled: m.EnableIPLogging,
		RetentionDays:  retentionDays(coreinstance.InboundIPRetention),
		Items:          make([]inboundIPItem, 0, len(rows)),
	}
	for _, r := range rows {
		out.Items = append(out.Items, inboundIPItem{
			Host: r.Host, IP: r.IP, Count: r.Count,
			FirstSeenAt: jsdate.NewTime(r.FirstSeenAt), LastSeenAt: jsdate.NewTime(r.LastSeenAt),
		})
	}
	return c.JSON(http.StatusOK, out)
}

var _ FederationInboundIPReader = (repository.FederationInboundIPRepository)(nil)

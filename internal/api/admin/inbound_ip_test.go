package admin_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

type stubInboundIPReader struct {
	rows     []model.FederationInboundIP
	err      error
	byHost   []string
	byIP     []string
	byPrefix []string
	gotLimit int
}

func (s *stubInboundIPReader) ListByHost(host string, limit int) ([]model.FederationInboundIP, error) {
	s.byHost, s.gotLimit = append(s.byHost, host), limit
	return s.rows, s.err
}

func (s *stubInboundIPReader) ListByPrefix(prefix string, limit int) ([]model.FederationInboundIP, error) {
	s.byPrefix, s.gotLimit = append(s.byPrefix, prefix), limit
	return s.rows, s.err
}

func (s *stubInboundIPReader) ListByIP(ip string, limit int) ([]model.FederationInboundIP, error) {
	s.byIP, s.gotLimit = append(s.byIP, ip), limit
	return s.rows, s.err
}

// host で引くとそのサーバーの IP を、ip で引くとその IP から送ってきたサーバーを返す (#4339)。
func TestFederationInboundIPs(t *testing.T) {
	h, _, metaRepo, _ := newTestHandler(t)
	metaRepo.Meta.EnableIPLogging = true
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	r := &stubInboundIPReader{rows: []model.FederationInboundIP{
		{Host: "a.example", IP: "203.0.113.1", FirstSeenAt: at, LastSeenAt: at.Add(time.Hour), Count: 3},
	}}
	h.SetFederationInboundIPReader(r)

	rec := doPost(h.FederationInboundIPs, `{"host":"A.Example"}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"retentionDays":90,"loggingEnabled":true,"items":[
		{"host":"a.example","ip":"203.0.113.1","firstSeenAt":"2026-12-01T00:00:00.000Z","lastSeenAt":"2026-12-01T01:00:00.000Z","count":3}
	]}`, rec.Body.String())
	assert.Equal(t, []string{"a.example"}, r.byHost, "host は正規化して引く")
	assert.Equal(t, 30, r.gotLimit, "既定の件数")

	rec = doPost(h.FederationInboundIPs, `{"ip":"2001:DB8::0001","limit":5}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, []string{"2001:db8::1"}, r.byIP, "IP は正規化して引く")
	assert.Equal(t, 5, r.gotLimit)

	// CIDR の範囲は、正規の形 (ホストの部分を落とした形) で範囲として引く (#4340)。
	rec = doPost(h.FederationInboundIPs, `{"ip":"203.0.113.77/24"}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, []string{"203.0.113.0/24"}, r.byPrefix)
	assert.Equal(t, []string{"2001:db8::1"}, r.byIP, "範囲は 1 つの IP として引かない")
	// 広すぎる範囲は、止める一覧と同じ規則で弾く。
	rec = doPost(h.FederationInboundIPs, `{"ip":"10.0.0.0/8"}`, adminUser)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), `"code":"INVALID_IP"`)
	assert.Equal(t, []string{"203.0.113.0/24"}, r.byPrefix)

	r.rows = nil
	rec = doPost(h.FederationInboundIPs, `{"ip":"203.0.113.9"}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"retentionDays":90,"loggingEnabled":true,"items":[]}`, rec.Body.String(), "無ければ空の配列 (null にしない)")

	// 記録を無効にしても、残っている記録は出し、無効であることを返す。
	metaRepo.Meta.EnableIPLogging = false
	rec = doPost(h.FederationInboundIPs, `{"ip":"203.0.113.9"}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"loggingEnabled":false`)
}

// 引数の誤りは 400、未配線と読めないときは 500 (空を返して「記録が無い」と見せない)。
func TestFederationInboundIPs_Errors(t *testing.T) {
	h, _, metaRepo, _ := newTestHandler(t)
	rec := doPost(h.FederationInboundIPs, `{"host":"a.example"}`, adminUser)
	assert.Equal(t, http.StatusInternalServerError, rec.Code, "未配線")

	r := &stubInboundIPReader{}
	h.SetFederationInboundIPReader(r)
	for name, body := range map[string]string{
		"neither":    `{}`,
		"limit 0":    `{"host":"a.example","limit":0}`,
		"limit 101":  `{"host":"a.example","limit":101}`,
		"limit type": `{"host":"a.example","limit":"5"}`,
	} {
		rec := doPost(h.FederationInboundIPs, body, adminUser)
		assert.Equal(t, http.StatusBadRequest, rec.Code, name)
	}
	// 宣言 (anyOf) は通る値には、INVALID_PARAM ではなく専用のエラーを返す。
	for body, code := range map[string]string{
		`{"host":"a.example","ip":"203.0.113.1"}`: "BOTH_HOST_AND_IP",
		`{"ip":"not-an-ip"}`:                      "INVALID_IP",
		`{"host":"   "}`:                          "INVALID_HOST",
	} {
		rec := doPost(h.FederationInboundIPs, body, adminUser)
		assert.Equal(t, http.StatusBadRequest, rec.Code, body)
		assert.Contains(t, rec.Body.String(), `"code":"`+code+`"`, body)
	}
	assert.Empty(t, r.byHost)
	assert.Empty(t, r.byIP)

	r.err = errors.New("db down")
	rec = doPost(h.FederationInboundIPs, `{"host":"a.example"}`, adminUser)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)

	// 記録の設定を読めなければ、「記録は無効」と見せずに 500 にする。
	r.err = nil
	metaRepo.FetchErr = errors.New("db down")
	rec = doPost(h.FederationInboundIPs, `{"host":"a.example"}`, adminUser)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

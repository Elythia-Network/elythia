package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// 管理画面の API で変えた経路と IPv4/IPv6 が、外向きの接続が引くのと同じ設定に
// その場で入る (#4511)。admin の handler へ書き込みの口を渡し忘れると、API は
// 500 を返す (別の設定を作って渡すと、接続には効かない)。
func TestNewServer_UpdateInstanceWritesTheOutboundPolicyTheTransportReads(t *testing.T) {
	db := serverIntegrationDB
	if db == nil {
		t.Skip("PostgreSQL unavailable")
	}
	const rootID, rootToken, instID, host = "ohpadm4511root", "ohpadm4511token0", "ohpadm4511inst", "ohpadm4511.example"
	cleanup := func() {
		db.Exec(`DELETE FROM "moderation_log" WHERE "userId" = ?`, rootID)
		db.Exec(`DELETE FROM "user" WHERE id = ?`, rootID)
		db.Exec(`DELETE FROM "instance" WHERE id = ?`, instID)
	}
	cleanup()
	t.Cleanup(cleanup)
	tok := rootToken
	require.NoError(t, repository.NewUserRepository(db).Create(&model.User{ID: rootID, Username: rootID, UsernameLower: rootID, Token: &tok, IsRoot: true, AvatarDecorations: datatypes.JSON([]byte("[]"))}))
	require.NoError(t, db.Create(&model.Instance{ID: instID, Host: host, FirstRetrievedAt: time.Now(), SuspensionState: model.SuspensionStateNone}).Error)

	srv := newServerWithConfig(t, func(*config.Config) {})
	hp := srv.outboundHostPolicies()
	require.NotNil(t, hp)
	_, found := hp.Lookup(host)
	require.False(t, found)

	req := httptest.NewRequest(http.MethodPost, "/api/admin/federation/update-instance",
		bytes.NewReader([]byte(`{"host":"`+host+`","outboundRoute":"direct","outboundAddressFamily":"ipv6"}`)))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	req.Header.Set(echo.HeaderAuthorization, "Bearer "+rootToken)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

	p, found := hp.Lookup(host)
	require.True(t, found, "外向きの接続が引く設定に入っていない")
	assert.Equal(t, repository.InstanceOutboundPolicy{Route: repository.OutboundRouteDirect, Family: repository.OutboundFamilyIPv6}, p)
}

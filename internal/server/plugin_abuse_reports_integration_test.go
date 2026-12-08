package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	redis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/core/cache"
	"github.com/elythia-network/elythia/internal/core/pluginabuse"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/elythia-network/elythia/plugin"
)

// abuseReportJob is one recorded abuse report event delivery.
type abuseReportJob struct {
	call fakeQueueCall
	ev   pluginabuse.Event
}

func (r *pluginJobRecorder) abuseReportJobs(t *testing.T, pluginName string) []abuseReportJob {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []abuseReportJob
	for _, c := range r.calls {
		if c.taskType != queue.PluginAbuseReportTaskType(pluginName) {
			continue
		}
		var ev pluginabuse.Event
		require.NoError(t, json.Unmarshal(c.payload, &ev))
		out = append(out, abuseReportJob{call: c, ev: ev})
	}
	return out
}

// pluginAbuseReportsHarness is a full server (web + queue role) with two
// plugins, backed by the real database (#3182).
//
//   - triage: 通報のイベントの handler を宣言している
//   - quiet: 宣言していない
type pluginAbuseReportsHarness struct {
	*pluginAccountsHarness
	rec      *pluginJobRecorder
	mu       sync.Mutex
	received []plugin.AbuseReportEvent
	fail     error
}

func newPluginAbuseReportsHarness(t *testing.T) *pluginAbuseReportsHarness {
	t.Helper()
	if serverIntegrationDB == nil {
		t.Skip("PostgreSQL unavailable")
	}
	t.Setenv(config.EnvOnlyServer, "")
	t.Setenv(config.EnvOnlyQueue, "")
	t.Chdir(t.TempDir())

	mr := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { require.NoError(t, redisClient.Close()) })
	redisClients := &cache.RedisClients{
		Default: redisClient, Pubsub: redisClient, JobQueue: redisClient,
		Timelines: redisClient, Reactions: redisClient,
	}
	redisPort, err := strconv.Atoi(mr.Port())
	require.NoError(t, err)
	redisOptions := config.RedisOptions{Host: mr.Host(), Port: redisPort}
	cfg := &config.Config{
		URL: "http://example.test", Host: "example.test", Hostname: "example.test",
		Scheme: "http", WsScheme: "ws", ID: "aidx", TestMode: true,
		JobQueueDriver: "mkq", MediaProxySecret: []byte("test-secret"),
		Redis: redisOptions, RedisForPubsub: redisOptions, RedisForJobQueue: redisOptions,
		RedisForTimelines: redisOptions, RedisForReactions: redisOptions,
	}

	h := &pluginAbuseReportsHarness{
		pluginAccountsHarness: &pluginAccountsHarness{t: t, db: serverIntegrationDB},
		rec:                   &pluginJobRecorder{handlers: map[string]driver.HandlerFunc{}},
	}
	defs := []plugin.Definition{
		{Name: "triage", APIVersion: plugin.APIVersion, AbuseReports: func(_ plugin.Context, a plugin.AbuseReports) error {
			a.Handle(func(_ context.Context, ev plugin.AbuseReportEvent) error {
				h.mu.Lock()
				defer h.mu.Unlock()
				h.received = append(h.received, ev)
				return h.fail
			})
			return nil
		}},
		{Name: "quiet", APIVersion: plugin.APIVersion, Jobs: func(plugin.Context, plugin.Jobs) error { return nil }},
	}
	srv, err := newServer(cfg, h.db, redisClients, defs, noopStorage, func(s *Server) {
		rd := &pluginRecordingDriver{Driver: s.queueDriver, rec: h.rec}
		s.queueClient = queue.NewClient(rd)
		s.queueServer = queue.NewServer(rd)
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	h.srv = srv
	return h
}

func (h *pluginAbuseReportsHarness) waitJob(typ, reportID string) abuseReportJob {
	h.t.Helper()
	var found abuseReportJob
	require.Eventually(h.t, func() bool {
		for _, j := range h.rec.abuseReportJobs(h.t, "triage") {
			if j.ev.Type == typ && (reportID == "" || j.ev.ReportID == reportID) {
				found = j
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond, "triage の %s が積まれない", typ)
	return found
}

func (h *pluginAbuseReportsHarness) run(j abuseReportJob) error {
	h.t.Helper()
	fn := h.rec.handler(j.call.taskType)
	require.NotNil(h.t, fn, "%s の handler が登録されていない", j.call.taskType)
	return fn(context.Background(), driver.RawTask{TypeName: j.call.taskType, Body: j.call.payload})
}

func cleanupPluginAbuseReportRows(t *testing.T, h *pluginAbuseReportsHarness, ids []string, usernames ...string) {
	t.Helper()
	clean := func() {
		h.db.Exec(`DELETE FROM "abuse_user_report" WHERE "reporterId" IN ? OR "targetUserId" IN ?`, ids, ids)
		h.db.Exec(`DELETE FROM "moderation_log" WHERE "userId" IN ?`, ids)
	}
	clean()
	t.Cleanup(clean)
	cleanupPluginAccountUsers(t, h.db, usernames...)
}

// ローカルの通報 (users/report-abuse) と解決 (admin/resolve-abuse-user-report) を
// 本体の API で行い、宣言したプラグインの専用キューに created / resolved が
// 積まれ、queue ロールが登録した handler に届くこと (#3182)。handler の失敗は
// キューへ返して再試行させる。
func TestPluginAbuseReports_DeliversCreatedAndResolved_RealDB(t *testing.T) {
	h := newPluginAbuseReportsHarness(t)
	ids := []string{"paralice", "parbob", "paradmin"}
	cleanupPluginAbuseReportRows(t, h, ids, "par_alice", "par_bob", "par_admin")
	createLocalUser(t, h.db, "paralice", "par_alice", "paralicetoken016", "alice-pass", false)
	createLocalUser(t, h.db, "parbob", "par_bob", "parbobbtoken0016", "bob-pass", false)
	createLocalUser(t, h.db, "paradmin", "par_admin", "paradmintoken016", "admin-pass", true)
	const alice, admin = "paralicetoken016", "paradmintoken016"

	h.mu.Lock()
	h.fail = errors.New("handler down")
	h.mu.Unlock()

	rec := h.do(http.MethodPost, "/api/users/report-abuse", alice, map[string]any{"userId": "parbob", "comment": "spam spam"})
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	created := h.waitJob(pluginabuse.TypeCreated, "")
	var report model.AbuseUserReport
	require.NoError(t, h.db.Where(`"reporterId" = ?`, "paralice").First(&report).Error, "通報は保存されている")
	assert.Equal(t, report.ID, created.ev.ReportID)
	assert.Equal(t, "parbob", created.ev.TargetUserID)
	assert.Equal(t, "paralice", created.ev.ReporterID)
	assert.False(t, created.ev.Remote)
	assert.NotContains(t, string(created.call.payload), "spam spam", "本文は載せない")
	assert.Empty(t, h.rec.abuseReportJobs(t, "quiet"), "宣言していないプラグインには積まない")

	// 専用キューへ、再試行と backoff を付けて積む。
	o := driver.ApplyEnqueueOptions(created.call.opts)
	assert.Equal(t, queue.PluginQueueName("triage"), o.Queue)
	assert.Equal(t, queue.PluginNotificationMaxAttempts-1, o.MaxRetry)
	assert.Equal(t, driver.BackoffExponential, o.BackoffType)

	// 解決。
	rec = h.do(http.MethodPost, "/api/admin/resolve-abuse-user-report", admin, map[string]any{"reportId": report.ID, "resolvedAs": "accept"})
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	resolved := h.waitJob(pluginabuse.TypeResolved, report.ID)
	assert.Equal(t, "accept", resolved.ev.ResolvedAs)
	assert.Equal(t, "paradmin", resolved.ev.ResolvedBy)
	assert.NotEqual(t, created.ev.ID, resolved.ev.ID)

	// worker が handler を呼ぶ。失敗はキューへ返して再試行させる。
	err := h.run(created)
	require.Error(t, err, "handler のエラーをキューへ返す (再試行させる)")
	assert.NotErrorIs(t, err, driver.ErrSkipRetry)
	h.mu.Lock()
	h.fail = nil
	h.mu.Unlock()
	require.NoError(t, h.run(created))
	require.NoError(t, h.run(resolved))
	h.mu.Lock()
	got := append([]plugin.AbuseReportEvent(nil), h.received...)
	h.mu.Unlock()
	require.Len(t, got, 3)
	assert.Equal(t, got[0].ID, got[1].ID, "再試行は同じ ID で届く")
	assert.Equal(t, plugin.AbuseReportEvent{
		ID: created.ev.ID, Type: plugin.AbuseReportCreated, ReportID: report.ID,
		TargetUserID: "parbob", ReporterID: "paralice", CreatedAt: created.ev.CreatedAt,
	}, got[1])
	assert.Equal(t, plugin.AbuseReportResolved, got[2].Type)
	assert.Equal(t, "accept", got[2].ResolvedAs)
}

// キューへ積めなくても (Redis の障害など)、通報と解決は成功する (#3182)。
func TestPluginAbuseReports_EnqueueFailureDoesNotFailTheReport_RealDB(t *testing.T) {
	h := newPluginAbuseReportsHarness(t)
	ids := []string{"pafalice", "pafbob", "pafadmin"}
	cleanupPluginAbuseReportRows(t, h, ids, "paf_alice", "paf_bob", "paf_admin")
	createLocalUser(t, h.db, "pafalice", "paf_alice", "pafalicetoken016", "alice-pass", false)
	createLocalUser(t, h.db, "pafbob", "paf_bob", "pafbobbtoken0016", "bob-pass", false)
	createLocalUser(t, h.db, "pafadmin", "paf_admin", "pafadmintoken016", "admin-pass", true)
	h.rec.mu.Lock()
	h.rec.enqueueErr = errors.New("redis down")
	h.rec.mu.Unlock()

	rec := h.do(http.MethodPost, "/api/users/report-abuse", "pafalicetoken016", map[string]any{"userId": "pafbob", "comment": "spam"})
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	var report model.AbuseUserReport
	require.NoError(t, h.db.Where(`"reporterId" = ?`, "pafalice").First(&report).Error)
	rec = h.do(http.MethodPost, "/api/admin/resolve-abuse-user-report", "pafadmintoken016", map[string]any{"reportId": report.ID})
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	require.NoError(t, h.db.First(&report, "id = ?", report.ID).Error)
	assert.True(t, report.Resolved)
	assert.Empty(t, h.rec.abuseReportJobs(t, "triage"))
}

// 積む処理が詰まっても (Redis が応答しないなど)、通報と解決の API は期限
// (pluginabuse の 5 秒) で諦めて返る (#3182)。期限が無いと、Redis が戻るまで
// 通報の API が返らない。
func TestPluginAbuseReports_StalledEnqueueIsBounded_RealDB(t *testing.T) {
	h := newPluginAbuseReportsHarness(t)
	ids := []string{"pasalice", "pasbob", "pasadmin"}
	cleanupPluginAbuseReportRows(t, h, ids, "pas_alice", "pas_bob", "pas_admin")
	createLocalUser(t, h.db, "pasalice", "pas_alice", "pasalicetoken016", "alice-pass", false)
	createLocalUser(t, h.db, "pasbob", "pas_bob", "pasbobbtoken0016", "bob-pass", false)
	createLocalUser(t, h.db, "pasadmin", "pas_admin", "pasadmintoken016", "admin-pass", true)
	h.rec.mu.Lock()
	h.rec.enqueueStall = true
	h.rec.mu.Unlock()

	// 期限の 5 秒に余裕を持たせた上限。期限が無ければ ctx が終わらないので返らない。
	const bound = 15 * time.Second
	timed := func(path, token string, body map[string]any) int {
		t.Helper()
		done := make(chan int, 1)
		go func() { done <- h.do(http.MethodPost, path, token, body).Code }()
		select {
		case code := <-done:
			return code
		case <-time.After(bound):
			t.Fatalf("%s が %s 以内に返らない (積む処理に期限が無い)", path, bound)
			return 0
		}
	}

	require.Equal(t, http.StatusNoContent, timed("/api/users/report-abuse", "pasalicetoken016", map[string]any{"userId": "pasbob", "comment": "spam"}))
	var report model.AbuseUserReport
	require.NoError(t, h.db.Where(`"reporterId" = ?`, "pasalice").First(&report).Error)
	require.Equal(t, http.StatusNoContent, timed("/api/admin/resolve-abuse-user-report", "pasadmintoken016", map[string]any{"reportId": report.ID}))
	require.NoError(t, h.db.First(&report, "id = ?", report.ID).Error)
	assert.True(t, report.Resolved)
	assert.Empty(t, h.rec.abuseReportJobs(t, "triage"))
}

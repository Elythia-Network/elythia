package diag

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/core/fsck"
	"github.com/elythia-network/elythia/internal/core/selfcheck"
	"github.com/elythia-network/elythia/internal/testutil"
)

// writeConfig writes a minimal configuration file and returns its path.
func writeConfig(t *testing.T, port int, extra string) string {
	t.Helper()
	dead := testutil.DeadPort(t)
	body := fmt.Sprintf(`url: http://127.0.0.1:%d/
port: %d
db:
  host: 127.0.0.1
  port: %d
  db: none
  user: none
  pass: none
%s`, dead, port, dead, extra)
	path := filepath.Join(t.TempDir(), "default.yml")
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	return path
}

// testEnv returns an env that writes to buffers and never touches globals.
func testEnv() (env, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	e := defaultEnv()
	e.stdout = &stdout
	e.stderr = &stderr
	e.silenceRedis = func() {}
	return e, &stdout, &stderr
}

func TestDefaultEnv_UsesProcessStreamsAndRealDB(t *testing.T) {
	e := defaultEnv()
	assert.Equal(t, os.Stdout, e.stdout)
	assert.Equal(t, os.Stderr, e.stderr)
	assert.NotNil(t, e.openDB)
	assert.NotNil(t, e.closeDB)
	assert.NotNil(t, e.silenceRedis)
	assert.Equal(t, "migration", e.migrationsDir)
	assert.Equal(t, "migration/local", e.localMigrationsDir)
}

func TestSubcommands_FlagHandling(t *testing.T) {
	runners := map[string]func(env, []string) int{
		"config-dump": configDump,
		"healthcheck": healthcheck,
		"doctor":      doctor,
		"fsck":        runFsck,
	}
	for name, run := range runners {
		t.Run(name+" help", func(t *testing.T) {
			e, _, stderr := testEnv()
			assert.Equal(t, 0, run(e, []string{"-h"}))
			assert.Contains(t, stderr.String(), "Usage: elythia "+name)
			assert.Contains(t, stderr.String(), "-config")
		})
		t.Run(name+" bad flag", func(t *testing.T) {
			e, _, _ := testEnv()
			assert.Equal(t, 2, run(e, []string{"-nope"}))
		})
		t.Run(name+" missing config", func(t *testing.T) {
			e, _, stderr := testEnv()
			assert.Equal(t, 1, run(e, []string{"-config", filepath.Join(t.TempDir(), "absent.yml")}))
			assert.Contains(t, stderr.String(), name+": ")
		})
	}
}

// 公開している関数が実際に既定の env で動くことを、副作用の無い経路で確かめる。
func TestExportedEntryPoints_ReturnCodes(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.yml")
	assert.Equal(t, 1, ConfigDump([]string{"-config", missing}))
	assert.Equal(t, 1, Healthcheck([]string{"-config", missing}))
	assert.Equal(t, 1, Doctor([]string{"-config", missing}))
	assert.Equal(t, 1, Fsck([]string{"-config", missing}))
}

func TestFsck_HasFixFlag(t *testing.T) {
	e, _, stderr := testEnv()
	assert.Equal(t, 0, runFsck(e, []string{"-h"}))
	assert.Contains(t, stderr.String(), "-fix")
}

func TestConfigDump_PrintsResolvedConfig(t *testing.T) {
	e, stdout, stderr := testEnv()
	path := writeConfig(t, 4321, "")
	assert.Equal(t, 0, configDump(e, []string{"-config", path}))
	assert.Contains(t, stdout.String(), "4321")
	assert.Empty(t, stderr.String())
}

func TestConfigDump_RoleConflictStillDumps(t *testing.T) {
	t.Setenv(config.EnvOnlyServer, "1")
	t.Setenv(config.EnvOnlyQueue, "1")
	e, stdout, stderr := testEnv()
	path := writeConfig(t, 4321, "")
	assert.Equal(t, 0, configDump(e, []string{"-config", path}))
	assert.Contains(t, stderr.String(), "config-dump: ")
	assert.NotEmpty(t, stdout.String())
}

func TestHealthcheck(t *testing.T) {
	serve := func(t *testing.T, status int) int {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/healthz", r.URL.Path)
			w.WriteHeader(status)
		}))
		t.Cleanup(srv.Close)
		_, portStr, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
		require.NoError(t, err)
		port, err := strconv.Atoi(portStr)
		require.NoError(t, err)
		return port
	}

	t.Run("ok", func(t *testing.T) {
		e, _, stderr := testEnv()
		path := writeConfig(t, serve(t, http.StatusOK), "")
		assert.Equal(t, 0, healthcheck(e, []string{"-config", path}))
		assert.Empty(t, stderr.String())
	})
	t.Run("non-200", func(t *testing.T) {
		e, _, stderr := testEnv()
		path := writeConfig(t, serve(t, http.StatusServiceUnavailable), "")
		assert.Equal(t, 1, healthcheck(e, []string{"-config", path}))
		assert.Contains(t, stderr.String(), "healthcheck: status 503")
	})
	t.Run("nothing listening", func(t *testing.T) {
		e, _, stderr := testEnv()
		path := writeConfig(t, testutil.DeadPort(t), "")
		assert.Equal(t, 1, healthcheck(e, []string{"-config", path}))
		assert.Contains(t, stderr.String(), "healthcheck: ")
	})
}

func TestDoctor_UnreachableDependenciesFail(t *testing.T) {
	e, stdout, _ := testEnv()
	path := writeConfig(t, 3000, "")
	assert.Equal(t, 1, doctor(e, []string{"-config", path}))
	assert.Contains(t, stdout.String(), "FAIL")
}

func TestDoctor_WithDatabaseAndRedis(t *testing.T) {
	e, stdout, _ := testEnv()
	db := testutil.MustOpenTestDB()
	e.openDB = func(*config.Config) (*gorm.DB, error) { return db, nil }
	closed := false
	e.closeDB = func(got *gorm.DB) {
		closed = true
		closeDB(got)
	}
	// Redis は繋がらない宛先にする。接続を作る枝を通すことが目的で、
	// 検査そのものは FAIL になる。
	path := writeConfig(t, 3000, fmt.Sprintf("redis:\n  host: 127.0.0.1\n  port: %d\n", testutil.DeadPort(t)))
	assert.Equal(t, 1, doctor(e, []string{"-config", path}))
	assert.True(t, closed, "doctor must close the DB it opened")
	assert.Contains(t, stdout.String(), "FAIL")
}

// Redis に UNIX ソケットで繋ぐ構成でも、サーバーと同じ宛先を確かめる (#4575)。
func TestOpenDoctorRedis(t *testing.T) {
	assert.Nil(t, openDoctorRedis(&config.Config{}), "no Redis is configured")

	mr := miniredis.RunT(t)
	sock := filepath.Join(t.TempDir(), "r.sock")
	ln, err := net.Listen("unix", sock)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				up, err := net.Dial("tcp", mr.Addr())
				if err != nil {
					return
				}
				defer func() { _ = up.Close() }()
				go func() { _, _ = io.Copy(up, conn) }()
				_, _ = io.Copy(conn, up)
			}()
		}
	}()

	port, err := strconv.Atoi(mr.Port())
	require.NoError(t, err)
	for name, opts := range map[string]config.RedisOptions{
		"path":               {Path: sock},
		"path over host":     {Path: sock, Host: "192.0.2.1", Port: 6379},
		"host as a socket":   {Host: sock, Port: 6379},
		"tcp host and port ": {Host: mr.Host(), Port: port},
	} {
		t.Run(name, func(t *testing.T) {
			rdb := openDoctorRedis(&config.Config{Redis: opts})
			require.NotNil(t, rdb)
			defer func() { _ = rdb.Close() }()
			assert.Equal(t, selfcheck.StatusOK,
				selfcheck.CheckRedis(context.Background(), selfcheck.LocalDeps{Redis: rdb}).Status)
		})
	}
}

func TestCountMigrations(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"000001_a.up.sql", "000001_a.down.sql", "000002_b.up.sql"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600))
	}
	assert.Equal(t, 2, countMigrations(dir))
	assert.Equal(t, 0, countMigrations(filepath.Join(dir, "absent")))
	// 不正なパターンは Glob がエラーを返す。数えられないときは 0 に倒す。
	assert.Equal(t, 0, countMigrations("["))
}

func TestLatestLocalMigration(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"000001_a.up.sql", "000001_a.down.sql", "900003_b.up.sql", "README.md"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600))
	}
	assert.Equal(t, int64(900003), latestLocalMigration(dir))
	assert.Zero(t, latestLocalMigration(filepath.Join(dir, "absent")))
	// ディレクトリでないものは読めない。比較を飛ばす 0 に倒す。
	assert.Zero(t, latestLocalMigration(filepath.Join(dir, "README.md")))
}

// fork の系列を同梱しているのに当たっていなければ、doctor は FAIL にする (#3428)。
func TestDoctor_DetectsUnappliedLocalMigrations(t *testing.T) {
	e, stdout, _ := testEnv()
	db := testutil.MustOpenTestDB()
	testutil.ApplyMigrations(db)
	require.NoError(t, db.Exec(`DROP TABLE IF EXISTS schema_migrations_local`).Error)
	e.openDB = func(*config.Config) (*gorm.DB, error) { return db, nil }
	e.closeDB = func(*gorm.DB) {}
	// core の本数比較は飛ばす (このテストの関心は local だけ)。
	e.migrationsDir = filepath.Join(t.TempDir(), "absent")
	e.localMigrationsDir = t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(e.localMigrationsDir, "000001_fork.up.sql"), nil, 0o600))

	path := writeConfig(t, 3000, "")
	assert.Equal(t, 1, doctor(e, []string{"-config", path}))
	assert.Contains(t, stdout.String(), "schema_migrations_local を読めない")
}

func TestStatusMark(t *testing.T) {
	assert.Equal(t, "ok  ", statusMark(selfcheck.StatusOK))
	assert.Equal(t, "warn", statusMark(selfcheck.StatusWarn))
	assert.Equal(t, "FAIL", statusMark(selfcheck.StatusFail))
	assert.Equal(t, "skip", statusMark(selfcheck.StatusSkip))
}

func TestPrintReport(t *testing.T) {
	var ok bytes.Buffer
	printReport(&ok, selfcheck.Report{OK: true, Results: []selfcheck.Result{
		{Name: "db", Status: selfcheck.StatusOK, Detail: "fine", Hint: "never shown"},
	}})
	assert.Contains(t, ok.String(), "問題は見つかりませんでした")
	assert.NotContains(t, ok.String(), "never shown")

	var bad bytes.Buffer
	printReport(&bad, selfcheck.Report{OK: false, Results: []selfcheck.Result{
		{Name: "redis", Status: selfcheck.StatusWarn, Detail: "slow", Hint: "check redis"},
		{Name: "db", Status: selfcheck.StatusFail, Detail: "down", Hint: "start postgres"},
	}})
	assert.Contains(t, bad.String(), "check redis")
	assert.Contains(t, bad.String(), "start postgres")
	assert.Contains(t, bad.String(), "FAIL の項目があります")
}

func TestFsck_CleanDatabase(t *testing.T) {
	e, stdout, _ := testEnv()
	db := testutil.MustOpenTestDB()
	testutil.ApplyMigrations(db)
	e.openDB = func(*config.Config) (*gorm.DB, error) { return db, nil }
	path := writeConfig(t, 3000, "")
	assert.Equal(t, 0, runFsck(e, []string{"-config", path}))
	assert.Contains(t, stdout.String(), "カウンタのずれは見つかりませんでした")
}

func TestFsck_OpenFailure(t *testing.T) {
	e, _, stderr := testEnv()
	path := writeConfig(t, 3000, "")
	// 既定の openDB で、誰も listen していない DB へ繋ぎに行く。
	assert.Equal(t, 1, runFsck(e, []string{"-config", path}))
	assert.Contains(t, stderr.String(), "fsck: DB に接続できない")
}

func TestFsck_RunFailure(t *testing.T) {
	e, _, stderr := testEnv()
	path := writeConfig(t, 3000, "")
	e.openDB = func(cfg *config.Config) (*gorm.DB, error) {
		// ping を省いて開くと、最初のクエリで初めて失敗する。
		return gorm.Open(postgres.Open(cfg.DSN()), &gorm.Config{
			DisableAutomaticPing: true,
			Logger:               gormlogger.Default.LogMode(gormlogger.Silent),
		})
	}
	assert.Equal(t, 1, runFsck(e, []string{"-config", path}))
	assert.Contains(t, stderr.String(), "fsck: ")
	assert.NotContains(t, stderr.String(), "DB に接続できない")
}

func TestFsckExitCode(t *testing.T) {
	drift := []fsck.Drift{{Table: "user", Column: "notesCount"}}
	orphan := []fsck.Orphan{{Table: "note", Reason: "missing user", Count: 1}}
	total := func(n int64) []fsck.DriftTotal {
		return []fsck.DriftTotal{{Table: "user", Column: "notesCount", Count: n}}
	}
	tests := []struct {
		name string
		r    fsck.Report
		fix  bool
		want int
	}{
		{name: "clean", r: fsck.Report{}, want: 0},
		{name: "drift without fix", r: fsck.Report{Drifts: drift}, want: 1},
		{name: "drift fixed", r: fsck.Report{Drifts: drift, Totals: total(1), Repaired: 1}, fix: true, want: 0},
		{name: "drift beyond the limit remains after fix", r: fsck.Report{Drifts: drift, Totals: total(3), Repaired: 1}, fix: true, want: 1},
		{name: "orphan remains after fix", r: fsck.Report{Orphans: orphan}, fix: true, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, fsckExitCode(tt.r, tt.fix))
		})
	}
}

func TestPrintFsckReport(t *testing.T) {
	var drifts []fsck.Drift
	for i := range 7 {
		drifts = append(drifts, fsck.Drift{Table: "user", Column: "notesCount", ID: strconv.Itoa(i), Stored: 1, Actual: 2})
	}
	drifts = append(drifts, fsck.Drift{Table: "note", Column: "repliesCount", ID: "n1", Stored: 3, Actual: 1})
	// notesCount は上限で 7 件だけ集めたが、総数は 2500 件ある。
	r := fsck.Report{
		Drifts: drifts,
		Totals: []fsck.DriftTotal{
			{Table: "user", Column: "notesCount", Count: 2500},
			{Table: "note", Column: "repliesCount", Count: 1},
		},
		Orphans: []fsck.Orphan{{Table: "note", Reason: "missing user", Count: 3}},
	}

	var dry bytes.Buffer
	printFsckReport(&dry, r, false)
	assert.Contains(t, dry.String(), "カウンタのずれ: 2501 件")
	assert.Contains(t, dry.String(), "user.notesCount          2500 件 (集めたのは先頭の 7 件)\n")
	assert.Contains(t, dry.String(), "note.repliesCount        1 件\n", "総数を全部集めた種類には注記を付けない")
	assert.Contains(t, dry.String(), "... 他 2496 件")
	assert.Contains(t, dry.String(), "孤児行")
	assert.Contains(t, dry.String(), "-fix を付けて再実行")

	r.Repaired = 8
	var fixed bytes.Buffer
	printFsckReport(&fixed, r, true)
	assert.Contains(t, fixed.String(), "8 件のカウンタを修正しました")
	assert.Contains(t, fixed.String(), "残りの 2493 件は、もう一度 -fix を付けて実行すると直します")
	assert.NotContains(t, fixed.String(), "-fix を付けて再実行")

	// 全部直したときは残りを出さない。
	r = fsck.Report{Drifts: drifts[7:], Totals: r.Totals[1:], Repaired: 1}
	var all bytes.Buffer
	printFsckReport(&all, r, true)
	assert.Contains(t, all.String(), "1 件のカウンタを修正しました")
	assert.NotContains(t, all.String(), "残りの")

	// 検査の後に値が変わって 1 件も書かなかったときも、残りがあることを出す。
	r.Repaired = 0
	var none bytes.Buffer
	printFsckReport(&none, r, true)
	assert.Contains(t, none.String(), "0 件のカウンタを修正しました")
	assert.Contains(t, none.String(), "残りの 1 件は")
}

func TestCloseDB_ToleratesBrokenHandle(t *testing.T) {
	// ConnPool を持たない gorm.DB では db.DB() がエラーを返す。閉じる側は
	// 何もせずに戻ること。
	assert.NotPanics(t, func() { closeDB(&gorm.DB{Config: &gorm.Config{}}) })
}

// -fix の有無が fsck に渡り、報告と終了コードがそれに従うこと。
func TestFsck_FixFlagReachesTheCheck(t *testing.T) {
	drift := fsck.Drift{Table: "user", Column: "notesCount", ID: "u1", Stored: 9, Actual: 2}
	for _, tt := range []struct {
		name     string
		args     []string
		wantFix  bool
		wantCode int
		wantOut  string
		notOut   string
	}{
		{name: "read-only by default", wantFix: false, wantCode: 1, wantOut: "-fix を付けて再実行", notOut: "修正しました"},
		{name: "-fix writes back", args: []string{"-fix"}, wantFix: true, wantCode: 0, wantOut: "1 件のカウンタを修正しました", notOut: "-fix を付けて再実行"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, stdout, _ := testEnv()
			e.openDB = func(*config.Config) (*gorm.DB, error) { return &gorm.DB{}, nil }
			e.closeDB = func(*gorm.DB) {}
			var got []fsck.Options
			e.runFsck = func(_ context.Context, _ *gorm.DB, opts fsck.Options) (fsck.Report, error) {
				got = append(got, opts)
				r := fsck.Report{Drifts: []fsck.Drift{drift}, Totals: []fsck.DriftTotal{{Table: "user", Column: "notesCount", Count: 1}}}
				if opts.Fix {
					r.Repaired = 1
				}
				return r, nil
			}
			args := append([]string{"-config", writeConfig(t, 3000, "")}, tt.args...)
			assert.Equal(t, tt.wantCode, runFsck(e, args))
			require.Len(t, got, 1)
			assert.Equal(t, tt.wantFix, got[0].Fix)
			assert.Contains(t, stdout.String(), tt.wantOut)
			assert.NotContains(t, stdout.String(), tt.notOut)
		})
	}
}

// #3056: 効いていない設定を config.consistency として出す。警告なので、それだけ
// では終了コードを 1 にしない (ほかの項目は繋がらないので FAIL になる)。
func TestDoctor_ReportsSettingsWithNoEffect(t *testing.T) {
	e, stdout, _ := testEnv()
	t.Setenv("MK_NOT_A_CONFIG_KEY", "1")
	path := writeConfig(t, 3000, "")
	doctor(e, []string{"-config", path})
	var line string
	for l := range strings.SplitSeq(stdout.String(), "\n") {
		if strings.Contains(l, "config.consistency") {
			line = l
		}
	}
	assert.Contains(t, line, "MK_NOT_A_CONFIG_KEY", stdout.String())
	assert.Contains(t, line, statusMark(selfcheck.StatusWarn))
}

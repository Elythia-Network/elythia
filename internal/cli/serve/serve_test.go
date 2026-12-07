package serve

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	redis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/core/cache"
)

// fakeServer records how the subcommand drove it.
type fakeServer struct {
	mu          sync.Mutex
	started     chan struct{}
	startErr    error
	shutdownErr error
	dumpErr     error
	shutdown    bool
}

func newFakeServer() *fakeServer { return &fakeServer{started: make(chan struct{})} }

func (f *fakeServer) Start() error {
	close(f.started)
	return f.startErr
}

func (f *fakeServer) Shutdown(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shutdown = true
	return f.shutdownErr
}

func (f *fakeServer) DumpRoutes(w io.Writer) error {
	if f.dumpErr != nil {
		return f.dumpErr
	}
	_, err := io.WriteString(w, `[{"method":"GET","path":"/healthz"}]`)
	return err
}

// harness wires an env whose every process-level dependency is a fake, and
// records the order in which they were used.
type harness struct {
	e              env
	stdout, stderr bytes.Buffer
	log            syncBuffer
	steps          []string
	srv            *fakeServer
	files          map[string]*bytes.Buffer
	cancel         context.CancelFunc
	// appName は newSupervisor に渡った cfg の DBApplicationName。
	appName string
	// loggingOut と loggingOpts は configureLogging に渡った出力先と設定。
	loggingOut  io.Writer
	loggingOpts *config.LoggingOptions
}

// syncBuffer is the log sink of the harness. serve logs a Start error from
// the goroutine that runs Start, which may still be writing after serve has
// returned, so the buffer is locked and a test can wait for a line.
//
// fake の Start は started を閉じてからエラーを返すので、serve が終わった後に
// "server error" が書かれることがある。素の bytes.Buffer だと、それとテストの
// 読み出しが -race で競合して落ちた (#3369)。
type syncBuffer struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	changed chan struct{}
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n, err := b.buf.Write(p)
	if b.changed != nil {
		close(b.changed)
		b.changed = nil
	}
	return n, err
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type nopCloser struct{ *bytes.Buffer }

func (nopCloser) Close() error { return nil }

func newHarness() *harness {
	h := &harness{srv: newFakeServer(), files: map[string]*bytes.Buffer{}}
	h.e = env{
		stdout: &h.stdout,
		stderr: &h.stderr,
		setupLogging: func(w io.Writer) *slog.Logger {
			switch w {
			case &h.stdout:
				h.steps = append(h.steps, "log:stdout")
			case &h.stderr:
				h.steps = append(h.steps, "log:stderr")
			}
			return slog.New(slog.NewTextHandler(&h.log, nil))
		},
		configureLogging: func(w io.Writer, opts *config.LoggingOptions) *slog.Logger {
			h.steps = append(h.steps, "logging")
			h.loggingOut, h.loggingOpts = w, opts
			return slog.New(slog.NewTextHandler(&h.log, nil))
		},
		loadConfig: func(path string) (*config.Config, error) {
			h.steps = append(h.steps, "config:"+path)
			return &config.Config{PidFile: "/run/x.pid"}, nil
		},
		writePidFile: func(path string) (func(), error) {
			h.steps = append(h.steps, "pid:"+path)
			return func() { h.steps = append(h.steps, "pid-cleanup") }, nil
		},
		initSentry: func(*config.Config) (func(), error) {
			h.steps = append(h.steps, "sentry")
			return func() { h.steps = append(h.steps, "sentry-flush") }, nil
		},
		openDB: func(*config.Config) (*gorm.DB, error) {
			h.steps = append(h.steps, "db")
			return &gorm.DB{}, nil
		},
		openRedis: func(*config.Config) (*cache.RedisClients, func(), error) {
			h.steps = append(h.steps, "redis")
			return &cache.RedisClients{}, func() { h.steps = append(h.steps, "redis-close") }, nil
		},
		newServer: func(*config.Config, *gorm.DB, *cache.RedisClients) (httpServer, error) {
			h.steps = append(h.steps, "server")
			return h.srv, nil
		},
		newSupervisor: func(cfg *config.Config, _ *cache.RedisClients) (supervisor, error) {
			h.steps = append(h.steps, "supervisor")
			h.appName = cfg.DBApplicationName
			return h.srv, nil
		},
		signalContext: func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			h.cancel = cancel
			return ctx, cancel
		},
		createFile: func(path string) (io.WriteCloser, error) {
			b := &bytes.Buffer{}
			h.files[path] = b
			return nopCloser{b}, nil
		},
	}
	return h
}

// runServe runs serve in the background, delivers the stop signal once the
// server has started, and returns the exit code.
func (h *harness) runServe(t *testing.T, args []string) int {
	t.Helper()
	done := make(chan int, 1)
	go func() { done <- serve(h.e, args) }()
	// 待ちには上限を付ける。変異で Start やシグナル待ちが壊れたときに、テストが
	// go test の既定の 10 分まで止まらず、すぐに落ちるようにする。
	select {
	case <-h.srv.started:
	case code := <-done:
		t.Fatalf("serve returned %d before starting the server", code)
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not start the server within 5s")
	}
	h.cancel()
	select {
	case code := <-done:
		return code
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not return within 5s of the stop signal")
		return -1
	}
}

func TestServe_StartsAndShutsDownOnSignal(t *testing.T) {
	h := newHarness()
	code := h.runServe(t, []string{"-config", "x.yml"})
	assert.Equal(t, 0, code)
	assert.Equal(t, []string{
		"log:stdout", "config:x.yml", "logging", "pid:/run/x.pid", "sentry", "redis", "supervisor",
		"redis-close", "sentry-flush", "pid-cleanup",
	}, h.steps)
	// DB の接続には、このプロセスを表す名前が付く (#3463)。
	assert.Regexp(t, `^elythia/both/.+-[0-9]+-[0-9a-f]{8}$`, h.appName)
	assert.True(t, h.srv.shutdown)
	assert.Contains(t, h.stdout.String(), "Elythia stopped.")
	assert.Contains(t, h.log.String(), "shutting down server")
}

func TestServe_DefaultConfigPath(t *testing.T) {
	h := newHarness()
	assert.Equal(t, 0, h.runServe(t, nil))
	assert.Contains(t, h.steps, "config:.config/default.yml")
}

func TestServe_LogsShutdownError(t *testing.T) {
	h := newHarness()
	h.srv.shutdownErr = errors.New("still busy")
	assert.Equal(t, 0, h.runServe(t, nil))
	assert.Contains(t, h.log.String(), "server shutdown error")
	// Start の失敗のログは serve_start_test.go が確かめる (#3633 で起動の失敗は
	// シグナルを待たずに終わるようになり、このテストの形と両立しない)。
}

// TestServe_KeepsRedisOpenWhileHooksMayRun checks #3463 review L-7: when
// Shutdown returned at its deadline, the shutdown hooks may still be running
// in the background, so Redis is left open for the process exit to close.
func TestServe_KeepsRedisOpenWhileHooksMayRun(t *testing.T) {
	for _, err := range []error{context.DeadlineExceeded, fmt.Errorf("wrapped: %w", context.Canceled)} {
		h := newHarness()
		h.srv.shutdownErr = err
		assert.Equal(t, 0, h.runServe(t, nil))
		assert.NotContains(t, h.steps, "redis-close", "hook が走っているかもしれないのに Redis を閉じた")
		assert.Contains(t, h.log.String(), "leaving Redis open")
	}
	// それ以外の失敗では、今までどおり閉じる。
	h := newHarness()
	h.srv.shutdownErr = errors.New("still busy")
	assert.Equal(t, 0, h.runServe(t, nil))
	assert.Contains(t, h.steps, "redis-close")
}

func TestServe_StartupFailures(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name    string
		break_  func(h *harness)
		wantLog string
		// wantSteps is the exact sequence, proving that nothing after the
		// failing step ran and what was opened got released.
		wantSteps []string
	}{
		{
			name:      "config",
			break_:    func(h *harness) { h.e.loadConfig = func(string) (*config.Config, error) { return nil, boom } },
			wantLog:   "failed to load config",
			wantSteps: []string{"log:stdout"},
		},
		{
			name: "pid file",
			break_: func(h *harness) {
				h.e.writePidFile = func(string) (func(), error) { return nil, boom }
			},
			wantLog:   "failed to write pid file",
			wantSteps: []string{"log:stdout", "config:.config/default.yml", "logging"},
		},
		{
			name:      "sentry",
			break_:    func(h *harness) { h.e.initSentry = func(*config.Config) (func(), error) { return nil, boom } },
			wantLog:   "failed to init sentry",
			wantSteps: []string{"log:stdout", "config:.config/default.yml", "logging", "pid:/run/x.pid", "pid-cleanup"},
		},
		{
			name: "redis",
			break_: func(h *harness) {
				h.e.openRedis = func(*config.Config) (*cache.RedisClients, func(), error) { return nil, nil, boom }
			},
			wantLog: "failed to connect to Redis",
			wantSteps: []string{"log:stdout", "config:.config/default.yml", "logging", "pid:/run/x.pid", "sentry",
				"sentry-flush", "pid-cleanup"},
		},
		{
			// DB に繋がらない場合も、Server を作れない場合も、Supervisor の構築の
			// 失敗として返る。
			name: "supervisor",
			break_: func(h *harness) {
				h.e.newSupervisor = func(*config.Config, *cache.RedisClients) (supervisor, error) { return nil, boom }
			},
			wantLog: "failed to construct server",
			wantSteps: []string{"log:stdout", "config:.config/default.yml", "logging", "pid:/run/x.pid", "sentry", "redis",
				"redis-close", "sentry-flush", "pid-cleanup"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness()
			tt.break_(h)
			assert.Equal(t, 1, serve(h.e, nil))
			assert.Contains(t, h.log.String(), tt.wantLog)
			assert.Equal(t, tt.wantSteps, h.steps)
		})
	}
}

func TestServe_Flags(t *testing.T) {
	h := newHarness()
	assert.Equal(t, 0, serve(h.e, []string{"-h"}))
	assert.Contains(t, h.stderr.String(), "Usage: elythia serve")
	// 以前の misskey バイナリのモード切替 flag は serve では受けない。
	// 受けると `elythia serve -healthcheck` がサーバーを起動してしまう。
	for _, old := range []string{"-healthcheck", "-doctor", "-fsck", "-config-dump", "-dump-routes"} {
		h := newHarness()
		assert.Equal(t, 2, serve(h.e, []string{old}), old)
		assert.Empty(t, h.steps, "%s must not start anything", old)
	}
}

func TestDumpRoutes_ToStdout(t *testing.T) {
	h := newHarness()
	assert.Equal(t, 0, dumpRoutes(h.e, []string{"-config", "x.yml"}))
	assert.Equal(t, `[{"method":"GET","path":"/healthz"}]`, h.stdout.String())
	// pid file と Sentry には触らない。listener も起動しない。
	assert.Equal(t, []string{"log:stderr", "config:x.yml", "logging", "db", "redis", "server", "redis-close"}, h.steps)
	select {
	case <-h.srv.started:
		t.Fatal("dump-routes must not start the listener")
	default:
	}
}

func TestDumpRoutes_ToFile(t *testing.T) {
	h := newHarness()
	assert.Equal(t, 0, dumpRoutes(h.e, []string{"-dump-routes-out", "routes.json"}))
	assert.Empty(t, h.stdout.String())
	require.Contains(t, h.files, "routes.json")
	assert.Contains(t, h.files["routes.json"].String(), "/healthz")
}

func TestDumpRoutes_Failures(t *testing.T) {
	boom := errors.New("boom")
	t.Run("config", func(t *testing.T) {
		h := newHarness()
		h.e.loadConfig = func(string) (*config.Config, error) { return nil, boom }
		assert.Equal(t, 1, dumpRoutes(h.e, nil))
		assert.Contains(t, h.log.String(), "failed to load config")
	})
	t.Run("build", func(t *testing.T) {
		h := newHarness()
		h.e.openDB = func(*config.Config) (*gorm.DB, error) { return nil, boom }
		assert.Equal(t, 1, dumpRoutes(h.e, nil))
		assert.Contains(t, h.log.String(), "failed to connect to database")
	})
	t.Run("build redis", func(t *testing.T) {
		h := newHarness()
		h.e.openRedis = func(*config.Config) (*cache.RedisClients, func(), error) { return nil, nil, boom }
		assert.Equal(t, 1, dumpRoutes(h.e, nil))
		assert.Contains(t, h.log.String(), "failed to connect to Redis")
	})
	t.Run("build server", func(t *testing.T) {
		h := newHarness()
		h.e.newServer = func(*config.Config, *gorm.DB, *cache.RedisClients) (httpServer, error) { return nil, boom }
		assert.Equal(t, 1, dumpRoutes(h.e, nil))
		assert.Contains(t, h.log.String(), "failed to construct server")
		assert.Contains(t, h.steps, "redis-close", "構築に失敗したのに Redis を閉じていない")
	})
	t.Run("output file", func(t *testing.T) {
		h := newHarness()
		h.e.createFile = func(string) (io.WriteCloser, error) { return nil, boom }
		assert.Equal(t, 1, dumpRoutes(h.e, []string{"-dump-routes-out", "x.json"}))
		assert.Contains(t, h.log.String(), "failed to open dump-routes output")
	})
	t.Run("dump", func(t *testing.T) {
		h := newHarness()
		h.srv.dumpErr = boom
		assert.Equal(t, 1, dumpRoutes(h.e, nil))
		assert.Contains(t, h.log.String(), "failed to dump routes")
	})
	t.Run("flags", func(t *testing.T) {
		h := newHarness()
		assert.Equal(t, 0, dumpRoutes(h.e, []string{"-h"}))
		assert.Contains(t, h.stderr.String(), "-dump-routes-out")
		assert.Equal(t, 2, dumpRoutes(h.e, []string{"extra"}))
	})
}

func TestDefaultEnv(t *testing.T) {
	e := defaultEnv()
	assert.Equal(t, os.Stdout, e.stdout)
	assert.Equal(t, os.Stderr, e.stderr)
	assert.NotNil(t, e.setupLogging)
	assert.NotNil(t, e.loadConfig)
	assert.NotNil(t, e.writePidFile)
	assert.NotNil(t, e.initSentry)
	assert.NotNil(t, e.openDB)
	assert.NotNil(t, e.newServer)
	assert.NotNil(t, e.newSupervisor)

	ctx, cancel := e.signalContext()
	cancel()
	<-ctx.Done()

	path := filepath.Join(t.TempDir(), "out.json")
	f, err := e.createFile(path)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	assert.FileExists(t, path)

	// 繋いでもすぐ切られる宛先へ繋ぐと、Redis の接続確認で失敗して閉じる関数を
	// 返さない。
	port := refusingPort(t)
	cfg := &config.Config{}
	cfg.Redis.Host = "127.0.0.1"
	cfg.Redis.Port = port
	cfg.RedisForPubsub = cfg.Redis
	cfg.RedisForJobQueue = cfg.Redis
	cfg.RedisForTimelines = cfg.Redis
	cfg.RedisForReactions = cfg.Redis
	clients, closeFn, err := e.openRedis(cfg)
	assert.Error(t, err)
	assert.Nil(t, clients)
	assert.Nil(t, closeFn)

	// 繋がる宛先なら、クライアントと閉じる関数を返す。
	live := miniredis.RunT(t)
	livePort, err := strconv.Atoi(live.Port())
	require.NoError(t, err)
	liveCfg := &config.Config{}
	liveCfg.Redis = config.RedisOptions{Host: live.Host(), Port: livePort}
	liveCfg.RedisForPubsub, liveCfg.RedisForJobQueue = liveCfg.Redis, liveCfg.Redis
	liveCfg.RedisForTimelines, liveCfg.RedisForReactions = liveCfg.Redis, liveCfg.Redis
	clients, closeFn, err = e.openRedis(liveCfg)
	require.NoError(t, err)
	require.NotNil(t, clients)
	closeFn()

	// 既定の Supervisor は DB を開くところから始める。繋いでもすぐ切られる
	// 宛先なら、DB の接続の失敗として返る。
	// その前にメンテナンスの状態を Redis から読む (#3463)。
	mr := miniredis.RunT(t)
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rc.Close() })
	cfg.DB = config.DBOptions{Host: "127.0.0.1", Port: port, DB: "x", User: "x", Pass: "x"}
	sup, err := e.newSupervisor(cfg, &cache.RedisClients{Default: rc, Pubsub: rc})
	assert.ErrorContains(t, err, "connect to database")
	assert.Nil(t, sup)
	// Redis が読めなければ、DB を開く前に失敗する。miniredis を閉じず、エラーを
	// 返させる (閉じた port は並行する別のテストに取り直されうる。refusingPort と
	// 同じ理由)。
	mr.SetError("LOADING Redis is loading the dataset in memory")
	_, err = e.newSupervisor(cfg, &cache.RedisClients{Default: rc, Pubsub: rc})
	// 最初に Redis へ書くのは「起動中」の報告 (#3463 のレビュー M1')。
	assert.ErrorContains(t, err, "write the starting report")
}

// refusingPort returns a local port that stays bound for the whole test and
// closes every connection as soon as it is accepted.
//
// 以前は listen して閉じた port を「誰も listen していない宛先」として使って
// いた。閉じた port は、並行して走る別のテストの miniredis などがすぐに取り直し
// うる。取り直した相手は PostgreSQL の起動要求に応えないので、DB の接続が返らず
// テストが止まった (#3369 の調査で、-race を 12 本並べて 1 回起きた)。テストの
// 間ずっと port を持ち、受けた接続はすぐ切る。
func refusingPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	t.Cleanup(func() {
		_ = l.Close()
		<-done
	})
	return l.Addr().(*net.TCPAddr).Port
}

func TestDBApplicationName(t *testing.T) {
	t.Setenv(config.EnvOnlyServer, "1")
	t.Setenv(config.EnvOnlyQueue, "")
	assert.Regexp(t, fmt.Sprintf(`^elythia/server/.+-%d-[0-9a-f]{8}$`, os.Getpid()), dbApplicationName())
	assert.Equal(t, processID(), processID(), "同じプロセスで ID が変わった")
	// 矛盾した役割の指定は Server の構築で落ちるが、名前の段では止めない。
	t.Setenv(config.EnvOnlyQueue, "1")
	assert.Regexp(t, `^elythia/invalid/`, dbApplicationName())
}

func TestExportedEntryPoints_StopOnFlagErrors(t *testing.T) {
	// 既定の env でも、flag の段で止まる経路はプロセスの状態に触らない。
	assert.Equal(t, 2, Serve([]string{"-nope"}))
	assert.Equal(t, 2, DumpRoutes([]string{"-nope"}))
}

func TestSetupLogging_InstallsDefault(t *testing.T) {
	// slog.Default は戻す。go-redis のロガーは読み戻せないので戻さないが、
	// 入るのは slog.Default へ流す橋渡しだけで、戻した Default に書くので
	// 後続のテストの出力先は変わらない。
	restoreProcessLogging(t)
	var buf bytes.Buffer
	logger := setupLogging(&buf)
	assert.Same(t, logger, slog.Default())
	slog.Info("hello")
	assert.True(t, strings.Contains(buf.String(), "msg=hello"), fmt.Sprintf("got %q", buf.String()))
}

// TestBuildProcessID checks #3463 review round 2 item 5: the process ID
// carries a random part, and a long host is shortened so that the pid and
// the random part survive PostgreSQL's 63-byte truncation of
// application_name.
func TestBuildProcessID(t *testing.T) {
	assert.Equal(t, "web-1-0a1b2c3d", buildProcessID("web", 1, "0a1b2c3d"))
	long := strings.Repeat("h", 255)
	id := buildProcessID(long, 1234567, "0a1b2c3d")
	assert.True(t, strings.HasSuffix(id, "-1234567-0a1b2c3d"), id)
	for _, role := range []string{"server", "queue", "both", "invalid"} {
		app := "elythia/" + role + "/" + id
		assert.LessOrEqual(t, len(app), 63, "乱数の部分が PostgreSQL に切り詰められる: %s", app)
	}
}

// #3089: 設定を読んだらすぐ、その logging の設定でロガーを作り直す。serve は
// stdout、dump-routes は stderr (stdout は JSON だけにする) に書く。
func TestServe_ConfiguresLoggingFromTheConfig(t *testing.T) {
	logging := &config.LoggingOptions{Level: "warn", Format: "json"}
	withLogging := func(h *harness) {
		h.e.loadConfig = func(path string) (*config.Config, error) {
			h.steps = append(h.steps, "config:"+path)
			return &config.Config{PidFile: "/run/x.pid", Logging: logging}, nil
		}
	}

	h := newHarness()
	withLogging(h)
	assert.Equal(t, 0, h.runServe(t, nil))
	assert.Same(t, logging, h.loggingOpts)
	assert.Equal(t, io.Writer(&h.stdout), h.loggingOut)

	h = newHarness()
	withLogging(h)
	assert.Equal(t, 0, dumpRoutes(h.e, nil))
	assert.Same(t, logging, h.loggingOpts)
	assert.Equal(t, io.Writer(&h.stderr), h.loggingOut)
}

// restoreProcessLogging puts slog.Default and the standard log package back.
//
// slog.SetDefault は標準の log の出力先と flags も張り替えるが、既定の handler に
// 戻しても log の側は戻らない。
func restoreProcessLogging(t *testing.T) {
	t.Helper()
	prev, prevOut, prevFlags := slog.Default(), log.Writer(), log.Flags()
	prevLevel := slog.SetLogLoggerLevel(slog.LevelInfo)
	slog.SetLogLoggerLevel(prevLevel)
	t.Cleanup(func() {
		slog.SetDefault(prev)
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
		slog.SetLogLoggerLevel(prevLevel)
	})
}

func TestConfigureLogging_InstallsDefaultAndWarns(t *testing.T) {
	restoreProcessLogging(t)
	var buf bytes.Buffer
	logger := configureLogging(&buf, &config.LoggingOptions{
		Format: "json",
		Level:  "warn",
		Access: &config.AccessLogOptions{Bodies: &config.AccessLogBodyOptions{Request: true}},
	})
	assert.Same(t, logger, slog.Default())
	slog.Warn("hello")
	// 標準の log にしか出ないエラー (net/http など) も、warn のときに消さない。
	log.Print("from the standard log")
	out := buf.String()
	assert.Contains(t, out, `"key":"logging.access.bodies"`)
	assert.Contains(t, out, `"msg":"hello"`)
	assert.Contains(t, out, `"msg":"from the standard log"`)
}

// #3056: 効いていない設定は、設定に従って作り直したロガーで Warn に出す。
// 起動は止めない。
func TestServe_WarnsSettingsWithNoEffect(t *testing.T) {
	path := filepath.Join(t.TempDir(), "default.yml")
	require.NoError(t, os.WriteFile(path, []byte("url: http://remote.example\nport: 3000\nid: aidx\n"), 0o600))
	t.Setenv("MK_NOT_A_CONFIG_KEY", "secret-value")
	cfg, err := config.Load(path)
	require.NoError(t, err)

	h := newHarness()
	var configured bytes.Buffer
	h.e.loadConfig = func(string) (*config.Config, error) { return cfg, nil }
	h.e.configureLogging = func(io.Writer, *config.LoggingOptions) *slog.Logger {
		return slog.New(slog.NewTextHandler(&configured, nil))
	}
	assert.Equal(t, 0, h.runServe(t, nil))
	out := configured.String()
	assert.Contains(t, out, "level=WARN")
	assert.Contains(t, out, "key=url")
	assert.Contains(t, out, "key=MK_NOT_A_CONFIG_KEY")
	assert.NotContains(t, out, "secret-value")
	assert.NotContains(t, h.log.String(), "key=url", "warn after the logger follows the config")
}

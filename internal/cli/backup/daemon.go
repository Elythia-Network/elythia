package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	backupkit "github.com/elythia-network/elythia/internal/backup"
	"github.com/elythia-network/elythia/internal/backup/daemon"
	"github.com/elythia-network/elythia/internal/cli/cliflag"
	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/logsetup"
	"github.com/elythia-network/elythia/internal/safehttp"
)

// Deps are the parts of the daemon that other stages provide.
type Deps struct {
	Storage  backupkit.Storage
	Taker    daemon.Taker
	Verifier daemon.Verifier
	// IntegrityKey is backup.integrityKeyFile (nil when not set).
	IntegrityKey []byte
}

// daemonEnv carries the process-level dependencies so tests can replace them.
type daemonEnv struct {
	stderr io.Writer
	// setLogger installs the process-wide slog logger (#3089). Nil leaves it
	// alone (tests).
	setLogger  func(*slog.Logger)
	loadConfig func(string) (*config.Config, error)
	// openDeps builds the storage, taker and verifier from the config.
	openDeps func(*config.Config, *slog.Logger) (Deps, error)
	// signalContext is canceled by SIGINT / SIGTERM.
	signalContext func() (context.Context, context.CancelFunc)
	listen        func(addr string) (net.Listener, error)
	location      *time.Location
	// openRestore builds the restore from the admin page (#3463 (6c)). Nil
	// leaves it out.
	openRestore func(*config.Config, *daemon.Daemon, backupkit.Storage, *slog.Logger) (*RestoreParts, error)
	// restoreRetry is how often openRestore is tried again after it failed
	// at start. Zero means defaultRestoreRetry.
	restoreRetry time.Duration
}

// defaultRestoreRetry is how often the daemon tries again to build the
// restore from the admin page when Redis did not answer at start.
const defaultRestoreRetry = 30 * time.Second

func defaultDaemonEnv() daemonEnv {
	return daemonEnv{
		stderr:     os.Stderr,
		setLogger:  slog.SetDefault,
		loadConfig: config.Load,
		openDeps:   wireDeps(defaultEnv(), defaultVerifyEnv()),
		signalContext: func() (context.Context, context.CancelFunc) {
			return signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		},
		listen:      func(addr string) (net.Listener, error) { return net.Listen("tcp", addr) },
		location:    time.Local,
		openRestore: openRestore,
	}
}

// Daemon implements "elythia backup daemon": it takes, verifies and prunes
// backups on backup.schedule, reports problems to backup.notify and serves
// the control API on backup.schedule.listen. It returns the exit code.
//
//	elythia backup daemon -config .config/default.yml
func Daemon(args []string) int { return runDaemon(defaultDaemonEnv(), args) }

func runDaemon(e daemonEnv, args []string) int {
	fs := cliflag.New("backup daemon", e.stderr)
	cfgPath := fs.String("config", defaultConfigPath, "path to configuration file")
	if code, ok := cliflag.Parse(fs, args); !ok {
		return code
	}
	cfg, err := e.loadConfig(*cfgPath)
	if err != nil {
		fmt.Fprintf(e.stderr, "backup daemon: cannot read the config: %v\n", err)
		return 1
	}
	logger := logsetup.New(e.stderr, cfg.Logging) // #3089
	// 保存先や世代の整理の警告は slog の既定のロガーへ書くので、そちらも替える。
	// logging を書いていなければ、前と同じく替えない (標準の log の書式のまま)。
	if e.setLogger != nil && cfg.Logging.Configured() {
		e.setLogger(logger)
	}
	logsetup.WarnUnsupported(logger, cfg.Logging)
	d, handler, restore, err := build(e, cfg, logger)
	if err != nil {
		fmt.Fprintf(e.stderr, "backup daemon: %v\n", err)
		return 1
	}
	if restore != nil {
		defer restore.close()
	}

	ctx, cancel := e.signalContext()
	defer cancel()
	var ln net.Listener
	if handler != nil {
		ln, err = e.listen(cfg.Backup.Schedule.Listen)
		if err != nil {
			fmt.Fprintf(e.stderr, "backup daemon: cannot listen on %s: %v\n", cfg.Backup.Schedule.Listen, err)
			return 1
		}
		logger.Info("backup: control API listening", "addr", ln.Addr().String())
	}

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	apiErr := make(chan error, 1)
	if ln != nil {
		go func() {
			err := daemon.Serve(ctx, ln, handler, logger)
			// 制御 API が止まったら daemon も止める。管理画面から頼めない状態で
			// 動き続けると、運営者が気付かない。
			stop()
			apiErr <- err
		}()
	}
	if restore != nil {
		restore.start(ctx, d, e.restoreRetry, logger)
	}
	d.Run(ctx)
	if restore != nil {
		restore.wait()
	}
	if ln != nil {
		if err := <-apiErr; err != nil {
			fmt.Fprintf(e.stderr, "backup daemon: control API: %v\n", err)
			return 1
		}
	}
	return 0
}

// build validates the config and assembles the daemon, its control API
// handler (nil when backup.schedule.listen is empty) and the restore from
// the admin page (nil when it is not available).
func build(e daemonEnv, cfg *config.Config, logger *slog.Logger) (*daemon.Daemon, http.Handler, *restoreSetup, error) {
	d, err := buildDaemon(e, cfg, logger)
	if err != nil {
		return nil, nil, nil, err
	}
	b := cfg.Backup
	if b.Schedule.Listen == "" {
		return d, nil, nil, nil
	}
	if b.Server.ServiceToken == "" {
		return nil, nil, nil, daemon.ErrNoServiceToken
	}
	// 画面からのリストアは制御 API の上で動く。Redis に繋がらないときは、リストアだけを
	// 外して起動し (取る・確かめるは止めない)、繋がるまで裏で試し続ける。
	var setup *restoreSetup
	var rs *daemon.Restore
	if e.openRestore != nil {
		rs = &daemon.Restore{}
		setup = &restoreSetup{rs: rs, open: func() (*RestoreParts, error) { return e.openRestore(cfg, d, d.Storage(), logger) }}
		parts, err := setup.open()
		if err != nil {
			logger.Warn("backup: the restore from the admin page is not available yet; retrying in the background", "err", err)
		} else {
			setup.parts = parts
			rs.Set(parts.Manager, parts.Verifier)
		}
	}
	h, err := daemon.Handler(d, b.Server.ServiceToken, rs)
	if err != nil {
		if setup != nil {
			setup.close()
		}
		return nil, nil, nil, err
	}
	return d, h, setup, nil
}

// restoreSetup is the restore from the admin page of one daemon run.
type restoreSetup struct {
	rs   *daemon.Restore
	open func() (*RestoreParts, error)

	mu    sync.Mutex
	parts *RestoreParts // nil until open succeeded
	retry sync.WaitGroup
}

// start recovers an operation an earlier run left unfinished, or keeps
// trying to build the restore when it was not available at start.
//
// 組み立てられていれば、Run が最初の job (最新の世代の検証) を始める前に枠を
// 預ける。メンテナンスのまま残った操作を、検証の後まで待たせないため。片付ける
// ものが無ければ、回復がすぐに返す。後から組み立てた場合は Run が動いているので、
// 回復は枠が空くのを待つ。
func (s *restoreSetup) start(ctx context.Context, d *daemon.Daemon, every time.Duration, logger *slog.Logger) {
	if s.parts != nil {
		release, err := d.Reserve(daemon.JobRestore)
		if err != nil {
			release = nil
		}
		s.parts.Manager.StartHolding(ctx, release)
		return
	}
	if every <= 0 {
		every = defaultRestoreRetry
	}
	s.retry.Add(1)
	go func() {
		defer s.retry.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(every):
			}
			parts, err := s.open()
			if err != nil {
				logger.Debug("backup: the restore from the admin page is still not available", "err", err)
				continue
			}
			s.mu.Lock()
			s.parts = parts
			s.mu.Unlock()
			s.rs.Set(parts.Manager, parts.Verifier)
			parts.Manager.Start(ctx)
			logger.Info("backup: the restore from the admin page is available")
			return
		}
	}()
}

// wait waits for the retries and the operations to return (after the
// context of start is done).
func (s *restoreSetup) wait() {
	s.retry.Wait()
	s.mu.Lock()
	parts := s.parts
	s.mu.Unlock()
	if parts != nil {
		parts.Manager.Wait()
	}
}

// close releases what the restore holds.
func (s *restoreSetup) close() {
	s.retry.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.parts != nil && s.parts.Close != nil {
		s.parts.Close()
	}
}

// webhookTransport builds the transport for the failure notifications, with
// the same outbound policy (SSRF guard, proxies, outgoing address) as the
// server.
//
// プロキシへの接続で失敗した通知を、次のプロキシで送り直す (#4291)。プロキシが
// 1 つ以下なら送り直しは何もしないので、常に重ねる。
func webhookTransport(cfg *config.Config) http.RoundTripper {
	return safehttp.ProxyFailover(safehttp.NewSSRFSafeTransport(cfg.AllowedPrivateNetworks,
		safehttp.WithProxies(cfg.OutboundProxies(), cfg.ProxyBypassHosts),
		safehttp.WithOutgoingAddress(cfg.OutgoingAddress),
		safehttp.WithAddressFamily(cfg.OutgoingAddressFamily),
	))
}

// buildDaemon validates the config and assembles the daemon.
func buildDaemon(e daemonEnv, cfg *config.Config, logger *slog.Logger) (*daemon.Daemon, error) {
	if cfg.Backup == nil {
		return nil, errors.New("the config has no backup: section")
	}
	b := cfg.Backup
	sched, err := daemon.ParseSchedule(b.Schedule, e.location)
	if err != nil {
		return nil, err
	}
	if sched == nil && b.Schedule.Listen == "" {
		return nil, errors.New("nothing to do: set backup.schedule.interval or backup.schedule.listen")
	}
	var notifier daemon.Notifier
	if b.Notify.WebhookURL != "" {
		wh, err := daemon.NewWebhook(b.Notify.WebhookURL, b.Notify.Format, daemon.NewWebhookClient(webhookTransport(cfg)))
		if err != nil {
			return nil, err
		}
		notifier = wh
	} else {
		logger.Warn("backup: backup.notify.webhookUrl is empty; failures are only logged")
	}
	deps, err := e.openDeps(cfg, logger)
	if err != nil {
		return nil, err
	}
	return daemon.New(daemon.Options{
		Schedule: sched, Storage: deps.Storage, Taker: deps.Taker, Verifier: deps.Verifier, IntegrityKey: deps.IntegrityKey,
		Notifier: notifier, Instance: cfg.URL, Logger: logger,
	}), nil
}

// wireDeps returns the openDeps that builds the storage with
// backup.OpenStorage, the taker with backup.Take and the verifier with
// backup.Verify, from the same options "backup take" and "backup verify" use.
func wireDeps(te env, ve verifyEnv) func(*config.Config, *slog.Logger) (Deps, error) {
	return func(cfg *config.Config, logger *slog.Logger) (Deps, error) {
		st, err := te.openStorage(cfg.Backup.Storage)
		if err != nil {
			return Deps{}, fmt.Errorf("cannot open the storage: %w", err)
		}
		topts, err := takeOptions(te, cfg, st, logger)
		if err != nil {
			return Deps{}, err
		}
		b := cfg.Backup
		if b.Encryption.Enabled && b.Schedule.Verify && b.Encryption.IdentityFile == "" {
			// 毎回の検証が復号できずに失敗し続け、使える世代が 1 つもできない。
			return Deps{}, errors.New("backup.schedule.verify needs backup.encryption.identityFile when encryption is enabled")
		}
		// 定期実行で確かめない設定でも、制御 API から確かめることを頼めるので、
		// 確かめる準備 (同梱の migration の番号、秘密鍵) は起動時に済ませて誤りを出す。
		vopts, err := verifyOptions(ve, b)
		if err != nil {
			return Deps{}, err
		}
		// 定期実行で確かめなくても、制御 API があれば管理画面の「今すぐ確かめる」で
		// 確かめるので、そのときも出す。
		if w := backupkit.TempDirWarning(vopts.TempDir, ve.env); w != "" && (b.Schedule.Verify || b.Schedule.Listen != "") {
			logger.Warn("backup: " + w)
		}
		return Deps{
			Storage:      st,
			Taker:        newTaker(topts),
			Verifier:     verifier{st: st, opts: vopts, verify: ve.verify},
			IntegrityKey: topts.IntegrityKey,
		}, nil
	}
}

// Defaults of how long a take waits for the database to accept connections.
const (
	defaultDBWait      = 5 * time.Minute
	defaultDBRetry     = 5 * time.Second
	defaultPingTimeout = 10 * time.Second
)

// taker adapts backup.Take to daemon.Taker. Before each take it waits up to
// dbWait for the database to accept connections.
//
// compose の backup-daemon は DB の起動を depends_on で待たない (待つ形にすると、
// `up` が DB のコンテナを作り直しうる)。DB と同時に起動したときや DB の再起動中に、
// 1 回目の取る作業が繋がらずに失敗して次の枠 (既定で 1 日後) まで取らない、という
// ことが無いよう、取る前に繋がるまで待つ。待ちきれなければそのまま取りにいき、
// 失敗として知らせる。
type taker struct {
	opts          backupkit.TakeOptions
	ping          func(context.Context) error
	dbWait, retry time.Duration
	now           func() time.Time
}

func newTaker(opts backupkit.TakeOptions) taker {
	return taker{
		opts: opts,
		ping: func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, defaultPingTimeout)
			defer cancel()
			conn, err := pgx.Connect(ctx, opts.DatabaseURL)
			if err != nil {
				return err
			}
			return conn.Close(ctx)
		},
		dbWait: defaultDBWait,
		retry:  defaultDBRetry,
		now:    time.Now,
	}
}

// waitForDB returns once ping succeeds, dbWait has passed or ctx is done.
func (t taker) waitForDB(ctx context.Context) {
	logger := t.opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	deadline := t.now().Add(t.dbWait)
	for {
		err := t.ping(ctx)
		if err == nil || ctx.Err() != nil {
			return
		}
		if !t.now().Before(deadline) {
			logger.Error("backup: the database still does not accept connections; taking the backup anyway", "waited", t.dbWait.String(), "error", err)
			return
		}
		logger.Warn("backup: waiting for the database to accept connections", "error", err)
		timer := time.NewTimer(t.retry)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (t taker) Take(ctx context.Context) (backupkit.Meta, error) {
	if t.ping != nil {
		t.waitForDB(ctx)
	}
	m, err := backupkit.Take(ctx, t.opts)
	if err != nil {
		return backupkit.Meta{}, err
	}
	return *m, nil
}

// verifier adapts backup.Verify to daemon.Verifier.
type verifier struct {
	st     backupkit.Storage
	opts   backupkit.VerifyOptions
	verify func(context.Context, backupkit.Storage, string, backupkit.VerifyOptions) (backupkit.VerifyResult, error)
}

func (v verifier) Verify(ctx context.Context, id string) (backupkit.VerifyResult, error) {
	return v.verify(ctx, v.st, id, v.opts)
}

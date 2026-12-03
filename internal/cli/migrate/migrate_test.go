package migrate

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gomigrate "github.com/golang-migrate/migrate/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/maintenance"
)

// fakeMigrator records which operation the command asked for.
type fakeMigrator struct {
	calls  []string
	steps  int
	err    error
	closed bool
	// forced is the version passed to Force. version / dirty / versionErr are
	// what Version returns.
	forced     int
	version    uint
	dirty      bool
	versionErr error
}

func (f *fakeMigrator) Up() error   { f.calls = append(f.calls, "up"); return f.err }
func (f *fakeMigrator) Down() error { f.calls = append(f.calls, "down"); return f.err }
func (f *fakeMigrator) Steps(n int) error {
	f.calls = append(f.calls, "steps")
	f.steps = n
	return f.err
}
func (f *fakeMigrator) Force(v int) error {
	f.calls = append(f.calls, "force")
	f.forced = v
	return f.err
}
func (f *fakeMigrator) Version() (uint, bool, error) { return f.version, f.dirty, f.versionErr }
func (f *fakeMigrator) Close() (error, error)        { f.closed = true; return nil, nil }

func writeConfig(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "default.yml")
	require.NoError(t, os.WriteFile(path, []byte(`url: https://example.tld/
db:
  host: db.example
  port: 5432
  db: misskey
  user: mk
  pass: secret
`), 0o600))
	return path
}

// testEnv returns an env whose migrator is m and whose logger never replaces
// the process default. The local track directory does not exist, so only the
// core track runs unless a test points localDir somewhere else.
func testEnv(t *testing.T, m *fakeMigrator, openErr error) (env, *bytes.Buffer, *[]string) {
	t.Helper()
	var out bytes.Buffer
	var opened []string
	return env{
		stdout:    &out,
		setLogger: func(*slog.Logger) {},
		open: func(src, db string) (migrator, error) {
			opened = append(opened, src, db)
			if openErr != nil {
				return nil, openErr
			}
			return m, nil
		},
		databaseURL: func(cfg *config.Config) string { return cfg.DatabaseURL("pgx5") },
		coreDir:     CoreDir,
		localDir:    filepath.Join(t.TempDir(), "absent-local"),
	}, &out, &opened
}

func TestRun_Directions(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		wantCalls []string
		wantSteps int
		wantLog   string
	}{
		{name: "default is up all", args: nil, wantCalls: []string{"up"}, wantLog: "migration completed"},
		{name: "up core only", args: []string{"-track", "core"}, wantCalls: []string{"up"}},
		{name: "up with steps", args: []string{"-direction", "up", "-track", "core", "-steps", "2"}, wantCalls: []string{"steps"}, wantSteps: 2},
		{name: "down all", args: []string{"-direction", "down", "-track", "core"}, wantCalls: []string{"down"}},
		{name: "down one step", args: []string{"-direction", "down", "-track", "core", "-steps", "1"}, wantCalls: []string{"steps"}, wantSteps: -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &fakeMigrator{}
			e, out, opened := testEnv(t, m, nil)
			args := append([]string{"-config", writeConfig(t)}, tt.args...)
			assert.Equal(t, 0, run(e, &bytes.Buffer{}, args))
			assert.Equal(t, tt.wantCalls, m.calls)
			assert.Equal(t, tt.wantSteps, m.steps)
			assert.True(t, m.closed, "the migrator must be closed")
			require.Len(t, *opened, 2)
			assert.Equal(t, "file://migration", (*opened)[0])
			assert.True(t, strings.HasPrefix((*opened)[1], "pgx5://"), "database URL must use the pgx5 driver: %s", (*opened)[1])
			if tt.wantLog != "" {
				assert.Contains(t, out.String(), tt.wantLog)
			}
		})
	}
}

func TestRun_NoChangeIsSuccess(t *testing.T) {
	m := &fakeMigrator{err: gomigrate.ErrNoChange}
	e, out, _ := testEnv(t, m, nil)
	assert.Equal(t, 0, run(e, &bytes.Buffer{}, []string{"-config", writeConfig(t)}))
	assert.Contains(t, out.String(), "no migration changes to apply")
}

func TestRun_Failures(t *testing.T) {
	t.Run("invalid flag values stop before the database", func(t *testing.T) {
		for _, tt := range []struct {
			args []string
			want string
		}{
			{[]string{"-direction", "sideways"}, `invalid -direction "sideways"`},
			{[]string{"-direction", "UP"}, `invalid -direction "UP"`},
			{[]string{"-steps", "-1"}, "-steps must be 0 or greater, got -1"},
			{[]string{"-direction", "down", "-track", "core", "-steps", "-3"}, "-steps must be 0 or greater, got -3"},
			{[]string{"-track", "fork"}, `invalid -track "fork"`},
			{[]string{"-track", "Core"}, `invalid -track "Core"`},
			// down は系列の指定が必須 (#3428)。省略を「両方」や「core」と解釈しない。
			{[]string{"-direction", "down"}, "-direction down requires -track core or -track local"},
			{[]string{"-direction", "down", "-steps", "1"}, "-direction down requires -track core or -track local"},
			{[]string{"-direction", "up", "-steps", "1"}, "-steps requires -track core or -track local"},
		} {
			m := &fakeMigrator{}
			e, _, opened := testEnv(t, m, nil)
			var flagOut bytes.Buffer
			assert.Equal(t, 2, run(e, &flagOut, append([]string{"-config", writeConfig(t)}, tt.args...)), tt.args)
			assert.Empty(t, *opened, "must not connect: %v", tt.args)
			assert.Empty(t, m.calls, tt.args)
			assert.Contains(t, flagOut.String(), tt.want)
			assert.Contains(t, flagOut.String(), "Usage: elythia migrate")
		}
	})
	t.Run("migration error", func(t *testing.T) {
		m := &fakeMigrator{err: errors.New("boom")}
		e, out, _ := testEnv(t, m, nil)
		assert.Equal(t, 1, run(e, &bytes.Buffer{}, []string{"-config", writeConfig(t)}))
		assert.Contains(t, out.String(), "migration failed")
	})
	t.Run("open error", func(t *testing.T) {
		e, out, _ := testEnv(t, nil, errors.New("dial"))
		assert.Equal(t, 1, run(e, &bytes.Buffer{}, []string{"-config", writeConfig(t)}))
		assert.Contains(t, out.String(), "failed to create migrator")
	})
	t.Run("tls error carries the hint", func(t *testing.T) {
		certErr := &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}
		e, out, _ := testEnv(t, nil, certErr)
		assert.Equal(t, 1, run(e, &bytes.Buffer{}, []string{"-config", writeConfig(t)}))
		assert.Contains(t, out.String(), "hint=")
	})
	t.Run("pooler rejecting the startup options carries the hint", func(t *testing.T) {
		// "-c jit=off"を送るのはDSN()の経路だけで、migrate本体(DatabaseURL)は
		// 送らない。プーラーに拒まれうるのは、その前のCherryPickの確認。
		rejected := errors.New("server error: FATAL: unsupported startup parameter in options: jit (SQLSTATE 08P01)")
		e, out, _ := testEnv(t, &fakeMigrator{}, nil)
		e.cherrypick = func(*config.Config) (maintenance.CherryPickReport, error) {
			return maintenance.CherryPickReport{}, rejected
		}
		assert.Equal(t, 1, run(e, &bytes.Buffer{}, []string{"-config", writeConfig(t)}))
		assert.Contains(t, out.String(), "failed to check whether the database came from CherryPick")
		assert.Contains(t, out.String(), "track_extra_parameters")
	})
	t.Run("pooler rejection under -allow-cherrypick still carries the hint", func(t *testing.T) {
		rejected := errors.New("server error: FATAL: unsupported startup parameter in options: jit (SQLSTATE 08P01)")
		e, out, _ := testEnv(t, &fakeMigrator{}, nil)
		e.cherrypick = func(*config.Config) (maintenance.CherryPickReport, error) {
			return maintenance.CherryPickReport{}, rejected
		}
		run(e, &bytes.Buffer{}, []string{"-config", writeConfig(t), "-allow-cherrypick"})
		assert.Contains(t, out.String(), "migrating because of -allow-cherrypick")
		assert.Contains(t, out.String(), "track_extra_parameters")
	})
	t.Run("missing config", func(t *testing.T) {
		e, out, opened := testEnv(t, &fakeMigrator{}, nil)
		assert.Equal(t, 1, run(e, &bytes.Buffer{}, []string{"-config", filepath.Join(t.TempDir(), "absent.yml")}))
		assert.Contains(t, out.String(), "failed to load config")
		assert.Empty(t, *opened)
	})
}

func TestRun_Flags(t *testing.T) {
	var flagOut bytes.Buffer
	e, _, opened := testEnv(t, &fakeMigrator{}, nil)
	assert.Equal(t, 0, run(e, &flagOut, []string{"-h"}))
	for _, name := range []string{"-config", "-direction", "-steps", "-track"} {
		assert.Contains(t, flagOut.String(), name)
	}
	assert.Equal(t, 2, run(e, &bytes.Buffer{}, []string{"-nope"}))
	assert.Empty(t, *opened, "flag errors must stop before touching the database")
}

func TestDefaultEnv(t *testing.T) {
	e := defaultEnv()
	assert.Equal(t, os.Stdout, e.stdout)
	assert.Equal(t, "migration", e.coreDir)
	assert.Equal(t, "migration/local", e.localDir)
	assert.NotNil(t, e.maintenance)
	cfg, err := config.Load(writeConfig(t))
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(e.databaseURL(cfg), "pgx5://"), "database URL must use the pgx5 driver")
	// 存在しない source を渡すと golang-migrate がエラーを返す。本物の
	// gomigrate.New に繋がっていることだけを確かめる。
	_, err = e.open("file://"+filepath.Join(t.TempDir(), "absent"), "pgx5://127.0.0.1:1/none")
	assert.Error(t, err)
}

func TestRunEntryPoint_MissingConfig(t *testing.T) {
	// 既定の env は slog.Default を張り替えるので、テストの後に戻す。
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	assert.Equal(t, 1, Run([]string{"-config", filepath.Join(t.TempDir(), "absent.yml")}))
}

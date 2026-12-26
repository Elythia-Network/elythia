package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	bkp "github.com/elythia-network/elythia/internal/backup"
	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/core/selfcheck"
	"github.com/elythia-network/elythia/internal/testutil"
)

const rsCoreMigrations = "../../../migration"

// rsConfig writes a configuration file. extra is appended verbatim.
func rsConfig(t *testing.T, db string, extra string) string {
	t.Helper()
	dead := testutil.DeadPort(t)
	body := fmt.Sprintf(`url: http://127.0.0.1:%d/
port: 3000
db:
  host: 127.0.0.1
  port: %d
  db: %s
  user: none
  pass: none
redis:
  host: 127.0.0.1
  port: %d
%s`, dead, dead, db, dead, extra)
	path := filepath.Join(t.TempDir(), "default.yml")
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	return path
}

const rsBackupSection = `backup:
  storage:
    type: dir
    dir:
      path: /mnt/backup
`

type rsCalls struct {
	restore  *bkp.RestoreOptions
	replace  []string
	cleaned  bool
	checked  []string
	restorer *bkp.Restorer
}

// rsEnv returns an env whose database and Redis steps are recorded fakes.
func rsEnv(calls *rsCalls) (restoreEnv, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	return restoreEnv{
		stdout: &out, stderr: &errOut,
		openStorage: func(config.BackupStorageOptions) (bkp.Storage, error) { return nil, nil },
		restore: func(_ context.Context, r *bkp.Restorer, o bkp.RestoreOptions) (*bkp.RestoreResult, error) {
			calls.restore, calls.restorer = &o, r
			res := &bkp.RestoreResult{ID: "20261010T030000Z", Mode: o.Mode, Database: o.Database}
			if o.Mode == bkp.RestoreSwap {
				res.BeforeRestore = o.Database + "_before_restore_x"
			}
			return res, nil
		},
		replace: func(_ context.Context, r *bkp.Restorer, m, db, keepAs, repl string) error {
			calls.replace, calls.restorer = []string{m, db, keepAs, repl}, r
			return nil
		},
		cleanRedis: func(context.Context, *config.Config) (bkp.RedisCleanupResult, error) {
			calls.cleaned = true
			return bkp.RedisCleanupResult{Deleted: map[string]int64{"list:*": 3}}, nil
		},
		check: func(_ context.Context, _ *config.Config, core, local string) (selfcheck.Report, error) {
			calls.checked = []string{core, local}
			return selfcheck.Report{OK: true, Results: []selfcheck.Result{{Name: "database", Status: selfcheck.StatusOK}}}, nil
		},
		now: func() time.Time { return time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC) },
	}, &out, &errOut
}

// 後始末の警告は標準エラー出力に出し、リストアは成功で終える。
func TestClearRedis_PrintsTheWarnings(t *testing.T) {
	var calls rsCalls
	e, out, errOut := rsEnv(&calls)
	e.cleanRedis = func(context.Context, *config.Config) (bkp.RedisCleanupResult, error) {
		return bkp.RedisCleanupResult{Deleted: map[string]int64{"list:*": 3}, Warnings: []string{"could not clear the buffer"}}, nil
	}
	assert.Equal(t, 0, e.clearRedis(context.Background(), &config.Config{}))
	assert.Contains(t, errOut.String(), "WARNING: could not clear the buffer")
	assert.Contains(t, out.String(), "cleared 3 redis keys")
}

func TestRestoreFlags(t *testing.T) {
	cfg := rsConfig(t, "elythia", rsBackupSection)
	cases := map[string][]string{
		"no confirm":         {"-config", cfg, "-id", "latest", "-mode", "swap"},
		"no id":              {"-config", cfg, "-mode", "swap", "-confirm", "elythia"},
		"no mode":            {"-config", cfg, "-id", "latest", "-confirm", "elythia"},
		"bad mode":           {"-config", cfg, "-id", "latest", "-mode", "copy", "-confirm", "elythia"},
		"rollback with id":   {"-config", cfg, "-rollback", "x", "-id", "latest", "-confirm", "elythia"},
		"rollback with mode": {"-config", cfg, "-rollback", "x", "-mode", "swap", "-confirm", "elythia"},
		"stray argument":     {"-config", cfg, "-id", "latest", "-mode", "swap", "-confirm", "elythia", "now"},
		"unknown flag":       {"-force"},
	}
	for name, args := range cases {
		var calls rsCalls
		e, _, _ := rsEnv(&calls)
		assert.Equal(t, 2, restore(e, args), name)
		assert.Nil(t, calls.restore, name)
	}
	var calls rsCalls
	e, _, _ := rsEnv(&calls)
	assert.Equal(t, 0, restore(e, []string{"-h"}))
}

func TestRestoreRunsTheSteps(t *testing.T) {
	cfg := rsConfig(t, "elythia", rsBackupSection+`  tools:
    pgRestore: /usr/local/bin/pg_restore
`)
	var calls rsCalls
	e, out, errOut := rsEnv(&calls)
	code := restore(e, []string{"-config", cfg, "-id", "latest", "-mode", "swap", "-confirm", "elythia",
		"-maintenance-db", "elythia_admin", "-migrations", "mig", "-tmp-dir", "/var/tmp"})
	require.Equal(t, 0, code, errOut.String())
	require.NotNil(t, calls.restore)
	assert.Equal(t, bkp.RestoreOptions{ID: "latest", Mode: bkp.RestoreSwap, Database: "elythia", Confirm: "elythia", MaintenanceDB: "elythia_admin"}, *calls.restore)
	r := calls.restorer
	assert.Equal(t, "mig", r.CoreMigrationsDir)
	assert.Equal(t, filepath.Join("mig", "local"), r.LocalMigrationsDir)
	assert.Equal(t, "/var/tmp", r.TempDir)
	assert.Equal(t, "/usr/local/bin/pg_restore", r.PgRestore)
	assert.True(t, calls.cleaned)
	assert.Equal(t, []string{"mig", filepath.Join("mig", "local")}, calls.checked)
	assert.Contains(t, out.String(), "kept as elythia_before_restore_x")
	assert.Contains(t, out.String(), "-rollback elythia_before_restore_x -confirm elythia")
	assert.Contains(t, out.String(), "cleared 3 redis keys")

	// 空の DB へ戻す形では、退避した DB の案内を出さず、既定で Redis を消さない
	// (版上げ・引っ越しでは、戻す DB は止めた時点の DB そのもの)。検査は流す。
	calls = rsCalls{}
	e, out, _ = rsEnv(&calls)
	e.openStorage = rsGens(t, rsGen{id: "20261010T030000Z", verified: true})
	require.Equal(t, 0, restore(e, []string{"-config", cfg, "-id", "latest", "-mode", "empty", "-confirm", "elythia"}))
	assert.False(t, calls.cleaned)
	assert.NotNil(t, calls.checked)
	assert.Contains(t, out.String(), "kept redis as it is")
	assert.NotContains(t, out.String(), "-rollback")
}

func TestRestoreFailures(t *testing.T) {
	withBackup := rsConfig(t, "elythia", rsBackupSection)
	args := func(cfg string) []string {
		return []string{"-config", cfg, "-id", "latest", "-mode", "swap", "-confirm", "elythia"}
	}
	cases := map[string]struct {
		args   []string
		mutate func(*restoreEnv)
		want   string
	}{
		"config":        {args(filepath.Join(t.TempDir(), "absent.yml")), nil, "load config"},
		"no backup":     {args(rsConfig(t, "elythia", "")), nil, "no backup: section"},
		"storage type":  {args(rsConfig(t, "elythia", "backup:\n  storage:\n    type: ftp\n")), func(e *restoreEnv) { e.openStorage = bkp.OpenStorage }, `unknown storage.type "ftp"`},
		"no marker":     {args(withBackup), func(e *restoreEnv) { e.openStorage = bkp.OpenStorage }, "open storage"},
		"storage error": {args(withBackup), func(e *restoreEnv) { e.openStorage = rsFailStorage }, "open storage"},
		"identity":      {args(rsConfig(t, "elythia", rsBackupSection+"  encryption:\n    identityFile: /nonexistent/key\n")), nil, "identityFile"},
		"restore": {args(withBackup), func(e *restoreEnv) {
			e.restore = func(context.Context, *bkp.Restorer, bkp.RestoreOptions) (*bkp.RestoreResult, error) {
				return nil, bkp.ErrRestoreConnections
			}
		}, "open connections"},
		"redis": {args(withBackup), func(e *restoreEnv) {
			e.cleanRedis = func(context.Context, *config.Config) (bkp.RedisCleanupResult, error) {
				return bkp.RedisCleanupResult{}, errors.New("redis down")
			}
		}, "redis down"},
		"check error": {args(withBackup), func(e *restoreEnv) {
			e.check = func(context.Context, *config.Config, string, string) (selfcheck.Report, error) {
				return selfcheck.Report{}, errors.New("db down")
			}
		}, "db down"},
		"check fails": {args(withBackup), func(e *restoreEnv) {
			e.check = func(context.Context, *config.Config, string, string) (selfcheck.Report, error) {
				return selfcheck.Report{Results: []selfcheck.Result{{Name: "database", Status: selfcheck.StatusFail, Hint: "run migrate"}}}, nil
			}
		}, "failed the checks"},
	}
	for name, c := range cases {
		var calls rsCalls
		e, out, errOut := rsEnv(&calls)
		if c.mutate != nil {
			c.mutate(&e)
		}
		assert.Equal(t, 1, restore(e, c.args), name)
		assert.Contains(t, errOut.String(), c.want, name)
		if name == "check fails" {
			assert.Contains(t, out.String(), "run migrate")
		}
		if name == "redis" {
			assert.Contains(t, errOut.String(), "already switched")
		}
	}
}

func rsFailStorage(config.BackupStorageOptions) (bkp.Storage, error) {
	return nil, errors.New("bucket missing")
}

func TestRestoreRedisFlag(t *testing.T) {
	cfg := rsConfig(t, "elythia", rsBackupSection)
	cases := []struct {
		args  []string
		clean bool
	}{
		{[]string{"-mode", "swap"}, true},
		{[]string{"-mode", "empty"}, false},
		{[]string{"-mode", "swap", "-redis", "auto"}, true},
		{[]string{"-mode", "empty", "-redis", "clean"}, true},
		{[]string{"-mode", "swap", "-redis", "keep"}, false},
	}
	for _, c := range cases {
		var calls rsCalls
		e, _, errOut := rsEnv(&calls)
		e.openStorage = rsGens(t, rsGen{id: "20261010T030000Z", verified: true})
		args := append([]string{"-config", cfg, "-id", "latest", "-confirm", "elythia"}, c.args...)
		require.Equal(t, 0, restore(e, args), "%v: %s", c.args, errOut.String())
		assert.Equal(t, c.clean, calls.cleaned, "%v", c.args)
		assert.NotNil(t, calls.checked, "%v", c.args)
	}
	var calls rsCalls
	e, _, errOut := rsEnv(&calls)
	assert.Equal(t, 2, restore(e, []string{"-config", cfg, "-id", "latest", "-confirm", "elythia", "-mode", "swap", "-redis", "flush"}))
	assert.Contains(t, errOut.String(), "-redis takes auto, clean or keep")
	assert.Nil(t, calls.restore)
	// ロールバックは swap と同じく既定で消し、keep なら消さない。
	e, _, _ = rsEnv(&calls)
	require.Equal(t, 0, restore(e, []string{"-config", cfg, "-rollback", "elythia_before_restore_1", "-confirm", "elythia", "-redis", "keep"}))
	assert.False(t, calls.cleaned)
}

// rsGen is one generation rsGens stores.
type rsGen struct {
	id       string
	verified bool
	// noMeta leaves out meta.json (an interrupted take); badMeta writes a
	// meta.json of an unknown format.
	noMeta, badMeta bool
}

// rsGens returns an openStorage that opens a marked directory holding gens.
func rsGens(t *testing.T, gens ...rsGen) func(config.BackupStorageOptions) (bkp.Storage, error) {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, bkp.CreateDirMarker(dir))
	st, err := bkp.NewDirStorage(dir)
	require.NoError(t, err)
	ctx := context.Background()
	put := func(key string, v any) {
		b, err := json.Marshal(v)
		require.NoError(t, err)
		require.NoError(t, st.Put(ctx, key, bytes.NewReader(b)))
	}
	for _, g := range gens {
		require.NoError(t, st.Put(ctx, bkp.Key(g.id, bkp.DumpFile), strings.NewReader("dump")))
		switch {
		case g.noMeta:
		case g.badMeta:
			put(bkp.Key(g.id, bkp.MetaFile), bkp.Meta{FormatVersion: bkp.MetaFormatVersion + 1, ID: g.id})
		default:
			put(bkp.Key(g.id, bkp.MetaFile), bkp.Meta{FormatVersion: bkp.MetaFormatVersion, ID: g.id, DumpFile: bkp.DumpFile})
		}
		if g.verified {
			put(bkp.Key(g.id, bkp.VerifyFile), bkp.VerifyResult{ID: g.id, OK: true})
		}
	}
	return func(config.BackupStorageOptions) (bkp.Storage, error) { return st, nil }
}

// TestRestoreRedisAutoNeedsNewest checks that -redis auto keeps Redis in
// the empty mode only when the generation is the newest in the storage.
func TestRestoreRedisAutoNeedsNewest(t *testing.T) {
	cfg := rsConfig(t, "elythia", rsBackupSection)
	const older, newer = "20261010T030000Z", "20261010T040000Z"
	run := func(open func(config.BackupStorageOptions) (bkp.Storage, error), extra ...string) (int, rsCalls, string) {
		var calls rsCalls
		e, _, errOut := rsEnv(&calls)
		e.openStorage = open
		args := append([]string{"-config", cfg, "-mode", "empty", "-confirm", "elythia"}, extra...)
		return restore(e, args), calls, errOut.String()
	}
	// 新しい世代が未検証なので、latest は古い世代になる。Redis の方が新しいので止める。
	newerUnverified := rsGens(t, rsGen{id: older, verified: true}, rsGen{id: newer})
	for _, id := range []string{"latest", older} {
		code, calls, errOut := run(newerUnverified, "-id", id)
		assert.Equal(t, 1, code, id)
		assert.Contains(t, errOut, "generation "+older+" is not the newest generation in the storage ("+newer+")", id)
		assert.Contains(t, errOut, "-redis clean", id)
		assert.Nil(t, calls.restore, id)
	}
	// 明示すれば、どちらでも進む。
	code, calls, errOut := run(newerUnverified, "-id", older, "-redis", "keep")
	require.Equal(t, 0, code, errOut)
	assert.False(t, calls.cleaned)
	code, calls, errOut = run(newerUnverified, "-id", older, "-redis", "clean")
	require.Equal(t, 0, code, errOut)
	assert.True(t, calls.cleaned)
	// 最新の世代を戻すなら、auto で残す。
	code, calls, errOut = run(newerUnverified, "-id", newer)
	require.Equal(t, 0, code, errOut)
	assert.False(t, calls.cleaned)
	assert.NotNil(t, calls.restore)
	// 途中で止まった世代 (meta.json が無い) は数えない。読めない meta.json の世代は数える。
	code, _, errOut = run(rsGens(t, rsGen{id: older, verified: true}, rsGen{id: newer, noMeta: true}), "-id", "latest")
	require.Equal(t, 0, code, errOut)
	code, _, errOut = run(rsGens(t, rsGen{id: older, verified: true}, rsGen{id: newer, badMeta: true}), "-id", older)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "not the newest")
	// 戻す世代が決まらなければ、その理由で止まる。
	code, _, errOut = run(rsGens(t, rsGen{id: older}), "-id", "latest")
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "no verified generation")
	// swap は auto で常に消すので、最新かどうかを見ない。
	var c rsCalls
	e, _, errOut2 := rsEnv(&c)
	e.openStorage = newerUnverified
	require.Equal(t, 0, restore(e, []string{"-config", cfg, "-mode", "swap", "-confirm", "elythia", "-id", older}), errOut2.String())
	assert.True(t, c.cleaned)
}

func TestRestoreRollback(t *testing.T) {
	// ロールバックは保存先を使わないので、backup: の節が無くても動く。
	cfg := rsConfig(t, "elythia", "")
	var calls rsCalls
	e, out, errOut := rsEnv(&calls)
	code := restore(e, []string{"-config", cfg, "-rollback", "elythia_before_restore_20261010030000", "-confirm", "elythia", "-migrations", "mig"})
	require.Equal(t, 0, code, errOut.String())
	assert.Equal(t, []string{"postgres", "elythia", "elythia_rolled_back_20261010120000", "elythia_before_restore_20261010030000"}, calls.replace)
	assert.True(t, calls.cleaned)
	assert.Equal(t, []string{"mig", filepath.Join("mig", "local")}, calls.checked)
	assert.Contains(t, out.String(), "kept as elythia_rolled_back_20261010120000")

	calls = rsCalls{}
	e, _, errOut = rsEnv(&calls)
	assert.Equal(t, 1, restore(e, []string{"-config", cfg, "-rollback", "elythia_before_restore_1", "-confirm", "other"}))
	assert.Contains(t, errOut.String(), "-confirm elythia")
	assert.Nil(t, calls.replace)

	// ロールバックで脇へ置いた DB を戻す (ロールバックの取り消し)。
	calls = rsCalls{}
	e, _, errOut = rsEnv(&calls)
	require.Equal(t, 0, restore(e, []string{"-config", cfg, "-rollback", "elythia_rolled_back_20261010030000", "-confirm", "elythia"}), errOut.String())
	assert.Equal(t, []string{"postgres", "elythia", "elythia_rolled_back_20261010120000", "elythia_rolled_back_20261010030000"}, calls.replace)

	// 退避した DB の形でない名前は受けない。
	calls = rsCalls{}
	for _, name := range []string{"misskey", "other_before_restore_1", "elythia_restore_1", "other_rolled_back_1"} {
		e, _, errOut = rsEnv(&calls)
		assert.Equal(t, 1, restore(e, []string{"-config", cfg, "-rollback", name, "-confirm", "elythia"}), name)
		assert.Contains(t, errOut.String(), "_before_restore_<time>", name)
		assert.Nil(t, calls.replace, name)
	}

	e, _, errOut = rsEnv(&calls)
	e.replace = func(context.Context, *bkp.Restorer, string, string, string, string) error {
		return bkp.ErrRestoreConnections
	}
	assert.Equal(t, 1, restore(e, []string{"-config", cfg, "-rollback", "elythia_before_restore_1", "-confirm", "elythia"}))
	assert.Contains(t, errOut.String(), "open connections")
}

func TestConnFor(t *testing.T) {
	cfg := &config.Config{DB: config.DBOptions{Host: "db.internal", Port: 5432, DB: "elythia", User: "app", Pass: "p@ss word"}}
	c := connFor(cfg)
	assert.Contains(t, c.SQL("other"), "dbname=other")
	assert.Contains(t, c.Migrate("other"), "pgx5://app:p%40ss%20word@db.internal:5432/other")
	tool, env := c.Tool("other")
	// pg_restore / psql (libpq) にも本体と同じ接続の待ち時間が渡る (#3632)。
	assert.Equal(t, "postgresql://app@db.internal:5432/other?connect_timeout=10&sslmode=disable", tool)
	assert.Equal(t, []string{"PGPASSWORD=p@ss word"}, env)
	assert.Equal(t, "elythia", cfg.DB.DB, "connFor must not change the config")

	uds := &config.Config{DB: config.DBOptions{Host: "/var/run/postgresql", Port: 5432, DB: "elythia", User: "app"}}
	tool, env = connFor(uds).Tool("elythia")
	assert.True(t, strings.HasPrefix(tool, "postgresql://app@/elythia?"), tool)
	assert.Contains(t, tool, "host=%2Fvar%2Frun%2Fpostgresql")
	assert.Equal(t, []string{"PGPASSWORD="}, env)

	tool, env = toolConn("postgresql://host/db")
	assert.Equal(t, "postgresql://host/db", tool)
	assert.Nil(t, env)
	tool, env = toolConn("postgresql://u@host/db")
	assert.Equal(t, "postgresql://u@host/db", tool)
	assert.Nil(t, env)
	tool, _ = toolConn("::bad")
	assert.Equal(t, "::bad", tool)
}

func TestRestoreReadsIdentityFile(t *testing.T) {
	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	dir := t.TempDir()
	good := filepath.Join(dir, "key.txt")
	require.NoError(t, os.WriteFile(good, []byte("# created: now\n"+id.String()+"\n"), 0o600))
	bad := filepath.Join(dir, "bad.txt")
	require.NoError(t, os.WriteFile(bad, []byte("not a key\n"), 0o600))

	// 設定に書いた鍵が、Restorer に渡る。
	cfg := rsConfig(t, "elythia", rsBackupSection+"  encryption:\n    identityFile: "+good+"\n")
	var calls rsCalls
	e, _, errOut := rsEnv(&calls)
	require.Equal(t, 0, restore(e, []string{"-config", cfg, "-id", "latest", "-mode", "swap", "-confirm", "elythia"}), errOut.String())
	assert.Len(t, calls.restorer.Identities, 1)

	calls = rsCalls{}
	cfg = rsConfig(t, "elythia", rsBackupSection+"  encryption:\n    identityFile: "+bad+"\n")
	e, _, errOut = rsEnv(&calls)
	assert.Equal(t, 1, restore(e, []string{"-config", cfg, "-id", "latest", "-mode", "swap", "-confirm", "elythia"}))
	assert.Contains(t, errOut.String(), "parse identity file")
	assert.Nil(t, calls.restore)
}

func TestDefaultsReachUnreachableServices(t *testing.T) {
	path := rsConfig(t, "elythia", "")
	cfg, err := config.Load(path)
	require.NoError(t, err)
	ctx := context.Background()
	_, err = cleanRedis(ctx, cfg)
	assert.Error(t, err)
	_, err = checkRestored(ctx, cfg, rsCoreMigrations, filepath.Join(rsCoreMigrations, "local"))
	assert.Error(t, err)

	e := defaultRestoreEnv()
	// ロールバックの入れ替えは SwitchDatabase を通す (入れ替える前に名前を確かめる)。
	err = e.replace(ctx, &bkp.Restorer{Conn: connFor(cfg)}, "postgres", "elythia", "elythia_rolled_back_1", "elythia_before_restore_1")
	assert.ErrorContains(t, err, "check the database names before switching")
	// 保存先は (1) #3458 の実装で開く。
	assert.Equal(t, reflect.ValueOf(bkp.OpenStorage).Pointer(), reflect.ValueOf(e.openStorage).Pointer())
	assert.NotNil(t, e.restore)
	assert.NotNil(t, e.replace)
	assert.NotNil(t, e.now)
}

// TestRestoreMaintenanceDBDefaultsToTheConfig checks #3463 review L-2: without
// -maintenance-db, restore connects to maintenance.maintenanceDb, the
// database the maintenance judge uses, and to postgres when it is unset.
func TestRestoreMaintenanceDBDefaultsToTheConfig(t *testing.T) {
	for section, want := range map[string]string{
		"": "postgres",
		"maintenance:\n  maintenanceDb: elythia_admin\n": "elythia_admin",
	} {
		cfg := rsConfig(t, "elythia", rsBackupSection+section)
		var calls rsCalls
		e, _, errOut := rsEnv(&calls)
		code := restore(e, []string{"-config", cfg, "-id", "latest", "-mode", "swap", "-confirm", "elythia"})
		require.Equal(t, 0, code, errOut.String())
		require.NotNil(t, calls.restore)
		assert.Equal(t, want, calls.restore.MaintenanceDB, section)
	}
}

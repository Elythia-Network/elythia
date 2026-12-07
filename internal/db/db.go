// Package db wires the GORM PostgreSQL connection used by the rest of the
// application. Lives in its own package so its dbresolver wiring tests do not
// drag down internal/model coverage (model is mostly pure struct definitions).
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	stdlog "log"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/elythia-network/elythia/internal/config"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/plugin/dbresolver"
)

// New opens a GORM database connection. If cfg.DBReplications is true and
// cfg.DBSlaves is non-empty, register read replicas via the dbresolver
// plugin so SELECT queries are routed to replicas.
func New(cfg *config.Config) (*gorm.DB, error) {
	gdb, err := gorm.Open(postgres.Open(cfg.DSN()), &gorm.Config{
		Logger: newGormLogger(cfg),
		// TypeORM互換: テーブル名をそのまま使う
		DisableNestedTransaction: true,
		// PrepareStmt は使わない (#3964)。文のキャッシュは pgx の既定
		// (QueryExecModeCacheStatement、接続ごとの LRU) に任せる。GORM の
		// PrepareStmt はトランザクションの中では文をそのトランザクションに結び
		// 付け直し、トランザクションごとに Parse して終わりに閉じていた。pgx の
		// キャッシュはトランザクションをまたいで使い回し、列の型が変わって
		// `cached plan must not change result type` で失敗した文は捨てて次に
		// 準備し直す (PrepareStmt では同じ接続で失敗し続けた)。
	})
	if err != nil {
		if hint := cfg.DBTLSErrorHint(err); hint != "" {
			return nil, fmt.Errorf("failed to connect to database (%s): %w", hint, err)
		}
		if hint := cfg.DBConnectTimeoutHint(err); hint != "" {
			return nil, fmt.Errorf("failed to connect to database (%s): %w", hint, err)
		}
		if hint := cfg.DBStartupOptionsHint(err); hint != "" {
			return nil, fmt.Errorf("failed to connect to database (%s): %w", hint, err)
		}
		return nil, fmt.Errorf("failed to connect to database: %w", err)
	}

	// コネクションプール設定。未指定時はWebアプリケーション向けの適正値を採用する。
	// Goのデフォルト(MaxOpenConns=0=無制限)だと高負荷時にPGバックエンド生成コストが
	// テールレイテンシに直結するため、明示的に上限を設ける。
	sqlDB, err := gdb.DB()
	if err != nil {
		return nil, fmt.Errorf("failed to get underlying sql.DB: %w", err)
	}

	maxOpen := 25
	if cfg.DB.MaxOpenConns != nil {
		maxOpen = *cfg.DB.MaxOpenConns
	}
	maxIdle := 25
	if cfg.DB.MaxIdleConns != nil {
		maxIdle = *cfg.DB.MaxIdleConns
	}
	connMaxLifetime := 5 * time.Minute
	if cfg.DB.ConnMaxLifetime != nil {
		connMaxLifetime = time.Duration(*cfg.DB.ConnMaxLifetime) * time.Second
	}
	connMaxIdleTime := 5 * time.Minute
	if cfg.DB.ConnMaxIdleTime != nil {
		connMaxIdleTime = time.Duration(*cfg.DB.ConnMaxIdleTime) * time.Second
	}

	sqlDB.SetMaxOpenConns(maxOpen)
	sqlDB.SetMaxIdleConns(maxIdle)
	sqlDB.SetConnMaxLifetime(connMaxLifetime)
	sqlDB.SetConnMaxIdleTime(connMaxIdleTime)

	slog.Info("connected to PostgreSQL",
		"host", cfg.DB.Host,
		"port", cfg.DB.Port,
		"db", cfg.DB.DB,
		"maxOpenConns", maxOpen,
		"maxIdleConns", maxIdle,
		"connMaxLifetime", connMaxLifetime,
		"connMaxIdleTime", connMaxIdleTime,
	)

	// TS互換: dbReplications フラグを明示的に有効化しない限り dbSlaves を無視する
	if cfg.DBReplications && len(cfg.DBSlaves) > 0 {
		replicas := make([]gorm.Dialector, 0, len(cfg.DBSlaves))
		for i := range cfg.DBSlaves {
			replicas = append(replicas, postgres.Open(cfg.SlaveDSN(i)))
		}
		// dbresolver は SELECT を Replicas (RandomPolicy) へ、書き込みと
		// dbresolver.Write 明示クエリを Sources (primary) へ振り分ける。
		// Use() は内部で Initialize エラーを返しうるが現実装では起きないため
		// fail-fast でラップして上位に返す。
		if err := gdb.Use(dbresolver.Register(dbresolver.Config{
			Replicas: replicas,
			Policy:   dbresolver.RandomPolicy{},
		}).
			SetMaxOpenConns(maxOpen).
			SetMaxIdleConns(maxIdle).
			SetConnMaxLifetime(connMaxLifetime).
			SetConnMaxIdleTime(connMaxIdleTime),
		); err != nil {
			if hint := cfg.DBReplicaConnectTimeoutHint(err); hint != "" {
				return nil, fmt.Errorf("failed to register db replicas (%s): %w", hint, err)
			}
			if hint := cfg.DBStartupOptionsHint(err); hint != "" {
				return nil, fmt.Errorf("failed to register db replicas (%s): %w", hint, err)
			}
			return nil, fmt.Errorf("failed to register db replicas: %w", err)
		}
		slog.Info("registered PostgreSQL read replicas", "count", len(cfg.DBSlaves))
	}

	return gdb, nil
}

// Close closes every connection pool behind gdb: the primary and, when
// dbresolver is registered, each replica pool. Closing an already closed pool
// is a no-op, so calling Close twice is safe.
//
// gdb.DB() で取れるのは primary のプールだけで、dbresolver が持つ replica の
// プールは別にある。メンテナンスに入るときは DB への接続を 0 にする必要があり
// (#3463)、primary だけを閉じると replica への接続が残る。
func Close(gdb *gorm.DB) error {
	if gdb == nil {
		return nil
	}
	var errs []error
	if p, ok := gdb.Config.Plugins[(&dbresolver.DBResolver{}).Name()]; ok {
		if dr, ok := p.(*dbresolver.DBResolver); ok {
			errs = append(errs, dr.Call(func(pool gorm.ConnPool) error {
				return closeConnPool(pool)
			}))
		}
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		errs = append(errs, fmt.Errorf("get underlying sql.DB: %w", err))
	} else {
		errs = append(errs, sqlDB.Close())
	}
	return errors.Join(errs...)
}

// closeConnPool closes the *sql.DB behind one GORM connection pool.
func closeConnPool(pool gorm.ConnPool) error {
	switch p := pool.(type) {
	case *sql.DB:
		return p.Close()
	default:
		return fmt.Errorf("close connection pool: unsupported type %T", pool)
	}
}

// newGormLogger builds the GORM logger used for SQL logging.
//
// **既定でバインド値を SQL 文字列へ展開しない。**
//
// `logger.Default` は `IgnoreRecordNotFoundError: false` なので、`Warn` でも
// **`record not found` を含む全エラーで**展開済みの SQL を stdout に出す
// (`logger.go` の `case err != nil && l.LogLevel >= Error && (!errors.Is(err,
// ErrRecordNotFound) || !l.IgnoreRecordNotFoundError)`)。
//
// これが認証経路を直撃する。`auth.Authenticate` はまず native token として
// 引くので、アプリ / OAuth / MiAuth のトークンでは**必ず** not-found を経て
// から `access_token` 側で成功する。つまり通常利用でトークンが平文でログに
// 出る。同じ形でパスワードリセットトークン・メール確認コード・アプリ
// secret・招待コードが出うるし、書き込みエラーなら `twoFactorSecret` や
// `smtpPass` も出る。slow query (200ms 超) の経路は**成功したクエリ**でも
// 同じ展開をするので、ネイティブトークンもそこから出る。
//
// upstream は `postgres.ts` が `logging: process.env.NODE_ENV !== 'production'`
// で本番では SQL ログ自体を持たず、dev でも TypeORM がプレースホルダ付き SQL と
// パラメータを別々に出すので値が SQL に埋まらない。
//
// `logging.sql.enableQueryParamLogging` を真にしたときだけ従来どおり展開する
// (運用者が明示的に選んだ場合)。既定は偽。
func newGormLogger(cfg *config.Config) logger.Interface {
	return newGormLoggerTo(cfg, gormLogSink(cfg))
}

// gormLogSink picks where GORM writes.
//
// **`logging.level`・`logging.format`・`logging.domains` のどれかを書いたときは
// slog を通す (#3089、#4371)。** GORM のロガーは標準出力へ自前の書式で書くので、
// そのままだと `format: json` のログに JSON でない行が混ざり、`level: off` でも
// 遅いクエリの警告が出続ける (domains の `db` でも絞れない)。書いていないときは
// 前と同じ出力にする。
func gormLogSink(cfg *config.Config) logger.Writer {
	if cfg.Logging.Configured() {
		return slogWriter{logger: slog.Default}
	}
	return stdlog.New(os.Stdout, "\r\n", stdlog.LstdFlags)
}

// slogWriter turns each line GORM's logger writes into one slog record.
//
// どの枝を通ったか (パラメータを伏せる・not-found を出さない・切り詰める) は GORM の
// ロガーがそのまま決め、ここは書き出し先だけを変える。level は GORM が使う書式
// から取る (gormLogLevel)。logger は書くたびに読む。設定を読んだ後に既定の
// ロガーを作り直すため。
type slogWriter struct{ logger func() *slog.Logger }

func (w slogWriter) Printf(format string, args ...any) {
	msg := strings.ReplaceAll(strings.TrimSpace(fmt.Sprintf(format, args...)), "\n", " ")
	w.logger().Log(context.Background(), gormLogLevel(format, args), msg, "logger", "gorm")
}

// gormLogLevel maps the format GORM's logger.New (Colorful: false) uses to a
// slog level.
//
// Info / Warn / Error は `[info]` などの接頭辞が付く。Trace は、エラーと遅い
// クエリが同じ書式 (`%s %s\n[%.3fms] [rows:%v] %s`) で、2 つ目の引数が error か
// 文字列 ("SLOW SQL >= ...") かで分かれる。それ以外の Trace (パラメータを出す
// 設定のときだけ書く、全部のクエリ) は info。
func gormLogLevel(format string, args []any) slog.Level {
	switch {
	case strings.Contains(format, "[error]"):
		return slog.LevelError
	case strings.Contains(format, "[warn]"):
		return slog.LevelWarn
	case strings.HasPrefix(format, "%s %s\n"):
		if len(args) > 1 {
			if _, isErr := args[1].(error); isErr {
				return slog.LevelError
			}
		}
		return slog.LevelWarn
	}
	return slog.LevelInfo
}

// newGormLoggerTo is newGormLogger with an explicit sink, so tests can observe
// what actually reaches the log.
func newGormLoggerTo(cfg *config.Config, w logger.Writer) logger.Interface {
	paramLog := cfg.Logging != nil && cfg.Logging.SQL != nil && cfg.Logging.SQL.EnableQueryParamLog
	// **`disableQueryTruncation` を実際に効かせる。** 宣言と env バインドは
	// あったのにどこからも読まれておらず (dead config)、設定しても何も起きな
	// かった。upstream は `postgres.ts` の `truncateSql` で既定 100 文字に
	// 切り詰め、このフラグで無効化できる。
	truncate := true
	if cfg.Logging != nil && cfg.Logging.SQL != nil && cfg.Logging.SQL.DisableQueryTruncation {
		truncate = false
	}
	logLevel := logger.Warn
	if paramLog {
		logLevel = logger.Info
	}
	if truncate {
		w = truncatingWriter{inner: w}
	}
	return logger.New(w, logger.Config{
		SlowThreshold: 200 * time.Millisecond,
		LogLevel:      logLevel,
		// **not-found を SQL ごと出さない。** 認証経路が必ず通る枝で、
		// そこに渡る値は生のトークンそのもの。
		IgnoreRecordNotFoundError: true,
		// **バインド値を埋めない。** GORM はこれが偽だと
		// `Dialector.Explain(sql, vars...)` で値を SQL へ展開する。
		ParameterizedQueries: !paramLog,
		Colorful:             false,
	})
}

// sqlLogMaxChars mirrors upstream postgres.ts truncateSql (既定 100 文字)。
const sqlLogMaxChars = 100

// truncatingWriter clips long SQL statements before they reach the log.
//
// upstream は `truncateSql` で 100 文字に切り詰め、`disableQueryTruncation` で
// 無効化できる。mk-go はそのフラグを宣言だけしていて効いていなかった。
type truncatingWriter struct{ inner logger.Writer }

func (t truncatingWriter) Printf(format string, args ...any) {
	for i, a := range args {
		s, ok := a.(string)
		if !ok || len([]rune(s)) <= sqlLogMaxChars {
			continue
		}
		args[i] = string([]rune(s)[:sqlLogMaxChars]) + "..."
	}
	t.inner.Printf(format, args...)
}

package selfcheck

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"

	"github.com/elythia-network/elythia/internal/core/dbhealth"
	"github.com/elythia-network/elythia/internal/db/pgstat"
)

// LocalDeps are the dependencies the local checks inspect. どれも nil 可で、
// 渡されなかったものは skip になる (サーバー未起動でも config 検査だけ回せる
// ようにするため)。
type LocalDeps struct {
	DB *gorm.DB
	// DBErr は接続を開く時点で失敗した場合の理由。**「未配線」と「繋がらない」を
	// 区別する**ために持つ。両方 skip にすると、DB が落ちているのに
	// 「未配線」と表示されて運用者を誤誘導する。
	DBErr error
	Redis redis.UniversalClient
	// MigrationCount は同梱している up migration の本数。DB に記録された
	// version と突き合わせる。
	MigrationCount int
	// LocalMigrationLatest は fork の系列 (migration/local/、#3428) に同梱している
	// up migration の最大の version。0 なら fork の系列は無いものとして見ない
	// (Elythia 本体の利用者は `schema_migrations_local` を持たない)。
	LocalMigrationLatest int64
	// DBHealth は PostgreSQL の統計の読み取り (#3095)。nil なら skip。
	DBHealth func(ctx context.Context) (dbhealth.Report, error)
	// PgStatStatements は pg_stat_statements の設定と拡張の読み取り (#3909)。
	// nil なら skip。
	PgStatStatements func(ctx context.Context) (pgstat.State, error)
	// CronJobs reads the registered cron jobs and their last runs (#3050).
	// nil なら skip。
	CronJobs cronJobsFunc
	// Relays reads what each registered relay delivered (#3059). nil なら skip。
	Relays relaysFunc
	// ConfigWarnings returns the settings that have no effect (#3056).
	// nil なら skip。
	ConfigWarnings configWarningsFunc
}

// CheckDatabase verifies connectivity and migration state.
//
// migration の適用漏れは**起動はするが一部機能だけ壊れる**という形で出るので、
// 起動できたことをもって正常とみなせない。
func CheckDatabase(ctx context.Context, deps LocalDeps) Result {
	const name = "database"
	if deps.DBErr != nil {
		return failResult(name, fmt.Sprintf("接続できない: %v", deps.DBErr),
			"PostgreSQL が起動しているか、`db` のホスト・認証情報を確認する")
	}
	if deps.DB == nil {
		return skipResult(name, "DB が未配線")
	}
	sqlDB, err := deps.DB.DB()
	if err != nil {
		return failResult(name, fmt.Sprintf("接続を取得できない: %v", err), "`db` の設定を確認する")
	}
	if err := sqlDB.PingContext(ctx); err != nil {
		return failResult(name, fmt.Sprintf("ping 失敗: %v", err),
			"PostgreSQL が起動しているか、`db` のホスト・認証情報を確認する")
	}

	var row struct {
		Version int64
		Dirty   bool
	}
	if err := deps.DB.WithContext(ctx).
		Raw(`SELECT version, dirty FROM schema_migrations LIMIT 1`).
		Scan(&row).Error; err != nil {
		return failResult(name, "schema_migrations を読めない",
			"`make migrate-up` を実行してマイグレーションを適用する")
	}
	if row.Dirty {
		return failResult(name, fmt.Sprintf("migration が dirty (version %d)", row.Version),
			"前回のマイグレーションが中断している。失敗した version を手当てしてから `elythia migrate -force <当たっている version> -track core` で管理表を戻す (番号の決め方は docs/deployment.md の「マイグレーションが途中で止まったとき」)")
	}
	if deps.MigrationCount > 0 && row.Version < int64(deps.MigrationCount) {
		return failResult(name,
			fmt.Sprintf("適用済み version %d / 同梱 %d", row.Version, deps.MigrationCount),
			"`make migrate-up` で未適用のマイグレーションを当てる。適用漏れは「起動はするが一部機能だけ壊れる」形で出る")
	}
	detail := fmt.Sprintf("接続 ok / migration version %d", row.Version)
	if deps.LocalMigrationLatest > 0 {
		local, fail := checkLocalMigrations(ctx, deps)
		if fail != nil {
			return *fail
		}
		detail += fmt.Sprintf(" / local migration version %d", local)
	}
	return okResult(name, detail)
}

// checkLocalMigrations compares the fork's tracking table with the bundled
// local migrations. It returns the applied version, or a failure.
//
// **core と違って本数ではなく最大の version と比べる。** core は 000001 からの
// 通番なので本数 = 最後の version だが、fork の系列は 900001 のように飛んだ番号で
// 始めてもよい。golang-migrate の管理表は最後に当てた version を 1 行だけ持つので、
// 同梱の最大と一致すれば全部当たっている。
func checkLocalMigrations(ctx context.Context, deps LocalDeps) (int64, *Result) {
	const name = "database"
	var rows []struct {
		Version int64
		Dirty   bool
	}
	if err := deps.DB.WithContext(ctx).
		Raw(`SELECT version, dirty FROM schema_migrations_local LIMIT 1`).
		Scan(&rows).Error; err != nil {
		r := failResult(name, "schema_migrations_local を読めない (表が無ければ fork の migration が未適用)",
			"`make migrate-up` で fork の系列 (migration/local/) を適用する")
		return 0, &r
	}
	// 行が無い = 全段を down した後。管理表はあるが 1 本も当たっていない。
	var version int64
	if len(rows) == 1 {
		if rows[0].Dirty {
			r := failResult(name, fmt.Sprintf("fork の migration が dirty (version %d)", rows[0].Version),
				"前回の fork の migration が中断している。失敗した version を手当てしてから `elythia migrate -force <当たっている version> -track local` で管理表を戻す (番号の決め方は docs/deployment.md の「マイグレーションが途中で止まったとき」)")
			return 0, &r
		}
		version = rows[0].Version
	}
	if version < deps.LocalMigrationLatest {
		r := failResult(name,
			fmt.Sprintf("fork の migration: 適用済み version %d / 同梱の最新 %d", version, deps.LocalMigrationLatest),
			"`make migrate-up` で未適用の fork の migration (migration/local/) を当てる")
		return 0, &r
	}
	return version, nil
}

// CheckRootUser verifies that meta.rootUserId is set.
//
// **未設定だと `admin/accounts/create` が未認証で開いたままになる。** あの
// endpoint は `meta.rootUserId == nil && 未認証` を初回セットアップとみなす。
// `rootUserId` を書くのは signup service の初回セットアップ分岐だけで、公開
// `/api/signup` は本番でそこを通らないため、**登録を開放して通常の signup で
// 最初のアカウントを作ると永久に NULL のまま**になる。`update-meta` は
// `rootUserId` を protected として落とすので、管理者が手で埋めることもできない。
//
// handler 側にも「ローカル利用者が既に居るなら初回セットアップ扱いにしない」
// ガードを入れてあるので窓自体は閉じるが、**そこに依存している状態は運用者に
// 見えるべき**なので警告する。root が居ないと `IsAdministrator` の root 判定も
// 効かない。
func CheckRootUser(ctx context.Context, deps LocalDeps) Result {
	const name = "root user"
	if deps.DB == nil {
		return skipResult(name, "DB が未配線")
	}
	var rootID *string
	if err := deps.DB.WithContext(ctx).
		Raw(`SELECT "rootUserId" FROM meta LIMIT 1`).
		Scan(&rootID).Error; err != nil {
		return failResult(name, "meta を読めない", "DB の状態を確認する")
	}
	if rootID == nil || *rootID == "" {
		return failResult(name, "meta.rootUserId が未設定",
			"root を指名し直すには DB を直接更新する (`update-meta` は rootUserId を受け付けない)。未設定のままだと root 判定が効かず、初回セットアップ窓の判定がローカル利用者数のガードだけに依存する")
	}
	return okResult(name, "meta.rootUserId 設定済み")
}

// CheckRedis verifies connectivity.
func CheckRedis(ctx context.Context, deps LocalDeps) Result {
	const name = "redis"
	if deps.Redis == nil {
		return skipResult(name, "Redis が未配線")
	}
	if err := deps.Redis.Ping(ctx).Err(); err != nil {
		return failResult(name, fmt.Sprintf("ping 失敗: %v", err),
			"Redis が起動しているか、`redis` のホスト・認証情報を確認する")
	}
	return okResult(name, "接続 ok")
}

// healthTimeout bounds the database-health check (変数なのはテストで短くするため)。
var healthTimeout = 10 * time.Second

// maxHealthDetails bounds how many tables the database-health warning names.
const maxHealthDetails = 5

// CheckDatabaseHealth warns about bloated or unvacuumed tables (#3095).
//
// **警告であって失敗ではない。** 動いてはいるが、放置すると膨らみ続けて
// ある日性能が落ちる類の問題なので、fail にして「壊れている」と見せない。
func CheckDatabaseHealth(ctx context.Context, deps LocalDeps) Result {
	const name = "database-health"
	if deps.DBHealth == nil {
		return skipResult(name, "未配線")
	}
	// **この検査だけで全体の期限を食い潰さない。** doctor は全体で 1 つの期限を
	// 共有しているので、ここが待たされると後ろの検査まで deadline で FAIL し、
	// 診断が事実と違うものを指す。
	hctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	r, err := deps.DBHealth(hctx)
	if errors.Is(err, context.DeadlineExceeded) {
		return warnResult(name, fmt.Sprintf("統計の読み取りが %s 以内に終わらない", healthTimeout),
			"PostgreSQL が高負荷か、統計の読み取りが待たされている。時間をおいて再実行する")
	}
	if err != nil {
		return warnResult(name, fmt.Sprintf("統計を読めない: %v", err),
			"PostgreSQL の統計 (pg_stat_user_tables) を読む権限があるか確認する")
	}
	problems := r.Problems
	if len(problems) == 0 {
		return okResult(name, fmt.Sprintf("dead tuple と VACUUM に問題なし (%d テーブル)", len(r.Tables)))
	}
	details := make([]string, 0, maxHealthDetails)
	for i, p := range problems {
		if i == maxHealthDetails {
			details = append(details, fmt.Sprintf("ほか %d 件", len(problems)-maxHealthDetails))
			break
		}
		details = append(details, p.Detail)
	}
	return warnResult(name, strings.Join(details, " / "),
		"該当のテーブルに `VACUUM (ANALYZE)` を実行する。繰り返すなら autovacuum の設定 (autovacuum_vacuum_scale_factor など) を見直す。詳細は管理画面の「データベース」")
}

// CheckPgStatStatements warns when pg_stat_statements is half set up (#3909):
// preloaded without the extension, or the extension without the preload (its
// view then fails to read).
//
// どちらも使っていないのは既定の状態なので ok にする。警告で止めない (性能を
// 測る道具で、無くても動く)。
func CheckPgStatStatements(ctx context.Context, deps LocalDeps) Result {
	const name = "pg-stat-statements"
	if deps.PgStatStatements == nil {
		return skipResult(name, "未配線")
	}
	hctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	st, err := deps.PgStatStatements(hctx)
	if err != nil {
		return warnResult(name, fmt.Sprintf("状態を読めない: %v", err),
			"pg_settings と pg_extension を読めるか確認する")
	}
	switch {
	case st.Preloaded && st.Installed:
		return okResult(name, "有効 (shared_preload_libraries に入っていて、拡張もある)")
	case !st.Preloaded && !st.Installed:
		return okResult(name, "使っていない (shared_preload_libraries に無い)")
	case st.Preloaded:
		return warnResult(name, "shared_preload_libraries に入っているが、この DB に拡張が無い",
			"Elythia は起動のときに拡張を作るが、DB の利用者が superuser でないと作れない。superuser でこの DB に接続して `"+pgstat.CreateSQL+";` を実行する")
	default:
		return warnResult(name, "拡張はあるが、shared_preload_libraries に入っていない (pg_stat_statements の view を読むとエラーになる)",
			"PostgreSQL の shared_preload_libraries に pg_stat_statements を足して再起動する。使わないなら superuser で `DROP EXTENSION pg_stat_statements;` を実行する")
	}
}

// Run executes every check and returns the aggregate report.
//
// 検査は**止めずに全部走らせる**。最初の失敗で打ち切ると、運用者は直しては
// 走らせ直すのを繰り返すことになる。
func Run(ctx context.Context, checker *Checker, deps LocalDeps) Report {
	results := []Result{checker.CheckConfig(), CheckConfigConsistency(deps)}
	results = append(results,
		CheckDatabase(ctx, deps),
		CheckDatabaseHealth(ctx, deps),
		CheckPgStatStatements(ctx, deps),
		CheckRootUser(ctx, deps),
		CheckRedis(ctx, deps),
		CheckCronJobs(ctx, deps),
		CheckRelays(ctx, deps),
		checker.CheckWebFinger(ctx),
		checker.CheckNodeInfo(ctx),
		checker.CheckActor(ctx),
		checker.CheckTLS(ctx),
	)
	return newReport(results)
}

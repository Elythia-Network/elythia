package trustlevel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/elythia-network/elythia/plugin"
)

// reconciler walks local users and grants the role to those that qualify.
//
// **イベントではなく走査で作る (#2586)。** 実績の集計をイベントの加算で持つと、
// 重複・欠落・順序逆転がそのまま結果の誤差になる。毎回 API から現在値を読み直せば
// 結果は冪等で、後からイベントを足しても意味が変わらない。
type reconciler struct {
	ctx plugin.Context
	cfg config
	db  *sql.DB
}

// run performs one full pass and records what happened.
func (r *reconciler) run(ctx context.Context) error {
	started := time.Now()
	var scanned, granted, failed int
	var runErr error

	caller := r.ctx.API().AsUser(r.cfg.ActorID)
	for offset := 0; ; offset += r.cfg.PageSize {
		users, err := r.page(ctx, caller, offset)
		if err != nil {
			runErr = err
			break
		}
		if len(users) == 0 {
			break
		}
		scanned += len(users)
		// ページごとに 1 回で読む。1 人ずつ読むと、付与済みの利用者も含めて人数だけ往復する。
		states, err := r.load(ctx, users)
		if err != nil {
			runErr = err
			break
		}
		var outcomes []outcome
		for _, u := range users {
			ok, err := r.evaluate(ctx, caller, u, states[u.ID], &outcomes)
			switch {
			case err != nil:
				failed++
			case ok:
				granted++
			}
		}
		r.save(ctx, outcomes...)
		if len(users) < r.cfg.PageSize {
			break
		}
	}

	r.record(ctx, started, scanned, granted, failed, runErr)
	if failed > 0 {
		r.ctx.Logger().Warn("付与に失敗した利用者があります",
			"failed", failed, "管理画面", "/admin/plugin/trustlevel")
	}
	// **個々の付与失敗でジョブを失敗にしない。** ジョブがエラーを返すと queue が
	// 1 周まるごと再試行する。主体の管理者が使えないなら全員が失敗するので、
	// 再試行しても同じところで止まるだけで、キューを埋めるだけになる。原因は
	// subjects.last_error と runs に残り、管理画面の failing 件数で見える。
	//
	// 一覧そのものが引けなかった場合 (runErr) は別で、一時的な失敗なら再試行に
	// 意味がある。
	//
	// **1 周の記録を残してから返す。** 途中で落ちた回こそ、あとで原因を追いたくなる。
	return runErr
}

// user is the slice of admin/show-users each pass needs.
//
// 生の JSON から必要な項目だけ取り出す。レスポンス全体を構造体にすると、
// upstream の項目増減がそのままプラグインの破綻になる。
type user struct {
	ID          string `json:"id"`
	Host        *string
	CreatedAt   time.Time
	NotesCount  int
	IsSuspended bool
}

// page fetches one batch of local users.
func (r *reconciler) page(ctx context.Context, caller plugin.Caller, offset int) ([]user, error) {
	raw, err := caller.Call(ctx, "admin/show-users", map[string]any{
		"limit":  r.cfg.PageSize,
		"offset": offset,
		"sort":   "+createdAt",
		"state":  "all",
		"origin": "local",
	})
	if err != nil {
		return nil, fmt.Errorf("admin/show-users: %w", err)
	}
	var rows []struct {
		ID          string  `json:"id"`
		Host        *string `json:"host"`
		CreatedAt   string  `json:"createdAt"`
		NotesCount  int     `json:"notesCount"`
		IsSuspended bool    `json:"isSuspended"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("admin/show-users の応答を読めません: %w", err)
	}
	out := make([]user, 0, len(rows))
	for _, row := range rows {
		u := user{
			ID: row.ID, Host: row.Host,
			NotesCount: row.NotesCount, IsSuspended: row.IsSuspended,
		}
		// createdAt が読めない行は「作成日時が分からない」= 昇格させない。
		// **不明を有利に倒さない。**
		if t, err := time.Parse(time.RFC3339, row.CreatedAt); err == nil {
			u.CreatedAt = t
		}
		out = append(out, u)
	}
	return out, nil
}

// evaluate decides one user and grants the role when they qualify. What it
// decided without granting is added to outcomes, for the caller to save.
// 戻り値の bool は「この回で新たに付与したか」。
func (r *reconciler) evaluate(ctx context.Context, caller plugin.Caller, u user, state state, outcomes *[]outcome) (bool, error) {
	// 既に付与済み / 保留中は何もしない。**保留は運営者の判断なので、
	// 条件を満たしても覆さない。**
	if state.held {
		return false, nil
	}
	if state.granted {
		return false, nil
	}

	if reason, ok := r.qualifies(u); !ok {
		*outcomes = append(*outcomes, outcome{userID: u.ID, reason: reason})
		return false, nil
	}

	// **付与する直前に読み直す。** 状態はページの先頭でまとめて読むので、その後で運営者が
	// 保留にした利用者へ付与しないようにする。ここへ来るのは新しく条件を満たした人だけ。
	latest, err := r.load(ctx, []user{u})
	if err != nil {
		return false, err
	}
	if latest[u.ID].held || latest[u.ID].granted {
		return false, nil
	}

	if err := r.grant(ctx, caller, u.ID); err != nil {
		// **主体の管理者が使えないときはここに出る。** 保存しておかないと
		// 「なぜか昇格が止まっている」を外から追えない。
		r.save(ctx, outcome{userID: u.ID, reason: "付与に失敗", lastErr: err.Error()})
		return false, err
	}
	r.save(ctx, outcome{userID: u.ID, granted: true, reason: "条件を満たしました"})
	return true, nil
}

// qualifies reports whether u meets the criteria, with the reason it did not.
func (r *reconciler) qualifies(u user) (string, bool) {
	// リモートは対象外。ロールはローカル利用者の権限なので、そもそも意味が無い。
	if u.Host != nil && *u.Host != "" {
		return "リモートユーザー", false
	}
	if u.IsSuspended {
		return "凍結されています", false
	}
	if u.CreatedAt.IsZero() {
		return "作成日時が読めません", false
	}
	age := time.Since(u.CreatedAt)
	if want := time.Duration(r.cfg.MinAccountAgeDays) * 24 * time.Hour; age < want {
		return fmt.Sprintf("作成から %d 日未満", r.cfg.MinAccountAgeDays), false
	}
	if u.NotesCount < r.cfg.MinNotes {
		return fmt.Sprintf("ノートが %d 件未満 (%d)", r.cfg.MinNotes, u.NotesCount), false
	}
	return "", true
}

// grant assigns the role, treating "already assigned" as success.
func (r *reconciler) grant(ctx context.Context, caller plugin.Caller, userID string) error {
	_, err := caller.Call(ctx, "admin/roles/assign", map[string]any{
		"userId": userID,
		"roleId": r.cfg.RoleID,
		// **expiresAt は渡さない。** 期限付きだと TS へ切り替えた後に失効し、
		// プラグインが居ないので再付与されない。保留はこちらの状態で持つ。
	})
	if err == nil {
		return nil
	}
	// **409 は目的の状態。** 冪等に回すので、既に付いていることを異常系に
	// すると reconcile のたびに失敗が積み上がる。
	var apiErr *plugin.APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict {
		return nil
	}
	return err
}

// state is what the plugin remembers about one user.
type state struct {
	granted bool
	held    bool
}

// load returns what is remembered about users, keyed by user id. Users without
// a row are absent.
func (r *reconciler) load(ctx context.Context, users []user) (map[string]state, error) {
	ids := make([]string, len(users))
	for i, u := range users {
		ids[i] = u.ID
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT user_id, granted, held FROM subjects WHERE user_id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]state, len(users))
	for rows.Next() {
		var id string
		var s state
		if err := rows.Scan(&id, &s.granted, &s.held); err != nil {
			return nil, err
		}
		out[id] = s
	}
	return out, rows.Err()
}

// outcome is what one pass decided about a user.
type outcome struct {
	userID  string
	granted bool
	reason  string
	lastErr string
}

// save upserts the outcomes, one per user, in one statement. evaluated_at は「最後に
// 評価した時刻」なので、中身が変わらない行も書く。失敗はログに留める — 記録が書けなくても
// 判定そのものは進めたい。
func (r *reconciler) save(ctx context.Context, outcomes ...outcome) {
	if len(outcomes) == 0 {
		return
	}
	var (
		ids, reasons, lastErrs []string
		granted                []bool
	)
	for _, o := range outcomes {
		ids = append(ids, o.userID)
		granted = append(granted, o.granted)
		reasons = append(reasons, o.reason)
		lastErrs = append(lastErrs, truncate(o.lastErr, 500))
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO subjects (user_id, granted, reason, last_error, evaluated_at)
		SELECT *, now() FROM unnest($1::text[], $2::boolean[], $3::text[], $4::text[])
		ON CONFLICT (user_id) DO UPDATE
		SET granted = EXCLUDED.granted,
		    reason = EXCLUDED.reason,
		    last_error = EXCLUDED.last_error,
		    evaluated_at = EXCLUDED.evaluated_at
	`, ids, granted, reasons, lastErrs)
	if err != nil {
		r.ctx.Logger().Warn("判定結果を保存できませんでした", "users", len(ids), "err", err)
	}
}

func (r *reconciler) record(ctx context.Context, started time.Time, scanned, granted, failed int, runErr error) {
	msg := ""
	if runErr != nil {
		msg = truncate(runErr.Error(), 500)
	}
	if _, err := r.db.ExecContext(ctx, `
		INSERT INTO runs (started_at, finished_at, scanned, granted, failed, error)
		VALUES ($1, now(), $2, $3, $4, $5)
	`, started, scanned, granted, failed, msg); err != nil {
		r.ctx.Logger().Warn("実行記録を保存できませんでした", "err", err)
	}
	r.ctx.Logger().Info("reconcile を実行しました",
		"scanned", scanned, "granted", granted, "failed", failed,
		"elapsed", time.Since(started).String())
}

// truncate bounds a stored message. **エラー本文をそのまま入れない** — API の
// 応答が丸ごと入ると行が肥大化する。
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.TrimSpace(s[:n]) + "…"
}

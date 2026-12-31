// Package invite implements the user-scope /api/invite/* endpoints used by
// users who hold the canInvite role policy to issue / list / delete / inspect
// invite codes. Admin-scope invite endpoints live under
// internal/api/admin/invite.go and have separate semantics.
package invite

import (
	cryptorand "crypto/rand"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/api/jsnum"
	"github.com/elythia-network/elythia/internal/api/pagination"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/safemath"
	"github.com/elythia-network/elythia/internal/server/middleware"
	"github.com/labstack/echo/v5"

	"github.com/elythia-network/elythia/internal/core/role"
)

// ModeratorChecker reports whether a user holds a moderator (or administrator)
// role. Delete uses it to reproduce upstream's moderator bypass (#2812).
//
// 未配線なら「モデレーターではない」に倒れる。**緩む側ではなく厳しい側**。
// NewHandler の必須の引数なので、組み立てで渡し忘れるとコンパイルが通らない
// (#3817。以前は router のソースを読むテストで固定していた)。
type ModeratorChecker interface {
	IsModerator(userID string) bool
}

// Handler exposes /api/invite/* handler methods.
type Handler struct {
	repo               repository.RegistrationTicketRepository
	idGen              id.Generator
	rolePolicyProvider role.PolicyProvider
	userRepo           repository.UserRepository
	moderatorChecker   ModeratorChecker
	// entityPacker は利用者を包むときの依存 (role 由来の値、メディアのプロキシ等) を
	// 持つ (#3794)。組み立てで渡す。
	entityPacker *entity.Packer
}

// NewHandler returns a Handler wired with the given repository + id generator.
// entityPacker is the Packer this Handler packs entities with (#3794).
// rolePolicyProvider is the policy provider used by Create / Limit; nil keeps
// the gate disabled. moderatorChecker is the moderator lookup used by Delete
// (#2812); nil only disables the moderator bypass.
func NewHandler(repo repository.RegistrationTicketRepository, idGen id.Generator, entityPacker *entity.Packer, rolePolicyProvider role.PolicyProvider, moderatorChecker ModeratorChecker) *Handler {
	return &Handler{repo: repo, idGen: idGen, entityPacker: entityPacker, rolePolicyProvider: rolePolicyProvider, moderatorChecker: moderatorChecker}
}

// SetUserRepo wires the user repository used by List to pack the createdBy /
// usedBy UserLite relations (#1776)。未配線なら usedBy は null のまま
// (createdBy は middleware user から常に解決できる)。
func (h *Handler) SetUserRepo(r repository.UserRepository) {
	h.userRepo = r
}

// Create implements POST /api/invite/create. Upstream Misskey TS
// `invite/create.ts` semantics: enforce inviteLimit / inviteLimitCycle as a
// rolling time-window count, set expiresAt from inviteExpirationTime (0 / unset
// = null = 無期限), then persist the ticket.
func (h *Handler) Create(c *echo.Context) error {
	user := middleware.GetUser(c)
	now := time.Now()

	policies := h.policies(user.ID)
	// upstream は `if (policies.inviteLimit)` (0 は falsy で上限なし) の中で
	// `count >= inviteLimit` を見るので、負の値は「作れない」になる。
	if invLimit, ok := role.PolicyNumber(policies["inviteLimit"]); ok && invLimit != 0 {
		// **`time.Duration(f) * time.Minute` と書かない。** Duration への変換で
		// 小数が切り捨てられてから掛かるので 0.5 分が 0 になる (#2613)。
		cycle := time.Duration(0)
		if v, ok2 := role.PolicyMinutes(policies["inviteLimitCycle"]); ok2 {
			cycle = v
		}
		cutoff := now.Add(time.Duration(safemath.NegateInt64(int64(cycle))))
		sinceID := h.idGen.Generate(cutoff)
		count, err := h.repo.CountByCreatorSince(user.ID, sinceID)
		if err != nil {
			return apierr.JSONInternalError(c)
		}
		if float64(count) >= invLimit {
			return apierr.JSONExceededLimitOfCreateInviteCode(c)
		}
	}

	// inviteExpirationTime (= 分単位) が truthy なら expiresAt を計算する。
	// 0 / 未設定なら null (= 無期限) を維持し、upstream の falsy skip と一致する。
	var expiresAt *time.Time
	if d, ok := role.PolicyMinutes(policies["inviteExpirationTime"]); ok && d > 0 {
		exp := now.Add(d)
		expiresAt = &exp
	}

	ticket := &model.RegistrationTicket{
		ID:          h.idGen.Generate(now),
		Code:        generateInviteCode(),
		CreatedByID: &user.ID,
		ExpiresAt:   expiresAt,
	}
	if err := h.repo.Create(ticket); err != nil {
		return apierr.JSONInternalError(c)
	}

	resp := map[string]any{
		"id":   ticket.ID,
		"code": ticket.Code,
		// upstream InviteCodeEntityService.ts:50 は expiresAt ? toISOString() : null (#1948-10)。
		"expiresAt": entity.ISOMillisPtr(ticket.ExpiresAt),
		"createdBy": h.entityPacker.PackUserLite(user),
		"usedBy":    nil,
		"usedAt":    nil,
		"used":      false,
	}
	if t, err := h.idGen.ParseTime(ticket.ID); err == nil {
		resp["createdAt"] = t.UTC().Format("2006-01-02T15:04:05.000Z")
	}
	return c.JSON(http.StatusOK, resp)
}

// List implements POST /api/invite/list.
func (h *Handler) List(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req struct {
		// limit / sinceDate / untilDate は、本家(ajv の integer)と同じく値が
		// 整数の小数(10.0)を受ける (#3762)。
		Limit     *jsnum.Int `json:"limit"`
		SinceID   string     `json:"sinceId"`
		UntilID   string     `json:"untilId"`
		SinceDate *jsnum.Int `json:"sinceDate"`
		UntilDate *jsnum.Int `json:"untilDate"`
	}
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	// sinceDate / untilDate を ID のカーソルに正規化 (#1173)。
	sinceID, untilID, cursorOK := id.NormalizeCursorIDFirst(h.idGen, req.SinceID, req.UntilID, req.SinceDate.Int64Ptr(), req.UntilDate.Int64Ptr())
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}

	limit, limitOK := pagination.ResolveLimit(req.Limit.IntPtr(), 30, 100)
	if !limitOK {
		return apierr.JSONInvalidParam(c)
	}
	tickets, err := h.repo.ListByCreator(user.ID, sinceID, untilID, limit)
	if err != nil {
		// **DB の障害を空の一覧にしない** (#4666)。
		slog.Error("invite/list: list failed", "userId", user.ID, "err", err)
		return apierr.JSONInternalError(c)
	}
	// upstream invite/list は createdBy / usedBy を UserLite で埋める
	// (InviteCodeEntityService.pack)。list は createdById=me で絞っているので
	// createdBy は常に呼び出し元自身。usedBy は `usedById` を持つ ticket の利用者を batch 解決する
	// (#1776)。frontend MkInviteCode.vue が createdBy/usedBy の avatar/username を
	// 描画するため、ここを null 固定にすると招待管理画面の詳細表示が空になる。
	createdByLite := h.entityPacker.PackUserLite(user)
	usedByMap := map[string]entity.UserLite{}
	if h.userRepo != nil {
		seen := make(map[string]struct{}, len(tickets))
		ids := make([]string, 0, len(tickets))
		for _, t := range tickets {
			if t.UsedByID == nil {
				continue
			}
			if _, ok := seen[*t.UsedByID]; ok {
				continue
			}
			seen[*t.UsedByID] = struct{}{}
			ids = append(ids, *t.UsedByID)
		}
		if len(ids) > 0 {
			users, err := h.userRepo.FindManyByIDs(ids)
			if err != nil {
				// 使用済みの招待を、使った人の居ない招待にしない (#4666)。
				slog.Error("invite/list: load users failed", "userId", user.ID, "err", err)
				return apierr.JSONInternalError(c)
			}
			for _, u := range users {
				usedByMap[u.ID] = h.entityPacker.PackUserLite(u)
			}
		}
	}

	out := make([]map[string]any, 0, len(tickets))
	for _, t := range tickets {
		var usedBy any
		if t.UsedByID != nil {
			if lite, ok := usedByMap[*t.UsedByID]; ok {
				usedBy = lite
			}
		}
		entry := map[string]any{
			"id":   t.ID,
			"code": t.Code,
			// upstream InviteCodeEntityService.ts:50,54 は expiresAt/usedAt ? toISOString() : null (#1948-10)。
			"expiresAt": entity.ISOMillisPtr(t.ExpiresAt),
			"createdBy": createdByLite,
			"usedBy":    usedBy,
			"usedAt":    entity.ISOMillisPtr(t.UsedAt),
			// **`usedById` ではなく `usedAt` で見る (#2812)。** upstream は
			// `used: !!target.usedAt` (InviteCodeEntityService.ts:55)、mk-go の
			// `admin/invite/list` も `UsedAt != nil` で、ここだけが違っていた。
			//
			// 差が出るのは**確認メール待ちの ticket** — `MarkPending` は `usedAt`
			// だけ立てて `usedById` は nil のまま残す。`used: false` と答えると、
			// 画面は削除ボタンを出すのに `invite/delete` は使用済みとして 400 を
			// 返す (#2812 で使用済みの保護を入れたので、この食い違いが利用者から
			// 見えるようになる)。
			"used": t.UsedAt != nil,
		}
		if ts, err := h.idGen.ParseTime(t.ID); err == nil {
			entry["createdAt"] = ts.UTC().Format("2006-01-02T15:04:05.000Z")
		}
		out = append(out, entry)
	}
	return c.JSON(http.StatusOK, out)
}

// Delete implements POST /api/invite/delete.
//
// 消せるのは**自分が作った未使用の招待**だけ。モデレーターはどちらの判定も
// bypass する (#2812)。upstream `invite/delete.ts` の
// `createdById !== me.id && !isModerator` / `usedAt && !isModerator` と同じ。
func (h *Handler) Delete(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req struct {
		InviteID string `json:"inviteId"`
	}
	if err := c.Bind(&req); err != nil || req.InviteID == "" {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "inviteId is required.", apierr.UUIDInvalidParam))
	}
	ticket, err := h.repo.FindByID(req.InviteID)
	if err != nil {
		// **DB 障害を「削除成功」に化けさせない (#2812)。** 取り消し系で 204 を
		// 返すと、モデレーターは消えたと思って戻り、ticket は生きている。
		// 種別を見ずに潰さないのは #2799 と同じ理由。
		if !repository.IsNotFound(err) {
			return apierr.JSONInternalError(c)
		}
		// 既に削除済 / 存在しない場合は 204 を返す (= idempotent)。**upstream は
		// NO_SUCH_INVITE_CODE を投げるので、ここは意図的な乖離** (#2812 で記述を
		// 是正。それ以前のコメントは「upstream と同様に」と誤って書いていた)。
		return c.NoContent(http.StatusNoContent)
	}
	// モデレーターは所有者でなくても消せる (#2812)。upstream の
	// `ticket.createdById !== me.id && !isModerator` と同じ形。**mk-go はこの
	// bypass を持っておらず、管理画面の招待一覧から他人の招待を消せなかった。**
	// #2805 で承認由来の ticket が `createdById` NULL になったので、消せない行の
	// 割合が増えていた。
	isModerator := h.moderatorChecker != nil && h.moderatorChecker.IsModerator(user.ID)
	if !isModerator {
		if ticket.CreatedByID == nil || *ticket.CreatedByID != user.ID {
			// invite/delete は汎用 ACCESS_DENIED ではなく endpoint 固有 id を使う
			return c.JSON(http.StatusBadRequest, apierr.Error("ACCESS_DENIED", "Access denied.", "5eb8d909-2540-4970-90b8-dd6f86088121"))
		}
		// 使用済みの招待は所有者でも消せない (upstream の `ticket.usedAt &&
		// !isModerator`)。**消せると、誰の招待から入ったアカウントなのかを
		// 招待した本人が消せてしまう。** 順序も upstream に合わせる — 所有者
		// 判定を先にしないと、第三者に「その招待は使用済み」と教えることになる。
		if ticket.UsedAt != nil {
			return c.JSON(http.StatusBadRequest, apierr.Error("CAN_NOT_DELETE_INVITE_CODE", "You can't delete this invite code.", "ff17af39-000c-4d4e-abdf-848fa30fc1ce"))
		}
	}
	if err := h.repo.Delete(req.InviteID); err != nil {
		return apierr.JSONInternalError(c)
	}
	return c.NoContent(http.StatusNoContent)
}

// Limit implements POST /api/invite/limit. Returns the remaining slots within
// the current inviteLimitCycle window. Upstream `invite/limit.ts` returns
// `remaining: null` when policies.inviteLimit is falsy (= 無制限), otherwise
// `max(0, inviteLimit - count)`.
func (h *Handler) Limit(c *echo.Context) error {
	user := middleware.GetUser(c)
	policies := h.policies(user.ID)
	invLimit, hasLimit := role.PolicyNumber(policies["inviteLimit"])
	// 負の値は falsy ではないので数えて 0 を返す (upstream と同じ。invite/create も
	// 負の値では作れない)。null を返すと、画面には無制限と出るのに作れない。
	if !hasLimit || invLimit == 0 {
		return c.JSON(http.StatusOK, map[string]any{"remaining": nil})
	}
	cycle := time.Duration(0)
	if v, ok := role.PolicyMinutes(policies["inviteLimitCycle"]); ok {
		cycle = v
	}
	now := time.Now()
	cutoff := now.Add(time.Duration(safemath.NegateInt64(int64(cycle))))
	sinceID := h.idGen.Generate(cutoff)
	count, err := h.repo.CountByCreatorSince(user.ID, sinceID)
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	limit := safemath.Float64ToInt64(invLimit)
	remaining := safemath.AddInt64(limit, safemath.NegateInt64(count))
	if remaining < 0 {
		remaining = 0
	}
	return c.JSON(http.StatusOK, map[string]any{"remaining": remaining})
}

// policies returns the merged role policy map for userID, or an empty map
// when no provider is wired so callers can safely type-assert keys.
func (h *Handler) policies(userID string) map[string]any {
	if h.rolePolicyProvider == nil {
		return map[string]any{}
	}
	if p := h.rolePolicyProvider.GetUserPolicies(userID); p != nil {
		return p
	}
	return map[string]any{}
}

// generateInviteCode creates an 8-character random invite code over
// `[a-z0-9]`. mk-go 既存実装 (旧 router.go 内 helper) と同 charset / 長さで、
// 移植後も既発行コードの長さ / 文字種分布を維持する。upstream Misskey TS
// は別 charset (`23456789ABCDEFGHJKLMNPQRSTUVWXYZ` + timestamp suffix) を
// 使うので drop-in 互換の観点では別 issue で揃える余地あり。
func generateInviteCode() string {
	const chars = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 8)
	if _, err := io.ReadFull(cryptorand.Reader, b); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	for i := range b {
		b[i] = chars[b[i]%byte(len(chars))]
	}
	return string(b)
}

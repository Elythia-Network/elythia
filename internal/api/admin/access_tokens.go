package admin

import (
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/labstack/echo/v5"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/api/jsnum"
	"github.com/elythia-network/elythia/internal/api/pagination"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// AccessTokenReader reads access tokens for the admin inventory
// (repository.AccessTokenRepository, #3065).
type AccessTokenReader interface {
	SummarizeByApp(limit int) ([]repository.AccessTokenAppGroup, int64, int64, error)
	ListAdminScoped(limit int, untilID string) ([]*model.AccessToken, error)
}

// SetAccessTokenReader wires the reader of admin/access-tokens/*.
func (h *Handler) SetAccessTokenReader(r AccessTokenReader) {
	h.accessTokenReader = r
}

// accessTokenAppsLimit is how many groups admin/access-tokens/apps returns.
// MiAuth のトークンは名前ごとにまとめるので、名前の数だけ行ができうる。多い順に
// 上限までを返し、全体の数は別に返す。
const accessTokenAppsLimit = 200

const (
	adminScopedTokensDefaultLimit = 30
	adminScopedTokensMaxLimit     = 100
)

type accessTokenAppGroupEntity struct {
	AppID      *string `json:"appId"`
	Name       *string `json:"name"`
	Tokens     int64   `json:"tokens"`
	Users      int64   `json:"users"`
	LastUsedAt any     `json:"lastUsedAt"`
}

type accessTokenAppsResponse struct {
	// TotalGroups is the number of all groups; Groups holds at most
	// accessTokenAppsLimit of them.
	TotalGroups int64                       `json:"totalGroups"`
	TotalTokens int64                       `json:"totalTokens"`
	Groups      []accessTokenAppGroupEntity `json:"groups"`
}

// AccessTokenApps handles POST /api/admin/access-tokens/apps.
//
// **Elythia 独自 endpoint** (#3065)。アクセストークンをアプリごとに数える。appId を
// 持つのは旧来の認証セッション (auth/accept) で発行したものだけで、MiAuth と OAuth の
// トークンは appId を持たないので、それらはトークンの名前ごとにまとめる。
func (h *Handler) AccessTokenApps(c *echo.Context) error {
	if h.accessTokenReader == nil {
		// **空の結果を返さない。** 「トークンが無い」という誤った事実になる (#2792)。
		slog.Error("admin/access-tokens/apps: dependencies are not wired")
		return apierr.JSONInternalError(c)
	}
	var req struct{}
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	groups, totalGroups, totalTokens, err := h.accessTokenReader.SummarizeByApp(accessTokenAppsLimit)
	if err != nil {
		slog.Error("admin/access-tokens/apps: summarize", "err", err)
		return apierr.JSONInternalError(c)
	}
	out := accessTokenAppsResponse{TotalGroups: totalGroups, TotalTokens: totalTokens, Groups: make([]accessTokenAppGroupEntity, 0, len(groups))}
	for _, g := range groups {
		out.Groups = append(out.Groups, accessTokenAppGroupEntity{
			AppID: g.AppID, Name: g.Name, Tokens: g.Tokens, Users: g.Users,
			LastUsedAt: entity.ISOMillisPtr(g.LastUsedAt),
		})
	}
	return c.JSON(http.StatusOK, out)
}

type adminScopedTokenEntity struct {
	ID     string           `json:"id"`
	UserID string           `json:"userId"`
	User   *entity.UserLite `json:"user"`
	AppID  *string          `json:"appId"`
	// Name is the token name, or the app's name when the token has none.
	Name       *string  `json:"name"`
	Permission []string `json:"permission"`
	// AdminPermission is the part of Permission that is read:admin:* or
	// write:admin:*.
	AdminPermission []string `json:"adminPermission"`
	CreatedAt       any      `json:"createdAt"`
	LastUsedAt      any      `json:"lastUsedAt"`
}

// AccessTokensAdminScoped handles POST /api/admin/access-tokens/admin-scoped.
//
// **Elythia 独自 endpoint** (#3065)。管理の権限 (read:admin:* / write:admin:*) を持つ
// アクセストークンを、新しい順に返す。**トークンの値と hash は返さない。**
// 権限はトークンの行のもの (認証で効くもの、middleware.resolveUser) を見る。
func (h *Handler) AccessTokensAdminScoped(c *echo.Context) error {
	if h.accessTokenReader == nil || h.userRepo == nil {
		slog.Error("admin/access-tokens/admin-scoped: dependencies are not wired")
		return apierr.JSONInternalError(c)
	}
	var req struct {
		Limit   *jsnum.Int `json:"limit"`
		UntilID string     `json:"untilId"`
	}
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	limit, ok := pagination.ResolveLimit(req.Limit.IntPtr(), adminScopedTokensDefaultLimit, adminScopedTokensMaxLimit)
	if !ok {
		return apierr.JSONInvalidParam(c)
	}
	// 列に入らないカーソルは 400 (#3025)。
	_, untilID, cursorOK := id.NormalizeCursor(nil, "", req.UntilID, nil, nil)
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}
	tokens, err := h.accessTokenReader.ListAdminScoped(limit, untilID)
	if err != nil {
		slog.Error("admin/access-tokens/admin-scoped: list", "err", err)
		return apierr.JSONInternalError(c)
	}
	out, err := h.packAdminScopedTokens(tokens)
	if err != nil {
		slog.Error("admin/access-tokens/admin-scoped: users", "err", err)
		return apierr.JSONInternalError(c)
	}
	return c.JSON(http.StatusOK, out)
}

// packAdminScopedTokens resolves the users in one lookup and keeps the order.
func (h *Handler) packAdminScopedTokens(tokens []*model.AccessToken) ([]adminScopedTokenEntity, error) {
	out := make([]adminScopedTokenEntity, 0, len(tokens))
	if len(tokens) == 0 {
		return out, nil
	}
	ids := make([]string, 0, len(tokens))
	for _, t := range tokens {
		ids = append(ids, t.UserID)
	}
	users, err := h.userRepo.FindManyByIDs(ids)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*model.User, len(users))
	for _, u := range users {
		byID[u.ID] = u
	}
	for _, t := range tokens {
		var user *entity.UserLite
		if u := byID[t.UserID]; u != nil {
			lite := h.entityPacker.PackUserLite(u)
			user = &lite
		}
		name := t.Name
		if name == nil && t.App != nil {
			appName := t.App.Name
			name = &appName
		}
		// 一覧は管理の権限を持つものだけなので、権限が空 (null) の行は来ない。
		permission := []string(t.Permission)
		var createdAt any
		if ct, err := h.idGen.ParseTime(t.ID); err == nil {
			createdAt = entity.ISOMillis(ct)
		}
		out = append(out, adminScopedTokenEntity{
			ID: t.ID, UserID: t.UserID, User: user, AppID: t.AppID, Name: name,
			Permission:      permission,
			AdminPermission: adminPermissions(permission),
			CreatedAt:       createdAt,
			LastUsedAt:      entity.ISOMillisPtr(t.LastUsedAt),
		})
	}
	return out, nil
}

func adminPermissions(permission []string) []string {
	out := []string{}
	for _, p := range permission {
		if strings.HasPrefix(p, "read:admin:") || strings.HasPrefix(p, "write:admin:") {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

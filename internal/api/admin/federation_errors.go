package admin

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/labstack/echo/v5"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/api/jsnum"
	"github.com/elythia-network/elythia/internal/api/pagination"
	"github.com/elythia-network/elythia/internal/core/federrlog"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/misc/jsdate"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// FederationErrorReader reads the recorded federation failures
// (repository.FederationErrorRepository, #4419).
type FederationErrorReader interface {
	List(f repository.FederationErrorFilter) ([]model.FederationError, error)
	Summarize(f repository.FederationErrorFilter, since time.Time) (repository.FederationErrorSummary, error)
	KeyIDsOfUser(userID string) ([]string, error)
}

// SetFederationErrorReader wires the reader of admin/federation/errors.
func (h *Handler) SetFederationErrorReader(r FederationErrorReader) {
	h.federationErrorReader = r
}

const (
	federationErrorsDefaultLimit = 30
	federationErrorsMaxLimit     = 100
)

type federationErrorItem struct {
	ID string `json:"id"`
	// CreatedAt is when the failure was first seen in its one-minute window.
	CreatedAt   jsdate.Time `json:"createdAt"`
	LastSeenAt  jsdate.Time `json:"lastSeenAt"`
	Count       int64       `json:"count"`
	Direction   string      `json:"direction"`
	Host        string      `json:"host"`
	ActorURI    *string     `json:"actorUri"`
	LocalUserID *string     `json:"localUserId"`
	// ActivityType and ActivityID are those of the last failure in the window.
	ActivityType *string `json:"activityType"`
	ActivityID   *string `json:"activityId"`
	Reason       string  `json:"reason"`
	HTTPStatus   *int    `json:"httpStatus"`
	Message      string  `json:"message"`
	// Verified is whether host and actorUri were verified. When false they
	// are what an unverified request claimed (anyone can forge them), not a
	// failure of that server.
	Verified bool `json:"verified"`
}

type federationErrorsResponse struct {
	// RetentionDays is how long a record is kept, so the page can say that
	// older failures are not listed.
	RetentionDays int                   `json:"retentionDays"`
	Items         []federationErrorItem `json:"items"`
}

// FederationErrors handles POST /api/admin/federation/errors.
//
// **Elythia 独自 endpoint** (#4419)。連合の失敗 (受信・送信・公開鍵の取得) の記録を、
// 新しい順に返す。`host`、`actor` (`@user@host` か actor の URI)、`userId` (こちらの
// 利用者)、`direction`、`reason` で絞り込み、`sinceId` / `untilId` でページを送る。
//
// 署名を確かめる前の受信の失敗の `host` / `actorUri` は、keyId から読んだ相手の
// 申告で、確かめた値ではない。
func (h *Handler) FederationErrors(c *echo.Context) error {
	if h.federationErrorReader == nil || h.userRepo == nil {
		// **空の一覧を返さない。** 「失敗は無い」という誤った事実になる (#2792)。
		slog.Error("admin/federation/errors: dependencies are not wired")
		return apierr.JSONInternalError(c)
	}
	var req struct {
		Host      string     `json:"host"`
		Actor     string     `json:"actor"`
		UserID    string     `json:"userId"`
		Direction string     `json:"direction"`
		Reason    string     `json:"reason"`
		SinceID   string     `json:"sinceId"`
		UntilID   string     `json:"untilId"`
		Limit     *jsnum.Int `json:"limit"`
	}
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	limit, ok := pagination.ResolveLimit(req.Limit.IntPtr(), federationErrorsDefaultLimit, federationErrorsMaxLimit)
	if !ok {
		return apierr.JSONInvalidParam(c)
	}
	// 列に入らないカーソルは 400 (#3025)。
	sinceID, untilID, cursorOK := id.NormalizeCursor(nil, req.SinceID, req.UntilID, nil, nil)
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}
	f, errResp := h.federationErrorFilter(c, "admin/federation/errors", req.Host, req.Actor, req.UserID, req.Direction, req.Reason)
	if errResp != nil {
		return errResp()
	}
	f.SinceID = sinceID
	f.UntilID = untilID
	f.Limit = limit

	rows, err := h.federationErrorReader.List(f)
	if err != nil {
		slog.Error("admin/federation/errors: list failed", "error", err)
		return apierr.JSONInternalError(c)
	}
	out := federationErrorsResponse{
		RetentionDays: retentionDays(federrlog.Retention),
		Items:         make([]federationErrorItem, 0, len(rows)),
	}
	for _, r := range rows {
		out.Items = append(out.Items, federationErrorItem{
			ID:           r.ID,
			CreatedAt:    jsdate.NewTime(r.CreatedAt),
			LastSeenAt:   jsdate.NewTime(r.LastSeenAt),
			Count:        r.Count,
			Direction:    r.Direction,
			Host:         r.Host,
			ActorURI:     r.ActorURI,
			LocalUserID:  r.LocalUserID,
			ActivityType: r.ActivityType,
			ActivityID:   r.ActivityID,
			Reason:       r.Reason,
			HTTPStatus:   r.HTTPStatus,
			Message:      r.Message,
			Verified:     r.Verified,
		})
	}
	return c.JSON(http.StatusOK, out)
}

// federationErrorFilter reads the filters shared by admin/federation/errors
// and admin/federation/errors/summary. When the request is invalid it
// returns a function that writes the error response.
func (h *Handler) federationErrorFilter(c *echo.Context, endpoint, host, actor, userID, direction, reason string) (repository.FederationErrorFilter, func() error) {
	// 向きと理由は宣言 (elythia_paramdefs.json) の enum が先に弾く。宣言を通らない経路
	// (テストなど) のための守り。
	if direction != "" && !slices.Contains(federrlog.Directions(), direction) {
		return repository.FederationErrorFilter{}, func() error { return apierr.JSONInvalidParam(c) }
	}
	if reason != "" && !slices.Contains(federrlog.Reasons(), reason) {
		return repository.FederationErrorFilter{}, func() error { return apierr.JSONInvalidParam(c) }
	}
	f := repository.FederationErrorFilter{
		Direction:   direction,
		Reason:      reason,
		LocalUserID: userID,
	}
	if strings.TrimSpace(host) != "" {
		nh := normalizeRequestHost(host)
		if nh == "" {
			// 宣言は通る値なので、INVALID_PARAM にしない (param-shadow.md)。
			return f, func() error {
				return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_HOST", "The host is not a host name.", "c8713a92-3079-4ea1-8b4e-d04b688bd720"))
			}
		}
		f.Host = nh
	}
	if actor := strings.TrimSpace(actor); actor != "" {
		uris, err := h.resolveFederationErrorActor(actor)
		switch {
		case errors.Is(err, errInvalidActor):
			return f, func() error {
				return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_ACTOR", "The actor is neither @user@host nor an actor URI.", "b11aac3d-e15e-4868-8494-7df370428a80"))
			}
		case errors.Is(err, repository.ErrNotFound):
			// acct から URI を引けない相手は、記録があっても絞れない (署名を確かめる前の
			// 失敗は、利用者の行が無いまま keyId の URI で残る)。空の一覧を返すと
			// 「失敗は無い」と取り違えるので、引けないことを返す。actor の URI で引けば
			// 絞れる。
			return f, func() error {
				return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_ACTOR", "No known remote user has this acct. Pass the actor URI or the keyId instead.", "d2aa07ff-919c-436f-9693-58bd605deade"))
			}
		case err != nil:
			slog.Error(endpoint+": actor lookup failed", "error", err)
			return f, func() error { return apierr.JSONInternalError(c) }
		}
		f.ActorURIs = uris
	}
	return f, nil
}

type federationErrorsSummaryResponse struct {
	// RetentionDays is the period counted: the failures first seen within it.
	RetentionDays int `json:"retentionDays"`
	// Rows is how many records (one per remote, reason and minute) match.
	Rows int64 `json:"rows"`
	// Failures is the sum of their counts.
	Failures int64 `json:"failures"`
}

// FederationErrorsSummary handles POST /api/admin/federation/errors/summary.
//
// **Elythia 独自 endpoint** (#4421)。admin/federation/errors と同じ絞り込みで、保持期間
// (7 日) の記録の行の数と、失敗の回数の合計を返す。利用者の管理画面とサーバーの情報の
// 画面が、その相手との失敗があるときだけ入り口を出すために使う。一覧を引いて数えると、
// 1 回で引ける 100 行を超えた分を数えられない。
func (h *Handler) FederationErrorsSummary(c *echo.Context) error {
	if h.federationErrorReader == nil || h.userRepo == nil {
		// **0 件を返さない。** 「失敗は無い」という誤った事実になる (#2792)。
		slog.Error("admin/federation/errors/summary: dependencies are not wired")
		return apierr.JSONInternalError(c)
	}
	var req struct {
		Host      string `json:"host"`
		Actor     string `json:"actor"`
		UserID    string `json:"userId"`
		Direction string `json:"direction"`
		Reason    string `json:"reason"`
	}
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	f, errResp := h.federationErrorFilter(c, "admin/federation/errors/summary", req.Host, req.Actor, req.UserID, req.Direction, req.Reason)
	if errResp != nil {
		return errResp()
	}
	// 毎日の掃除までは 7 日より古い行も残っているので、数える範囲は時刻で切る。
	sum, err := h.federationErrorReader.Summarize(f, h.now().Add(-federrlog.Retention))
	if err != nil {
		slog.Error("admin/federation/errors/summary: summarize failed", "error", err)
		return apierr.JSONInternalError(c)
	}
	return c.JSON(http.StatusOK, federationErrorsSummaryResponse{
		RetentionDays: retentionDays(federrlog.Retention),
		Rows:          sum.Rows,
		Failures:      sum.Failures,
	})
}

var errInvalidActor = errors.New("invalid actor")

// resolveFederationErrorActor turns the actor filter into the actor URIs to
// match. An absolute http(s) URL is matched as is; `@user@host` (or
// `user@host`) is looked up among the known remote users. When the actor is a
// known remote user, the keyIds of its known public keys without their
// fragment are matched too.
//
// 署名を確かめる前の受信の失敗は、keyId から fragment を外した URL を actor として
// 残す。fragment の無い keyId (`https://host/users/name/main-key` など) では利用者の
// URI と違う値になるので、利用者の鍵の keyId からも引く。完全一致の IN にするので
// (actorUri, id) の索引が効く。前方一致 (uri + "/") にしないのは、索引が効かない
// うえに、同じ前方の別の文書 (別の actor のこともある) まで拾うため。
func (h *Handler) resolveFederationErrorActor(actor string) ([]string, error) {
	var u *model.User
	if strings.Contains(actor, "://") {
		pu, err := url.Parse(actor)
		if err != nil || (pu.Scheme != "https" && pu.Scheme != "http") || pu.Host == "" {
			return nil, errInvalidActor
		}
		// まず渡された値のまま引く (URI に # を含む相手もいる)。見つからなければ、keyId を
		// 渡されたものとして # の前で切って引き直す。切るのは文字列のままで、URL として
		// 組み直さない (組み直すと、ASCII でない文字のエスケープなどで保存値と違う値になる)。
		found, err := h.userRepo.FindByURI(actor)
		if repository.IsNotFound(err) {
			if base, _, cut := strings.Cut(actor, "#"); cut {
				actor = base
				found, err = h.userRepo.FindByURI(actor)
			}
		}
		switch {
		case err == nil:
			u = found
		case repository.IsNotFound(err):
			// 知らない URI でも、その URI の記録はある (署名を確かめる前の失敗)。記録は
			// keyId を URL として読んで fragment を外した値なので、その形でも引く。
			uris := []string{actor}
			if alt := activitypub.ResolveKeyURL(actor); alt != actor {
				uris = append(uris, alt)
			}
			return uris, nil
		default:
			return nil, err
		}
	} else {
		username, host, ok := strings.Cut(strings.TrimPrefix(actor, "@"), "@")
		if !ok || username == "" || host == "" {
			return nil, errInvalidActor
		}
		host = normalizeRequestHost(host)
		if host == "" {
			return nil, errInvalidActor
		}
		found, err := h.userRepo.FindByUsernameLower(username, &host)
		if err != nil {
			if repository.IsNotFound(err) {
				return nil, repository.ErrNotFound
			}
			return nil, err
		}
		if found.URI == nil || *found.URI == "" {
			// ローカルの利用者は actor の URI を持たない。
			return nil, repository.ErrNotFound
		}
		u = found
	}
	uris := []string{actor}
	if u.URI != nil && *u.URI != "" {
		uris = []string{*u.URI}
	}
	keyIDs, err := h.federationErrorReader.KeyIDsOfUser(u.ID)
	if err != nil {
		return nil, err
	}
	for _, k := range keyIDs {
		if base := activitypub.ResolveKeyURL(k); base != "" && !slices.Contains(uris, base) {
			uris = append(uris, base)
		}
	}
	return uris, nil
}

var _ FederationErrorReader = (repository.FederationErrorRepository)(nil)

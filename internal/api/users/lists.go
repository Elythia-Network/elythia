package users

import (
	"errors"
	"log/slog"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/api/jsnum"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/colfit"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/server/middleware"
	"github.com/labstack/echo/v5"
	"gorm.io/gorm"

	"github.com/elythia-network/elythia/internal/core/role"
)

// UserListFavoriteRepository is the interface for user list favorite operations.
type UserListFavoriteRepository interface {
	Create(fav *model.UserListFavorite) error
	Delete(userID, listID string) error
	ListByUser(userID string) ([]*model.UserListFavorite, error)
	Exists(userID, listID string) (bool, error)
}

// SetUserListFavoriteRepo attaches a UserListFavoriteRepository.
func (h *Handler) SetUserListFavoriteRepo(r UserListFavoriteRepository) {
	h.userListFavoriteRepo = r
}

// SetUserListRepo attaches a UserListRepository for list update endpoints.
func (h *Handler) SetUserListRepo(r repository.UserListRepository) {
	h.userListRepo = r
}

// ListsCreateFromPublic handles POST /api/users/lists/create-from-public.
//
// 公開済みの UserList (listId) から名前を引き継いだ新しい list (name) を作り、
// 元 list のメンバーをコピーする。upstream create-from-public.ts に合わせて
// userListLimit gate (TOO_MANY_USERLISTS)、各メンバーで getUser (NO_SUCH_USER) /
// blocking (YOU_HAVE_BEEN_BLOCKED) / 既存 (ALREADY_ADDED) / member 上限
// (TOO_MANY_USERS) を検証し、最初の失敗で中断・エラーを返す (#1550)。
func (h *Handler) ListsCreateFromPublic(c *echo.Context) error {
	viewer := middleware.GetUser(c)
	var req struct {
		Name   string `json:"name"`
		ListID string `json:"listId"`
	}
	if err := c.Bind(&req); err != nil || req.Name == "" || req.ListID == "" {
		return apierr.JSONInvalidParam(c)
	}
	// upstream paramDef: name minLength:1 (=空チェック) / maxLength:100。
	if !colfit.Fits(req.Name, 100) {
		return apierr.JSONInvalidParam(c)
	}
	if h.userListRepo == nil {
		return apierr.JSONInternalError(c)
	}
	src, err := h.userListRepo.FindByID(req.ListID)
	if err != nil && !repository.IsNotFound(err) {
		// **DB 障害を not-found に丸めない** (#2792)。
		return apierr.JSONInternalError(c)
	}
	if err != nil || !src.IsPublic {
		return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_LIST", "No such list.", "9292f798-6175-4f7d-93f4-b6742279667d"))
	}
	// userListLimit gate (TOO_MANY_USERLISTS)。
	if h.rolePolicyProvider != nil {
		// 負の値は upstream と同じく「1 件も作れない」になる (`count >= limit` が常に真)。
		if limit, ok := role.PolicyNumber(h.rolePolicyProvider.GetUserPolicies(viewer.ID)["userListLimit"]); ok {
			count, cerr := h.userListRepo.CountByUser(viewer.ID)
			if cerr != nil {
				return apierr.JSONInternalError(c)
			}
			if float64(count) >= limit {
				return c.JSON(http.StatusBadRequest, apierr.Error("TOO_MANY_USERLISTS", "You cannot create user list any more.", "e9c105b2-c595-47de-97fb-7f7c2c33e92f"))
			}
		}
	}
	// 新しいリストを作る前に読む。作ってから読めないと、空のリストだけが残る (#4666)。
	members, err := h.userListRepo.ListMembers(req.ListID)
	if err != nil {
		slog.Error("users/lists/create-from-public: load members failed", "listId", req.ListID, "err", err)
		return apierr.JSONInternalError(c)
	}
	now := time.Now()
	newList := &model.UserList{
		ID:       h.idGen.Generate(now),
		UserID:   viewer.ID,
		Name:     req.Name,
		IsPublic: false,
	}
	if err := h.userListRepo.Create(newList); err != nil {
		return apierr.JSONInternalError(c)
	}
	// member 上限 (userEachUserListsLimit)。ポリシーが無いときだけ上限なし。
	// 負の値は upstream (addMember の `count >= limit`) と同じく 1 人も足せない。
	memberLimit, hasMemberLimit := 0.0, false
	if h.rolePolicyProvider != nil {
		memberLimit, hasMemberLimit = role.PolicyNumber(h.rolePolicyProvider.GetUserPolicies(viewer.ID)["userEachUserListsLimit"])
	}
	memberIDs := make([]string, 0, len(members))
	var remoteMembers []string
	for _, m := range members {
		// NO_SUCH_USER: 対象 user が存在しなければ中断 (upstream getterService.getUser)。
		var target *model.User
		if h.userRepo != nil {
			var uerr error
			target, uerr = h.userRepo.FindByID(m.UserID)
			if uerr != nil && !repository.IsNotFound(uerr) {
				// **DB 障害を not-found に丸めない** (#2792)。
				return apierr.JSONInternalError(c)
			}
			if uerr != nil {
				return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_USER", "No such user.", "13c457db-a8cb-4d88-b70a-211ceeeabb5f"))
			}
		}
		// YOU_HAVE_BEEN_BLOCKED: 対象が viewer を block していれば中断 (自分自身は除外)。
		if h.blockingRepo != nil && m.UserID != viewer.ID {
			blocked, berr := h.blockingRepo.Exists(m.UserID, viewer.ID)
			if berr != nil {
				// **DB の障害を「ブロックされている」に丸めない** (#4666)。
				slog.Error("users/lists/create-from-public: check blocking failed", "userId", viewer.ID, "err", berr)
				return apierr.JSONInternalError(c)
			}
			if blocked {
				return c.JSON(http.StatusBadRequest, apierr.Error("YOU_HAVE_BEEN_BLOCKED", "You cannot push this user because you have been blocked by this user.", "a2497f2a-2389-439c-8626-5298540530f4"))
			}
		}
		// TOO_MANY_USERS: member 上限に達したら中断 (upstream addMember の TooManyUsersError)。
		if hasMemberLimit && float64(len(memberIDs)) >= memberLimit {
			return c.JSON(http.StatusBadRequest, apierr.Error("TOO_MANY_USERS", "You can not push users any more.", "1845ea77-38d1-426e-8e4e-8b83b24f5bd7"))
		}
		mb := &model.UserListMembership{
			ID:         h.idGen.Generate(time.Now()),
			UserListID: newList.ID,
			UserID:     m.UserID,
			// upstream addMember は userListUserId に list owner を入れる (#1550)。
			UserListUserID: &newList.UserID,
		}
		if aerr := h.userListRepo.AddMember(mb); aerr != nil {
			// 既 member は ALREADY_ADDED (copy 元が unique なら通常起きない、defensive)。
			if errors.Is(aerr, repository.ErrUserListDuplicateMember) {
				return c.JSON(http.StatusBadRequest, apierr.Error("ALREADY_ADDED", "That user has already been added to that list.", "c3ad6fdb-692b-47ee-a455-7bd12c7af615"))
			}
			return apierr.JSONInternalError(c)
		}
		memberIDs = append(memberIDs, m.UserID)
		if target != nil && !target.IsLocal() {
			remoteMembers = append(remoteMembers, m.UserID)
		}
	}
	// remote member は proxy account がフォローして連合投稿を受信できるように
	// する (#1704、upstream addMember の isRemoteUser 分岐)。
	if h.proxyFollow != nil {
		h.proxyFollow.EnqueueProxyFollow(remoteMembers)
	}
	// upstream create-from-public.ts は res:ref'UserList' を userListEntityService.pack
	// で返す (#1550)。
	return c.JSON(http.StatusOK, entity.PackUserList(newList, memberIDs, h.idGen))
}

// ListsFavorite handles POST /api/users/lists/favorite.
func (h *Handler) ListsFavorite(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req struct {
		ListID string `json:"listId"`
	}
	if err := c.Bind(&req); err != nil || req.ListID == "" {
		return apierr.JSONInvalidParam(c)
	}
	if h.userListFavoriteRepo == nil {
		return c.NoContent(http.StatusNoContent)
	}
	// Misskey TS の `users/lists/favorite` は `exists({ id, isPublic: true })`
	// を満たさない list を一律 `NO_SUCH_USER_LIST` で弾く (favorite 固有の
	// エラー: push/pull/delete/show の `NO_SUCH_LIST` とは別 UUID)。所有者
	// 本人であっても private list は favorite 不可。これにより listId を
	// 知っている任意の認証ユーザーが fav row を作って `i/favorites` 経由で
	// 他人の private list の存在を fingerprint することを防ぐ (#1423)。
	// userListRepo が未配線の test 経路ではこの gate を skip する
	// (production は router が必ず wire)。
	if h.userListRepo != nil {
		list, err := h.userListRepo.FindByID(req.ListID)
		if err != nil && !repository.IsNotFound(err) {
			// **DB 障害を not-found に丸めない** (#2792)。
			return apierr.JSONInternalError(c)
		}
		if err != nil || !list.IsPublic {
			return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_USER_LIST", "No such user list.", "7dbaf3cf-7b42-4b8f-b431-b3919e580dbe"))
		}
	}
	// Misskey TS `users/lists/favorite` は既 fav を ALREADY_FAVORITED
	// (HTTP 400) で弾く (旧 mk-go は 204 を返していて shape が乖離)。UUID は
	// favorite.ts の alreadyFavorited と一致 (unfavorite の同 code とは別 UUID)。
	already, err := h.userListFavoriteRepo.Exists(user.ID, req.ListID)
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	if already {
		return c.JSON(http.StatusBadRequest, apierr.Error("ALREADY_FAVORITED", "The list has already been favorited.", "6425bba0-985b-461e-af1b-518070e72081"))
	}
	fav := &model.UserListFavorite{
		ID:         h.idGen.Generate(time.Now()),
		UserID:     user.ID,
		UserListID: req.ListID,
	}
	if err := h.userListFavoriteRepo.Create(fav); err != nil {
		return apierr.JSONInternalError(c)
	}
	return c.NoContent(http.StatusNoContent)
}

// ListsUnfavorite handles POST /api/users/lists/unfavorite.
func (h *Handler) ListsUnfavorite(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req struct {
		ListID string `json:"listId"`
	}
	if err := c.Bind(&req); err != nil || req.ListID == "" {
		return apierr.JSONInvalidParam(c)
	}
	if h.userListFavoriteRepo == nil {
		return c.NoContent(http.StatusNoContent)
	}
	// Misskey TS `users/lists/unfavorite` は favorite と同じく `exists({ id,
	// isPublic: true })` を満たさない list を NO_SUCH_USER_LIST で弾く (UUID は
	// unfavorite.ts 固有で favorite の NO_SUCH_USER_LIST とは別)。userListRepo
	// 未配線の test 経路ではこの gate を skip する (production は router が必ず wire)。
	if h.userListRepo != nil {
		list, err := h.userListRepo.FindByID(req.ListID)
		if err != nil && !repository.IsNotFound(err) {
			// **DB 障害を not-found に丸めない** (#2792)。
			return apierr.JSONInternalError(c)
		}
		if err != nil || !list.IsPublic {
			return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_USER_LIST", "No such user list.", "baedb33e-76b8-4b0c-86a8-9375c0a7b94b"))
		}
	}
	// fav row が無い場合は upstream の notFavorited (code は ALREADY_FAVORITED
	// だが UUID は favorite の alreadyFavorited とは別) を返す。delete は冪等
	// だが TS と shape を揃えるため exists を先に確認する。
	exists, err := h.userListFavoriteRepo.Exists(user.ID, req.ListID)
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	if !exists {
		return c.JSON(http.StatusBadRequest, apierr.Error("ALREADY_FAVORITED", "You have not favorited the list.", "835c4b27-463d-4cfa-969b-a9058678d465"))
	}
	if err := h.userListFavoriteRepo.Delete(user.ID, req.ListID); err != nil {
		return apierr.JSONInternalError(c)
	}
	return c.NoContent(http.StatusNoContent)
}

// ListsUpdate handles POST /api/users/lists/update.
func (h *Handler) ListsUpdate(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req struct {
		ListID   string  `json:"listId"`
		Name     *string `json:"name"`
		IsPublic *bool   `json:"isPublic"`
	}
	if err := c.Bind(&req); err != nil || req.ListID == "" {
		return apierr.JSONInvalidParam(c)
	}
	// upstream update.ts は name を minLength:1/maxLength:100 で validate する。
	// name は optional だが、渡されたら検証する (空文字や 100 超は INVALID_PARAM、#1550)。
	if req.Name != nil {
		if rc := utf8.RuneCountInString(*req.Name); rc < 1 || rc > 100 || !colfit.Storable(*req.Name) {
			return apierr.JSONInvalidParam(c)
		}
	}
	if h.userListRepo == nil {
		return c.NoContent(http.StatusNoContent)
	}
	list, err := h.userListRepo.FindByID(req.ListID)
	if err != nil && !repository.IsNotFound(err) {
		// **DB 障害を not-found に丸めない** (#2792)。
		return apierr.JSONInternalError(c)
	}
	if err != nil {
		return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_LIST", "No such list.", "796666fe-3dff-4d39-becb-8a5932c1d5b7"))
	}
	// 所有権チェック
	if list.UserID != user.ID {
		return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_LIST", "No such list.", "796666fe-3dff-4d39-becb-8a5932c1d5b7"))
	}
	// 書き込む前に読む。変えた後に読めないと、変わったのに失敗を返すことになる (#4666)。
	memberIDs, err := h.listMemberIDs(req.ListID)
	if err != nil {
		slog.Error("users/lists/update: load members failed", "listId", req.ListID, "err", err)
		return apierr.JSONInternalError(c)
	}
	fields := map[string]any{}
	if req.Name != nil {
		fields["name"] = *req.Name
		list.Name = *req.Name
	}
	if req.IsPublic != nil {
		fields["isPublic"] = *req.IsPublic
		list.IsPublic = *req.IsPublic
	}
	if len(fields) > 0 {
		if err := h.userListRepo.UpdateList(req.ListID, fields); err != nil {
			return apierr.JSONInternalError(c)
		}
	}
	// upstream update.ts は res:ref'UserList' を userListEntityService.pack で返す (#1550)。
	return c.JSON(http.StatusOK, entity.PackUserList(list, memberIDs, h.idGen))
}

// listMemberIDs returns the member user IDs of a list for UserList packing.
func (h *Handler) listMemberIDs(listID string) ([]string, error) {
	members, err := h.userListRepo.ListMembers(listID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(members))
	for _, m := range members {
		ids = append(ids, m.UserID)
	}
	return ids, nil
}

// ListsUpdateMembership handles POST /api/users/lists/update-membership.
func (h *Handler) ListsUpdateMembership(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req struct {
		ListID string `json:"listId"`
		UserID string `json:"userId"`
		// upstream update-membership.ts は withReplies を optional param とする。
		// 旧 mk-go は non-pointer bool で「省略時に false へ clobber」していたが、
		// これは partial update で既存 withReplies を意図せず潰す bug だった。*bool に
		// して absent(nil)=維持、明示値=更新と区別する (#1948-15)。なお upstream は
		// withReplies 省略時に TypeORM の空 SET で 500 を投げる挙動だが、mk-go は
		// 既存値維持の方が合理的なのでそちらを採る (#2005 で方針追跡)。
		WithReplies *bool `json:"withReplies"`
	}
	if err := c.Bind(&req); err != nil || req.ListID == "" || req.UserID == "" {
		return apierr.JSONInvalidParam(c)
	}
	if h.userListRepo == nil {
		return c.NoContent(http.StatusNoContent)
	}
	list, err := h.userListRepo.FindByID(req.ListID)
	if err != nil && !repository.IsNotFound(err) {
		// **DB 障害を not-found に丸めない** (#2792)。
		return apierr.JSONInternalError(c)
	}
	if err != nil {
		return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_LIST", "No such list.", "7f44670e-ab16-43b8-b4c1-ccd2ee89cc02"))
	}
	// 所有権チェック
	if list.UserID != user.ID {
		return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_LIST", "No such list.", "7f44670e-ab16-43b8-b4c1-ccd2ee89cc02"))
	}
	if err := h.userListRepo.UpdateMembership(req.ListID, req.UserID, req.WithReplies); err != nil {
		// membership 行が無い (= 対象 user が list member でない) ときは NO_SUCH_USER
		// (404)。upstream は user レコード存在時 (member でないだけ) は 500 を投げ、
		// NO_SUCH_USER は user 自体が無いときのみだが、mk-go は両ケースを 404 NO_SUCH_USER に
		// 寄せた方が合理的なのでそちらを採る (#2005 で方針決定: mk-go の堅牢挙動を維持)。
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_USER", "No such user.", "588e7f72-c744-4a61-b180-d354e912bda2"))
		}
		return apierr.JSONInternalError(c)
	}
	// withReplies を明示変更したときは userListStream へ userUpdated を流し、接続中の
	// userList channel の per-member snapshot を live 更新する (#2051。upstream は
	// 変更の event のたびに一覧を読み直すが、mk-go は event に値を載せる)。
	if req.WithReplies != nil && h.userListEventPub != nil {
		h.userListEventPub.PublishUserListEvent(req.ListID, "userUpdated", map[string]any{
			"id":          req.UserID,
			"withReplies": *req.WithReplies,
		})
	}
	return c.NoContent(http.StatusNoContent)
}

// ListsGetMemberships handles POST /api/users/lists/get-memberships.
//
// upstream get-memberships.ts: listId(required) の membership 配列
// [{id, createdAt, userId, user(UserLite), withReplies}] を返す
// (requireCredential:false の public endpoint)。可視性は forPublic=false かつ
// 認証済なら own list のみ、それ以外は public list のみ (#1550)。
func (h *Handler) ListsGetMemberships(c *echo.Context) error {
	viewer := middleware.GetUser(c)
	var req struct {
		ListID    string     `json:"listId"`
		ForPublic bool       `json:"forPublic"`
		Limit     *jsnum.Int `json:"limit"`
		SinceID   string     `json:"sinceId"`
		UntilID   string     `json:"untilId"`
		SinceDate *jsnum.Int `json:"sinceDate"`
		UntilDate *jsnum.Int `json:"untilDate"`
	}
	if err := c.Bind(&req); err != nil || req.ListID == "" {
		return apierr.JSONInvalidParam(c)
	}
	if h.userListRepo == nil {
		return apierr.JSONInternalError(c)
	}
	limit := 30
	if p := req.Limit.IntPtr(); p != nil && *p > 0 {
		limit = *p
	}
	if limit > 100 {
		limit = 100
	}

	const noSuchList = "7bc05c21-1d7a-41ae-88f1-66820f4dc686"
	list, err := h.userListRepo.FindByID(req.ListID)
	if err != nil && !repository.IsNotFound(err) {
		// **DB 障害を not-found に丸めない** (#2792)。
		return apierr.JSONInternalError(c)
	}
	if err != nil {
		return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_LIST", "No such list.", noSuchList))
	}
	// upstream: !forPublic && me!=null → own list (任意 visibility)、それ以外は public list。
	if !req.ForPublic && viewer != nil {
		if list.UserID != viewer.ID {
			return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_LIST", "No such list.", noSuchList))
		}
	} else if !list.IsPublic {
		return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_LIST", "No such list.", noSuchList))
	}

	sinceID, untilID, cursorOK := id.NormalizeCursorIDFirst(h.idGen, req.SinceID, req.UntilID, req.SinceDate.Int64Ptr(), req.UntilDate.Int64Ptr())
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}
	members, err := h.userListRepo.ListMembershipsPage(req.ListID, sinceID, untilID, limit)
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	out := make([]map[string]any, 0, len(members))
	users := make([]*model.User, 0, len(members))
	for _, m := range members {
		// User relation が取れない orphan membership は skip (UserLite を pack
		// できないため。通常は FK で存在保証される)。
		if m.User == nil {
			continue
		}
		createdAt := ""
		if t, perr := h.idGen.ParseTime(m.ID); perr == nil {
			createdAt = t.UTC().Format("2006-01-02T15:04:05.000Z")
		}
		out = append(out, map[string]any{
			"id":          m.ID,
			"createdAt":   createdAt,
			"userId":      m.UserID,
			"withReplies": m.WithReplies,
		})
		users = append(users, m.User)
	}
	// 本家 packMembershipsMany は利用者を packMany (UserLite) で組むので、instance と
	// 絵文字もまとめて埋める (#3330)。
	for i, lite := range h.packLites(users) {
		out[i]["user"] = lite
	}
	return c.JSON(http.StatusOK, out)
}

package gallery

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"time"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/api/jsnum"
	"github.com/elythia-network/elythia/internal/api/optional"
	"github.com/elythia-network/elythia/internal/api/pagination"
	"github.com/elythia-network/elythia/internal/core/moderationlog"
	"github.com/elythia-network/elythia/internal/core/notesfilter"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/colfit"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/server/middleware"
	"github.com/labstack/echo/v5"
	"gorm.io/gorm"
)

// galleryPostsRankingWindow mirrors upstream GALLERY_POSTS_RANKING_WINDOW
// (= 3日)。post 作成からこの期間内の like/unlike だけが featured ランキングへ
// 反映される (#1548)。
const galleryPostsRankingWindow = 3 * 24 * time.Hour

// GalleryRanking is the subset of core/featured.Service used by gallery like /
// unlike / featured (#1548). nil 配線時は ranking 更新を skip し、featured は
// 空配列に degrade する。
type GalleryRanking interface {
	UpdateGalleryPostsRanking(ctx context.Context, postID string, score float64) error
	GetGalleryPostsRanking(ctx context.Context, threshold int) ([]string, error)
}

// RoleChecker reports whether a user is a moderator. Satisfied by
// *core/role.Service. nil 配線時は全員 non-moderator 扱い。
type RoleChecker interface {
	IsModerator(userID string) bool
}

// ModLogger records a moderation action. Satisfied by *core/moderationlog.Service.
// nil 配線時は記録を skip する。
type ModLogger interface {
	Log(ctx context.Context, moderatorID string, t moderationlog.LogType, info map[string]any)
}

// Handler handles gallery-related API endpoints.
type Handler struct {
	db      *gorm.DB
	likes   repository.GalleryLikeRepository
	idGen   id.Generator
	ranking GalleryRanking
	roles   RoleChecker
	modLog  ModLogger
	// entityPacker は利用者を包むときの依存 (role 由来の値、メディアのプロキシ等) を
	// 持つ (#3794)。組み立てで渡す。
	entityPacker *entity.Packer
}

// NewHandler creates a new gallery Handler.
// entityPacker is the Packer this Handler packs entities with (#3794).
func NewHandler(db *gorm.DB, idGen id.Generator, entityPacker *entity.Packer) *Handler {
	return &Handler{db: db, likes: repository.NewGalleryLikeRepository(db), idGen: idGen, entityPacker: entityPacker}
}

// SetRanking wires the featured gallery-posts ranking used by like / unlike /
// featured (#1548). nil disables ranking updates and degrades featured to [].
func (h *Handler) SetRanking(r GalleryRanking) { h.ranking = r }

// SetRoleChecker wires the moderator check used by posts/delete (#1548).
func (h *Handler) SetRoleChecker(r RoleChecker) { h.roles = r }

// SetModLog wires the moderation log writer used when a moderator deletes
// another user's gallery post (#1548).
func (h *Handler) SetModLog(m ModLogger) { h.modLog = m }

// Featured handles POST /api/gallery/featured.
//
// upstream featured.ts は featuredService.getGalleryPostsRanking(100) (Redis
// 時間窓ランキング) を読み、id DESC sort → untilId filter → limit slice →
// id IN で取得して packMany する (#1548)。mk-go は upstream の 30 分メモリ
// キャッシュは持たず毎回 Redis を読む (= 常に最新、API shape は同一)。ranking
// 未配線時は空配列に degrade する。
func (h *Handler) Featured(c *echo.Context) error {
	var req struct {
		Limit   *jsnum.Int `json:"limit"`
		UntilID string     `json:"untilId"`
	}
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "Invalid parameters.", "3d81ceae-475f-4600-b2a8-2bc116157532"))
	}
	limit, limitOK := pagination.ResolveLimit(req.Limit.IntPtr(), 10, 100)
	if !limitOK {
		return apierr.JSONInvalidParam(c)
	}
	// 他のページングと同じく `id.NormalizeCursor` を通す (#3025)。ここは
	// in-memory の比較にしか使わないので 500 にはならないが、**upstream の
	// paramDef も `misskey:id` (`^[a-zA-Z0-9]+$`) で弾く**ので 400 に揃える。
	_, untilID, cursorOK := id.NormalizeCursor(nil, "", req.UntilID, nil, nil)
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}
	if h.ranking == nil {
		return c.JSON(http.StatusOK, []map[string]any{})
	}
	ids, err := h.ranking.GetGalleryPostsRanking(c.Request().Context(), 100)
	if err != nil || len(ids) == 0 {
		return c.JSON(http.StatusOK, []map[string]any{})
	}
	// upstream は postIds を id DESC に sort してから untilId/limit を適用する。
	sort.Sort(sort.Reverse(sort.StringSlice(ids)))
	if untilID != "" {
		filtered := ids[:0:0]
		for _, pid := range ids {
			if pid < untilID {
				filtered = append(filtered, pid)
			}
		}
		ids = filtered
	}
	if len(ids) > limit {
		ids = ids[:limit]
	}
	if len(ids) == 0 {
		return c.JSON(http.StatusOK, []map[string]any{})
	}
	var posts []*model.GalleryPost
	if err := h.db.Preload("User").Where("id IN ?", ids).Where(postAuthorNotDeletedSQL).Find(&posts).Error; err != nil {
		return c.JSON(http.StatusInternalServerError, apierr.Error("INTERNAL_ERROR", "Internal error.", "5d37dbcb-891e-41ca-a3d6-e690c97775ac"))
	}
	return h.jsonPosts(c, posts)
}

// postAuthorNotDeletedSQL excludes posts written by local users who deleted
// their account (#4385). The rows are kept (#3207), so the lists must skip
// them in SQL to keep pages full.
const postAuthorNotDeletedSQL = `NOT EXISTS (SELECT 1 FROM "user" du WHERE du."id" = "gallery_post"."userId" AND du."isDeleted" = true AND du."host" IS NULL)`

// hidesDeletedAuthor reports whether the post's author is a local user who
// deleted their account and viewer is not a moderator (#4385).
func (h *Handler) hidesDeletedAuthor(viewer, author *model.User) bool {
	if !notesfilter.IsDeletedLocalAuthor(author) {
		return false
	}
	return viewer == nil || h.roles == nil || !h.roles.IsModerator(viewer.ID)
}

// Popular handles POST /api/gallery/popular.
//
// upstream popular.ts は likedCount>0 の post を likedCount DESC で 10 件返す
// (#1548)。featured (Redis ランキング) とは別ロジック。
func (h *Handler) Popular(c *echo.Context) error {
	var posts []*model.GalleryPost
	if err := h.db.Preload("User").Where("\"likedCount\" > 0").Where(postAuthorNotDeletedSQL).Order("\"likedCount\" DESC").Limit(10).Find(&posts).Error; err != nil {
		return c.JSON(http.StatusInternalServerError, apierr.Error("INTERNAL_ERROR", "Internal error.", "5d37dbcb-891e-41ca-a3d6-e690c97775ac"))
	}
	return h.jsonPosts(c, posts)
}

// Posts handles POST /api/gallery/posts.
//
// frontend Paginator (cursor mode) は untilId / sinceId を投げてくる。
// id 範囲フィルタ + paginationOrder 同等の ASC/DESC を直接組み立てる。
func (h *Handler) Posts(c *echo.Context) error {
	// offset は本家の paramDef に無いので読まない。limit と sinceDate /
	// untilDate は、本家(ajv の integer)と同じく値が整数の小数を受ける (#3754)。
	var req struct {
		Limit     *jsnum.Int `json:"limit"`
		SinceID   string     `json:"sinceId"`
		UntilID   string     `json:"untilId"`
		SinceDate *jsnum.Int `json:"sinceDate"`
		UntilDate *jsnum.Int `json:"untilDate"`
	}
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "Invalid parameters.", "3d81ceae-475f-4600-b2a8-2bc116157532"))
	}
	limit, limitOK := pagination.ResolveLimit(req.Limit.IntPtr(), 10, 100)
	if !limitOK {
		return apierr.JSONInvalidParam(c)
	}
	// sinceDate / untilDate を ID のカーソルに正規化 (#1166)。
	sinceID, untilID, cursorOK := id.NormalizeCursorIDFirst(h.idGen, req.SinceID, req.UntilID, req.SinceDate.Int64Ptr(), req.UntilDate.Int64Ptr())
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}
	q := h.db.Preload("User").Where(postAuthorNotDeletedSQL)
	if sinceID != "" {
		q = q.Where("id > ?", sinceID)
	}
	if untilID != "" {
		q = q.Where("id < ?", untilID)
	}
	if sinceID != "" && untilID == "" {
		q = q.Order("id ASC")
	} else {
		q = q.Order("id DESC")
	}
	q = q.Limit(limit)
	var posts []*model.GalleryPost
	if err := q.Find(&posts).Error; err != nil {
		return c.JSON(http.StatusInternalServerError, apierr.Error("INTERNAL_ERROR", "Internal error.", "5d37dbcb-891e-41ca-a3d6-e690c97775ac"))
	}
	return h.jsonPosts(c, posts)
}

// PostsCreate handles POST /api/gallery/posts/create.
func (h *Handler) PostsCreate(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req struct {
		Title       string   `json:"title"`
		Description *string  `json:"description"`
		FileIDs     []string `json:"fileIds"`
		IsSensitive bool     `json:"isSensitive"`
	}
	if err := c.Bind(&req); err != nil || req.Title == "" {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "title is required.", "3d81ceae-475f-4600-b2a8-2bc116157532"))
	}
	// upstream paramDef: fileIds required, minItems:1。所有する drive file のみ
	// を残し、1 件も残らなければ reject (upstream は filter→0 で throw)。
	if len(req.FileIDs) == 0 || len(req.FileIDs) > galleryMaxFiles {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "fileIds must contain 1-32 items.", "3d81ceae-475f-4600-b2a8-2bc116157532"))
	}
	owned, err := h.ownedFileIDs(req.FileIDs, user.ID)
	if err != nil {
		return c.JSON(http.StatusInternalServerError, apierr.Error("INTERNAL_ERROR", "Internal error.", "5d37dbcb-891e-41ca-a3d6-e690c97775ac"))
	}
	if len(owned) == 0 {
		return noValidFiles(c)
	}
	now := time.Now()
	post := &model.GalleryPost{
		ID:          h.idGen.Generate(now),
		UpdatedAt:   now,
		Title:       req.Title,
		Description: req.Description,
		UserID:      user.ID,
		FileIDs:     model.StringArray(owned),
		IsSensitive: req.IsSensitive,
		Tags:        []string{},
	}
	if err := h.db.Create(post).Error; err != nil {
		if repository.IsRejectedValue(err) {
			return apierr.JSONInvalidParam(c)
		}
		return c.JSON(http.StatusInternalServerError, apierr.Error("INTERNAL_ERROR", "Internal error.", "5d37dbcb-891e-41ca-a3d6-e690c97775ac"))
	}
	post.User = user
	return c.JSON(http.StatusOK, h.packWritten(post, user))
}

// galleryMaxFiles mirrors upstream paramDef fileIds.maxItems.
const galleryMaxFiles = 32

// ownedFileIDs returns the subset of fileIDs that belong to userID, preserving
// input order and deduplicating (upstream fileIds.uniqueItems). A DB error is
// propagated (not swallowed) so the handler returns 500 rather than masking it
// as a "no valid files" 400.
func (h *Handler) ownedFileIDs(fileIDs []string, userID string) ([]string, error) {
	if len(fileIDs) == 0 {
		return nil, nil
	}
	var rows []*model.DriveFile
	if err := h.db.Select("id").Where("id IN ? AND \"userId\" = ?", fileIDs, userID).Find(&rows).Error; err != nil {
		return nil, err
	}
	ownedSet := make(map[string]bool, len(rows))
	for _, f := range rows {
		ownedSet[f.ID] = true
	}
	seen := make(map[string]bool, len(fileIDs))
	out := make([]string, 0, len(fileIDs))
	for _, fid := range fileIDs {
		if ownedSet[fid] && !seen[fid] {
			seen[fid] = true
			out = append(out, fid)
		}
	}
	return out, nil
}

// findPost loads the gallery post with the given id into dst, using the
// conditions and preloads already set on q.
//
// 列に入らないidに当たる投稿は無いので、引かずにnot-foundを返す。引くとPostgreSQLが
// 値を断り、DBの障害と区別できない。
func findPost(q *gorm.DB, postID string, dst *model.GalleryPost) error {
	if !colfit.Storable(postID) {
		return repository.ErrNotFound
	}
	return q.Where("id = ?", postID).First(dst).Error
}

// postLookupError answers a failed findPost: 400 NO_SUCH_POST with the
// endpoint's error id when the post does not exist, 500 for anything else.
//
// **DBの障害をnot-foundに丸めない** (#4577)。
func postLookupError(c *echo.Context, err error, notFoundID string) error {
	if !repository.IsNotFound(err) {
		slog.Error("gallery: cannot look up the post", "err", err)
		return apierr.JSONInternalError(c)
	}
	return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_POST", "No such post.", notFoundID))
}

// updateRanking adds score to the post in the featured ranking.
//
// ランキング更新は post 作成から RANKING_WINDOW 内のみ (#1548)。
func (h *Handler) updateRanking(ctx context.Context, postID string, score float64) {
	if h.ranking == nil {
		return
	}
	if t, err := h.idGen.ParseTime(postID); err == nil && time.Since(t) < galleryPostsRankingWindow {
		_ = h.ranking.UpdateGalleryPostsRanking(ctx, postID, score)
	}
}

// PostsShow handles POST /api/gallery/posts/show.
func (h *Handler) PostsShow(c *echo.Context) error {
	var req struct {
		PostID string `json:"postId"`
	}
	if err := c.Bind(&req); err != nil || req.PostID == "" {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "postId is required.", "3d81ceae-475f-4600-b2a8-2bc116157532"))
	}
	var post model.GalleryPost
	if err := findPost(h.db.Preload("User"), req.PostID, &post); err != nil {
		return postLookupError(c, err, "1137bf14-c5b0-4604-85bb-5b5371b1cd45")
	}
	viewer := middleware.GetUser(c)
	// 退会したローカルの利用者の投稿は、モデレーター以外には無い投稿と同じに見せる (#4385)。
	if h.hidesDeletedAuthor(viewer, post.User) {
		return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_POST", "No such post.", "1137bf14-c5b0-4604-85bb-5b5371b1cd45"))
	}
	packed, err := h.packOne(&post, viewer)
	if err != nil {
		slog.Error("gallery/posts/show: load files failed", "postId", post.ID, "err", err)
		return apierr.JSONInternalError(c)
	}
	return c.JSON(http.StatusOK, packed)
}

// PostsDelete handles POST /api/gallery/posts/delete.
func (h *Handler) PostsDelete(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req struct {
		PostID string `json:"postId"`
	}
	if err := c.Bind(&req); err != nil || req.PostID == "" {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "postId is required.", "3d81ceae-475f-4600-b2a8-2bc116157532"))
	}
	var post model.GalleryPost
	if err := findPost(h.db, req.PostID, &post); err != nil {
		return postLookupError(c, err, "ae52f367-4bd7-4ecd-afc6-5672fff427f5")
	}
	// upstream delete.ts: 所有者でもモデレータでもなければ ACCESS_DENIED。
	// モデレータは他人の post も削除でき、その場合 moderationLog を残す (#1548)。
	isOwner := post.UserID == user.ID
	isModerator := h.roles != nil && h.roles.IsModerator(user.ID)
	if !isOwner && !isModerator {
		return c.JSON(http.StatusBadRequest, apierr.Error("ACCESS_DENIED", "Access denied.", "c86e09de-1c48-43ac-a435-1c7e42ed4496"))
	}
	if err := h.db.Where("id = ?", post.ID).Delete(&model.GalleryPost{}).Error; err != nil {
		return c.JSON(http.StatusInternalServerError, apierr.Error("INTERNAL_ERROR", "Internal error.", "5d37dbcb-891e-41ca-a3d6-e690c97775ac"))
	}
	// 他人の post をモデレータ権限で削除した場合のみ監査ログを残す。
	if !isOwner && h.modLog != nil {
		files, err := h.resolveFiles(post.FileIDs)
		if err != nil {
			// 投稿は消えているので、画像を読めなくてもログは残す。
			slog.Warn("gallery: logged the deletion without the files", "postId", post.ID, "err", err)
		}
		h.modLog.Log(c.Request().Context(), user.ID, moderationlog.LogDeleteGalleryPost, map[string]any{
			"postId":           post.ID,
			"postUserId":       post.UserID,
			"postUserUsername": h.usernameOf(post.UserID),
			"post":             h.buildPostMap(&post, files, nil),
		})
	}
	return c.NoContent(http.StatusNoContent)
}

// usernameOf returns the username for userID, or "" when the lookup fails.
// Used to populate the moderation log info (#1548).
func (h *Handler) usernameOf(userID string) string {
	var u model.User
	if err := h.db.Select("username").Where("id = ?", userID).First(&u).Error; err != nil {
		return ""
	}
	return u.Username
}

// noSuchFileID is the error id of NO_SUCH_FILE for gallery/posts/create and
// update. Upstream has no error for it (meta.errors is empty); the id is
// Elythia's.
const noSuchFileID = "04b23109-5e19-4cbf-a6a0-bbf371b254b5"

// noValidFiles answers a request whose fileIds name none of the user's files.
//
// 本家は素の Error を投げて 500 になる (gallery/posts/create.ts / update.ts)。
// 500 は避けて 400 を返す (#2106 L26)。以前は INVALID_PARAM にしていたが、
// INVALID_PARAM は本家の paramDef の検証で拒否した意味で使うので、本家の
// 検証を通った入力には、本家の notes/create などと同じ名前の NO_SUCH_FILE
// を返す (#3754)。
func noValidFiles(c *echo.Context) error {
	return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_FILE", "No such file.", noSuchFileID))
}

// PostsUpdate handles POST /api/gallery/posts/update.
func (h *Handler) PostsUpdate(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req struct {
		PostID string  `json:"postId"`
		Title  *string `json:"title"`
		// Description distinguishes null (clear, like upstream) from absent
		// (keep) (#3754).
		Description optional.Nullable[string] `json:"description"`
		FileIDs     *[]string                 `json:"fileIds"`
		// upstream paramDef は isSensitive: default false。省略時も false で
		// 上書きされる (TypeORM は undefined だけ skip)。bool で受け常に書く。
		IsSensitive bool `json:"isSensitive"`
	}
	if err := c.Bind(&req); err != nil || req.PostID == "" {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "postId is required.", "3d81ceae-475f-4600-b2a8-2bc116157532"))
	}
	// title は minLength:1 (空文字は 400)。
	if req.Title != nil && *req.Title == "" {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "title must not be empty.", "3d81ceae-475f-4600-b2a8-2bc116157532"))
	}
	// upstream は updatedAt と isSensitive(default false) を必ず更新する。fields が
	// 空にならないので RowsAffected==0 (= 行不在) を NO_SUCH_POST 判定に使える。
	fields := map[string]any{"updatedAt": time.Now(), "isSensitive": req.IsSensitive}
	if req.Title != nil {
		fields["title"] = *req.Title
	}
	if req.Description.Present {
		// null は本家と同じく説明を消す (nil を書く)。
		fields["description"] = req.Description.Value
	}
	if req.FileIDs != nil {
		if len(*req.FileIDs) == 0 || len(*req.FileIDs) > galleryMaxFiles {
			return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "fileIds must contain 1-32 items.", "3d81ceae-475f-4600-b2a8-2bc116157532"))
		}
		// fileIds 指定時は所有 file のみに絞り、1 件も無ければ reject。
		owned, err := h.ownedFileIDs(*req.FileIDs, user.ID)
		if err != nil {
			return c.JSON(http.StatusInternalServerError, apierr.Error("INTERNAL_ERROR", "Internal error.", "5d37dbcb-891e-41ca-a3d6-e690c97775ac"))
		}
		if len(owned) == 0 {
			return noValidFiles(c)
		}
		fields["fileIds"] = model.StringArray(owned)
	}
	result := h.db.Model(&model.GalleryPost{}).Where("id = ? AND \"userId\" = ?", req.PostID, user.ID).Updates(fields)
	// 書き込みの失敗を先に見る。以前は見ずに、長すぎる title なども NO_SUCH_POST と答えていた (#4120)
	if err := result.Error; err != nil {
		if repository.IsRejectedValue(err) {
			return apierr.JSONInvalidParam(c)
		}
		return apierr.JSONInternalError(c)
	}
	if result.RowsAffected == 0 {
		return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_POST", "No such post.", "1137bf14-c27b-46e0-86d3-0cbbf8b0aca5"))
	}
	// upstream は更新後の GalleryPost を返す (204 ではない)。
	var post model.GalleryPost
	if err := findPost(h.db.Preload("User"), req.PostID, &post); err != nil {
		return postLookupError(c, err, "1137bf14-c27b-46e0-86d3-0cbbf8b0aca5")
	}
	return c.JSON(http.StatusOK, h.packWritten(&post, user))
}

// alreadyLiked answers ALREADY_LIKED.
//
// upstream gallery/posts/like.ts の alreadyLiked は httpStatusCode 未指定で、
// ApiError は kind:'client' 既定の 400 を返す。flash/like も同 ALREADY_LIKED を
// 400 で返しており、409 だと upstream とも mk-go 内とも不一致になる (#1773)。
func alreadyLiked(c *echo.Context) error {
	return c.JSON(http.StatusBadRequest, apierr.Error("ALREADY_LIKED", "Already liked.", "40e9ed56-a59c-473a-bf3f-f289c54fb5a7"))
}

// PostsLike handles POST /api/gallery/posts/like.
func (h *Handler) PostsLike(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req struct {
		PostID string `json:"postId"`
	}
	if err := c.Bind(&req); err != nil || req.PostID == "" {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "postId is required.", "3d81ceae-475f-4600-b2a8-2bc116157532"))
	}
	// upstream like.ts: post 不在 → NO_SUCH_POST、自分の post → YOUR_POST、
	// 既 like → ALREADY_LIKED の順で判定する (#1548)。
	var post model.GalleryPost
	// 退会したローカルの利用者の投稿には、閲覧者を問わず like させない (#4385)。
	if err := findPost(h.db.Where(postAuthorNotDeletedSQL), req.PostID, &post); err != nil {
		return postLookupError(c, err, "56c06af3-1287-442f-9701-c93f7c4a62ff")
	}
	if post.UserID == user.ID {
		return c.JSON(http.StatusBadRequest, apierr.Error("YOUR_POST", "You cannot like your post.", "f78f1511-5ebc-4478-a888-1198d752da68"))
	}
	var existing int64
	if err := h.db.Model(&model.GalleryLike{}).Where("\"userId\" = ? AND \"postId\" = ?", user.ID, req.PostID).Count(&existing).Error; err != nil {
		return apierr.JSONInternalError(c)
	}
	if existing > 0 {
		return alreadyLiked(c)
	}
	like := &model.GalleryLike{
		ID:     h.idGen.Generate(time.Now()),
		UserID: user.ID,
		PostID: req.PostID,
	}
	if err := h.likes.Create(like); err != nil {
		// 同じいいねが同時に2つ来ると、どちらも「まだ無い」と判断してから作るので、
		// 後の方が一意制約に当たる。利用者から見れば既にいいね済みなだけ (#4659)。
		if repository.IsUniqueViolation(err) {
			return alreadyLiked(c)
		}
		// 確かめた後に消されていた。
		if repository.IsNotFound(err) {
			return postLookupError(c, err, "56c06af3-1287-442f-9701-c93f7c4a62ff")
		}
		slog.Error("gallery: cannot store the like", "err", err)
		return apierr.JSONInternalError(c)
	}
	h.updateRanking(c.Request().Context(), post.ID, 1)
	return c.NoContent(http.StatusNoContent)
}

// PostsUnlike handles POST /api/gallery/posts/unlike.
func (h *Handler) PostsUnlike(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req struct {
		PostID string `json:"postId"`
	}
	if err := c.Bind(&req); err != nil || req.PostID == "" {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "postId is required.", "3d81ceae-475f-4600-b2a8-2bc116157532"))
	}
	// upstream unlike.ts: post 不在 → NO_SUCH_POST、未 like → NOT_LIKED (#1548)。
	var post model.GalleryPost
	if err := findPost(h.db, req.PostID, &post); err != nil {
		return postLookupError(c, err, "c32e6dd0-b555-4413-925e-b3757d19ed84")
	}
	deleted, err := h.likes.Delete(user.ID, req.PostID)
	if err != nil {
		// **DBの障害を「likeしていない」にしない** (#4577)。
		slog.Error("gallery: cannot delete the like", "err", err)
		return apierr.JSONInternalError(c)
	}
	if deleted == 0 {
		return c.JSON(http.StatusBadRequest, apierr.Error("NOT_LIKED", "You have not liked that post.", "e3e8e06e-be37-41f7-a5b4-87a8250288f0"))
	}
	h.updateRanking(c.Request().Context(), post.ID, -1)
	return c.NoContent(http.StatusNoContent)
}

// resolveFiles fetches the DriveFiles for fileIDs and packs them in the same
// order as fileIDs (upstream GalleryPost.files is the resolved DriveFile[]).
// Missing files are skipped. Returns a non-nil slice so JSON is [] not null,
// also on error.
func (h *Handler) resolveFiles(fileIDs []string) ([]entity.DriveFileEntity, error) {
	out := make([]entity.DriveFileEntity, 0, len(fileIDs))
	if len(fileIDs) == 0 {
		return out, nil
	}
	var rows []*model.DriveFile
	if err := h.db.Where("id IN ?", fileIDs).Find(&rows).Error; err != nil {
		return out, fmt.Errorf("load gallery files: %w", err)
	}
	byID := make(map[string]*model.DriveFile, len(rows))
	for _, f := range rows {
		byID[f.ID] = f
	}
	for _, fid := range fileIDs {
		if f := byID[fid]; f != nil {
			out = append(out, h.entityPacker.PackDriveFile(f, h.idGen))
		}
	}
	return out, nil
}

// likedPostIDs returns the set of postIDs (from the given list) that viewerID
// has liked, in one query. Empty when viewer is nil.
func (h *Handler) likedPostIDs(viewerID string, postIDs []string) map[string]bool {
	set := map[string]bool{}
	if viewerID == "" || len(postIDs) == 0 {
		return set
	}
	var liked []string
	h.db.Model(&model.GalleryLike{}).
		Where("\"userId\" = ? AND \"postId\" IN ?", viewerID, postIDs).
		Pluck("\"postId\"", &liked)
	for _, id := range liked {
		set[id] = true
	}
	return set
}

func (h *Handler) packMany(posts []*model.GalleryPost, viewer *model.User) ([]map[string]any, error) {
	// batch file resolution (N+1 回避): 全 post の fileIds をまとめて 1 query。
	idSet := map[string]struct{}{}
	postIDs := make([]string, 0, len(posts))
	for _, p := range posts {
		postIDs = append(postIDs, p.ID)
		for _, fid := range p.FileIDs {
			idSet[fid] = struct{}{}
		}
	}
	allFileIDs := make([]string, 0, len(idSet))
	for fid := range idSet {
		allFileIDs = append(allFileIDs, fid)
	}
	fileByID := map[string]entity.DriveFileEntity{}
	if len(allFileIDs) > 0 {
		var rows []*model.DriveFile
		if err := h.db.Where("id IN ?", allFileIDs).Find(&rows).Error; err != nil {
			return nil, fmt.Errorf("load gallery files: %w", err)
		}
		for _, f := range rows {
			fileByID[f.ID] = h.entityPacker.PackDriveFile(f, h.idGen)
		}
	}
	var likedSet map[string]bool
	if viewer != nil {
		likedSet = h.likedPostIDs(viewer.ID, postIDs)
	}

	result := make([]map[string]any, 0, len(posts))
	for _, p := range posts {
		files := make([]entity.DriveFileEntity, 0, len(p.FileIDs))
		for _, fid := range p.FileIDs {
			if f, ok := fileByID[fid]; ok {
				files = append(files, f)
			}
		}
		var isLiked *bool
		if viewer != nil {
			v := likedSet[p.ID]
			isLiked = &v
		}
		result = append(result, h.buildPostMap(p, files, isLiked))
	}
	return result, nil
}

// jsonPosts answers with the packed posts.
//
// **画像を読めなかった投稿を、画像の無い投稿として返さない** (#4676)。編集画面は
// 返した files をそのまま保存する。
func (h *Handler) jsonPosts(c *echo.Context, posts []*model.GalleryPost) error {
	packed, err := h.packMany(posts, middleware.GetUser(c))
	if err != nil {
		slog.Error("gallery: load files failed", "path", c.Path(), "err", err)
		return apierr.JSONInternalError(c)
	}
	return c.JSON(http.StatusOK, packed)
}

// packWritten packs a post that was just saved. 保存は済んでいるので、画像を
// 読めなくても失敗にしない。500 を返すと、やり直しで同じ投稿が増える。
func (h *Handler) packWritten(p *model.GalleryPost, viewer *model.User) map[string]any {
	packed, err := h.packOne(p, viewer)
	if err != nil {
		slog.Warn("gallery: packed the saved post without its files", "postId", p.ID, "err", err)
	}
	return packed
}

// packOne packs a single post, resolving its files + the viewer's like state.
// viewer may be nil (isLiked is then omitted, matching upstream optional field).
// On error the post is packed with empty files.
func (h *Handler) packOne(p *model.GalleryPost, viewer *model.User) (map[string]any, error) {
	files, err := h.resolveFiles(p.FileIDs)
	var isLiked *bool
	if viewer != nil {
		liked := h.likedPostIDs(viewer.ID, []string{p.ID})
		v := liked[p.ID]
		isLiked = &v
	}
	return h.buildPostMap(p, files, isLiked), err
}

// buildPostMap assembles the GalleryPost response shape from precomputed files
// and isLiked. isLiked nil omits the field (upstream `isLiked` is optional).
func (h *Handler) buildPostMap(p *model.GalleryPost, files []entity.DriveFileEntity, isLiked *bool) map[string]any {
	createdAt := ""
	if t, err := h.idGen.ParseTime(p.ID); err == nil {
		createdAt = t.UTC().Format("2006-01-02T15:04:05.000Z")
	}
	fileIDs := []string(p.FileIDs)
	if fileIDs == nil {
		fileIDs = []string{}
	}
	resp := map[string]any{
		"id":          p.ID,
		"createdAt":   createdAt,
		"updatedAt":   p.UpdatedAt.UTC().Format("2006-01-02T15:04:05.000Z"),
		"title":       p.Title,
		"description": p.Description,
		"userId":      p.UserID,
		"fileIds":     fileIDs,
		"files":       files,
		"isSensitive": p.IsSensitive,
		"likedCount":  p.LikedCount,
	}
	// upstream GalleryPostEntityService は tags: post.tags.length > 0 ? post.tags :
	// undefined で、空のとき field 自体を omit する。mk-go も空配列を出さず omit して
	// shape を一致させる (gallery-post.ts schema 上 tags は optional、#1773)。
	if tags := []string(p.Tags); len(tags) > 0 {
		resp["tags"] = tags
	}
	if p.User != nil {
		resp["user"] = h.entityPacker.PackUserLite(p.User)
	}
	if isLiked != nil {
		resp["isLiked"] = *isLiked
	}
	return resp
}

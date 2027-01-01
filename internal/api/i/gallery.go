package i

import (
	"fmt"
	"log/slog"
	"net/http"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/api/jsnum"
	"github.com/elythia-network/elythia/internal/core/notesfilter"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/server/middleware"
	"github.com/labstack/echo/v5"
)

// paginationFromRequest reads optional limit / sinceId / untilId / sinceDate /
// untilDate JSON fields, with Misskey-friendly defaults (limit=10, limit
// clamped to 1..100). Cursor 指定時は frontend Paginator が untilId / sinceId を
// 投げてくる経路 (#493)。
//
// 本家のi/gallery/likes・i/gallery/posts・i/page-likesのparamDefにoffsetは無いので
// 読まない(#3851)。読むと、本家が無視する値で件数を飛ばし、型の違う値を400にする。
//
// ok=false は bind の失敗か列に入らないカーソルで、呼び出し側は 400 を返すこと
// (#3025 / #3330)。
func (h *Handler) paginationFromRequest(c *echo.Context) (limit int, sinceID, untilID string, ok bool) {
	var req struct {
		Limit     *jsnum.Int `json:"limit"`
		SinceID   string     `json:"sinceId"`
		UntilID   string     `json:"untilId"`
		SinceDate *jsnum.Int `json:"sinceDate"`
		UntilDate *jsnum.Int `json:"untilDate"`
	}
	if err := c.Bind(&req); err != nil {
		// 本家は body の型違いや object でない body を ajv で 400 にする (#3330)。
		return 0, "", "", false
	}
	limit = 10
	if req.Limit != nil {
		limit = int(*req.Limit)
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}
	// sinceDate / untilDate を ID のカーソルに正規化 (#1166)。
	cursorSince, cursorUntil, cursorOK := id.NormalizeCursorIDFirst(h.idGen, req.SinceID, req.UntilID, req.SinceDate.Int64Ptr(), req.UntilDate.Int64Ptr())
	if !cursorOK {
		return 0, "", "", false
	}
	return limit, cursorSince, cursorUntil, true
}

// GalleryLikes handles POST /api/i/gallery/likes.
// 自分が like した gallery_post を返却する。
//
// upstream Misskey TS は `{id, post: GalleryPost}` を返し、frontend は
// `item.post` で MkGalleryPostPreview を描画する。mk-go は元々 `postId`
// しか返しておらず frontend が空表示になっていた (#493 関連)。
// 同じ shape に揃えるため like 行ごとに対応する gallery_post を fetch
// して埋める。
func (h *Handler) GalleryLikes(c *echo.Context) error {
	if h.galleryRepo == nil {
		return c.JSON(http.StatusOK, []any{})
	}
	u := middleware.GetUser(c)
	limit, sinceID, untilID, cursorOK := h.paginationFromRequest(c)
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}
	likes, err := h.galleryRepo.ListLikesByUser(u.ID, sinceID, untilID, limit, 0)
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	postIDs := make([]string, 0, len(likes))
	seen := make(map[string]struct{}, len(likes))
	for _, l := range likes {
		if _, ok := seen[l.PostID]; ok {
			continue
		}
		seen[l.PostID] = struct{}{}
		postIDs = append(postIDs, l.PostID)
	}
	posts, err := h.galleryRepo.FindPostsByIDs(postIDs)
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	postByID := make(map[string]*model.GalleryPost, len(posts))
	for _, p := range posts {
		postByID[p.ID] = p
	}
	filesOf, err := h.galleryFileResolver(posts)
	if err != nil {
		slog.Error("i/gallery/likes: load files failed", "userId", u.ID, "err", err)
		return apierr.JSONInternalError(c)
	}
	out := make([]map[string]any, 0, len(likes))
	liked := true // この経路の post は viewer が like 済 (= isLiked true)。
	for _, l := range likes {
		// upstream Misskey TS は post が削除済の like row を Promise.all
		// + pack の null フィルタで弾く。frontend の MkGalleryPostPreview
		// も it.post 必須なので、ここで skip して整合させる。
		p, ok := postByID[l.PostID]
		// 退会したローカルの利用者の投稿 (#3207 で行が残る) は、お気に入りと
		// 同じく項目ごと落とす (#4385)。repository が LIMIT の前に除くので、ここは
		// 取得と判定の間に退会した分だけを拾う。
		if !ok || notesfilter.IsDeletedLocalAuthor(p.User) {
			continue
		}
		out = append(out, map[string]any{
			"id":   l.ID,
			"post": packGalleryPost(h.entityPacker, p, h.idGen, filesOf(p.FileIDs), &liked),
		})
	}
	return c.JSON(http.StatusOK, out)
}

// galleryFileResolver reads the files of posts with one query and returns a
// function that packs fileIds into DriveFile entities in fileIds order
// (upstream driveFileEntityService.packManyByIds)。
// driveFileRepo 未配線 / fileIds 空 / lookup miss は空配列で degrade する。読めなかった
// ときはエラーを返す。空にすると、画像の無い投稿と区別できない (#4676)。
// gallery post / file は公開前提なので owner-scope filter はしない (upstream 同様)。
func (h *Handler) galleryFileResolver(posts []*model.GalleryPost) (func(fileIDs []string) []any, error) {
	byID := map[string]*model.DriveFile{}
	var ids []string
	seen := map[string]bool{}
	for _, p := range posts {
		for _, fid := range p.FileIDs {
			if !seen[fid] {
				seen[fid] = true
				ids = append(ids, fid)
			}
		}
	}
	if h.driveFileRepo != nil && len(ids) > 0 {
		found, err := h.driveFileRepo.FindByIDs(ids)
		if err != nil {
			return nil, fmt.Errorf("load gallery files: %w", err)
		}
		for _, f := range found {
			byID[f.ID] = f
		}
	}
	return func(fileIDs []string) []any {
		files := []any{}
		for _, fid := range fileIDs {
			if f, ok := byID[fid]; ok {
				files = append(files, h.entityPacker.PackDriveFile(f, h.idGen))
			}
		}
		return files
	}, nil
}

// likedGalleryPosts returns the ids among posts that userID has liked, read
// with one query. 引けなかったときは、どれも未いいねとして返す (一覧は返す)。
func (h *Handler) likedGalleryPosts(userID string, posts []*model.GalleryPost) map[string]bool {
	ids := make([]string, 0, len(posts))
	for _, p := range posts {
		ids = append(ids, p.ID)
	}
	liked := make(map[string]bool, len(ids))
	if len(ids) == 0 {
		return liked
	}
	found, err := h.galleryRepo.ListLikedPostIDs(userID, ids)
	if err != nil {
		return liked
	}
	for _, id := range found {
		liked[id] = true
	}
	return liked
}

// packGalleryPost は upstream の GalleryPost shape (createdAt / user 含む)
// に揃えてレスポンス用の map を返す。files は呼び出し側が galleryFileResolver
// で解決した DriveFile entity 群、isLiked は viewer の like 状態 (nil で省略、
// upstream は me==null 時に undefined)。
func packGalleryPost(pk *entity.Packer, p *model.GalleryPost, idGen id.Generator, files []any, isLiked *bool) map[string]any {
	const tsFormat = "2006-01-02T15:04:05.000Z"
	createdAt := ""
	if idGen != nil {
		if t, err := idGen.ParseTime(p.ID); err == nil {
			createdAt = t.UTC().Format(tsFormat)
		}
	}
	// fileIds / tags は golden GalleryPost で string[] (non-null)。nil の
	// model.StringArray は JSON null になるため [] へ coalesce する (#1322)。
	fileIDs := []string(p.FileIDs)
	if fileIDs == nil {
		fileIDs = []string{}
	}
	tags := []string(p.Tags)
	if tags == nil {
		tags = []string{}
	}
	if files == nil {
		files = []any{}
	}
	resp := map[string]any{
		"id":          p.ID,
		"createdAt":   createdAt,
		"updatedAt":   p.UpdatedAt.UTC().Format(tsFormat),
		"title":       p.Title,
		"description": p.Description,
		"userId":      p.UserID,
		"fileIds":     fileIDs,
		"files":       files,
		"isSensitive": p.IsSensitive,
		"likedCount":  p.LikedCount,
		"tags":        tags,
	}
	if isLiked != nil {
		resp["isLiked"] = *isLiked
	}
	if p.User != nil {
		resp["user"] = pk.PackUserLite(p.User)
	}
	return resp
}

// GalleryPosts handles POST /api/i/gallery/posts.
// 自分が投稿した gallery_post を返却する。
func (h *Handler) GalleryPosts(c *echo.Context) error {
	if h.galleryRepo == nil {
		return c.JSON(http.StatusOK, []any{})
	}
	u := middleware.GetUser(c)
	limit, sinceID, untilID, cursorOK := h.paginationFromRequest(c)
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}
	posts, err := h.galleryRepo.ListByUser(u.ID, sinceID, untilID, limit, 0)
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	filesOf, err := h.galleryFileResolver(posts)
	if err != nil {
		slog.Error("i/gallery/posts: load files failed", "userId", u.ID, "err", err)
		return apierr.JSONInternalError(c)
	}
	liked := h.likedGalleryPosts(u.ID, posts)
	out := make([]map[string]any, 0, len(posts))
	for _, p := range posts {
		// golden GalleryPost は user (UserLite) を必須とする。i/gallery/posts は
		// 認証 user 自身の投稿一覧なので、relation 未 preload の場合は作成者
		// (= 認証 user) を attach してから pack する (#1322)。
		if p.User == nil {
			p.User = u
		}
		// isLiked は viewer が自分の post を like しているか (upstream
		// galleryLikesRepository.exists)。
		isLiked := liked[p.ID]
		out = append(out, packGalleryPost(h.entityPacker, p, h.idGen, filesOf(p.FileIDs), &isLiked))
	}
	return c.JSON(http.StatusOK, out)
}

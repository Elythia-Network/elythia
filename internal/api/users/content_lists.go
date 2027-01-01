package users

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/api/clipextras"
	"github.com/elythia-network/elythia/internal/api/jsnum"
	"github.com/elythia-network/elythia/internal/api/pagination"
	coreuser "github.com/elythia-network/elythia/internal/core/user"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/server/middleware"
	"github.com/labstack/echo/v5"
)

// Clips handles POST /api/users/clips.
//
// 非所有者視点では public のみ返す。LIMIT は絞り込み後に適用されるよう SQL
// 側で WHERE isPublic = true を通す (ListPublicByUser) — 古い post-fetch
// filter 方式だと private が多いユーザーで空の結果を返してしまう bug になる。
//
// frontend Paginator が cursor mode で投げてくる sinceId / untilId を
// 拾って repo に渡し、Paginator が次ページ取得で同じ row 集合を返さない
// ようにする (#487 兄弟ケース)。
func (h *Handler) Clips(c *echo.Context) error {
	var req struct {
		UserID    string     `json:"userId"`
		Limit     *jsnum.Int `json:"limit"`
		SinceID   string     `json:"sinceId"`
		UntilID   string     `json:"untilId"`
		SinceDate *jsnum.Int `json:"sinceDate"`
		UntilDate *jsnum.Int `json:"untilDate"`
	}
	if err := c.Bind(&req); err != nil || req.UserID == "" {
		return apierr.JSONInvalidParam(c)
	}
	limit, limitOK := pagination.ResolveLimit(req.Limit.IntPtr(), 10, 100)
	if !limitOK {
		return apierr.JSONInvalidParam(c)
	}
	if h.clipRepo == nil {
		return c.JSON(http.StatusOK, []any{})
	}
	// sinceDate / untilDate を ID のカーソルに正規化 (#1166)。
	cursorSince, cursorUntil, cursorOK := id.NormalizeCursorIDFirst(h.idGen, req.SinceID, req.UntilID, req.SinceDate.Int64Ptr(), req.UntilDate.Int64Ptr())
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}
	req.SinceID, req.UntilID = cursorSince, cursorUntil
	viewer := middleware.GetUser(c)
	// upstream clips.ts:54 は viewer に関係なく公開 clip のみ返す (clip.isPublic=true)。
	// owner の非公開 clip は i/clips 等で取得する設計 (#1784)。
	// offset は本家の paramDef に無いので、本家と同じく読まない (#3837)。
	rows, err := h.clipRepo.ListPublicByUser(req.UserID, req.SinceID, req.UntilID, limit, 0)
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	// clip の owner は全行で同一 (req.UserID) なので 1 回だけ lookup して
	// PackClip の user フィールドに使う。misskey_dart の Clip.fromJson は
	// user を非null Map として要求するため owner なしでは落ちる (#1237)。
	var owner *model.User
	if h.userRepo != nil {
		if owner, err = h.userRepo.FindByID(req.UserID); err != nil && !repository.IsNotFound(err) {
			// 持ち主の欠けたクリップを返さない (#4676)。
			slog.Error("users/clips: load owner failed", "userId", req.UserID, "err", err)
			return apierr.JSONInternalError(c)
		}
	}
	// rows はどれも req.UserID の clip なので、notesCount は本人の閲覧時だけ出る。
	var countNotes clipextras.CountNotes
	if h.clipNoteRepo != nil {
		countNotes = h.clipNoteRepo.CountByClips
	}
	extrasOf := clipextras.Load(rows, viewer, countNotes, h.clipFavoriteRepo)
	out := make([]map[string]any, 0, len(rows))
	for _, cl := range rows {
		out = append(out, h.entityPacker.PackClip(cl, h.idGen, owner, extrasOf(cl)))
	}
	return c.JSON(http.StatusOK, out)
}

// Flashs handles POST /api/users/flashs.
//
// frontend Paginator (cursor mode) は untilId / sinceId を forward する (#493)。
func (h *Handler) Flashs(c *echo.Context) error {
	var req struct {
		UserID    string     `json:"userId"`
		Limit     *jsnum.Int `json:"limit"`
		SinceID   string     `json:"sinceId"`
		UntilID   string     `json:"untilId"`
		SinceDate *jsnum.Int `json:"sinceDate"`
		UntilDate *jsnum.Int `json:"untilDate"`
	}
	if err := c.Bind(&req); err != nil || req.UserID == "" {
		return apierr.JSONInvalidParam(c)
	}
	limit, limitOK := pagination.ResolveLimit(req.Limit.IntPtr(), 10, 100)
	if !limitOK {
		return apierr.JSONInvalidParam(c)
	}
	if h.flashRepo == nil {
		return c.JSON(http.StatusOK, []any{})
	}
	// sinceDate / untilDate を ID のカーソルに正規化 (#1166)。
	cursorSince, cursorUntil, cursorOK := id.NormalizeCursorIDFirst(h.idGen, req.SinceID, req.UntilID, req.SinceDate.Int64Ptr(), req.UntilDate.Int64Ptr())
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}
	req.SinceID, req.UntilID = cursorSince, cursorUntil
	// upstream flashs.ts:54 は viewer に関係なく公開 flash のみ返す
	// (visibility='public')。owner の非公開 flash は i/* 系で取得する設計 (#1784)。
	// offset は本家の paramDef に無いので、本家と同じく読まない (#3837)。
	rows, err := h.flashRepo.ListPublicByUser(req.UserID, req.SinceID, req.UntilID, limit, 0)
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	// flash/* endpoint と shape を揃える: createdAt / updatedAt は
	// ISO 8601 (.000Z) 固定、user (UserLite) を embed する (#520 review)。
	// 全 row が同一 user (= req.UserID) なので fetch は 1 回で済む。
	const tsFormat = "2006-01-02T15:04:05.000Z"
	var packedUser any
	bundle, err := h.userService.ShowByID(req.UserID)
	if err != nil && !errors.Is(err, coreuser.ErrUserNotFound) {
		// 作者の欠けた Play を返さない (#4676)。
		slog.Error("users/flashs: load author failed", "userId", req.UserID, "err", err)
		return apierr.JSONInternalError(c)
	}
	if err == nil && bundle != nil {
		packedUser = h.entityPacker.PackUserLite(bundle.User)
	}
	out := make([]map[string]any, 0, len(rows))
	for _, f := range rows {
		createdAt := ""
		if t, err := h.idGen.ParseTime(f.ID); err == nil {
			createdAt = t.UTC().Format(tsFormat)
		}
		entry := map[string]any{
			"id":         f.ID,
			"createdAt":  createdAt,
			"updatedAt":  f.UpdatedAt.UTC().Format(tsFormat),
			"title":      f.Title,
			"summary":    f.Summary,
			"userId":     f.UserID,
			"script":     f.Script,
			"likedCount": f.LikedCount,
			"visibility": f.Visibility,
		}
		if packedUser != nil {
			entry["user"] = packedUser
		}
		out = append(out, entry)
	}
	return c.JSON(http.StatusOK, out)
}

// GalleryPosts handles POST /api/users/gallery/posts.
//
// frontend Paginator (cursor mode) は untilId / sinceId を forward する (#493)。
func (h *Handler) GalleryPosts(c *echo.Context) error {
	var req struct {
		UserID    string     `json:"userId"`
		Limit     *jsnum.Int `json:"limit"`
		SinceID   string     `json:"sinceId"`
		UntilID   string     `json:"untilId"`
		SinceDate *jsnum.Int `json:"sinceDate"`
		UntilDate *jsnum.Int `json:"untilDate"`
	}
	if err := c.Bind(&req); err != nil || req.UserID == "" {
		return apierr.JSONInvalidParam(c)
	}
	limit, limitOK := pagination.ResolveLimit(req.Limit.IntPtr(), 10, 100)
	if !limitOK {
		return apierr.JSONInvalidParam(c)
	}
	if h.galleryRepo == nil {
		return c.JSON(http.StatusOK, []any{})
	}
	// sinceDate / untilDate を ID のカーソルに正規化 (#1166)。
	cursorSince, cursorUntil, cursorOK := id.NormalizeCursorIDFirst(h.idGen, req.SinceID, req.UntilID, req.SinceDate.Int64Ptr(), req.UntilDate.Int64Ptr())
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}
	req.SinceID, req.UntilID = cursorSince, cursorUntil
	// offset は本家の paramDef に無いので、本家と同じく読まない (#3837)。
	rows, err := h.galleryRepo.ListByUser(req.UserID, req.SinceID, req.UntilID, limit, 0)
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	viewer := middleware.GetUser(c)
	// 退会したローカルの利用者の投稿は、モデレーター以外には返さない (#4385)。
	// 行は 1 人分なので、先頭の行の著者で判定する。
	if len(rows) > 0 && h.hidesDeletedUser(viewer, rows[0].User) {
		return c.JSON(http.StatusOK, []any{})
	}
	// GalleryPost に visibility 概念はなく常に公開扱い。
	// updatedAt / createdAt は i/gallery/posts と format を揃える (#520 review)。
	// galleryRepo.ListByUser が Preload("User") を行うので g.User を読んで
	// user (UserLite) を embed できる。i/gallery/posts と同 shape。
	const tsFormat = "2006-01-02T15:04:05.000Z"
	filesOf, err := h.galleryFileResolver(rows)
	if err != nil {
		slog.Error("users/gallery/posts: load files failed", "userId", req.UserID, "err", err)
		return apierr.JSONInternalError(c)
	}
	// 認証 viewer がいれば isLiked を解決する (upstream は me==null で undefined)。
	var liked map[string]bool
	if viewer != nil {
		liked = h.likedGalleryPosts(viewer.ID, rows)
	}
	out := make([]map[string]any, 0, len(rows))
	for _, g := range rows {
		createdAt := ""
		if t, err := h.idGen.ParseTime(g.ID); err == nil {
			createdAt = t.UTC().Format(tsFormat)
		}
		entry := map[string]any{
			"id":          g.ID,
			"createdAt":   createdAt,
			"updatedAt":   g.UpdatedAt.UTC().Format(tsFormat),
			"userId":      g.UserID,
			"title":       g.Title,
			"description": g.Description,
			"fileIds":     []string(g.FileIDs),
			"isSensitive": g.IsSensitive,
			"likedCount":  g.LikedCount,
			// fileIds から DriveFile を解決する (#1555、i/gallery/posts と同じ)。
			"files": filesOf(g.FileIDs),
		}
		// upstream GalleryPostEntityService.ts:56 は tags を length>0 のときのみ
		// 出力する (空なら undefined で省略)。空配列を "tags":[] として出さない
		// よう揃える (#1766)。
		if len(g.Tags) > 0 {
			entry["tags"] = []string(g.Tags)
		}
		if viewer != nil {
			entry["isLiked"] = liked[g.ID]
		}
		if g.User != nil {
			entry["user"] = h.entityPacker.PackUserLite(g.User)
		}
		out = append(out, entry)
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

// Pages handles POST /api/users/pages.
//
// frontend Paginator (cursor mode) は untilId / sinceId を forward する (#493)。
// upstream PageEntityService.pack 同様 `user` (UserLite) を含む full Page entity
// shape で返す (#1134)。旧 inline map 6 field では frontend MkPagePreview の
// `page.user.username` template が落ちて list が空になる drop-in regression
// を起こしていた。
func (h *Handler) Pages(c *echo.Context) error {
	var req struct {
		UserID    string     `json:"userId"`
		Limit     *jsnum.Int `json:"limit"`
		SinceID   string     `json:"sinceId"`
		UntilID   string     `json:"untilId"`
		SinceDate *jsnum.Int `json:"sinceDate"`
		UntilDate *jsnum.Int `json:"untilDate"`
	}
	if err := c.Bind(&req); err != nil || req.UserID == "" {
		return apierr.JSONInvalidParam(c)
	}
	limit, limitOK := pagination.ResolveLimit(req.Limit.IntPtr(), 10, 100)
	if !limitOK {
		return apierr.JSONInvalidParam(c)
	}
	if h.pageRepo == nil {
		return c.JSON(http.StatusOK, []any{})
	}
	// sinceDate / untilDate を ID のカーソルに正規化 (#1166)。
	cursorSince, cursorUntil, cursorOK := id.NormalizeCursorIDFirst(h.idGen, req.SinceID, req.UntilID, req.SinceDate.Int64Ptr(), req.UntilDate.Int64Ptr())
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}
	req.SinceID, req.UntilID = cursorSince, cursorUntil
	// upstream pages.ts:54 は viewer に関係なく公開 page のみ返す
	// (visibility='public')。owner の非公開 page は i/pages 等で取得する設計 (#1784)。
	// offset は本家の paramDef に無いので、本家と同じく読まない (#3837)。
	rows, err := h.pageRepo.ListPublicByUser(req.UserID, req.SinceID, req.UntilID, limit, 0)
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	// owner は req.UserID で全 row 同一なので 1 度だけ fetch して全 row に attach。
	// 利用者が居なければ empty list を返す (= upstream は user が居ない row を
	// skip するため、最終結果は同等)。
	owner, oerr := h.userService.ShowByID(req.UserID)
	if oerr != nil && !errors.Is(oerr, coreuser.ErrUserNotFound) {
		// **DB の障害を空の一覧にしない** (#4666)。
		slog.Error("users/pages: load owner failed", "userId", req.UserID, "err", oerr)
		return apierr.JSONInternalError(c)
	}
	if oerr != nil || owner == nil || owner.User == nil {
		return c.JSON(http.StatusOK, []any{})
	}
	// 退会したローカルの利用者の Page は、モデレーター以外には返さない (#4385)。
	if h.hidesDeletedUser(middleware.GetUser(c), owner.User) {
		return c.JSON(http.StatusOK, []any{})
	}
	out := make([]map[string]any, 0, len(rows))
	for _, p := range rows {
		// content の image block / eyeCatchingImageId から drive file を解決する
		// (#1662)。driveFileRepo 未配線なら default ([] / null)。page list なので
		// per-page lookup (N+1) だが list は小さい前提で許容する。
		attachedFiles, eyeCatchingImage := h.entityPacker.ResolvePageDriveFiles(p, h.driveFileRepo, h.idGen)
		out = append(out, h.entityPacker.PackPageWithContext(p, entity.PackPageContext{
			IDGen:            h.idGen,
			Owner:            owner.User,
			EyeCatchingImage: eyeCatchingImage,
			AttachedFiles:    attachedFiles,
		}))
	}
	return c.JSON(http.StatusOK, out)
}

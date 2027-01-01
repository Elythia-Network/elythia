// Package clips provides /api/clips/* endpoints.
package clips

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/api/clipextras"
	"github.com/elythia-network/elythia/internal/api/jsnum"
	"github.com/elythia-network/elythia/internal/api/notehide"
	"github.com/elythia-network/elythia/internal/api/pagination"
	coreclip "github.com/elythia-network/elythia/internal/core/clip"
	corenote "github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/core/notesfilter"
	"github.com/elythia-network/elythia/internal/core/ugcvisibility"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/colfit"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/server/middleware"
	"github.com/labstack/echo/v5"
)

// Handler handles clip-related API endpoints.
type Handler struct {
	// relationCache は閲覧者のミュート・ブロックの一覧を要求をまたいで持つ
	// (#3607)。nil なら repository から読む。
	relationCache *repository.RelationCache
	svc           *coreclip.Service
	idGen         id.Generator
	favoriteRepo  ClipFavoriteRepository
	instanceRepo  repository.InstanceRepository
	emojiRepo     repository.EmojiRepository
	bufReader     entity.BufferedReactionsReader
	fieldRes      *entity.NoteFieldResolver
	// userRepo は clips/notes 経由で他人の clip を閲覧する際の hardMutedWords
	// filter (#787) のために viewer profile を引く。未配線時は filter skip。
	userRepo repository.UserRepository
	// queryService は clips/add-note の visibility gate (#1456) で
	// RequireVisible を呼ぶための note.QueryService。未配線時は fail-closed
	// で 404 NO_SUCH_NOTE を返し、visibility 未検証の note を絶対に clip に
	// 永続化しない (#1455 favorites/create と同形)。
	queryService *corenote.QueryService
	// mutingRepo / blockingRepo は clips/notes の muted-user / blocked-user
	// filter (#1562、upstream generateMutedUserQueryForNotes 等) に使う。
	// 未配線時は該当次元の filter を skip する。
	mutingRepo   repository.MutingRepository
	blockingRepo repository.BlockingRepository
	// metaRepo は clips/notes の blocked-host filter (#1562、upstream
	// generateBlockedHostQueryForNote) で meta.blockedHosts を引く。
	metaRepo repository.MetaRepository
	// noteRepo は clips/notes の renote 入れ子 mute/block 検査 (#1630) で
	// renote 先行を batch fetch する。未配線時は入れ子検査 skip。
	noteRepo repository.NoteRepository
	// materializer はリレー由来で DB に無いノートを昇格させる (#2332)。
	materializer NoteMaterializer
	// ugcVisibilityFn は meta.ugcVisibilityForVisitor の live lookup。
	// clips/notes の匿名 visitor への gate に使う。
	ugcVisibilityFn func() string
	// noteHider は閲覧者が見てはいけない投稿の中身を隠す (#3786)。未配線だと
	// 匿名の閲覧者への ugcVisibilityForVisitor が効かないので、NewHandler の
	// 必須の引数で受ける (#3817)。
	noteHider *notehide.Hider
	// entityPacker は投稿を包むときの依存 (role 由来の値、メディアのプロキシ等) を
	// 持つ (#3790)。組み立てで渡す。
	entityPacker *entity.Packer
}

// visitorHidesAllNotes reports whether ugcVisibilityForVisitor = none hides
// every note from viewer. Mirrors upstream generateVisibilityQuery's
// `me == null && ugcVisibilityForVisitor === 'none'` → `1=0`.
func (h *Handler) visitorHidesAllNotes(viewer *model.User) bool {
	return viewer == nil && h.ugcVisibilityFn != nil && ugcvisibility.HidesAll(h.ugcVisibilityFn())
}

// SetNoteRepo wires a NoteRepository used by the clips/notes renote-nested
// mute/block check (#1630).
func (h *Handler) SetNoteRepo(r repository.NoteRepository) {
	h.noteRepo = r
}

// blockedHosts returns meta.blockedHosts, or nil when the meta repo is not
// wired. Fetch error は fail-closed にするため caller へ返す (#1544 と同方針)。
func (h *Handler) blockedHosts() ([]string, error) {
	if h.metaRepo == nil {
		return nil, nil
	}
	meta, err := h.metaRepo.Fetch()
	if err != nil {
		return nil, err
	}
	if meta == nil {
		return nil, nil
	}
	return meta.BlockedHosts, nil
}

// SetUserRepo wires a UserRepository so clips/notes filters out notes that
// match the viewer's hardMutedWords (#787).
func (h *Handler) SetUserRepo(r repository.UserRepository) {
	h.userRepo = r
}

// SetNoteFieldResolver wires the shared resolver that fills Files /
// MyReaction / Channel on packed notes (#426)。
func (h *Handler) SetNoteFieldResolver(r *entity.NoteFieldResolver) {
	h.fieldRes = r
}

// SetInstanceRepo attaches an InstanceRepository so clips/notes populates
// UserLite.Instance for remote users (#277).
func (h *Handler) SetInstanceRepo(r repository.InstanceRepository) {
	h.instanceRepo = r
}

func (h *Handler) instanceLookup() entity.InstanceLookup {
	if h.instanceRepo == nil {
		return nil
	}
	return h.instanceRepo
}

// SetEmojiRepo attaches an EmojiRepository so custom emoji shortcodes in
// note text and user displayNames get resolved to URLs.
func (h *Handler) SetEmojiRepo(r repository.EmojiRepository) {
	h.emojiRepo = r
}

// SetReactionReader wires a BufferedReactionsReader so PackNote / PackNotes
// can merge in-flight buffered reaction deltas (#647)。
func (h *Handler) SetReactionReader(r entity.BufferedReactionsReader) {
	h.bufReader = r
}

func (h *Handler) reactionReader() entity.BufferedReactionsReader {
	return h.bufReader
}

func (h *Handler) emojiLookup() entity.EmojiLookup {
	if h.emojiRepo == nil {
		return nil
	}
	return h.emojiRepo
}

// SetQueryService wires a note.QueryService used by AddNote to enforce
// note visibility (#1456). When unwired, AddNote fails closed with 404
// NO_SUCH_NOTE so that a clip never ends up referencing a note whose
// visibility the viewer is not entitled to.
func (h *Handler) SetQueryService(qs *corenote.QueryService) {
	h.queryService = qs
}

// NewHandler creates a new clips Handler.
// noteHider applies the per-viewer hideNote gate to the notes this handler
// packs (#3786) and entityPacker is the Packer it packs entities with (#3790).
// metaRepo backs the clips/notes blocked-host filter (#1562). ugcVisibilityFn
// is a live lookup of meta.ugcVisibilityForVisitor, read on every request so
// that changing the setting takes effect without a restart. mutingRepo and
// blockingRepo back the clips/notes muted-user / blocked-user filters (#1562).
func NewHandler(
	svc *coreclip.Service,
	idGen id.Generator,
	noteHider *notehide.Hider,
	entityPacker *entity.Packer,
	metaRepo repository.MetaRepository,
	ugcVisibilityFn func() string,
	mutingRepo repository.MutingRepository,
	blockingRepo repository.BlockingRepository,
) *Handler {
	return &Handler{
		svc:             svc,
		idGen:           idGen,
		noteHider:       noteHider,
		entityPacker:    entityPacker,
		metaRepo:        metaRepo,
		ugcVisibilityFn: ugcVisibilityFn,
		mutingRepo:      mutingRepo,
		blockingRepo:    blockingRepo,
	}
}

// CreateRequest is the request body for clips/create.
type CreateRequest struct {
	Name        string  `json:"name"`
	Description *string `json:"description"`
	IsPublic    bool    `json:"isPublic"`
}

// upstream paramDef の長さ制約 (clips/create.ts / update.ts)。ajv の既定
// (unicode: true) は code point を数えるので、rune 数で数える今の形が本家と
// 一致する (#3742)。
const (
	clipNameMaxLength        = 100
	clipDescriptionMaxLength = 2048
)

// validateClipParams checks name (1..100) / description (≤2048) length and
// normalizes an empty description to null (upstream `ps.description || null`)。
// name が nil の場合 (update の未指定) は検査しない。
func validateClipParams(name *string, description **string) bool {
	if name != nil {
		// NUL と不正な UTF-8 は保存できない (SQLSTATE 22021 で 500 になっていた)。
		if n := len([]rune(*name)); n < 1 || n > clipNameMaxLength || !colfit.Storable(*name) {
			return false
		}
	}
	if description != nil && *description != nil {
		if *(*description) == "" {
			// 空文字は null に正規化して保存する (#1562)
			*description = nil
		} else if !colfit.Fits(**description, clipDescriptionMaxLength) {
			return false
		}
	}
	return true
}

// Create handles POST /api/clips/create.
func (h *Handler) Create(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req CreateRequest
	if err := c.Bind(&req); err != nil || req.Name == "" {
		return apierr.JSONInvalidParam(c)
	}
	if !validateClipParams(&req.Name, &req.Description) {
		return apierr.JSONInvalidParam(c)
	}
	cl, err := h.svc.Create(coreclip.CreateInput{
		OwnerID:     user.ID,
		Name:        req.Name,
		Description: req.Description,
		IsPublic:    req.IsPublic,
	})
	if err != nil {
		if errors.Is(err, coreclip.ErrTooManyClips) {
			return apierr.JSONTooManyClips(c)
		}
		return apierr.JSONInternalError(c)
	}
	return c.JSON(http.StatusOK, h.writtenClipToMap(cl, user))
}

// ShowRequest is the request body for clips/show.
type ShowRequest struct {
	ClipID string `json:"clipId"`
}

// Show handles POST /api/clips/show.
func (h *Handler) Show(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req ShowRequest
	if err := c.Bind(&req); err != nil || req.ClipID == "" {
		return apierr.JSONInvalidParam(c)
	}
	requesterID := ""
	if user != nil {
		requesterID = user.ID
	}
	// 非公開 clip を他人/匿名が見た場合も service が ErrClipNotFound を返す
	// ので、missing と同一の NO_SUCH_CLIP 404 になり存在が秘匿される (#1562、
	// upstream show.ts と同じ enumeration oracle 封じ)。
	cl, err := h.svc.Show(requesterID, req.ClipID)
	if err != nil {
		if !errors.Is(err, coreclip.ErrClipNotFound) {
			// **DBの障害をnot-foundに丸めない** (#4577)。
			return apierr.JSONInternalError(c)
		}
		return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_CLIP", "No such clip.", "c3c5fe33-d62c-44d2-9ea5-d997703f5c20"))
	}
	packed, err := h.clipToMap(cl, user)
	if err != nil {
		slog.Error("clips/show: pack failed", "clipId", cl.ID, "err", err)
		return apierr.JSONInternalError(c)
	}
	return c.JSON(http.StatusOK, packed)
}

// ShowForVisitor returns what clips/show returns to a signed-out visitor, and
// false whenever clips/show would answer with an error instead.
//
// クリップのページの HTML に埋める中身 (misskey_clientCtx、#4271) はこれだけを
// 通す。clips/show と同じく service の Show で公開かどうかを判定してから包む。
func (h *Handler) ShowForVisitor(clipID string) (map[string]any, bool) {
	if clipID == "" {
		return nil, false
	}
	cl, err := h.svc.Show("", clipID)
	if err != nil {
		return nil, false
	}
	packed, err := h.clipToMap(cl, nil)
	return packed, err == nil
}

// UpdateRequest is the request body for clips/update.
type UpdateRequest struct {
	ClipID string `json:"clipId"`
	// upstream paramDef の name は `{type:'string', minLength:1}` で nullable
	// ではない。`name: null` は型違反なので 400 にする必要があり、省略 (不変)
	// と区別するため RawMessage で受ける。
	Name        json.RawMessage `json:"name"`
	Description *string         `json:"description"`
	IsPublic    *bool           `json:"isPublic"`
}

// Update handles POST /api/clips/update.
func (h *Handler) Update(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req UpdateRequest
	if err := c.Bind(&req); err != nil || req.ClipID == "" {
		return apierr.JSONInvalidParam(c)
	}
	// upstream update.ts は `ps.description || null` を常に ClipService に渡す
	// ため、description 未指定 (undefined) でも NULL にクリアされる。mk-go も
	// 常に Description を更新対象にする (#1562)。
	// name: キー省略なら不変、null は型違反で 400、文字列なら更新。
	var name *string
	if len(req.Name) > 0 {
		if string(req.Name) == "null" {
			return apierr.JSONInvalidParam(c)
		}
		var v string
		if err := json.Unmarshal(req.Name, &v); err != nil {
			return apierr.JSONInvalidParam(c)
		}
		name = &v
	}
	desc := req.Description
	in := coreclip.UpdateInput{
		Name:        name,
		Description: &desc,
		IsPublic:    req.IsPublic,
	}
	// name 長 / description 長の検証と空 description の null 正規化 (#1562)
	if !validateClipParams(name, in.Description) {
		return apierr.JSONInvalidParam(c)
	}
	cl, err := h.svc.Update(user.ID, req.ClipID, in)
	if err != nil {
		switch {
		case errors.Is(err, coreclip.ErrClipNotFound):
			return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_CLIP", "No such clip.", "b4d92d70-b216-46fa-9a3f-a8c811699257"))
		case errors.Is(err, coreclip.ErrClipNameRequired):
			return apierr.JSONInvalidParam(c)
		}
		return apierr.JSONInternalError(c)
	}
	return c.JSON(http.StatusOK, h.writtenClipToMap(cl, user))
}

// DeleteRequest is the request body for clips/delete.
type DeleteRequest struct {
	ClipID string `json:"clipId"`
}

// Delete handles POST /api/clips/delete.
func (h *Handler) Delete(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req DeleteRequest
	if err := c.Bind(&req); err != nil || req.ClipID == "" {
		return apierr.JSONInvalidParam(c)
	}
	if err := h.svc.Delete(user.ID, req.ClipID); err != nil {
		switch {
		case errors.Is(err, coreclip.ErrClipNotFound):
			return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_CLIP", "No such clip.", "70ca08ba-6865-4630-b6fb-8494759aa754"))
		}
		return apierr.JSONInternalError(c)
	}
	return c.NoContent(http.StatusNoContent)
}

// ListRequest is the request body for clips/list.
type ListRequest struct {
	Limit     *jsnum.Int `json:"limit"`
	SinceID   string     `json:"sinceId"`
	UntilID   string     `json:"untilId"`
	SinceDate *jsnum.Int `json:"sinceDate"`
	UntilDate *jsnum.Int `json:"untilDate"`
}

// List handles POST /api/clips/list.
//
// frontend Paginator は cursor mode (untilId / sinceId) で叩いてくる。
// offset は本家の paramDef に無いので、本家と同じく読まない (#3742)。
func (h *Handler) List(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req ListRequest
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	// sinceDate / untilDate を ID のカーソルに正規化 (#1166)。
	sinceID, untilID, cursorOK := id.NormalizeCursorIDFirst(h.idGen, req.SinceID, req.UntilID, req.SinceDate.Int64Ptr(), req.UntilDate.Int64Ptr())
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}
	limit, limitOK := pagination.ResolveLimit(req.Limit.IntPtr(), 10, 100)
	if !limitOK {
		return apierr.JSONInvalidParam(c)
	}
	rows, err := h.svc.ListByUser(user.ID, sinceID, untilID, limit, 0)
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	packed, err := h.clipsToMaps(rows, user)
	if err != nil {
		slog.Error("clips/list: pack failed", "userId", user.ID, "err", err)
		return apierr.JSONInternalError(c)
	}
	return c.JSON(http.StatusOK, packed)
}

// AddNoteRequest is the request body for clips/add-note.
type AddNoteRequest struct {
	ClipID string `json:"clipId"`
	NoteID string `json:"noteId"`
}

// AddNote handles POST /api/clips/add-note.
func (h *Handler) AddNote(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req AddNoteRequest
	if err := c.Bind(&req); err != nil || req.ClipID == "" || req.NoteID == "" {
		return apierr.JSONInvalidParam(c)
	}
	// upstream ClipService.addNote は clip の所有者と件数上限だけを見て、note の
	// 可視性は検証しない。クリップは「あとで見る」リストで、可視性は読み取り時に
	// 評価される (mk-go も ListByClipVisible で push-down 済み #1418)。追加時に
	// 弾くと「今は見えないノートをクリップしておいて、フォロー後に読む」という
	// upstream で成立する使い方が壊れる。
	//
	// #1456 は「追加の可否で note の存在を探れる」ことを塞ぐ硬化だったが、
	// upstream 自身が「存在する ID → 204 / 存在しない ID → NO_SUCH_NOTE」で
	// 同じ oracle を持つので、ここだけ塞いでも実効が薄い。
	// リモート note が DB に無ければ取り込んでおく。取り込めなければ下の
	// AddNote が FK 相当のエラーで NO_SUCH_NOTE を返す。
	if h.queryService != nil {
		if _, verr := h.queryService.RequireVisible(user, req.NoteID); verr != nil {
			// 退会したローカルの利用者のノートは、無いノートと同じに扱う (#4385)。
			if errors.Is(verr, corenote.ErrNoteAuthorDeleted) {
				return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_NOTE", "No such note.", "fc8c0b49-c7a3-4664-a0a6-b418d386bb8b"))
			}
			h.materializeIfMissing(req.NoteID, verr)
		}
	}
	if err := h.svc.AddNote(user.ID, req.ClipID, req.NoteID); err != nil {
		switch {
		case errors.Is(err, coreclip.ErrClipNotFound):
			return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_CLIP", "No such clip.", "d6e76cc0-a1b5-4c7c-a287-73fa9c716dcf"))
		case errors.Is(err, coreclip.ErrNoteNotFound):
			return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_NOTE", "No such note.", "fc8c0b49-c7a3-4664-a0a6-b418d386bb8b"))
		case errors.Is(err, coreclip.ErrAlreadyClipped):
			return c.JSON(http.StatusBadRequest, apierr.Error("ALREADY_CLIPPED", "The note has already been clipped.", "734806c4-542c-463a-9311-15c512803965"))
		case errors.Is(err, coreclip.ErrTooManyClipNotes):
			return apierr.JSONTooManyClipNotes(c)
		}
		return apierr.JSONInternalError(c)
	}
	return c.NoContent(http.StatusNoContent)
}

// RemoveNoteRequest is the request body for clips/remove-note.
type RemoveNoteRequest struct {
	ClipID string `json:"clipId"`
	NoteID string `json:"noteId"`
}

// RemoveNote handles POST /api/clips/remove-note.
func (h *Handler) RemoveNote(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req RemoveNoteRequest
	if err := c.Bind(&req); err != nil || req.ClipID == "" || req.NoteID == "" {
		return apierr.JSONInvalidParam(c)
	}
	if err := h.svc.RemoveNote(user.ID, req.ClipID, req.NoteID); err != nil {
		switch {
		case errors.Is(err, coreclip.ErrClipNotFound):
			return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_CLIP", "No such clip.", "b80525c6-97f7-49d7-a42d-ebccd49cfd52"))
		case errors.Is(err, coreclip.ErrNoteNotFound):
			// upstream 2026.10.0 の remove-note は、note が無い場合も clip に
			// 入っていない場合も NO_SUCH_NOTE を返す (4682d44cae)。
			return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_NOTE", "No such note.", "aff017de-190e-434b-893e-33a9ff5049d8"))
		}
		return apierr.JSONInternalError(c)
	}
	return c.NoContent(http.StatusNoContent)
}

// NotesRequest is the request body for clips/notes.
type NotesRequest struct {
	ClipID    string     `json:"clipId"`
	UntilID   string     `json:"untilId"`
	SinceID   string     `json:"sinceId"`
	SinceDate *jsnum.Int `json:"sinceDate"`
	UntilDate *jsnum.Int `json:"untilDate"`
	Limit     *jsnum.Int `json:"limit"`
	Search    *string    `json:"search"`
}

// clipNotesSearchMaxLength は upstream clips/notes paramDef の search
// maxLength。minLength は 1 (空文字は 400)。
const clipNotesSearchMaxLength = 100

// clipSearchRefillSize and clipSearchMaxRefills bound how far clips/notes reads
// on when a search page is short after its filters.
//
// ロールのポリシー noteEachClipsLimit の既定 (200 件) のクリップなら、終わりまで
// 読み切れる量にしてある。途中で打ち切ると、後ろに残っている見えるノートを
// 返せない。
const (
	clipSearchRefillSize = 100
	clipSearchMaxRefills = 5
)

// Notes handles POST /api/clips/notes.
func (h *Handler) Notes(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req NotesRequest
	if err := c.Bind(&req); err != nil || req.ClipID == "" {
		return apierr.JSONInvalidParam(c)
	}
	// search は nullable (null = 未指定)。指定時は 1..100 を強制 (upstream
	// paramDef minLength 1 / maxLength 100、#1562)。
	search := ""
	if req.Search != nil {
		if n := len([]rune(*req.Search)); n < 1 || n > clipNotesSearchMaxLength {
			return apierr.JSONInvalidParam(c)
		}
		search = *req.Search
	}
	requesterID := ""
	if user != nil {
		requesterID = user.ID
	}
	// sinceDate / untilDate を ID のカーソルに正規化 (#1166)。
	sinceID, untilID, cursorOK := id.NormalizeCursorIDFirst(h.idGen, req.SinceID, req.UntilID, req.SinceDate.Int64Ptr(), req.UntilDate.Int64Ptr())
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}
	limit, limitOK := pagination.ResolveLimit(req.Limit.IntPtr(), 10, 100)
	if !limitOK {
		return apierr.JSONInvalidParam(c)
	}
	notes, err := h.svc.Notes(requesterID, req.ClipID, untilID, sinceID, limit, search)
	if err != nil {
		// 非公開 clip の他人/匿名閲覧は missing と同じ ErrClipNotFound →
		// NO_SUCH_CLIP 404 (存在秘匿、#1562)。
		if errors.Is(err, coreclip.ErrClipNotFound) {
			return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_CLIP", "No such clip.", "1d7645e6-2b6d-4635-b0fe-fe22b0e72e00"))
		}
		return apierr.JSONInternalError(c)
	}
	// upstream clips/notes.ts の generateVisibilityQuery は匿名 visitor かつ
	// ugcVisibilityForVisitor='none' のとき 1=0 になる。NO_SUCH_CLIP は query
	// より前に投げるので、clip の検査を通した後で空を返す。
	if h.visitorHidesAllNotes(user) {
		return c.JSON(http.StatusOK, []any{})
	}
	// visibility は clip service の ListByClipVisible で push down 済み (#1418
	// review)。muted-user / blocked-user / blocked-host / hardMutedWords を
	// post-fetch で適用する (#1562。antennas / roles の #1544 と同形のため
	// LIMIT 後適用 = ページ過少充填はあり得る)。channel mute は upstream
	// clips/notes が適用しないため渡さない。upstream が併せ持つ
	// muted-instances と renote 入れ子変種 (renote の reply/renote author) も
	// 適用する (#1630。入れ子は h.noteRepo が要り、#3818 まで本番で未配線だった)。
	mbSets, err := notesfilter.LoadMuteBlockSetsCached(h.relationCache, user, h.mutingRepo, h.blockingRepo, nil, h.userRepo)
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	blockedHosts, err := h.blockedHosts()
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	// 本文の検索は、閲覧者が本文を読めるノートだけを対象にする (notes/search と
	// 同じ)。除くのは LIMIT の後なので、足りない分は続きを取って
	// 埋める。空のページを返すと、クライアントは続きを読むのをやめる。
	// 空白だけの search は検索語が無いのと同じ (全件が返る) なので、除かない。
	searching := strings.TrimSpace(search) != ""
	ascending := sinceID != "" && untilID == ""
	out := []any{}
	pageLimit := limit
	for refill := 0; ; refill++ {
		// 絞り込みは notes を詰め直しうるので、続きの起点は先に覚えておく。
		fetched, lastID := len(notes), ""
		if fetched > 0 {
			lastID = notes[fetched-1].ID
		}
		entities, err := h.packClipNotes(c.Request().Context(), user, notes, mbSets, blockedHosts)
		if err != nil {
			return apierr.JSONInternalError(c)
		}
		for _, pn := range entities {
			if searching && pn.IsHidden {
				continue
			}
			if out = append(out, pn); len(out) == limit {
				break
			}
		}
		if !searching || len(out) == limit || fetched < pageLimit || refill == clipSearchMaxRefills {
			break
		}
		if ascending {
			sinceID = lastID
		} else {
			untilID = lastID
		}
		pageLimit = clipSearchRefillSize
		if notes, err = h.svc.Notes(requesterID, req.ClipID, untilID, sinceID, pageLimit, search); err != nil {
			if errors.Is(err, coreclip.ErrClipNotFound) {
				// 読んでいる間にクリップが消えた。集めた分だけを返す。
				break
			}
			return apierr.JSONInternalError(c)
		}
	}
	return c.JSON(http.StatusOK, out)
}

// packClipNotes applies the post-fetch filters of clips/notes and packs the
// notes that remain for the viewer.
func (h *Handler) packClipNotes(ctx context.Context, viewer *model.User, notes []*model.Note, mbSets notesfilter.MuteBlockSets, blockedHosts []string) ([]entity.NoteEntity, error) {
	notes, err := notesfilter.ApplyMuteBlockChannel(notes, mbSets, h.noteRepo)
	if err != nil {
		return nil, err
	}
	notes = notesfilter.ApplyBlockedHosts(notes, blockedHosts)
	// 退会したローカルの利用者のノート (#3207 で行もノートも残る) は出さない。
	// 物理削除なら clip_note ごと消えていた行なので、閲覧者を問わず落とす。
	notes = notesfilter.ApplyDeletedLocalAuthors(notes)
	notes = notesfilter.ApplyHardMute(h.userRepo, viewer, notes, h.idGen)
	entities := h.entityPacker.PackNotes(ctx, notes, h.idGen, h.instanceLookup(), h.emojiLookup(), h.reactionReader())
	h.fieldRes.Apply(entities, viewer)
	h.noteHider.HideEmbeds(viewer, entities)
	return entities, nil
}

// clipToMap packs a clip into the misskey_dart-compatible shape via
// (*entity.Packer).PackClip. owner (clip の所有ユーザー) を userRepo から解決して user
// field を埋める。misskey_dart の Clip.fromJson は createdAt / user /
// favoritedCount を非null必須とするため、旧 ad-hoc map では落ちていた (#1245)。
// viewer は favoritedCount / isFavorited / notesCount の出し分けに使う (#1562)。
//
// See clipsToMaps for the error.
func (h *Handler) clipToMap(cl *model.Clip, viewer *model.User) (map[string]any, error) {
	packed, err := h.clipsToMaps([]*model.Clip{cl}, viewer)
	return packed[0], err
}

// writtenClipToMap packs a clip that was just saved. 保存は済んでいるので、所有者を
// 読めなくても失敗にしない。500 を返すと、やり直しで同じクリップが増える。
func (h *Handler) writtenClipToMap(cl *model.Clip, viewer *model.User) map[string]any {
	packed, err := h.clipToMap(cl, viewer)
	if err != nil {
		slog.Warn("clips: packed the saved clip without its owner", "clipId", cl.ID, "err", err)
	}
	return packed
}

// clipsToMaps is clipToMap for a list. 所有者・件数・お気に入りを、それぞれまとめて引く。
//
// The error reports that the owners could not be read; the clips are then
// packed without `user`, for the callers that must answer anyway. An owner that
// no longer exists is not an error.
func (h *Handler) clipsToMaps(clips []*model.Clip, viewer *model.User) ([]map[string]any, error) {
	var countNotes clipextras.CountNotes
	if h.svc != nil {
		countNotes = h.svc.CountNotesByClips
	}
	extrasOf := clipextras.Load(clips, viewer, countNotes, h.favoriteRepo)
	owners, err := h.clipOwners(clips)
	out := make([]map[string]any, 0, len(clips))
	for _, cl := range clips {
		out = append(out, h.entityPacker.PackClip(cl, h.idGen, owners[cl.UserID], extrasOf(cl)))
	}
	return out, err
}

// clipOwners returns the owners of clips by id. 行の無い所有者は載らない。
func (h *Handler) clipOwners(clips []*model.Clip) (map[string]*model.User, error) {
	owners := map[string]*model.User{}
	if h.userRepo == nil {
		return owners, nil
	}
	var ids []string
	seen := map[string]bool{}
	for _, cl := range clips {
		if !seen[cl.UserID] {
			seen[cl.UserID] = true
			ids = append(ids, cl.UserID)
		}
	}
	// 1人だけ (clips/list など) なら、キャッシュの効く1件の引きを使う。
	if len(ids) == 1 {
		u, err := h.userRepo.FindByID(ids[0])
		if err != nil && !repository.IsNotFound(err) {
			return owners, fmt.Errorf("load clip owner: %w", err)
		}
		if err == nil && u != nil {
			owners[u.ID] = u
		}
		return owners, nil
	}
	if len(ids) > 1 {
		users, err := h.userRepo.FindManyByIDs(ids)
		if err != nil {
			return owners, fmt.Errorf("load clip owners: %w", err)
		}
		for _, u := range users {
			owners[u.ID] = u
		}
	}
	return owners, nil
}

// NoteMaterializer promotes a relay-delivered note out of the ephemeral store
// into a real database row (#2332)。実装は core/ephemeral.Materializer。
//
// clip 追加は core/clip 側でも materialize するが、この handler の
// RequireVisible 事前チェックが先に 404 を返してしまうため、ここでも通す。
type NoteMaterializer interface {
	EnsureNote(ctx context.Context, noteID string) (*model.Note, error)
}

// SetNoteMaterializer attaches the ephemeral-note materializer. Optional.
func (h *Handler) SetNoteMaterializer(m NoteMaterializer) {
	h.materializer = m
}

// materializeIfMissing promotes an ephemeral note only when the lookup already
// failed. 通常のノートでは Redis を一切引かない。
func (h *Handler) materializeIfMissing(noteID string, lookupErr error) bool {
	if lookupErr == nil || h.materializer == nil {
		return false
	}
	// **DB 障害では materialize しない** (#2799)。`RequireVisible` は not-found と
	// 非可視を `ErrNoteNotFound` に集約し、接続断だけ raw error を返す。種別を
	// 見ずに走らせると、DB 断のあいだ 1 リクエストごとに outbound の
	// remote-note fetch が 1 発出る。
	if !errors.Is(lookupErr, corenote.ErrNoteNotFound) {
		return false
	}
	_, err := h.materializer.EnsureNote(context.Background(), noteID)
	return err == nil
}

// PackForEmbed packs a clip for the anonymous embed page (#2389).
//
// viewer は nil 固定。isFavorited のような閲覧者依存フィールドは埋め込みでは
// 解決しない。
func (h *Handler) PackForEmbed(cl *model.Clip) (map[string]any, error) {
	return h.clipToMap(cl, nil)
}

// SetRelationCache wires the per-user relation cache used by the mute / block
// filter (#3607). nil keeps reading the repositories.
func (h *Handler) SetRelationCache(rc *repository.RelationCache) {
	h.relationCache = rc
}

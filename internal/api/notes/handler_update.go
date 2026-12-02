package notes

import (
	"errors"
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/colfit"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/server/middleware"
)

// UpdateRequest is the request body for notes/update (#4319). text, cw and
// fileIds are the whole new content: an omitted or null text / cw removes it,
// and an omitted fileIds removes every attachment.
type UpdateRequest struct {
	NoteID  string   `json:"noteId"`
	Text    *string  `json:"text"`
	CW      *string  `json:"cw"`
	FileIDs []string `json:"fileIds"`
}

// Update handles POST /api/notes/update, Elythia's edit of a local note (#4319).
//
// 本家にはノートの編集が無いので、エンドポイントもエラーも Elythia 独自。
// 名前は既存の `chat/messages/update` に揃えた。引数は編集後の中身を丸ごと
// 受け取る (部分的な更新にすると、添付を外したいのか触れていないのかを区別
// できない)。応答は notes/create の `createdNote` に合わせて `updatedNote`。
func (h *Handler) Update(c *echo.Context) error {
	user := middleware.GetUser(c)

	var req UpdateRequest
	if err := c.Bind(&req); err != nil || req.NoteID == "" {
		return apierr.JSONInvalidParam(c)
	}
	if err := validateUpdateInput(&req); err != nil {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", err.Error(), apierr.UUIDInvalidParam))
	}

	edited, err := h.createService.Edit(note.EditInput{
		User:    user,
		NoteID:  req.NoteID,
		Text:    req.Text,
		CW:      req.CW,
		FileIDs: req.FileIDs,
	})
	if err != nil {
		switch {
		case errors.Is(err, note.ErrNoteNotFound):
			return apierr.JSONNoSuchNote(c)
		case errors.Is(err, note.ErrNoteAccessDenied):
			return c.JSON(http.StatusBadRequest, apierr.Error("ACCESS_DENIED", "You are not the author of this note.", "cd802716-ca7d-4d86-bc55-abad8c6e568c"))
		case errors.Is(err, note.ErrCannotEditPureRenote):
			return c.JSON(http.StatusBadRequest, apierr.Error("CANNOT_EDIT_PURE_RENOTE", "You can not edit a renote without its own content.", "0f4f5fff-5fbe-4cc2-8c03-a3dfe79306cc"))
		case errors.Is(err, note.ErrNoteContentRequired):
			return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "Text or fileIds is required.", apierr.UUIDInvalidParam))
		case errors.Is(err, note.ErrNoSuchFile):
			return apierr.JSONNoSuchFile(c)
		case errors.Is(err, note.ErrContainsProhibitedWords):
			return apierr.JSONContainsProhibitedWords(c)
		case errors.Is(err, note.ErrContainsTooManyMentions):
			return apierr.JSONContainsTooManyMentions(c)
		}
		return apierr.JSONInternalError(c)
	}

	// 応答は作者などの関連を引き直してから組み立てる (Edit が返すのは列だけ)。
	// レプリカから読むと、複製の前の編集前の本文を返しうるので primary から読む。
	if primary, ok := h.noteRepo.(repository.NotePrimaryReader); ok {
		if full, err := primary.FindByIDWithRelationsOnPrimary(edited.ID); err == nil {
			edited = full
		}
	}
	packed := h.entityPacker.PackNoteWithInstance(c.Request().Context(), edited, h.idGen, h.instanceLookup(), h.emojiLookup(), h.reactionReader())
	s := []entity.NoteEntity{packed}
	h.fieldResolver().Apply(s, user)
	h.noteHider.HideEmbeds(user, s)
	return c.JSON(http.StatusOK, map[string]any{
		"updatedNote": s[0],
	})
}

// validateUpdateInput checks the limits notes/create also applies to text, cw
// and fileIds.
//
// 宣言 (elythia_paramdefs.json) が受ける入力はここで断らない。空白だけの本文は
// notes/create では 400 にするが、編集では中身として数えずに消し、中身が何も
// 残らなければサービスの層で断る (ノートが見つからないなどの答えを先に返す)。
// 列に書けない文字 (NUL など) は、宣言では書けないのでここで断る。
func validateUpdateInput(req *UpdateRequest) error {
	if req.Text != nil && !colfit.Fits(*req.Text, maxNoteTextLength) {
		return errors.New("text is too long or contains characters that cannot be stored")
	}
	if req.CW != nil {
		if n := len([]rune(*req.CW)); n < 1 || n > 100 || !colfit.Storable(*req.CW) {
			return errors.New("cw must be between 1 and 100 characters")
		}
	}
	if len(req.FileIDs) > 16 {
		return errors.New("too many files (max 16)")
	}
	return nil
}

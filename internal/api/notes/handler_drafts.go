package notes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/api/jsnum"
	"github.com/elythia-network/elythia/internal/api/pagination"
	corenote "github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/core/notesfilter"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/colfit"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/server/middleware"
	"github.com/labstack/echo/v5"

	"github.com/elythia-network/elythia/internal/core/role"
	"github.com/elythia-network/elythia/internal/misc/jsdate"
)

// SetDraftRepo attaches a NoteDraftRepository for draft operations.
func (h *Handler) SetDraftRepo(r repository.NoteDraftRepository) {
	h.draftRepo = r
}

// DraftsList handles POST /api/notes/drafts/list.
func (h *Handler) DraftsList(c *echo.Context) error {
	user := middleware.GetUser(c)
	if h.draftRepo == nil {
		return c.JSON(http.StatusOK, []any{})
	}
	// upstream drafts/list.ts は limit(default30/max100) + sinceId/untilId +
	// sinceDate/untilDate + scheduled(boolean) を受ける (#1538)。NoteDraft.id は
	// 時刻を内包するので、sinceDate/untilDate は id cursor に正規化して
	// keyset pagination に乗せる (#1948-19)。
	var req struct {
		Limit     *jsnum.Int `json:"limit"`
		SinceID   string     `json:"sinceId"`
		UntilID   string     `json:"untilId"`
		SinceDate *jsnum.Int `json:"sinceDate"`
		UntilDate *jsnum.Int `json:"untilDate"`
		Scheduled *bool      `json:"scheduled"`
	}
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	limit, limitOK := pagination.ResolveLimit(req.Limit.IntPtr(), 30, 100)
	if !limitOK {
		return apierr.JSONInvalidParam(c)
	}
	sinceID, untilID, cursorOK := id.NormalizeCursorIDFirst(h.idGen, req.SinceID, req.UntilID, req.SinceDate.Int64Ptr(), req.UntilDate.Int64Ptr())
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}
	drafts, err := h.draftRepo.ListByUser(user.ID, sinceID, untilID, req.Scheduled, limit)
	if err != nil {
		// **DB の障害を空の一覧にしない** (#4666)。
		slog.Error("notes/drafts/list: list failed", "userId", user.ID, "err", err)
		return apierr.JSONInternalError(c)
	}
	// 全 draft の fileIds をまとめて 1 query で解決し N+1 を回避する。
	allFileIDs := []string{}
	for _, d := range drafts {
		allFileIDs = append(allFileIDs, []string(d.FileIDs)...)
	}
	fileByID, err := h.resolveDraftFileMap(allFileIDs)
	if err != nil {
		slog.Error("notes/drafts/list: load files failed", "userId", user.ID, "err", err)
		return apierr.JSONInternalError(c)
	}
	out := make([]map[string]any, len(drafts))
	for i, d := range drafts {
		// drafts は viewer 自身のものなので user を埋める (repo は Preload しない)。
		d.User = user
		// **読めなかった中身を欠いたまま返さない** (#4676)。投稿フォームは返した
		// 下書きから開くので、次の保存で添付や返信先が消える。
		if out[i], err = h.packDraft(c.Request().Context(), user, d, fileByID); err != nil {
			slog.Error("notes/drafts/list: pack failed", "userId", user.ID, "draftId", d.ID, "err", err)
			return apierr.JSONInternalError(c)
		}
	}
	return c.JSON(http.StatusOK, out)
}

// DraftsCreate handles POST /api/notes/drafts/create.
// upstream `notes/drafts/create.ts` 互換で scheduledAt / isActuallyScheduled
// を受け入れ、scheduledNoteLimit policy gate + 遅延 queue enqueue を行う
// (#1040)。
func (h *Handler) DraftsCreate(c *echo.Context) error {
	user := middleware.GetUser(c)
	if h.draftRepo == nil {
		return c.NoContent(http.StatusNoContent)
	}
	var req struct {
		Text                *string    `json:"text"`
		CW                  *string    `json:"cw"`
		Visibility          string     `json:"visibility"`
		VisibleUserIDs      []string   `json:"visibleUserIds"`
		LocalOnly           bool       `json:"localOnly"`
		ReactionAcceptance  *string    `json:"reactionAcceptance"`
		FileIDs             []string   `json:"fileIds"`
		ReplyID             *string    `json:"replyId"`
		RenoteID            *string    `json:"renoteId"`
		ChannelID           *string    `json:"channelId"`
		Hashtag             *string    `json:"hashtag"`
		Poll                *draftPoll `json:"poll"`
		ScheduledAt         *jsnum.Int `json:"scheduledAt"`
		IsActuallyScheduled bool       `json:"isActuallyScheduled"`
		// PluginOptions is read only to refuse it (#4199). 型を問わずに受け、
		// 値があれば断る (#4202)。
		PluginOptions json.RawMessage `json:"pluginOptions"`
	}
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, apierr.InvalidParam("Invalid parameters."))
	}
	if hasPluginOptions(req.PluginOptions) {
		return jsonDraftPluginOptionsUnsupported(c)
	}
	// visibility / reactionAcceptance enum 検証 (notes/create と共有、#1934)。
	// draft 経由でも upstream drafts/create.ts:161,168 の enum 制約に揃え、不正値が
	// scheduled-note 処理経由で投稿されるのを防ぐ。
	if err := validateNoteEnums(req.Visibility, req.ReactionAcceptance); err != nil {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", err.Error(), apierr.UUIDInvalidParam))
	}
	if err := validateDraftLengths(req.Text, req.CW, req.Hashtag, req.FileIDs, req.Poll); err != nil {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", err.Error(), apierr.UUIDInvalidParam))
	}
	if err := validateDraftTimes(req.ScheduledAt, req.Poll); err != nil {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", err.Error(), apierr.UUIDInvalidParam))
	}
	if req.Visibility == "" {
		req.Visibility = "public"
	}
	// scheduledAt の validation (#1040)。upstream は ms epoch (`integer`)
	// で受け取って Date 化、time.Now() より将来であることを要求する。
	// isActuallyScheduled=false なら scheduledAt は単なる「下書きとして保持
	// する希望時刻」扱いで、queue enqueue / future check は行わない。
	now := time.Now()
	var scheduledAt *time.Time
	if req.ScheduledAt != nil {
		t := time.UnixMilli(int64(*req.ScheduledAt))
		scheduledAt = &t
	}
	if req.IsActuallyScheduled {
		if scheduledAt == nil {
			// Misskey は SCHEDULED_AT_* に create / update で別 id を割り当てるため endpoint 固有 id を inline で返す
			return c.JSON(http.StatusBadRequest, apierr.Error("SCHEDULED_AT_REQUIRED", "scheduledAt is required when isActuallyScheduled is true.", "15e28a55-e74c-4d65-89b7-8880cdaaa87d"))
		}
		if !scheduledAt.After(now) {
			return c.JSON(http.StatusBadRequest, apierr.Error("SCHEDULED_AT_MUST_BE_IN_FUTURE", "scheduledAt must be in the future.", "e4bed6c9-017e-4934-aed0-01c22cc60ec1"))
		}
	}
	// noteDraftLimit role policy gate (#1029)。policyProvider は #1026 で
	// 配線済 (timeline gate と共用)。CountByUser で current 件数を取得。
	if h.policyProvider != nil {
		policies := h.policyProvider.GetUserPolicies(user.ID)
		// 負の値は upstream と同じく「1 件も作れない」になる (`count >= limit` が常に真)。
		if limit, ok := role.PolicyNumber(policies["noteDraftLimit"]); ok {
			count, err := h.draftRepo.CountByUser(user.ID)
			if err != nil {
				return apierr.JSONInternalError(c)
			}
			if float64(count) >= limit {
				return apierr.JSONTooManyNoteDrafts(c)
			}
		}
		// scheduledNoteLimit gate (#1040)。isActuallyScheduled draft の数を
		// 集計して上限と比較する。upstream `NoteDraftService.create` と同 logic。
		if req.IsActuallyScheduled {
			// 負の値は upstream と同じく「1 件も作れない」になる (`count >= limit` が常に真)。
			if limit, ok := role.PolicyNumber(policies["scheduledNoteLimit"]); ok {
				count, err := h.draftRepo.CountScheduledByUser(user.ID)
				if err != nil {
					return apierr.JSONInternalError(c)
				}
				if float64(count) >= limit {
					return c.JSON(http.StatusBadRequest, apierr.Error("TOO_MANY_SCHEDULED_NOTES", "You cannot create scheduled notes any more.", "22ae69eb-09e3-4541-a850-773cfa45e693"))
				}
			}
		}
	}
	// fileIds は全て呼出ユーザー所有でなければ NO_SUCH_FILE (upstream NoteDraftService)。
	if !h.allDraftFilesOwned(req.FileIDs, user.ID) {
		return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_FILE", "Some files are not found.", "b6992544-63e7-67f0-fa7f-32444b1b5306"))
	}
	// 既に期限切れの poll は作成不可 (CANNOT_CREATE_ALREADY_EXPIRED_POLL)。
	if pollAlreadyExpired(req.Poll, now) {
		return c.JSON(http.StatusBadRequest, apierr.Error("CANNOT_CREATE_ALREADY_EXPIRED_POLL", "Cannot create an already expired poll.", "04da457d-b083-4055-9082-955525eda5a5"))
	}
	// reply/renote target の存在・可視性・pure-renote 検証 (#2017)。create endpoint
	// 固有の code/id (drafts/create.ts meta.errors) で 400 を返す。error 文字列を
	// この handler 内に直接置くことで entitycompat の error-id gate が正しい endpoint
	// に紐付けられる (package-level var だと textual に別 handler へ誤割当される)。
	if status, body := h.validateDraftReplyRenote(user, req.ReplyID, req.RenoteID, req.ChannelID, req.Visibility, draftReplyRenoteErrs{
		noSuchRenote:   apierr.Error("NO_SUCH_RENOTE_TARGET", "No such renote target.", "b5c90186-4ab0-49c8-9bba-a1f76c282ba4"),
		noSuchReply:    apierr.Error("NO_SUCH_REPLY_TARGET", "No such reply target.", "749ee0f6-d3da-459a-bf02-282e2da4292c"),
		pureRenote:     apierr.Error("CANNOT_RENOTE_TO_A_PURE_RENOTE", "You can not Renote a pure Renote.", "fd4cc33e-2a37-48dd-99cc-9b806eb2031a"),
		replySpecified: apierr.Error("CANNOT_REPLY_TO_SPECIFIED_VISIBILITY_NOTE_WITH_EXTENDED_VISIBILITY", "You cannot reply to a specified visibility note with extended visibility.", "ed940410-535c-4d5e-bfa3-af798671e93c"),
	}); status != 0 {
		return c.JSON(status, body)
	}
	visibleUserIDs, err := h.existingDraftVisibleUsers(req.VisibleUserIDs)
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	draft := &model.NoteDraft{
		ID:                  h.idGen.Generate(now),
		UserID:              user.ID,
		Text:                req.Text,
		CW:                  req.CW,
		Visibility:          req.Visibility,
		VisibleUserIDs:      model.StringArray(visibleUserIDs),
		LocalOnly:           req.LocalOnly,
		ReactionAcceptance:  req.ReactionAcceptance,
		FileIDs:             model.StringArray(req.FileIDs),
		ReplyID:             req.ReplyID,
		RenoteID:            req.RenoteID,
		ChannelID:           req.ChannelID,
		Hashtag:             req.Hashtag,
		ScheduledAt:         scheduledAt,
		IsActuallyScheduled: req.IsActuallyScheduled,
	}
	applyDraftPoll(draft, req.Poll)
	if err := h.draftRepo.Create(draft); err != nil {
		return c.JSON(http.StatusInternalServerError, apierr.InternalError())
	}
	// scheduled の場合は遅延 queue に投入 (= upstream の `schedule(draft)`
	// と等価、delay = scheduledAt - now)。enqueue 失敗時は draft を残しつつ
	// 500 を返し、frontend に再試行を促す (draft 残しは upstream と同じく
	// 削除しない方が観測可能で安全)。
	if req.IsActuallyScheduled && h.scheduledNoteEnqueuer != nil {
		delay := max(time.Until(*scheduledAt), 0)
		if err := h.scheduledNoteEnqueuer.EnqueuePostScheduledNote(
			queue.PostScheduledNotePayload{NoteDraftID: draft.ID},
			driver.WithProcessIn(delay),
		); err != nil {
			return apierr.JSONInternalError(c)
		}
	}
	draft.User = user
	// upstream res は { createdDraft: NoteDraft } で包む。
	return c.JSON(http.StatusOK, map[string]any{"createdDraft": h.packWrittenDraft(c.Request().Context(), user, draft)})
}

// DraftsUpdate handles POST /api/notes/drafts/update.
// scheduledAt / isActuallyScheduled の変更を upstream `notes/drafts/update`
// と同 logic で取り扱い、変更があれば旧 delayed task を clear → 必要なら
// 新 scheduledAt で再 enqueue する (#1045 Phase 2-C)。
func (h *Handler) DraftsUpdate(c *echo.Context) error {
	user := middleware.GetUser(c)
	if h.draftRepo == nil {
		return c.NoContent(http.StatusNoContent)
	}
	var req struct {
		DraftID             string     `json:"draftId"`
		Text                *string    `json:"text"`
		CW                  *string    `json:"cw"`
		Visibility          string     `json:"visibility"`
		VisibleUserIDs      *[]string  `json:"visibleUserIds"`
		LocalOnly           *bool      `json:"localOnly"`
		ReactionAcceptance  *string    `json:"reactionAcceptance"`
		FileIDs             []string   `json:"fileIds"`
		ReplyID             *string    `json:"replyId"`
		RenoteID            *string    `json:"renoteId"`
		ChannelID           *string    `json:"channelId"`
		Hashtag             *string    `json:"hashtag"`
		Poll                *draftPoll `json:"poll"`
		ScheduledAt         *jsnum.Int `json:"scheduledAt"`
		IsActuallyScheduled *bool      `json:"isActuallyScheduled"`
		// PluginOptions is read only to refuse it (#4199). 型を問わずに受け、
		// 値があれば断る (#4202)。
		PluginOptions json.RawMessage `json:"pluginOptions"`
	}
	if err := c.Bind(&req); err != nil || req.DraftID == "" {
		return c.JSON(http.StatusBadRequest, apierr.InvalidParam("draftId is required."))
	}
	if hasPluginOptions(req.PluginOptions) {
		return jsonDraftPluginOptionsUnsupported(c)
	}
	// visibility / reactionAcceptance enum 検証 (drafts/create と共有、#1934)。"" /
	// nil は「変更しない」セマンティクスなので許容し、非空の不正値のみ弾く。paramDef
	// 相当なので draft 不在 (NO_SUCH_NOTE_DRAFT) より先に INVALID_PARAM を返す。
	if err := validateNoteEnums(req.Visibility, req.ReactionAcceptance); err != nil {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", err.Error(), apierr.UUIDInvalidParam))
	}
	if err := validateDraftLengths(req.Text, req.CW, req.Hashtag, req.FileIDs, req.Poll); err != nil {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", err.Error(), apierr.UUIDInvalidParam))
	}
	if err := validateDraftTimes(req.ScheduledAt, req.Poll); err != nil {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", err.Error(), apierr.UUIDInvalidParam))
	}
	draft, err := h.draftRepo.FindByIDAndUser(req.DraftID, user.ID)
	if err != nil && !repository.IsNotFound(err) {
		// **DB 障害を not-found に丸めない** (#2792)。
		return c.JSON(http.StatusInternalServerError, apierr.InternalError())
	}
	if err != nil {
		// upstream notes/drafts/update.ts の noSuchNoteDraft は httpStatusCode を
		// 持たないので、kind client の既定どおり400で返す (#4122)。
		return c.JSON(http.StatusBadRequest, apierr.NoSuchNoteDraft())
	}
	if req.Text != nil {
		draft.Text = req.Text
	}
	if req.CW != nil {
		draft.CW = req.CW
	}
	if req.Visibility != "" {
		draft.Visibility = req.Visibility
	}
	if req.VisibleUserIDs != nil {
		visibleUserIDs, err := h.existingDraftVisibleUsers(*req.VisibleUserIDs)
		if err != nil {
			return apierr.JSONInternalError(c)
		}
		draft.VisibleUserIDs = model.StringArray(visibleUserIDs)
	}
	if req.LocalOnly != nil {
		draft.LocalOnly = *req.LocalOnly
	}
	if req.ReactionAcceptance != nil {
		draft.ReactionAcceptance = req.ReactionAcceptance
	}
	if req.FileIDs != nil {
		// fileIds 指定時は全て所有 file でなければ NO_SUCH_FILE。
		if !h.allDraftFilesOwned(req.FileIDs, user.ID) {
			return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_FILE", "Some files are not found.", "b6992544-63e7-67f0-fa7f-32444b1b5306"))
		}
		draft.FileIDs = model.StringArray(req.FileIDs)
	}
	prevReplyID, prevRenoteID := draft.ReplyID, draft.RenoteID
	if req.ReplyID != nil {
		draft.ReplyID = req.ReplyID
	}
	if req.RenoteID != nil {
		draft.RenoteID = req.RenoteID
	}
	if req.ChannelID != nil {
		draft.ChannelID = req.ChannelID
	}
	if req.Hashtag != nil {
		draft.Hashtag = req.Hashtag
	}
	// reply/renote はリクエストで明示指定された場合のみ検証する。upstream update は
	// data.replyId/renoteId が undefined のとき検証 block を skip するので、既存 draft の
	// 値を再検証して編集不能にしない (#2017)。code/id は update endpoint 固有
	// (drafts/update.ts meta.errors)。error 文字列を handler 内に直接置く理由は
	// DraftsCreate 側のコメント参照。
	if status, body := h.validateDraftReplyRenote(user, req.ReplyID, req.RenoteID, req.ChannelID, req.Visibility, draftReplyRenoteErrs{
		noSuchRenote:   apierr.Error("NO_SUCH_RENOTE", "No such renote.", "64929870-2540-4d11-af41-3b484d78c956"),
		keptReplyID:    prevReplyID,
		keptRenoteID:   prevRenoteID,
		noSuchReply:    apierr.Error("NO_SUCH_REPLY", "No such reply.", "c4721841-22fc-4bb7-ad3d-897ef1d375b5"),
		pureRenote:     apierr.Error("CANNOT_RENOTE", "Cannot renote.", "76cc5583-5a14-4ad3-8717-0298507e32db"),
		replySpecified: apierr.Error("CANNOT_REPLY_TO_SPECIFIED_NOTE_WITH_EXTENDED_VISIBILITY", "You cannot reply to a specified visibility note with extended visibility.", "ed940410-535c-4d5e-bfa3-af798671e93c"),
	}); status != 0 {
		return c.JSON(status, body)
	}
	// scheduled 関連 field の変更検出 (#1045 Phase 2-C)。リクエストに
	// scheduledAt / isActuallyScheduled が含まれている場合のみ削除 + 再
	// enqueue する。それ以外は既存 draft 状態を維持。
	scheduleChanged := false
	wasScheduled := draft.IsActuallyScheduled
	now := time.Now()
	if req.Poll != nil {
		if pollAlreadyExpired(req.Poll, now) {
			return c.JSON(http.StatusBadRequest, apierr.Error("CANNOT_CREATE_ALREADY_EXPIRED_POLL", "Cannot create an already expired poll.", "04da457d-b083-4055-9082-955525eda5a5"))
		}
		applyDraftPoll(draft, req.Poll)
	}
	if req.ScheduledAt != nil {
		t := time.UnixMilli(int64(*req.ScheduledAt))
		draft.ScheduledAt = &t
		scheduleChanged = true
	}
	if req.IsActuallyScheduled != nil {
		// **予約していない下書きを予約にするときも scheduledNoteLimit を見る**
		// (upstream NoteDraftService.update)。見ないと、予約していない下書きを
		// 作ってから更新で予約にするだけで、上限を超えて予約できた。
		if *req.IsActuallyScheduled && !draft.IsActuallyScheduled && h.policyProvider != nil {
			if limit, ok := role.PolicyNumber(h.policyProvider.GetUserPolicies(user.ID)["scheduledNoteLimit"]); ok {
				count, err := h.draftRepo.CountScheduledByUser(user.ID)
				if err != nil {
					return apierr.JSONInternalError(c)
				}
				if float64(count) >= limit {
					return c.JSON(http.StatusBadRequest, apierr.Error("TOO_MANY_SCHEDULED_NOTES", "You cannot create scheduled notes any more.", "02f5df79-08ae-4a33-8524-f1503c8f6212"))
				}
			}
		}
		draft.IsActuallyScheduled = *req.IsActuallyScheduled
		scheduleChanged = true
	}
	if scheduleChanged && draft.IsActuallyScheduled {
		// 新しく schedule する / 既に scheduled だった draft の scheduledAt が
		// 変わった場合は validation が必要。
		if draft.ScheduledAt == nil {
			// notes/drafts/update は create とは別の SCHEDULED_AT_* id を持つ
			return c.JSON(http.StatusBadRequest, apierr.Error("SCHEDULED_AT_REQUIRED", "scheduledAt is required when isActuallyScheduled is true.", "fe9737d5-cc41-498c-af9d-149207307530"))
		}
		if !draft.ScheduledAt.After(now) {
			return c.JSON(http.StatusBadRequest, apierr.Error("SCHEDULED_AT_MUST_BE_IN_FUTURE", "scheduledAt must be in the future.", "ed1a6673-d0d1-4364-aaae-9bf3f139cbc5"))
		}
	}
	// ClearScheduledNote に渡す。行を書き換える前に読む (後に読むと、その間に予約し
	// 直した別の要求の job を消しうる)。
	clearBefore := time.Now()
	// 保存できていないのに先へ進むと、行は元のままで job だけが変わり、予約が公開
	// されないか、取り消したはずの予約が公開される。
	if err := h.draftRepo.Update(draft); repository.IsNotFound(err) {
		// 読んでから書くまでに、削除されたか公開された。
		return c.JSON(http.StatusBadRequest, apierr.NoSuchNoteDraft())
	} else if err != nil {
		return apierr.JSONInternalError(c)
	}
	// schedule 変更時は旧 delayed task を clear して、新 scheduledAt が
	// 立っていれば新 task を enqueue する。clear は best-effort で fail
	// しても draft 更新自体は成功で返す (= log のみ、frontend は draft
	// 更新の永続化を確認できる)。
	if scheduleChanged && h.scheduledNoteEnqueuer != nil {
		// **予約していた下書きのときだけ探す。** 探すには配送のキューの滞留を本文ごと
		// 全件読むので、消す job が無いと分かっている更新では読まない。前に消し損ねた
		// job が残っていても、発火した側が下書きの行を見て、予約が無ければ何もせず、
		// 時刻がまだなら待つ (PostScheduledNoteProcessor)。
		if wasScheduled {
			// **捨てずに log へ残す。** 500 にはしない (draft の更新は成功して
			// いるので、そこを失敗にすると「保存できたのに失敗と表示される」)。
			if err := h.scheduledNoteEnqueuer.ClearScheduledNote(c.Request().Context(), draft.ID, clearBefore); err != nil {
				slog.Warn("notes/drafts/update: 旧 delayed task を消せなかった",
					"draftId", draft.ID, "err", err)
			}
		}
		if draft.IsActuallyScheduled && draft.ScheduledAt != nil {
			// 上の走査に時間がかかるので、now ではなく積む直前の時刻から数える。
			delay := max(time.Until(*draft.ScheduledAt), 0)
			if err := h.scheduledNoteEnqueuer.EnqueuePostScheduledNote(
				queue.PostScheduledNotePayload{NoteDraftID: draft.ID},
				driver.WithProcessIn(delay),
			); err != nil {
				return apierr.JSONInternalError(c)
			}
		}
	}
	draft.User = user
	// upstream res は { updatedDraft: NoteDraft } で包む。
	return c.JSON(http.StatusOK, map[string]any{"updatedDraft": h.packWrittenDraft(c.Request().Context(), user, draft)})
}

// validateDraftLengths enforces the length limits of upstream
// notes/drafts/create.ts and update.ts paramDef: text up to
// MAX_NOTE_TEXT_LENGTH, cw 1 to 100, hashtag up to 200, at most 16 fileIds,
// and at most 10 poll choices of 1 to 50 characters each.
//
// 下書きは予約投稿で notes/create の検査を通らずにノートになるので、ここで
// notes/create と同じ上限を掛けないと、長い本文がそのまま解析・配送される。
func validateDraftLengths(text, cw, hashtag *string, fileIDs []string, poll *draftPoll) error {
	// 列に入らない値 (NUL や不正な UTF-8) は notes/create と同じく INVALID_PARAM
	// にする。素通しすると保存で 500 になる。
	if text != nil && !colfit.Fits(*text, maxNoteTextLength) {
		return errors.New("text is too long or not storable")
	}
	if cw != nil {
		if n := utf8.RuneCountInString(*cw); n < 1 || n > 100 || !colfit.Storable(*cw) {
			return errors.New("cw must be between 1 and 100 characters")
		}
	}
	if hashtag != nil && !colfit.Fits(*hashtag, 200) {
		return errors.New("hashtag is too long")
	}
	if len(fileIDs) > 16 {
		return errors.New("too many files (max 16)")
	}
	if poll != nil {
		if len(poll.Choices) > 10 {
			return errors.New("poll must have at most 10 choices")
		}
		for _, choice := range poll.Choices {
			if n := utf8.RuneCountInString(choice); n < 1 || n > 50 || !colfit.Storable(choice) {
				return errors.New("each poll choice must be between 1 and 50 characters")
			}
		}
	}
	return nil
}

// validateDraftTimes rejects a scheduledAt or poll.expiresAt that cannot be
// stored (jsdate.StorableMillis).
//
// 範囲を外れた日時は timestamptz に入らず 500 になるか、5 桁の年のまま保存されて
// 下書きの応答が JS の Date で読めない文字列になる (#4575)。poll.expiresAt の過去の側は
// pollAlreadyExpired が断るので、上限だけを見る。poll.expiredAfter は日時ではなく
// 長さなので、期限が決まる公開のときに見る (note.PollExpiresAtAfter)。
func validateDraftTimes(scheduledAt *jsnum.Int, poll *draftPoll) error {
	if scheduledAt != nil && !jsdate.StorableMillis(int64(*scheduledAt)) {
		return errors.New("scheduledAt is out of range")
	}
	if poll != nil && poll.ExpiresAt != nil && int64(*poll.ExpiresAt) > jsdate.MaxStorableMillis {
		return errors.New("poll.expiresAt is out of range")
	}
	return nil
}

// draftPoll mirrors the upstream notes/drafts poll param object.
type draftPoll struct {
	Choices      []string   `json:"choices"`
	Multiple     bool       `json:"multiple"`
	ExpiresAt    *jsnum.Int `json:"expiresAt"`
	ExpiredAfter *jsnum.Int `json:"expiredAfter"`
}

// draftReplyRenoteErrs holds the 4 reply/renote error responses that differ
// between drafts/create.ts and drafts/update.ts. renote-visibility / reply-invisible
// / reply-pure-renote are identical between the two endpoints (#2017)。
type draftReplyRenoteErrs struct {
	noSuchRenote   map[string]any
	noSuchReply    map[string]any
	pureRenote     map[string]any // renote target が pure renote
	replySpecified map[string]any
	// keptReplyID / keptRenoteID は、更新の前から下書きが指していた対象。画面は本文だけを
	// 直しても同じ ID を送るので、作者が退会していても、変えていない対象では断らない
	// (投稿するときは notes/create が断る)。
	keptReplyID  *string
	keptRenoteID *string
}

// deletedDraftTarget reports whether t is left behind by a deleted local author
// and is not the target the draft already had.
func deletedDraftTarget(t *model.Note, kept *string) bool {
	return notesfilter.IsDeletedLocalAuthor(t.User) && (kept == nil || *kept != t.ID)
}

// validateDraftReplyRenote validates the draft's reply/renote targets, mirroring
// upstream NoteDraftService.validate (renote → reply order)。replyID/renoteID は
// **リクエストで明示指定された値**を渡すこと (upstream は data.replyId != null の
// ときだけ検証し、既存 draft の値は再検証しない、#2017)。errs は endpoint 固有の
// code/id。戻り値 status==0 は検証成功。noteRepo/viewer 未配線時は skip。
func (h *Handler) validateDraftReplyRenote(viewer *model.User, replyID, renoteID, channelID *string, visibility string, errs draftReplyRenoteErrs) (int, map[string]any) {
	if h.noteRepo == nil || viewer == nil {
		return 0, nil
	}
	if renoteID != nil {
		t, err := h.noteRepo.FindByIDWithUser(*renoteID)
		if err != nil && !repository.IsNotFound(err) {
			// **DB 障害を not-found に丸めない** (#2792)。この関数は
			// (status, body) を返すので 500 も同じ形で返す。
			return http.StatusInternalServerError, apierr.InternalError()
		}
		// 退会して残っているノートは、notes/create と同じく無いものとして扱う。
		if err != nil || t == nil || deletedDraftTarget(t, errs.keptRenoteID) {
			return http.StatusBadRequest, errs.noSuchRenote
		}
		if corenote.IsPureRenote(t) {
			return http.StatusBadRequest, errs.pureRenote
		}
		// renote 対象の作者に block されていたら拒否 (upstream blockingsRepository.exists、#2039)。
		if h.draftBlockedBy(t.UserID, viewer.ID) {
			return http.StatusBadRequest, apierr.Error("YOU_HAVE_BEEN_BLOCKED", "You have been blocked by this user.", "b390d7e1-8a5e-46ed-b625-06271cafd3d3")
		}
		// renote 対象が他人の followers note / specified note は (renote 経由の公開
		// 拡散になるため) 拒否する。upstream は isVisibleForMe ではなくこの 2 条件のみ。
		if (t.Visibility == model.NoteVisibilityFollowers && t.UserID != viewer.ID) || t.Visibility == model.NoteVisibilitySpecified {
			return http.StatusBadRequest, apierr.Error("CANNOT_RENOTE_DUE_TO_VISIBILITY", "You can not Renote due to target visibility.", "be9529e9-fe72-4de0-ae43-0b363c4938af")
		}
		// channel note を別 channel / channel 外へ renote する場合、対象 channel が
		// 外部 renote を許可していなければ拒否 (upstream の renote.channelId check、#2039)。
		if status, body := h.validateRenoteChannel(t.ChannelID, channelID); status != 0 {
			return status, body
		}
	}
	if replyID != nil {
		t, err := h.noteRepo.FindByIDWithUser(*replyID)
		if err != nil && !repository.IsNotFound(err) {
			// **DB 障害を not-found に丸めない** (#2792)。この関数は
			// (status, body) を返すので 500 も同じ形で返す。
			return http.StatusInternalServerError, apierr.InternalError()
		}
		if err != nil || t == nil || deletedDraftTarget(t, errs.keptReplyID) {
			return http.StatusBadRequest, errs.noSuchReply
		}
		// 可視性チェックを pure-renote より先に行う (mk-go の existence-oracle hardening
		// doctrine、note_create_service の Devin #270 と同方針)。upstream NoteDraftService は
		// pure-renote を先に見るが、不可視 note の「pure-renote か否か」を error code で
		// 漏らさないよう mk-go では invisible を優先する。error code 自体は upstream 互換。
		// queryService 未配線時は fail-closed で invisible 扱い。
		if h.queryService == nil || !h.queryService.CanSee(viewer, t) {
			return http.StatusBadRequest, apierr.Error("CANNOT_REPLY_TO_AN_INVISIBLE_NOTE", "You cannot reply to an invisible Note.", "b98980fa-3780-406c-a935-b6d0eeee10d1")
		}
		if corenote.IsPureRenote(t) {
			return http.StatusBadRequest, apierr.Error("CANNOT_REPLY_TO_A_PURE_RENOTE", "You can not reply to a pure Renote.", "3ac74a84-8fd5-4bb0-870f-01804f82ce15")
		}
		if t.Visibility == model.NoteVisibilitySpecified && visibility != string(model.NoteVisibilitySpecified) {
			return http.StatusBadRequest, errs.replySpecified
		}
		// reply 対象の作者に block されていたら拒否 (#2039)。
		if h.draftBlockedBy(t.UserID, viewer.ID) {
			return http.StatusBadRequest, apierr.Error("YOU_HAVE_BEEN_BLOCKED", "You have been blocked by this user.", "b390d7e1-8a5e-46ed-b625-06271cafd3d3")
		}
	}
	// draft 自身の channelId が指定されていれば存在 (非 archived) 確認 (#2039)。
	if channelID != nil && *channelID != "" && h.channelRepo != nil {
		ch, err := h.channelRepo.FindByID(*channelID)
		if err != nil && !repository.IsNotFound(err) {
			// **DB 障害を not-found に丸めない** (#2792)。この関数は
			// (status, body) を返すので 500 も同じ形で返す。
			return http.StatusInternalServerError, apierr.InternalError()
		}
		if err != nil || ch == nil || ch.IsArchived {
			return http.StatusBadRequest, apierr.Error("NO_SUCH_CHANNEL", "No such channel.", "b1653923-5453-4edc-b786-7c4f39bb0bbb")
		}
	}
	return 0, nil
}

// draftBlockedBy reports whether targetUserID blocks the viewer (upstream
// blockingsRepository.exists({blockerId: target, blockeeId: me})、#2039)。
// 自分自身 / blockingRepo 未配線時は false。
func (h *Handler) draftBlockedBy(targetUserID, viewerID string) bool {
	if targetUserID == viewerID || h.blockingRepo == nil {
		return false
	}
	blocked, err := h.blockingRepo.Exists(targetUserID, viewerID)
	return err == nil && blocked
}

// validateRenoteChannel enforces the upstream renote.channelId check: renote 対象が
// channel note で、draft が同 channel 以外 (= 外部/別 channel) へ renote する場合、
// 対象 channel が allowRenoteToExternal でなければ拒否する (#2039)。status==0 は OK。
func (h *Handler) validateRenoteChannel(renoteChannelID, draftChannelID *string) (int, map[string]any) {
	if renoteChannelID == nil || *renoteChannelID == "" || h.channelRepo == nil {
		return 0, nil
	}
	if draftChannelID != nil && *draftChannelID == *renoteChannelID {
		return 0, nil // 同一 channel への renote は対象外
	}
	ch, err := h.channelRepo.FindByID(*renoteChannelID)
	if err != nil && !repository.IsNotFound(err) {
		// **DB 障害を not-found に丸めない** (#2792)。この関数は
		// (status, body) を返すので 500 も同じ形で返す。
		return http.StatusInternalServerError, apierr.InternalError()
	}
	if err != nil || ch == nil {
		return http.StatusBadRequest, apierr.Error("NO_SUCH_CHANNEL", "No such channel.", "b1653923-5453-4edc-b786-7c4f39bb0bbb")
	}
	if !ch.AllowRenoteToExternal {
		return http.StatusBadRequest, apierr.Error("CANNOT_RENOTE_TO_EXTERNAL", "Cannot Renote to External.", "ed1952ac-2d26-4957-8b30-2deda76bedf7")
	}
	return 0, nil
}

// allDraftFilesOwned reports whether every fileID exists and is owned by
// userID (upstream NoteDraftService requires files.length === fileIds.length).
// Unwired driveFileRepo (tests) skips the check.
func (h *Handler) allDraftFilesOwned(fileIDs []string, userID string) bool {
	if len(fileIDs) == 0 || h.driveFileRepo == nil {
		return true
	}
	rows, err := h.driveFileRepo.FindByIDs(fileIDs)
	if err != nil {
		return false
	}
	owned := make(map[string]bool, len(rows))
	for _, f := range rows {
		if f.UserID != nil && *f.UserID == userID {
			owned[f.ID] = true
		}
	}
	for _, fid := range fileIDs {
		if !owned[fid] {
			return false
		}
	}
	return true
}

// pollExpiresAt returns the poll's expiresAt as a time, or nil when it is
// absent or 0.
//
// 本家は `ps.poll?.expiresAt ? new Date(...) : null` なので、0 (と -0) は期限なし
// として受ける (#3369)。時刻 0 として読むと、期限切れとして断るか 1970 年を保存する。
func (p *draftPoll) pollExpiresAt() *time.Time {
	if p == nil || p.ExpiresAt == nil || *p.ExpiresAt == 0 {
		return nil
	}
	t := time.UnixMilli(int64(*p.ExpiresAt))
	return &t
}

// pollAlreadyExpired reports whether the poll's expiresAt is in the past.
func pollAlreadyExpired(p *draftPoll, now time.Time) bool {
	t := p.pollExpiresAt()
	return t != nil && t.Before(now)
}

// applyDraftPoll writes poll fields into the draft. nil clears the poll
// (hasPoll=false); non-nil sets hasPoll=true + the choices/multiple/expiry.
func applyDraftPoll(d *model.NoteDraft, p *draftPoll) {
	if p == nil {
		d.HasPoll = false
		d.PollChoices = model.StringArray{}
		d.PollMultiple = false
		d.PollExpiresAt = nil
		d.PollExpiredAfter = nil
		return
	}
	d.HasPoll = true
	d.PollChoices = model.StringArray(p.Choices)
	d.PollMultiple = p.Multiple
	d.PollExpiredAfter = p.ExpiredAfter.Int64Ptr()
	d.PollExpiresAt = p.pollExpiresAt()
}

// DraftsDelete handles POST /api/notes/drafts/delete.
func (h *Handler) DraftsDelete(c *echo.Context) error {
	user := middleware.GetUser(c)
	if h.draftRepo == nil {
		return c.NoContent(http.StatusNoContent)
	}
	var req struct {
		DraftID string `json:"draftId"`
	}
	if err := c.Bind(&req); err != nil || req.DraftID == "" {
		return c.JSON(http.StatusBadRequest, apierr.InvalidParam("draftId is required."))
	}
	// upstream notes/drafts/delete.ts は存在チェックして無ければ
	// `NO_SUCH_NOTE_DRAFT` を返す。silent 204 だと frontend が削除確認 UI
	// で「該当 draft が無い」フィードバックを出せないので、本家挙動に合わせて
	// エラーを返すよう修正 (#688 review follow-up)。upstream の noSuchNoteDraft は
	// httpStatusCode を持たないので、kind client の既定どおり400で返す (#4122)。
	// 消した行があったかを同じ文で受け取るので、Find → Delete の 2 query 化を避け
	// つつ TOCTOU race も発生しない (DB 1 文で atomic に「あれば削除」)。
	clearBefore := time.Now()
	deleted, wasScheduled, err := h.draftRepo.DeleteReportingScheduled(req.DraftID, user.ID)
	if err != nil {
		return c.JSON(http.StatusInternalServerError, apierr.InternalError())
	}
	if !deleted {
		return c.JSON(http.StatusBadRequest, apierr.NoSuchNoteDraft())
	}
	// delete に成功したら旧 delayed task も best-effort で clear する
	// (#1045 Phase 2-C)。upstream は `clearSchedule(draftId)` を fire
	// and forget で呼ぶ。clear 失敗は 204 を阻害しない (= 残った task が
	// fire しても processor 側で draft 不在 silent skip で済む)。予約して
	// いなかった下書きに消す job は無いので、キューを読まない (drafts/update と同じ)。
	if wasScheduled && h.scheduledNoteEnqueuer != nil {
		// 上と同じ。消せなくても 204 は返すが、手掛かりは残す。
		if err := h.scheduledNoteEnqueuer.ClearScheduledNote(c.Request().Context(), req.DraftID, clearBefore); err != nil {
			slog.Warn("notes/drafts/delete: 旧 delayed task を消せなかった",
				"draftId", req.DraftID, "err", err)
		}
	}
	return c.NoContent(http.StatusNoContent)
}

// DraftsCount handles POST /api/notes/drafts/count.
func (h *Handler) DraftsCount(c *echo.Context) error {
	user := middleware.GetUser(c)
	// upstream drafts/count.ts は res type:'number' で裸の数値を返す。旧実装は
	// {"count": N} オブジェクトを返していた (#1538)。
	if h.draftRepo == nil {
		return c.JSON(http.StatusOK, 0)
	}
	count, err := h.draftRepo.CountByUser(user.ID)
	if err != nil {
		// **DB の障害を0 件にしない** (#4666)。
		slog.Error("notes/drafts/count: count failed", "userId", user.ID, "err", err)
		return apierr.JSONInternalError(c)
	}
	return c.JSON(http.StatusOK, count)
}

// SetThreadMutingRepo wires the NoteThreadMutingRepository used by the
// thread-muting create/delete endpoints (#1538). The notes/state read path is
// wired separately on the query service.
func (h *Handler) SetThreadMutingRepo(r repository.NoteThreadMutingRepository) {
	h.threadMutingRepo = r
}

// threadIDForMute resolves the thread key a mute row should use: the note's
// threadId when set, else the note id itself (mirrors upstream getNote +
// note.threadId ?? note.id).
func threadIDForMute(n *model.Note) string {
	if n.ThreadID != nil && *n.ThreadID != "" {
		return *n.ThreadID
	}
	return n.ID
}

// ThreadMutingCreate handles POST /api/notes/thread-muting/create.
//
// 旧実装は noteId 検証後 204 を返すだけで note_thread_muting に永続化しておらず
// (notes/state の isMutedThread 読み取り経路は実装済みなのに) スレッドミュートが
// 機能していなかった (#1538)。本家 thread-muting/create.ts 同様 note を解決し
// (可視性 gate 無し)、threadId(無ければ id)で冪等に muting 行を作る。
func (h *Handler) ThreadMutingCreate(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req struct {
		NoteID string `json:"noteId"`
	}
	if err := c.Bind(&req); err != nil || req.NoteID == "" {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "noteId is required.", "3d81ceae-475f-4600-b2a8-2bc116157532"))
	}
	if h.threadMutingRepo == nil || h.noteRepo == nil {
		return c.JSON(http.StatusInternalServerError, apierr.Error("INTERNAL_ERROR", "Internal error.", "5d37dbcb-891e-41ca-a3d6-e690c97775ac"))
	}
	note, err := h.noteRepo.FindByIDWithUser(req.NoteID)
	if err != nil && !repository.IsNotFound(err) {
		// **DB 障害を not-found に丸めない** (#2792)。
		return c.JSON(http.StatusInternalServerError, apierr.InternalError())
	}
	// 退会したローカルの利用者のノートは、無いノートと同じに扱う (#4385)。
	if err != nil || note == nil || notesfilter.IsDeletedLocalAuthor(note.User) {
		return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_NOTE", "No such note.", "5ff67ada-ed3b-2e71-8e87-a1a421e177d2"))
	}
	threadID := threadIDForMute(note)
	// upstream 1853898d71 で重複時の error が定義された。#1538 では UNIQUE 制約違反に
	// よる 500 を避けるため既存行を成功扱い (204) にしていたが、upstream は 400
	// ALREADY_MUTING を返すので wire 上のレスポンスが分岐していた。upstream に揃える。
	exists, err := h.threadMutingRepo.Exists(user.ID, threadID)
	if err != nil {
		// **DB 障害を「既にミュート済み」に丸めない** (#2792)。
		return c.JSON(http.StatusInternalServerError, apierr.InternalError())
	}
	if exists {
		return c.JSON(http.StatusBadRequest, apierr.Error("ALREADY_MUTING", "You are already muting that thread.", "c146e22d-1141-4b31-b28d-176371014d18"))
	}
	if err := h.threadMutingRepo.Create(&model.NoteThreadMuting{
		ID:       h.idGen.Generate(time.Now()),
		UserID:   user.ID,
		ThreadID: threadID,
	}); err != nil {
		// Exists 側と同じ apierr.InternalError() に揃える。同じ endpoint の同じ
		// code / id なのに kind が枝ごとに違うと、クライアントの分類が枝で変わる。
		return apierr.JSONInternalError(c)
	}
	return c.NoContent(http.StatusNoContent)
}

// ThreadMutingDelete handles POST /api/notes/thread-muting/delete.
func (h *Handler) ThreadMutingDelete(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req struct {
		NoteID string `json:"noteId"`
	}
	if err := c.Bind(&req); err != nil || req.NoteID == "" {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "noteId is required.", "3d81ceae-475f-4600-b2a8-2bc116157532"))
	}
	if h.threadMutingRepo == nil || h.noteRepo == nil {
		return c.JSON(http.StatusInternalServerError, apierr.Error("INTERNAL_ERROR", "Internal error.", "5d37dbcb-891e-41ca-a3d6-e690c97775ac"))
	}
	note, err := h.noteRepo.FindByID(req.NoteID)
	if err != nil && !repository.IsNotFound(err) {
		// **DB 障害を not-found に丸めない** (#2792)。
		return c.JSON(http.StatusInternalServerError, apierr.InternalError())
	}
	if err != nil || note == nil {
		return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_NOTE", "No such note.", "bddd57ac-ceb3-b29d-4334-86ea5fae481a"))
	}
	// Delete は冪等 (該当行が無くてもエラーにしない)。
	if err := h.threadMutingRepo.Delete(user.ID, threadIDForMute(note)); err != nil {
		return c.JSON(http.StatusInternalServerError, apierr.Error("INTERNAL_ERROR", "Internal error.", "5d37dbcb-891e-41ca-a3d6-e690c97775ac"))
	}
	return c.NoContent(http.StatusNoContent)
}

// PollsRecommendation handles POST /api/notes/polls/recommendation.
//
// 旧実装は常に [] を返すスタブだった (#1538)。本家 recommendation.ts 同様、
// ローカル public で未期限切れの poll のうち、自分の投稿でない / 未投票 /
// 投稿者を mute していないものを noteId DESC で返す (excludeChannels で
// チャンネル poll を除外可)。可視性は public 限定なので追加 gate は不要。
func (h *Handler) PollsRecommendation(c *echo.Context) error {
	user := middleware.GetUser(c)
	var req struct {
		Limit  *jsnum.Int `json:"limit"`
		Offset jsnum.Int  `json:"offset"`
		// upstream recommendation.ts:35 は excludeChannels を boolean で受け、
		// true のとき全 channel poll を除外する (#1765。以前は []string だった)。
		ExcludeChannels bool `json:"excludeChannels"`
	}
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	if h.pollRepo == nil || h.noteRepo == nil {
		return c.JSON(http.StatusOK, []entity.NoteEntity{})
	}
	limit, limitOK := pagination.ResolveLimit(req.Limit.IntPtr(), 10, 100)
	if !limitOK {
		return apierr.JSONInvalidParam(c)
	}
	var muted []string
	if h.mutingRepo != nil {
		muted, _ = h.mutingRepo.ListMuteeIDs(user.ID)
	}
	noteIDs, err := h.pollRepo.ListRecommendation(user.ID, muted, req.ExcludeChannels, limit, int(req.Offset))
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	if len(noteIDs) == 0 {
		return c.JSON(http.StatusOK, []entity.NoteEntity{})
	}
	notes, err := h.noteRepo.FindManyByIDsWithUser(noteIDs)
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	// FindManyByIDsWithUser は noteIDs の順序 (noteId DESC) を保持する。
	return c.JSON(http.StatusOK, h.packMany(c.Request().Context(), notes, user))
}

// existingDraftVisibleUsers narrows the recipients of a draft to the users that
// exist, like notes/create does when the draft is published.
//
// 本家の下書きは送られた id をそのまま持つので、実在しない id は投稿するときに落ちる
// だけで結果は変わらない。列の長さ (32) を超える id で保存が 500 になるのを防ぐ。
func (h *Handler) existingDraftVisibleUsers(ids []string) ([]string, error) {
	if len(ids) == 0 || h.userRepo == nil {
		return ids, nil
	}
	return h.userRepo.FilterExistingIDsOnPrimary(ids)
}

// packWrittenDraft packs a draft that was just saved. 保存は済んでいるので、中身を
// 読めなくても失敗にしない。500 を返すと、やり直しで同じ下書きが増える。
func (h *Handler) packWrittenDraft(ctx context.Context, viewer *model.User, d *model.NoteDraft) map[string]any {
	packed, err := h.packDraft(ctx, viewer, d, nil)
	if err != nil {
		slog.Warn("notes/drafts: packed the saved draft without some of its contents", "draftId", d.ID, "err", err)
	}
	return packed
}

// packDraft renders a NoteDraft into the upstream-compatible shape. 旧実装は
// text/cw/visibility/localOnly/fileIds しか出さず、reactionAcceptance /
// visibleUserIds / replyId / renoteId / channelId / hashtag / poll /
// scheduledAt / isActuallyScheduled / user / files を欠いていた。
//
// reply / renote / channel の解決済みオブジェクトは現状 null で返す (ID は
// 出すので frontend は再取得可能)。files は driveFileRepo から解決する。
// packDraft packs a draft. fileByID, when non-nil, is a pre-resolved DriveFile
// map (List uses it to batch all drafts' files in one query, avoiding N+1).
// When nil, files are resolved per-draft (single create/update/show path).
//
// The error reports the contents that could not be read. The map is packed
// without them even then, for the callers that must answer anyway. A file, note
// or channel that no longer exists is not an error.
func (h *Handler) packDraft(ctx context.Context, viewer *model.User, d *model.NoteDraft, fileByID map[string]entity.DriveFileEntity) (map[string]any, error) {
	const tsFmt = "2006-01-02T15:04:05.000Z"
	visibleUserIDs := []string(d.VisibleUserIDs)
	if visibleUserIDs == nil {
		visibleUserIDs = []string{}
	}
	fileIDs := []string(d.FileIDs)
	if fileIDs == nil {
		fileIDs = []string{}
	}
	files, packErr := h.draftFiles(fileIDs, fileByID)
	result := map[string]any{
		"id":                  d.ID,
		"userId":              d.UserID,
		"text":                d.Text,
		"cw":                  d.CW,
		"visibility":          d.Visibility,
		"localOnly":           d.LocalOnly,
		"reactionAcceptance":  d.ReactionAcceptance,
		"visibleUserIds":      visibleUserIDs,
		"fileIds":             fileIDs,
		"replyId":             d.ReplyID,
		"renoteId":            d.RenoteID,
		"channelId":           d.ChannelID,
		"hashtag":             d.Hashtag,
		"isActuallyScheduled": d.IsActuallyScheduled,
		"files":               files,
	}
	// upstream NoteDraftEntityService.pack (detail) は replyId/renoteId set 時のみ
	// reply/renote を解決し (見つからなければ null)、未設定なら key を省略する
	// (#1948-19)。reply は detail:false、renote は detail:true 相当。
	if d.ReplyID != nil {
		// reply は upstream で detail:false (clippedCount/poll/myReaction/nested embed 省略、#2016)。
		reply, err := h.packDraftNote(ctx, viewer, *d.ReplyID, false)
		packErr = errors.Join(packErr, err)
		result["reply"] = reply
	}
	if d.RenoteID != nil {
		// renote は detail:true。
		renote, err := h.packDraftNote(ctx, viewer, *d.RenoteID, true)
		packErr = errors.Join(packErr, err)
		result["renote"] = renote
	}
	// channel は channelId set かつ channel が見つかったときだけ {id,name,color,
	// isSensitive,allowRenoteToExternal,userId} を出力、それ以外は key 省略 (#1948-19)。
	if d.ChannelID != nil {
		ch, err := h.packDraftChannel(*d.ChannelID)
		packErr = errors.Join(packErr, err)
		if ch != nil {
			result["channel"] = ch
		}
	}
	if t, err := h.idGen.ParseTime(d.ID); err == nil {
		result["createdAt"] = t.UTC().Format(tsFmt)
	}
	// upstream schema: scheduledAt は number (ms epoch)。createdAt は ISO 文字列
	// だが scheduledAt は getTime() なので number で返す。
	if d.ScheduledAt != nil {
		result["scheduledAt"] = d.ScheduledAt.UnixMilli()
	} else {
		result["scheduledAt"] = nil
	}
	// poll: hasPoll のときだけ object、それ以外は null (upstream schema)。
	if d.HasPoll {
		choices := []string(d.PollChoices)
		if choices == nil {
			choices = []string{}
		}
		poll := map[string]any{
			"choices":      choices,
			"multiple":     d.PollMultiple,
			"expiredAfter": d.PollExpiredAfter,
		}
		// upstream は expiresAt: pollExpiresAt?.toISOString() で、nil のとき key を
		// 省略する (undefined。null ではない、#1948-19)。
		if d.PollExpiresAt != nil {
			poll["expiresAt"] = d.PollExpiresAt.UTC().Format(tsFmt)
		}
		result["poll"] = poll
	} else {
		result["poll"] = nil
	}
	if d.User != nil {
		result["user"] = h.entityPacker.PackUserLite(d.User)
	}
	return result, packErr
}

// packDraftNote resolves a draft's reply/renote target Note and packs it for the
// viewer, returning nil when the note no longer exists (upstream
// nullIfEntityNotFound). noteRepo 未配線時も nil (#1948-19)。
func (h *Handler) packDraftNote(ctx context.Context, viewer *model.User, noteID string, detail bool) (any, error) {
	if h.noteRepo == nil {
		return nil, nil
	}
	n, err := h.noteRepo.FindByIDWithUser(noteID)
	if err != nil && !repository.IsNotFound(err) {
		return nil, fmt.Errorf("load note %s: %w", noteID, err)
	}
	if err != nil || n == nil {
		return nil, nil
	}
	// 退会した作者のノートは、notes/show と同じくモデレーターにだけ見せる。
	if notesfilter.IsDeletedLocalAuthor(n.User) && !h.viewerIsModerator(viewer) {
		return nil, nil
	}
	// packMany は timeline 用 hard-mute drop を行い非可視 note を漏らすため使わない。
	// packReferencedNote が hard-mute skip + visibility hide を行う (#1948-19)。
	// reply は detail:false、renote は detail:true で pack する (#2016)。
	return h.packReferencedNote(ctx, n, viewer, detail), nil
}

// packDraftChannel resolves a draft's channel into the upstream NoteDraft.channel
// summary {id,name,color,isSensitive,allowRenoteToExternal,userId}, or nil when
// the channel is missing / channelRepo unwired so the caller omits the key (#1948-19).
func (h *Handler) packDraftChannel(channelID string) (map[string]any, error) {
	if h.channelRepo == nil {
		return nil, nil
	}
	ch, err := h.channelRepo.FindByID(channelID)
	if err != nil && !repository.IsNotFound(err) {
		return nil, fmt.Errorf("load channel %s: %w", channelID, err)
	}
	if err != nil || ch == nil {
		return nil, nil
	}
	return map[string]any{
		"id":                    ch.ID,
		"name":                  ch.Name,
		"color":                 ch.Color,
		"isSensitive":           ch.IsSensitive,
		"allowRenoteToExternal": ch.AllowRenoteToExternal,
		"userId":                ch.UserID,
	}, nil
}

// draftFiles resolves a draft's fileIds to packed DriveFiles in order. When
// fileByID is provided (List batch path) it is used directly; otherwise a
// per-draft FindByIDs query runs. Returns a non-nil slice ([] when empty or on
// error).
func (h *Handler) draftFiles(fileIDs []string, fileByID map[string]entity.DriveFileEntity) ([]entity.DriveFileEntity, error) {
	out := make([]entity.DriveFileEntity, 0, len(fileIDs))
	if len(fileIDs) == 0 {
		return out, nil
	}
	if fileByID == nil {
		var err error
		if fileByID, err = h.resolveDraftFileMap(fileIDs); err != nil {
			return out, err
		}
	}
	for _, fid := range fileIDs {
		if f, ok := fileByID[fid]; ok {
			out = append(out, f)
		}
	}
	return out, nil
}

// resolveDraftFileMap fetches+packs DriveFiles for the given ids into a map.
func (h *Handler) resolveDraftFileMap(fileIDs []string) (map[string]entity.DriveFileEntity, error) {
	m := map[string]entity.DriveFileEntity{}
	if len(fileIDs) == 0 || h.driveFileRepo == nil {
		return m, nil
	}
	rows, err := h.driveFileRepo.FindByIDs(fileIDs)
	if err != nil {
		return nil, fmt.Errorf("load drive files: %w", err)
	}
	for _, f := range rows {
		m[f.ID] = h.entityPacker.PackDriveFile(f, h.idGen)
	}
	return m, nil
}

// hasPluginOptions reports whether options carries anything but null: an
// object with a non-null entry, or a value of another type.
//
// **下書きと予約投稿は pluginOptions を受け取れない。** 下書きには指定を残す場所が
// 無く、黙って捨てると、絞ったつもりのノートが予約の時刻に絞られないまま連合する。
// notes/create と同じく、null の項目は送られなかったものとして扱う (#4199)。
//
// **型を確かめるのはここで行う。** map で Bind すると、文字列や配列で送られたときに
// Bind が失敗し、`Invalid parameters.` (update では的外れな `draftId is required.`)
// になる。受け取れないことを同じ文言で返す (#4202)。
func hasPluginOptions(options json.RawMessage) bool {
	var v any
	if len(options) == 0 || json.Unmarshal(options, &v) != nil || v == nil {
		return false
	}
	entries, ok := v.(map[string]any)
	if !ok {
		return true
	}
	for _, entry := range entries {
		if entry != nil {
			return true
		}
	}
	return false
}

func jsonDraftPluginOptionsUnsupported(c *echo.Context) error {
	return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "pluginOptions cannot be used with drafts.", apierr.UUIDInvalidParam))
}

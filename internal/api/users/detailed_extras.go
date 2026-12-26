package users

import (
	"context"

	"github.com/elythia-network/elythia/internal/api/notehide"
	"github.com/elythia-network/elythia/internal/core/notesfilter"
	"github.com/elythia-network/elythia/internal/core/userpack"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// FillDetailedExtrasMany fills movedTo / alsoKnownAs, pinnedNoteIds /
// pinnedNotes and pinnedPageId / pinnedPage for every user of a list response,
// mirroring upstream UserEntityService.packMany. It satisfies
// userpack.DetailExtrasMany.
//
// 本家 packMany はピン留めを閲覧者がいるときだけ IN でまとめて引き、匿名の
// 閲覧者には空で返す (pinNotes が空の Map のまま pack に渡る)。ピン留めの
// ページと移行先は利用者ごとに解決する。mk-go はピン留めのノートとページを
// まとめて引き、利用者の数に比例して問い合わせが増えないようにする。
func (h *Handler) FillDetailedExtrasMany(ctx context.Context, viewer *model.User, targets []userpack.DetailTarget) {
	if len(targets) == 0 {
		return
	}
	users := make([]*model.User, len(targets))
	lites := make([]*entity.UserLite, len(targets))
	for i, t := range targets {
		users[i], lites[i] = t.User, &t.Detailed.UserLite
	}
	h.fillUserLites(users, lites)
	h.fillExtras(ctx, viewer, targets, false)
}

// listPacker returns the packer of the UserDetailed lists this handler serves
// (explore, pinned-users, recommendation, search, ...). It is built from the
// handler's own dependencies, so it needs no extra wiring.
//
// 一覧の組み方を userpack.Packer.DetailedMany に一本化する。handler ごとに
// PackUserDetailed から組むと、モデレーター向けの項目や関係のまとめ引きを
// 経路ごとに書き忘れる (#3330 で explore・pinned-users・recommendation が
// moderationNote を欠き、関係を利用者ごとに 10 回引いていた)。
func (h *Handler) listPacker() *userpack.Packer {
	l := userpack.Lookups{
		Instances:  h.instanceLookup(),
		Emojis:     h.emojiLookup(),
		Relations:  h.viewerRelationRepos(),
		ExtrasMany: h,
	}
	if h.moderatorChecker != nil {
		l.Moderators = h.moderatorChecker
	}
	return userpack.New(h.entityPacker, l, h.idGen)
}

// packDetailedMany packs users as upstream packMany(users, me, {schema:
// 'UserDetailed'}) does. profiles may miss users (their counts stay closed).
func (h *Handler) packDetailedMany(ctx context.Context, viewer *model.User, users []*model.User, profiles map[string]*model.UserProfile) []entity.UserDetailed {
	return h.listPacker().DetailedMany(ctx, viewer, users, profiles)
}

// packDetailedAll is packDetailedMany serialized like meself.Packer.Pack: the
// viewer's own entry becomes MeDetailed (upstream pack returns MeDetailed when
// isDetailed && isMe).
func (h *Handler) packDetailedAll(ctx context.Context, viewer *model.User, users []*model.User, profiles map[string]*model.UserProfile) []any {
	packed := h.packDetailedMany(ctx, viewer, users, profiles)
	out := make([]any, len(users))
	for i, u := range users {
		out[i] = h.selfPacker.Pack(ctx, packed[i], u, profiles[u.ID], viewer)
	}
	return out
}

// fillUserLites resolves instance / emojis of the packed users of a list
// response in one batch (本家 packMany の instance と emojis)。
func (h *Handler) fillUserLites(users []*model.User, lites []*entity.UserLite) {
	entity.FillUserLites(h.instanceLookup(), h.emojiLookup(), users, lites)
}

// packLites packs users as upstream packMany(users) packs UserLite lists:
// instance and emojis are resolved in one batch.
func (h *Handler) packLites(users []*model.User) []entity.UserLite {
	out := make([]entity.UserLite, len(users))
	lites := make([]*entity.UserLite, len(users))
	h.entityPacker.PrimeBadgeRoles(users)
	for i, u := range users {
		out[i] = h.entityPacker.PackUserLite(u)
		lites[i] = &out[i]
	}
	h.fillUserLites(users, lites)
	return out
}

// packLitesByID is packLites keyed by user ID, for responses that embed the
// same user in several rows.
func (h *Handler) packLitesByID(users []*model.User) map[string]entity.UserLite {
	lites := h.packLites(users)
	out := make(map[string]entity.UserLite, len(lites))
	for i, u := range users {
		out[u.ID] = lites[i]
	}
	return out
}

// reactionUsers returns the distinct reactors of rows.
func reactionUsers(rows []*model.NoteReaction) []*model.User {
	seen := make(map[string]struct{}, len(rows))
	out := make([]*model.User, 0, len(rows))
	for _, r := range rows {
		if r.User == nil {
			continue
		}
		if _, ok := seen[r.User.ID]; ok {
			continue
		}
		seen[r.User.ID] = struct{}{}
		out = append(out, r.User)
	}
	return out
}

// fillExtras is the shared body of FillDetailedExtras (single pack) and
// FillDetailedExtrasMany (packMany). pinsForAnonymous selects the single-pack
// rule that also shows the pins to an anonymous viewer.
func (h *Handler) fillExtras(ctx context.Context, viewer *model.User, targets []userpack.DetailTarget, pinsForAnonymous bool) {
	if len(targets) == 0 {
		return
	}
	for _, t := range targets {
		// 移行先・別名は設定している利用者だけ引くので、一覧でも問い合わせは
		// その人数分に限られる。
		t.Detailed.ResolveMoveTargets(t.User, h.resolveUserIDByURI)
	}
	if viewer != nil || pinsForAnonymous {
		h.fillPinnedNotes(ctx, viewer, targets)
	}
	h.fillPinnedPages(viewer, targets)
}

// listPinnedNoteIDs returns each user's pinned note IDs ordered by pin id DESC.
//
// 本家 pack は `orderBy('pin.id', 'DESC')`、packMany も同じ順に並べ直す。
func (h *Handler) listPinnedNoteIDs(targets []userpack.DetailTarget) map[string][]string {
	out := map[string][]string{}
	if h.piningRepo == nil {
		return out
	}
	add := func(pins []*model.UserNotePining) {
		for _, p := range pins {
			out[p.UserID] = append(out[p.UserID], p.NoteID)
		}
	}
	if batch, ok := h.piningRepo.(repository.UserNotePiningBatchReader); ok && len(targets) > 1 {
		ids := make([]string, 0, len(targets))
		for _, t := range targets {
			ids = append(ids, t.User.ID)
		}
		if pins, err := batch.ListByUsers(ids); err == nil {
			add(pins)
		}
		return out
	}
	for _, t := range targets {
		if pins, err := h.piningRepo.ListByUser(t.User.ID); err == nil {
			add(pins)
		}
	}
	return out
}

// fillPinnedNotes populates PinnedNoteIDs / PinnedNotes.
//
// 設計メモ — PinnedNoteIDs を visibility filter 前の生 ID 配列で返す理由 (#1489):
//
//   - pin = author の意図的な self-disclosure 行為。「followers にだけ見せる
//     note を profile に固定する」と author が選んだ時点で、pinnedNoteIds が
//     viewer に露出することは upstream Misskey TS でも同 shape (drop-in 互換)。
//   - notes/show ShowForAPI doctrine の境界線上だが、author 自身が pin を選んで
//     いる以上、ID-known な viewer に content が返るのは「意図された情報開示」
//     の範疇とする (#1489 で議論)。
//   - PinnedNotes 本体 (= 中身の埋め込み) は FilterVisible で絞るため、profile
//     表示上は viewer から見えない pin はカード化されない。
//   - pinning は per-user 上限が厳しい (= 数件) ので mass enumeration リスクは
//     低い。
//
// この設計は Option A (現状維持 = upstream-aligned) を採用した結果 (#1489
// wontfix)。Option B (IDs も filter) は frontend drop-in 互換と「author 意図」
// に逆行するため不採用。
func (h *Handler) fillPinnedNotes(ctx context.Context, viewer *model.User, targets []userpack.DetailTarget) {
	pinned := h.listPinnedNoteIDs(targets)
	if len(pinned) == 0 {
		return
	}
	all := make([]string, 0)
	for _, t := range targets {
		if ids := pinned[t.User.ID]; len(ids) > 0 {
			// PinnedNoteIDs は意図的に filter 前の生 IDs (上記設計メモ参照)。
			t.Detailed.PinnedNoteIDs = ids
			all = append(all, ids...)
		}
	}
	if h.noteRepo == nil {
		return
	}
	primary, ok := h.noteRepo.(repository.NotePrimaryReader)
	if !ok {
		return
	}
	notes, err := primary.FindManyByIDsWithUserOnPrimary(all)
	if err != nil {
		return
	}
	notes = notesfilter.FilterVisible(viewer, notes, h.followingRepo)
	entities := h.entityPacker.PackNotes(ctx, notes, h.idGen, h.instanceLookup(), h.emojiLookup(), h.reactionReader())
	h.fieldRes.Apply(entities, viewer)
	// 引用元・返信先が退会したローカルの利用者のノートなら、notes/show と同じく
	// モデレーター以外には本文を伏せる (#4385)。ピン留めは対象の利用者のノートなので
	// 落とさない。
	if !h.isModerator(viewer) {
		modelByID := make(map[string]*model.Note, len(notes))
		for _, n := range notes {
			modelByID[n.ID] = n
		}
		for i := range entities {
			notehide.HideDeletedLocalEmbeds(modelByID[entities[i].ID], &entities[i])
		}
	}
	byID := make(map[string]entity.NoteEntity, len(entities))
	for _, e := range entities {
		byID[e.ID] = e
	}
	for _, t := range targets {
		ids := pinned[t.User.ID]
		if len(ids) == 0 {
			continue
		}
		mine := make([]entity.NoteEntity, 0, len(ids))
		for _, nid := range ids {
			if e, ok := byID[nid]; ok {
				mine = append(mine, e)
			}
		}
		h.noteHider.HideProfilePinnedNotes(viewer, mine, t.User.ID)
		packed := make([]any, 0, len(mine))
		for _, pn := range mine {
			packed = append(packed, pn)
		}
		t.Detailed.PinnedNotes = packed
	}
}

// fillPinnedPages populates PinnedPageID / PinnedPage from the profiles.
func (h *Handler) fillPinnedPages(viewer *model.User, targets []userpack.DetailTarget) {
	var pageIDs []string
	for _, t := range targets {
		if t.Profile != nil && t.Profile.PinnedPageID != nil && *t.Profile.PinnedPageID != "" {
			t.Detailed.PinnedPageID = t.Profile.PinnedPageID
			pageIDs = append(pageIDs, *t.Profile.PinnedPageID)
		}
	}
	if len(pageIDs) == 0 || h.pageRepo == nil {
		return
	}
	pages := map[string]*model.Page{}
	// 読み出しに失敗したときは、private かどうかが分からない。ID を残すと
	// private の Page の ID が出うるので、そのときは他人には ID も出さない (#3479)。
	lookupFailed := false
	if len(pageIDs) == 1 {
		p, err := h.pageRepo.FindByID(pageIDs[0])
		switch {
		case err == nil && p != nil:
			pages[p.ID] = p
		case err != nil && !repository.IsNotFound(err):
			lookupFailed = true
		}
	} else if rows, err := h.pageRepo.FindManyByIDs(pageIDs); err == nil {
		for _, p := range rows {
			pages[p.ID] = p
		}
	} else {
		lookupFailed = true
	}
	for _, t := range targets {
		if t.Detailed.PinnedPageID == nil {
			continue
		}
		p := pages[*t.Detailed.PinnedPageID]
		if pinnedPageVisibleTo(p, viewer) {
			// golden Page は user 必須。pinnedPage は profile user 自身の page
			// なので owner=u を渡して user (UserLite) を埋める (#1266 follow-up)。
			t.Detailed.PinnedPage = h.entityPacker.PackPageWithContext(p, entity.PackPageContext{IDGen: h.idGen, Owner: t.User})
		} else if p != nil || (lookupFailed && (viewer == nil || t.User == nil || viewer.ID != t.User.ID)) {
			// private の Page は ID も出さない (#3479)。ID が出ると、作者以外に
			// private の Page を持っていることと、その ID が分かる。
			//
			// Page が無いときは ID を残す。本家は pinnedPageId に FK
			// (ON DELETE SET NULL) があり削除済みの ID は残らないが、Elythia で作った
			// DB には FK が無く ID が残る (#3479 より前からの差)。
			t.Detailed.PinnedPageID = nil
		}
	}
}

package federation

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/elythia-network/elythia/internal/activitypub"
	corenote "github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/core/notedelivery"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// NoteDeliveryHook implements core/note.FederationHook by rendering a Create
// activity and dispatching it through DeliverService.
//
// 配信先は visibility に応じて変える:
//   - public/home/followers: フォロワーへ
//   - specified: visibleUserIds の中のリモートユーザーへ
//   - localOnly: 何もしない
//
// pure renote (text/cw/file/poll を伴わない renote) は Create ではなく
// Announce activity として配信する。
// RelayBroadcaster is the subset of core/relay.Service used by the note
// delivery hook to fan a public Create activity out to every accepted
// relay's inbox. nil を許容 (relay 未構築時は no-op)。
type RelayBroadcaster interface {
	DeliverToAccepted(ctx context.Context, signerUserID string, activity any) error
}

type NoteDeliveryHook struct {
	deliver  *DeliverService
	renderer *activitypub.Renderer
	urls     *activitypub.URLBuilder
	idGen    id.Generator
	userRepo repository.UserRepository
	noteRepo repository.NoteRepository

	relay RelayBroadcaster
	// quotes は引用の承認 (FEP-044f) を取りに行く (#3234)。nil なら何もしない。
	quotes QuoteApprovalRequester
	// rules はプラグインが絞った配送先 (#4199)。nil なら絞らない。
	rules *notedelivery.Registry
	// renderRetryDelays は renderForDelivery の待ち時間。
	renderRetryDelays []time.Duration
}

// defaultRenderRetryDelays are the waits before each new attempt to render a
// note for delivery. hookの枠を握ったまま待つので、短い瞬断を越えられる長さに留める。
var defaultRenderRetryDelays = []time.Duration{500 * time.Millisecond, 2 * time.Second}

// renderForDelivery renders an activity of a local note (or reads what one
// needs), trying again after a failed read. It reports false when there is
// nothing to deliver.
//
// **描画に失敗したら、欠けたまま配らずにやり直す。** 添付や返信先の抜けたノートを
// 配ると、相手はそれを正しい中身として保存する。このhookには再試行の仕組みが無い
// ので、ここで少し待ってやり直し、それでも読めなければ配らない (本家もrenderNoteの
// 例外で配送をやめる)。
//
// It also returns the note it rendered: the given one, or the row read again when
// the note was edited while waiting.
func renderForDelivery[T any](h *NoteDeliveryHook, note *model.Note, render func(*model.Note) (T, error)) (T, *model.Note, bool) {
	var zero T
	activity, err := render(note)
	if err == nil {
		return activity, note, true
	}
	for _, delay := range h.renderRetryDelays {
		slog.Warn("note delivery: preparing the activity failed; retrying", "noteId", note.ID, "delay", delay, "err", err)
		time.Sleep(delay)
		// **待つ間に消されたか編集されたかを、主DBで見直す。** 消されていたら配らない。
		// Deleteを先に受け取った相手に、消したノートが後から届いて残ってしまう。編集されて
		// いたら新しい行で描画する。手元の行のままだと、編集のUpdateの後に古い本文が出る。
		current, ferr := currentNote(h.noteRepo, note.ID)
		if repository.IsNotFound(ferr) {
			return zero, nil, false
		}
		if ferr != nil {
			err = ferr
			continue
		}
		if !sameTime(current.UpdatedAt, note.UpdatedAt) {
			note = current
		}
		if activity, err = render(note); err == nil {
			return activity, note, true
		}
	}
	slog.Error("note delivery: preparing the activity failed; giving up", "noteId", note.ID, "err", err)
	return zero, nil, false
}

// foundOrNil turns the error of a missing row into a nil row, so that
// renderForDelivery only tries again after a failed read.
func foundOrNil[T any](row *T, err error) (*T, error) {
	if repository.IsNotFound(err) {
		return nil, nil
	}
	return row, err
}

// currentNote reads a note with its relations, on the primary when the
// repository can.
func currentNote(notes repository.NoteRepository, noteID string) (*model.Note, error) {
	if primary, ok := notes.(repository.NotePrimaryReader); ok {
		return primary.FindByIDWithRelationsOnPrimary(noteID)
	}
	return notes.FindByIDWithRelations(noteID)
}

// sameTime reports whether a and b are both nil or the same instant.
func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

// ruleFor returns the delivery rule of a local note.
func (h *NoteDeliveryHook) ruleFor(note *model.Note) notedelivery.Rule {
	return liveNoteRule(h.rules, h.noteRepo, note.ID)
}

// existingNoteChecker reads which notes still exist, on the primary.
type existingNoteChecker interface {
	ExistingNoteIDsOnPrimary(ids []string) ([]string, error)
}

// liveNoteRule returns the delivery rule of a local note, or
// [notedelivery.DenyAll] once the note is gone.
//
// **条件を読んだ後に、ノートがまだあるかをprimaryで確かめる (#4202)。** ノートの
// 削除は、ノートの行を消した後に、プラグインが書いた条件の行を裏で片付ける
// (退会のジョブも、ノートを消した後に片付ける)。配送が枠を待つ間に削除と
// 片付けが先に済むと、条件の行が無いノートは絞らないと読まれ、外したサーバーの
// フォロワーにも届く。片付けはノートを消した後なので、条件を読んだ時点で
// 片付けが始まっていれば、続けて確かめるときにはノートも無い。
//
// 絞っている条件でも確かめる。片付けはプラグインを1つずつ順に消すので、複数の
// プラグインが条件を付けたノートは、片付けの途中を読むと一部の条件だけが残る。
// 残った条件で絞っていても、片付けたプラグインが外したサーバーには届いてしまう。
// 確かめないのは、全部を拒む条件のとき (読んだ条件で誰にも配らない) と、
// プラグインの無いサーバー (片付ける行がそもそも無い) だけ。確かめられなければ
// 配らない。
func liveNoteRule(rules *notedelivery.Registry, notes existingNoteChecker, noteID string) notedelivery.Rule {
	rule := rules.Rule(context.Background(), noteID)
	if rule.DeniesAll() || rules.Empty() {
		return rule
	}
	found, err := notes.ExistingNoteIDsOnPrimary([]string{noteID})
	if err != nil {
		slog.Warn("note delivery: checking that the note still exists failed; not federating it",
			"noteId", noteID, "err", err)
		return notedelivery.DenyAll
	}
	if len(found) == 0 {
		return notedelivery.DenyAll
	}
	return rule
}

// hostOf returns a remote user's host, or "" for a local user.
func hostOf(u *model.User) string {
	if u == nil || u.Host == nil {
		return ""
	}
	return *u.Host
}

// deliverToFollowersByRule delivers body to the author's followers that rule
// allows, and returns the inboxes it enqueued to (nil on error).
// 絞っていないノートは、今までと同じく全てのフォロワーへ送る。
func deliverToFollowersByRule(d *DeliverService, authorID string, body []byte, rule notedelivery.Rule) (map[string]bool, error) {
	if !rule.Restricted() {
		return d.DeliverToFollowersCollect(authorID, body, nil)
	}
	return d.DeliverToFollowersCollect(authorID, body, rule.Allows)
}

// QuoteApprovalRequester obtains FEP-044f approvals for local quotes (#3234).
type QuoteApprovalRequester interface {
	Prepare(note *model.Note, author *model.User) error
	RequestApproval(note *model.Note, author *model.User) error
}

// SetQuoteOutbox wires the quote approval flow. nil で無効 (初期状態)。
func (h *NoteDeliveryHook) SetQuoteOutbox(q QuoteApprovalRequester) {
	h.quotes = q
}

// NewNoteDeliveryHook constructs a NoteDeliveryHook. rules is the plugins
// that narrow where local notes federate (#4199); nil means none.
//
// **rules は構築子の引数で受ける。** 後から渡す形だと、渡し忘れてもビルドも
// テストも通り、絞ったつもりのノートが全フォロワーと relay へ流れる。
func NewNoteDeliveryHook(
	deliver *DeliverService,
	renderer *activitypub.Renderer,
	urls *activitypub.URLBuilder,
	idGen id.Generator,
	userRepo repository.UserRepository,
	noteRepo repository.NoteRepository,
	rules *notedelivery.Registry,
) *NoteDeliveryHook {
	return &NoteDeliveryHook{
		deliver:  deliver,
		renderer: renderer,
		urls:     urls,
		idGen:    idGen,
		userRepo: userRepo,
		noteRepo: noteRepo,
		rules:    rules,

		renderRetryDelays: defaultRenderRetryDelays,
	}
}

// SetRelayBroadcaster wires the relay fan-out target. nil を渡せば
// relay 配送を無効化できる (初期状態)。
func (h *NoteDeliveryHook) SetRelayBroadcaster(r RelayBroadcaster) {
	h.relay = r
}

// OnNoteCreated is invoked by NoteCreateService once a note has been
// persisted. リモートユーザーが投稿した note は (取り込み経由で生成された場合
// 含め) リモート発信なので連合配信しない。
func (h *NoteDeliveryHook) OnNoteCreated(note *model.Note, author *model.User) {
	if note == nil || author == nil {
		return
	}
	if !author.IsLocal() {
		return
	}
	if note.LocalOnly {
		return
	}

	// **配送先の絞り込みを先に読む (#4199)。** 読めなければ
	// DenyAll になり、リモートのどこにも配らない。
	rule := h.ruleFor(note)

	// 純粋なリノートは Create ではなく Announce として配信する。
	if corenote.IsPureRenote(note) {
		h.deliverAnnounce(note, author, rule)
		return
	}

	// ローカル同士の引用の承認は Create を描画する前に発行する (最初の Create から
	// quoteAuthorization が付く)。失敗しても配送は止めない (承認が無いだけ)。
	if h.quotes != nil {
		if err := h.quotes.Prepare(note, author); err != nil {
			slog.Warn("note delivery: prepare quote approval failed", "noteId", note.ID, "err", err)
		}
	}

	create, note, ok := renderForDelivery(h, note, func(n *model.Note) (*activitypub.Create, error) {
		return h.renderer.RenderCreate(n, h.idGen)
	})
	if !ok {
		return
	}
	// renderer 由来の Create は string/[]string/Note (string fields のみ) で
	// 構成されるため json.Marshal が失敗するケースは存在しない。
	body, _ := json.Marshal(create)

	// フォロワーへ積んだ inbox。1:1 の配送で、ここに含まれる相手を省く (#4223)。
	var followerInboxes map[string]bool
	switch note.Visibility {
	case model.NoteVisibilityPublic, model.NoteVisibilityHome, model.NoteVisibilityFollowers:
		sent, err := deliverToFollowersByRule(h.deliver, author.ID, body, rule)
		if err != nil {
			slog.Warn("note delivery: deliver to followers failed",
				"noteId", note.ID, "err", err)
		}
		followerInboxes = sent
	case model.NoteVisibilitySpecified:
		h.deliverToSpecified(author, note, body, rule)
	}

	// 以下の remote user にも直接配信する。フォロワー配信だけでは相手に
	// 届かず、リプライ / 引用リノート / メンション通知が発生しない。
	//   - メンションされたリモートユーザー (note.Mentions の解決済み ID。本文・CW・
	//     投票の選択肢から作成時に解決したもの。#3330)
	//   - リプライ対象 (ReplyID) の作者がリモートの場合
	//   - 引用リノート (Renote + text/cw/files/poll) の renote 元作者がリモートの場合
	// 同じ利用者へ重ねて送らないよう、user ID の seen map を共有する (#369)。
	// フォロワーへ送った inbox で届く相手には送らない (#4223)。
	h.deliverToDirectRecipients(author, note, body, rule, followerInboxes)

	// リモートの投稿の引用は、Create の後に作者へ承認を求める。
	if h.quotes != nil {
		if err := h.quotes.RequestApproval(note, author); err != nil {
			slog.Warn("note delivery: request quote approval failed", "noteId", note.ID, "err", err)
		}
	}

	// public な note のみ relay に fanout する。relay は AS Public addressed
	// activity しか受け付けないため、home/followers/specified はスキップ。
	// 配送先を絞ったノートも流さない。relay は受け取ったものを加盟する全サーバーへ
	// 配り直すので、ホストで絞れない (#4199)。
	if note.Visibility == model.NoteVisibilityPublic && h.relay != nil && !rule.Restricted() {
		if err := h.relay.DeliverToAccepted(context.Background(), author.ID, create); err != nil {
			slog.Warn("note delivery: relay fanout failed",
				"noteId", note.ID, "err", err)
		}
	}
}

// deliverToDirectRecipients は mention / reply target / quote renote target の
// 3 経路から remote user を集めて dedup した上で Create activity を直接
// 各 inbox へ送る。
//
// ローカル DB にキャッシュ済みの user だけを対象にする (未解決のリモート
// user は webfinger を叩かない)。local user は連合配信の対象外。
//
// rule が許さないホストの利用者は、メンションされていても返信先でも外す
// (#4199)。
//
// followerInboxes は、同じ activity をフォロワーへ積んだ inbox。相手の
// sharedInbox (か 1:1 で使う inbox) がその中にあれば送らない (#4223)。本家の
// `ApDeliverManagerService.execute` も、フォロワーの inbox を先に集めて、
// direct recipe の sharedInbox が既にあれば skip する。shared inbox に届いた
// activity は、受け取ったサーバーがメンションや返信の相手にも届けるので、
// 1:1 でもう 1 通送ると、署名と HTTP の往復と相手の受信処理が無駄になる。
// DM (specified) はフォロワーへ配らないので、followerInboxes は空で省かない。
func (h *NoteDeliveryHook) deliverToDirectRecipients(author *model.User, note *model.Note, body []byte, rule notedelivery.Rule, followerInboxes map[string]bool) {
	if note == nil {
		return
	}
	seen := make(map[string]struct{})
	// specified の宛先は deliverToSpecified が配り終えている。返信先の作者は
	// 作成時に宛先へ足されるので、ここで除かないと同じ相手へ 2 回配る (#3330)。
	// 本家は DeliverManager が宛先を 1 つの集合にまとめるので 1 回だけ届く。
	if note.Visibility == model.NoteVisibilitySpecified {
		for _, id := range note.VisibleUserIDs {
			seen[id] = struct{}{}
		}
	}
	recipients := make([]*model.User, 0, 3)

	add := func(u *model.User) {
		if u == nil || u.ID == author.ID || u.IsLocal() || !rule.Allows(hostOf(u)) {
			return
		}
		if _, dup := seen[u.ID]; dup {
			return
		}
		seen[u.ID] = struct{}{}
		recipients = append(recipients, u)
	}

	// 1. メンションされた利用者 (note.Mentions)。本家は mentionedUsers のうち
	//    リモートの利用者へ直接配る。mentions は本文・CW・投票の選択肢から
	//    解決済みの ID なので、ここで本文を読み直さない (読み直すと CW と選択肢の
	//    メンション、`@user@<自ホスト>`、noExtractMentions の扱いが note.Mentions と
	//    食い違う。#3330)。specified の宛先は deliverToSpecified が配るので除く。
	if len(note.Mentions) > 0 {
		ids := make([]string, 0, len(note.Mentions))
		for _, id := range note.Mentions {
			if _, dup := seen[id]; dup {
				continue
			}
			ids = append(ids, id)
		}
		if len(ids) > 0 {
			users, err := h.userRepo.FindManyByIDs(ids)
			if err != nil {
				slog.Warn("direct delivery: mentioned users lookup failed",
					"noteId", note.ID, "err", err)
			}
			byID := make(map[string]*model.User, len(users))
			for _, u := range users {
				byID[u.ID] = u
			}
			// mention の順序で配る。
			for _, id := range ids {
				add(byID[id])
			}
		}
	}

	// 2. reply target の作者
	if note.ReplyID != nil && *note.ReplyID != "" {
		if u := h.findNoteAuthor(*note.ReplyID, note, "reply"); u != nil {
			add(u)
		}
	}

	// 3. quote renote target の作者 (pure renote は deliverAnnounce が Announce を
	//    配るので、ここには来ない)。
	if note.RenoteID != nil && *note.RenoteID != "" && !corenote.IsPureRenote(note) {
		if u := h.findNoteAuthor(*note.RenoteID, note, "renote"); u != nil {
			add(u)
		}
	}

	for _, u := range recipients {
		if coveredByInboxes(u, followerInboxes) {
			continue
		}
		if err := h.deliver.DeliverToUser(author.ID, u, body); err != nil {
			slog.Warn("direct delivery: deliver to user failed",
				"noteId", note.ID, "userId", u.ID, "err", err)
		}
	}
}

// coveredByInboxes reports whether a delivery to one of inboxes already
// reaches u: its sharedInbox, or the inbox a 1:1 delivery would use.
func coveredByInboxes(u *model.User, inboxes map[string]bool) bool {
	if len(inboxes) == 0 {
		return false
	}
	if u.SharedInbox != nil && *u.SharedInbox != "" && inboxes[*u.SharedInbox] {
		return true
	}
	inbox := preferredInbox(u)
	return inbox != "" && inboxes[inbox]
}

// findNoteAuthor は noteID の note を引いて作者 user を返す。失敗は warn log
// して nil を返す。kind はログ用のラベル ("reply" / "renote" 等)。
//
// **ここは障害でも ack する** (#3116)。この hook は note 作成後に `safeGo` で
// 投げっぱなしに呼ばれ、戻り値も retry の仕組みも無い。error を返しても
// 行き先が無いので、**DB 障害のあいだに作られたノートの直接配送は落ちたまま
// 戻らない** (warn log にだけ残る)。直すには配送そのものを job にして queue へ
// 逃がす必要があり、それは hook の設計を変える話になる。
func (h *NoteDeliveryHook) findNoteAuthor(noteID string, origin *model.Note, kind string) *model.User {
	target, err := h.noteRepo.FindByID(noteID)
	if err != nil {
		slog.Warn("direct delivery: "+kind+" target note not found",
			"noteId", origin.ID, "targetId", noteID, "err", err)
		return nil
	}
	user, err := h.userRepo.FindByID(target.UserID)
	if err != nil {
		slog.Warn("direct delivery: "+kind+" target author not found",
			"noteId", origin.ID, "targetId", noteID, "authorId", target.UserID, "err", err)
		return nil
	}
	return user
}

// deliverAnnounce renders an Announce activity for a pure renote and ships it
// to the renoter's followers and to the remote author of the renoted note.
func (h *NoteDeliveryHook) deliverAnnounce(note *model.Note, author *model.User, rule notedelivery.Rule) {
	// upstream renderAnnounce は specified visibility で throw し、federation 自体が
	// 中止される (= specified pure renote は連合しない)。mk-go も specified renote を
	// public-addressed Announce で follower へ漏らさないよう、ここで連合を skip する
	// (#1886)。specified の宛先は visibleUsers 限定であり、renote の Announce を
	// 配送する経路は upstream に存在しない。
	if note.Visibility == model.NoteVisibilitySpecified {
		return
	}
	// 読めないだけなら、Create と同じくやり直す。hook に再試行の仕組みが無いので、ここで
	// 諦めるとリノートがどこにも届かない (#4623)。
	// note.Renote は使わない。枠を待つ間に元のノートが消えていたら配らない。
	target, _, ok := renderForDelivery(h, note, func(*model.Note) (*model.Note, error) {
		target, err := h.noteRepo.FindByID(*note.RenoteID)
		if repository.IsNotFound(err) {
			// 取り込んだばかりのノートは、レプリカにまだ無いことがある。
			return foundOrNil(currentNote(h.noteRepo, *note.RenoteID))
		}
		return target, err
	})
	if !ok {
		return
	}
	if target == nil {
		slog.Warn("note delivery: renote target not found", "noteId", note.ID, "renoteId", *note.RenoteID)
		return
	}
	targetURI := h.urls.NoteURI(target.ID)
	if target.URI != nil && *target.URI != "" {
		targetURI = *target.URI
	}
	announce := h.renderer.RenderAnnounce(author, note.ID, targetURI, note.Visibility, h.idGen)
	body, _ := json.Marshal(announce)
	followerInboxes, err := deliverToFollowersByRule(h.deliver, author.ID, body, rule)
	if err != nil {
		slog.Warn("note delivery: announce failed",
			"noteId", note.ID, "err", err)
	}
	// リノート元の作者がリモートなら、フォロワーでなくても直接配る。本家の
	// NoteCreateService も、本文の有無を問わず renote 元の作者を direct recipe に足す。
	// 配らないと、相手のサーバーにリノートの通知が出ず、リノート数も増えない。
	// フォロワーへは先に配ったので、作者を読めなくてもリノートは届いている。
	if target.UserHost == nil || !rule.Allows(*target.UserHost) {
		return
	}
	renoted, _, ok := renderForDelivery(h, note, func(*model.Note) (*model.User, error) {
		return foundOrNil(h.userRepo.FindByID(target.UserID))
	})
	if !ok {
		return
	}
	if renoted == nil {
		slog.Warn("note delivery: renoted author not found",
			"noteId", note.ID, "renoteId", target.ID, "authorId", target.UserID)
		return
	}
	if renoted.IsLocal() || coveredByInboxes(renoted, followerInboxes) {
		return
	}
	if err := h.deliver.DeliverToUser(author.ID, renoted, body); err != nil {
		slog.Warn("note delivery: announce to renoted author failed",
			"noteId", note.ID, "userId", renoted.ID, "err", err)
	}
}

// deliverToSpecified looks up each visibleUserId and routes to the recipient
// if remote.
func (h *NoteDeliveryHook) deliverToSpecified(author *model.User, note *model.Note, body []byte, rule notedelivery.Rule) {
	for _, uid := range note.VisibleUserIDs {
		recipient, err := h.userRepo.FindByID(uid)
		if err != nil {
			slog.Warn("note delivery: visible user not found",
				"noteId", note.ID, "userId", uid, "err", err)
			continue
		}
		if !recipient.IsLocal() && !rule.Allows(hostOf(recipient)) {
			continue
		}
		if err := h.deliver.DeliverToUser(author.ID, recipient, body); err != nil {
			slog.Warn("note delivery: deliver to user failed",
				"noteId", note.ID, "userId", uid, "err", err)
		}
	}
}

// QuoteRequestAllowed implements QuoteOutboxDelivery (#4199).
//
// QuoteRequest は引用したノートを instrument に丸ごと持つ。配送先を絞った
// ノートなら、引用元の作者のホストが許されるときだけ送る。
func (h *NoteDeliveryHook) QuoteRequestAllowed(note *model.Note, quotedAuthor *model.User) bool {
	return h.ruleFor(note).Allows(hostOf(quotedAuthor))
}

// SendQuoteRequest implements QuoteOutboxDelivery (#3234).
//
// **配送の queue では再試行しない** (#3238)。Mastodon は QuoteRequest を受けると
// 引用の状態を見ずに承認し直すので、何時間も後に届いた再試行が、その間に作者が
// 取り消した引用を承認済みに戻す (範囲を狭めた後なら Reject が返って、こちらが
// 取り消しと誤認する)。送り直しは、保留中かを確かめてから送る予定の時刻のジョブ
// (QuoteOutbox.ResendPending) だけが行う。
func (h *NoteDeliveryHook) SendQuoteRequest(note *model.Note, quotedURI string, quotedAuthor *model.User) error {
	// QuoteOutbox は送る前に QuoteRequestAllowed を確かめるが、条件はその後に
	// 変わりうるので、送る直前にも確かめる。
	if !h.QuoteRequestAllowed(note, quotedAuthor) {
		return nil
	}
	req, err := h.renderer.RenderQuoteRequest(note, quotedURI, h.idGen)
	if err != nil {
		return err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	return h.deliver.DeliverToUserOnce(note.UserID, quotedAuthor, body)
}

// OnNoteEdited delivers an `Update` of an edited local note to the recipients
// of its Create (#4320).
//
// 宛先は OnNoteCreated と同じ (フォロワー・specified の宛先・直接の宛先・公開なら
// relay)。プラグインの配送先の絞り込み (#4199) も同じく掛ける。編集で新しく
// メンションした相手にも直接の宛先として届くが、Create を受け取っていない相手は
// 知らないノートの Update として捨てる (Mastodon / Misskey / Elythia とも)。
// 本文の無いリノートは編集できないので、ここには来ない。
func (h *NoteDeliveryHook) OnNoteEdited(note *model.Note, author *model.User, before corenote.EditedFrom) {
	if note == nil || author == nil || !author.IsLocal() || note.LocalOnly || corenote.IsPureRenote(note) {
		return
	}
	// 承認を引けなければ作らない (承認の抜けた Update は、相手側で承認済みの引用を
	// 未承認に戻す)。
	update, note, ok := renderForDelivery(h, note, func(n *model.Note) (*activitypub.Update, error) {
		return h.renderer.RenderNoteUpdate(n, h.idGen)
	})
	if !ok {
		return
	}
	body, err := json.Marshal(update)
	if err != nil {
		return
	}
	rule := h.ruleFor(note)
	var followerInboxes map[string]bool
	switch note.Visibility {
	case model.NoteVisibilityPublic, model.NoteVisibilityHome, model.NoteVisibilityFollowers:
		sent, err := deliverToFollowersByRule(h.deliver, author.ID, body, rule)
		if err != nil {
			slog.Warn("note delivery: deliver edit to followers failed", "noteId", note.ID, "err", err)
		}
		followerInboxes = sent
	case model.NoteVisibilitySpecified:
		h.deliverToSpecified(author, note, body, rule)
	}
	// 編集でメンションから外した相手にも届ける。外された相手はフォロワーの宛先に
	// 入らないことがあり、届けないと Create で受け取った古い本文を持ち続ける
	// (本文を伏せるための編集が、配った先に残る)。宛先 (to / cc) は編集後のまま。
	// 描画を待つ間に次の編集が入ると、外した相手にも読み直した行の本文が届きうる。
	// 配送をやめると、その相手に外す前の古い本文が残るので、このまま届ける。
	recipients := *note
	recipients.Mentions = model.StringArray(mergeUnique(note.Mentions, before.Mentions))
	h.deliverToDirectRecipients(author, &recipients, body, rule, followerInboxes)
	// relay は編集前の公開範囲でも判定する。public から home に下げた編集は、relay
	// 経由で Create を受け取ったサーバーにも届けないと、古い版が残る。
	if (note.Visibility == model.NoteVisibilityPublic || before.Visibility == model.NoteVisibilityPublic) && h.relay != nil && !rule.Restricted() {
		if err := h.relay.DeliverToAccepted(context.Background(), author.ID, update); err != nil {
			slog.Warn("note delivery: relay fanout of edit failed", "noteId", note.ID, "err", err)
		}
	}
}

// SendNoteUpdate implements QuoteOutboxDelivery (#3234): it re-delivers the
// current rendering of note as an Update to the recipients of its Create.
// 承認を付けたものを、Create を受け取った相手 (フォロワー・直接の宛先・公開なら
// relay) へ配り直す。
func (h *NoteDeliveryHook) SendNoteUpdate(note *model.Note, author *model.User) error {
	if note.LocalOnly {
		return nil
	}
	switch note.Visibility {
	case model.NoteVisibilityPublic, model.NoteVisibilityHome, model.NoteVisibilityFollowers:
	default:
		// 承認を取りに行くのは公開・未収載・フォロワー限定の引用だけ。
		return nil
	}
	// 承認を引けなければ作らずに error で返す (承認の抜けた Update は、相手側で
	// 承認済みの引用を未承認に戻す)。
	update, err := h.renderer.RenderNoteUpdate(note, h.idGen)
	if err != nil {
		return err
	}
	body, err := json.Marshal(update)
	if err != nil {
		return err
	}
	// Create と同じ相手にだけ配る (#4199)。
	rule := h.ruleFor(note)
	followerInboxes, err := deliverToFollowersByRule(h.deliver, author.ID, body, rule)
	if err != nil {
		return err
	}
	h.deliverToDirectRecipients(author, note, body, rule, followerInboxes)
	// Create を relay 経由で受け取ったサーバーにも届ける (OnNoteCreated と同じ条件)。
	if note.Visibility == model.NoteVisibilityPublic && h.relay != nil && !rule.Restricted() {
		if err := h.relay.DeliverToAccepted(context.Background(), author.ID, update); err != nil {
			slog.Warn("note delivery: relay fanout of update failed", "noteId", note.ID, "err", err)
		}
	}
	return nil
}

// mergeUnique returns a followed by the elements of b not already in it.
func mergeUnique(a, b []string) []string {
	out := append([]string(nil), a...)
	seen := make(map[string]struct{}, len(a))
	for _, v := range a {
		seen[v] = struct{}{}
	}
	for _, v := range b {
		if _, ok := seen[v]; !ok {
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	return out
}

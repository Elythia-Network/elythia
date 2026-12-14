package federation

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/elythia-network/elythia/internal/activitypub"
	corenote "github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/core/notedelivery"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// NoteDeleteDeliveryHook implements core/note.DeleteFederationHook by emitting
// a Delete activity to the followers of the local author.
//
// 配信ルール:
//   - author がリモート → 配信不要 (リモート側で発火する)
//   - localOnly note → 配信不要
//   - public / home / followers → フォロワー + メンション先 + 引用元・リノート元の
//     作者 + この note を renote / reply したリモート user (いずれもフォロワーとは
//     限らない、#2995)。購読しているリレーにも送る (本家と同じく公開範囲を
//     問わない。編集で公開範囲を下げた note も、リレーには Create / Update が
//     流れているため)。
//     以前の public / home は DB に現れた全リモートへ配っていたが、関係の無い・
//     止まっているサーバーへの配送が worker を埋めて他の配送を詰まらせるので
//     やめた (#4432)。ap/show で取り込んだだけのサーバーには届かない (本家と同じ。
//     取り直せば 404 / 410 になる)
//   - specified (DM) → 宛先 (visibleUserIds) とメンション先だけ。**フォロワーにも
//     renote / reply した相手にも送らない** (宛先でない相手に DM の URI を見せない)
//
// 純粋リノート (ブースト) の削除だけは Delete ではなく Undo(Announce) を出す。
// 理由は activitypub.RenderUndoAnnounceForNote の doc を参照。
type NoteDeleteDeliveryHook struct {
	deliver  *DeliverService
	renderer *activitypub.Renderer
	urls     *activitypub.URLBuilder
	// userRepo は DM の宛先・メンション先・引用元やリノート元の作者の inbox を
	// 引くのに使う。**nil だと DM の Delete が宛先へ届かない。** 宛先の inbox を
	// 引けないので `directInboxes` が常に空になり、specified の Delete は誰にも
	// 配送されず、それ以外も「フォロワーでない宛先」に届かない (フォロワーと
	// リレーには配る)。失敗しても例外は出ない。構築子の必須の引数 (#3833。以前は
	// setter と起動時の検査)。
	userRepo repository.UserRepository
	// noteRepo は削除したノートを renote / reply したリモート user を探すのに
	// 使う (#2995)。**nil だと renote / reply したリモート user へ Delete が
	// 届かない。** 自分をフォローしていない相手が renote / reply したノートを
	// 消しても、そのサーバーには何も届かず、削除したはずのノートが残り続ける。
	// 失敗しても例外は出ない。構築子の必須の引数 (#3833)。
	noteRepo repository.NoteRepository
	// relay は note の Delete を、購読しているリレーへ送るのに使う (#4432。
	// 送る条件は deliverToRelays)。**nil だとリレー経由で Create を受け取ったサーバーに Delete が
	// 届かない。** 構築子の引数。
	relay RelayBroadcaster
	// rules はプラグインが配送先を絞った note (#4199) をリレーへ送らないのに
	// 使う。Create もリレーへ流していないため。nil なら絞らない。
	rules *notedelivery.Registry
}

// NewNoteDeleteDeliveryHook constructs a NoteDeleteDeliveryHook.
//
// userRepo / noteRepo / relay / rules はテストでは nil を渡せる (それぞれの
// フィールドの説明のとおりに配送先が減る)。
func NewNoteDeleteDeliveryHook(
	deliver *DeliverService,
	renderer *activitypub.Renderer,
	urls *activitypub.URLBuilder,
	userRepo repository.UserRepository,
	noteRepo repository.NoteRepository,
	relay RelayBroadcaster,
	rules *notedelivery.Registry,
) *NoteDeleteDeliveryHook {
	return &NoteDeleteDeliveryHook{
		deliver: deliver, renderer: renderer, urls: urls,
		userRepo: userRepo, noteRepo: noteRepo, relay: relay, rules: rules,
	}
}

// OnNoteDeleted is invoked by NoteDeleteService once a note has been removed.
func (h *NoteDeleteDeliveryHook) OnNoteDeleted(author *model.User, note *model.Note) {
	if author == nil || note == nil {
		return
	}
	if !author.IsLocal() {
		return
	}
	if note.LocalOnly {
		return
	}

	body, ok := h.renderBody(author, note)
	if !ok {
		return
	}

	// **宛先限定 (DM) はフォロワーへ流さない。** 宛先でない相手に、消したはずの
	// DM の URI を参照する activity を配る理由が無い。recipient 集合の作り方は
	// reaction_delivery_hook.go に揃える (specified は DirectRecipe のみ)。
	// upstream は specified でも deliverToFollowers を呼ぶが、mk-go は意図的に
	// 絞る (宛先側には直接届くので、届く相手が減るわけではない)。
	if note.Visibility == model.NoteVisibilitySpecified {
		h.deliverDirect(author, note, body, h.directInboxes(note, nil))
		return
	}

	// プラグインが配送先を絞った note (#4199) は、リレーへ送らず、直接の宛先も
	// 外したホストへは送らない (Create もそうしている)。条件は 1 回だけ読む。
	rule := h.ruleOf(note)

	// リレーにも送る (リレー経由で受け取ったサーバーにも消したことを届ける)。
	h.deliverToRelays(author, note, body, rule)

	// フォロワーとは限らない直接宛先 (メンション先) へ送る。
	// followers 可視性のノートでメンションされたリモート user は Create を
	// 直接受け取っている (note_delivery_hook の deliverToDirectRecipients) ので、
	// Delete も直接届けないと相手側に残り続ける。
	// プラグインの照会に失敗したとき (Unavailable) は絞らない。直接の宛先は
	// Create を受け取っている相手で、Delete を届けないと本文が残り続ける
	// (漏れるのは URI だけなので、閉じる側に倒すほうが害が大きい)。リレーには
	// 送らない (deliverToRelays は Restricted で見る)。
	var allow func(host string) bool
	if rule.Restricted() && !rule.Unavailable() {
		allow = rule.Allows
	}
	direct := h.directInboxes(note, allow)
	h.deliverDirect(author, note, body, direct)
	exclude := make(map[string]bool, len(direct))
	for _, inbox := range direct {
		exclude[inbox] = true
	}
	if err := h.deliver.DeliverToFollowersExcluding(author.ID, body, exclude); err != nil {
		slog.Warn("note delete delivery failed",
			"noteId", note.ID, "err", err)
	}
}

// renderBody renders the activity announcing the deletion and reports whether
// anything should be delivered at all.
//
// 純粋リノートは Delete(Tombstone) では取り消せない。受信側は Announce を
// `uri = <noteURI>/activity` で保存するのに対し Tombstone の id は `/activity`
// の付かない note URI で、両者は一致しない (mk-go 自身も processor_like_announce.go が
// `renote.URI = act.ID` で保存する)。upstream NoteDeleteService も pure renote
// のときだけ renderUndo(renderAnnounce(...)) に切り替える。
func (h *NoteDeleteDeliveryHook) renderBody(author *model.User, note *model.Note) ([]byte, bool) {
	if corenote.IsPureRenote(note) {
		// specified な pure renote は Announce 自体を送っていない (#1886 で
		// 連合を skip している) ので、取り消す対象も無い。
		if note.Visibility == model.NoteVisibilitySpecified {
			return nil, false
		}
		// idGen は hook が持っていないので nil を渡す。inner Announce の
		// published が省かれるだけで (omitempty)、受信側が対象を引くのに使う
		// id / object は変わらない。
		undo := h.renderer.RenderUndoAnnounceForNote(author, note, nil)
		if undo == nil {
			return nil, false
		}
		body, err := json.Marshal(undo)
		if err != nil {
			slog.Warn("note delete delivery: marshal undo announce failed",
				"noteId", note.ID, "err", err)
			return nil, false
		}
		return body, true
	}

	noteURI := h.urls.NoteURI(note.ID)
	if note.URI != nil && *note.URI != "" {
		noteURI = *note.URI
	}
	del := h.renderer.RenderDelete(author, noteURI)
	// renderer 由来の Delete は string field だけで構成されるので Marshal は
	// 失敗しない。
	body, _ := json.Marshal(del)
	return body, true
}

// directInboxes returns the inboxes of remote users that must be reached even
// when they do not follow the author: the explicit recipients of a DM
// (visibleUserIds) and the mentioned users.
//
// upstream の getMentionedRemoteUsers (mentionedRemoteUsers + DM 宛先) と
// getRenotedOrRepliedRemoteUsers (この note を renote / reply したリモート user) の
// 両方に対応する。
//
// **renote / reply した相手はフォロワーとは限らない (#2995)。** フォローしていない
// リモート user が renote / reply したノートを消しても、フォロワー配送では相手の
// サーバーに届かず、削除したはずのノートが残り続ける。フォロワー経由で届くことは
// あるが、それは「たまたまフォローしていた」だけで保証にならない。
//
// 重複は `remoteInboxesForUserIDs` が user id と inbox の両方で落とす
// (フォロワーかつ renote 者、同じインスタンスの複数 user、いずれもここで畳まれる)。
//
// allow が nil でなければ、それが許すホストの利用者だけにする (プラグインが
// 配送先を絞った note。#4199)。
func (h *NoteDeleteDeliveryHook) directInboxes(note *model.Note, allow func(host string) bool) []string {
	ids := make([]string, 0, len(note.VisibleUserIDs)+len(note.Mentions))
	if note.Visibility == model.NoteVisibilitySpecified {
		ids = append(ids, note.VisibleUserIDs...)
	}
	ids = append(ids, note.Mentions...)
	// 引用元・リノート元の作者。引用は作成時に Create を直接送っている
	// (note_delivery_hook.go)。フォロワーとは限らないので、足さないと引用
	// (と「引用された」通知) が相手のサーバーに残る (#4432。以前は全リモートへの
	// 配送で届いていた)。純粋なリノートは、作成時に Announce を作者へ直接は
	// 送っていないが、本家 (getMentionedRemoteUsers は renoteUserId を入れる) に
	// 合わせて Undo を送る (知らない Announce の Undo は相手が捨てるだけ)。
	if note.Visibility != model.NoteVisibilitySpecified && note.RenoteUserID != nil {
		ids = append(ids, *note.RenoteUserID)
	}
	// **DM では renote / reply した相手を足さない。** inbound の reply は
	// `replyId` を可視性を見ずに結ぶので (core/federation/resolver_note_ingest.go)、敵対的な
	// host が任意のローカル note id を `replyId` に書いた note を投げておくだけで
	// 「その DM が存在し、いつ誰に消されたか」を Delete の配送で確かめられる。
	// **正当な返信者は元から `visibleUserIDs` に居る** (宛先でなければ DM を
	// 見られない) ので、足しても届く相手は増えない。upstream は specified でも
	// この集合を使うが、mk-go は `specified` でフォロワーにも送らない方針
	// (上のコメント) と同じ理由でここも絞る。
	if note.Visibility != model.NoteVisibilitySpecified {
		ids = append(ids, h.renotedOrRepliedRemoteUserIDs(note)...)
	}
	// **フォロワー配信と重ねる経路なので `fanoutInbox`。** public / home の
	// Delete はここで組んだ inbox を `DeliverToFollowersExcluding` の exclude に
	// 渡すので、フォロワー側が使う URL と揃っていないと同じ Delete が同じ
	// インスタンスへ 2 通届く。
	if allow != nil {
		return remoteInboxesForUserIDsAllowed(h.userRepo, ids, note.UserID, fanoutInbox, allow)
	}
	return remoteInboxesForUserIDs(h.userRepo, ids, note.UserID, fanoutInbox)
}

// renotedOrRepliedRemoteUserIDs returns the remote users who renoted or replied
// to note. Failures are logged and treated as an empty set.
//
// **引けなくても他の宛先は配る。** ここで諦めると、DM の宛先やメンション先への
// Delete まで道連れになる — 元から届いていた相手に届かなくなるぶん今より悪い。
func (h *NoteDeleteDeliveryHook) renotedOrRepliedRemoteUserIDs(note *model.Note) []string {
	if h.noteRepo == nil {
		return nil
	}
	ids, err := h.noteRepo.ListRenoteOrReplyRemoteUserIDs(note.ID)
	if err != nil {
		slog.Warn("note delete delivery: renote/reply lookup failed",
			"noteId", note.ID, "err", err)
		return nil
	}
	return ids
}

// deliverDirect enqueues body to an explicit inbox list, logging failures.
func (h *NoteDeleteDeliveryHook) deliverDirect(author *model.User, note *model.Note, body []byte, inboxes []string) {
	if len(inboxes) == 0 {
		return
	}
	if err := h.deliver.DeliverActivity(author.ID, body, inboxes); err != nil {
		slog.Warn("note delete delivery: direct failed",
			"noteId", note.ID, "err", err)
	}
}

// ruleOf reads the delivery rule of a deleted note. 規則を配線していなければ
// 絞らない。
//
// ノートの有無は確かめない (ノートは既に無い)。削除の配送は非同期で、条件の
// 行の片付けも削除の直後に裏で走るので、片付けが先に済むと絞っていないと
// 読まれ、外したサーバーの直接の宛先にも、リレーにも Delete (URI だけ) が届く。フォロワーへの Delete は
// 元から絞りを掛けずに配っている (以前は全リモート)。
func (h *NoteDeleteDeliveryHook) ruleOf(note *model.Note) notedelivery.Rule {
	if h.rules == nil {
		return notedelivery.Rule{}
	}
	return h.rules.Rule(context.Background(), note.ID)
}

// deliverToRelays sends the Delete of a note to the subscribed relays.
//
// 送るのは、public の note と、編集したことのある home の note (編集で公開範囲が
// 変わるのは public → home だけで、その note にもリレーへ Create / Update を
// 流している。note_delivery_hook.go)。最初から home で作って編集した note も
// 送ることになるが、それは見分けられない (以前は全リモートへ配っていた)。本家 (deliverToConcerned) は公開範囲を問わず送るが、
// リレーは受け取ったものを公開宛てで配り直すので、一度も流していない
// home / followers の note の URI を、加盟する全サーバーへ知らせることになる。
//
// 送らないもの: 純粋なリノート (Elythia は Announce をリレーへ流していない)、
// プラグインが配送先を絞った note (#4199。Create も流していない)。
func (h *NoteDeleteDeliveryHook) deliverToRelays(author *model.User, note *model.Note, body []byte, rule notedelivery.Rule) {
	if h.relay == nil || corenote.IsPureRenote(note) || rule.Restricted() {
		return
	}
	if note.Visibility != model.NoteVisibilityPublic &&
		(note.Visibility != model.NoteVisibilityHome || note.UpdatedAt == nil) {
		return
	}
	var activity any
	if err := json.Unmarshal(body, &activity); err != nil {
		slog.Warn("note delete delivery: relay body unreadable", "noteId", note.ID, "err", err)
		return
	}
	if err := h.relay.DeliverToAccepted(context.Background(), author.ID, activity); err != nil {
		slog.Warn("note delete delivery: relay fanout failed", "noteId", note.ID, "err", err)
	}
}

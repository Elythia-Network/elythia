package federation

import (
	"errors"
	"log/slog"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// ErrUnrelatedActivity reports that an inbound Create, Announce (#4433) or Add
// (#4436) was dropped because the note is not related to this server. The inbox acks it
// (no retry) and records the drop per remote server.
var ErrUnrelatedActivity = errors.New("federation: note not related to this server")

// UnrelatedNotePolicy reports whether the inbox drops notes not related to
// this server (meta.rejectUnrelatedNotes). *instance.Service implements it.
type UnrelatedNotePolicy interface {
	RejectUnrelatedNotes() bool
}

// SystemAccountChecker reports whether a local user is a system account
// (instance.actor, relay.actor, ...). repository.LocalFederationRepository
// implements it.
type SystemAccountChecker interface {
	IsSystemAccount(userID string) (bool, error)
}

// SetUnrelatedNotePolicy wires the setting that drops inbound notes not
// related to this server (#4433), and the check that leaves system accounts
// out of the local recipients. A nil policy accepts every note, as upstream
// does; nil systemAccounts counts system accounts as recipients.
func (p *Processor) SetUnrelatedNotePolicy(policy UnrelatedNotePolicy, systemAccounts SystemAccountChecker) {
	p.unrelatedNotes = policy
	p.systemAccounts = systemAccounts
}

// maxRelationAddresses caps the local user URIs looked up for one note.
//
// 宛先とメンションは相手が好きなだけ並べられる。引く数を抑え、1 通で大きな IN 句を
// 作らせない。ローカルの利用者への正規の宛先がこれより多いことはまず無い。
const maxRelationAddresses = 32

// rejectsUnrelatedNotes reports whether unrelated notes are dropped now.
func (p *Processor) rejectsUnrelatedNotes() bool {
	return p.unrelatedNotes != nil && p.unrelatedNotes.RejectUnrelatedNotes()
}

// relationNote is what the relation check reads from an inbound note.
type relationNote struct {
	To           activitypub.APIDList     `json:"to"`
	CC           activitypub.APIDList     `json:"cc"`
	Tag          activitypub.APObjectList `json:"tag"`
	InReplyTo    activitypub.APLenientID  `json:"inReplyTo"`
	MisskeyQuote activitypub.APLenientID  `json:"_misskey_quote"`
	QuoteURL     activitypub.APLenientID  `json:"quoteUrl"`
}

// createRelated reports whether the note of an inbound Create (its audience
// already merged with the activity's) is related to this server (#4433): a
// local user follows or asked to follow the author or the server that
// forwarded it, it mentions a local user (or, when not public, is addressed to
// one), it replies to a local note or to a note by someone a local user
// follows, or it quotes a local note.
//
// 基準は Mastodon の related_to_local_activity? を元にする。照会に失敗したら関係が
// あるものとして扱う (fail-open)。DB の不調で連合の投稿を黙って捨てない。
// 本文が読めないものも通す。取り込みの側が壊れた投稿として捨てる。
func (p *Processor) createRelated(actor, signer *model.User, object []byte) bool {
	if p.followedByLocal(actor) || p.forwardedByFollowed(actor, signer) {
		return true
	}
	var n relationNote
	if err := unmarshalIgnoringTypeErrors(object, &n); err != nil {
		return true
	}
	// **公開・ホームの投稿では to / cc を数えない。** 取り込みがメンションを作るのは
	// tag の Mention だけで、cc にローカルの利用者を書いただけでは誰にも知らされない。
	// 数えると、送り付ける側は cc に誰かの URI を 1 つ足すだけで、誰にも気付かれずに
	// グローバルタイムラインへ載せられる。フォロワー限定・指名の投稿は、宛先が見る
	// 相手そのものなので数える (DM は to にしか宛先が無いことがある)。
	hrefs := extractMentionTags(n.Tag)
	if !hasPublicAudience(n.To) && !hasPublicAudience(n.CC) {
		hrefs = append(hrefs, n.To...)
		hrefs = append(hrefs, n.CC...)
	}
	if p.addressesLocalUser(hrefs) {
		return true
	}
	if reply := n.InReplyTo.String(); reply != "" && p.repliesToRelated(reply) {
		return true
	}
	// 引用は、取り込みが引用先につなぐ欄 (_misskey_quote / quoteUrl) だけで見る。
	// FEP-044f の quote / quoteUri は取り込みで読まないので、数えると引用された側に
	// 何も起きないまま通せる (Mastodon は _misskey_quote も並べて付ける)。
	for _, q := range []activitypub.APLenientID{n.MisskeyQuote, n.QuoteURL} {
		if q != "" && p.isLocalNote(q.String()) {
			return true
		}
	}
	return false
}

// announceRelated reports whether an inbound Announce is related to this
// server (#4433): a local user follows or asked to follow the announcer or
// the server that forwarded it, or the announced note is a local one
// (Mastodon's reblog_of_local_status?).
func (p *Processor) announceRelated(announcer, signer *model.User, targetURI string) bool {
	return p.followedByLocal(announcer) || p.forwardedByFollowed(announcer, signer) || p.isLocalNote(targetURI)
}

// forwardedByFollowed reports whether the activity was forwarded (LD
// signature) by a remote actor other than its author whom a local user
// follows or asked to follow.
//
// Mastodon は、ローカルの利用者への返信をその利用者のフォロワーへ転送する。こちらが
// 転送した人をフォローしていれば、返信先の投稿を知らなくても受け取る
// (Mastodon の followed_by_local_accounts? も relayed_through_actor を数える)。
func (p *Processor) forwardedByFollowed(actor, signer *model.User) bool {
	// 投稿者本人の署名は、上の followedByLocal(actor) で見ている。照会を重ねない。
	if signer == nil || (actor != nil && signer.ID == actor.ID) {
		return false
	}
	return p.followedByLocal(signer)
}

// followedByLocal reports whether a local user follows or asked to follow
// actor. A failed lookup counts as related.
func (p *Processor) followedByLocal(actor *model.User) bool {
	if actor == nil || p.userRepo == nil {
		return false
	}
	if actor.IsLocal() {
		return true
	}
	ok, err := p.userRepo.IsFollowedByLocal(actor.ID)
	if err != nil {
		slog.Warn("federation: cannot look up local followers, accepting the note", "actor", actor.ID, "err", err)
		return true
	}
	return ok
}

// addressesLocalUser reports whether hrefs name a local user that exists.
//
// URI の形だけでは決めない。`{url}/users/<id>` は誰でも書けるので、実在するローカルの
// 利用者のときだけ関係があるものとする。
func (p *Processor) addressesLocalUser(hrefs []string) bool {
	if p.resolver == nil || p.userRepo == nil {
		return false
	}
	seen := make(map[string]struct{}, len(hrefs))
	ids := make([]string, 0, len(hrefs))
	for _, href := range hrefs {
		id := p.resolver.ExtractLocalUserID(href)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
		if len(ids) == maxRelationAddresses {
			break
		}
	}
	if len(ids) == 0 {
		return false
	}
	users, err := p.userRepo.FindManyByIDs(ids)
	if err != nil {
		slog.Warn("federation: cannot look up addressed local users, accepting the note", "err", err)
		return true
	}
	for _, u := range users {
		// 凍結・削除された利用者は、宛てても誰にも届かない。
		if u == nil || !u.IsLocal() || u.IsSuspended || u.IsDeleted {
			continue
		}
		// システムアカウント (instance.actor など) も数えない。メンションの通知を読む人が
		// おらず、id はこちらの署名の keyId で相手に知られている。数えると、メンションを
		// 1 つ足すだけで誰にも気付かれずに通せる。システムアカウントは数個しか無いので、
		// 照会は宛先の数ではなくその数で頭打ちになる。
		if p.systemAccounts != nil {
			isSystem, err := p.systemAccounts.IsSystemAccount(u.ID)
			if err != nil {
				slog.Warn("federation: cannot look up system accounts, accepting the note", "err", err)
				return true
			}
			if isSystem {
				continue
			}
		}
		return true
	}
	return false
}

// repliesToRelated reports whether the note replies to a local note, or to a
// known note whose author a local user follows or asked to follow.
//
// 知らない投稿へのリプライは関係が無いものとする。取りに行かない (送り付けで
// こちらから相手のサーバーへ要求を出させない)。
func (p *Processor) repliesToRelated(uri string) bool {
	parent, failed := p.noteByLocalURI(uri)
	if failed {
		return true
	}
	if parent == nil && p.noteRepo != nil {
		var err error
		parent, err = p.noteRepo.FindByURI(uri)
		if err != nil {
			if repository.IsNotFound(err) {
				return false
			}
			slog.Warn("federation: cannot look up the replied note, accepting the note", "err", err)
			return true
		}
	}
	if parent == nil {
		return false
	}
	// `{url}/notes/<id>` で引いたリモートの投稿は、取り込みもリプライ先として引く。
	// ローカルの投稿としては数えず、作者がフォローされているかで見る。
	if parent.UserHost == nil {
		return true
	}
	return p.followedByLocal(&model.User{ID: parent.UserID, Host: parent.UserHost})
}

// isLocalNote reports whether uri is a local note that exists. A failed
// lookup counts as related.
//
// **投稿者がローカルのものだけ。** `{url}/notes/<id>` の id は取り込んだリモートの
// 投稿も引けるので、形だけで見ると、リモートの投稿への返信やリノートを
// 「ローカルの投稿へのもの」として、誰にも知らされないまま通せる。
func (p *Processor) isLocalNote(uri string) bool {
	note, failed := p.noteByLocalURI(uri)
	if failed {
		return true
	}
	return note != nil && note.UserHost == nil
}

// noteByLocalURI returns the note a `{url}/notes/<id>` URI names (its author
// may be remote), nil when uri is not of that form or names no note, and
// failed when the lookup failed.
func (p *Processor) noteByLocalURI(uri string) (note *model.Note, failed bool) {
	if p.resolver == nil || p.noteRepo == nil {
		return nil, false
	}
	id := p.resolver.extractLocalNoteID(uri)
	if id == "" {
		return nil, false
	}
	note, err := p.noteRepo.FindByID(id)
	if err != nil {
		if repository.IsNotFound(err) {
			return nil, false
		}
		slog.Warn("federation: cannot look up the local note, accepting the note", "err", err)
		return nil, true
	}
	return note, false
}

// knownTargetNote returns the note an inbound Like, Undo(Like) or
// Undo(Announce) names. While the setting is on, a note not stored here is not
// fetched and nil is returned (#4436); otherwise it is resolved as before.
//
// 本家の like / undoLike も fetchNote (DB だけ) で引き、無ければ skip する。
// 知らない投稿へのリアクションは表示する先が無く、取り消しは消すものが無い。
// Misskey はリアクションを、リアクションした人のフォロワーにも配るので、取りに
// 行くとフォローしている人がリアクションした他のサーバーの投稿をすべて取り込む。
func (p *Processor) knownTargetNote(uri, sourceHost string) (*model.Note, error) {
	if p.rejectsUnrelatedNotes() {
		return p.resolver.FindNoteForInbox(uri, sourceHost)
	}
	return p.resolver.ResolveNoteForInbox(uri, sourceHost)
}

// undoAnnounceTargetNote is knownTargetNote for Undo(Announce): when the note
// is not stored under uri and a local user follows or asked to follow actor,
// it is resolved as before.
//
// 取り消しの object が別名 URL (`/@user/1` で、文書の id は `/notes/1`) だと、DB の
// 行は正規の id で入っているので uri では引けない。以前は取りに行って正規の行に
// たどり着き、リノートを消せていた。設定が有効なあいだにリノートを作れるのは、主に
// フォローされている人 (#4433) なので、その人に限って取りに行く。#4433 より前や設定を
// 切っていたあいだのデータ、フォローされている人が転送したリノートは消え残ることがある。
//
// **Undo(Like) には使わない。** Misskey はリアクションの取り消しもリアクションした人の
// フォロワーに配るので、取りに行くと、フォローしている人が他のサーバーの投稿への
// リアクションを取り消すたびにその投稿を取り込む。設定が有効なあいだのリアクションは
// DB にある投稿にしか作らない (Like も DB だけを引く。本家の undoLike も同じ)。#4436
// より前や設定を切っていたあいだに別名 URL で付いたリアクションは消え残ることがある。
func (p *Processor) undoAnnounceTargetNote(uri, sourceHost string, actor *model.User) (*model.Note, error) {
	note, err := p.knownTargetNote(uri, sourceHost)
	if err != nil || note != nil || !p.rejectsUnrelatedNotes() || !p.followedByLocal(actor) {
		return note, err
	}
	return p.resolver.ResolveNoteForInbox(uri, sourceHost)
}

package notesfilter

import (
	"time"

	corenote "github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/core/wordmute"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
)

// FollowLookup reports whether followerID follows followeeID.
type FollowLookup interface {
	Exists(followerID, followeeID string) (bool, error)
}

// NotificationHardMute decides whether a notification about a note is dropped
// because the note matches the recipient's hardMutedWords. It implements
// core/notification.HardMuteChecker and mirrors upstream
// NotificationService.isNoteHardMuted (2026.12.1, #4612).
type NotificationHardMute struct {
	profiles ProfileLookup
	follows  FollowLookup
	idGen    id.Generator
}

// NewNotificationHardMute returns the checker for the notification service.
func NewNotificationHardMute(profiles ProfileLookup, follows FollowLookup, idGen id.Generator) *NotificationHardMute {
	return &NotificationHardMute{profiles: profiles, follows: follows, idGen: idGen}
}

// IsNoteHardMuted reports whether the note load returns matches notifieeID's
// hardMutedWords. load runs only when the recipient has such words. Any lookup
// failure counts as "not muted", so that no notification is lost.
//
// 一覧の判定 (ApplyHardMute) と違い、フォローしているかを引く。通知の相手はフォロー中の
// 人であることが多く、フォロワー限定のノートを見えない側として扱うと、ミュートした語の
// 通知が届く。引くのは、フォロワー限定の扱いになるノートのときだけ。
func (m *NotificationHardMute) IsNoteHardMuted(notifieeID string, load func() (*model.Note, error)) bool {
	profile, err := m.profiles.FindProfileByUserID(notifieeID)
	if err != nil || profile == nil || len(profile.HardMutedWords) == 0 || string(profile.HardMutedWords) == "[]" {
		return false
	}
	n, err := load()
	if err != nil || n == nil {
		return false
	}
	// 自分のノートの通知 (自分の投票の終了など) は、返信先や引用先が当たっても落とさない
	appear := n
	if corenote.IsPureRenote(n) && n.Renote != nil {
		appear = n.Renote
	}
	if appear.UserID == notifieeID {
		return false
	}
	viewer := &model.User{ID: notifieeID}
	nowMs := time.Now().UnixMilli()
	follows := func(authorID string) bool {
		ok, err := m.follows.Exists(notifieeID, authorID)
		return err == nil && ok
	}
	tree := hardMuteTree(viewer, n, m.idGen, follows, nowMs)
	// 一覧と違い、受け手が見られるノートだけが来るとは限らない (投票の後にフォローを
	// 外した人への投票の終了など) ので、ノートそのものの公開範囲も見る
	facts := corenote.FactsFromModel(n, createdAtMs(m.idGen, n.ID))
	if n.Reply != nil {
		facts.ReplyTargetAuthorID = n.Reply.UserID
	}
	tree.Hidden = corenote.HideEmbedDecision(viewer, facts, follows, nowMs)
	return wordmute.MatchAppearNoteOnServer([]byte(profile.HardMutedWords), notifieeID, tree)
}

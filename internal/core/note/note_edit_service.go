package note

import (
	"errors"
	"log/slog"
	"slices"
	"time"

	apmfm "github.com/elythia-network/elythia/internal/activitypub/mfm"
	"github.com/elythia-network/elythia/internal/misc/hashtag"
	"github.com/elythia-network/elythia/internal/misc/jsstr"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// ErrCannotEditPureRenote is returned when the edit target is a renote without
// its own content. There is nothing of the author's to edit.
var ErrCannotEditPureRenote = errors.New("cannot edit a pure renote")

// NoteEventPublisher emits a `noteUpdated` sub-event on a note's stream so
// clients showing the note can refresh it. 実装は internal/stream にある
// (core/poll の同名の interface と同じ形)。
type NoteEventPublisher interface {
	PublishToNoteStream(noteID string, eventType string, body any)
}

// EditFederationHook delivers an edited local note to remote servers (#4320).
// 実装は core/federation (循環 import を避けるため interface で受ける)。
type EditFederationHook interface {
	OnNoteEdited(note *model.Note, author *model.User, before EditedFrom)
}

// EditedFrom is what a note was addressed to before an edit, so the edit also
// reaches the servers that received the earlier version.
type EditedFrom struct {
	Mentions   []string
	Visibility model.NoteVisibility
}

// SetEditFederationHook attaches the hook that federates edits (#4320).
func (s *CreateService) SetEditFederationHook(h EditFederationHook) {
	s.editFederationHook = h
}

// SetNoteEventPublisher attaches the publisher used to tell viewers that a
// note was edited (#4319).
func (s *CreateService) SetNoteEventPublisher(p NoteEventPublisher) {
	s.noteEventPub = p
}

// EditInput is the new content of a local note (#4319). The fields replace
// the stored values as a whole: a nil Text or CW removes it, and FileIDs is
// the complete list of attachments after the edit.
type EditInput struct {
	User    *model.User
	NoteID  string
	Text    *string
	CW      *string
	FileIDs []string
}

// Edit replaces the text, CW and attachments of the user's own local note and
// records the edit time (#4319).
//
// 公開範囲・返信先・引用先・投票は変えない (#4317 の仕様)。作成と同じ検査
// (添付の持ち主、禁止語、メンション数の上限) を掛け、メンション・ハッシュタグ・
// 絵文字は編集後の本文から作り直す。**編集で新しく足したメンション先には通知を
// 送らない** — 編集を、通知を何度も送る手段に使わせないため。
//
// 編集できるかのロールのポリシー (canEditNote) は route の middleware が見る。
func (s *CreateService) Edit(in EditInput) (*model.Note, error) {
	if in.User == nil {
		return nil, errors.New("user is required")
	}
	target, err := s.findOnPrimary(in.NoteID)
	if err != nil {
		if repository.IsNotFound(err) {
			return nil, ErrNoteNotFound
		}
		return nil, err
	}
	// 他人のノートとリモートのノートは編集できない。ローカルの利用者が
	// リモートのノートの作者になることはないが、作者の id だけでなく host も見る。
	if target.UserID != in.User.ID || target.UserHost != nil {
		return nil, ErrNoteAccessDenied
	}

	if in.Text != nil {
		trimmed := jsstr.Trim(*in.Text)
		if trimmed == "" {
			in.Text = nil
		} else {
			in.Text = &trimmed
		}
	}
	hasOwnContent := in.Text != nil || len(in.FileIDs) > 0 || target.HasPoll
	if target.RenoteID != nil && !isQuote(target) {
		return nil, ErrCannotEditPureRenote
	}
	// 本文・添付・投票のどれも無いノートにはしない。引用も、本文と添付を
	// 消すと中身の無いリノートになってしまうので同じく断る。
	if !hasOwnContent {
		return nil, ErrNoteContentRequired
	}

	if err := s.checkFileIDs(in.User.ID, in.FileIDs); err != nil {
		return nil, err
	}

	var meta *model.Meta
	if s.metaRepo != nil {
		if m, err := s.metaRepo.Fetch(); err == nil {
			meta = m
		}
	}

	// 投票の選択肢は変えないが、作成と同じくメンション・ハッシュタグの元と
	// 禁止語の判定に入れる (作成時に入れた分が編集で消えないように)。
	var poll *PollInput
	if target.HasPoll && s.pollRepo != nil {
		p, err := s.pollRepo.FindByNoteID(target.ID)
		if err != nil && !repository.IsNotFound(err) {
			return nil, err
		}
		if p != nil {
			poll = &PollInput{Choices: p.Choices}
		}
	}
	var pollChoices []string
	if poll != nil {
		pollChoices = poll.Choices
	}
	keywordFields := apmfm.NewKeywordFields(in.Text, in.CW)
	if err := checkProhibitedWords(meta, keywordFields, pollChoices); err != nil {
		return nil, err
	}

	var replyTarget *model.Note
	if target.ReplyID != nil {
		r, err := s.noteRepo.FindByID(*target.ReplyID)
		if err != nil && !repository.IsNotFound(err) {
			return nil, err
		}
		replyTarget = r
	}

	// メンションは作成と同じ手順で作り直す。上限の判定は、作成と同じく宛先
	// (specified の visibleUserIds) と返信先の作者も数える。
	limitIn := CreateInput{User: in.User, VisibleUserIDs: target.VisibleUserIDs}
	parser, err := s.noteParser(in.Text, in.CW, pollChoices)
	if err != nil {
		return nil, err
	}
	var mentionRes *mentionResolution
	if s.userRepo != nil {
		if mentions := extractNoteMentions(parser, in.Text, in.CW, poll); len(mentions) > 0 {
			mentionRes = s.lookupMentionsInDB(mentions, in.User.Host)
		}
	}
	mentionUserIDs := mentionRes.userIDs()
	if err := s.checkMentionLimit(limitIn, target.Visibility, replyTarget, mentionUserIDs); err != nil {
		return nil, err
	}
	if mentionRes.hasRemoteWork() && s.remoteUserResolver != nil {
		accts, _ := mentionRes.fetchableAccts()
		if n := mentionTargetCount(limitIn, target.Visibility, replyTarget, mentionUserIDs) + len(accts); n > s.mentionLimitFor(in.User.ID) {
			return nil, ErrContainsTooManyMentions
		}
		s.fetchRemoteMentions(mentionRes)
		mentionUserIDs = mentionRes.userIDs()
	}

	mentions := model.StringArray{}
	if s.userRepo != nil {
		mentions = append(mentions, mentionUserIDs...)
		if replyTarget != nil && replyTarget.UserID != target.UserID {
			mentions = appendUniqueID(mentions, replyTarget.UserID)
		}
		if target.Visibility == model.NoteVisibilitySpecified {
			for _, id := range target.VisibleUserIDs {
				mentions = appendUniqueID(mentions, id)
			}
		}
	} else if in.Text != nil {
		mentions = append(mentions, extractMentions(parser, *in.Text)...)
	}
	mentionedRemoteUsers := "[]"
	if s.userRepo != nil && len(mentions) > 0 && !allMentionsLocal(mentions, mentionRes.localUserIDs(), replyTarget) {
		mentionedRemoteUsers = s.mentionedRemoteUsersJSON(mentions)
	}

	var hashtagParts []string
	if in.Text != nil {
		hashtagParts = append(hashtagParts, *in.Text)
	}
	if in.CW != nil {
		hashtagParts = append(hashtagParts, *in.CW)
	}
	hashtagParts = append(hashtagParts, pollChoices...)
	tags := model.StringArray(hashtag.ExtractNoteTagsWith(parser, hashtagParts...))
	if tags == nil {
		// nil の StringArray は SQL の NULL になり、NOT NULL の列に入らない。
		tags = model.StringArray{}
	}

	emojis := model.StringArray(collectNoteEmojis(parser, in.Text, in.CW, pollChoices))
	if emojis == nil {
		emojis = model.StringArray{}
	}

	fileIDs := model.StringArray(in.FileIDs)
	if fileIDs == nil {
		fileIDs = model.StringArray{}
	}

	editedAt := time.Now().UTC().Truncate(time.Microsecond)
	fields := map[string]any{
		"text":                 in.Text,
		"cw":                   in.CW,
		"fileIds":              fileIDs,
		"mentions":             mentions,
		"mentionedRemoteUsers": mentionedRemoteUsers,
		"tags":                 tags,
		"emojis":               emojis,
		// 編集日時は戻さない形で書く。同じノートの編集が並んだときや、時計が
		// ずれた複数のプロセスで編集したときに、後から書いた側が古い日時で
		// 上書きしないように。
		// 連合先へ送る値が前の編集より必ず進むよう、保存済みより 1ms 以上進める (#4320)。
		"updatedAt": repository.AdvanceLocalNoteEditedAt(editedAt),
	}
	// センシティブワードに当たる本文にしたときと、サイレンスされた利用者
	// (canPublicNote=false) が編集したときは、作成と同じく public を home にする。
	// サイレンスを見ないと、サイレンスされた後も、過去の public のノートを書き換えて
	// 公開のタイムラインに出し続けられる。**狭める方向だけ** (リモートの編集の
	// 取り込みと同じ)。チャンネルのノートは作成でも降格しない。
	if target.Visibility == model.NoteVisibilityPublic && target.ChannelID == nil &&
		(matchesSensitiveWords(meta, keywordFields) || (s.silencingProvider != nil && s.silencingProvider.IsSilenced(in.User.ID))) {
		fields["visibility"] = model.NoteVisibilityHome
	}
	// 行が無ければ (読んだ後に消された) 見つからないとして返す。編集日時を条件に
	// しない — 同じノートの編集が並んだときや、時計がずれたときに、正しい編集を
	// 「見つからない」で落とすため (順序の比較はリモートの `updated` 同士だけで行う)。
	wrote, err := s.noteRepo.UpdateFieldsIfExists(target.ID, fields)
	if err != nil {
		return nil, err
	}
	if !wrote {
		return nil, ErrNoteNotFound
	}
	// 保存した編集日時は、この編集の時刻ではなく「前の値より 1ms 以上進めた値」の
	// ことがある (同じミリ秒の中の編集、時計のずれ)。応答と stream には保存した値を
	// 出し、連合先へ送る `updated` とそろえる。読めなければこの編集の時刻のまま。
	// DB から読んだ時刻はプロセスのタイムゾーンで返るので UTC にそろえる (stream は
	// UTC として整形する)。保存した値はこの編集の時刻以上なので、それより後のときだけ
	// 採る (primary から読めない構成で、書く前の値に戻さないように)。
	if stored, err := s.findOnPrimary(target.ID); err == nil && stored.UpdatedAt != nil && stored.UpdatedAt.After(editedAt) {
		editedAt = stored.UpdatedAt.UTC()
	}

	prevTags := target.Tags
	before := EditedFrom{Mentions: append([]string(nil), target.Mentions...), Visibility: target.Visibility}
	target.Text = in.Text
	target.CW = in.CW
	target.FileIDs = fileIDs
	target.Mentions = mentions
	target.MentionedRemoteUsers = mentionedRemoteUsers
	target.Tags = tags
	target.Emojis = emojis
	target.UpdatedAt = &editedAt
	if v, ok := fields["visibility"].(model.NoteVisibility); ok {
		target.Visibility = v
	}

	// ハッシュタグの集計は、作成と同じく増えたほうだけを数える (減った分は本家も
	// 引かない)。タグが変わっていなければ呼ばない。
	if s.hashtagHook != nil && len(tags) > 0 && !slices.Equal([]string(prevTags), []string(tags)) {
		s.hashtagHook.OnNoteCreated(target, in.User)
	}
	// 連合先へ配る (#4320)。連合を保留中・オフにしている利用者は、作成と同じく配らない
	// (作成は Create を配らないので、相手は Update の対象を持たない)。配る中身は primary
	// から読み直した値にする — 編集日時は戻さない形で書くので、時計のずれや並んだ編集で
	// 保存された値がこの編集の時刻と違いうる。保存済みより古い `updated` を送ると、
	// Mastodon はその Update を捨てる。
	//
	// 連合の状態は、作成 (ロックした行で見る) と同じく DB から引き直して見る。
	// リクエストの時点の利用者だと、直前に連合をオフにした人の編集が出ていく。
	if s.editFederationHook != nil && !target.LocalOnly {
		noteID, author := target.ID, in.User
		safeGo(s.background, s.hookSlots, func() {
			if s.userRepo != nil {
				u, err := retryRead(func() (*model.User, error) { return s.userRepo.FindByID(author.ID) })
				if err != nil {
					slog.Warn("note edit: cannot load the author to federate the edit", "noteId", noteID, "err", err)
					return
				}
				author = u
			}
			if author.FederationStatus == model.FederationStatusPending || author.FederationStatus == model.FederationStatusOff {
				return
			}
			n, err := retryRead(func() (*model.Note, error) { return s.findOnPrimary(noteID) })
			if err != nil {
				if !repository.IsNotFound(err) {
					slog.Warn("note edit: cannot reload the note to federate the edit", "noteId", noteID, "err", err)
				}
				return
			}
			s.editFederationHook.OnNoteEdited(n, author, before)
		})
	}
	if s.indexHook != nil {
		noteID, visibility := target.ID, target.Visibility
		safeGoKind(s.background, s.hookSlots, hookIndex, func() { s.reindexEditedNote(noteID, visibility) })
	}
	// 表示中の利用者に編集を知らせる。型の名前は `edited` にする — 本家が 2023.10.0 の
	// beta で一度入れて取り消したノートの編集は `updated` に本文 (`{ cw, text }`) を
	// 載せていたので、同じ名前で形の違う本文を送ると、その形を前提にしたクライアントが
	// 本文を空で上書きしうる。**本文は載せない** — 作者が「ログインしないと本文を
	// 見せない」にしたノートでも stream の購読はできるので、載せると REST が伏せる本文が
	// 流れる。受け取った側はノートを取り直す。
	if s.noteEventPub != nil {
		s.noteEventPub.PublishToNoteStream(target.ID, "edited", map[string]any{
			"updatedAt": editedAt.Format("2006-01-02T15:04:05.000Z"),
		})
	}
	return target, nil
}

// isQuote reports whether a note that renotes another also has content of its
// own (a quote), which is what makes it editable.
func isQuote(n *model.Note) bool {
	return n.RenoteID != nil && ((n.Text != nil && *n.Text != "") || len(n.FileIDs) > 0 || n.HasPoll)
}

// reindexEditedNote replaces the search document of an edited note with what
// the database holds now.
//
// **入れ直す前に外す。** 本文と CW を消したノートは索引に入らない形になり、
// IndexNote は何もしないので、外さないと消した本文で検索に当たり続ける。
// 索引には、編集の時点の値ではなく DB から読み直した値を入れる。編集が続いたときに
// 古い版で終わらないように、また読む前に消されていたら外すだけにするため。
// **読んだ直後の削除や、続いた編集の goroutine との順序の入れ替わりは防がない** —
// notes/create の非同期の索引と同じ種類の競合で、検索の結果は DB から読み直して
// 組み立てるので、利用者に見えるのはヒットの数のずれだけ。
//
// 消えていたときに外すのに公開範囲を渡すのは、索引の実装が索引に入る公開範囲
// (public / home) のノートしか外さないため。
func (s *CreateService) reindexEditedNote(noteID string, visibility model.NoteVisibility) {
	n, err := s.findOnPrimary(noteID)
	if err != nil {
		if repository.IsNotFound(err) {
			s.indexHook.OnNoteDeleted(&model.Note{ID: noteID, Visibility: visibility})
		}
		return
	}
	s.indexHook.OnNoteDeleted(n)
	s.indexHook.OnNoteCreated(n)
}

// editReadRetryDelays are the waits before each new attempt of retryRead, the
// same as those of the delivery itself.
var editReadRetryDelays = []time.Duration{500 * time.Millisecond, 2 * time.Second}

// retryRead runs read again after a failure other than a missing row.
//
// 編集を配る前の読み取りに 1 回失敗しただけで諦めると、編集がどこにも届かず、相手に
// 古い本文が残る (#4637)。
func retryRead[T any](read func() (T, error)) (T, error) {
	row, err := read()
	for _, delay := range editReadRetryDelays {
		if err == nil || repository.IsNotFound(err) {
			break
		}
		time.Sleep(delay)
		row, err = read()
	}
	return row, err
}

// findOnPrimary reads a note from the primary database when the repository
// can, and falls back to the ordinary read otherwise.
//
// **編集はレプリカから読まない。** 読み込みはレプリカに振られうるので、作った
// 直後のノートの編集が「見つからない」になり、索引の入れ直しでは複製の前の
// (編集前の) 本文を入れ直してしまう。
func (s *CreateService) findOnPrimary(id string) (*model.Note, error) {
	if primary, ok := s.noteRepo.(repository.NotePrimaryReader); ok {
		return primary.FindByIDWithUserOnPrimary(id)
	}
	return s.noteRepo.FindByID(id)
}

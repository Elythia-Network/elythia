package entity

import (
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
)

// DriveFileLookup batch-fetches drive files by ID. Implemented by
// repository.DriveFileRepository. nil 受信時は resolver は no-op になる。
type DriveFileLookup interface {
	FindByIDs(ids []string) ([]*model.DriveFile, error)
}

// NoteReactionLookup batch-fetches a viewer's reactions across multiple notes
// to populate NoteEntity.MyReaction.
type NoteReactionLookup interface {
	FindByUserAndNoteIDs(userID string, noteIDs []string) (map[string]*model.NoteReaction, error)
}

// ChannelLookup batch-fetches channels by ID for NoteEntity.Channel embed.
type ChannelLookup interface {
	FindByIDs(ids []string) ([]*model.Channel, error)
}

// PollVoteLookup batch-fetches the viewer's votes across multiple notes so
// the resolver can mark Poll.choices[i].IsVoted=true for the choices the
// viewer has cast a vote on (#690). Returns noteID → []choice index.
type PollVoteLookup interface {
	FindByUserAndNoteIDs(userID string, noteIDs []string) (map[string][]int, error)
}

// NoteFieldResolver applies post-pack file / viewer-dependent / channel
// resolution to packed NoteEntity slices including their embedded Renote /
// Reply targets (#426)。
//
// /api/notes/* 以外の handler (antennas / channels / users / clips / roles /
// drive / i pinned 等) でも PackNotes を経由するため、共通化して quote renote
// の files が空配列 / myReaction が欠落する問題を一括で解消する。
//
// nil レシーバはすべて no-op として扱われ、構築側 (router) の wiring が
// 不完全でも panic しない。
type NoteFieldResolver struct {
	// packer packs the files the resolver embeds. 投稿の本体と同じ Packer を
	// 渡さないと、添付ファイルだけ別の mediaURL を使いうる (#3790)。
	packer       *Packer
	driveFile    DriveFileLookup
	noteReaction NoteReactionLookup
	channel      ChannelLookup
	pollVote     PollVoteLookup
	idGen        id.Generator
}

// NewNoteFieldResolver constructs a resolver. 個々の lookup が nil でも
// 適切に skip される (例えば driveFile が nil なら ResolveFiles は no-op、
// channel が nil なら ResolveViewerFields の channel 解決のみ skip)。
//
// pk packs the embedded files. A nil pk leaves their URLs raw, so the caller
// passes the Packer it packs the notes with.
func NewNoteFieldResolver(pk *Packer, driveFile DriveFileLookup, noteReaction NoteReactionLookup, channel ChannelLookup, idGen id.Generator) *NoteFieldResolver {
	return &NoteFieldResolver{
		packer:       pk,
		driveFile:    driveFile,
		noteReaction: noteReaction,
		channel:      channel,
		idGen:        idGen,
	}
}

// SetPollVoteLookup attaches a PollVoteLookup so ResolveViewerFields populates
// Poll.choices[i].IsVoted for the viewer (#690). Setter rather than
// constructor arg to keep New… signature stable for existing call sites.
func (r *NoteFieldResolver) SetPollVoteLookup(p PollVoteLookup) {
	if r == nil {
		return
	}
	r.pollVote = p
}

// Apply runs ResolveFiles + ResolveViewerFields in order. caller の典型 1 行
// 適用パスを縮める用途。
func (r *NoteFieldResolver) Apply(notes []NoteEntity, viewer *model.User) {
	if r == nil {
		return
	}
	r.ResolveFiles(notes)
	r.ResolveViewerFields(notes, viewer)
}

// ResolveFiles collects file IDs from the slice (including embedded Renote /
// Reply targets), batch-fetches DriveFile rows, then populates each entity's
// `Files` field with packed entities.
//
// **folder と user は埋めない (どちらも null)。** ノートの添付は未認証の閲覧者
// にも出るが、フォルダの名前と階層は本人だけのもの。本家もノートの添付は
// オプション無しの packManyByIds で包み、folder と user を null にする
// (folderId と userId は出す)。Web Push の payload を小さく保つ意味もある (#2737)。
func (r *NoteFieldResolver) ResolveFiles(notes []NoteEntity) {
	if r == nil || r.driveFile == nil {
		return
	}
	fileMap, ok := r.fetchNoteFiles(notes)
	if !ok {
		return
	}
	for i := range notes {
		r.populateNoteFiles(&notes[i], fileMap)
	}
}

// fetchNoteFiles collects the file IDs of the slice (including embeds) and
// batch-fetches the rows. ok=false means there is nothing to populate.
func (r *NoteFieldResolver) fetchNoteFiles(notes []NoteEntity) (map[string]*model.DriveFile, bool) {
	var allIDs []string
	for i := range notes {
		allIDs = appendNoteFileIDs(allIDs, &notes[i])
	}
	if len(allIDs) == 0 {
		return nil, false
	}
	files, err := r.driveFile.FindByIDs(allIDs)
	if err != nil || len(files) == 0 {
		return nil, false
	}
	fileMap := make(map[string]*model.DriveFile, len(files))
	for _, f := range files {
		fileMap[f.ID] = f
	}
	return fileMap, true
}

// populateNoteFiles packs the fetched files into n and its embeds.
func (r *NoteFieldResolver) populateNoteFiles(n *NoteEntity, fileMap map[string]*model.DriveFile) {
	if n == nil {
		return
	}
	packed := make([]any, 0, len(n.FileIDs))
	for _, fid := range n.FileIDs {
		f, ok := fileMap[fid]
		if !ok {
			continue
		}
		packed = append(packed, r.packer.PackDriveFile(f, r.idGen))
	}
	n.Files = packed
	r.populateNoteFiles(n.Renote, fileMap)
	r.populateNoteFiles(n.Reply, fileMap)
}

// ResolveViewerFields fills MyReaction (when viewer != nil) and Channel on
// each note plus its Renote / Reply embed using batch lookups.
func (r *NoteFieldResolver) ResolveViewerFields(notes []NoteEntity, viewer *model.User) {
	if r == nil || len(notes) == 0 {
		return
	}
	if viewer != nil && r.noteReaction != nil {
		var noteIDs []string
		for i := range notes {
			noteIDs = appendNoteIDs(noteIDs, &notes[i])
		}
		if len(noteIDs) > 0 {
			reactionMap, err := r.noteReaction.FindByUserAndNoteIDs(viewer.ID, noteIDs)
			if err == nil {
				for i := range notes {
					applyMyReaction(&notes[i], reactionMap)
				}
			}
		}
	}
	// Poll.choices[i].IsVoted を viewer の poll_vote から populate (#690)。
	// frontend MkPoll の `showResult = isVoted || closed` 判定が reload 後も
	// true 維持されるため、結果表示 toggle が永続化される。
	if viewer != nil && r.pollVote != nil {
		var pollNoteIDs []string
		for i := range notes {
			pollNoteIDs = appendPollNoteIDs(pollNoteIDs, &notes[i])
		}
		if len(pollNoteIDs) > 0 {
			voteMap, err := r.pollVote.FindByUserAndNoteIDs(viewer.ID, pollNoteIDs)
			if err == nil {
				for i := range notes {
					applyMyPollVotes(&notes[i], voteMap)
				}
			}
		}
	}
	if r.channel != nil {
		var channelIDs []string
		for i := range notes {
			channelIDs = appendNoteChannelIDs(channelIDs, &notes[i])
		}
		if len(channelIDs) > 0 {
			channels, err := r.channel.FindByIDs(channelIDs)
			if err == nil {
				chMap := make(map[string]*model.Channel, len(channels))
				for _, ch := range channels {
					chMap[ch.ID] = ch
				}
				for i := range notes {
					applyChannel(&notes[i], chMap)
				}
			}
		}
	}
}

// appendNoteFileIDs / appendNoteIDs / appendNoteChannelIDs / applyMyReaction /
// applyChannel は NoteEntity と embed 1 階層を統一的に走査する補助関数。
// 元は internal/api/notes/handler.go に閉じていたが、本 resolver の他
// handler への展開 (#426) に伴って entity に再配置している。

// embed の深さは packer 側 (maxNoteEmbedDepth) が抑えるので、走査は素直に
// 再帰する。depth-2 の renote.renote / renote.reply も files を持つため、
// 1 階層で止めると添付が空のまま返る。
func appendNoteFileIDs(dst []string, n *NoteEntity) []string {
	if n == nil {
		return dst
	}
	dst = append(dst, n.FileIDs...)
	dst = appendNoteFileIDs(dst, n.Renote)
	return appendNoteFileIDs(dst, n.Reply)
}

// appendNoteIDs collects note IDs whose viewer myReaction should be batch
// fetched. reactionCount==0 の note は誰も reaction していない = viewer の
// reaction もあり得ないので fetch 対象から外す (upstream populateMyReaction の
// `if (reactionsCount === 0) return undefined` 相当、#1641)。これにより
// reaction の無い note が多い timeline では IN リストが縮み myReaction の
// batch SELECT が軽くなる。
//
// upstream の「作成 2 秒以内は fetch skip」guard と reactionAndUserPairCache
// 優先参照は mk-go では採用しない (#1641 の意図的 divergence):
//   - 2 秒 guard は per-note fetch を避ける TS の最適化だが、mk-go は元から
//     ページ単位の単一 batch SELECT なので不要。むしろ guard を入れると直前に
//     自分が reaction した直後 (<2s) の note で myReaction が undefined になり
//     機能的に劣化する。mk-go は実値を返す方を優先する。
//   - reactionAndUserPairCache 優先は REST note が pairCache を持たない
//     (#1640 で streaming 限定) ため REST 経路では効かない。
func appendNoteIDs(dst []string, n *NoteEntity) []string {
	if n == nil {
		return dst
	}
	if n.ReactionCount > 0 {
		dst = append(dst, n.ID)
	}
	if n.Renote != nil && n.Renote.ReactionCount > 0 {
		dst = append(dst, n.Renote.ID)
	}
	// reply embed は detail:false で pack され myReaction を出さない (#1816) ので
	// fetch 対象に含めない (applyMyReaction も reply には適用しない)。
	return dst
}

// appendPollNoteIDs collects note IDs that have an attached poll (top-level
// + Renote / Reply embed) so the viewer's votes can be batch-fetched.
func appendPollNoteIDs(dst []string, n *NoteEntity) []string {
	if n == nil {
		return dst
	}
	if n.Poll != nil {
		dst = append(dst, n.ID)
	}
	if n.Renote != nil && n.Renote.Poll != nil {
		dst = append(dst, n.Renote.ID)
	}
	if n.Reply != nil && n.Reply.Poll != nil {
		dst = append(dst, n.Reply.ID)
	}
	return dst
}

// applyMyPollVotes marks Poll.choices[i].IsVoted=true for the viewer's
// recorded choices (#690). Operates on top-level + Renote / Reply embed.
func applyMyPollVotes(n *NoteEntity, voteMap map[string][]int) {
	if n == nil {
		return
	}
	if n.Poll != nil {
		applyVotedChoices(n.Poll, voteMap[n.ID])
	}
	if n.Renote != nil && n.Renote.Poll != nil {
		applyVotedChoices(n.Renote.Poll, voteMap[n.Renote.ID])
	}
	if n.Reply != nil && n.Reply.Poll != nil {
		applyVotedChoices(n.Reply.Poll, voteMap[n.Reply.ID])
	}
}

func applyVotedChoices(p *PollEntity, choices []int) {
	if p == nil || len(choices) == 0 {
		return
	}
	for _, idx := range choices {
		if idx >= 0 && idx < len(p.Choices) {
			p.Choices[idx].IsVoted = true
		}
	}
}

func appendNoteChannelIDs(dst []string, n *NoteEntity) []string {
	if n == nil {
		return dst
	}
	if n.ChannelID != nil && *n.ChannelID != "" {
		dst = append(dst, *n.ChannelID)
	}
	if n.Renote != nil && n.Renote.ChannelID != nil && *n.Renote.ChannelID != "" {
		dst = append(dst, *n.Renote.ChannelID)
	}
	if n.Reply != nil && n.Reply.ChannelID != nil && *n.Reply.ChannelID != "" {
		dst = append(dst, *n.Reply.ChannelID)
	}
	return dst
}

func applyMyReaction(n *NoteEntity, reactionMap map[string]*model.NoteReaction) {
	if n == nil {
		return
	}
	// myReaction も upstream populateMyReaction と同じく legacy text alias を
	// Unicode に変換してから colon-form 正規化する (reactions map と一貫、#1816)。
	if r, ok := reactionMap[n.ID]; ok {
		nr := normalizeReactionWithLegacy(r.Reaction)
		n.MyReaction = &nr
	}
	if n.Renote != nil {
		if r, ok := reactionMap[n.Renote.ID]; ok {
			nr := normalizeReactionWithLegacy(r.Reaction)
			n.Renote.MyReaction = &nr
		}
	}
	// reply embed は upstream で detail:false の pack のため myReaction を持たない
	// (NoteEntityService.ts:437 reply は detail:false / :453-459 myReaction は
	// detail block 内、#1816)。renote embed (detail:true) のみ myReaction を出す。
}

func applyChannel(n *NoteEntity, chMap map[string]*model.Channel) {
	if n == nil {
		return
	}
	setChannel := func(target *NoteEntity) {
		if target == nil || target.ChannelID == nil {
			return
		}
		ch, ok := chMap[*target.ChannelID]
		if !ok {
			return
		}
		target.Channel = &ChannelLite{
			ID:                    ch.ID,
			Name:                  ch.Name,
			UserID:                ch.UserID,
			Color:                 ch.Color,
			IsSensitive:           ch.IsSensitive,
			AllowRenoteToExternal: ch.AllowRenoteToExternal,
		}
	}
	setChannel(n)
	setChannel(n.Renote)
	setChannel(n.Reply)
}

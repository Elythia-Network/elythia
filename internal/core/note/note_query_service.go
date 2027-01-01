package note

import (
	"context"
	"slices"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// QueryService provides read-only note queries used by notes/* endpoints.
type QueryService struct {
	noteRepo       repository.NoteRepository
	followingRepo  repository.FollowingRepository
	favoriteRepo   repository.NoteFavoriteRepository
	threadMuteRepo repository.NoteThreadMutingRepository
	// ephemeral はリレー由来で DB に無いノートの読み取り元 (#2332)。
	// **読み取り専用**。閲覧では materialize しない (リンクを踏まれるたびに
	// 永続化されると DB を膨らませない目的が崩れる)。
	ephemeral EphemeralNoteReader
	// moderatorChecker は、退会したローカルの利用者のノートを個別に読む経路
	// (notes/renotes の起点、notes/state) で、モデレーターにだけ見せるのに使う
	// (#4385)。未配線なら誰にも見せない。操作 (RequireVisible) は使わない。
	moderatorChecker ModeratorChecker
}

// ModeratorChecker reports whether a user is a moderator.
type ModeratorChecker interface {
	IsModerator(userID string) bool
}

// SetModeratorChecker lets moderators read notes of local users who deleted
// their account through ListRenotes and State (#4385).
func (s *QueryService) SetModeratorChecker(m ModeratorChecker) { s.moderatorChecker = m }

func (s *QueryService) isModerator(viewer *model.User) bool {
	return viewer != nil && s.moderatorChecker != nil && s.moderatorChecker.IsModerator(viewer.ID)
}

// EphemeralNoteReader reads relay-delivered notes that live only in Redis
// (#2332)。実装は core/ephemeral.Store。
//
// Touch は読み取りのたびに TTL を打ち直す。閲覧で materialize しない方針の
// ため、詳細を開いた直後に期限切れでリアクションできなくなる穴が空く。
type EphemeralNoteReader interface {
	GetNote(ctx context.Context, id string) (*model.Note, error)
	Touch(ctx context.Context, n *model.Note) error
}

// SetEphemeralReader attaches the ephemeral note reader. Optional — nil keeps
// the database-only behaviour.
func (s *QueryService) SetEphemeralReader(r EphemeralNoteReader) {
	s.ephemeral = r
}

// readEphemeral returns the ephemeral note for noteID and extends its TTL.
// 見つからなければ nil を返す。
func (s *QueryService) readEphemeral(noteID string) *model.Note {
	if s.ephemeral == nil {
		return nil
	}
	ctx := context.Background()
	n, err := s.ephemeral.GetNote(ctx, noteID)
	if err != nil || n == nil {
		return nil
	}
	// 見られているノートは生かしておく。
	_ = s.ephemeral.Touch(ctx, n)
	return n
}

// NewQueryService creates a new QueryService.
// followingRepoはfollowers可視性のチェックに使われる。nilを許容する。
func NewQueryService(noteRepo repository.NoteRepository, followingRepo repository.FollowingRepository) *QueryService {
	return &QueryService{noteRepo: noteRepo, followingRepo: followingRepo}
}

// SetFavoriteRepo enables isFavorited reporting on State(). nil でも State
// は動くが isFavorited は常に false になる。
func (s *QueryService) SetFavoriteRepo(r repository.NoteFavoriteRepository) {
	s.favoriteRepo = r
}

// SetThreadMutingRepo enables isMutedThread reporting on State(). nil でも
// State は動くが isMutedThread は常に false になる。
func (s *QueryService) SetThreadMutingRepo(r repository.NoteThreadMutingRepository) {
	s.threadMuteRepo = r
}

// Show returns the requested note if it exists and the viewer can see it.
// viewerはnil可 (未認証ユーザー)。返り値は handler 側で pack されるため、
// Renote / Reply embed まで full preload する (#425 重量経路)。
//
// **visibility check 込み**。federation 経路 (= internal/api/ap で AP
// 経由 lookup する用) では使うが、HTTP API の notes/show は ID 指定なら
// visibility 違反でも note を返す upstream 仕様 (#799) なので、そちらは
// ShowForAPI を使うこと。
func (s *QueryService) Show(viewer *model.User, noteID string) (*model.Note, error) {
	n, err := s.ShowUnfiltered(noteID)
	if err != nil {
		return nil, err
	}
	if !CanSeeNote(viewer, n, s.followingRepo) {
		return nil, ErrNoteNotFound
	}
	return n, nil
}

// ShowUnfiltered returns the requested note whether or not a viewer can see it.
// The caller must hide the contents from viewers who cannot (ap/show does, as
// upstream does by packing the note for the viewer).
//
// ShowForAPI と違い、DB の障害を not-found と分けて返し、ephemeral は見ない。
func (s *QueryService) ShowUnfiltered(noteID string) (*model.Note, error) {
	n, err := s.noteRepo.FindByIDWithRelations(noteID)
	if err != nil {
		// **DB 障害を not-found に丸めない** (#2799)。
		if !repository.IsNotFound(err) {
			return nil, err
		}
		return nil, ErrNoteNotFound
	}
	return n, nil
}

// ShowForAPI returns the requested note for the HTTP /api/notes/show
// endpoint without applying the followers-only / specified visibility
// check. upstream Misskey TS が「ID を既に知っている viewer には公開する」
// 設計を採るため (#799) — drop-in 互換のために合わせる。
//
// timeline / replies / renotes / children 等の二次経路は引き続き
// CanSeeNote (= requireVisible) で filter する。federation 経路
// (= ap/handler の Show callsite) も visibility check 維持で leak しない。
func (s *QueryService) ShowForAPI(noteID string) (*model.Note, error) {
	n, err := s.noteRepo.FindByIDWithRelations(noteID)
	if err == nil {
		return n, nil
	}
	// **DBの障害をnot-foundに丸めない** (#4577)。
	if !repository.IsNotFound(err) {
		return nil, err
	}
	// DB に無ければ ephemeral を見る。**materialize はしない** (#2332)。
	if eph := s.readEphemeral(noteID); eph != nil {
		return eph, nil
	}
	return nil, ErrNoteNotFound
}

// ShowForAPIOnPrimary is the primary-backed counterpart of ShowForAPI. The
// notes/show response redaction depends on current visibility and the current
// author requireSignin preference.
func (s *QueryService) ShowForAPIOnPrimary(noteID string) (*model.Note, error) {
	primary, ok := s.noteRepo.(repository.NotePrimaryReader)
	if ok {
		n, err := primary.FindByIDWithRelationsOnPrimary(noteID)
		if err == nil {
			return n, nil
		}
		if !repository.IsNotFound(err) {
			return nil, err
		}
	}
	if eph := s.readEphemeral(noteID); eph != nil {
		return eph, nil
	}
	return nil, ErrNoteNotFound
}

// RequireVisible loads a single note and verifies the viewer can see it.
// Returns ErrNoteNotFound when the note does not exist OR the viewer cannot
// see it (followers / specified visibility). Used by mutation endpoints that
// must reject non-viewer actions while hiding existence — favorites/create
// (#1443) や clips/add-note (#1456) 等の「ID 既知 viewer が favorite / clip
// など別 channel に note を永続化する」経路で、author が visibility を絞った
// 後も content が漏れ続ける / 存在が漏れる security risk を防ぐためのチェック。
//
// 戻り値の note は handler 側で pack せず捨てるか top-level フィールド
// だけを参照する想定 (#425)。pack 用 full preload が必要なら Show を使う。
func (s *QueryService) RequireVisible(viewer *model.User, noteID string) (*model.Note, error) {
	n, err := s.requireVisible(viewer, noteID)
	if err != nil {
		return nil, err
	}
	// 退会したローカルの利用者のノートには、モデレーターを含め誰にも操作させない
	// (#4385)。お気に入り・クリップ・ストリーミングの購読がここを通る。成功させる
	// と、消えたはずのノートが残っているかを外から探れる。
	if authorDeletedLocally(n) {
		return nil, ErrNoteAuthorDeleted
	}
	return n, nil
}

// requireReadable is requireVisible for read paths that start from one note
// (ListRenotes, State). A note of a local user who deleted their account reads
// as missing, except to moderators (#4385).
func (s *QueryService) requireReadable(viewer *model.User, noteID string) (*model.Note, error) {
	n, err := s.requireVisible(viewer, noteID)
	if err != nil {
		return nil, err
	}
	if authorDeletedLocally(n) && !s.isModerator(viewer) {
		return nil, ErrNoteAuthorDeleted
	}
	return n, nil
}

// requireVisible は visibility check 用の軽量ロード。返り値の note は
// 呼び出し元で pack せず捨てるか top-level フィールドだけを参照する想定 (#425)。
// Show は handler に返す note を full preload するため別経路。
func (s *QueryService) requireVisible(viewer *model.User, noteID string) (*model.Note, error) {
	n, err := s.noteRepo.FindByIDWithUser(noteID)
	if err != nil {
		// **DB 障害を not-found に丸めない** (#2799)。
		if !repository.IsNotFound(err) {
			return nil, err
		}
		return nil, ErrNoteNotFound
	}
	if err := s.RequireVisibleLoaded(viewer, n); err != nil {
		return nil, err
	}
	return n, nil
}

// RequireVisibleLoaded verifies that the viewer can see the already-loaded
// note n, without reading the note again. It returns ErrNoteNotFound when the
// viewer cannot see it, and any other error when that could not be determined.
// Unlike RequireVisible it does not look at whether the author deleted their
// account.
func (s *QueryService) RequireVisibleLoaded(viewer *model.User, n *model.Note) error {
	// **フォローを引けなかったことを「見えない」に丸めない** (#4580)。CanSeeNote は
	// 判定できないとfalseを返すので、理由を受け取って分ける。
	var followErr error
	var follows func(viewerID, authorID string) bool
	if s.followingRepo != nil {
		follows = func(viewerID, authorID string) bool {
			ok, err := s.followingRepo.Exists(viewerID, authorID)
			followErr = err
			return err == nil && ok
		}
	}
	if !CanSeeNoteFunc(viewer, n, follows) {
		if followErr != nil {
			return followErr
		}
		return ErrNoteNotFound
	}
	return nil
}

// CanSee reports whether viewer may see the already-loaded note n, using the
// service's followingRepo for follower checks. requireVisible が「不存在も
// 非閲覧も ErrNoteNotFound に集約して存在隠蔽する」のに対し、caller が
// 「存在は確認済みで可視性だけ別エラーにしたい」場合に使う。例: notes/translate
// は upstream TS に合わせ、非可視を NO_SUCH_NOTE ではなく専用の
// CANNOT_TRANSLATE_INVISIBLE_NOTE で返す (#1445)。
func (s *QueryService) CanSee(viewer *model.User, n *model.Note) bool {
	return CanSeeNote(viewer, n, s.followingRepo)
}

// ListRenotes returns the renotes of the given noteID after filtering for visibility.
// 元のノートが閲覧できない場合はErrNoteNotFoundを返す。
func (s *QueryService) ListRenotes(viewer *model.User, noteID, untilID, sinceID string, limit int) ([]*model.Note, error) {
	if _, err := s.requireReadable(viewer, noteID); err != nil {
		return nil, err
	}
	// visibility は repository が LIMIT 前に SQL push-down する (#1500)。post-fetch
	// filterVisible だとページ過少充填 + followers 判定 N+1 になるため撤去。親 note の
	// requireVisible ゲートは維持。viewer==nil は匿名 (public/home のみ)。
	return s.noteRepo.ListRenotesOf(noteID, viewerIDOf(viewer), untilID, sinceID, limit)
}

// ListReplies returns replies to the given noteID after filtering for visibility.
//
// upstream replies.ts は親 note の存在/可視性チェックを行わず、replyId=noteId の
// visibility-filtered query を実行し空なら 200 [] を返す (getNote を呼ばない、#1929)。
// reply 自体は repository が viewer 可視性で filter するため、親が不在/不可視でも
// leak は増えない。renotes.ts は getNote で 404 にするため ListRenotes は requireVisible
// を維持する点と非対称 (upstream の各 endpoint 仕様に合わせる)。
func (s *QueryService) ListReplies(viewer *model.User, noteID, untilID, sinceID string, limit int) ([]*model.Note, error) {
	// visibility は repository が LIMIT 前に SQL push-down する (#1500)。
	return s.noteRepo.ListRepliesOf(noteID, viewerIDOf(viewer), untilID, sinceID, limit)
}

// ListChildren returns notes that reply to or quote the given noteID.
//
// upstream children.ts も replies.ts 同様に親 note チェックを行わず空なら 200 [] (#1929)。
func (s *QueryService) ListChildren(viewer *model.User, noteID, untilID, sinceID string, limit int) ([]*model.Note, error) {
	// visibility は repository が LIMIT 前に SQL push-down する (#1500)。
	return s.noteRepo.ListChildrenOf(noteID, viewerIDOf(viewer), untilID, sinceID, limit)
}

// Conversation walks up the reply chain from the given noteID and returns up to
// `limit` ancestors nearest-first ([direct parent, ..., deepest ancestor]),
// matching upstream conversation.ts which pushes ancestors in walk order without
// reversal (#1948-17). The starting note itself is NOT included.
//
// 重要 (#1948-17): ancestor は visibility で filter せず raw に返す。upstream
// conversation.ts は findOneBy({id}) で全 ancestor を walk し、packMany(_, me) 側
// の hideNote で非可視 note を stub する。よって walk を可視性で打ち切らない
// (以前は CanSeeNote で break しており、可視な祖先まで truncate していた)。返り値
// には閲覧不可な ancestor も含まれるため、**呼び出し側は CanSee で判定して非可視
// note を entity.HideNoteEntity で stub する責務を負う** (handler 側で実施)。起点
// note の可視性は従来どおり Show で gate する。
func (s *QueryService) Conversation(viewer *model.User, noteID string, limit, offset int) ([]*model.Note, error) {
	start, err := s.Show(viewer, noteID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 10
	}
	if offset < 0 {
		offset = 0
	}

	if start.ReplyID == nil {
		return nil, nil
	}
	// 親をたどる。offset 件分の近い親を skip してから limit 件収集する
	// (upstream conversation.ts: i を increment し i > offset のみ push、
	// conversation.length == limit で停止)。id の並びを 1 回で引き、ノートは返す分だけを
	// まとめて引く。
	//
	// offset は利用者の値なので足し算があふれうるが、負の件数は空で返る。チェーンの
	// 長さを超える offset と同じ結果になる。
	ids, err := s.noteRepo.ListReplyChainIDs(*start.ReplyID, offset+limit)
	if err != nil {
		return nil, err
	}
	// 返信先が輪になっていると、起点に戻る。起点は返さない。
	if i := slices.Index(ids, start.ID); i >= 0 {
		ids = ids[:i]
	}
	if offset >= len(ids) {
		return nil, nil
	}
	ids = ids[offset:]
	// 可視性で打ち切らない: 非可視な祖先も含めて返し、stub 化は呼び出し側に
	// 委ねる (upstream packMany hideNote 挙動、#1948-17)。
	ancestors, err := s.noteRepo.FindManyByIDsWithUser(ids)
	if err != nil {
		return nil, err
	}
	// 2つの問い合わせの間に消えたノートがあれば、その手前まで返す。
	for i, n := range ancestors {
		if n.ID != ids[i] {
			ancestors = ancestors[:i]
			break
		}
	}
	// upstream は nearest-first ([直接の親, ..., 最深] ) で返す。以前の
	// reverseNotes(oldest-first) を削除 (#1948-17)。
	return ancestors, nil
}

// State returns the note's user-specific state flags.
// 匿名閲覧者 (viewer==nil) はすべて false。
//
// upstream Misskey の notes/state は isFavorited / isMutedThread のみを返す
// (isWatching は廃止) ため、こちらも同じ shape に揃える。
//
// 可視性 gate について (#1948-17): upstream notes/state.ts は findOneByOrFail({id})
// のみで visibility check を持たず、note ID を知る viewer は閲覧不可 note の
// isFavorited/isMutedThread を読め、かつ存在(200)/不在(500)を区別できる existence
// oracle になる。mk-go は requireVisible(CanSeeNote) で gate し、閲覧不可・不在の
// 両方を NO_SUCH_NOTE に潰す。これは upstream より strict だが existence oracle と
// state leak を塞ぐ意図的な deviation として維持する (gate を外さない)。
func (s *QueryService) State(viewer *model.User, noteID string) (*NoteState, error) {
	// State は note.ID と note.ThreadID しか触らないので軽量経路で十分 (#425)。
	note, err := s.requireReadable(viewer, noteID)
	if err != nil {
		return nil, err
	}
	state := &NoteState{}
	if viewer == nil {
		return state, nil
	}
	if s.favoriteRepo != nil {
		if ok, err := s.favoriteRepo.Exists(viewer.ID, note.ID); err == nil && ok {
			state.IsFavorited = true
		}
	}
	if s.threadMuteRepo != nil {
		// 本家 Misskey の threadId は note.threadId (ルート) を指す。reply 系の
		// ノートは自身の threadId を、ルートは自身の id を threadId として扱う。
		threadID := note.ID
		if note.ThreadID != nil && *note.ThreadID != "" {
			threadID = *note.ThreadID
		}
		if ok, err := s.threadMuteRepo.Exists(viewer.ID, threadID); err == nil && ok {
			state.IsMutedThread = true
		}
	}
	return state, nil
}

// NoteState represents notes/state response payload.
type NoteState struct {
	IsFavorited   bool `json:"isFavorited"`
	IsMutedThread bool `json:"isMutedThread"`
}

// FilterVisible drops notes the viewer cannot see. Public API for use by
// handlers that perform bulk lookups outside of QueryService (e.g. BulkShow).
func (s *QueryService) FilterVisible(viewer *model.User, rows []*model.Note) []*model.Note {
	return s.filterVisible(viewer, rows)
}

// FilterVisibleErr is FilterVisible that also reports a failed follow lookup
// (see FilterVisibleNotesErr).
func (s *QueryService) FilterVisibleErr(viewer *model.User, rows []*model.Note) ([]*model.Note, error) {
	return FilterVisibleNotesErr(viewer, rows, s.followingRepo)
}

// viewerIDOf returns the viewer's ID, or "" for an anonymous (nil) viewer.
// repository の visibility push-down (applyViewerVisibility) は viewerID="" を
// 匿名 (public/home のみ) として扱う (#1500)。
func viewerIDOf(viewer *model.User) string {
	if viewer == nil {
		return ""
	}
	return viewer.ID
}

// filterVisible drops notes the viewer cannot see.
func (s *QueryService) filterVisible(viewer *model.User, rows []*model.Note) []*model.Note {
	return FilterVisibleNotes(viewer, rows, s.followingRepo)
}

package federation

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/repository"
)

// QuoteApprovalRemover removes approvals granted by a local author.
type QuoteApprovalRemover interface {
	DeleteByAuthorAndQuoter(authorID, quoterID string) ([]model.NoteQuoteAuthorization, error)
}

// ApprovalDeleteSender delivers the revocation of an approval stamp.
type ApprovalDeleteSender interface {
	SendApprovalDelete(author, quoter *model.User, a *model.NoteQuoteAuthorization) error
}

// NoteUpdateSender re-delivers a local note as an Update.
type NoteUpdateSender interface {
	SendNoteUpdate(note *model.Note, author *model.User) error
}

// QuoteRevoker withdraws the quote approvals a local author granted to someone
// they block (#3234 段階 4、mk-go 独自)。Mastodon はブロックでは取り消さないが、
// 段階 2 でブロック中の QuoteRequest は Reject するので、ブロックする前に出した
// 承認だけが残り続けていた。
//
// 承認の行を先に消す (承認は 404 になる)。配送は承認ごとのジョブにして、ブロックの
// 応答から切り離す (#4557)。承認 1 件につき、フォロワーの inbox を引いてその数だけ
// 配送を積むので、承認の多い相手をブロックすると応答が待たされる。ジョブにすれば、
// 途中でサーバーが止まっても残りが続き、失敗した承認だけをやり直せる。
type QuoteRevoker struct {
	approvals QuoteApprovalRemover
	users     interface {
		FindByID(id string) (*model.User, error)
	}
	notes interface {
		FindByID(id string) (*model.Note, error)
	}
	deletes ApprovalDeleteSender
	updates NoteUpdateSender
	urls    *activitypub.URLBuilder
	// jobs が nil なら、その場で配送する。
	jobs QuoteRevocationQueue
}

// QuoteRevocationQueue queues the delivery of one revocation, which
// QuoteRevoker.DeliverRevocation runs later.
type QuoteRevocationQueue interface {
	EnqueueRevokeQuoteApproval(payload queue.RevokeQuoteApprovalPayload) error
}

// SetQueue makes RevokeQuotesOnBlock queue the deliveries through q.
func (r *QuoteRevoker) SetQueue(q QuoteRevocationQueue) { r.jobs = q }

// NewQuoteRevoker constructs a QuoteRevoker.
func NewQuoteRevoker(approvals QuoteApprovalRemover, users interface {
	FindByID(id string) (*model.User, error)
}, notes interface {
	FindByID(id string) (*model.Note, error)
}, deletes ApprovalDeleteSender, updates NoteUpdateSender, urls *activitypub.URLBuilder) *QuoteRevoker {
	return &QuoteRevoker{approvals: approvals, users: users, notes: notes, deletes: deletes, updates: updates, urls: urls}
}

// RevokeQuotesOnBlock withdraws the approvals blockerID gave to blockeeID's
// quotes. 取り消すのは作者がブロックしたときだけ (承認を出したのは作者)。
func (r *QuoteRevoker) RevokeQuotesOnBlock(blockerID, blockeeID string) {
	author, err := r.users.FindByID(blockerID)
	if err != nil || !author.IsLocal() {
		if err != nil {
			slog.Warn("quote revocation: find blocker", "blocker", blockerID, "err", err)
		}
		return
	}
	rows, err := r.approvals.DeleteByAuthorAndQuoter(blockerID, blockeeID)
	if err != nil {
		slog.Warn("quote revocation: remove approvals", "blocker", blockerID, "blockee", blockeeID, "err", err)
		return
	}
	if len(rows) == 0 {
		return
	}
	for i := range rows {
		a := &rows[i]
		job := queue.RevokeQuoteApprovalPayload{
			AuthorID: blockerID, QuoterID: blockeeID,
			ApprovalID: a.ID, NoteID: a.NoteID, QuotingURI: a.QuotingURI,
		}
		if r.jobs != nil {
			err = r.jobs.EnqueueRevokeQuoteApproval(job)
		} else {
			err = r.DeliverRevocation(job)
		}
		if err != nil {
			slog.Warn("quote revocation: deliver", "approval", a.ID, "err", err)
		}
	}
}

// DeliverRevocation sends the revocation of one removed approval: the Delete,
// and the quoting note without the approval when the quoter is local too. An
// error means that it should be tried again; receiving the same Delete or
// Update twice changes nothing.
func (r *QuoteRevoker) DeliverRevocation(job queue.RevokeQuoteApprovalPayload) error {
	author, err := r.users.FindByID(job.AuthorID)
	if err != nil {
		return ignoreNotFound("quote revocation: find author", err)
	}
	quoter, err := r.users.FindByID(job.QuoterID)
	if err != nil {
		return ignoreNotFound("quote revocation: find quoter", err)
	}
	a := &model.NoteQuoteAuthorization{ID: job.ApprovalID, NoteID: job.NoteID, QuoterID: job.QuoterID, QuotingURI: job.QuotingURI}
	if err := r.deletes.SendApprovalDelete(author, quoter, a); err != nil {
		return fmt.Errorf("quote revocation: send delete: %w", err)
	}
	// 引用する投稿もこちらのものなら、承認を外した Update を配り直す (第三者は
	// 承認の抜けた Update を受けて引用を未承認に戻す)。リモートの相手の投稿は
	// 相手のサーバーが配り直す。
	noteID, ok := strings.CutPrefix(a.QuotingURI, r.urls.NoteURI(""))
	if !ok {
		return nil
	}
	note, err := r.notes.FindByID(noteID)
	if err != nil {
		return ignoreNotFound("quote revocation: find quoting note", err)
	}
	// 相手本人の投稿だけ (他人の投稿を相手の名前で配り直さない)。
	if note.UserID != quoter.ID {
		return nil
	}
	if err := r.updates.SendNoteUpdate(note, quoter); err != nil {
		return fmt.Errorf("quote revocation: send update: %w", err)
	}
	return nil
}

// ignoreNotFound wraps err with what, or returns nil when the row is gone:
// trying again would not bring it back.
func ignoreNotFound(what string, err error) error {
	if repository.IsNotFound(err) {
		return nil
	}
	return fmt.Errorf("%s: %w", what, err)
}

// SendApprovalDelete implements ApprovalDeleteSender: the Delete goes to the
// author's followers and, for a remote quoter, to the quoter's inbox.
// 引用した相手のサーバーは引用する投稿の Update を自分で配り直す (Mastodon の
// Delete#revoke_quote)。作者のフォロワーは、引用される投稿を見て引用を知った相手。
func (h *QuoteRequestDeliveryHook) SendApprovalDelete(author, quoter *model.User, a *model.NoteQuoteAuthorization) error {
	body, err := json.Marshal(h.renderer.RenderQuoteAuthorizationDelete(&model.Note{ID: a.NoteID, UserID: author.ID}, a))
	if err != nil {
		return err
	}
	// 引用を書き換えるのは相手のサーバーなので、相手へ先に送る (フォロワーへの
	// 送信が落ちても相手には届く)。ローカルの相手には送らない (DeliverToUser が
	// ローカルを飛ばす)。フォロワーへの送信では相手の inbox を除く (同じ inbox へ
	// 二度 POST しない、#2567)。
	if err := h.deliver.DeliverToUser(author.ID, quoter, body); err != nil {
		return err
	}
	var exclude map[string]bool
	if !quoter.IsLocal() {
		exclude = map[string]bool{preferredInbox(quoter): true}
	}
	return h.deliver.DeliverToFollowersExcluding(author.ID, body, exclude)
}

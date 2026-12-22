package ap

import (
	"log/slog"
	"net/http"

	"github.com/elythia-network/elythia/internal/core/notesfilter"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/labstack/echo/v5"
)

// FetchSignerAuthenticator identifies the remote user who signed a GET for an
// ActivityPub object (#3914). Implemented by federation.SignedFetchAuthenticator,
// which only uses keys already stored in the database.
type FetchSignerAuthenticator interface {
	AuthenticateFetch(req *http.Request) (*model.User, error)
}

// DeliveryGate reports whether this server federates with a host: it is not
// blocked, not outside the federation allowlist, and not an instance an admin
// suspended (the same decision as delivery), answering false when that cannot
// be decided. Implemented by instance.Service.
type DeliveryGate interface {
	CanFetchOptionalRemoteData(host string) bool
}

// SetFetchSigner wires what lets a signed GET of /notes/:id and
// /notes/:id/activity return followers-only and specified notes to a remote
// user allowed to see them (#3914): the authenticator, and the two delivery
// decisions a signer's host must pass (delivery, and deliverSoftware for
// meta.deliverSuspendedSoftware). Without them only public and home notes are
// served, as before.
func (h *Handler) SetFetchSigner(a FetchSignerAuthenticator, delivery DeliveryGate, deliverSoftware SoftwareSuspensionChecker) {
	h.fetchSigner, h.fetchDelivery, h.fetchDeliverSoftware = a, delivery, deliverSoftware
}

// showNoteForFetch returns the note a GET of /notes/:id may serve, or nil for 404.
// A non-nil error means the note could not be read (500), not that it is hidden.
//
// Public and home notes are served to anyone, signed or not. Otherwise the
// request must be signed by a remote user who may see the note (noteForSigner).
func (h *Handler) showNoteForFetch(c *echo.Context, noteID string) (*model.Note, error) {
	n, err := h.queryService.Show(nil, noteID)
	if err != nil {
		// **DB 障害を not-found に丸めない** (#4517)。404 は相手に「無い」と伝わる。
		if !lookupMiss(err) {
			return nil, err
		}
		n, err = h.noteForSigner(c, noteID)
		if err != nil {
			return nil, err
		}
	}
	// 退会したローカルの利用者のノート (#3207 で行もノートも残る) は連合にも
	// 出さない。Delete(actor) を配った後なので、無いのと同じ 404 にする。
	if n != nil && notesfilter.IsDeletedLocalAuthor(n.User) {
		return nil, nil
	}
	return n, nil
}

// noteForSigner returns a local note that is not visible anonymously when the
// request is signed by a remote user who may see it, or nil.
//
// The signer may see the note when all of these hold:
//   - the signature verifies against a key already stored for a known remote
//     user (FetchSignerAuthenticator)
//   - the signer is neither suspended nor deleted
//   - the signer's host is one this server delivers to (signerHostAllowed)
//   - the note is visible to the signer under the rule timelines and the
//     viewer's own reads use (corenote.CanSeeNote): a follower, the replied-to
//     user or a mentioned user for followers-only, an addressee for specified
//   - there is no block between the signer and the author, in either direction
//
// Any other outcome is nil, so a caller answers 404 whether the note is missing
// or hidden. The error is non-nil only when the note could not be read.
func (h *Handler) noteForSigner(c *echo.Context, noteID string) (*model.Note, error) {
	req := c.Request()
	if h.fetchSigner == nil || req.Header.Get("Signature") == "" {
		return nil, nil
	}
	signer, err := h.authenticateFetch(c)
	if err != nil {
		slog.Debug("ap: signed fetch not authenticated", "noteId", noteID, "error", err)
		return nil, nil
	}
	if signer == nil || signer.IsSuspended || signer.IsDeleted || !h.signerHostAllowed(signer) {
		return nil, nil
	}
	n, err := h.queryService.Show(signer, noteID)
	if err != nil {
		if !lookupMiss(err) {
			return nil, err
		}
		return nil, nil
	}
	// **ローカルの投稿だけ。** リモートの投稿は原本へ転送するもので、見せるか
	// どうかは原本のサーバーが決める。ここで見せると、こちらが持っている
	// フォローの記録で、原本のサーバーの判断を上書きしてしまう。
	if n.UserHost != nil {
		return nil, nil
	}
	if h.blockedEitherWay(n.UserID, signer.ID) {
		return nil, nil
	}
	return n, nil
}

// signerHostAllowed reports whether a signer's host may read non-public notes:
// this server must deliver to it (DeliveryGate and deliverSuspendedSoftware),
// and must not refuse its activities (inboxSuspendedSoftware).
//
// It returns false when either delivery decision is not wired. The inbox
// software check is skipped when softwareBlocker is nil, as it is for ap/show.
//
// **meta を読めないときは見せない。** 配送の判定 (ShouldSkipDelivery) は、
// 読めないときに連合を止めないよう通す側に倒すが、ここで通すと止めた相手に
// 見せない投稿を返しうる。同じ内容の判定を見せない側に倒す
// CanFetchOptionalRemoteData を使う。ソフトウェアの判定は、meta や instance を
// 読めないときに通す (配送と同じ)。
//
// **配送と同じ相手にだけ見せる。** フォロワー限定・指名の投稿は、配送で届く
// 相手には既に届いている。配送を止めた相手 (ブロック、許可リストの外、管理者が
// 止めたインスタンス、配送停止のソフトウェア) にここで返すと、止めた意味が
// 無くなる。
func (h *Handler) signerHostAllowed(signer *model.User) bool {
	return signer.Host != nil && h.signedFetchHostAllowed(*signer.Host)
}

// signedFetchHostAllowed reports whether a signed GET may be exchanged with
// host: the same hosts the server delivers to (the instance is neither
// blocked nor suspended, and its software is not suspended from delivery or
// from the inbox). It fails closed when the checks are not wired.
//
// 受け入れ (署名した人のホスト) と外へ出す側 (ap/show で照会した人の鍵を見せる相手)
// で同じ判定を使う。配送を止めた相手に、ローカルの利用者の keyId を出さない。
func (h *Handler) signedFetchHostAllowed(host string) bool {
	if host == "" || h.fetchDelivery == nil || h.fetchDeliverSoftware == nil {
		return false
	}
	if !h.fetchDelivery.CanFetchOptionalRemoteData(host) || h.fetchDeliverSoftware.IsSuspended(host) {
		return false
	}
	return h.softwareBlocker == nil || !h.softwareBlocker.IsSuspended(host)
}

// blockedEitherWay reports whether either user blocks the other. It fails
// closed (true) when blocking cannot be checked.
func (h *Handler) blockedEitherWay(a, b string) bool {
	if h.relation.Blocking == nil {
		return true
	}
	for _, pair := range [2][2]string{{a, b}, {b, a}} {
		blocked, err := h.relation.Blocking.Exists(pair[0], pair[1])
		if err != nil || blocked {
			return true
		}
	}
	return false
}

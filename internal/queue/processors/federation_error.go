package processors

import (
	sqldriver "database/sql/driver"
	"encoding/json"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/core/federrlog"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/queue"
)

// reasonError attaches the federrlog reason to an inbox failure without
// changing its message (#4419).
//
// 文は破棄のログとジョブの失敗の理由にそのまま出るので変えない。分類は失敗した段で
// 決め、文から読み直さない (文の言い回しを変えると分類が黙って変わるため)。
type reasonError struct {
	reason string
	err    error
}

func (e *reasonError) Error() string { return e.err.Error() }
func (e *reasonError) Unwrap() error { return e.err }

// withReason wraps err with reason. nil stays nil.
func withReason(reason string, err error) error {
	if err == nil {
		return nil
	}
	return &reasonError{reason: reason, err: err}
}

// reasonOf returns the reason attached to err, or fallback when none is.
func reasonOf(err error, fallback string) string {
	var re *reasonError
	if errors.As(err, &re) {
		return re.reason
	}
	return fallback
}

// SetFederationErrorRecorder wires the log of federation failures (#4419).
// nil records nothing.
func (p *InboxProcessor) SetFederationErrorRecorder(r federrlog.Recorder) {
	p.errorLog = r
}

// SetFederationErrorLocalUsers wires the check that the owner of a personal
// inbox is a known local user before an inbound failure is recorded with it
// (#4419). nil records inbound failures without the local user.
func (p *InboxProcessor) SetFederationErrorLocalUsers(r KnownLocalUsers) {
	p.errorLocalUsers = r
}

// KnownLocalUsers reports whether an id is a local user already confirmed,
// without a database query (federation.Resolver.KnownLocalUser).
type KnownLocalUsers interface {
	KnownLocalUser(id string) bool
}

// existingLocalUserID returns id when it is a known local user, or "".
//
// path の id は相手が好きに書けるので、そのまま残すと宛先を変えるだけで行を増やせる。
// 失敗のたびに DB を引くと、相手が引く回数を押せるので、受付で確かめた参照の
// キャッシュ (resolver の localReferenceCache) にある利用者だけを残す。キャッシュに
// 無ければ (別のプロセスで受け付けたなど) 利用者は残さない。
func existingLocalUserID(r KnownLocalUsers, id string) string {
	if r == nil || id == "" || !r.KnownLocalUser(id) {
		return ""
	}
	return id
}

// isLocalInfraError reports whether err is a failure of this server's own
// database rather than of the remote (#4419).
//
// 識別できるものだけを外す: 引けなかったこと (ErrLookupUnavailable /
// ErrInboundLocalReferenceFailure)、壊れた接続 (driver.ErrBadConn)、PostgreSQL の
// 基盤のエラー (SQLSTATE の class 08 接続・40 トランザクションの失敗・53 資源の不足・
// 57 運用者の介入・58 システムのエラー)。データのエラー (22・23 など) は相手の本文が
// 原因のことがあるので processing_failed として残す。
func isLocalInfraError(err error) bool {
	if errors.Is(err, federation.ErrLookupUnavailable) || errors.Is(err, federation.ErrInboundLocalReferenceFailure) ||
		errors.Is(err, sqldriver.ErrBadConn) {
		return true
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && len(pgErr.Code) >= 2 {
		switch pgErr.Code[:2] {
		case "08", "40", "53", "57", "58":
			return true
		}
	}
	return false
}

// recordInboxFailure records one failed inbox job (#4419).
//
// actor があればその URI とホストで、無ければ keyId から読んだ申告の URI とホストで
// 残す。verified は actor の署名を確かめたか。false の actor は keyId から解決した
// だけの相手で、keyId の URL と actor の URI が違う相手 (fragment の無い keyId など) を
// actor の URI で引けるようにするために使う。fields は署名が覆う本文から読んだ
// activity の種類と id (読めていなければ nil)。署名を確かめる前の本文は読まない。
// 個人の inbox の持ち主は path から読むので、実在するローカルの利用者のときだけ残す。
func (p *InboxProcessor) recordInboxFailure(payload queue.InboxPayload, actor *model.User, verified bool, fields *federation.ActivityFields, reason string, err error) {
	if p.errorLog == nil || reason == "" {
		return
	}
	e := federrlog.Entry{
		Direction:   federrlog.DirectionInbound,
		LocalUserID: existingLocalUserID(p.errorLocalUsers, inboxOwnerID(payload.Path)),
		Reason:      reason,
		HTTPStatus:  federrlog.HTTPStatusOf(err),
		Err:         err,
	}
	if actor != nil && actor.Host != nil && actor.URI != nil {
		e.Host, e.ActorURI = *actor.Host, *actor.URI
		e.Verified = verified
	} else if parsed, perr := activitypub.ParseSignatureHeader(payload.Headers["Signature"]); perr == nil {
		e.ActorURI, e.Host = federrlog.FromKeyID(parsed.KeyID)
	}
	if fields != nil {
		e.ActivityType, e.ActivityID = fields.Type, fields.ID
	}
	p.errorLog.Record(e)
}

// inboxOwnerID returns the local user id of a personal inbox path
// (`/users/<id>/inbox`), or "" for the shared inbox.
func inboxOwnerID(path string) string {
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	rest, ok := strings.CutPrefix(path, "/users/")
	if !ok {
		return ""
	}
	id, ok := strings.CutSuffix(rest, "/inbox")
	if !ok || id == "" || strings.Contains(id, "/") {
		return ""
	}
	return id
}

// SetFederationErrorRecorder wires the log of federation failures (#4419).
// nil records nothing.
func (p *DeliverProcessor) SetFederationErrorRecorder(r federrlog.Recorder) {
	p.errorLog = r
}

// recordDeliverFailure records one failed delivery attempt (#4419).
//
// 相手の actor は配送のジョブに無い (宛先は inbox の URL だけ) ので残さない。こちらの
// 利用者は署名した利用者。activity の種類と id は、こちらが作った本文から読む
// (失敗したときだけ読む)。
func (p *DeliverProcessor) recordDeliverFailure(payload queue.DeliverPayload, host, reason string, status int, err error) {
	if p.errorLog == nil || reason == "" {
		return
	}
	var probe struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}
	_ = json.Unmarshal(payload.Body, &probe)
	kind := probe.Type
	if kind == "" {
		kind = payload.ActivityKind
	}
	p.errorLog.Record(federrlog.Entry{
		Direction:    federrlog.DirectionOutbound,
		Host:         host,
		LocalUserID:  payload.SignerUserID,
		ActivityType: kind,
		ActivityID:   probe.ID,
		Reason:       reason,
		HTTPStatus:   status,
		Err:          err,
		// こちらが送った配送なので、相手のホストとこちらの利用者は確かめた値。
		Verified: true,
	})
}

// recordTransportFailure records a delivery that got no response (#4419).
// local は相手へ送る前の、こちら側の失敗 (署名鍵が読めないなど)。相手との連合の
// 失敗ではないので残さない。
func (p *DeliverProcessor) recordTransportFailure(payload queue.DeliverPayload, host string, local bool, err error) {
	if local {
		return
	}
	p.recordDeliverFailure(payload, host, federrlog.TransportReason(err), 0, err)
}

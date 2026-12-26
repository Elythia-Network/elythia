package federation

import (
	"time"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/core/notedelivery"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// ExtractEmojiTags exposes the unexported extractEmojiTags for external tests.
var ExtractEmojiTags = extractEmojiTags

// UpsertEmojis exposes the unexported upsertEmojis method for external tests.
func (r *Resolver) UpsertEmojis(tags []activitypub.EmojiTag, host string) []string {
	return r.upsertEmojis(tags, host)
}

// ExtractAttachments exposes the unexported extractAttachments for external tests (#378).
var ExtractAttachments = extractAttachments

// UpsertAttachments exposes the unexported upsertAttachments method for external tests.
func (r *Resolver) UpsertAttachments(docs []activitypub.Document, userID, host *string) []string {
	return r.upsertAttachments(docs, userID, host, false)
}

// SetProbeBudget shrinks the per-document image-probe budget so tests do not
// have to burn attachmentProbeBudget of wall clock.
func (r *Resolver) SetProbeBudget(d time.Duration) { r.probeBudget = d }

// CollectAttachedFileTypes exposes the unexported collectAttachedFileTypes for external tests.
func (r *Resolver) CollectAttachedFileTypes(fileIDs []string) []string {
	return r.collectAttachedFileTypes(fileIDs)
}

// ExtractMentionTags exposes the unexported extractMentionTags for external tests (#397).
var ExtractMentionTags = extractMentionTags

// MergeMentionIDs exposes the unexported mergeMentionIDs for external tests (#397).
var MergeMentionIDs = mergeMentionIDs

// ResolveMentionedUserIDs exposes the unexported resolveMentionedUserIDs for external tests.
func (r *Resolver) ResolveMentionedUserIDs(hrefs []string) ([]string, error) {
	return r.resolveMentionedUserIDs(hrefs)
}

// SpecifiedAudience exposes the unexported specifiedAudience for external tests.
var SpecifiedAudience = specifiedAudience

// ExceedsRemoteMentionLimit exposes the unexported exceedsRemoteMentionLimit
// for external tests, with a fixed limit.
func ExceedsRemoteMentionLimit(n *model.Note, mentions, tagHrefs []string, limit int) bool {
	return exceedsRemoteMentionLimit(n, mentions, tagHrefs, func() int { return limit })
}

// ExceedsRemoteMentionLimitFunc exposes exceedsRemoteMentionLimit with a lazy
// limit, so tests can observe whether the limit is looked up.
var ExceedsRemoteMentionLimitFunc = exceedsRemoteMentionLimit

// ProcessRemoteMove exposes the unexported processRemoteMove for external
// tests (#2414)。refreshActor 経由では届かないゲート (クールダウン / 連鎖上限 /
// URI 不一致) を直接突くために公開する。
func (r *Resolver) ProcessRemoteMove(src *model.User, prevMovedAt *time.Time, visited map[string]bool) {
	r.processRemoteMove(src, prevMovedAt, visited, nil)
}

// KeyFetchFailureCount exposes the size of the key-refresh backoff map so tests
// can assert that expired entries are pruned (they are otherwise unobservable).
func (r *Resolver) KeyFetchFailureCount() int {
	r.keysMu.RLock()
	defer r.keysMu.RUnlock()
	return len(r.keyFetchFailures)
}

// MarkKeyFetchFailed exposes markKeyFetchFailed for external tests.
func (r *Resolver) MarkKeyFetchFailed(userID string) { r.markKeyFetchFailed(userID) }

// FeaturedPinLimit exposes the pin cap so external tests do not hardcode it.
// **同じ値を push 側 (`handleAdd`) と pull 側 (`resolveFeaturedNotes`) が使う**
// ので、片方だけ変えたらテストが落ちる形にしておく。
const FeaturedPinLimit = featuredPinLimit

// SetInboundMentionFetchBudget overrides inboundMentionFetchBudget for one test.
func SetInboundMentionFetchBudget(t interface{ Cleanup(func()) }, d time.Duration) {
	prev := inboundMentionFetchBudget
	inboundMentionFetchBudget = d
	t.Cleanup(func() { inboundMentionFetchBudget = prev })
}

// HoldMentionFetchSlots takes every unknown-actor fetch slot until release is
// called, as if other inbox workers were fetching.
func (r *Resolver) HoldMentionFetchSlots() (release func()) {
	n := cap(r.mentionFetch.slots)
	for range n {
		r.mentionFetch.slots <- struct{}{}
	}
	return func() {
		for range n {
			<-r.mentionFetch.slots
		}
	}
}

// InboundMentionFetchSlots exposes inboundMentionFetchSlots for external tests.
const InboundMentionFetchSlots = inboundMentionFetchSlots

// InboundMentionFailureTTL exposes inboundMentionFailureTTL for external tests.
const InboundMentionFailureTTL = inboundMentionFailureTTL

// NewRemoteStatsFetcherRedirectingTo returns a RemoteStatsFetcher whose
// requests to https://<any host>/... go to target (an httptest server URL),
// for external tests (#3465).
func NewRemoteStatsFetcherRedirectingTo(target string) *RemoteStatsFetcher {
	return newRemoteStatsFetcherWithTransport(redirectTransport{target: target})
}

// SetSoftwareSuspensionCheckerForTest replaces the software suspension checker.
//
// 構築子の必須の引数にした依存 (#3823) を、補助関数が作った resolver へ後から
// 入れるための seam。同じパッケージのテストならフィールドへ直接代入するところを、
// 外部パッケージ (federation_test) のテストから行う。
func (r *RemoteUserResolver) SetSoftwareSuspensionCheckerForTest(c SoftwareSuspensionChecker) {
	r.softwareBlocker = c
}

// WithRepos returns a hook built by NewNoteDeleteDeliveryHook from h's other
// arguments and the given repositories (#3833).
//
// 外部テストは作った後でフィールドへ代入できないので、構築子で作り直す。
func (h *NoteDeleteDeliveryHook) WithRepos(userRepo repository.UserRepository, noteRepo repository.NoteRepository) *NoteDeleteDeliveryHook {
	return NewNoteDeleteDeliveryHook(h.deliver, h.renderer, h.urls, userRepo, noteRepo, h.relay, h.rules)
}

// WithRelay returns a hook built by NewNoteDeleteDeliveryHook from h's other
// arguments and the given relay and delivery rules (#4432).
func (h *NoteDeleteDeliveryHook) WithRelay(relay RelayBroadcaster, rules *notedelivery.Registry) *NoteDeleteDeliveryHook {
	return NewNoteDeleteDeliveryHook(h.deliver, h.renderer, h.urls, h.userRepo, h.noteRepo, relay, rules)
}

// ExtractRemoteFields exposes the unexported extractRemoteFields for external tests.
var ExtractRemoteFields = extractRemoteFields

// SetRenderRetryDelays replaces the waits between the attempts to render a
// note for delivery.
func (h *NoteDeliveryHook) SetRenderRetryDelays(delays ...time.Duration) {
	h.renderRetryDelays = delays
}

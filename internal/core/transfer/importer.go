package transfer

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// FollowingService is the subset of core/following.Service used by imports.
//
// FollowOptions 引数 (#1058) で CSV row 由来の withReplies 等の preference を
// threading する。adapter layer で corefollowing.FollowOptions に bridge する
// ため transfer package 単位で interface を切る (= core/following 直接依存を
// 避ける)。
type FollowingService interface {
	Follow(followerID, followeeID string, opts FollowOptions) (any, error)
}

// FollowOptions mirrors the relevant subset of corefollowing.FollowOptions
// that CSV imports need to threading. WithReplies is parsed from the CSV row;
// Silent is always set by the following import.
type FollowOptions struct {
	WithReplies bool
	// Silent suppresses the importer's `follow` main stream events and user
	// webhooks (本家 ImportFollowingProcessorService は silent: true で積む)。
	Silent bool
}

// BlockingService is the subset of core/blocking.Service used by imports.
type BlockingService interface {
	// BlockSilent blocks without the unfollow main stream events / webhooks.
	// 本家はブロックのインポートを silent: true で処理する
	// (ImportBlockingProcessorService)。
	BlockSilent(blockerID, blockeeID string) (*model.Blocking, error)
}

// MutingService is the subset of core/muting.Service used by imports.
type MutingService interface {
	Mute(muterID, muteeID string, expiresAt *time.Time) (*model.Muting, error)
}

// ImporterDeps bundles the dependencies needed by Importer.
type ImporterDeps struct {
	UserRepo     repository.UserRepository
	UserListRepo repository.UserListRepository
	AntennaRepo  repository.AntennaRepository
	Drive        DriveReader
	Following    FollowingService
	Blocking     BlockingService
	Muting       MutingService
	Notifier     NotificationDispatcher
	IDGen        id.Generator
	SelfHost     string // instance host for detecting local acct entries

	// Resolver and ResolveQueue bring in remote users that are not in the
	// database (#4426): rows pointing at them are queued as their own jobs.
	// When either is nil those rows are skipped.
	Resolver     RemoteUserResolver
	ResolveQueue ResolveEnqueuer
	// ListProxyFollow follows remote list members with the proxy account.
	ListProxyFollow ListProxyFollower
	// ListEvents tells the open list timelines about imported members (#4664).
	// nil publishes nothing.
	ListEvents ListMemberEvents
	// Policies reads the list owner's userEachUserListsLimit. nil skips the
	// check.
	Policies PolicyReader
}

// Importer reads a previously-uploaded DriveFile and applies the contained
// operations to the requesting user's account.
type Importer struct {
	deps     ImporterDeps
	timeouts hostTimeouts
}

// NewImporter constructs an Importer from the given dependencies.
func NewImporter(deps ImporterDeps) *Importer {
	return &Importer{deps: deps, timeouts: hostTimeouts{now: time.Now}}
}

// SetRemoteResolution wires the remote user resolver and the queue for rows
// whose remote user is not in the database (#4426).
func (i *Importer) SetRemoteResolution(resolver RemoteUserResolver, queue ResolveEnqueuer) {
	i.deps.Resolver = resolver
	i.deps.ResolveQueue = queue
}

// SetListProxyFollow wires the proxy follow for remote list members.
func (i *Importer) SetListProxyFollow(p ListProxyFollower) {
	i.deps.ListProxyFollow = p
}

// SetListMemberEvents wires the events for members added to a list.
func (i *Importer) SetListMemberEvents(e ListMemberEvents) {
	i.deps.ListEvents = e
}

// ImportResult captures per-item counters returned to the caller. 本家と同じく
// 完了の通知は出さない (#2106) ので、読むのはテストとログだけ。
type ImportResult struct {
	Total   int
	Applied int
	Skipped int
	// Deferred counts rows queued to resolve a remote user first (#4426).
	Deferred int
}

// importConfig carries per-call options threaded through Import via functional
// options. Currently only the import-following job-level withReplies fallback.
type importConfig struct {
	withReplies bool
}

// ImportOption configures a single Import call (functional-options pattern so
// existing callers need no signature change)。
type ImportOption func(*importConfig)

// WithFollowReplies sets the import-following job-level withReplies fallback
// used when a CSV row omits its per-line withReplies field (upstream
// `withReplies ?? job.data.withReplies`)。他 import type では無視される。
func WithFollowReplies(v bool) ImportOption {
	return func(c *importConfig) { c.withReplies = v }
}

// Import reads the DriveFile referenced by fileID and dispatches the content
// to the handler matching importType. Errors per-item are logged and counted
// as Skipped so that a single malformed entry does not abort the batch.
func (i *Importer) Import(ctx context.Context, userID, importType, fileID string, opts ...ImportOption) (*ImportResult, error) {
	var cfg importConfig
	for _, o := range opts {
		o(&cfg)
	}
	user, err := i.deps.UserRepo.FindByID(userID)
	if err != nil {
		return nil, fmt.Errorf("find user: %w", err)
	}
	if i.deps.Drive == nil {
		return nil, errors.New("drive reader not configured")
	}
	_, body, err := i.deps.Drive.Fetch(fileID)
	if err != nil {
		return nil, fmt.Errorf("fetch drive file: %w", err)
	}

	var result *ImportResult
	switch importType {
	case ImportFollowing:
		result, err = i.importFollowing(user, body, cfg.withReplies)
	case ImportBlocking:
		result, err = i.importBlocking(user, body)
	case ImportMuting:
		result, err = i.importMuting(user, body)
	case ImportUserLists:
		result, err = i.importUserLists(user, body)
	case ImportAntennas:
		result, err = i.importAntennas(user, body)
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedType, importType)
	}
	if err != nil {
		return nil, err
	}

	// #2106 N25: upstream の通知 type enum には exportCompleted のみが存在し importCompleted
	// は無い (Import*ProcessorService も完了通知を発火しない)。import 完了通知を出すと
	// strict-enum decode を行う client (misskey_dart 等) が未知 type で notification 一覧の
	// decode を巻き込んで crash しうるため、upstream 同様に通知を発火しない。
	return result, nil
}

// parseAcct splits a "username" or "username@host" string into lowercase
// username and (optional) host. Returns an error if the string is empty or
// malformed.
func parseAcct(s string) (username string, host *string, err error) {
	s = strings.TrimSpace(strings.TrimPrefix(s, "@"))
	if s == "" {
		return "", nil, errors.New("empty acct")
	}
	at := strings.IndexByte(s, '@')
	if at < 0 {
		return strings.ToLower(s), nil, nil
	}
	username = strings.ToLower(s[:at])
	h := strings.ToLower(s[at+1:])
	if username == "" || h == "" {
		return "", nil, errors.New("malformed acct")
	}
	return username, &h, nil
}

// scanCSV yields non-empty trimmed lines from a CSV body.
func scanCSV(body []byte) []string {
	s := bufio.NewScanner(bytes.NewReader(body))
	s.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	out := make([]string, 0, 32)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if line == "" {
			continue
		}
		out = append(out, line)
	}
	return out
}

// logSkip emits a warning log for an import entry that was skipped due to an
// error. 引数は呼び出し元が各行の位置を埋める想定。
func logSkip(importType, acct string, err error) {
	slog.Warn("transfer import: skipped entry",
		"type", importType, "target", acct, "err", err)
}

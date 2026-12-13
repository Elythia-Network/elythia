package transfer

import (
	"fmt"
	"strings"
	"time"

	"github.com/elythia-network/elythia/internal/model"
)

// importFollowing parses a CSV body of `acct[,key=value...]` lines and applies
// a follow for each. A remote user that is not in the database is queued to
// be resolved and followed by its own job (#4426).
//
// Supported optional fields (key=value form, comma-separated after the acct):
//   - `withReplies=true|false`: initial value for `following.withReplies`. Any
//     other value (or absence) defaults to false (= upstream-equivalent loose
//     parsing, matching `value === 'true'` semantics).
//
// upstream Misskey TS の export-following CSV は `acct,withReplies=BOOL` 2 fields
// で row を出力する (ExportFollowingProcessorService.ts:98)。upstream の import
// 側 (ImportFollowingProcessorService.ts:75) は `parts.slice(2)` で parse する
// バグがあり 2-fields export と整合しないが、mk-go は `parts[1:]` から parse して
// 実 export format と一致させる。
//
// 設計判断 (#1605): upstream は行ごとに follow job を enqueue するが、
// Elythia は DB にいる行を 1 つのジョブの中で順に処理する。外へ問い合わせる
// 必要のある行 (DB にいないリモートの利用者) だけを、行ごとの取り込みの
// ジョブに回す (#4426、import_resolve.go)。
func (i *Importer) importFollowing(user *model.User, body []byte, jobWithReplies bool) (*ImportResult, error) {
	if i.deps.Following == nil {
		return nil, fmt.Errorf("following service not configured")
	}
	lines := scanCSV(body)
	res := &ImportResult{Total: len(lines)}
	seen := make(map[string]struct{})
	for _, line := range lines {
		acctStr, opts, withRepliesSet := parseFollowingCSVLine(line)
		// CSV row が withReplies を省略していたら job-level の値を fallback に
		// 使う (upstream `withReplies ?? job.data.withReplies`)。
		if !withRepliesSet {
			opts.WithReplies = jobWithReplies
		}
		target, remote, err := i.lookupTarget(acctStr)
		if err != nil {
			res.Skipped++
			logSkip(ImportFollowing, acctStr, err)
			continue
		}
		if remote != nil {
			i.deferResolve(res, seen, ResolveRequest{UserID: user.ID, Type: ImportFollowing,
				Username: remote.username, Host: remote.host, WithReplies: opts.WithReplies})
			continue
		}
		logApplyResult(res, ImportFollowing, acctStr, i.apply(user, ImportFollowing, "", target, opts.WithReplies))
	}
	logDeferred(ImportFollowing, user.ID, res)
	return res, nil
}

// parseFollowingCSVLine splits a CSV row into its acct field and any optional
// `key=value` fields, returning the acct, a populated FollowOptions, and
// whether the row carried an explicit `withReplies` field. The presence flag
// lets the caller fall back to the job-level withReplies when the row omits it
// (upstream `line[1] ? line[1] === 'true' : job.data.withReplies`)。
//
// 不正な field (= `=` を含まない trailing fragment や未知の key) は silently
// skip する (= upstream の `switch (key)` で default なしの挙動と一致)。
func parseFollowingCSVLine(line string) (string, FollowOptions, bool) {
	parts := strings.Split(line, ",")
	acct := strings.TrimSpace(parts[0])
	var opts FollowOptions
	withRepliesSet := false
	for _, kv := range parts[1:] {
		k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if !ok {
			continue
		}
		switch k {
		case "withReplies":
			// upstream Misskey TS の `value === 'true'` と同 semantics: 文字列
			// "true" 以外は (空文字 / "false" / "invalid" 等) すべて false。
			opts.WithReplies = v == "true"
			withRepliesSet = true
		}
	}
	return acct, opts, withRepliesSet
}

// importBlocking parses `acct` lines and applies a block per entry.
// 行の扱いは importFollowing と同じ (#1605、#4426)。
func (i *Importer) importBlocking(user *model.User, body []byte) (*ImportResult, error) {
	if i.deps.Blocking == nil {
		return nil, fmt.Errorf("blocking service not configured")
	}
	return i.importAcctLines(user, body, ImportBlocking), nil
}

// importMuting parses `acct` lines and applies a permanent mute per entry.
// 本家と同様に ExpiresAt は nil (無期限) で作成する。
func (i *Importer) importMuting(user *model.User, body []byte) (*ImportResult, error) {
	if i.deps.Muting == nil {
		return nil, fmt.Errorf("muting service not configured")
	}
	return i.importAcctLines(user, body, ImportMuting), nil
}

// importAcctLines applies importType to every `acct` line of body.
func (i *Importer) importAcctLines(user *model.User, body []byte, importType string) *ImportResult {
	lines := scanCSV(body)
	res := &ImportResult{Total: len(lines)}
	seen := make(map[string]struct{})
	for _, line := range lines {
		// 本家と同じく最初の欄だけを acct として読む (`line.split(',')[0]`)。
		// Mastodon のミュートの書き出しは `acct,通知もミュートするか` の 2 欄。
		acct := strings.TrimSpace(strings.Split(line, ",")[0])
		target, remote, err := i.lookupTarget(acct)
		if err != nil {
			res.Skipped++
			logSkip(importType, acct, err)
			continue
		}
		if remote != nil {
			i.deferResolve(res, seen, ResolveRequest{UserID: user.ID, Type: importType,
				Username: remote.username, Host: remote.host})
			continue
		}
		logApplyResult(res, importType, acct, i.apply(user, importType, "", target, false))
	}
	logDeferred(importType, user.ID, res)
	return res
}

// importUserLists parses `listName,acct[,withReplies=bool]` lines and creates
// or reuses a UserList per listName, adding the referenced user to it.
func (i *Importer) importUserLists(user *model.User, body []byte) (*ImportResult, error) {
	lines := scanCSV(body)
	res := &ImportResult{Total: len(lines)}
	seen := make(map[string]struct{})

	// 既存の (name -> *UserList) キャッシュ。同じ名前のリストは共有する。
	cache := make(map[string]*model.UserList)
	if existing, err := i.deps.UserListRepo.ListByUser(user.ID); err == nil {
		for _, l := range existing {
			cache[l.Name] = l
		}
	}

	for _, line := range lines {
		parts := strings.Split(line, ",")
		if len(parts) < 2 {
			res.Skipped++
			continue
		}
		listName := strings.TrimSpace(parts[0])
		acctStr := strings.TrimSpace(parts[1])
		if listName == "" || acctStr == "" {
			res.Skipped++
			continue
		}
		// 書き出しは `listName,acct,withReplies=bool` (本家
		// ExportUserListsProcessorService)。省略は false (本家の import と同じ)。
		withReplies, _ := withRepliesField(parts[2:])

		list, ok := cache[listName]
		if !ok {
			list = &model.UserList{
				ID:     i.deps.IDGen.Generate(time.Now()),
				UserID: user.ID,
				Name:   listName,
			}
			if err := i.deps.UserListRepo.Create(list); err != nil {
				res.Skipped++
				logSkip(ImportUserLists, acctStr, err)
				continue
			}
			cache[listName] = list
		}

		target, remote, err := i.lookupTarget(acctStr)
		if err != nil {
			res.Skipped++
			logSkip(ImportUserLists, acctStr, err)
			continue
		}
		if remote != nil {
			i.deferResolve(res, seen, ResolveRequest{UserID: user.ID, Type: ImportUserLists, ListID: list.ID,
				Username: remote.username, Host: remote.host, WithReplies: withReplies})
			continue
		}
		logApplyResult(res, ImportUserLists, acctStr, i.apply(user, ImportUserLists, list.ID, target, withReplies))
	}
	logDeferred(ImportUserLists, user.ID, res)
	return res, nil
}

package entitycompat

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// TestPullRequestWorkflowsCancelStaleRuns checks that every workflow triggered
// by a pull request cancels its previous run when the pull request is pushed
// again, and that no other kind of run can be cancelled by a later one.
//
// 指定を忘れても CI は通り、runner を占め続けるだけなので気付けない (#4588)。
// 逆に push の実行まで止めると、develop の途中の commit が検査されないまま残る。
func TestPullRequestWorkflowsCancelStaleRuns(t *testing.T) {
	const (
		perPullRequest = "${{ github.event_name == 'pull_request' && github.ref || github.run_id }}"
		onPullRequest  = "${{ github.event_name == 'pull_request' }}"
	)
	root := repoRoot(t)
	cmd := exec.Command("git", "-C", root, "ls-files", "--", ".github/workflows/*.yml", ".github/workflows/*.yaml")
	cmd.Env = filterGitEnv(os.Environ())
	out, err := cmd.Output()
	require.NoErrorf(t, err, "git ls-files に失敗した: %v", err)

	groups := map[string]string{}
	checked := map[string]bool{}
	for _, path := range strings.Fields(string(out)) {
		var wf struct {
			On          yaml.Node `yaml:"on"`
			Concurrency struct {
				Group            string `yaml:"group"`
				CancelInProgress string `yaml:"cancel-in-progress"`
			} `yaml:"concurrency"`
		}
		require.NoErrorf(t, yaml.Unmarshal([]byte(readRepoFile(t, path)), &wf), "%s", path)
		if !triggeredBy(&wf.On, "pull_request") {
			continue
		}
		name := strings.TrimPrefix(path, ".github/workflows/")
		checked[name] = true
		c := wf.Concurrency

		// codeql は push でも前の実行を止める。最新の commit の解析があれば足りる。
		if name == "codeql.yml" {
			assert.Equal(t, "true", c.CancelInProgress, "%s", path)
			assert.Contains(t, c.Group, "github.ref", "%s", path)
		} else {
			assert.Equalf(t, onPullRequest, c.CancelInProgress,
				"%s: concurrency.cancel-in-progress が無いか、PR 以外の実行も止める。docs/ci.md の「古い実行の取り消し」", path)
			assert.Truef(t, strings.HasSuffix(c.Group, "-"+perPullRequest),
				"%s: concurrency.group が `<名前>-%s` の形でない (%q)", path, perPullRequest, c.Group)
		}
		// group はリポジトリ全体で共有される。同じ名前だと、別の workflow を止め合う。
		if prev, dup := groups[c.Group]; dup {
			assert.Failf(t, "concurrency.group が重なっている", "%s と %s: %q", prev, path, c.Group)
		}
		groups[c.Group] = path
	}
	for _, name := range []string{"ci.yml", "frontend.yml", "playwright.yml", "codeql.yml"} {
		assert.Truef(t, checked[name], "%s を pull_request の workflow として拾えなかった", name)
	}
}

// triggeredBy reports whether the `on:` value on names event. It accepts the
// scalar, list and mapping forms.
func triggeredBy(on *yaml.Node, event string) bool {
	switch on.Kind {
	case yaml.ScalarNode:
		return on.Value == event
	case yaml.SequenceNode:
		for _, n := range on.Content {
			if n.Value == event {
				return true
			}
		}
	case yaml.MappingNode:
		for i := 0; i < len(on.Content); i += 2 {
			if on.Content[i].Value == event {
				return true
			}
		}
	}
	return false
}

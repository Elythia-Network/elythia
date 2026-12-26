package entitycompat

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// imageCommitArg is the build-arg that carries the source revision into an
// image.
const imageCommitArg = "MKGO_COMMIT"

// publishedImageBuilds names the workflow build steps that must be found, as
// "workflow job file".
//
// **名指しで要求する。** action の名前や書式が変わって 1 件も拾えなくなったときに、
// 検査していないのに緑になるのを防ぐ。
var publishedImageBuilds = []string{
	"docker.yml build-and-push ./Dockerfile",
	"docker.yml build-and-push-bundled ./Dockerfile.bundled",
	"build-with-plugins.yml build ./Dockerfile.bundled",
}

// TestPublishedImagesCarryCommit checks that every workflow step that builds an
// Elythia image passes the commit of the checkout.
//
// 渡し忘れてもビルドは通り、commit が空の image が配られる。空は「不明」として
// 扱うので、管理画面からのリストアの前の照合が commit を見なくなる。
func TestPublishedImagesCarryCommit(t *testing.T) {
	root := repoRoot(t)
	out, err := exec.Command("git", "-C", root, "ls-files", ".github/workflows").Output()
	require.NoError(t, err)

	found := map[string]bool{}
	for _, path := range strings.Fields(string(out)) {
		var wf struct {
			Jobs map[string]struct {
				Steps []struct {
					ID   string         `yaml:"id"`
					Uses string         `yaml:"uses"`
					Run  string         `yaml:"run"`
					With map[string]any `yaml:"with"`
				} `yaml:"steps"`
			} `yaml:"jobs"`
		}
		require.NoError(t, yaml.Unmarshal([]byte(readRepoFile(t, path)), &wf), path)
		for jobName, job := range wf.Jobs {
			// checkout したものから commit を求める step が、ビルドより前にあること。
			resolved := false
			for _, step := range job.Steps {
				if step.ID == "commit" && strings.Contains(step.Run, "git rev-parse --short=10 HEAD") {
					resolved = true
				}
				if !strings.HasPrefix(step.Uses, "docker/build-push-action@") {
					continue
				}
				file, _ := step.With["file"].(string)
				if file == "" {
					file = "Dockerfile"
				}
				if !dockerfileBuildsMkGo(t, file) {
					continue
				}
				name := filepath.Base(path) + " " + jobName + " " + file
				found[name] = true
				args, _ := step.With["build-args"].(string)
				if !resolved || !strings.Contains(args, imageCommitArg+"=${{ steps.commit.outputs.short }}") {
					t.Errorf("%s: checkoutしたcommitをbuild-argの%sで渡していません", name, imageCommitArg)
				}
			}
		}
	}
	for _, want := range publishedImageBuilds {
		if !found[want] {
			t.Errorf("%s のビルドが見つかりません (抽出が壊れたか、jobが消えています)", want)
		}
	}
}

// rootComposeBuilds names the services that must be found, as "file service".
var rootComposeBuilds = []string{
	"docker-compose.yml app",
	"docker-compose.yml migrate",
	"docker-compose.yml backup",
	"compose.uds.yaml.example mkgo",
	"compose.uds.yaml.example backup",
}

// TestRootComposeBuildsPassCommit checks that every service of the distributed
// compose files that builds an Elythia image passes the commit.
func TestRootComposeBuildsPassCommit(t *testing.T) {
	root := repoRoot(t)
	found := map[string]bool{}
	for _, name := range rootComposeFiles(t, root) {
		var doc struct {
			Services map[string]struct {
				Build yaml.Node `yaml:"build"`
			} `yaml:"services"`
		}
		require.NoError(t, yaml.Unmarshal([]byte(readRepoFile(t, name)), &doc), name)
		for svc, def := range doc.Services {
			if def.Build.IsZero() {
				continue
			}
			var build struct {
				Context    string            `yaml:"context"`
				Dockerfile string            `yaml:"dockerfile"`
				Args       map[string]string `yaml:"args"`
			}
			if def.Build.Kind == yaml.ScalarNode {
				// `build: .` の短い書き方。args を持てない。
				build.Context = def.Build.Value
			} else {
				require.NoError(t, def.Build.Decode(&build), "%s %s", name, svc)
			}
			if build.Dockerfile == "" {
				build.Dockerfile = "Dockerfile"
			}
			if !dockerfileBuildsMkGo(t, filepath.Join(build.Context, build.Dockerfile)) {
				continue
			}
			found[name+" "+svc] = true
			if got := build.Args[imageCommitArg]; got != "${"+imageCommitArg+":-}" {
				t.Errorf("%s の service %q が build の args で %s を渡していません (%q)", name, svc, imageCommitArg, got)
			}
		}
	}
	for _, want := range rootComposeBuilds {
		if !found[want] {
			t.Errorf("%s のビルドが見つかりません (抽出が壊れたか、serviceが消えています)", want)
		}
	}
}

// dockerfileBuildsMkGo reports whether the Dockerfile at path (from the
// repository root) compiles the Elythia binary.
func dockerfileBuildsMkGo(t *testing.T, path string) bool {
	t.Helper()
	return buildsMkGo(foldContinuations(stripDockerfileComments(readRepoFile(t, filepath.Clean(path)))))
}

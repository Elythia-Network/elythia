package entitycompat

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// ryukTimeoutEnv is the variable testcontainers-go reads for how long its
// cleanup container (Ryuk) waits after the last client disconnects.
const ryukTimeoutEnv = "TESTCONTAINERS_RYUK_RECONNECTION_TIMEOUT"

// envBeforeGoTest returns the value assigned to name in front of the `go test`
// of a shell command.
func envBeforeGoTest(cmd, name string) (string, bool) {
	before, _, ok := strings.Cut(cmd, "go test ")
	if !ok {
		return "", false
	}
	for _, field := range strings.Fields(before) {
		if value, found := strings.CutPrefix(field, name+"="); found {
			return value, true
		}
	}
	return "", false
}

// makeTargetGoTest returns the `go test ./...` line that `make <target>` runs.
func makeTargetGoTest(t *testing.T, target string) string {
	t.Helper()
	for line := range strings.SplitSeq(makeDryRun(t, target), "\n") {
		line = strings.TrimSpace(line)
		// recipe のコメント行も make -n に出る。
		if !strings.HasPrefix(line, "#") && strings.Contains(line, "go test ./...") {
			return line
		}
	}
	t.Fatalf("`make %s` が実行する `go test ./...` を読めなかった", target)
	return ""
}

// longestPackageRun returns how long one package can run under the given
// `go test` command line.
func longestPackageRun(t *testing.T, cmd string) time.Duration {
	t.Helper()
	flags, _ := parseTestFlags(cmd)
	value, ok := flags["-timeout"]
	if !ok {
		value = goDefaultTimeout
	}
	limit, err := time.ParseDuration(value)
	if err != nil {
		t.Fatalf("-timeout=%q を時間として読めない: %v", value, err)
	}
	if limit <= 0 {
		t.Fatalf("-timeout=%s は制限なしなので、片付けを待つ時間を決められない", value)
	}
	// -timeout は TestMain の準備の時間を数えない。go コマンドは、1 分と制限時間の
	// 10 分の 1 の長いほうだけ待ってから、プロセスごと止める。
	return limit + max(time.Minute, limit/10)
}

// ciRyukTimeout returns the value the test-shards job passes to `go test`.
func ciRyukTimeout(t *testing.T) string {
	t.Helper()
	var wf struct {
		Jobs map[string]struct {
			Env   map[string]string `yaml:"env"`
			Steps []struct {
				Run string            `yaml:"run"`
				Env map[string]string `yaml:"env"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(readRepoFile(t, ".github/workflows/ci.yml")), &wf); err != nil {
		t.Fatalf("parse ci.yml: %v", err)
	}
	job := wf.Jobs["test-shards"]
	for _, step := range job.Steps {
		if !strings.Contains(step.Run, "go test ${{ steps.shard.outputs.pkgs }}") {
			continue
		}
		// 近い指定が優先される: コマンドの前、step の env、job の env の順。
		if value, ok := envBeforeGoTest(step.Run, ryukTimeoutEnv); ok {
			return value
		}
		if value, ok := step.Env[ryukTimeoutEnv]; ok {
			return value
		}
		if value, ok := job.Env[ryukTimeoutEnv]; ok {
			return value
		}
		t.Fatalf("ci.yml の test-shards に %s が無い", ryukTimeoutEnv)
	}
	t.Fatal("ci.yml の test-shards の `go test` を読めなかった")
	return ""
}

// TestRyukOutlivesEveryTestPackage checks that CI, `make test` and
// `make test-fast` keep the testcontainers cleanup container waiting longer
// than one test package can run (#4672).
//
// go test の各パッケージは Ryuk を 1 つ共有する。終了していく Ryuk に登録を断られた
// パッケージは、登録の無いままコンテナを使い続ける (testcontainers-go v0.42.0)。待つ
// 時間が 1 パッケージの制限時間より短いと、ほかのパッケージが抜けたあと、使用中の
// コンテナまで消される。
func TestRyukOutlivesEveryTestPackage(t *testing.T) {
	ci := ciRyukTimeout(t)
	wait, err := time.ParseDuration(ci)
	if err != nil {
		// 読めない値は testcontainers-go が黙って捨て、既定の 10 秒に戻る。
		t.Fatalf("%s=%q を時間として読めない: %v", ryukTimeoutEnv, ci, err)
	}
	check := func(where, cmd string) {
		if longest := longestPackageRun(t, cmd); wait < longest {
			t.Errorf("%s: %s=%s が、1 パッケージの動きうる時間 %s より短い。使用中のコンテナが消されうる",
				where, ryukTimeoutEnv, wait, longest)
		}
	}
	check("ci.yml", ciTestCommand(t))
	for _, target := range []string{"test", "test-fast"} {
		cmd := makeTargetGoTest(t, target)
		if got, _ := envBeforeGoTest(cmd, ryukTimeoutEnv); got != ci {
			t.Errorf("`make %s` の %s が CI と違う (make=%q ci=%q)", target, ryukTimeoutEnv, got, ci)
		}
		check("make "+target, cmd)
	}
}

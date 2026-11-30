package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
)

// RelayRouteName is the entry of `proxies` that places the relay Worker among
// the outbound routes (#4304). It equals safehttp.RelayRouteName.
const RelayRouteName = "workers"

// DefaultWorkersRelayDailyLimit is the default of workersRelay.dailyLimit:
// below the 100,000 requests a day of the Workers Free plan, with a margin
// for the requests the server does not count (health checks, other
// processes started before the count).
const DefaultWorkersRelayDailyLimit = 90000

// maxWorkersRelaySecrets is how many secrets workersRelay.secrets may hold:
// the current one and the next, while it is being replaced.
const maxWorkersRelaySecrets = 2

// workersRelayPurposes are the purposes workersRelay.purposes accepts.
//
// media と other は受けない。中継 Worker は宛先へ送るヘッダーを絞る
// (Authorization や webhook のシークレットを落とす) うえ、応答を待つ時間で
// body の読み出しも打ち切るので、大きな画像や webhook・Web Push は黙って壊れる。
var workersRelayPurposes = []string{"deliver", "fetch"}

// WorkersRelaySource is the `workersRelay` section of the config file.
type WorkersRelaySource struct {
	Endpoint   string   `mapstructure:"endpoint"`
	Secrets    []string `mapstructure:"secrets"`
	Purposes   []string `mapstructure:"purposes"`
	DailyLimit *int64   `mapstructure:"dailyLimit"`
	ViaProxy   bool     `mapstructure:"viaProxy"`
}

// WorkersRelayOptions is the resolved relay Worker route (#4304).
type WorkersRelayOptions struct {
	// Endpoint is the base URL of the relay Worker.
	Endpoint string
	// Secrets are the shared secrets, tried in order.
	Secrets []string
	// Purposes are the purposes whose requests may use the relay.
	Purposes []string
	// DailyLimit is the number of requests per UTC day after which the relay
	// is not used until the next UTC day.
	DailyLimit int64
	// ViaProxy sends the requests to the Worker through the forward proxies.
	ViaProxy bool
}

// resolveWorkersRelay validates the `workersRelay` section against
// `proxies`. The section is checked only when `proxies` names the relay; a
// section that is not used is reported with a warning.
//
// エラーにはシークレットも endpoint の値も出さない (endpoint は URL に認証情報を
// 含みうる)。
func resolveWorkersRelay(src WorkersRelaySource, proxies []string) (WorkersRelayOptions, error) {
	n := 0
	for _, p := range proxies {
		if p == RelayRouteName {
			n++
		}
	}
	if n == 0 {
		if src.Endpoint != "" {
			slog.Warn("config: workersRelay is set but proxies does not list " + RelayRouteName + "; the relay worker is not used")
		}
		return WorkersRelayOptions{}, nil
	}
	if n > 1 {
		return WorkersRelayOptions{}, fmt.Errorf("invalid proxies: %q is listed %d times (list it once)", RelayRouteName, n)
	}
	if n == len(proxies) {
		// 中継を使えない要求 (http の宛先、purposes に無い用途) の行き先が無くなる。
		// 直接はつながないので、プロキシを 1 つ以上要る。
		return WorkersRelayOptions{}, errors.New("invalid proxies: list at least one forward proxy with " + RelayRouteName)
	}

	u, err := url.Parse(src.Endpoint)
	// パスは書かせない。Worker は /relay と /health だけに答えるので、パスを
	// 付けると全部の要求が断られる。
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return WorkersRelayOptions{}, errors.New("invalid workersRelay.endpoint: expected an https URL without credentials, path or query, such as https://relay.example.workers.dev")
	}
	if len(src.Secrets) == 0 || len(src.Secrets) > maxWorkersRelaySecrets {
		return WorkersRelayOptions{}, fmt.Errorf("invalid workersRelay.secrets: write one or %d secrets", maxWorkersRelaySecrets)
	}
	for i, sec := range src.Secrets {
		if sec == "" {
			return WorkersRelayOptions{}, fmt.Errorf("invalid workersRelay.secrets[%d]: empty", i)
		}
	}
	purposes := src.Purposes
	if len(purposes) == 0 {
		purposes = []string{"deliver"}
	}
	for i, p := range purposes {
		if !slices.Contains(workersRelayPurposes, p) {
			return WorkersRelayOptions{}, fmt.Errorf("invalid workersRelay.purposes[%d]: %q (supported: deliver, fetch)", i, p)
		}
	}
	limit := int64(DefaultWorkersRelayDailyLimit)
	if src.DailyLimit != nil {
		limit = *src.DailyLimit
	}
	if limit <= 0 {
		return WorkersRelayOptions{}, errors.New("invalid workersRelay.dailyLimit: must be positive")
	}
	return WorkersRelayOptions{
		Endpoint:   src.Endpoint,
		Secrets:    slices.Clone(src.Secrets),
		Purposes:   slices.Clone(purposes),
		DailyLimit: limit,
		ViaProxy:   src.ViaProxy,
	}, nil
}

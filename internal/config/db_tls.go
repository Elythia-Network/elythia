package config

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// DBTLS is the resolved TLS setting for PostgreSQL connections, expressed in
// libpq terms so the same values can be written into a keyword/value DSN and
// into a postgres:// URL.
type DBTLS struct {
	// SSLMode is one of the libpq sslmode values.
	SSLMode string
	// SSLRootCert is a path to a PEM CA bundle, or empty to use the system
	// trust store (only meaningful for verify-ca / verify-full).
	SSLRootCert string
	// explicitMode records that SSLMode came from db.extra.sslmode rather
	// than the upstream-compatible db.extra.ssl, so error hints can name the
	// key the operator actually wrote.
	explicitMode bool
}

// validSSLModes lists the libpq sslmode values pgx accepts.
var validSSLModes = map[string]bool{
	"disable":     true,
	"allow":       true,
	"prefer":      true,
	"require":     true,
	"verify-ca":   true,
	"verify-full": true,
}

// ResolveDBTLS interprets db.extra and returns the TLS setting to use.
//
// Accepted keys (case-insensitive, because Viper lowercases map keys):
//
//   - ssl: bool (or a string that parses as one). true means TLS with
//     server certificate and hostname verification against the system CAs
//     (sslmode=verify-full), false means plaintext.
//   - ssl: 'no-verify' (node-postgres' spelling of TLS without
//     verification) means sslmode=require.
//   - ssl: a map in node-postgres form. Only rejectUnauthorized is honoured;
//     rejectUnauthorized: false means TLS without verification
//     (sslmode=require), anything else means verify-full.
//   - sslmode: an explicit libpq sslmode. Mutually exclusive with ssl.
//   - sslrootcert: a path to a PEM CA file used for verification.
//
// connectionTimeoutMillis is read by ResolveDBConnectTimeout. Unknown keys
// other than these are ignored, because upstream forwards
// db.extra to the node-postgres pool as-is and configs carry pool options
// (statement_timeout etc.) that mk-go does not use.
func ResolveDBTLS(extra map[string]any) (DBTLS, error) {
	var sslVal, modeVal, rootVal any
	var hasSSL, hasMode, hasRoot bool
	for k, v := range extra {
		switch strings.ToLower(k) {
		case "ssl":
			sslVal, hasSSL = v, true
		case "sslmode":
			modeVal, hasMode = v, true
		case "sslrootcert":
			rootVal, hasRoot = v, true
		}
	}

	var out DBTLS
	if hasRoot {
		s, ok := rootVal.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return DBTLS{}, fmt.Errorf("config: db.extra.sslrootcert must be a path to a PEM CA file, got %v", rootVal)
		}
		out.SSLRootCert = strings.TrimSpace(s)
	}

	if hasSSL && hasMode {
		return DBTLS{}, errors.New("config: db.extra.ssl and db.extra.sslmode are both set; use only one of them")
	}

	if hasMode {
		s, ok := modeVal.(string)
		mode := strings.ToLower(strings.TrimSpace(s))
		if !ok || !validSSLModes[mode] {
			return DBTLS{}, fmt.Errorf("config: db.extra.sslmode %v is not one of disable, allow, prefer, require, verify-ca, verify-full", modeVal)
		}
		out.SSLMode = mode
		out.explicitMode = true
		if out.SSLRootCert != "" {
			switch mode {
			case "disable":
				return DBTLS{}, errors.New("config: db.extra.sslrootcert is set but db.extra.sslmode is disable")
			case "allow", "prefer":
				// pgx は allow / prefer では sslrootcert があっても証明書を検証せず
				// (InsecureSkipVerify)、TLS を断られれば平文へ落ちる。CA を書いた
				// 運営者は検証を期待しているはずなので、黙って無検証で繋がない。
				return DBTLS{}, fmt.Errorf("config: db.extra.sslrootcert has no effect with db.extra.sslmode %s (the certificate is not verified and the connection may fall back to plaintext); use verify-full or verify-ca to verify against it", mode)
			}
		}
		return out, nil
	}

	mode, err := sslModeFromSSLValue(sslVal, hasSSL)
	if err != nil {
		return DBTLS{}, err
	}
	out.SSLMode = mode
	if out.SSLRootCert != "" {
		switch mode {
		case "disable":
			return DBTLS{}, errors.New("config: db.extra.sslrootcert is set but TLS is disabled; set db.extra.ssl: true")
		case "require":
			// pgx は require + sslrootcert を verify-ca として扱う (libpq 互換)。
			// 検証しないと書いた運営者の意図と逆になるので、どちらを望んで
			// いるか分からないまま黙って選ばない。
			return DBTLS{}, errors.New("config: db.extra.sslrootcert contradicts disabling verification (db.extra.ssl: 'no-verify' or { rejectUnauthorized: false }); remove one of them")
		}
	}
	return out, nil
}

// sslModeFromSSLValue maps the upstream-compatible db.extra.ssl value to an
// sslmode.
func sslModeFromSSLValue(v any, present bool) (string, error) {
	if !present || v == nil {
		return "disable", nil
	}
	switch t := v.(type) {
	case bool:
		return boolSSLMode(t), nil
	case string:
		// node-postgres は 'no-verify' を { rejectUnauthorized: false } と同じに
		// 扱う (pg 8.23.0 の lib/connection-parameters.js)。文書化された書き方
		// なので起動エラーにせず、同じ「検証しない TLS」にする。
		if strings.EqualFold(strings.TrimSpace(t), "no-verify") {
			return "require", nil
		}
		b, err := strconv.ParseBool(strings.TrimSpace(t))
		if err != nil {
			return "", fmt.Errorf("config: db.extra.ssl %q is not a boolean, 'no-verify' or a map", t)
		}
		return boolSSLMode(b), nil
	case map[string]any:
		return sslModeFromTLSOptions(t)
	case map[any]any:
		m := make(map[string]any, len(t))
		for k, val := range t {
			m[fmt.Sprint(k)] = val
		}
		return sslModeFromTLSOptions(m)
	default:
		return "", fmt.Errorf("config: db.extra.ssl has unsupported type %T; use true, false, 'no-verify' or { rejectUnauthorized: false }", v)
	}
}

func boolSSLMode(b bool) string {
	// upstream (node-postgres) の `ssl: true` は Node の TLS 既定 =
	// rejectUnauthorized: true なので、証明書とホスト名を検証する。
	// pgx の require は検証しない (InsecureSkipVerify) ため verify-full に寄せる。
	if b {
		return "verify-full"
	}
	return "disable"
}

// sslModeFromTLSOptions handles the node-postgres object form of ssl.
func sslModeFromTLSOptions(m map[string]any) (string, error) {
	verify := true
	for k, v := range m {
		switch strings.ToLower(k) {
		case "rejectunauthorized":
			b, err := anyToBool(v)
			if err != nil {
				return "", fmt.Errorf("config: db.extra.ssl.rejectUnauthorized: %w", err)
			}
			verify = b
		case "ca":
			// node-postgres は PEM の中身を受けるが、pgx の sslrootcert は
			// ファイルパスしか受けない。黙って無視すると検証先が system CA に
			// すり替わって接続できなくなるので、書き換え先を示して落とす。
			return "", errors.New("config: db.extra.ssl.ca (inline PEM) is not supported; save the CA certificate to a file and set db.extra.sslrootcert to its path")
		default:
			// cert / key / servername 等も黙って捨てると意図と違う接続になる。
			return "", fmt.Errorf("config: db.extra.ssl.%s is not supported (only rejectUnauthorized is); use db.extra.sslmode / db.extra.sslrootcert instead", k)
		}
	}
	if verify {
		return "verify-full", nil
	}
	return "require", nil
}

func anyToBool(v any) (bool, error) {
	switch t := v.(type) {
	case bool:
		return t, nil
	case string:
		b, err := strconv.ParseBool(strings.TrimSpace(t))
		if err != nil {
			return false, fmt.Errorf("%q is not a boolean", t)
		}
		return b, nil
	default:
		return false, fmt.Errorf("%v is not a boolean", v)
	}
}

// dbTLS returns the TLS setting derived from c.DB.Extra.
//
// Load は同じ関数で検証してから Config を返すので、ここでエラーになるのは
// Config を手で組み立てた場合だけ。そのときは最も厳しい verify-full に倒す
// (平文や無検証に倒すと、設定の誤りが盗聴可能な接続として表に出ない)。
func (c *Config) dbTLS() DBTLS {
	t, err := ResolveDBTLS(c.DB.Extra)
	if err != nil {
		return DBTLS{SSLMode: "verify-full"}
	}
	return t
}

// dsnQuote quotes a value for a libpq keyword/value connection string.
//
// 空文字・空白・引用符・バックスラッシュを含む値をそのまま埋めると、
// 後続の keyword と連結されて別の値として解釈される (空パスワードでは
// `password= dbname=x` が password="dbname=x" になる)。
func dsnQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n\r\v\f'\\") {
		return s
	}
	r := strings.NewReplacer(`\`, `\\`, `'`, `\'`)
	return "'" + r.Replace(s) + "'"
}

// buildKeywordDSN renders a libpq keyword/value DSN.
//
// connectTimeout は秒。pgx は connect_timeout をアドレスごとの接続全体 (dial、
// TLS、認証) の上限として使い、UNIX ソケットでも効く (#3632)。0 は待ち続ける。
// 常に書くのは、未指定だと pgx が環境変数 PGCONNECT_TIMEOUT を読み、設定と
// 違う値で動くため。
func buildKeywordDSN(host string, port int, user, pass, dbname string, t DBTLS, connectTimeout int) string {
	if IsUnixSocketPath(host) {
		// UDS では TLS を張れない。
		t = DBTLS{SSLMode: "disable"}
	}
	parts := []string{
		"host=" + dsnQuote(host),
		"port=" + strconv.Itoa(port),
		"user=" + dsnQuote(user),
		"password=" + dsnQuote(pass),
		"dbname=" + dsnQuote(dbname),
		"sslmode=" + t.SSLMode,
		"connect_timeout=" + strconv.Itoa(connectTimeout),
	}
	if t.SSLRootCert != "" {
		parts = append(parts, "sslrootcert="+dsnQuote(t.SSLRootCert))
	}
	return strings.Join(parts, " ")
}

// DSN returns the PostgreSQL connection string in libpq keyword/value form.
//
// Host が "/" で始まる場合は UNIX domain socket 接続とみなす。libpq / pgx の
// 慣例に従い、host にソケットディレクトリのパスを、port に対応する PG ポート番号
// (socket 名 .s.PGSQL.<port> の末尾数字) を渡す。UDS では TLS を張れないので
// sslmode は強制的に disable になる。TLS の設定は ResolveDBTLS を参照。
func (c *Config) DSN() string {
	return c.withApplicationName(c.withSessionOptions(buildKeywordDSN(c.DB.Host, c.DB.Port, c.DB.User, c.DB.Pass, c.DB.DB, c.dbTLS(), c.dbConnectTimeoutSeconds())))
}

// jitOffOption is the startup option Elythia sends to turn JIT off on every
// connection built from DSN / SlaveDSN, unless db.jit is true.
//
// JITを切る(#4327)。Elythiaの問い合わせの多くはORDER BY id DESC LIMITで、
// 実際には数十行で止まるのに、見積もりのcostはjit_above_cost(10万)を
// 超えやすい。notes/searchでは、実行の6msにJITのコンパイルが約690ms乗って
// いた。JITの元が取れるほど長い分析の問い合わせは無いので、接続の単位で
// 切る。運営者のpostgresql.confに頼らず、同じDBを使う他のアプリにも効かせない。
// 渡し方はstartupの"options"にする。libpqもpgxも受け付ける形で、pgxは未知の
// keywordをruntime parameterとして送り、サーバーが-cを読む。jit=offのような
// keywordを直に書くと、libpqはinvalid connection optionで拒む。
const jitOffOption = "-c jit=off"

// keepsJIT reports whether db.jit asks to leave JIT to the server.
func (c *Config) keepsJIT() bool {
	return c.DB.JIT != nil && *c.DB.JIT
}

// withSessionOptions appends the startup options to a keyword/value DSN.
//
// DSNのoptionsは環境変数PGOPTIONSより優先されるので、PGOPTIONSで接続の
// 設定を渡している構成では、そのままだとPGOPTIONSが黙って効かなくなる。
// 後ろに連結して残す。同じ設定は後ろが勝つので、PGOPTIONSでjitを明示した
// ときはそちらが効く。
func (c *Config) withSessionOptions(dsn string) string {
	if c.keepsJIT() {
		return dsn
	}
	opts := jitOffOption
	if pg := strings.TrimSpace(os.Getenv("PGOPTIONS")); pg != "" {
		opts = opts + " " + pg
	}
	return dsn + " options=" + dsnQuote(opts)
}

// DBStartupOptionsHint returns an operator-facing hint when err shows that
// the server, typically a connection pooler such as PgBouncer, rejected the
// "-c jit=off" startup option Elythia sends, or "" otherwise.
//
// PgBouncerは既定では、追跡していないstartupのパラメータを拒む。
// track_extra_parametersのある版は"unsupported startup parameter in options: jit"、
// 無い版はoptionsそのものを"unsupported startup parameter: options"で拒む。
// TS版はoptionsを送らないので、PgBouncer経由のまま上げると起動で止まる。
// PGOPTIONSで渡した別のパラメータが拒まれたとき(in options: statement_timeout
// など)は、db.jitを変えても直らないので案内しない。
func (c *Config) DBStartupOptionsHint(err error) string {
	if err == nil || c.keepsJIT() {
		return ""
	}
	msg := err.Error()
	if !strings.Contains(msg, "unsupported startup parameter in options: jit") &&
		!strings.Contains(msg, "unsupported startup parameter: options") {
		return ""
	}
	return "the server (likely a connection pooler such as PgBouncer) rejected the startup options " +
		jitOffOption + " that Elythia sends to turn off PostgreSQL's JIT. " +
		"Allow jit in the pooler (for PgBouncer versions that have track_extra_parameters, add jit to it), " +
		"or set db.jit: true to stop sending it. See docs/configuration.md"
}

// withApplicationName appends application_name to a keyword/value DSN when
// DBApplicationName is set.
//
// pgx は未知の keyword を runtime parameter として送るので、DSN に足すだけで
// サーバー側の pg_stat_activity.application_name に載る。メンテナンスに入った
// ときに「Elythia の接続が 0 になったか」を名前で数えるため (#3463)。
func (c *Config) withApplicationName(dsn string) string {
	if c.DBApplicationName == "" {
		return dsn
	}
	return dsn + " application_name=" + dsnQuote(c.DBApplicationName)
}

// SlaveDSN returns the PostgreSQL connection string for the idx-th read
// replica declared in DBSlaves. idx が範囲外の場合は空文字列を返す。
//
// SSL/sslmode / Unix socket 判定と connect_timeout は primary の DB 設定に合わせる。
// Misskey 本家では dbSlaves エントリ内で sslmode を個別指定する API は無いため、
// primary の extra を継承する (same-network / same-cluster replica を前提)。
func (c *Config) SlaveDSN(idx int) string {
	if idx < 0 || idx >= len(c.DBSlaves) {
		return ""
	}
	s := c.DBSlaves[idx]
	return c.withApplicationName(c.withSessionOptions(buildKeywordDSN(s.Host, s.Port, s.User, s.Pass, s.DB, c.dbTLS(), c.dbConnectTimeoutSeconds())))
}

// DatabaseURL returns the primary connection as a postgres URL with the given
// scheme (e.g. "pgx5" for golang-migrate). TLS settings and credential
// escaping match DSN.
func (c *Config) DatabaseURL(scheme string) string {
	t := c.dbTLS()
	q := url.Values{}
	u := &url.URL{Scheme: scheme, Path: "/" + c.DB.DB}
	if IsUnixSocketPath(c.DB.Host) {
		// postgres://...@/var/run/postgresql:5432/... の形式は UDS として
		// 解釈されず TCP localhost にフォールバックするため、ホスト部を空にして
		// host クエリにソケットディレクトリを渡す。
		q.Set("host", c.DB.Host)
		q.Set("port", strconv.Itoa(c.DB.Port))
		t = DBTLS{SSLMode: "disable"}
	} else {
		u.Host = net.JoinHostPort(c.DB.Host, strconv.Itoa(c.DB.Port))
	}
	u.User = url.UserPassword(c.DB.User, c.DB.Pass)
	q.Set("sslmode", t.SSLMode)
	// pgx (golang-migrate、バックアップ) と libpq (pg_dump / pg_restore) の
	// どちらも URL の connect_timeout を秒として読む。
	q.Set("connect_timeout", strconv.Itoa(c.dbConnectTimeoutSeconds()))
	if t.SSLRootCert != "" {
		q.Set("sslrootcert", t.SSLRootCert)
	}
	if c.DBApplicationName != "" {
		q.Set("application_name", c.DBApplicationName)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// DBTLSErrorHint returns an operator-facing hint when err is a TLS
// certificate verification failure, or "" otherwise. The wording follows
// how c.DB.Extra configures TLS, so the hint names the keys the operator
// actually wrote.
func (c *Config) DBTLSErrorHint(err error) string {
	if !isCertVerificationError(err) {
		return ""
	}
	return dbTLSHint(c.dbTLS())
}

func isCertVerificationError(err error) bool {
	if err == nil {
		return false
	}
	var (
		verr *tls.CertificateVerificationError
		uerr x509.UnknownAuthorityError
		herr x509.HostnameError
		cerr x509.CertificateInvalidError
	)
	return errors.As(err, &verr) || errors.As(err, &uerr) || errors.As(err, &herr) || errors.As(err, &cerr)
}

// dbTLSHint renders the remediation hint for a verification failure under t.
//
// 「ssl: true が検証するようになった」は ssl: true で繋いでいた構成にだけ
// 当てはまる。sslmode を明示した構成や CA ファイルを指定した構成に出すと、
// 書いていないキーへ誘導して原因から遠ざける。
func dbTLSHint(t DBTLS) string {
	const skip = "to explicitly skip verification (exposes the connection to interception), "
	switch {
	case t.SSLRootCert != "":
		return fmt.Sprintf("the PostgreSQL server certificate could not be verified against db.extra.sslrootcert (%s). "+
			"Check that the file holds the CA that signed the server certificate and that db.host matches a name in the certificate. See docs/configuration.md", t.SSLRootCert)
	case t.explicitMode:
		return fmt.Sprintf("the PostgreSQL server certificate could not be verified (db.extra.sslmode: %s checks it against the system CAs). "+
			"For a self-signed or private CA, set db.extra.sslrootcert to the CA file path; %suse db.extra.sslmode: require. See docs/configuration.md", t.SSLMode, skip)
	default:
		return "the PostgreSQL server certificate could not be verified. db.extra.ssl: true now verifies the certificate and hostname " +
			"against the system CAs (earlier mk-go versions did not). For a self-signed or private CA, set db.extra.sslrootcert to the CA file path; " +
			skip + "set db.extra.ssl: { rejectUnauthorized: false } (or 'no-verify'). See docs/configuration.md"
	}
}

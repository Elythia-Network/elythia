package signin

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/bgwork"
	"github.com/elythia-network/elythia/internal/core/captcha"
	coreemail "github.com/elythia-network/elythia/internal/core/email"
	"github.com/elythia-network/elythia/internal/core/twofactor"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/l10n"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/misc/password"
	miscsmtp "github.com/elythia-network/elythia/internal/misc/smtp"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/server/middleware"
	"github.com/labstack/echo/v5"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/datatypes"
	"gorm.io/gorm"
)

type pendingPasswordMigration struct {
	stored string
	plain  string
}

const pendingPasswordMigrationKey = "signin.pendingPasswordMigration"

func setPendingPasswordMigration(c *echo.Context, scheme password.Scheme, verified bool, stored, plain string) {
	if verified && scheme == password.SchemeArgon2id {
		c.Set(pendingPasswordMigrationKey, pendingPasswordMigration{stored: stored, plain: plain})
	}
}

// IPRecorder records the IP an authenticated request came from.
// Implemented by core/iplog.Service.
//
// **記録するかどうかの判断は実装側に任せる (#3103)。** 以前は起動時に
// `meta.enableIpLogging` を読んで bool で渡していたが、その形だと管理画面で
// 有効にしても再起動するまで記録が始まらなかった (#3107)。
type IPRecorder interface {
	Record(userID, ip string)
}

// MainStreamPublisher emits real-time events to a single user's `main`
// WebSocket channel. Used here to publish the `signin` event so other
// sessions / devices of the same user learn about the new login.
// 循環依存を避けるためinterfaceで受け取る(実装はinternal/stream)。
type MainStreamPublisher interface {
	PublishMainEvent(userID, eventType string, body any)
}

// Handler handles signin-related API endpoints.
type Handler struct {
	// background は応答の後の処理 (サインインの記録・通知・メール) を起動する箱 (#3661)。世代の停止で
	// 待つ。nil なら素の goroutine で起動する (テスト)。
	background          *bgwork.Group
	userRepo            repository.UserRepository
	webauthnSvc         *twofactor.WebAuthnService
	securityKeyRepo     repository.UserSecurityKeyRepository
	captchaSvc          *captcha.Service
	ipRecorder          IPRecorder
	signinRepo          repository.SigninRepository
	idGen               id.Generator
	mainStreamPublisher MainStreamPublisher
	totpReplayGuard     twofactor.ReplayGuard
	loginNotifier       LoginNotifier
	// emailSender は new-login 通知メールの送信 callback (#2454)。未配線なら送らない。
	emailSender func(to string, msg miscsmtp.Message)
	// serverURL はメール footer の link 先。emailSender とセットで設定。
	serverURL string
	// testMode は captcha をバイパスする (本家 `process.env.NODE_ENV !== 'test'`
	// 相当)。**signup 側にだけあって signin 側に無かった (#3037 レビュー
	// 2 周目)** — upstream `SigninApiService.ts:184` は signin も囲っている。
	// captcha を有効にした e2e 構成を作ると signup だけ通って signin が落ちる。
	testMode bool
	// metaRepo はメール l10n の instance fallback 用。未配線なら英語 fallback。
	metaRepo repository.MetaRepository
	// passwordHasher はログインのときの焼き直しと、Argon2からの移行に使う(#3780)。
	// 零値は既定のcost。
	passwordHasher password.Hasher
}

// LoginNotifier records a 'login' notification on signin success (#1559)。
// 循環依存を避けるため interface で受け取る (実装は core/notification.Hook)。
type LoginNotifier interface {
	OnLogin(userID string)
}

// SetLoginNotifier attaches a LoginNotifier so successful signins create a
// 'login' notification (upstream SigninService)。
func (h *Handler) SetLoginNotifier(n LoginNotifier) {
	h.loginNotifier = n
}

// SetEmailSender wires the callback used to send the new-login notification
// email (#2454)。未配線なら送らないので、SMTP を使わない構成はそのまま動く。
func (h *Handler) SetEmailSender(serverURL string, send func(to string, msg miscsmtp.Message)) {
	h.serverURL = serverURL
	h.emailSender = send
}

// SetIPRecorder attaches the IP recorder. 未設定なら記録しない。
func (h *Handler) SetIPRecorder(rec IPRecorder) {
	h.ipRecorder = rec
}

// NewHandler creates a new signin Handler.
//
// background is the group the work after a response (the signin record, the
// notification and the mail) runs in, so stopping the server generation
// waits for it (#3661). metaRepo is the meta lookup for the new-login mail's
// locale fallback. totpReplayGuard is the per-user replay guard that refuses
// a TOTP code already consumed within its acceptance window (RFC 6238 §5.2).
func NewHandler(userRepo repository.UserRepository, background *bgwork.Group, metaRepo repository.MetaRepository, totpReplayGuard twofactor.ReplayGuard) *Handler {
	return &Handler{userRepo: userRepo, background: background, metaRepo: metaRepo, totpReplayGuard: totpReplayGuard}
}

// SetSigninRepo attaches a SigninRepository for recording login history.
func (h *Handler) SetSigninRepo(repo repository.SigninRepository, idGen id.Generator) {
	h.signinRepo = repo
	h.idGen = idGen
}

// SetCaptcha attaches a CaptchaService. When set, signin-flow verifies
// the captcha token on the password step (same as original Misskey).
func (h *Handler) SetCaptcha(svc *captcha.Service) {
	h.captchaSvc = svc
}

// SetTestMode enables the captcha bypass (本家 `process.env.NODE_ENV !== 'test'`
// 相当) and the TOTP bypass of twofactor.ValidateWithReplay. signup 側の同名
// setter と対にして配線する。
func (h *Handler) SetTestMode(v bool) {
	h.testMode = v
}

// SetPasswordHasher sets the Hasher that rehashes and migrates passwords at
// signin. Unset, the default cost is used.
func (h *Handler) SetPasswordHasher(hasher password.Hasher) { h.passwordHasher = hasher }

// SetWebAuthn attaches optional WebAuthn dependencies to enable 2FA login
// via security keys. Without it the handler still supports TOTP and backup
// codes (and falls back to single-factor when 2FA is disabled).
func (h *Handler) SetWebAuthn(svc *twofactor.WebAuthnService, repo repository.UserSecurityKeyRepository) {
	h.webauthnSvc = svc
	h.securityKeyRepo = repo
}

// SetMainStreamPublisher attaches a publisher used to emit the `signin`
// event after a successful login. Optional — nil disables emit.
func (h *Handler) SetMainStreamPublisher(p MainStreamPublisher) {
	h.mainStreamPublisher = p
}

// Signin handles POST /api/signin.
// Misskey フロントエンドのログインフロー:
// 1. username のみ → { finished: false, next: "password" }
// 2. username + password → { finished: true, id: "...", i: "token" }
//
// Note: `/api/signin` (legacy) と `/api/signin-flow` で step 1 の `next` 値が
// 異なる。legacy はユーザの 2FA 設定に関わらず `'password'` 固定で返すのに対し、
// `/signin-flow` は 2FA 無効ユーザに対して `'captcha'` を返す (TS upstream 互換)。
// TS upstream 互換は `/signin-flow` のみ提供する。
func (h *Handler) Signin(c *echo.Context) error {
	var req struct {
		Username string  `json:"username"`
		Password *string `json:"password"`
		// captcha のトークン。**`signin-flow` と同じ field 名で受ける。**
		// この endpoint は upstream に無い互換 shim だが、パスワードを検証する
		// 以上 captcha も同じように見る必要がある。
		HcaptchaResponse    string `json:"hcaptcha-response"`
		RecaptchaResponse   string `json:"g-recaptcha-response"`
		TurnstileResponse   string `json:"turnstile-response"`
		McaptchaResponse    string `json:"m-captcha-response"`
		TestcaptchaResponse string `json:"testcaptcha-response"`
	}
	if err := decodeSigninBody(c, &req); err != nil || req.Username == "" {
		return c.JSON(http.StatusBadRequest, errBody("6cc579cc-885d-43d8-95c2-b8c7fc963280"))
	}

	// ユーザー検索
	user, err := h.userRepo.FindByUsernameLower(req.Username, nil)
	if err != nil && !repository.IsNotFound(err) {
		// **DB 障害を not-found に丸めない** (#2792)。
		return c.JSON(http.StatusInternalServerError, apierr.InternalError())
	}
	if err != nil {
		return c.JSON(http.StatusNotFound, errBody("6cc579cc-885d-43d8-95c2-b8c7fc963280"))
	}
	// **プラグインが管理するアカウントには、どの経路からもログインさせない
	// (#3468)。** 居ない利用者と同じ応答にする。パスワードを持たないので
	// 下の検証でも落ちるが、パスワードやパスキーが何かの経路で入っても
	// ログインできないことを、ここで保証する。
	// 退会したアカウントも、資格情報を消すジョブが終わる前から同じ応答にする。
	if user.IsPluginManaged() || user.IsDeleted {
		return c.JSON(http.StatusNotFound, errBody("6cc579cc-885d-43d8-95c2-b8c7fc963280"))
	}

	if user.IsSuspended {
		return c.JSON(http.StatusForbidden, errBody("e03a5f46-d309-4865-9b69-56282d94e1eb"))
	}

	// Step 1: パスワードなしの場合、次のステップを返す
	if req.Password == nil {
		return c.JSON(http.StatusOK, map[string]any{
			"finished": false,
			"next":     "password",
		})
	}

	// Step 2: パスワード検証
	profile, err := h.userRepo.FindProfileByUserID(user.ID)
	if err != nil && !repository.IsNotFound(err) {
		// **DB 障害を not-found に丸めない** (#2792)。
		return c.JSON(http.StatusInternalServerError, apierr.InternalError())
	}
	if err != nil || profile.Password == nil {
		return c.JSON(http.StatusForbidden, errBody("932c904e-9460-45b7-9ce6-7ed33be7eb2c"))
	}

	// **captcha を検証する。** この endpoint は `signin-flow` に統合される前の
	// 互換 shim (`docs/divergence.md`) だが、**captcha だけ見ていなかった**。
	// 運営者が captcha を有効にしてもこちらは素通りするので、2FA 無効の利用者に
	// 対するクレデンシャルスタッフィング対策が効かなかった。upstream には
	// この endpoint 自体が無く、`signin-flow` 相当は 5 provider すべてを検証する。
	//
	// **2FA 有効なら見ない。** あちらは challenge を返すだけで token を発行せず、
	// `signin-flow` も同じ条件で分けている。
	if !h.testMode && !profile.TwoFactorEnabled && h.captchaSvc != nil {
		tokens := captcha.CaptchaTokens{
			Hcaptcha:    req.HcaptchaResponse,
			Recaptcha:   req.RecaptchaResponse,
			Turnstile:   req.TurnstileResponse,
			Mcaptcha:    req.McaptchaResponse,
			Testcaptcha: req.TestcaptchaResponse,
		}
		if err := h.captchaSvc.Verify(c.Request().Context(), tokens); err != nil {
			return apierr.FastifyReply(c, http.StatusBadRequest, "CAPTCHA_FAILED")
		}
	}

	storedPassword := *profile.Password
	scheme, passwordOK, handled := h.verifyPassword(c, user.ID, storedPassword, *req.Password)
	if handled {
		return nil
	}
	setPendingPasswordMigration(c, scheme, passwordOK, storedPassword, *req.Password)
	if !passwordOK {
		return h.fail(c, user, http.StatusForbidden, "932c904e-9460-45b7-9ce6-7ed33be7eb2c")
	}
	if scheme == password.SchemeBcrypt {
		h.maybeRehashPassword(user.ID, storedPassword, *req.Password)
	}

	// #2106 H2 (CRITICAL): 2FA 有効ユーザーには password のみで token を発行しない。
	// レガシー /api/signin は 2 要素を完遂できない (req に token/credential が無い)
	// ため challenge を返して /signin-flow へ誘導する。これを欠くと 2FA が完全に
	// バイパスされ password 漏洩だけでアカウントが乗っ取られる (SigninFlow は正しく
	// 2FA を扱う、本 endpoint のみが穴だった)。
	if profile.TwoFactorEnabled {
		next := "totp"
		if h.webauthnSvc != nil && h.securityKeyRepo != nil {
			ks, kerr := h.securityKeyRepo.ListByUser(user.ID)
			if kerr != nil {
				// **DBの障害を「鍵が無い」に丸めない** (#4577)。
				slog.Error("signin: cannot list the security keys", "userId", user.ID, "err", kerr)
				return apierr.JSONInternalError(c)
			}
			if len(ks) > 0 {
				next = "passkey"
			}
		}
		return c.JSON(http.StatusOK, map[string]any{
			"finished": false,
			"next":     next,
		})
	}

	// 認証成功 (2FA 無し)
	return h.ok(c, user)
}

// SigninFlow handles POST /api/signin-flow.
// TS本家のmulti-step ログインフロー (Misskey 2026.x):
//
//	Step 1: { username }                          → 2FA 有: { next: "password" }、無: { next: "captcha" }
//	Step 2: { username, password }                → 2FA 無し: { finished, id, i }
//	                                              → 鍵あり: { next: "passkey", authRequest }
//	                                              → 鍵なし: { next: "totp" }
//	Step 3 (TOTP):  { username, password, token } → { finished, id, i }
//	Step 3 (BU):    { username, password, token } → backup code 検証
//	Step 3 (Key):   { username, password, credential } → WebAuthn assertion 検証
//
// Misskey TS upstream の SigninApiService と完全互換。フロントの MkSignin.vue は
// `next` 値で switch するので、`'captcha' | 'password' | 'totp' | 'passkey'`
// 以外は受け付けない (#705)。
func (h *Handler) SigninFlow(c *echo.Context) error {
	body, err := readSigninObject(c)
	if err != nil {
		return err
	}
	// 本家は `typeof username !== 'string'` と、null でも文字列でもない
	// token を `reply.code(400); return;` (本文の無い 400) で返す。どちらも
	// ユーザーを引く前 (`SigninApiService.ts`)。以前の mk-go は body を読めない
	// ものとして 6cc579cc の 400 にまとめていた (#3330)。
	username, ok := jsonString(body["username"])
	if !ok {
		return c.NoContent(http.StatusBadRequest)
	}
	var req struct {
		Password   *string
		Token      *string
		Credential json.RawMessage
		// CAPTCHA tokens — フロントエンドは有効な provider の token だけ送る。
		HcaptchaResponse    string
		RecaptchaResponse   string
		TurnstileResponse   string
		McaptchaResponse    string
		TestcaptchaResponse string
	}
	if raw := body["token"]; !jsonNullish(raw) {
		token, ok := jsonString(raw)
		if !ok {
			return c.NoContent(http.StatusBadRequest)
		}
		req.Token = &token
	}
	req.Credential = body["credential"]
	req.HcaptchaResponse = captchaToken(body["hcaptcha-response"])
	req.RecaptchaResponse = captchaToken(body["g-recaptcha-response"])
	req.TurnstileResponse = captchaToken(body["turnstile-response"])
	req.McaptchaResponse = captchaToken(body["m-captcha-response"])
	req.TestcaptchaResponse = captchaToken(body["testcaptcha-response"])

	// 空文字列も文字列なので、本家はそのまま引いて見つからず 404 になる。
	if username == "" {
		return c.JSON(http.StatusNotFound, errBody("6cc579cc-885d-43d8-95c2-b8c7fc963280"))
	}

	// ユーザー検索 (小文字で検索)
	user, err := h.userRepo.FindByUsernameLower(username, nil)
	if err != nil && !repository.IsNotFound(err) {
		// **DB 障害を not-found に丸めない** (#2792)。
		return c.JSON(http.StatusInternalServerError, apierr.InternalError())
	}
	if err != nil {
		return c.JSON(http.StatusNotFound, errBody("6cc579cc-885d-43d8-95c2-b8c7fc963280"))
	}
	// **プラグインが管理するアカウントには、どの経路からもログインさせない
	// (#3468)。** 居ない利用者と同じ応答にする。パスワードを持たないので
	// 下の検証でも落ちるが、パスワードやパスキーが何かの経路で入っても
	// ログインできないことを、ここで保証する。
	// 退会したアカウントも、資格情報を消すジョブが終わる前から同じ応答にする。
	if user.IsPluginManaged() || user.IsDeleted {
		return c.JSON(http.StatusNotFound, errBody("6cc579cc-885d-43d8-95c2-b8c7fc963280"))
	}

	if user.IsSuspended {
		return c.JSON(http.StatusForbidden, errBody("e03a5f46-d309-4865-9b69-56282d94e1eb"))
	}

	// Step 1: パスワード未提供 → 次のステップを指示
	// TS upstream: 2FA 有効 → "password"、2FA 無効 → "captcha" (captcha 設定の有無に
	// 関わらず常に 'captcha' を返す。フロントが captcha widget の表示要否を
	// instance meta で判定する)。
	// 本家は `password == null` で見るので、null も未提供と同じ。文字列で
	// なければ本文の無い 400 (ユーザーを引いた後なので 404 / 凍結が先)。
	if raw := body["password"]; !jsonNullish(raw) {
		password, ok := jsonString(raw)
		if !ok {
			return c.NoContent(http.StatusBadRequest)
		}
		req.Password = &password
	}
	if req.Password == nil {
		next := "password"
		if p, perr := h.userRepo.FindProfileByUserID(user.ID); perr == nil && p != nil {
			if !p.TwoFactorEnabled {
				next = "captcha"
			}
		}
		return c.JSON(http.StatusOK, map[string]any{
			"finished": false,
			"next":     next,
		})
	}

	// Step 2: パスワード検証
	profile, err := h.userRepo.FindProfileByUserID(user.ID)
	if err != nil && !repository.IsNotFound(err) {
		// **DB 障害を not-found に丸めない** (#2792)。
		return c.JSON(http.StatusInternalServerError, apierr.InternalError())
	}
	if err != nil || profile.Password == nil {
		return c.JSON(http.StatusForbidden, errBody("932c904e-9460-45b7-9ce6-7ed33be7eb2c"))
	}

	storedPassword := *profile.Password

	// **passkey で認証できる利用者は、枠が取れなくても 503 にしない** (#2853)。
	// `OutcomeUnavailable` は「password が正しいか分からない」であって
	// 「間違っている」ではない。下の credential 分岐は
	// `!passwordOK && !profile.UsePasswordLessLogin` で素通しにするので、
	// passwordless 利用者はそこで認証できる。503 を返すと **passkey を持っている
	// のにパスワード検証の輻輳でログインできない**。
	//
	// **検証自体は飛ばさない。** `migratePendingPassword` は `h.ok` 内でしか
	// 走らず、step 2 は challenge を返すだけなので、**passkey でログインする
	// 利用者にとっては** step 3 (`{username, password, credential}`) が唯一の
	// 移行機会になる (TOTP で入る利用者は step 3 の token 経路で移行する)。
	// 飛ばすと passkey 利用者が永久に argon2id のまま毎回 1 枠消費し続ける。fork frontend は
	// passkey 完了時も実際の password を送る (`MkSignin.vue` の `onPasskeyDone`、
	// 入力欄は `required`)。
	// **token が来ていたら許容しない。** token 分岐は credential 分岐より前にあり、
	// 先頭で `!passwordOK` を弾くので「password 不一致が素通しになる経路」では
	// ない。許容すると、正しい password でも 403 (「パスワードが違います」) を
	// 返し、身に覚えのない失敗ログイン履歴まで残す。
	tolerateUnavailable := profile.UsePasswordLessLogin && profile.TwoFactorEnabled &&
		jsonTruthy(req.Credential) && (req.Token == nil || *req.Token == "")

	scheme, passwordOK, handled := h.verifyPasswordTolerant(c, user.ID, storedPassword, *req.Password, tolerateUnavailable)
	if handled {
		return nil
	}
	setPendingPasswordMigration(c, scheme, passwordOK, storedPassword, *req.Password)
	if passwordOK && scheme == password.SchemeBcrypt {
		h.maybeRehashPassword(user.ID, storedPassword, *req.Password)
	}

	// CAPTCHA 検証 (password step 完了後、2FA 無しの場合のみ)。
	// 本家 Misskey と同じく 2FA 有効なユーザーはキーデバイスが人間性を担保する
	// ため CAPTCHA をスキップする。
	if !h.testMode && !profile.TwoFactorEnabled && h.captchaSvc != nil {
		tokens := captcha.CaptchaTokens{
			Hcaptcha:    req.HcaptchaResponse,
			Recaptcha:   req.RecaptchaResponse,
			Turnstile:   req.TurnstileResponse,
			Mcaptcha:    req.McaptchaResponse,
			Testcaptcha: req.TestcaptchaResponse,
		}
		if err := h.captchaSvc.Verify(c.Request().Context(), tokens); err != nil {
			// upstream は captcha 失敗時に Fastify-style reply error を返す
			// (SigninApiService.ts:186-213 の 5 provider どれも `throw new
			// FastifyReplyError(400, err)`)。mk-go も同 shape に揃える (#810)。
			return apierr.FastifyReply(c, http.StatusBadRequest, "CAPTCHA_FAILED")
		}
	}

	if !profile.TwoFactorEnabled {
		if !passwordOK {
			return h.fail(c, user, http.StatusForbidden, "932c904e-9460-45b7-9ce6-7ed33be7eb2c")
		}
		return h.ok(c, user)
	}

	// 2FA 経路: TwoFactorEnabled が立っていたら 2 要素を要求する。
	// security key を持っていれば WebAuthn step を最初に提示する (assertion challenge)。
	hasKeys := false
	var keys []*model.UserSecurityKey
	if h.webauthnSvc != nil && h.securityKeyRepo != nil {
		ks, err := h.securityKeyRepo.ListByUser(user.ID)
		if err != nil {
			// **DBの障害を「鍵が無い」に丸めない** (#4577)。丸めると、パスキーの利用者が
			// 正しい鍵で認証しても403になり、身に覚えのないログイン失敗の記録まで残る。
			// 認証の失敗ではないので、h.failは通さない。
			slog.Error("signin-flow: cannot list the security keys", "userId", user.ID, "err", err)
			return apierr.JSONInternalError(c)
		}
		if len(ks) > 0 {
			hasKeys = true
			keys = ks
		}
	}

	// Step 3 (TOTP / Backup): token フィールドで 2FA を検証する。
	if req.Token != nil && *req.Token != "" {
		if !passwordOK {
			return h.fail(c, user, http.StatusForbidden, "932c904e-9460-45b7-9ce6-7ed33be7eb2c")
		}
		// まず TOTP を試す。失敗したらバックアップコードにフォールバック。
		// ValidateWithReplay は RFC 6238 §5.2 に従い同コードの 2 回目以降
		// (acceptance window 内) を拒否する。**upstream も 2026.6.0 で同等の
		// 機構を持つ** (`UserAuthService.validateOtp`)。mk-go が先行実装したもの。
		if profile.TwoFactorSecret != nil && twofactor.ValidateWithReplay(c.Request().Context(), h.totpReplayGuard, user.ID, *req.Token, *profile.TwoFactorSecret, h.testMode) {
			return h.ok(c, user)
		}
		if _, berr := twofactor.ConsumeBackupCode([]string(profile.TwoFactorBackupSecret), *req.Token); berr == nil {
			ctx := c.Request().Context()
			// **DB へ書く前に予約する** (#2862)。ここは i/* と同じ guard・同じ
			// keyspace (twofactor.BackupCodeGuardKey) を使う。分けると、
			// 「同じコードで同時にログイン」も「ログインしながら 2FA を解除」も
			// 素通りする。
			//
			// guard が無い構成では今までどおり素通しする (fail-open)。
			if !twofactor.ReserveOnce(ctx, h.totpReplayGuard, user.ID, twofactor.BackupCodeGuardKey(*req.Token)) {
				return h.fail(c, user, http.StatusForbidden, "cdf1235b-ac71-46d4-a3a6-84ccce48df6f")
			}
			// **読んだ配列を書き戻さない** (#2862)。別のコードを使う同時実行が
			// 互いの消費を打ち消し合い、使ったはずのコードが復活する
			// ([c1 c2 c3] から A が c1、B が c2 を消すと、後勝ちで片方が戻る)。
			if err := h.userRepo.RemoveBackupCode(user.ID, *req.Token); err != nil {
				// **消費できなかったら通さない。** 通すと、DB への書き込みが
				// 落ちているあいだ同じコードで何度でもセッションを取れる。
				// upstream も同じ挙動になる。UserAuthService が
				// `await ...update(...)` していて自分では catch しないので、
				// rejection が SigninApiService の catch に届いてこの 403 になる。
				//
				// **そのうえで予約は解放する。** 403 を返す以上、利用者は打ち直す。
				// 残すと DB が復帰したあとも TTL のあいだ同じコードを弾き続ける。
				// signin は未認証経路なので、締め出しの影響が i/* より大きい。
				slog.Warn("signin: failed to consume backup code", "userId", user.ID, "err", err)
				twofactor.ReleaseReservation(ctx, h.totpReplayGuard, user.ID, twofactor.BackupCodeGuardKey(*req.Token))
				return h.fail(c, user, http.StatusForbidden, "cdf1235b-ac71-46d4-a3a6-84ccce48df6f")
			}
			return h.ok(c, user)
		}
		return h.fail(c, user, http.StatusForbidden, "cdf1235b-ac71-46d4-a3a6-84ccce48df6f")
	}

	// Step 3 (Key): credential が来ていれば WebAuthn assertion を検証する。
	// 本家は `else if (body.credential)` で、JS の truthy で見る。`null` /
	// `false` / `0` / `""` は credential が無いものとして次の分岐 (challenge の
	// 発行) へ進む (#3330)。
	if jsonTruthy(req.Credential) {
		if !passwordOK && !profile.UsePasswordLessLogin {
			return h.fail(c, user, http.StatusForbidden, "932c904e-9460-45b7-9ce6-7ed33be7eb2c")
		}
		if !hasKeys || h.webauthnSvc == nil {
			return h.fail(c, user, http.StatusForbidden, "93b86c4b-72f9-40eb-9815-798928603d1e")
		}
		httpReq := twofactor.CredentialRequest(c.Request(), req.Credential)
		// UV (PIN / 生体認証) は FinishLogin が常に要求する (upstream と同じ)。
		// password が合っていないのにここへ来る usePasswordLessLogin の利用者は
		// 鍵が唯一の要素になるので、UV が無いと鍵を拾った相手がそれだけで
		// ログインできる。
		cred, werr := h.webauthnSvc.FinishLogin(c.Request().Context(), user, keys, httpReq)
		if werr != nil {
			// 失敗の root cause (challenge mismatch / origin / credential format
			// 等) は webauthn library 内部で発生する。frontend には汎用 403 を
			// 返すが backend log には何で落ちたかを残しておくと #707 系の
			// 「パスキーの検証に失敗しました」報告の調査に役立つ。
			slog.Warn("signin: webauthn FinishLogin failed", "userId", user.ID, "err", werr)
			return h.fail(c, user, http.StatusForbidden, "93b86c4b-72f9-40eb-9815-798928603d1e")
		}
		// counter 更新 (clone 検出用)
		if h.securityKeyRepo != nil {
			_ = h.securityKeyRepo.UpdateCounter(encodeCredID(cred.ID), int64(cred.Authenticator.SignCount))
		}
		return h.ok(c, user)
	}

	// 2FA が必要だが token / credential いずれも来ていない。
	// password が違う場合はここで弾く (challenge を発行しない)。ただし #2106 L20:
	// usePasswordLessLogin=true なら upstream 同様 password 不一致でも passkey challenge を
	// 発行する (credential 提供済み branch (line 305) と判定を揃える)。
	if !passwordOK && !profile.UsePasswordLessLogin {
		return h.fail(c, user, http.StatusForbidden, "932c904e-9460-45b7-9ce6-7ed33be7eb2c")
	}
	// security key 保有なら assertion challenge を発行する (`next: 'passkey'`)。
	// 本家 Misskey の SigninApiService と同じく `authRequest` フィールドに
	// PublicKeyCredentialRequestOptionsJSON を入れる。go-webauthn が返す
	// CredentialAssertion は `{publicKey: ...}` で 1 段ラップされているので
	// 内側の Response (= PublicKeyCredentialRequestOptions) だけを送る。
	if hasKeys && h.webauthnSvc != nil {
		assertion, werr := h.webauthnSvc.BeginLogin(c.Request().Context(), user, keys)
		if werr == nil {
			return c.JSON(http.StatusOK, map[string]any{
				"finished":    false,
				"next":        "passkey",
				"authRequest": assertion.Response,
			})
		}
	}
	// 鍵が無いか BeginLogin が失敗 → TOTP に fallback。
	return c.JSON(http.StatusOK, map[string]any{
		"finished": false,
		"next":     "totp",
	})
}

// ok returns the standard "logged in" response. 認証経路 (TOTP / WebAuthn /
// pwd-only) すべてで同じ shape を返したいのでヘルパに切り出している。
func (h *Handler) ok(c *echo.Context, user *model.User) error {
	h.migratePendingPassword(c, user.ID)
	h.RecordSuccessfulSignin(user.ID, c.RealIP(), c.Request().Header.Clone())
	token := ""
	if user.Token != nil {
		token = *user.Token
	}
	return c.JSON(http.StatusOK, map[string]any{
		"finished": true,
		"id":       user.ID,
		"i":        token,
	})
}

func (h *Handler) migratePendingPassword(c *echo.Context, userID string) {
	pending, ok := c.Get(pendingPasswordMigrationKey).(pendingPasswordMigration)
	if !ok {
		return
	}
	fresh, err := h.passwordHasher.Hash(pending.plain)
	if err != nil {
		if errors.Is(err, bcrypt.ErrPasswordTooLong) {
			// **恒久保留。** bcrypt は 72 byte で切るので、移行すると password が
			// 黙って弱くなる。この利用者はログインのたびにここへ来るので Warn だと
			// ログを埋める。直せる異常ではないので Info に落とす (#2850)。
			slog.Info("signin: Argon2 password migration permanently deferred",
				"userId", userID, "category", "password_too_long")
			return
		}
		slog.Warn("signin: Argon2 password migration skipped",
			"userId", userID, "category", "hash_error", "err", err)
		return
	}
	updated, err := h.userRepo.UpdatePasswordIfCurrent(userID, pending.stored, fresh)
	if err != nil {
		// **err を落とさない** (#2850)。無いと DB 障害と制約違反の切り分けが
		// できない。GORM の error に平文は乗らない。
		slog.Warn("signin: Argon2 password migration skipped",
			"userId", userID, "category", "persistence_error", "err", err)
		return
	}
	if !updated {
		// 競合して負けただけで異常ではない。
		slog.Info("signin: Argon2 password migration skipped",
			"userId", userID, "category", "concurrent_update")
	}
}

// RecordSuccessfulSignin fires the side-effects of a successful login:
// IP logging, signin history (success:true) + main-stream publish, and the
// 'login' notification. Shared by every signin path (password / 2FA / passkey)
// and by account creation (signup / signup-pending) so a freshly created
// account also gets a login-history entry + notification, matching upstream
// SigninService.signin (#1804)。全て非同期で発火し signin/signup のレイテンシに
// 乗せない。headers は呼び出し元が Clone 済みのものを渡す前提
// (Echo が request を再利用する前にコピーする)。
//
// upstream `server/api/SigninService.ts` に合わせて new-login 通知メールも送る
// (#2454)。`login` 通知はアプリ内にしか出ないので、乗っ取られた側がクライアントを
// 開かない限り気付けない。メールはその唯一の外向き経路にあたる。
func (h *Handler) RecordSuccessfulSignin(userID, ip string, headers http.Header) {
	if h.ipRecorder != nil {
		// 書き込みを goroutine へ逃がすのは recorder 側の仕事。
		h.ipRecorder.Record(userID, ip)
	}
	if h.signinRepo != nil && h.idGen != nil {
		h.background.Go(func(context.Context) { h.recordSignin(userID, ip, headers, true) })
	}
	if h.loginNotifier != nil {
		h.background.Go(func(context.Context) { h.loginNotifier.OnLogin(userID) })
	}
	if h.emailSender != nil {
		h.background.Go(func(context.Context) { h.sendNewLoginEmail(userID) })
	}
}

// sendNewLoginEmail notifies the user by email that their account was signed
// into. Mirrors upstream SigninService: only when the address is present *and*
// verified.
//
// 未確認アドレスへ送らないのは upstream と同じ。確認前のアドレスは他人のものを
// 登録できてしまうため、送ると「他人のログイン通知が自分に届く」経路になる。
func (h *Handler) sendNewLoginEmail(userID string) {
	profile, err := h.userRepo.FindProfileByUserID(userID)
	if err != nil {
		// 行が無いのは「メール未設定」と同じ扱いで黙って抜ける。それ以外は
		// signin 自体は成功しているので握り潰すが、通知が飛ばない = 検知手段が
		// 減るということなので原因を追えるようログには残す。
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			slog.Warn("signin: new-login email skipped; profile lookup failed", "userId", userID, "err", err)
		}
		return
	}
	if profile == nil || profile.Email == nil || *profile.Email == "" || !profile.EmailVerified {
		return
	}
	var metaLangs []string
	if h.metaRepo != nil {
		if meta, err := h.metaRepo.Fetch(); err == nil {
			metaLangs = l10n.LangsFromMeta(meta)
		}
	}
	lang := l10n.Resolve(profile.Lang, metaLangs)
	subject, body := l10n.NewLogin(lang)
	text, bodyHTML := coreemail.PlainText(body)
	html := coreemail.WrapHTML(coreemail.HTMLWrapInput{
		SiteURL: h.serverURL,
		Subject: subject,
		// 認証済 user 向けなので二段 footer (reset-password / email 変更と同じ)。
		EmailSettingsURL:   h.serverURL + "/settings/email",
		EmailSettingsLabel: l10n.EmailSettingsLabel(lang),
		BodyHTML:           bodyHTML,
	})
	h.emailSender(*profile.Email, miscsmtp.Message{
		Subject: subject,
		Text:    text,
		HTML:    html,
	})
}

// sanitizeHeaders removes sensitive headers in-place before persisting.
// 呼び出し元でClone済みのヘッダーを受け取る前提
func sanitizeHeaders(h http.Header) {
	h.Del("Authorization")
	h.Del("Cookie")
	h.Del("Set-Cookie")
}

// recordSignin persists a signin record asynchronously. success=false は
// 認証失敗履歴 (upstream SigninApiService.fail() の signins.insert) で、i/signin-history
// に表示される security 機能。失敗時は main へ publish しない (成功ログインのみ
// 他デバイスへ通知する upstream SigninService の挙動に揃える、#1776)。
func (h *Handler) recordSignin(userID, ip string, headers http.Header, success bool) {
	sanitizeHeaders(headers)
	hdrs, err := json.Marshal(headers)
	if err != nil {
		hdrs = []byte("{}")
	}
	now := time.Now()
	s := &model.Signin{
		ID:      h.idGen.Generate(now),
		UserID:  userID,
		IP:      ip,
		Headers: datatypes.JSON(hdrs),
		Success: success,
	}
	if err := h.signinRepo.Create(s); err != nil {
		slog.Warn("failed to record signin", "userId", userID, "success", success, "err", err)
		return
	}
	if !success {
		return
	}
	// TS本家 SigninService.ts:49 と同じく、signin成功後にmainへpublishする。
	// multi-device間で新規ログインを即時同期する用途。
	if h.mainStreamPublisher != nil {
		h.mainStreamPublisher.PublishMainEvent(userID, "signin", entity.PackSignin(s, h.idGen))
	}
}

// verifyPassword wraps password.Verify and answers the request itself when the
// verifier could not take a slot (#2849).
//
// **応答済みかどうかは error ではなく handled で返す。** `echo.Context.JSON` は
// 書き込みに**成功すると nil を返す**ので、その戻り値を「応答した印」に使うと
// `if err != nil` が一度も成立しない。初版がこれを踏み、503 を書いた後も処理が
// 続いて (a) body に JSON が 2 つ連結され、(b) `h.fail` が偽の失敗ログイン履歴を
// 残し、(c) SigninFlow では captcha の単回使用トークンまで消費していた。
//
// handled が真なら**呼び出し側は即座に nil を返すこと**。
func (h *Handler) verifyPassword(c *echo.Context, userID, stored, plain string) (scheme password.Scheme, ok, handled bool) {
	return h.verifyPasswordTolerant(c, userID, stored, plain, false)
}

// verifyPasswordTolerant is verifyPassword with an opt-out from the 503.
//
// **`tolerateUnavailable` は「password が通らなくても他の要素で認証できる」
// 呼び出し側だけが渡す** (#2853)。枠が取れなかったときに 503 で終わらせず、
// `ok = false` で呼び出し側へ返す。passkey を持っている利用者が、使わない
// パスワード検証の輻輳でログインできなくなるのを防ぐ。
//
// **渡してよいのは、その先で password 不一致が素通しになる経路だけ。** そうで
// ないと「枠が取れなかった」が「パスワードが違う」に化ける。
func (h *Handler) verifyPasswordTolerant(c *echo.Context, userID, stored, plain string, tolerateUnavailable bool) (scheme password.Scheme, ok, handled bool) {
	scheme, outcome := password.Verify(c.Request().Context(), stored, plain)
	switch outcome {
	case password.OutcomeUnavailable:
		// **403 に潰さない。** 枠を取れなかっただけで password は正しいかも
		// しれず、「間違っています」と伝えると利用者が不要な reset に進む。
		//
		// **失敗ログイン履歴 (h.fail) も残さない。** password を一度も検証して
		// いないので、残すと身に覚えのない失敗が signin-history に並ぶ。
		if tolerateUnavailable {
			// 呼び出し側が他の要素で認証できるので、503 にせず進める。
			slog.Warn("signin: password verification unavailable, falling through to the second factor",
				"path", c.Path(), "userId", userID, "scheme", scheme.String())
			return scheme, false, false
		}
		slog.Warn("signin: password verification unavailable",
			"path", c.Path(), "userId", userID, "scheme", scheme.String())
		writeVerifierUnavailable(c)
		return scheme, false, true
	case password.OutcomeUnsupported:
		// **profile だけ出す。** salt / digest は診断に不要 (ProfileForLog)。
		// これが出続けるなら移行元が想定と違う argon2 実装を使っている。
		// **userId を出す** — 「全員ログインできない」ときに、どのアカウントが
		// 壊れているかを追えないと切り分けが進まない。
		slog.Warn("signin: unsupported password hash",
			"path", c.Path(), "userId", userID, "profile", password.ProfileForLog(stored))
	}
	return scheme, outcome.OK(), false
}

// writeVerifierUnavailable writes the shared 503 body plus Retry-After.
//
// **Retry-After は rate limit の窓から逆算する。** rate limit は handler より前の
// middleware が数えるので 503 でも 1 消費される (返金の口が無い)。素直に従った
// クライアントが枠を使い切ると 1 時間ログインできなくなる — #2849 が問題にした
// 被害そのもの。signin は 1h/10 なので、窓を割った 3600/10 = 360 秒なら
// 従っている限り枠を使い切らない。
func writeVerifierUnavailable(c *echo.Context) {
	c.Response().Header().Set("Retry-After", verifierRetryAfterSeconds)
	_ = c.JSON(http.StatusServiceUnavailable, apierr.PasswordVerificationUnavailable())
}

// verifierRetryAfterSeconds は 503 の Retry-After。上のコメントの理由で
// rate limit の窓 (1h) を上限回数 (10) で割った値にしてある。
const verifierRetryAfterSeconds = "360"

// fail records a failed signin (success:false) for the already-resolved user
// and returns the error response. upstream SigninApiService.fail() は password
// 不一致 / 2FA 失敗 / passkey passwordless 無効 等の認証失敗で signins に
// success:false を insert してから error を返す (#1776)。user/signinRepo 未配線時は
// 記録を skip して error だけ返す (= 旧挙動の superset、test fixture を壊さない)。
func (h *Handler) fail(c *echo.Context, user *model.User, status int, errID string) error {
	if user != nil && h.signinRepo != nil && h.idGen != nil {
		hdrs := c.Request().Header.Clone()
		uid, ip := user.ID, c.RealIP()
		h.background.Go(func(context.Context) { h.recordSignin(uid, ip, hdrs, false) })
	}
	return c.JSON(status, errBody(errID))
}

func errBody(id string) map[string]any {
	return map[string]any{
		"error": map[string]any{"id": id},
	}
}

// signinDecodeOptions are encoding/json's v1 semantics except that object
// keys bind to struct fields only on an exact (case-sensitive) match.
var signinDecodeOptions = jsonv2.JoinOptions(json.DefaultOptionsV1(), jsonv2.MatchCaseInsensitiveNames(false))

// decodeSigninBody decodes a signin body into dst, matching object keys
// exactly like upstream reads `body['username']` off the parsed JS object.
// Only an application/json body is read; any other body leaves dst as is,
// since upstream never gets a usable object from it (Fastify answers
// form-urlencoded with 415, text/plain becomes a string and multipart leaves
// the body undefined).
//
// 本番では server の JSONSerializer も完全一致で読むが (#3330)、c.Bind は
// 配線に依存する (echo の既定の serializer は大文字小文字を無視するので、
// `{"CREDENTIAL": ...}` が credential に入る)。signin は資格情報を受ける経路
// なので、handler 自身で本家と同じ読み方に固定する。
func decodeSigninBody(c *echo.Context, dst any) error {
	req := c.Request()
	if req.Body == nil || !middleware.IsJSONContentType(req.Header.Get(echo.HeaderContentType)) {
		return nil
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	return jsonv2.Unmarshal(body, dst, signinDecodeOptions)
}

// readSigninObject returns the members of a signin body the way upstream
// reads `body['username']` etc. off Fastify's request.body. A body that is
// not a JSON object (an array, a string, a number, a boolean, null, a
// text/plain body or no body) has no members. It returns an error only for
// a JSON body that is not valid JSON, which JSONBodyParse answers before the
// handler in production.
//
// 本家はこの 2 つ (`signin-flow` / `signin-with-passkey`) の body の型を
// 検査しない (endpoint-base の外なので ajv も通らない)。キーは JS の object
// と同じく完全一致で、重複したキーは後の値が勝つ。
// 本家で null や body 無しは `body['credential']` が TypeError で 500 になる。
// mk-go はそれを再現せず、member が無いものとして扱う (docs/divergence.md)。
func readSigninObject(c *echo.Context) (map[string]json.RawMessage, error) {
	req := c.Request()
	if req.Body == nil || !middleware.IsJSONContentType(req.Header.Get(echo.HeaderContentType)) {
		return nil, nil
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		// BodyLimit の 413 は潰さずに返す。echo の v4 の HTTPErrorHandler は、包んだ
		// 内側の HTTPError の status を採っていたが、v5 は外側の 400 を採る (#4239)。
		if he := apierr.HTTPStatusError(err); he != nil {
			return nil, he
		}
		return nil, echo.NewHTTPError(http.StatusBadRequest, http.StatusText(http.StatusBadRequest)).Wrap(err)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, nil
	}
	if !json.Valid(body) {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "invalid JSON body")
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(body, &obj) != nil {
		return nil, nil
	}
	return obj, nil
}

// jsonNullish reports whether a raw JSON member is absent or null, which is
// what upstream's `x == null` matches.
func jsonNullish(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) == 0 || string(raw) == "null"
}

// jsonString returns a raw JSON member as a string when it is a JSON string,
// which is what upstream's `typeof x === 'string'` matches.
func jsonString(raw json.RawMessage) (string, bool) {
	var s string
	if jsonNullish(raw) || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// captchaToken returns a captcha response member the way upstream hands
// `body['hcaptcha-response']` etc. to CaptchaService: a string as is, an
// absent or null member as "" (upstream's `response == null` check rejects
// both as captcha-required), and any other value as its JSON text.
//
// 本家は文字列でない値もそのまま provider へ送るので検証に落ちる。JSON の
// 文字列表現は provider が発行する token とも testcaptcha の
// `testcaptcha-passed` とも一致しないので、同じく落ちる。以前は型の違反を
// body を読めないものとして 6cc579cc の 400 にしていた (#3330)。
func captchaToken(raw json.RawMessage) string {
	if jsonNullish(raw) {
		return ""
	}
	if s, ok := jsonString(raw); ok {
		return s
	}
	return string(bytes.TrimSpace(raw))
}

// jsonTruthy reports whether a raw JSON value is truthy in the JavaScript
// sense. An absent value, null, false, 0 and "" are falsy; everything else,
// including empty arrays and objects, is truthy.
func jsonTruthy(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return false
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		// 数値のレンジ外 (`1e999`) などは JS では Infinity で truthy。
		return true
	}
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case float64:
		return t != 0
	case string:
		return t != ""
	default:
		return true
	}
}

// encodeCredID returns the storage key (base64url) for a webauthn credential
// id. Centralizing the encoding here avoids drift between handler_2fa.go's
// CredentialToModel and signin's counter update path.
func encodeCredID(raw []byte) string {
	return base64.RawURLEncoding.EncodeToString(raw)
}

// maybeRehashPassword upgrades a stored hash that was produced with a weaker
// work factor than the one configured now.
//
// **ログインは平文を握っている唯一の機会。** bcryptCost を上げても、既存の
// 利用者のハッシュはパスワードを変更するまで古い強度のまま残る。ここで焼き直さ
// ないと、設定を上げても新規登録の分にしか効かない。
//
// 呼ぶのは**パスワードの照合が通った後だけ**。失敗しても認証自体は成立して
// いるので握りつぶす (次のログインでまた試す)。
func (h *Handler) maybeRehashPassword(userID, storedHash, plain string) {
	if !h.passwordHasher.NeedsRehash(storedHash) {
		return
	}
	fresh, err := h.passwordHasher.Hash(plain)
	if err != nil {
		// 72 byte を超える平文で通ることは無い (登録時に弾いている) が、
		// 通ったとしても認証は済んでいるので進める。
		slog.Warn("signin: failed to rehash password", "userId", userID, "err", err)
		return
	}
	// **CAS で書く** (#2850)。無条件の UpdateProfile だと、cost を上げた instance で
	// 「ログイン (旧パスワードで検証成功)」と「別タブでパスワード変更」が競合した
	// とき、rehash が**旧パスワードの hash** を書き戻して新しいパスワードが消える。
	// #2842 が Argon2 移行のために UpdatePasswordIfCurrent を新設したのに、隣の
	// 同種の書き込みだけ無防備なままだった。
	updated, err := h.userRepo.UpdatePasswordIfCurrent(userID, storedHash, fresh)
	if err != nil {
		slog.Warn("signin: failed to store rehashed password", "userId", userID, "err", err)
		return
	}
	if !updated {
		// 競合して負けただけ。認証は済んでいるのでログインは成立させる。
		slog.Info("signin: skipped password rehash (concurrent update)", "userId", userID)
	}
}

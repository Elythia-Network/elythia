package admin_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// 検証の要求は、渡した client (宛先の検査と外向きのプロキシを通るもの) から出る。
func TestCaptchaSave_VerifiesThroughConfiguredClient(t *testing.T) {
	for provider, params := range map[string]string{
		"hcaptcha": "", "recaptcha": "", "turnstile": "", "mcaptcha": `,"instanceUrl":"https://mcaptcha.example"`,
	} {
		h, _, _, _ := newTestHandler(t)
		calls := 0
		h.SetCaptchaHTTPClient(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{"success":true,"valid":true}`))}, nil
		})})
		rec := doPost(h.CaptchaSave, `{"provider":"`+provider+`","captchaResult":"r","sitekey":"k","secret":"s"`+params+`}`, adminUser)
		assert.Equal(t, http.StatusNoContent, rec.Code, provider+rec.Body.String())
		assert.Equal(t, 1, calls, provider)
	}
}

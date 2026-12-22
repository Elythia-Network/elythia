package safehttp

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingRT answers every request itself and counts them, standing in for
// the usual outbound route.
type recordingRT struct{ calls atomic.Int32 }

func (r *recordingRT) RoundTrip(req *http.Request) (*http.Response, error) {
	r.calls.Add(1)
	return &http.Response{StatusCode: http.StatusTeapot, Body: io.NopCloser(strings.NewReader("fallback")), Request: req}, nil
}

// lookupSeq answers each lookup with the next address of seq (the last one repeats).
func lookupSeq(seq ...string) func(context.Context, string) ([]net.IPAddr, error) {
	var n atomic.Int32
	return func(context.Context, string) ([]net.IPAddr, error) {
		i := int(n.Add(1)) - 1
		if i >= len(seq) {
			i = len(seq) - 1
		}
		var out []net.IPAddr
		for _, s := range strings.Split(seq[i], ",") {
			out = append(out, net.IPAddr{IP: net.ParseIP(s)})
		}
		return out, nil
	}
}

func privateServer(t *testing.T) (port string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "direct")
	}))
	t.Cleanup(srv.Close)
	_, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	require.NoError(t, err)
	return port
}

func get(t *testing.T, rt http.RoundTripper, url string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	require.NoError(t, err)
	return rt.RoundTrip(req)
}

func body(t *testing.T, res *http.Response) string {
	t.Helper()
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return string(b)
}

func TestPrivateRoute_InsideGoesDirect(t *testing.T) {
	port := privateServer(t)
	fb := &recordingRT{}
	rt, err := NewPrivateRoute([]string{"127.0.0.0/8"}, fb, WithLookup(lookupSeq("127.0.0.1")))
	require.NoError(t, err)

	for _, host := range []string{"libretranslate.internal", "127.0.0.1"} {
		res, err := get(t, rt, "http://"+host+":"+port+"/translate")
		require.NoError(t, err, host)
		assert.Equal(t, "direct", body(t, res), host)
	}
	assert.Zero(t, fb.calls.Load())
}

func TestPrivateRoute_OutsideAndMixedGoToFallback(t *testing.T) {
	for name, addrs := range map[string]string{
		"public":   "93.184.216.34",
		"mixed":    "127.0.0.1,93.184.216.34",
		"other-v4": "10.0.0.5",
	} {
		t.Run(name, func(t *testing.T) {
			fb := &recordingRT{}
			rt, err := NewPrivateRoute([]string{"127.0.0.0/8"}, fb, WithLookup(lookupSeq(addrs)))
			require.NoError(t, err)
			res, err := get(t, rt, "http://translate.example/translate")
			require.NoError(t, err)
			assert.Equal(t, "fallback", body(t, res))
			assert.Equal(t, int32(1), fb.calls.Load())
		})
	}
}

func TestPrivateRoute_UnresolvableGoesToFallback(t *testing.T) {
	fb := &recordingRT{}
	rt, err := NewPrivateRoute([]string{"127.0.0.0/8"}, fb, WithLookup(func(context.Context, string) ([]net.IPAddr, error) {
		return nil, errors.New("no such host")
	}))
	require.NoError(t, err)
	res, err := get(t, rt, "http://nowhere.example/")
	require.NoError(t, err)
	assert.Equal(t, "fallback", body(t, res))
}

// 経路を選んだ後に名前の向き先が公開の宛先へ変わっても (DNS rebinding)、直結の
// 経路はつながない。プロキシを通さずに送信元の IP を出すことになるため
func TestPrivateRoute_DirectRefusesWhenNameMovesOutside(t *testing.T) {
	port := privateServer(t)
	fb := &recordingRT{}
	var dialed atomic.Int32
	rt, err := NewPrivateRoute([]string{"127.0.0.0/8"}, fb,
		WithLookup(lookupSeq("127.0.0.1", "93.184.216.34")),
		withDial(func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialed.Add(1)
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}))
	require.NoError(t, err)
	_, err = get(t, rt, "http://libretranslate.internal:"+port+"/")
	require.ErrorIs(t, err, ErrOutsidePrivateRoute)
	assert.Zero(t, dialed.Load())
	assert.Zero(t, fb.calls.Load())
}

func TestNewPrivateRoute_EmptyReturnsFallbackAndInvalidFails(t *testing.T) {
	fb := &recordingRT{}
	rt, err := NewPrivateRoute(nil, fb)
	require.NoError(t, err)
	assert.Same(t, fb, rt)

	_, err = NewPrivateRoute([]string{"127.0.0.1"}, fb)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `invalid network "127.0.0.1"`)
}

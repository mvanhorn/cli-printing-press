package reachability

import (
	"context"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeFactory returns a per-transport http.Client whose RoundTripper
// dispatches to a fake response builder. Lets tests simulate
// "stdlib gets challenged, surf clears" without a real network.
func fakeFactory(stdlib, surf func(*http.Request) (*http.Response, error)) func(Transport, time.Duration) (*http.Client, error) {
	return func(t Transport, _ time.Duration) (*http.Client, error) {
		switch t {
		case TransportStdlib:
			return &http.Client{Transport: roundTripFn(stdlib)}, nil
		case TransportSurfChrome:
			return &http.Client{Transport: roundTripFn(surf)}, nil
		}
		return nil, nil
	}
}

type roundTripFn func(*http.Request) (*http.Response, error)

func (f roundTripFn) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func vercelChallenge(_ *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: 429,
		Header: http.Header{
			"X-Vercel-Mitigated": {"challenge"},
			"Content-Type":       {"text/html"},
			"Server":             {"Vercel"},
		},
		Body: respBody("<html>Vercel Security Checkpoint</html>"),
	}, nil
}

func ok200(_ *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": {"text/html"}},
		Body:       respBody("<html>recipe content</html>"),
	}, nil
}

func json200(_ *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": {"application/json; charset=utf-8"}},
		Body:       respBody(`{"ok":true}`),
	}, nil
}

func jsonCaptchaFields200(_ *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": {"application/json; charset=utf-8"}},
		Body:       respBody(`{"hcaptcha_required":false,"turnstile_enabled":false,"captcha_provider":"hcaptcha"}`),
	}, nil
}

func xml200(_ *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": {"application/xml; charset=utf-8"}},
		Body:       respBody(`<StoreModel><ok>true</ok></StoreModel>`),
	}, nil
}

func impervaHcaptchaShell(_ *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": {"text/html; charset=utf-8"}},
		Body: respBody(`<html><head><script src="/_Incapsula_Resource?SWKMTFSR=1"></script></head>
			<body><iframe src="https://newassets.hcaptcha.com/captcha/v1/index.html"></iframe></body></html>`),
	}, nil
}

func cloudflareChallenge(_ *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: 403,
		Header: http.Header{
			"Cf-Mitigated": {"challenge"},
			"Cf-Ray":       {"abc123"},
			"Server":       {"cloudflare"},
			"Content-Type": {"text/html"},
		},
		Body: respBody("<html>Just a moment...</html>"),
	}, nil
}

func turnstileInterstitial(_ *http.Request) (*http.Response, error) {
	body := strings.Repeat(" ", 20*1024) + `<html><script src="https://challenges.cloudflare.com/turnstile/v0/api.js"></script><p>You will be forwarded to the requested page shortly.</p></html>`
	return &http.Response{
		StatusCode: 200,
		Header: http.Header{
			"Cf-Ray":       {"abc123"},
			"Server":       {"cloudflare"},
			"Content-Type": {"text/html"},
		},
		Body: respBody(body),
	}, nil
}

func respBody(s string) *bodyCloser {
	return &bodyCloser{r: strings.NewReader(s)}
}

type bodyCloser struct {
	r *strings.Reader
}

func (b *bodyCloser) Read(p []byte) (int, error) { return b.r.Read(p) }
func (b *bodyCloser) Close() error               { return nil }

func TestProbe_StdlibPasses(t *testing.T) {
	result, err := Probe(context.Background(), "https://example.com", Options{
		HTTPClientFactory: fakeFactory(ok200, vercelChallenge),
	})
	require.NoError(t, err)
	assert.Equal(t, ModeStandardHTTP, result.Mode)
	assert.Len(t, result.Probes, 2, "full probes compare surf against stdlib for content negotiation drift")
	assert.Equal(t, TransportStdlib, result.Probes[0].Transport)
	assert.False(t, result.Partial)
	assert.False(t, result.Recommendation.NeedsBrowserCapture)
}

func TestProbe_CleanHTML_RemainsStandardHTTP(t *testing.T) {
	result, err := Probe(context.Background(), "https://example.com", Options{
		HTTPClientFactory: fakeFactory(ok200, ok200),
	})
	require.NoError(t, err)
	assert.Equal(t, ModeStandardHTTP, result.Mode)
	assert.Empty(t, result.BodyEvidence)
	assert.Empty(t, result.Probes[0].BodyEvidence)
	assert.False(t, result.Recommendation.NeedsBrowserCapture)
}

func TestProbe_JSONAPIWithCaptchaFields_RemainsStandardHTTP(t *testing.T) {
	result, err := Probe(context.Background(), "https://api.example.com/session/check", Options{
		HTTPClientFactory: fakeFactory(jsonCaptchaFields200, jsonCaptchaFields200),
	})
	require.NoError(t, err)
	assert.Equal(t, ModeStandardHTTP, result.Mode)
	assert.Empty(t, result.BodyEvidence)
	assert.Empty(t, result.Probes[0].Evidence)
	assert.False(t, result.Recommendation.NeedsBrowserCapture)
}

func TestProbe_StdlibJSONSurfXMLMarksImpersonationUnsafe(t *testing.T) {
	result, err := Probe(context.Background(), "https://example.com/api/stores/123", Options{
		HTTPClientFactory: fakeFactory(json200, xml200),
	})
	require.NoError(t, err)
	assert.Equal(t, ModeStandardHTTP, result.Mode)
	require.NotNil(t, result.ImpersonationSafe)
	assert.False(t, *result.ImpersonationSafe)
	assert.Contains(t, result.Recommendation.Rationale, "Surf Chrome impersonation")
	assert.Equal(t, "application/json; charset=utf-8", result.Probes[0].ContentType)
	assert.Equal(t, "application/xml; charset=utf-8", result.Probes[1].ContentType)
}

func TestProbe_StdlibChallengedSurfClears_FoodS52Pattern(t *testing.T) {
	// The exact case from the bug report: Vercel passive challenge that
	// stdlib trips on but Surf with Chrome TLS clears. No clearance cookie
	// needed.
	result, err := Probe(context.Background(), "https://food52.com", Options{
		HTTPClientFactory: fakeFactory(vercelChallenge, ok200),
	})
	require.NoError(t, err)
	assert.Equal(t, ModeBrowserHTTP, result.Mode)
	assert.Len(t, result.Probes, 2, "stdlib fails, surf passes — both rungs ran")
	assert.False(t, result.Recommendation.NeedsBrowserCapture, "surf alone is enough — no Chrome attach needed")
	assert.False(t, result.Recommendation.NeedsClearanceCookie)
	assert.NotEmpty(t, result.Probes[0].Evidence, "stdlib probe should record vercel evidence")
	assert.Empty(t, result.Probes[1].Evidence, "surf probe should be clean")
}

func TestProbe_BothChallenged_RecommendsBrowserCapture(t *testing.T) {
	result, err := Probe(context.Background(), "https://example.com", Options{
		HTTPClientFactory: fakeFactory(cloudflareChallenge, cloudflareChallenge),
	})
	require.NoError(t, err)
	assert.Equal(t, ModeBrowserClearanceHTTP, result.Mode)
	assert.True(t, result.Recommendation.NeedsBrowserCapture)
	assert.True(t, result.Recommendation.NeedsClearanceCookie)
}

func TestProbe_BothTurnstileInterstitials_RecommendsBrowserCapture(t *testing.T) {
	result, err := Probe(context.Background(), "https://example.com", Options{
		HTTPClientFactory: fakeFactory(turnstileInterstitial, turnstileInterstitial),
	})
	require.NoError(t, err)
	assert.Equal(t, ModeBrowserClearanceHTTP, result.Mode)
	assert.Equal(t, 200, result.Probes[0].Status)
	assert.NotEmpty(t, result.Probes[0].Evidence)
	assert.True(t, result.Recommendation.NeedsBrowserCapture)
	assert.True(t, result.Recommendation.NeedsClearanceCookie)
}

func TestProbe_BothImpervaHcaptchaShells_RecommendsBrowserCaptureWithBodyEvidence(t *testing.T) {
	result, err := Probe(context.Background(), "https://www.example.com", Options{
		HTTPClientFactory: fakeFactory(impervaHcaptchaShell, impervaHcaptchaShell),
	})
	require.NoError(t, err)
	assert.Equal(t, ModeBrowserClearanceHTTP, result.Mode)
	assert.ElementsMatch(t, []string{"imperva", "hcaptcha"}, result.BodyEvidence)
	require.Len(t, result.Probes, 2)
	assert.ElementsMatch(t, []string{"imperva", "hcaptcha"}, result.Probes[0].BodyEvidence)
	assert.ElementsMatch(t, []string{"imperva", "hcaptcha"}, result.Probes[1].BodyEvidence)
	assert.True(t, result.Recommendation.NeedsBrowserCapture)
	assert.True(t, result.Recommendation.NeedsClearanceCookie)
}

func TestProbe_TransportFailure_Unknown(t *testing.T) {
	failTransport := func(_ *http.Request) (*http.Response, error) {
		return nil, &net500Error{}
	}
	result, err := Probe(context.Background(), "https://nope.invalid", Options{
		HTTPClientFactory: fakeFactory(failTransport, failTransport),
	})
	require.NoError(t, err)
	assert.Equal(t, ModeUnknown, result.Mode)
	assert.NotEmpty(t, result.Probes[0].Error)
}

type net500Error struct{}

func (net500Error) Error() string { return "simulated DNS/network failure" }

func TestProbe_ProbeOnlyStdlib_PartialFlag(t *testing.T) {
	result, err := Probe(context.Background(), "https://example.com", Options{
		ProbeOnly:         ProbeOnlyStdlib,
		HTTPClientFactory: fakeFactory(ok200, vercelChallenge),
	})
	require.NoError(t, err)
	assert.Equal(t, ModeStandardHTTP, result.Mode)
	assert.True(t, result.Partial, "--probe-only must mark result as partial")
	assert.Len(t, result.Probes, 1)
	assert.Equal(t, TransportStdlib, result.Probes[0].Transport)
}

func TestProbe_ProbeOnlySurf_SkipsStdlib(t *testing.T) {
	stdlibCalled := false
	stdlib := func(_ *http.Request) (*http.Response, error) {
		stdlibCalled = true
		return ok200(nil)
	}
	result, err := Probe(context.Background(), "https://example.com", Options{
		ProbeOnly:         ProbeOnlySurf,
		HTTPClientFactory: fakeFactory(stdlib, ok200),
	})
	require.NoError(t, err)
	assert.False(t, stdlibCalled, "--probe-only surf must not run stdlib probe")
	assert.Equal(t, ModeBrowserHTTP, result.Mode)
	assert.True(t, result.Partial)
}

func TestProbe_InvalidProbeOnly(t *testing.T) {
	_, err := Probe(context.Background(), "https://example.com", Options{
		ProbeOnly: ProbeOnly("nonsense"),
	})
	require.Error(t, err)
}

func TestProbe_EmptyURL(t *testing.T) {
	_, err := Probe(context.Background(), "", Options{})
	require.Error(t, err)
}

func TestProbe_RealHTTPTestServer(t *testing.T) {
	// End-to-end against a real local HTTP server, exercising the full
	// stdlib path (no factory override).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	result, err := Probe(context.Background(), srv.URL, Options{
		ProbeOnly: ProbeOnlyStdlib, // skip surf for hermetic test (no real TLS cert)
		Timeout:   5 * time.Second,
	})
	require.NoError(t, err)
	assert.Equal(t, ModeStandardHTTP, result.Mode)
	assert.Equal(t, 200, result.Probes[0].Status)
}

func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "NO_PROXY", "no_proxy", "REQUEST_METHOD"} {
		t.Setenv(k, "")
	}
}

func TestBuildClient_SurfChromeUsesUTLSTransport(t *testing.T) {
	client, err := buildClient(TransportSurfChrome, Options{Timeout: 7 * time.Second})
	require.NoError(t, err)
	assert.Equal(t, 7*time.Second, client.Timeout)
	assert.NotNil(t, client.Jar)

	headers, ok := client.Transport.(chromeHeaderTripper)
	require.True(t, ok, "chrome client must send Chrome headers, got %T", client.Transport)
	ct, ok := headers.next.(*chromeTransport)
	require.True(t, ok, "chrome client must use the uTLS transport, got %T", headers.next)
	require.NotNil(t, ct.h2, "HTTP/2 transport is required")
	assert.NotNil(t, ct.h2.DialTLSContext, "HTTP/2 must dial through uTLS")
	require.NotNil(t, ct.h1)
	assert.NotNil(t, ct.h1.DialTLSContext, "HTTP/1.1 fallback must dial through uTLS")
	assert.Nil(t, ct.h1.Proxy, "proxying is done inside the uTLS dialer")
	assert.Empty(t, ct.h1.TLSNextProto, "HTTP/1.1 fallback must not upgrade to h2 through crypto/tls")
	assert.Equal(t, 7*time.Second, ct.h1.ResponseHeaderTimeout)
}

func tlsTestServer(t *testing.T, h2 bool, handler http.HandlerFunc) (*httptest.Server, *chromeDialOptions) {
	t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	srv.EnableHTTP2 = h2
	srv.StartTLS()
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	// The httptest certificate is issued for example.com.
	return srv, &chromeDialOptions{pool: pool, serverName: "example.com"}
}

func chromeTestClient(t *testing.T, roots *chromeDialOptions) (*http.Client, *chromeTransport) {
	t.Helper()
	ct, err := newChromeTransport(5*time.Second, roots)
	require.NoError(t, err)
	t.Cleanup(func() {
		ct.h1.CloseIdleConnections()
		ct.h2.CloseIdleConnections()
	})
	return &http.Client{Timeout: 5 * time.Second, Transport: chromeHeaderTripper{next: ct}}, ct
}

func TestChromeTransport_NegotiatesHTTP2WithChromeHeaders(t *testing.T) {
	clearProxyEnv(t)
	var gotProto int
	var gotHeaders http.Header
	srv, roots := tlsTestServer(t, true, func(w http.ResponseWriter, r *http.Request) {
		gotProto = r.ProtoMajor
		gotHeaders = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	})
	client, ct := chromeTestClient(t, roots)

	resp, err := client.Get(srv.URL)
	require.NoError(t, err)
	_ = resp.Body.Close()

	assert.Equal(t, 2, resp.ProtoMajor)
	assert.Equal(t, 2, gotProto)
	assert.Equal(t, chromeUserAgent, gotHeaders.Get("User-Agent"))
	assert.Equal(t, chromeSecCHUA, gotHeaders.Get("sec-ch-ua"))
	assert.Equal(t, chromeAcceptLanguage, gotHeaders.Get("Accept-Language"))
	assert.Empty(t, ct.h1Hosts, "an h2 server must not be marked HTTP/1.1-only")
}

func TestChromeTransport_FallsBackToHTTP1(t *testing.T) {
	clearProxyEnv(t)
	var gotProto int
	srv, roots := tlsTestServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		gotProto = r.ProtoMajor
		w.WriteHeader(http.StatusOK)
	})
	client, ct := chromeTestClient(t, roots)

	for range 2 {
		resp, err := client.Get(srv.URL)
		require.NoError(t, err)
		_ = resp.Body.Close()
		assert.Equal(t, 1, resp.ProtoMajor)
	}
	assert.Equal(t, 1, gotProto)
	assert.True(t, ct.h1Hosts[strings.TrimPrefix(srv.URL, "https://")], "HTTP/1.1-only host must be remembered")
}

func TestChromeTransport_VerifiesCertificates(t *testing.T) {
	clearProxyEnv(t)
	srv, _ := tlsTestServer(t, true, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	// No root pool: the system roots do not trust the httptest certificate.
	client, _ := chromeTestClient(t, nil)

	resp, err := client.Get(srv.URL)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err, "an untrusted certificate must fail the handshake")
}

func TestProbe_SurfChromeRungReportsTLSFailure(t *testing.T) {
	clearProxyEnv(t)
	srv, _ := tlsTestServer(t, true, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	result, err := Probe(context.Background(), srv.URL, Options{ProbeOnly: ProbeOnlySurf, Timeout: 5 * time.Second})
	require.NoError(t, err)
	require.Len(t, result.Probes, 1)
	assert.Equal(t, TransportSurfChrome, result.Probes[0].Transport)
	assert.Equal(t, 0, result.Probes[0].Status)
	assert.Contains(t, result.Probes[0].Error, "request:")
	assert.Equal(t, ModeUnknown, result.Mode)
}

// The probe must impersonate the identity printed CLIs ship, so a probe pass
// predicts what the printed transport sees.
func TestChromeIdentityMatchesPrintedProfile(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "generator", "templates", "chrome_profile.go.tmpl"))
	require.NoError(t, err)
	tmpl := string(raw)

	m := regexp.MustCompile(`chromeMajor = "(\d+)"`).FindStringSubmatch(tmpl)
	require.Len(t, m, 2, "chromeMajor not found in chrome_profile.go.tmpl")
	assert.Equal(t, m[1], chromeMajor)

	for _, want := range []string{
		"utls.HelloChrome_Auto",
		"chromeAccept          = \"" + chromeAccept + "\"",
		"chromeAcceptLanguage  = \"" + chromeAcceptLanguage + "\"",
		"chromeSecCHUAMobile   = \"" + chromeSecCHUAMobile + "\"",
		"chromeSecCHUAPlatform = `" + chromeSecCHUAPlatform + "`",
		"chromeHeaderTableSize = 65536",
		`chromeUserAgent       = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + chromeMajor + ".0.0.0 Safari/537.36"`,
		"chromeSecCHUA         = `\"Not:A-Brand\";v=\"99\", \"Google Chrome\";v=\"` + chromeMajor + `\", \"Chromium\";v=\"` + chromeMajor + `\"`",
	} {
		assert.Contains(t, tmpl, want)
	}
}

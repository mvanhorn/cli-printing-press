package bench

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/cartridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func isolatePP(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmp, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmp, ".local", "share"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(tmp, ".local", "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmp, ".cache"))
	t.Setenv("PP_HOME", filepath.Join(tmp, ".pp"))
	return tmp
}

func TestRunPersistsMeasuredBenchmarkAndLookupFindsIt(t *testing.T) {
	isolatePP(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[{"id":"1","title":"Fast"}]}`))
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	c := &cartridge.Cartridge{
		Schema:      cartridge.SchemaVersionV2,
		Name:        "bench-demo",
		Version:     "2.0.0",
		Description: "Bench demo",
		Homepage:    srv.URL,
		Trust:       cartridge.TrustPolicy{AllowedHosts: []string{u.Hostname()}, ReadOnly: true},
		Commands: map[string]cartridge.CommandSpec{
			"list": {
				Description:   "List",
				Method:        "GET",
				URL:           srv.URL + "/items",
				Extract:       "$.items[*]",
				CompactFields: []string{"id", "title"},
			},
		},
	}
	require.NoError(t, c.Validate())

	entry, err := Run(context.Background(), c, "list", Options{
		Runs:       2,
		HTTPClient: srv.Client(),
		BrowserCapture: func(_ context.Context, _ string) (int, int64, string, error) {
			return 48000, 3200, "mock-ardia-snapshot", nil
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "bench-demo", entry.App)
	assert.Equal(t, "mock-ardia-snapshot", entry.BrowserSource)
	assert.Equal(t, 48000, entry.BrowserBytes)
	assert.Greater(t, entry.TokenReduction, 95.0)
	assert.Greater(t, entry.SpeedupX, 10.0)

	found, ok := Lookup("bench-demo")
	require.True(t, ok)
	assert.Equal(t, entry.BrowserBytes, found.BrowserBytes)
	assert.Equal(t, entry.CartridgeBytes, found.CartridgeBytes)

	// Malformed bench.json must surface an error instead of silently reporting saved.
	benchPath, err := DefaultPath()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(benchPath, []byte("{not-json"), 0o600))
	_, err = Run(context.Background(), c, "list", Options{
		Runs:       1,
		HTTPClient: srv.Client(),
		BrowserCapture: func(_ context.Context, _ string) (int, int64, string, error) {
			return 1000, 500, "mock", nil
		},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "benchmark store")

	// Reset store and test host-allowlist enforcement + HTTP error-page rejection.
	require.NoError(t, os.Remove(benchPath))

	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/items":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"items":[{"id":"1"}]}`))
		case "/redir-evil":
			http.Redirect(w, r, "https://evil.example/page", http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("not found"))
		}
	}))
	defer errSrv.Close()
	eu, err := url.Parse(errSrv.URL)
	require.NoError(t, err)

	// 1. Disallowed Homepage is ignored in favor of allowed command URL, and HTTP 404 baseline is rejected.
	cBadHome := &cartridge.Cartridge{
		Schema:      cartridge.SchemaVersionV2,
		Name:        "bad-home",
		Version:     "2.0.0",
		Description: "Disallowed homepage test",
		Homepage:    "https://evil.example/internal",
		Trust:       cartridge.TrustPolicy{AllowedHosts: []string{eu.Hostname()}, ReadOnly: true},
		Commands: map[string]cartridge.CommandSpec{
			"list": {Method: "GET", URL: errSrv.URL + "/items", Extract: "$.items[*]"},
		},
	}
	resolved, err := resolveBenchURL(cBadHome, cBadHome.Commands["list"], nil)
	require.NoError(t, err)
	assert.Equal(t, errSrv.URL+"/items", resolved, "disallowed Homepage must never be chosen as benchmark URL")

	// 1b. Template placeholders in command URL are expanded using shared ResolveParams
	// (including defaults and strip_regex sanitization).
	cTempl := &cartridge.Cartridge{
		Schema: cartridge.SchemaVersionV2,
		Name:   "templ-bench",
		Trust:  cartridge.TrustPolicy{AllowedHosts: []string{eu.Hostname()}, ReadOnly: true},
		Commands: map[string]cartridge.CommandSpec{
			"scores": {
				Method: "GET",
				URL:    errSrv.URL + "/{sport}/{league}/{q}",
				Params: map[string]cartridge.ParamSpec{
					"sport":  {Default: "basketball"},
					"league": {Default: "nba"},
					"q":      {Required: true, StripRegex: `(?i)\b\d+(?:\.\d+)?%\s*`},
				},
			},
		},
	}
	expanded, err := resolveBenchURL(cTempl, cTempl.Commands["scores"], map[string]string{"q": "2% milk"})
	require.NoError(t, err)
	assert.Equal(t, errSrv.URL+"/basketball/nba/milk", expanded)

	// 2. HTTP 404 baseline fails instead of saving error page metrics.
	c404 := &cartridge.Cartridge{
		Schema:      cartridge.SchemaVersionV2,
		Name:        "err-home",
		Version:     "2.0.0",
		Description: "404 homepage test",
		Homepage:    errSrv.URL + "/missing",
		Trust:       cartridge.TrustPolicy{AllowedHosts: []string{eu.Hostname()}, ReadOnly: true},
		Commands: map[string]cartridge.CommandSpec{
			"list": {Method: "GET", URL: errSrv.URL + "/items", Extract: "$.items[*]"},
		},
	}
	_, err = Run(context.Background(), c404, "list", Options{HTTPClient: errSrv.Client()})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "HTTP 404")

	// 3. Redirect to disallowed host is blocked by HTTP baseline CheckRedirect.
	cRedir := &cartridge.Cartridge{
		Schema:      cartridge.SchemaVersionV2,
		Name:        "redir-home",
		Version:     "2.0.0",
		Description: "Disallowed redirect test",
		Homepage:    errSrv.URL + "/redir-evil",
		Trust:       cartridge.TrustPolicy{AllowedHosts: []string{eu.Hostname()}, ReadOnly: true},
		Commands: map[string]cartridge.CommandSpec{
			"list": {Method: "GET", URL: errSrv.URL + "/items", Extract: "$.items[*]"},
		},
	}
	_, err = Run(context.Background(), cRedir, "list", Options{HTTPClient: errSrv.Client()})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disallowed host")

	// 4. Malformed Location header in preflight must return a clean error without panicking.
	badLocSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "http://%zz")
		w.WriteHeader(http.StatusFound)
	}))
	defer badLocSrv.Close()
	bu, err := url.Parse(badLocSrv.URL)
	require.NoError(t, err)
	cBadLoc := &cartridge.Cartridge{
		Trust: cartridge.TrustPolicy{AllowedHosts: []string{bu.Hostname()}},
	}
	err = preflightBenchRedirects(context.Background(), cBadLoc, badLocSrv.URL, badLocSrv.Client().Transport)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid Location")
}

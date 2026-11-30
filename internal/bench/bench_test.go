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
}

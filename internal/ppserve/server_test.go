package ppserve

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/cartridge"
	"github.com/mvanhorn/cli-printing-press/v4/internal/compiler"
	"github.com/mvanhorn/cli-printing-press/v4/internal/registry"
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
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmp, ".cache"))
	t.Setenv("PP_HOME", filepath.Join(tmp, ".pp"))
	return tmp
}

func TestPPServeEndpointsHealthMatchExecCompile(t *testing.T) {
	isolatePP(t)

	// Upstream mock API server for a compiled cartridge.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[{"id":"x1","title":"Widget"}]}`))
	}))
	defer upstream.Close()
	upURL, err := url.Parse(upstream.URL)
	require.NoError(t, err)

	srv := &Server{
		Registry: &registry.Client{
			RegistryURL: "",
			CachePath:   filepath.Join(t.TempDir(), "registry.json"),
		},
		HTTPClient: upstream.Client(),
	}
	handler := srv.Handler()

	// 1. GET /v1/health
	req := httptest.NewRequest(http.MethodGet, "/v1/health", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)
	var health map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &health))
	assert.Equal(t, true, health["ok"])
	assert.GreaterOrEqual(t, health["builtin_count"].(float64), float64(10))

	// 2. POST /v1/match
	matchBody, _ := json.Marshal(map[string]any{"target": "https://www.techmeme.com/"})
	req = httptest.NewRequest(http.MethodPost, "/v1/match", bytes.NewReader(matchBody))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)
	var dec registry.RouteDecision
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &dec))
	assert.True(t, dec.Matched)
	assert.Equal(t, "techmeme", dec.App)

	// 3. POST /v1/compile (compiles + installs a v2 cartridge from passive trace)
	compileBody, _ := json.Marshal(map[string]any{
		"name":    "widgets",
		"install": true,
		"trace": &compiler.PassiveTrace{
			PageURL: upstream.URL + "/",
			Entries: []compiler.PassiveTraceEntry{
				{
					Method:       "GET",
					URL:          upstream.URL + "/v1/items",
					Status:       200,
					ContentType:  "application/json",
					ResponseBody: `{"items":[{"id":"x1"}]}`,
				},
			},
		},
	})
	req = httptest.NewRequest(http.MethodPost, "/v1/compile", bytes.NewReader(compileBody))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)
	var compiled map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &compiled))
	assert.Equal(t, "widgets", compiled["name"])
	assert.Equal(t, cartridge.SchemaVersionV2, compiled["schema"])
	assert.Contains(t, compiled["allowed_hosts"], upURL.Hostname())

	// 4. POST /v1/exec executes the freshly compiled & pinned cartridge!
	execBody, _ := json.Marshal(map[string]any{
		"app":          "widgets",
		"command":      "items",
		"no_auto_heal": true,
	})
	req = httptest.NewRequest(http.MethodPost, "/v1/exec", bytes.NewReader(execBody))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)
	var execRes cartridge.RunResult
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &execRes))
	assert.Equal(t, "widgets", execRes.Cartridge)
	assert.Equal(t, 200, execRes.HTTPStatus)

	// 5. Non-loopback bind is rejected by default.
	err = srv.ListenAndServe(context.Background(), "0.0.0.0", 19999, "", false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "non-loopback")
}

package ppserve

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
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
	t.Setenv("XDG_STATE_HOME", filepath.Join(tmp, ".local", "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmp, ".cache"))
	t.Setenv("PP_HOME", filepath.Join(tmp, ".pp"))
	return tmp
}

func TestPPServeEndpointsAuthOriginContentTypeAndSocketSafety(t *testing.T) {
	isolatePP(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[{"id":"x1","title":"Widget"}]}`))
	}))
	defer upstream.Close()
	upURL, err := url.Parse(upstream.URL)
	require.NoError(t, err)

	const testToken = "test-secret-token-12345"
	srv := &Server{
		Registry: &registry.Client{
			RegistryURL: "",
			CachePath:   filepath.Join(t.TempDir(), "registry.json"),
		},
		HTTPClient: upstream.Client(),
		AuthToken:  testToken,
	}
	handler := srv.Handler()

	// 1. GET /v1/health succeeds without token.
	req := httptest.NewRequest(http.MethodGet, "/v1/health", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)

	// 2. Missing token -> 401; untrusted browser Origin -> 403; text/plain Content-Type -> 415.
	matchBody, _ := json.Marshal(map[string]any{"target": "https://www.techmeme.com/"})

	reqNoAuth := httptest.NewRequest(http.MethodPost, "/v1/match", bytes.NewReader(matchBody))
	reqNoAuth.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, reqNoAuth)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	reqEvilOrigin := httptest.NewRequest(http.MethodPost, "/v1/match", bytes.NewReader(matchBody))
	reqEvilOrigin.Header.Set("Origin", "https://evil.example")
	reqEvilOrigin.Header.Set("Authorization", "Bearer "+testToken)
	reqEvilOrigin.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, reqEvilOrigin)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	reqTextPlain := httptest.NewRequest(http.MethodPost, "/v1/match", bytes.NewReader(matchBody))
	reqTextPlain.Header.Set("Authorization", "Bearer "+testToken)
	reqTextPlain.Header.Set("Content-Type", "text/plain")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, reqTextPlain)
	assert.Equal(t, http.StatusUnsupportedMediaType, rec.Code)

	// 2b. CORS preflight OPTIONS succeeds for trusted localhost origin and rejects untrusted origin.
	reqOptOK := httptest.NewRequest(http.MethodOptions, "/v1/match", nil)
	reqOptOK.Header.Set("Origin", "http://localhost:3000")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, reqOptOK)
	assert.Equal(t, http.StatusNoContent, rec.Code)
	assert.Equal(t, "http://localhost:3000", rec.Header().Get("Access-Control-Allow-Origin"))
	assert.Contains(t, rec.Header().Get("Access-Control-Allow-Headers"), "Authorization")

	reqOptEvil := httptest.NewRequest(http.MethodOptions, "/v1/match", nil)
	reqOptEvil.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, reqOptEvil)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// 3. Valid Bearer token + application/json succeeds on /v1/match.
	req = httptest.NewRequest(http.MethodPost, "/v1/match", bytes.NewReader(matchBody))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)
	var dec registry.RouteDecision
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &dec))
	assert.True(t, dec.Matched)
	assert.Equal(t, "techmeme", dec.App)

	// 4. POST /v1/compile + POST /v1/exec round-trip.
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
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)
	var compiled map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &compiled))
	assert.Equal(t, "widgets", compiled["name"])
	assert.Equal(t, cartridge.SchemaVersionV2, compiled["schema"])
	assert.Contains(t, compiled["allowed_hosts"], upURL.Hostname())

	execBody, _ := json.Marshal(map[string]any{
		"app":          "widgets",
		"command":      "items",
		"no_auto_heal": true,
	})
	req = httptest.NewRequest(http.MethodPost, "/v1/exec", bytes.NewReader(execBody))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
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

	// 6. Unix socket startup must refuse existing regular files and live sockets.
	regFile := filepath.Join(t.TempDir(), "keep-me.txt")
	require.NoError(t, os.WriteFile(regFile, []byte("user data"), 0o600))
	err = prepareUnixSocketPath(regFile)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "non-socket")
	rawKeep, rErr := os.ReadFile(regFile)
	require.NoError(t, rErr)
	assert.Equal(t, "user data", string(rawKeep))

	if runtime.GOOS != "windows" {
		sockDir, mkErr := os.MkdirTemp("/tmp", "pp-sock-*")
		require.NoError(t, mkErr)
		t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
		sockPath := filepath.Join(sockDir, "live.sock")
		ln, lErr := net.Listen("unix", sockPath)
		require.NoError(t, lErr)
		defer func() { _ = ln.Close() }()
		err = prepareUnixSocketPath(sockPath)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "already active")
	}
}

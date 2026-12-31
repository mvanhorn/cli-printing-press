package generator

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/stretchr/testify/require"
)

// TestGeneratedDataSourceLiveBypassesResponseCache compiles a store-backed
// print and runs emitted-code tests proving that `--data-source live` reaches
// the API on every read instead of being served from the five-minute response
// cache while still reporting live provenance.
func TestGeneratedDataSourceLiveBypassesResponseCache(t *testing.T) {
	t.Parallel()

	apiSpec := dryRunReadSpec("live-cache")

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true, MCP: true}
	require.NoError(t, gen.Generate())

	runtimeTest := `package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type liveCacheRunResult struct {
	stdout string
	stderr string
	err    error
}

const liveCacheEnvPrefix = "` + naming.EnvPrefix(apiSpec.Name) + `"

// liveCacheClearedEnv lists the per-CLI behavior switches and harness
// variables an operator shell may export. The generated TestMain only
// clears directory overrides and auth variables, so runLiveCacheCLI clears
// these before applying each case's own environment: an inherited
// <PREFIX>_NO_LOCAL_DATA=1 turns the auto read into a conflict error, and
// <PREFIX>_MAX_RESPONSE_BYTES=1 fails every read.
var liveCacheClearedEnv = []string{
	liveCacheEnvPrefix + "_NO_LOCAL_DATA",
	liveCacheEnvPrefix + "_DATA_SOURCE",
	liveCacheEnvPrefix + "_MAX_RESPONSE_BYTES",
	liveCacheEnvPrefix + "_BASE_URL",
	liveCacheEnvPrefix + "_CA_CERT",
	liveCacheEnvPrefix + "_TLS_SERVER_NAME",
	liveCacheEnvPrefix + "_SKIP_TLS_VERIFY",
	liveCacheEnvPrefix + "_USER_AGENT",
	liveCacheEnvPrefix + "_NO_AUTO_REFRESH",
	liveCacheEnvPrefix + "_NO_LEARN",
	liveCacheEnvPrefix + "_MCP_READ_ONLY",
	liveCacheEnvPrefix + "_MCP_CHILD",
	liveCacheEnvPrefix + "_MCP_SERVER_CWD",
	"PRINTING_PRESS_VERIFY",
	"PRINTING_PRESS_VERIFY_LIVE_HTTP",
	"PRINTING_PRESS_DOGFOOD",
	"PRINTING_PRESS_CLIENT_PROFILE",
	"PRINTING_PRESS_MCP_BOUND_PROFILE",
}

func runLiveCacheCLI(t *testing.T, env map[string]string, args ...string) liveCacheRunResult {
	t.Helper()
	for _, name := range liveCacheClearedEnv {
		t.Setenv(name, "")
	}
	for key, value := range env {
		t.Setenv(key, value)
	}
	var flags rootFlags
	root := newRootCmd(&flags)
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(args)
	err := root.Execute()
	return liveCacheRunResult{stdout: stdout.String(), stderr: stderr.String(), err: err}
}

func liveCacheEnvelopeSource(t *testing.T, output string) string {
	t.Helper()
	var payload struct {
		Meta struct {
			Source string ` + "`" + `json:"source"` + "`" + `
		} ` + "`" + `json:"meta"` + "`" + `
	}
	if err := json.Unmarshal([]byte(output), &payload); err != nil {
		t.Fatalf("parse agent output: %v\n%s", err, output)
	}
	return payload.Meta.Source
}

func TestDataSourceLiveReadsReachTheAPIAndReportLive(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		if calls == 1 {
			_, _ = w.Write([]byte(` + "`" + `[{"id":"item-1","name":"First"}]` + "`" + `))
			return
		}
		_, _ = w.Write([]byte(` + "`" + `[{"id":"item-1","name":"Second"}]` + "`" + `))
	}))
	defer server.Close()

	env := map[string]string{
		"LIVE_CACHE_BASE_URL": server.URL,
		"MYAPI_TOKEN":         "test-token",
	}
	home := t.TempDir()

	first := runLiveCacheCLI(t, env, "--home", home, "--agent", "items", "list", "--data-source", "live")
	if first.err != nil {
		t.Fatalf("first live read: %v\nstdout=%s\nstderr=%s", first.err, first.stdout, first.stderr)
	}
	if got := liveCacheEnvelopeSource(t, first.stdout); got != "live" {
		t.Fatalf("first live meta.source = %q, want live; output=%s", got, first.stdout)
	}
	if calls != 1 {
		t.Fatalf("first live read request count = %d, want 1", calls)
	}

	second := runLiveCacheCLI(t, env, "--home", home, "--agent", "items", "list", "--data-source", "live")
	if second.err != nil {
		t.Fatalf("second live read: %v\nstdout=%s\nstderr=%s", second.err, second.stdout, second.stderr)
	}
	if got := liveCacheEnvelopeSource(t, second.stdout); got != "live" {
		t.Fatalf("second live meta.source = %q, want live; output=%s", got, second.stdout)
	}
	if calls != 2 {
		t.Fatalf("second live read served from cache: request count = %d, want 2; output=%s", calls, second.stdout)
	}
	if !strings.Contains(second.stdout, "Second") {
		t.Fatalf("second live read did not return the fresh payload: %s", second.stdout)
	}
	cacheRoot := filepath.Join(home, "cache", "http", "resources")
	entries, err := os.ReadDir(cacheRoot)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read cache dir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("--data-source live wrote to the response cache: %v", entries)
	}
}

func TestDataSourceLiveFromEnvBypassesResponseCache(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(` + "`" + `[{"id":"item-1","name":"Fresh"}]` + "`" + `))
	}))
	defer server.Close()

	env := map[string]string{
		"LIVE_CACHE_BASE_URL":   server.URL,
		"MYAPI_TOKEN":           "test-token",
		"LIVE_CACHE_DATA_SOURCE": "live",
	}
	home := t.TempDir()

	for i := 0; i < 2; i++ {
		res := runLiveCacheCLI(t, env, "--home", home, "--agent", "items", "list")
		if res.err != nil {
			t.Fatalf("live env read %d: %v\nstdout=%s\nstderr=%s", i+1, res.err, res.stdout, res.stderr)
		}
		if got := liveCacheEnvelopeSource(t, res.stdout); got != "live" {
			t.Fatalf("live env read %d meta.source = %q, want live; output=%s", i+1, got, res.stdout)
		}
	}
	if calls != 2 {
		t.Fatalf("LIVE_CACHE_DATA_SOURCE=live request count = %d, want 2", calls)
	}
}

func TestDataSourceAutoStillServesFromResponseCache(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(` + "`" + `[{"id":"item-1","name":"Auto"}]` + "`" + `))
	}))
	defer server.Close()

	env := map[string]string{
		"LIVE_CACHE_BASE_URL": server.URL,
		"MYAPI_TOKEN":         "test-token",
	}
	home := t.TempDir()

	for i := 0; i < 2; i++ {
		res := runLiveCacheCLI(t, env, "--home", home, "--agent", "items", "list", "--data-source", "auto")
		if res.err != nil {
			t.Fatalf("auto read %d: %v\nstdout=%s\nstderr=%s", i+1, res.err, res.stdout, res.stderr)
		}
		if got := liveCacheEnvelopeSource(t, res.stdout); got != "live" {
			t.Fatalf("auto read %d meta.source = %q, want live; output=%s", i+1, got, res.stdout)
		}
	}
	if calls != 1 {
		t.Fatalf("--data-source auto request count = %d, want 1 (cached on the second read)", calls)
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "cli", "data_source_live_cache_runtime_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(runtimeTest), 0o644))

	requireGeneratedCompiles(t, outputDir)
	runGoCommandRequired(t, outputDir, "test", "./internal/cli", "-count=1",
		"-run", "^TestDataSource(LiveReadsReachTheAPIAndReportLive|LiveFromEnvBypassesResponseCache|AutoStillServesFromResponseCache)$")
	// The same cases must hold when the operator shell exports the
	// per-CLI behavior switches: an inherited <PREFIX>_NO_LOCAL_DATA=1
	// turns the auto read into a conflict error and MAX_RESPONSE_BYTES=1
	// fails every read unless the test setup clears them first.
	prefix := naming.EnvPrefix(apiSpec.Name)
	runGoCommandWithEnv(t, outputDir, []string{
		prefix + "_NO_LOCAL_DATA=1",
		prefix + "_MAX_RESPONSE_BYTES=1",
		prefix + "_CA_CERT=" + filepath.Join(t.TempDir(), "missing-ca.pem"),
		prefix + "_DATA_SOURCE=local",
		prefix + "_MCP_READ_ONLY=1",
		"PRINTING_PRESS_VERIFY=1",
		"PRINTING_PRESS_DOGFOOD=1",
	}, "test", "./internal/cli", "-count=1",
		"-run", "^TestDataSource(LiveReadsReachTheAPIAndReportLive|LiveFromEnvBypassesResponseCache|AutoStillServesFromResponseCache)$")

	// The same behavior is pinned at the source level for a print without the
	// store layers, so the live clause cannot be gated on a vision set.
	storelessDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name)+"-nostore")
	storelessGen := New(apiSpec, storelessDir)
	storelessGen.VisionSet = VisionTemplateSet{Export: true, MCP: true}
	require.NoError(t, storelessGen.Generate())
	requireGeneratedCompiles(t, storelessDir)
}

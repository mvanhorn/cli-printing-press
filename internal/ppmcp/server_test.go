package ppmcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/cartridge"
	"github.com/mvanhorn/cli-printing-press/v4/internal/registry"
	"github.com/mvanhorn/cli-printing-press/v4/internal/sessionbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMCPHandshakeToolsListAndRoute(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmp, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmp, ".local", "share"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(tmp, ".local", "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmp, ".cache"))
	t.Setenv("PP_HOME", filepath.Join(tmp, ".pp"))

	srv := &Server{
		Registry: &registry.Client{
			CachePath: filepath.Join(tmp, "registry.json"),
		},
		LakePath: filepath.Join(tmp, "lake.db"),
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"pp_route","arguments":{"target":"https://www.espn.com/nba/scoreboard"}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	require.NoError(t, srv.ServeStdio(context.Background(), strings.NewReader(input), &out))

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	require.Len(t, lines, 3)

	var initResp rpcResponse
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &initResp))
	initMap, ok := initResp.Result.(map[string]any)
	require.True(t, ok)
	assert.Contains(t, initMap["instructions"], "pp_run")

	var listResp rpcResponse
	require.NoError(t, json.Unmarshal([]byte(lines[1]), &listResp))
	resMap, ok := listResp.Result.(map[string]any)
	require.True(t, ok)
	tools, ok := resMap["tools"].([]any)
	require.True(t, ok)
	assert.Len(t, tools, 5)

	var routeResp rpcResponse
	require.NoError(t, json.Unmarshal([]byte(lines[2]), &routeResp))
	assert.Nil(t, routeResp.Error)
	routeResMap, ok := routeResp.Result.(map[string]any)
	require.True(t, ok)
	contentList, ok := routeResMap["content"].([]any)
	require.True(t, ok)
	require.Len(t, contentList, 1)
	firstContent, ok := contentList[0].(map[string]any)
	require.True(t, ok)
	var decision map[string]any
	require.NoError(t, json.Unmarshal([]byte(firstContent["text"].(string)), &decision))
	assert.Equal(t, "espn", decision["app"])
	assert.Equal(t, "pp run espn scoreboard --compact", decision["recommended_cmd"])
	assert.NotEmpty(t, decision["mcp_hint"])
	assert.NotNil(t, decision["mcp_call"])
	assert.Contains(t, decision["commands"], "schedule")

	// pp_discover must include local cartridges with their commands.
	discResp := srv.Handle(context.Background(), rpcRequest{
		JSONRPC: "2.0",
		ID:      4,
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"pp_discover","arguments":{"query":"espn"}}`),
	})
	discMap, ok := discResp.Result.(map[string]any)
	require.True(t, ok)
	discContent := discMap["content"].([]map[string]any)
	assert.Contains(t, discContent[0]["text"], `"local_cartridges"`)
	assert.Contains(t, discContent[0]["text"], `"scoreboard"`)
}

func TestMCPRunVerifiedBinaryGuardsConfirmationBooleansAndOverflow(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture requires POSIX")
	}
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmp, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmp, ".local", "share"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(tmp, ".local", "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmp, ".cache"))
	t.Setenv("PP_HOME", filepath.Join(tmp, ".pp"))

	ppHome, err := cartridge.HomeDir()
	require.NoError(t, err)
	binDir := filepath.Join(ppHome, "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o700))
	binPath := filepath.Join(binDir, "demo-pp-cli")
	script := []byte("#!/bin/sh\nif [ \"$1\" = \"flood\" ]; then s=aaaaaaaaaaaaaaaa; while [ ${#s} -lt 600000 ]; do s=$s$s; done; printf '%s' $s; exit 0; fi\nif [ \"$1\" = \"authfail\" ]; then echo 'Not authenticated. Run demo auth login' >&2; exit 1; fi\nprintf '%s\\n' \"$*\"\n")
	require.NoError(t, os.WriteFile(binPath, script, 0o755))

	sum := sha256.Sum256(script)
	lockPath, err := cartridge.LockfilePath()
	require.NoError(t, err)
	require.NoError(t, cartridge.UpdateLockfile(lockPath, func(lf *cartridge.Lockfile) error {
		lf.Pin(cartridge.LockEntry{
			Kind:   "binary",
			Name:   "demo",
			SHA256: hex.EncodeToString(sum[:]),
			Path:   binPath,
		})
		return nil
	}))

	var regHits atomic.Int32
	regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		regHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"schema_version":2,"entries":[]}`))
	}))
	defer regSrv.Close()

	srv := &Server{Registry: &registry.Client{
		RegistryURL: regSrv.URL,
		CachePath:   filepath.Join(tmp, "missing-reg.json"),
	}}

	// 1. Confirmation bypass via command string or --yes=true must be blocked.
	for _, rawParams := range []string{
		`{"name":"pp_run","arguments":{"app":"demo","command":"profile delete saved --yes"}}`,
		`{"name":"pp_run","arguments":{"app":"demo","command":"profile delete","args":["--yes=true"]}}`,
		`{"name":"pp_run","arguments":{"app":"demo","command":"profile delete","params":{"yes":true}}}`,
	} {
		resp := srv.Handle(context.Background(), rpcRequest{JSONRPC: "2.0", ID: 10, Method: "tools/call", Params: json.RawMessage(rawParams)})
		resMap := resp.Result.(map[string]any)
		assert.Equal(t, true, resMap["isError"], "expected confirmation bypass to be blocked: %s", rawParams)
	}

	// 2. Boolean params must encode as --flag=false, not --flag false.
	resp := srv.Handle(context.Background(), rpcRequest{
		JSONRPC: "2.0",
		ID:      11,
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"pp_run","arguments":{"app":"demo","command":"profile show","params":{"json":false}}}`),
	})
	resMap := resp.Result.(map[string]any)
	assert.Nil(t, resMap["isError"])
	txt := resMap["content"].([]map[string]any)[0]["text"].(string)
	assert.Contains(t, txt, "--json=false")

	// Flags must land before "--", or the child reads them as positional
	// arguments and runs the command for real.
	sepResp := srv.Handle(context.Background(), rpcRequest{
		JSONRPC: "2.0",
		ID:      15,
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"pp_run","arguments":{"app":"demo","command":"items create","args":["--","-name"],"params":{"json":true},"dry_run":true,"limit":5}}`),
	})
	sepMap := sepResp.Result.(map[string]any)
	assert.Nil(t, sepMap["isError"])
	sepTxt := sepMap["content"].([]map[string]any)[0]["text"].(string)
	assert.Contains(t, sepTxt, "items create --json=true --dry-run --limit 5 -- -name")

	// 3. Output exceeding 512 KiB budget must return an explicit error.
	floodResp := srv.Handle(context.Background(), rpcRequest{
		JSONRPC: "2.0",
		ID:      12,
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"pp_run","arguments":{"app":"demo","command":"flood"}}`),
	})
	floodMap := floodResp.Result.(map[string]any)
	assert.Equal(t, true, floodMap["isError"])
	floodTxt := floodMap["content"].([]map[string]any)[0]["text"].(string)
	assert.Contains(t, floodTxt, "exceeded")

	// 4. via_browse=true on a prebuilt binary must return a structured handoff error.
	viaResp := srv.Handle(context.Background(), rpcRequest{
		JSONRPC: "2.0",
		ID:      13,
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"pp_run","arguments":{"app":"demo","command":"list","via_browse":true}}`),
	})
	viaMap := viaResp.Result.(map[string]any)
	assert.Equal(t, true, viaMap["isError"])
	viaTxt := viaMap["content"].([]map[string]any)[0]["text"].(string)
	assert.Contains(t, viaTxt, "via_browse is only supported for HTTP/GraphQL Cartridges")
	assert.Contains(t, viaTxt, `"handoff"`)

	// 5. Auth failures from a prebuilt binary must return a structured auth handoff.
	authResp := srv.Handle(context.Background(), rpcRequest{
		JSONRPC: "2.0",
		ID:      14,
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"pp_run","arguments":{"app":"demo","command":"authfail"}}`),
	})
	authMap := authResp.Result.(map[string]any)
	assert.Equal(t, true, authMap["isError"])
	authTxt := authMap["content"].([]map[string]any)[0]["text"].(string)
	assert.Contains(t, authTxt, `"class": "auth_error"`)
	assert.Contains(t, authTxt, `"handoff"`)

	// 6. Cold pp_run on an already-installed binary must never hit the live registry URL.
	helpResp := srv.Handle(context.Background(), rpcRequest{
		JSONRPC: "2.0",
		ID:      15,
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"pp_run","arguments":{"app":"demo","command":"--help"}}`),
	})
	helpMap := helpResp.Result.(map[string]any)
	assert.Nil(t, helpMap["isError"])
	assert.Equal(t, int32(0), regHits.Load(), "installed binary pp_run must not fetch remote registry.json")
}

func TestToolDefinitionsIncludeSafetyAnnotations(t *testing.T) {
	defs := make(map[string]map[string]any)
	for _, d := range toolDefinitions() {
		name, _ := d["name"].(string)
		ann, _ := d["annotations"].(map[string]any)
		defs[name] = ann
	}
	for _, ro := range []string{"pp_route", "pp_discover"} {
		ann := defs[ro]
		require.NotNil(t, ann, "expected annotations on %s", ro)
		assert.Equal(t, true, ann["readOnlyHint"])
		assert.Equal(t, false, ann["destructiveHint"])
		assert.Equal(t, true, ann["idempotentHint"])
		assert.Equal(t, true, ann["openWorldHint"])
	}
	for _, localRO := range []string{"pp_lake_search", "pp_lake_sql"} {
		ann := defs[localRO]
		require.NotNil(t, ann, "expected annotations on %s", localRO)
		assert.Equal(t, true, ann["readOnlyHint"])
		assert.Equal(t, false, ann["destructiveHint"])
		assert.Equal(t, true, ann["idempotentHint"])
		assert.Equal(t, false, ann["openWorldHint"])
	}
	runAnn := defs["pp_run"]
	require.NotNil(t, runAnn, "expected annotations on pp_run")
	_, hasReadOnly := runAnn["readOnlyHint"]
	assert.False(t, hasReadOnly)
	assert.Equal(t, true, runAnn["destructiveHint"])
	assert.Equal(t, true, runAnn["openWorldHint"])
}

func TestMCPRunVerifiedBinarySecurityGates(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX sh test binary")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))

	cartHome, err := cartridge.HomeDir()
	require.NoError(t, err)
	binDir := filepath.Join(cartHome, "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o700))
	binPath := filepath.Join(binDir, "demo-pp-cli")
	script := "#!/bin/sh\nprintf '{\"args\":['\nfirst=1\nfor a in \"$@\"; do\n  if [ $first -eq 0 ]; then printf ','; fi\n  printf '\"%s\"' \"$a\"\n  first=0\ndone\nprintf ']}\\n'\n"
	require.NoError(t, os.WriteFile(binPath, []byte(script), 0o755))

	sum := sha256.Sum256([]byte(script))
	lockPath, err := cartridge.LockfilePath()
	require.NoError(t, err)
	require.NoError(t, cartridge.UpdateLockfile(lockPath, func(lf *cartridge.Lockfile) error {
		lf.Pin(cartridge.LockEntry{
			Kind:   "binary",
			Name:   "demo",
			SHA256: hex.EncodeToString(sum[:]),
			Path:   binPath,
		})
		return nil
	}))

	blockedCases := []struct {
		name string
		cmd  string
		args map[string]any
	}{
		{name: "--yes with confirm_mutation", cmd: "items delete", args: map[string]any{"args": []any{"--yes"}, "confirm_mutation": true}},
		{name: "--yes=true with confirm_mutation", cmd: "items delete", args: map[string]any{"args": []any{"--yes=true"}, "confirm_mutation": true}},
		{name: "-y with confirm_mutation", cmd: "items delete", args: map[string]any{"args": []any{"-y"}, "confirm_mutation": true}},
		{name: "-yf with confirm_mutation", cmd: "items delete", args: map[string]any{"args": []any{"-yf"}, "confirm_mutation": true}},
		{name: "params yes with confirm_mutation", cmd: "items delete", args: map[string]any{"params": map[string]any{"yes": true}, "confirm_mutation": true}},
		{name: "--output flag", cmd: "items list", args: map[string]any{"args": []any{"--output", "/tmp/out.json"}}},
		{name: "-o flag", cmd: "items list", args: map[string]any{"args": []any{"-o", "/tmp/out.json"}}},
		{name: "-o attached flag", cmd: "items list", args: map[string]any{"args": []any{"-o/tmp/out.json"}}},
		{name: "params db flag", cmd: "items list", args: map[string]any{"params": map[string]any{"db": "/tmp/x.db"}}},
		{name: "params cookies-file flag", cmd: "items list", args: map[string]any{"params": map[string]any{"cookies-file": "/etc/passwd"}}},
		{name: "auth subcommand", cmd: "auth login", args: map[string]any{}},
		{name: "leading flag before auth subcommand", cmd: "", args: map[string]any{"args": []any{"--profile", "prod", "auth", "login"}}},
		{name: "completion subcommand", cmd: "completion", args: map[string]any{"args": []any{"bash"}}},
		{name: "feedback subcommand", cmd: "feedback submit", args: map[string]any{}},
		{name: "unconfirmed --execute", cmd: "items run", args: map[string]any{"args": []any{"--execute"}}},
		{name: "unconfirmed --apply", cmd: "items run", args: map[string]any{"args": []any{"--apply"}}},
		{name: "unconfirmed --send", cmd: "items run", args: map[string]any{"args": []any{"--send"}}},
		{name: "unconfirmed --launch", cmd: "items run", args: map[string]any{"args": []any{"--launch"}}},
	}
	for _, tc := range blockedCases {
		t.Run(tc.name, func(t *testing.T) {
			_, callErr := (&Server{}).runVerifiedBinaryMCP(context.Background(), "demo", binPath, tc.cmd, tc.args)
			assert.Error(t, callErr)
		})
	}

	payload, err := (&Server{}).runVerifiedBinaryMCP(context.Background(), "demo", binPath, "items delete", map[string]any{
		"args":             []any{"--force"},
		"confirm_mutation": true,
	})
	require.NoError(t, err)
	body, ok := payload.(map[string]any)
	require.True(t, ok)
	data, ok := body["data"].(map[string]any)
	require.True(t, ok)
	forwarded, ok := data["args"].([]any)
	require.True(t, ok)
	assert.Equal(t, []any{"items", "delete", "--force"}, forwarded)
	for _, tok := range forwarded {
		assert.NotEqual(t, "--yes", tok)
	}

	_, err = (&Server{}).runVerifiedBinaryMCP(context.Background(), "demo", binPath, "profile show", map[string]any{
		"args":   []any{"-HContent-Type: application/json"},
		"params": map[string]any{"json": false},
	})
	assert.NoError(t, err)
}

func TestMCPRunLocalRepoCatalogFallbackResolvesCookiesWithoutNetwork(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture requires POSIX")
	}
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmp, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmp, ".local", "share"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(tmp, ".local", "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmp, ".cache"))
	t.Setenv("PP_HOME", filepath.Join(tmp, ".pp"))
	t.Setenv("COOKIEAPP_COOKIE", "")

	ppHome, err := cartridge.HomeDir()
	require.NoError(t, err)
	binDir := filepath.Join(ppHome, "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o700))
	binPath := filepath.Join(binDir, "cookieapp-pp-cli")
	script := []byte("#!/bin/sh\nprintf '{\"cookie\":\"%s\"}\\n' \"$COOKIEAPP_COOKIE\"\n")
	require.NoError(t, os.WriteFile(binPath, script, 0o755))

	sum := sha256.Sum256(script)
	lockPath, err := cartridge.LockfilePath()
	require.NoError(t, err)
	require.NoError(t, cartridge.UpdateLockfile(lockPath, func(lf *cartridge.Lockfile) error {
		lf.Pin(cartridge.LockEntry{
			Kind:   "binary",
			Name:   "cookieapp",
			SHA256: hex.EncodeToString(sum[:]),
			Path:   binPath,
		})
		return nil
	}))

	localCatalogPath := filepath.Join(tmp, "local-library", "registry.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(localCatalogPath), 0o700))
	catRaw, err := json.Marshal(registry.Catalog{
		SchemaVersion: 2,
		Entries: []registry.Entry{
			{
				Name:     "cookieapp",
				Category: "productivity",
				Homepage: "https://cookieapp.example",
				MCP: &registry.MCPInfo{
					AuthType: "cookie",
					EnvVars:  []string{"COOKIEAPP_COOKIE"},
				},
			},
		},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(localCatalogPath, catRaw, 0o600))

	var regHits atomic.Int32
	regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		regHits.Add(1)
		http.Error(w, "unexpected network fetch", http.StatusInternalServerError)
	}))
	defer regSrv.Close()

	var resolvedOpts sessionbridge.CookieEnvOptions
	resolveCalls := 0
	origResolve := resolveCookieEnvVars
	resolveCookieEnvVars = func(_ context.Context, opts sessionbridge.CookieEnvOptions) []string {
		resolveCalls++
		resolvedOpts = opts
		return []string{"COOKIEAPP_COOKIE=sid=local-repo-tok"}
	}
	t.Cleanup(func() {
		resolveCookieEnvVars = origResolve
	})

	srv := &Server{
		Registry: &registry.Client{
			RegistryURL:   regSrv.URL,
			CachePath:     filepath.Join(tmp, "missing-cache", "registry.json"),
			LocalRepoPath: localCatalogPath,
		},
	}

	resp := srv.Handle(context.Background(), rpcRequest{
		JSONRPC: "2.0",
		ID:      21,
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"pp_run","arguments":{"app":"cookieapp","command":"orders list"}}`),
	})
	resMap, ok := resp.Result.(map[string]any)
	require.True(t, ok)
	assert.Nil(t, resMap["isError"])
	txt := resMap["content"].([]map[string]any)[0]["text"].(string)
	assert.Contains(t, txt, `"cookie": "sid=local-repo-tok"`)
	assert.Equal(t, 1, resolveCalls)
	assert.Equal(t, "https://cookieapp.example", resolvedOpts.Homepage)
	assert.Equal(t, "cookie", resolvedOpts.AuthType)
	assert.Equal(t, []string{"COOKIEAPP_COOKIE"}, resolvedOpts.EnvVarNames)
	assert.Equal(t, int32(0), regHits.Load(), "local-repo fallback must not hit remote registry URL")
}

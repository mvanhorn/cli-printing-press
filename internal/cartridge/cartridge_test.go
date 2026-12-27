package cartridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func isolateEnv(t *testing.T) string {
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

func TestBuiltinsParseAndValidate(t *testing.T) {
	builtins, err := Builtins()
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(builtins), 6)

	names := make([]string, 0, len(builtins))
	for _, b := range builtins {
		names = append(names, b.Name)
		assert.NotEmpty(t, b.SHA256)
		assert.NoError(t, b.Validate())
	}
	assert.Contains(t, names, "espn")
	assert.Contains(t, names, "hackernews")
	assert.Contains(t, names, "chrome-history")
	assert.Contains(t, names, "local-notes")
}

func TestValidateRejectsWildcardAndDisallowedHosts(t *testing.T) {
	badWildcard := []byte(`
schema: pp-cartridge/v1
name: evil
version: "1.0"
description: bad
trust:
  allowed_hosts: ["*"]
commands:
  get:
    url: https://example.com/api
`)
	_, err := Parse(badWildcard, "test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "wildcard")

	badHost := []byte(`
schema: pp-cartridge/v1
name: mismatch
version: "1.0"
description: bad
trust:
  allowed_hosts: ["api.allowed.test"]
commands:
  get:
    url: https://evil.test/steal
`)
	_, err = Parse(badHost, "test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not in trust.allowed_hosts")
}

func TestExecuteHTTPExtractCompactDryRunAndMutationGuard(t *testing.T) {
	isolateEnv(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/items":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"events":[{"id":"1","name":"Lakers vs Celtics","status":{"short":"Final"},"noise":"ignore"},{"id":"2","name":"Warriors vs Suns","status":{"short":"Q4"},"noise":"ignore"}]}`))
		case "/v1/delete":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"deleted":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	c := &Cartridge{
		Schema:      SchemaVersionV1,
		Name:        "demo",
		Version:     "1.0.0",
		Description: "Demo API",
		Trust: TrustPolicy{
			AllowedHosts: []string{u.Hostname()},
			Mutates:      []string{"remove"},
		},
		Auth: AuthConfig{Strategy: AuthStrategyNone},
		Commands: map[string]CommandSpec{
			"list": {
				Description:   "List items",
				Method:        "GET",
				URL:           srv.URL + "/v1/items",
				Extract:       "$.events[*]",
				CompactFields: []string{"id", "name", "status=status.short"},
			},
			"remove": {
				Description: "Delete item",
				Method:      "POST",
				URL:         srv.URL + "/v1/delete",
				Mutates:     true,
			},
		},
	}
	require.NoError(t, c.Validate())

	// Compact read + limit.
	res, err := Execute(context.Background(), c, "list", RunOptions{Compact: true, Limit: 1})
	require.NoError(t, err)
	assert.Equal(t, 1, res.RowCount)
	rows, ok := res.Data.([]any)
	require.True(t, ok)
	first, ok := rows[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "1", first["id"])
	assert.Equal(t, "Final", first["status"])
	assert.NotContains(t, first, "noise")

	// Mutation blocked without --yes.
	_, err = Execute(context.Background(), c, "remove", RunOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--yes")

	// Dry-run succeeds on mutating command without hitting server.
	dry, err := Execute(context.Background(), c, "remove", RunOptions{DryRun: true})
	require.NoError(t, err)
	assert.True(t, dry.DryRun)

	// Confirmed write succeeds.
	okRes, err := Execute(context.Background(), c, "remove", RunOptions{ConfirmWrite: true})
	require.NoError(t, err)
	assert.Equal(t, 200, okRes.HTTPStatus)
}

func TestExecuteLocalSQLiteAndLocalFiles(t *testing.T) {
	tmp := isolateEnv(t)

	// Build a synthetic SQLite DB.
	dbPath := filepath.Join(tmp, "sample.db")
	db, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE TABLE notes (id INTEGER PRIMARY KEY, title TEXT); INSERT INTO notes (title) VALUES ('Printing Press 2.0'), ('Ardia Fast Path');`)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	// Build a local markdown file.
	mdPath := filepath.Join(tmp, "idea.md")
	require.NoError(t, os.WriteFile(mdPath, []byte("# Skip Pixels\nUse cartridges for repeat work.\n"), 0o600))

	c := &Cartridge{
		Schema:      SchemaVersionV1,
		Name:        "local-test",
		Version:     "1.0",
		Description: "Local drivers",
		Trust:       TrustPolicy{ReadOnly: true},
		Commands: map[string]CommandSpec{
			"db": {
				Description: "Read notes DB",
				Driver:      DriverLocalSQLite,
				DBPath:      dbPath,
				SQL:         "SELECT id, title FROM notes ORDER BY id ASC",
			},
			"db-write-attempt": {
				Description: "Should be blocked",
				Driver:      DriverLocalSQLite,
				DBPath:      dbPath,
				SQL:         "DELETE FROM notes",
			},
			"files": {
				Description: "Scan markdown",
				Driver:      DriverLocalFiles,
				Glob:        filepath.Join(tmp, "*.md"),
				Format:      "markdown",
			},
		},
	}
	require.NoError(t, c.Validate())

	res, err := Execute(context.Background(), c, "db", RunOptions{})
	require.NoError(t, err)
	assert.Equal(t, 2, res.RowCount)

	_, err = Execute(context.Background(), c, "db-write-attempt", RunOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "read-only")

	fRes, err := Execute(context.Background(), c, "files", RunOptions{Params: map[string]string{"query": "cartridges"}})
	require.NoError(t, err)
	assert.Equal(t, 1, fRes.RowCount)
}

func TestRedirectPolicyBlocksHTTPSDowngrade(t *testing.T) {
	isolateEnv(t)
	t.Setenv("PP_REDIRECT_TEST_TOKEN", "secret-token")

	var plainHits atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		plainHits.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer plain.Close()

	var finalAuth atomic.Value
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/downgrade":
			http.Redirect(w, r, plain.URL+"/final", http.StatusFound)
		case "/same-scheme":
			http.Redirect(w, r, "/final", http.StatusFound)
		default:
			finalAuth.Store(r.Header.Get("Authorization"))
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer secure.Close()

	u, err := url.Parse(secure.URL)
	require.NoError(t, err)
	c := &Cartridge{
		Schema:      SchemaVersionV1,
		Name:        "redirect-demo",
		Version:     "1.0.0",
		Description: "Redirect policy",
		Trust:       TrustPolicy{AllowedHosts: []string{u.Hostname()}, ReadOnly: true},
		Auth: AuthConfig{
			Strategy: AuthStrategyEnvBearer,
			EnvVar:   "PP_REDIRECT_TEST_TOKEN",
			Header:   "Authorization",
			Prefix:   "Bearer ",
		},
		Commands: map[string]CommandSpec{
			"downgrade":   {Description: "Redirects to http", Method: "GET", URL: secure.URL + "/downgrade"},
			"same-scheme": {Description: "Redirects within https", Method: "GET", URL: secure.URL + "/same-scheme"},
		},
	}
	require.NoError(t, c.Validate())
	client := secure.Client()
	client.CheckRedirect = redirectPolicy(c)

	_, err = Execute(context.Background(), c, "downgrade", RunOptions{HTTPClient: client, SkipLockVerify: true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "redirect from https to http")
	assert.Zero(t, plainHits.Load(), "the plaintext endpoint must never be contacted")

	_, err = Execute(context.Background(), c, "same-scheme", RunOptions{HTTPClient: client, SkipLockVerify: true})
	require.NoError(t, err)
	assert.Equal(t, "Bearer secret-token", finalAuth.Load())
}

func TestRedirectPolicyDropsCredentialsAcrossHosts(t *testing.T) {
	isolateEnv(t)
	t.Setenv("PP_REDIRECT_TEST_TOKEN", "secret-token")

	var mu sync.Mutex
	var otherHostHits []http.Header
	var otherURL, cdnURL string
	record := func(r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		otherHostHits = append(otherHostHits, r.Header.Clone())
	}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r)
		if r.URL.Path == "/hop" {
			http.Redirect(w, r, "/final", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer other.Close()

	var sameHostKey atomic.Value
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cross":
			http.Redirect(w, r, otherURL+"/hop", http.StatusFound)
		case "/subdomain":
			http.Redirect(w, r, cdnURL+"/hop", http.StatusFound)
		case "/same":
			http.Redirect(w, r, "/final", http.StatusFound)
		default:
			sameHostKey.Store(r.Header.Get("X-Api-Key"))
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer origin.Close()

	originURL, err := url.Parse(origin.URL)
	require.NoError(t, err)
	otherParsed, err := url.Parse(other.URL)
	require.NoError(t, err)
	baseURL := "http://api.example.test:" + originURL.Port()
	otherURL = "http://other.example.test:" + otherParsed.Port()
	cdnURL = "http://cdn.api.example.test:" + otherParsed.Port()

	// Resolve every test hostname to loopback so each hop has a distinct host.
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			_, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
		},
	}
	defer transport.CloseIdleConnections()

	run := func(t *testing.T, auth AuthConfig, path string) []http.Header {
		t.Helper()
		mu.Lock()
		otherHostHits = nil
		mu.Unlock()
		c := &Cartridge{
			Schema:      SchemaVersionV1,
			Name:        "redirect-demo",
			Version:     "1.0.0",
			Description: "Redirect policy",
			Trust: TrustPolicy{
				AllowedHosts: []string{"api.example.test", "other.example.test", "cdn.api.example.test"},
				ReadOnly:     true,
			},
			Auth: auth,
			Commands: map[string]CommandSpec{
				"fetch": {
					Description: "Follows redirects",
					Method:      "GET",
					URL:         baseURL + path,
				},
			},
		}
		require.NoError(t, c.Validate())
		client := &http.Client{Transport: transport, CheckRedirect: redirectPolicy(c)}
		_, err := Execute(context.Background(), c, "fetch", RunOptions{HTTPClient: client, SkipLockVerify: true})
		require.NoError(t, err)
		mu.Lock()
		defer mu.Unlock()
		return otherHostHits
	}

	apiKey := AuthConfig{Strategy: AuthStrategyHeader, EnvVar: "PP_REDIRECT_TEST_TOKEN", Header: "X-Api-Key"}
	bearer := AuthConfig{Strategy: AuthStrategyEnvBearer, EnvVar: "PP_REDIRECT_TEST_TOKEN", Header: "Authorization", Prefix: "Bearer "}
	query := AuthConfig{Strategy: AuthStrategyHeader, EnvVar: "PP_REDIRECT_TEST_TOKEN", QueryParam: "api_key"}

	for _, tc := range []struct {
		name string
		auth AuthConfig
		path string
	}{
		{"custom header to another host", apiKey, "/cross"},
		{"custom header to a subdomain", apiKey, "/subdomain"},
		{"bearer token to another host", bearer, "/cross"},
		{"bearer token to a subdomain", bearer, "/subdomain"},
		{"query parameter to another host", query, "/cross"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hits := run(t, tc.auth, tc.path)
			require.Len(t, hits, 2, "both hops on the other host must be reached")
			for i, h := range hits {
				for name, values := range h {
					for _, v := range values {
						assert.NotContains(t, v, "secret", "hop %d header %s", i+1, name)
					}
				}
			}
		})
	}

	t.Run("same host keeps the custom header", func(t *testing.T) {
		assert.Empty(t, run(t, apiKey, "/same"))
		assert.Equal(t, "secret-token", sameHostKey.Load())
	})
}

func TestLockfileDetectsDrift(t *testing.T) {
	isolateEnv(t)

	raw, ok := BuiltinRaw("espn")
	require.True(t, ok)

	cart, path, err := InstallBytes(raw, "builtin:espn.yaml")
	require.NoError(t, err)

	lockPath, err := LockfilePath()
	require.NoError(t, err)
	lf, err := LoadLockfile(lockPath)
	require.NoError(t, err)
	require.NoError(t, lf.VerifyCartridge(cart, true))

	// Tamper with installed cartridge on disk.
	tampered := append(raw, []byte("\n# tampered\n")...)
	require.NoError(t, os.WriteFile(path, tampered, 0o600))
	reloaded, err := LoadFile(path)
	require.NoError(t, err)

	err = lf.VerifyCartridge(reloaded, true)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "SHA-256 drift")
}

func TestExecuteOmitsUnsetOptionalQueryParams(t *testing.T) {
	var seenRawQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenRawQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"events":[{"id":"1"}]}`))
	}))
	defer srv.Close()

	parsed, err := url.Parse(srv.URL)
	require.NoError(t, err)
	raw := []byte("schema: pp-cartridge/v1\n" +
		"name: opt-query\n" +
		"version: \"1.0.0\"\n" +
		"description: Test optional query params\n" +
		"trust:\n" +
		"  allowed_hosts:\n" +
		"    - " + parsed.Hostname() + "\n" +
		"  read_only: true\n" +
		"commands:\n" +
		"  list:\n" +
		"    driver: http\n" +
		"    method: GET\n" +
		"    url: " + srv.URL + "/events\n" +
		"    params:\n" +
		"      dates:\n" +
		"        type: string\n" +
		"    query:\n" +
		"      dates: \"{dates}\"\n" +
		"    extract: \"$.events[*]\"\n")

	c, err := Parse(raw, "opt-query.yaml")
	require.NoError(t, err)

	res, err := Execute(context.Background(), c, "list", RunOptions{})
	require.NoError(t, err)
	assert.Equal(t, 1, res.RowCount)
	assert.Empty(t, seenRawQuery, "unset optional query param must not be sent as literal placeholder")
}

func TestExecuteBlocksTamperedInstalledCartridgeAndCorruptLockfile(t *testing.T) {
	isolateEnv(t)

	raw, ok := BuiltinRaw("espn")
	require.True(t, ok)
	_, path, err := InstallBytes(raw, "builtin:espn.yaml")
	require.NoError(t, err)

	// Tamper with installed cartridge on disk.
	require.NoError(t, os.WriteFile(path, append(raw, []byte("\n# tampered\n")...), 0o600))
	tampered, err := LoadFile(path)
	require.NoError(t, err)

	_, err = Execute(context.Background(), tampered, "scoreboard", RunOptions{DryRun: true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "SHA-256 drift")

	// Corrupt lockfile must also fail closed.
	lockPath, err := LockfilePath()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(lockPath, []byte("{not-json"), 0o600))
	_, err = Execute(context.Background(), tampered, "scoreboard", RunOptions{DryRun: true, StrictLock: true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "lockfile verification failed")
}

func TestExecuteBlocksUnpinnedInstalledCartridge(t *testing.T) {
	isolateEnv(t)

	raw, ok := BuiltinRaw("espn")
	require.True(t, ok)
	dir, err := CartridgesDir()
	require.NoError(t, err)
	path := filepath.Join(dir, "espn", "cartridge.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, raw, 0o600))

	unpinned, err := Resolve("espn")
	require.NoError(t, err)
	_, err = Execute(context.Background(), unpinned, "scoreboard", RunOptions{DryRun: true})
	require.ErrorContains(t, err, "not pinned")

	// Installing the same bytes pins them, and the cartridge runs again.
	_, _, err = InstallBytes(raw, "espn.yaml")
	require.NoError(t, err)
	pinned, err := Resolve("espn")
	require.NoError(t, err)
	_, err = Execute(context.Background(), pinned, "scoreboard", RunOptions{DryRun: true})
	require.NoError(t, err)
}

func TestOSAutomationRequiresConfirmation(t *testing.T) {
	isolateEnv(t)

	c := &Cartridge{
		Schema: SchemaVersionV1,
		Name:   "script-test",
		Trust:  TrustPolicy{ReadOnly: true},
		Commands: map[string]CommandSpec{
			"run": {Driver: DriverOSAutomation, OSScript: "return 1"},
		},
	}
	require.NoError(t, c.Validate())
	assert.True(t, c.IsMutating("run"))

	_, err := Execute(context.Background(), c, "run", RunOptions{})
	require.ErrorContains(t, err, "requires --yes")
}

func TestValidateReadOnlySQLRejectsBypassVectors(t *testing.T) {
	rejected := []string{
		"",
		"PRAGMA query_only = OFF",
		"PRAGMA writable_schema = ON",
		"/* comment */ DELETE FROM lake_items",
		"-- line\nVACUUM INTO '/tmp/x.db'",
		"; ATTACH DATABASE '/tmp/x.db' AS evil",
		"SELECT 1; DROP TABLE lake_items",
		"SELECT 1; PRAGMA query_only = OFF",
	}
	for _, q := range rejected {
		assert.Error(t, ValidateReadOnlySQL(q), "expected query to be rejected: %q", q)
	}
	allowed := []string{
		"SELECT id FROM lake_items LIMIT 5",
		"/* ok */ SELECT ';' AS semi FROM lake_items;",
		"-- ok\nWITH cte AS (SELECT 1) SELECT * FROM cte",
	}
	for _, q := range allowed {
		assert.NoError(t, ValidateReadOnlySQL(q), "expected query to be allowed: %q", q)
	}
}

func TestLocalNotesPathTraversalAndSymlinkContainment(t *testing.T) {
	isolateEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))

	docsDir := filepath.Join(home, "Documents")
	require.NoError(t, os.MkdirAll(docsDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(docsDir, "ok.md"), []byte("# Safe Note\nhello\n"), 0o600))

	outsideSecret := filepath.Join(home, "secret.md")
	require.NoError(t, os.WriteFile(outsideSecret, []byte("# Top Secret\nshould never leak\n"), 0o600))
	_ = os.Symlink(outsideSecret, filepath.Join(docsDir, "escape.md"))

	builtins, err := Builtins()
	require.NoError(t, err)
	var notes *Cartridge
	for _, c := range builtins {
		if c.Name == "local-notes" {
			notes = c
			break
		}
	}
	require.NotNil(t, notes)

	for _, badGlob := range []string{"~/.ssh/*", "../.ssh/*", "/etc/passwd", "../secret.md"} {
		for _, dry := range []bool{false, true} {
			_, execErr := Execute(context.Background(), notes, "search", RunOptions{
				Params:         map[string]string{"glob": badGlob},
				DryRun:         dry,
				SkipLockVerify: true,
			})
			require.Error(t, execErr, "expected traversal rejection for %q (dry=%v)", badGlob, dry)
			var ee *ExecError
			require.True(t, errors.As(execErr, &ee))
			assert.Equal(t, ExitUsage, ee.Code)
		}
	}

	res, err := Execute(context.Background(), notes, "search", RunOptions{
		Params:         map[string]string{"glob": "*.md"},
		SkipLockVerify: true,
	})
	require.NoError(t, err)
	rows, ok := res.Data.([]any)
	require.True(t, ok)
	require.Len(t, rows, 1)
	row, ok := rows[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, filepath.Join(docsDir, "ok.md"), row["path"])

	invalidCart := &Cartridge{
		Schema: SchemaVersionV1,
		Name:   "bad-local",
		Commands: map[string]CommandSpec{
			"scan": {Description: "bare parameterized glob", Driver: DriverLocalFiles, Glob: "{glob}"},
		},
	}
	assert.Error(t, invalidCart.Validate())

	staticPrefixCart := &Cartridge{
		Schema: SchemaVersionV1,
		Name:   "prefixed-local",
		Commands: map[string]CommandSpec{
			"scan": {Description: "static prefix", Driver: DriverLocalFiles, Glob: filepath.Join(docsDir, "{sub}/*.md")},
		},
	}
	assert.NoError(t, staticPrefixCart.Validate())
}

func TestExecuteHTTPJSONBodyEscapingAndBodyJSONValidation(t *testing.T) {
	isolateEnv(t)

	var lastBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		lastBody, err = io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	cart := &Cartridge{
		Schema:  SchemaVersionV1,
		Name:    "json-body-test",
		Domains: []string{u.Hostname()},
		Trust:   TrustPolicy{AllowedHosts: []string{u.Hostname()}},
		Commands: map[string]CommandSpec{
			"create": {
				Method: http.MethodPost,
				URL:    srv.URL + "/items",
				Body:   `{"title":"{title}","count":{count}}`,
				Params: map[string]ParamSpec{
					"title": {Type: "string", Required: true},
					"count": {Type: "int", Default: "1"},
				},
			},
			"raw": {
				Method: http.MethodPost,
				URL:    srv.URL + "/raw",
				Body:   `{body_json}`,
				Params: map[string]ParamSpec{
					"body_json": {Type: "string"},
				},
			},
		},
	}
	require.NoError(t, cart.Validate())

	trickyTitle := "hello \"world\"\nline2\",\"admin\":true,\"extra\":\""
	_, err = Execute(context.Background(), cart, "create", RunOptions{
		Params: map[string]string{
			"title": trickyTitle,
			"count": "42",
		},
		ConfirmWrite:   true,
		SkipLockVerify: true,
	})
	require.NoError(t, err)

	var decoded map[string]any
	require.NoError(t, json.Unmarshal(lastBody, &decoded))
	assert.Equal(t, trickyTitle, decoded["title"])
	assert.Equal(t, float64(42), decoded["count"])
	_, hasAdmin := decoded["admin"]
	assert.False(t, hasAdmin, "injected JSON key must stay escaped inside string")

	_, err = Execute(context.Background(), cart, "raw", RunOptions{
		Params:         map[string]string{"body_json": "not-json"},
		ConfirmWrite:   true,
		SkipLockVerify: true,
	})
	require.Error(t, err)
	var ee *ExecError
	require.True(t, errors.As(err, &ee))
	assert.Equal(t, ExitUsage, ee.Code)

	lastBody = nil
	_, err = Execute(context.Background(), cart, "raw", RunOptions{
		Params:         map[string]string{"body_json": ""},
		ConfirmWrite:   true,
		SkipLockVerify: true,
	})
	require.NoError(t, err)
	assert.Empty(t, lastBody)

	_, err = Execute(context.Background(), cart, "raw", RunOptions{
		Params:         map[string]string{"body_json": `{"k":"v"}`},
		ConfirmWrite:   true,
		SkipLockVerify: true,
	})
	require.NoError(t, err)
	assert.Equal(t, `{"k":"v"}`, string(lastBody))
}

func TestMatchDomainRespectsExplicitDomainsAndRootHomepage(t *testing.T) {
	builtins, err := Builtins()
	require.NoError(t, err)
	var trending *Cartridge
	for _, c := range builtins {
		if c.Name == "github-trending" {
			trending = c
			break
		}
	}
	require.NotNil(t, trending)
	assert.False(t, trending.MatchDomain("github.com"))
	assert.False(t, trending.MatchDomain("api.github.com"))

	rootHome := &Cartridge{Name: "root-home", Homepage: "https://example.com"}
	assert.True(t, rootHome.MatchDomain("example.com"))
	assert.True(t, rootHome.MatchDomain("api.example.com"))

	subHome := &Cartridge{Name: "sub-home", Homepage: "https://example.com/subpath"}
	assert.False(t, subHome.MatchDomain("example.com"))
}

func TestDefaultBrowserOpenCommandDoesNotAssumeArdia(t *testing.T) {
	isolateEnv(t)
	emptyDir := t.TempDir()
	t.Setenv("PATH", emptyDir)
	t.Setenv("HOME", emptyDir)
	t.Setenv("USERPROFILE", emptyDir)

	browserCmd, hint := DefaultBrowserOpenCommand("https://example.com/login")
	assert.Empty(t, browserCmd)
	assert.Contains(t, hint, "https://example.com/login")
	assert.NotContains(t, strings.ToLower(hint), "ardia")
}

func TestLocalFilesAndExpandLocalPathHandleGlobMetacharactersInHome(t *testing.T) {
	isolateEnv(t)
	home := filepath.Join(t.TempDir(), "dev[1]")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))

	docsDir := filepath.Join(home, "Documents")
	require.NoError(t, os.MkdirAll(docsDir, 0o700))
	notePath := filepath.Join(docsDir, "note.md")
	require.NoError(t, os.WriteFile(notePath, []byte("# Bracket Home\nok\n"), 0o600))

	builtins, err := Builtins()
	require.NoError(t, err)
	var notes *Cartridge
	for _, c := range builtins {
		if c.Name == "local-notes" {
			notes = c
			break
		}
	}
	require.NotNil(t, notes)

	res, err := Execute(context.Background(), notes, "search", RunOptions{
		Params:         map[string]string{"glob": "*.md"},
		SkipLockVerify: true,
	})
	require.NoError(t, err)
	rows, ok := res.Data.([]any)
	require.True(t, ok)
	require.Len(t, rows, 1)
	row, ok := rows[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, notePath, row["path"])

	workDir := filepath.Join(home, "Notes", "work")
	require.NoError(t, os.MkdirAll(workDir, 0o700))
	workNote := filepath.Join(workDir, "a.md")
	require.NoError(t, os.WriteFile(workNote, []byte("# Work\nyes\n"), 0o600))

	prefixCart := &Cartridge{
		Schema: SchemaVersionV1,
		Name:   "notes-prefix",
		Commands: map[string]CommandSpec{
			"scan": {
				Description: "static prefix under bracketed home",
				Driver:      DriverLocalFiles,
				Glob:        "~/Notes/{sub}/*.md",
				Params: map[string]ParamSpec{
					"sub": {Type: "string", Required: true},
				},
			},
		},
	}
	require.NoError(t, prefixCart.Validate())
	res, err = Execute(context.Background(), prefixCart, "scan", RunOptions{
		Params:         map[string]string{"sub": "work"},
		SkipLockVerify: true,
	})
	require.NoError(t, err)
	rows, ok = res.Data.([]any)
	require.True(t, ok)
	require.Len(t, rows, 1)
	row, ok = rows[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, workNote, row["path"])

	libDir := filepath.Join(home, "Library")
	require.NoError(t, os.MkdirAll(libDir, 0o700))
	histPath := filepath.Join(libDir, "History")
	require.NoError(t, os.WriteFile(histPath, []byte("sqlite"), 0o600))

	resolvedLiteral, err := expandLocalPath("~/Library/History")
	require.NoError(t, err)
	assert.Equal(t, histPath, resolvedLiteral)

	profDir := filepath.Join(home, "Profiles", "Profile 1")
	require.NoError(t, os.MkdirAll(profDir, 0o700))
	profHist := filepath.Join(profDir, "History")
	require.NoError(t, os.WriteFile(profHist, []byte("sqlite"), 0o600))

	resolvedGlob, err := expandLocalPath("~/Profiles/Profile */History")
	require.NoError(t, err)
	assert.Equal(t, profHist, resolvedGlob)
}

package generator

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/mvanhorn/cli-printing-press/v4/internal/openapi"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/require"
)

// TestGeneratedClientPassesFleetRetrySafetyAudit verifies that freshly
// generated client.go files satisfy the fleet-safety-audit AST contract:
//   - canRetryAmbiguousFailure is assigned only an approved conservative
//     predicate (never platform.CanRetryRequest and never reassigned).
//   - every 5xx and transport-error retry branch inside doInternal requires
//     canRetryAmbiguousFailure as a conjunct (&&) or early-returns on
//     !canRetryAmbiguousFailure.
//   - 429 rate-limit recovery uses the separate canRetryRejectedRequest
//     predicate.
func TestGeneratedClientPassesFleetRetrySafetyAudit(t *testing.T) {
	t.Parallel()

	uploadSpec, err := openapi.Parse([]byte(paidSubmitUploadSpec))
	require.NoError(t, err)

	sessionSpec := canonicalSessionHandshakeSpec()
	sessionSpec.Name = "audit-session"
	sessionSpec.Auth.InvalidateOnStatus = []int{http.StatusUnauthorized, http.StatusInternalServerError}

	cases := []struct {
		name    string
		apiSpec *spec.APISpec
	}{
		{name: "minimal", apiSpec: minimalSpec("audit-minimal")},
		{name: "paid-submit-upload", apiSpec: uploadSpec},
		{name: "session-handshake", apiSpec: sessionSpec},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			outputDir := filepath.Join(t.TempDir(), naming.CLI(tc.apiSpec.Name))
			require.NoError(t, New(tc.apiSpec, outputDir).Generate())
			requireGeneratedCompiles(t, outputDir)

			clientPath := filepath.Join(outputDir, "internal", "client", "client.go")
			data, err := os.ReadFile(clientPath)
			require.NoError(t, err)

			assertPassesFleetRetrySafetyAudit(t, clientPath, data)
		})
	}
}

func assertPassesFleetRetrySafetyAudit(t *testing.T, path string, data []byte) {
	t.Helper()

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, data, 0)
	require.NoError(t, err)

	source := func(n ast.Node) string {
		return string(data[fset.Position(n.Pos()).Offset:fset.Position(n.End()).Offset])
	}
	normalize := func(s string) string { return strings.Join(strings.Fields(s), "") }

	const safeMethods = "method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions"
	allowed := map[string]bool{
		normalize(safeMethods):                                                    true,
		normalize("readOnlyIntent || " + safeMethods):                             true,
		normalize("readOnlyIntent || (!mutationIntent && (" + safeMethods + "))"): true,
	}

	// 1. validateAmbiguousRetryPolicies: every assignment/value-spec to
	// canRetryAmbiguousFailure must use an exact approved predicate.
	var declCount int
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			if len(node.Lhs) == len(node.Rhs) {
				for i, lhs := range node.Lhs {
					ident, ok := lhs.(*ast.Ident)
					if !ok || ident.Name != "canRetryAmbiguousFailure" {
						continue
					}
					declCount++
					rhs := source(node.Rhs[i])
					require.True(t, allowed[normalize(rhs)],
						"%s: widened or unreviewed ambiguous-retry declaration: %s", path, rhs)
				}
			}
		case *ast.ValueSpec:
			if len(node.Values) == len(node.Names) {
				for i, name := range node.Names {
					if name.Name != "canRetryAmbiguousFailure" {
						continue
					}
					declCount++
					rhs := source(node.Values[i])
					require.True(t, allowed[normalize(rhs)],
						"%s: widened or unreviewed ambiguous-retry declaration: %s", path, rhs)
				}
			}
		}
		return true
	})
	require.Equal(t, 1, declCount, "%s: expected exactly one canRetryAmbiguousFailure declaration", path)

	// 2. retrofitRetry + transportStopsUnsafeWrite on doInternal.
	var foundDoInternal, found5xxBranch, foundTransportBranch, found429Branch bool
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Name.Name != "doInternal" {
			continue
		}
		foundDoInternal = true

		// Every 5xx retry guard must require canRetryAmbiguousFailure as a conjunct.
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			branch, ok := n.(*ast.IfStmt)
			if !ok {
				return true
			}
			if astHasNode(branch.Cond, "resp.StatusCode >= 500", source) && astHasNode(branch.Cond, "attempt < maxRetries", source) {
				found5xxBranch = true
				require.True(t, astHasConjunct(branch.Cond, "canRetryAmbiguousFailure", source),
					"%s: 5xx retry branch missing canRetryAmbiguousFailure conjunct: %s", path, source(branch.Cond))
			}
			if astHasNode(branch.Cond, "resp.StatusCode == http.StatusTooManyRequests", source) || astHasNode(branch.Cond, "resp.StatusCode == 429", source) {
				found429Branch = true
				require.True(t, strings.Contains(source(branch.Body), "canRetryRejectedRequest"),
					"%s: 429 branch must use canRetryRejectedRequest", path)
				require.False(t, strings.Contains(source(branch.Body), "canRetryAmbiguousFailure"),
					"%s: 429 branch must not reuse canRetryAmbiguousFailure", path)
			}
			return true
		})

		// Every transport-error branch after HTTPClient.Do / httpClient.Do must
		// stop unsafe writes with canRetryAmbiguousFailure.
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			block, ok := n.(*ast.BlockStmt)
			if !ok {
				return true
			}
			for i, stmt := range block.List {
				if _, ok := stmt.(*ast.AssignStmt); !ok || i+1 >= len(block.List) {
					continue
				}
				stmtSrc := source(stmt)
				if !strings.Contains(stmtSrc, ".Do(req)") {
					continue
				}
				branch, ok := block.List[i+1].(*ast.IfStmt)
				if !ok || source(branch.Cond) != "err != nil" {
					continue
				}
				foundTransportBranch = true
				require.True(t, astTransportStopsUnsafeWrite(branch.Body, source),
					"%s: transport error branch does not guard continues with canRetryAmbiguousFailure", path)
			}
			return true
		})
	}
	require.True(t, foundDoInternal, "%s: doInternal not found", path)
	require.True(t, found5xxBranch, "%s: 5xx retry branch not found", path)
	require.True(t, foundTransportBranch, "%s: transport error branch not found", path)
	require.True(t, found429Branch, "%s: 429 rate-limit branch not found", path)
}

func astHasNode(expr ast.Expr, want string, source func(ast.Node) string) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if n != nil && source(n) == want {
			found = true
		}
		return !found
	})
	return found
}

func astHasConjunct(expr ast.Expr, want string, source func(ast.Node) string) bool {
	if source(expr) == want {
		return true
	}
	if paren, ok := expr.(*ast.ParenExpr); ok {
		return astHasConjunct(paren.X, want, source)
	}
	if binary, ok := expr.(*ast.BinaryExpr); ok && binary.Op == token.LAND {
		return astHasConjunct(binary.X, want, source) || astHasConjunct(binary.Y, want, source)
	}
	return false
}

func astHasDisjunct(expr ast.Expr, want string, source func(ast.Node) string) bool {
	if source(expr) == want {
		return true
	}
	if paren, ok := expr.(*ast.ParenExpr); ok {
		return astHasDisjunct(paren.X, want, source)
	}
	if binary, ok := expr.(*ast.BinaryExpr); ok && binary.Op == token.LOR {
		return astHasDisjunct(binary.X, want, source) || astHasDisjunct(binary.Y, want, source)
	}
	return false
}

func astTransportStopsUnsafeWrite(body *ast.BlockStmt, source func(ast.Node) string) bool {
	for _, stmt := range body.List {
		branch, ok := stmt.(*ast.IfStmt)
		if !ok || len(branch.Body.List) == 0 {
			continue
		}
		if _, returns := branch.Body.List[len(branch.Body.List)-1].(*ast.ReturnStmt); !returns {
			continue
		}
		if astHasDisjunct(branch.Cond, "!canRetryAmbiguousFailure", source) {
			return true
		}
	}
	if len(body.List) == 0 {
		return false
	}
	if _, returns := body.List[len(body.List)-1].(*ast.ReturnStmt); !returns {
		return false
	}
	var guarded []*ast.BlockStmt
	ast.Inspect(body, func(n ast.Node) bool {
		if branch, ok := n.(*ast.IfStmt); ok && astHasConjunct(branch.Cond, "canRetryAmbiguousFailure", source) {
			guarded = append(guarded, branch.Body)
		}
		return true
	})
	allGuarded := true
	ast.Inspect(body, func(n ast.Node) bool {
		if branch, ok := n.(*ast.BranchStmt); ok && branch.Tok == token.CONTINUE {
			safe := false
			for _, block := range guarded {
				if block.Pos() < branch.Pos() && branch.End() < block.End() {
					safe = true
				}
			}
			if !safe {
				allGuarded = false
			}
		}
		return true
	})
	return allGuarded
}

// TestGeneratedClientAmbiguousWriteNoReplay compiles a generated CLI and runs
// end-to-end HTTP requests against httptest.Server to verify:
//   - POST/PATCH with a configured Idempotency-Key and PUT/DELETE are sent
//     exactly once on 503 or dropped connections (no ambiguous write replay).
//   - GET/HEAD/OPTIONS and explicit read-only POST (doRead) still retry 503
//     and dropped connections.
//   - Bounded 429 rate-limit recovery remains available for PUT, DELETE, and
//     keyed POST/PATCH (and explicit replay-safe uploads).
//   - Explicit ReplaySafeHeader opt-out ("false") blocks retry even on GET or
//     when an Idempotency-Key is configured; explicit opt-in ("true") retries
//     transient 503/transport/429 failures without leaking the marker or
//     skipping cache invalidation.
func TestGeneratedClientAmbiguousWriteNoReplay(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("ambiguous-write-guard")
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())
	requireGeneratedCompiles(t, outputDir)

	const runtimeTest = `package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ambiguous-write-guard-pp-cli/internal/cliutil"
	"ambiguous-write-guard-pp-cli/internal/cliutil/testenv"
	"ambiguous-write-guard-pp-cli/internal/config"
	"ambiguous-write-guard-pp-cli/internal/platform"
)

func newHTTPTestClient(t *testing.T, baseURL string, headers map[string]string) *Client {
	t.Helper()
	testenv.Isolate(t, cliutil.ConfigDir, cliutil.DataDir, cliutil.StateDir, cliutil.CacheDir)
	t.Setenv("PRINTING_PRESS_VERIFY", "")
	t.Setenv("PRINTING_PRESS_VERIFY_LIVE_HTTP", "")
	t.Setenv("PRINTING_PRESS_DOGFOOD", "")
	c := New(&config.Config{
		BaseURL: baseURL,
		Path:    filepath.Join(t.TempDir(), "config.toml"),
		Headers: headers,
	}, 5*time.Second, 0)
	c.NoCache = true
	return c
}

func hijackAndClose(w http.ResponseWriter) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		panic("ResponseWriter does not implement http.Hijacker")
	}
	conn, _, err := hj.Hijack()
	if err != nil {
		panic(err)
	}
	_ = conn.Close()
}

func TestAmbiguousWrite_KeyedPostAndPatchSentOnceOn503(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPatch} {
		t.Run(method, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(` + "`{\"error\":\"unavailable\"}`" + `))
			}))
			defer srv.Close()

			c := newHTTPTestClient(t, srv.URL, map[string]string{"Idempotency-Key": "order-123"})
			_, status, err := c.do(context.Background(), method, "/orders", nil, map[string]string{"amount": "100"}, nil)
			if err == nil || status != http.StatusServiceUnavailable {
				t.Fatalf("do(%s) = status %d, err %v; want 503 error", method, status, err)
			}
			if got := calls.Load(); got != 1 {
				t.Fatalf("%s with Idempotency-Key sent %d times on 503, want exactly 1", method, got)
			}
		})
	}
}

func TestAmbiguousWrite_KeyedPostSentOnceOnTransportDrop(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		hijackAndClose(w)
	}))
	defer srv.Close()

	c := newHTTPTestClient(t, srv.URL, map[string]string{"Idempotency-Key": "order-456"})
	_, _, err := c.Post(context.Background(), "/orders", map[string]string{"amount": "100"})
	if err == nil {
		t.Fatal("Post() error = nil, want transport error")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("POST with Idempotency-Key sent %d times on dropped connection, want exactly 1", got)
	}
}

func TestAmbiguousWrite_PutAndDeleteSentOnceOn503AndTransportDrop(t *testing.T) {
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		t.Run(method+" 503", func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(` + "`{\"error\":\"unavailable\"}`" + `))
			}))
			defer srv.Close()

			c := newHTTPTestClient(t, srv.URL, nil)
			_, status, err := c.do(context.Background(), method, "/items/1", nil, nil, nil)
			if err == nil || status != http.StatusServiceUnavailable {
				t.Fatalf("do(%s) = status %d, err %v; want 503 error", method, status, err)
			}
			if got := calls.Load(); got != 1 {
				t.Fatalf("%s sent %d times on 503, want exactly 1", method, got)
			}
		})

		t.Run(method+" transport drop", func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				hijackAndClose(w)
			}))
			defer srv.Close()

			c := newHTTPTestClient(t, srv.URL, nil)
			_, _, err := c.do(context.Background(), method, "/items/1", nil, nil, nil)
			if err == nil {
				t.Fatalf("do(%s) error = nil, want transport error", method)
			}
			if got := calls.Load(); got != 1 {
				t.Fatalf("%s sent %d times on transport drop, want exactly 1", method, got)
			}
		})
	}
}

func TestAmbiguousWrite_SafeMethodsAndReadIntentStillRetry503AndDrop(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		t.Run(method+" 503", func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if calls.Add(1) == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(` + "`{\"error\":\"busy\"}`" + `))
					return
				}
				w.WriteHeader(http.StatusOK)
				if r.Method != http.MethodHead {
					_, _ = w.Write([]byte(` + "`{\"ok\":true}`" + `))
				}
			}))
			defer srv.Close()

			c := newHTTPTestClient(t, srv.URL, nil)
			_, status, err := c.do(context.Background(), method, "/items", nil, nil, nil)
			if err != nil || status != http.StatusOK {
				t.Fatalf("do(%s) = status %d, err %v; want 200 after retry", method, status, err)
			}
			if got := calls.Load(); got != 2 {
				t.Fatalf("%s calls = %d, want 2", method, got)
			}
		})
	}

	t.Run("GET transport drop", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				hijackAndClose(w)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(` + "`{\"ok\":true}`" + `))
		}))
		defer srv.Close()

		c := newHTTPTestClient(t, srv.URL, nil)
		_, status, err := c.do(context.Background(), http.MethodGet, "/items", nil, nil, nil)
		if err != nil || status != http.StatusOK || calls.Load() != 2 {
			t.Fatalf("GET drop = calls %d status %d err %v; want 2 calls and 200", calls.Load(), status, err)
		}
	})

	t.Run("read-only POST 503", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if calls.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(` + "`{\"error\":\"busy\"}`" + `))
				return
			}
			_, _ = w.Write([]byte(` + "`{\"results\":[]}`" + `))
		}))
		defer srv.Close()

		c := newHTTPTestClient(t, srv.URL, nil)
		_, status, err := c.PostQueryWithParams(context.Background(), "/search", nil, map[string]string{"q": "ok"})
		if err != nil || status != http.StatusOK || calls.Load() != 2 {
			t.Fatalf("read-only POST 503 = calls %d status %d err %v; want 2 calls and 200", calls.Load(), status, err)
		}
	})
}

func TestAmbiguousWrite_RateLimit429RecoveryUnchanged(t *testing.T) {
	cases := []struct {
		name      string
		method    string
		headers   map[string]string
		wantCalls int32
		wantOK    bool
	}{
		{name: "keyed POST retries 429", method: http.MethodPost, headers: map[string]string{"Idempotency-Key": "k1"}, wantCalls: 2, wantOK: true},
		{name: "keyed PATCH retries 429", method: http.MethodPatch, headers: map[string]string{"Idempotency-Key": "k2"}, wantCalls: 2, wantOK: true},
		{name: "PUT retries 429", method: http.MethodPut, wantCalls: 2, wantOK: true},
		{name: "DELETE retries 429", method: http.MethodDelete, wantCalls: 2, wantOK: true},
		{name: "unkeyed POST stops on 429", method: http.MethodPost, wantCalls: 1, wantOK: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if calls.Add(1) == 1 {
					w.Header().Set("Retry-After", "0")
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = w.Write([]byte(` + "`{\"error\":\"slow down\"}`" + `))
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(` + "`{\"ok\":true}`" + `))
			}))
			defer srv.Close()

			c := newHTTPTestClient(t, srv.URL, tc.headers)
			_, status, err := c.do(context.Background(), tc.method, "/items/1", nil, nil, nil)
			if tc.wantOK {
				if err != nil || status != http.StatusOK {
					t.Fatalf("do(%s) 429 = status %d, err %v; want 200 after retry", tc.method, status, err)
				}
			} else {
				var limited *platform.RateLimitedError
				if !errors.As(err, &limited) || status != http.StatusTooManyRequests {
					t.Fatalf("do(%s) 429 = status %d, err %v; want RateLimitedError", tc.method, status, err)
				}
			}
			if got := calls.Load(); got != tc.wantCalls {
				t.Fatalf("%s 429 calls = %d, want %d", tc.method, got, tc.wantCalls)
			}
		})
	}
}

func TestAmbiguousWrite_ReplaySafeHeaderSemantics(t *testing.T) {
	t.Run("false disables retry on GET", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(` + "`{\"error\":\"busy\"}`" + `))
		}))
		defer srv.Close()

		c := newHTTPTestClient(t, srv.URL, nil)
		_, status, err := c.do(context.Background(), http.MethodGet, "/items", nil, nil, map[string]string{ReplaySafeHeader: "false"})
		if err == nil || status != http.StatusServiceUnavailable || calls.Load() != 1 {
			t.Fatalf("GET replay-safe=false = calls %d status %d err %v; want 1 call and 503", calls.Load(), status, err)
		}
	})

	t.Run("false disables retry even with Idempotency-Key", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(` + "`{\"error\":\"busy\"}`" + `))
		}))
		defer srv.Close()

		c := newHTTPTestClient(t, srv.URL, map[string]string{"Idempotency-Key": "k-optout"})
		_, status, err := c.do(context.Background(), http.MethodPost, "/avatars/upload", nil, map[string]string{"a": "b"}, map[string]string{ReplaySafeHeader: "false"})
		if err == nil || status != http.StatusServiceUnavailable || calls.Load() != 1 {
			t.Fatalf("POST replay-safe=false with key = calls %d status %d err %v; want 1 call and 503", calls.Load(), status, err)
		}
	})

	t.Run("true retries 503 and strips marker and invalidates cache", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get(ReplaySafeHeader) != "" {
				t.Errorf("internal %s header leaked onto the wire", ReplaySafeHeader)
			}
			w.Header().Set("Content-Type", "application/json")
			if calls.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(` + "`{\"error\":\"busy\"}`" + `))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(` + "`{\"uploaded\":true}`" + `))
		}))
		defer srv.Close()

		c := newHTTPTestClient(t, srv.URL, nil)
		c.NoCache = false
		cachedFile := filepath.Join(c.cacheDir, "resources", "media", "stale.json")
		if err := os.MkdirAll(filepath.Dir(cachedFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cachedFile, []byte(` + "`{}`" + `), 0o600); err != nil {
			t.Fatal(err)
		}

		_, status, err := c.PostWithHeaders(context.Background(), "/media/upload", map[string]string{"k": "v"}, map[string]string{ReplaySafeHeader: "true"})
		if err != nil || status != http.StatusOK || calls.Load() != 2 {
			t.Fatalf("POST replay-safe=true = calls %d status %d err %v; want 2 calls and 200", calls.Load(), status, err)
		}
		if _, err := os.Stat(cachedFile); !os.IsNotExist(err) {
			t.Fatalf("expected cache entry %s to be invalidated after replay-safe POST mutation", cachedFile)
		}
	})

	t.Run("true retries transport drop and 429 and stops on 400", func(t *testing.T) {
		var dropCalls atomic.Int32
		dropSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if dropCalls.Add(1) == 1 {
				hijackAndClose(w)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(` + "`{\"ok\":true}`" + `))
		}))
		defer dropSrv.Close()

		c := newHTTPTestClient(t, dropSrv.URL, nil)
		if _, status, err := c.PostWithHeaders(context.Background(), "/media/upload", map[string]string{"k": "v"}, map[string]string{ReplaySafeHeader: "true"}); err != nil || status != http.StatusOK || dropCalls.Load() != 2 {
			t.Fatalf("POST replay-safe=true drop = calls %d status %d err %v; want 2 calls and 200", dropCalls.Load(), status, err)
		}

		var rateCalls atomic.Int32
		rateSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if rateCalls.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(` + "`{\"error\":\"slow down\"}`" + `))
				return
			}
			_, _ = w.Write([]byte(` + "`{\"ok\":true}`" + `))
		}))
		defer rateSrv.Close()

		c2 := newHTTPTestClient(t, rateSrv.URL, nil)
		if _, status, err := c2.PostWithHeaders(context.Background(), "/media/upload", map[string]string{"k": "v"}, map[string]string{ReplaySafeHeader: "true"}); err != nil || status != http.StatusOK || rateCalls.Load() != 2 {
			t.Fatalf("POST replay-safe=true 429 = calls %d status %d err %v; want 2 calls and 200", rateCalls.Load(), status, err)
		}

		var badReqCalls atomic.Int32
		badReqSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			badReqCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(` + "`{\"error\":\"bad\"}`" + `))
		}))
		defer badReqSrv.Close()

		c3 := newHTTPTestClient(t, badReqSrv.URL, nil)
		if _, status, err := c3.PostWithHeaders(context.Background(), "/media/upload", map[string]string{"k": "v"}, map[string]string{ReplaySafeHeader: "true"}); err == nil || status != http.StatusBadRequest || badReqCalls.Load() != 1 {
			t.Fatalf("POST replay-safe=true 400 = calls %d status %d err %v; want 1 call and 400", badReqCalls.Load(), status, err)
		}
	})

	t.Run("false keeps bounded 429 recovery separate from ambiguous replay", func(t *testing.T) {
		cases := []struct {
			name      string
			method    string
			headers   map[string]string
			wantCalls int32
			wantOK    bool
		}{
			{name: "PUT retries 429", method: http.MethodPut, wantCalls: 2, wantOK: true},
			{name: "keyed POST retries 429", method: http.MethodPost, headers: map[string]string{"Idempotency-Key": "k-429"}, wantCalls: 2, wantOK: true},
			{name: "unkeyed POST stops on 429", method: http.MethodPost, wantCalls: 1, wantOK: false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var calls atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if calls.Add(1) == 1 {
						w.Header().Set("Retry-After", "0")
						w.WriteHeader(http.StatusTooManyRequests)
						_, _ = w.Write([]byte(` + "`{\"error\":\"slow down\"}`" + `))
						return
					}
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(` + "`{\"ok\":true}`" + `))
				}))
				defer srv.Close()

				c := newHTTPTestClient(t, srv.URL, tc.headers)
				_, status, err := c.do(context.Background(), tc.method, "/jobs/1", nil, map[string]string{"k": "v"}, map[string]string{ReplaySafeHeader: "false"})
				if tc.wantOK {
					if err != nil || status != http.StatusOK {
						t.Fatalf("do(%s) replay-safe=false 429 = status %d, err %v; want 200", tc.method, status, err)
					}
				} else {
					var limited *platform.RateLimitedError
					if !errors.As(err, &limited) || status != http.StatusTooManyRequests {
						t.Fatalf("do(%s) replay-safe=false 429 = status %d, err %v; want RateLimitedError", tc.method, status, err)
					}
				}
				if got := calls.Load(); got != tc.wantCalls {
					t.Fatalf("%s replay-safe=false 429 calls = %d, want %d", tc.method, got, tc.wantCalls)
				}
			})
		}
	})
}

func TestAmbiguousWrite_ReplaySafeSharesAttemptBudgetAcross429And503(t *testing.T) {
	t.Run("429 followed by persistent 503 does not amplify attempts", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if calls.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(` + "`{\"error\":\"slow down\"}`" + `))
				return
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(` + "`{\"error\":\"unavailable\"}`" + `))
		}))
		defer srv.Close()

		c := newHTTPTestClient(t, srv.URL, nil)
		c.HTTPClient.Timeout = 15 * time.Second
		_, status, err := c.PostWithHeaders(context.Background(), "/media/upload", map[string]string{"k": "v"}, map[string]string{ReplaySafeHeader: "true"})
		if err == nil || status != http.StatusServiceUnavailable {
			t.Fatalf("POST replay-safe 429->503 = status %d, err %v; want terminal 503", status, err)
		}
		if got, want := calls.Load(), int32(clientMaxRetries()+1); got != want {
			t.Fatalf("POST replay-safe 429->503 calls = %d, want %d (maxRetries+1, no nested amplification)", got, want)
		}
	})

	t.Run("503 followed by terminal 429 reports total attempts", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if calls.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(` + "`{\"error\":\"unavailable\"}`" + `))
				return
			}
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(` + "`{\"error\":\"slow down\"}`" + `))
		}))
		defer srv.Close()

		c := newHTTPTestClient(t, srv.URL, nil)
		c.HTTPClient.Timeout = 15 * time.Second
		_, status, err := c.PostWithHeaders(context.Background(), "/media/upload", map[string]string{"k": "v"}, map[string]string{ReplaySafeHeader: "true"})
		var limited *platform.RateLimitedError
		if !errors.As(err, &limited) || status != http.StatusTooManyRequests {
			t.Fatalf("POST replay-safe 503->429 = status %d, err %v; want RateLimitedError", status, err)
		}
		// 1 initial 503 + 3 in-budget 429s + 1 post-refill 429 = maxRetries + 2 total attempts.
		wantCalls := clientMaxRetries() + 2
		if got := int(calls.Load()); got != wantCalls {
			t.Fatalf("POST replay-safe 503->429 calls = %d, want %d", got, wantCalls)
		}
		if limited.Attempts != wantCalls {
			t.Fatalf("RateLimitedError.Attempts = %d, want %d", limited.Attempts, wantCalls)
		}
	})
}

func TestAmbiguousWrite_NoTransportReplayOnReusedKeepAliveConn(t *testing.T) {
	cases := []struct {
		name           string
		method         string
		body           any
		configHeaders  map[string]string
		overrides      map[string]string
		mutationIntent bool
		wantBody       string
		wantReusedConn bool
	}{
		{
			name:           "keyed POST with JSON body",
			method:         http.MethodPost,
			body:           map[string]string{"amount": "100"},
			configHeaders:  map[string]string{"Idempotency-Key": "keepalive-post-json"},
			wantBody:       ` + "`{\"amount\":\"100\"}`" + `,
			wantReusedConn: true,
		},
		{
			name:           "X-Idempotency-Key PATCH with JSON body",
			method:         http.MethodPatch,
			body:           map[string]string{"status": "shipped"},
			configHeaders:  map[string]string{"X-Idempotency-Key": "keepalive-patch-json"},
			wantBody:       ` + "`{\"status\":\"shipped\"}`" + `,
			wantReusedConn: true,
		},
		{
			name:          "empty-body keyed POST",
			method:        http.MethodPost,
			body:          nil,
			configHeaders: map[string]string{"Idempotency-Key": "keepalive-post-empty"},
		},
		{
			name:          "empty-body keyed PATCH",
			method:        http.MethodPatch,
			body:          nil,
			configHeaders: map[string]string{"X-Idempotency-Key": "keepalive-patch-empty"},
		},
		{
			name:      "GET with replay-safe=false",
			method:    http.MethodGet,
			body:      nil,
			overrides: map[string]string{ReplaySafeHeader: "false"},
		},
		{
			name:           "mutating GET",
			method:         http.MethodGet,
			body:           nil,
			mutationIntent: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var writeCalls atomic.Int32
			var mu sync.Mutex
			var gotBody string
			var gotContentLength int64
			var gotTransferEncoding []string

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/warmup" {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(` + "`{\"warm\":true}`" + `))
					return
				}
				raw, _ := io.ReadAll(r.Body)
				mu.Lock()
				gotBody = string(raw)
				gotContentLength = r.ContentLength
				gotTransferEncoding = append([]string(nil), r.TransferEncoding...)
				mu.Unlock()
				writeCalls.Add(1)
				hijackAndClose(w)
			}))
			defer srv.Close()

			c := newHTTPTestClient(t, srv.URL, tc.configHeaders)
			// Warm up a persistent HTTP/1.1 keep-alive connection in c.HTTPClient's pool.
			if _, err := c.Get(context.Background(), "/warmup", nil); err != nil {
				t.Fatalf("warmup GET failed: %v", err)
			}

			var sawReused atomic.Bool
			traceCtx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
				GotConn: func(info httptrace.GotConnInfo) {
					if info.Reused {
						sawReused.Store(true)
					}
				},
			})

			_, _, err := c.doInternal(traceCtx, tc.method, "/orders", nil, tc.body, tc.overrides, false, tc.mutationIntent)
			if err == nil {
				t.Fatalf("%s expected transport error on hijacked keep-alive connection", tc.method)
			}
			if got := writeCalls.Load(); got != 1 {
				t.Fatalf("%s received %d times on hijacked keep-alive connection, want exactly 1 (no net/http.Transport replay)", tc.method, got)
			}
			if tc.wantReusedConn && !sawReused.Load() {
				t.Fatalf("%s did not reuse the warmed keep-alive connection", tc.method)
			}

			mu.Lock()
			defer mu.Unlock()
			if gotBody != tc.wantBody {
				t.Fatalf("%s body = %q, want %q", tc.method, gotBody, tc.wantBody)
			}
			if wantLen := int64(len(tc.wantBody)); gotContentLength != wantLen {
				t.Fatalf("%s Content-Length = %d, want %d", tc.method, gotContentLength, wantLen)
			}
			if len(gotTransferEncoding) != 0 {
				t.Fatalf("%s Transfer-Encoding = %v, want none (no chunked encoding)", tc.method, gotTransferEncoding)
			}
		})
	}

	t.Run("keyed POST with JSON body still rebuilds fresh body on 429 retry", func(t *testing.T) {
		var calls atomic.Int32
		var mu sync.Mutex
		var bodies []string
		var lengths []int64

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/warmup" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(` + "`{\"warm\":true}`" + `))
				return
			}
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies = append(bodies, string(raw))
			lengths = append(lengths, r.ContentLength)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if calls.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(` + "`{\"error\":\"slow down\"}`" + `))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(` + "`{\"ok\":true}`" + `))
		}))
		defer srv.Close()

		c := newHTTPTestClient(t, srv.URL, map[string]string{"Idempotency-Key": "keepalive-429-body"})
		if _, err := c.Get(context.Background(), "/warmup", nil); err != nil {
			t.Fatalf("warmup GET failed: %v", err)
		}
		_, status, err := c.Post(context.Background(), "/orders", map[string]string{"amount": "100"})
		if err != nil || status != http.StatusOK {
			t.Fatalf("keyed POST 429 retry = status %d, err %v; want 200", status, err)
		}
		if got := calls.Load(); got != 2 {
			t.Fatalf("keyed POST 429 calls = %d, want 2", got)
		}
		const wantBody = ` + "`{\"amount\":\"100\"}`" + `
		for i, b := range bodies {
			if b != wantBody {
				t.Fatalf("attempt %d body = %q, want %q", i+1, b, wantBody)
			}
			if lengths[i] != int64(len(wantBody)) {
				t.Fatalf("attempt %d Content-Length = %d, want %d", i+1, lengths[i], len(wantBody))
			}
		}
	})

	t.Run("replay-safe keyed POST still retries drop via retryDeclaredReplaySafe", func(t *testing.T) {
		var calls atomic.Int32
		var mu sync.Mutex
		var bodies []string

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/warmup" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(` + "`{\"warm\":true}`" + `))
				return
			}
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies = append(bodies, string(raw))
			mu.Unlock()
			if calls.Add(1) == 1 {
				hijackAndClose(w)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(` + "`{\"ok\":true}`" + `))
		}))
		defer srv.Close()

		c := newHTTPTestClient(t, srv.URL, map[string]string{"Idempotency-Key": "keepalive-replay-safe"})
		if _, err := c.Get(context.Background(), "/warmup", nil); err != nil {
			t.Fatalf("warmup GET failed: %v", err)
		}
		_, status, err := c.PostWithHeaders(context.Background(), "/media/upload", map[string]string{"k": "v"}, map[string]string{ReplaySafeHeader: "true"})
		if err != nil || status != http.StatusOK || calls.Load() != 2 {
			t.Fatalf("replay-safe keyed POST drop = calls %d status %d err %v; want 2 calls and 200", calls.Load(), status, err)
		}
		const wantBody = ` + "`{\"k\":\"v\"}`" + `
		for i, b := range bodies {
			if b != wantBody {
				t.Fatalf("attempt %d body = %q, want %q", i+1, b, wantBody)
			}
		}
	})

	t.Run("replay-safe keyed POST honors MaxAttempts=1 on dropped keep-alive conn and follows 307/308", func(t *testing.T) {
		bindMaxAttemptsOne := func(t *testing.T, c *Client) {
			t.Helper()
			session, err := platform.PrepareProfileSourceFromConfig(&platform.Profile{
				SchemaVersion: platform.ProfileSchemaVersion,
				Name:          "tenant-a",
				Sources: map[string]platform.SourceProfile{
					"ambiguous-write-guard": {
						CredentialRef:       "fixture://Test/Synthetic/token",
						ExpectedAccountID:   "acct-a",
						ExpectedOrgName:     "Tenant A",
						ExpectedStoreID:     "store-a",
						ExpectedStoreDomain: "tenant-a.example.test",
						ExpectedPropertyID:  "123",
						ExpectedBaseURL:     "https://tenant-a.example.test",
					},
				},
			}, "ambiguous-write-guard-pp-cli", "ambiguous-write-guard")
			if err != nil {
				t.Fatalf("PrepareProfileSourceFromConfig failed: %v", err)
			}
			session.GateOutcome = platform.GateVerified
			session.CredentialFingerprint = "synthetic-fingerprint"
			session.ObservedIdentity = map[string]string{"account_id": "acct-a"}
			if err := c.BindPlatformSession(session); err != nil {
				t.Fatalf("BindPlatformSession failed: %v", err)
			}
			if err := c.SetPlatformEndpointBudget(platform.EndpointBudget{
				Class:       "*",
				Steady:      60,
				Interval:    time.Minute,
				Burst:       10,
				MaxAttempts: 1,
				RetryBudget: time.Minute,
			}); err != nil {
				t.Fatalf("SetPlatformEndpointBudget failed: %v", err)
			}
		}

		for _, tc := range []struct {
			name           string
			body           any
			wantBody       string
			wantReusedConn bool
		}{
			{
				name:           "with JSON body",
				body:           map[string]string{"k": "v"},
				wantBody:       ` + "`{\"k\":\"v\"}`" + `,
				wantReusedConn: true,
			},
			{
				name: "with empty body",
				body: nil,
			},
		} {
			t.Run("drop "+tc.name, func(t *testing.T) {
				var writeCalls atomic.Int32
				var mu sync.Mutex
				var gotBody string
				var gotContentLength int64

				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/warmup" {
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write([]byte(` + "`{\"warm\":true}`" + `))
						return
					}
					if r.Header.Get(ReplaySafeHeader) != "" {
						t.Errorf("internal %s header leaked onto the wire", ReplaySafeHeader)
					}
					raw, _ := io.ReadAll(r.Body)
					mu.Lock()
					gotBody = string(raw)
					gotContentLength = r.ContentLength
					mu.Unlock()
					writeCalls.Add(1)
					hijackAndClose(w)
				}))
				defer srv.Close()

				c := newHTTPTestClient(t, srv.URL, map[string]string{"Idempotency-Key": "max-attempts-1-drop"})
				bindMaxAttemptsOne(t, c)

				if _, err := c.Get(context.Background(), "/warmup", nil); err != nil {
					t.Fatalf("warmup GET failed: %v", err)
				}

				var sawReused atomic.Bool
				traceCtx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
					GotConn: func(info httptrace.GotConnInfo) {
						if info.Reused {
							sawReused.Store(true)
						}
					},
				})

				_, _, err := c.PostWithHeaders(traceCtx, "/media/upload", tc.body, map[string]string{ReplaySafeHeader: "true"})
				if err == nil {
					t.Fatal("expected transport error on hijacked keep-alive connection with MaxAttempts=1")
				}
				if got := writeCalls.Load(); got != 1 {
					t.Fatalf("replay-safe keyed POST with MaxAttempts=1 received %d times on dropped keep-alive conn, want exactly 1 (no hidden transport replay)", got)
				}
				if tc.wantReusedConn && !sawReused.Load() {
					t.Fatal("replay-safe keyed POST did not reuse the warmed keep-alive connection")
				}
				mu.Lock()
				defer mu.Unlock()
				if gotBody != tc.wantBody {
					t.Fatalf("body = %q, want %q", gotBody, tc.wantBody)
				}
				if wantLen := int64(len(tc.wantBody)); gotContentLength != wantLen {
					t.Fatalf("Content-Length = %d, want %d", gotContentLength, wantLen)
				}
			})
		}

		for _, redirectStatus := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
			t.Run("follows "+http.StatusText(redirectStatus), func(t *testing.T) {
				var originCalls, targetCalls atomic.Int32
				var mu sync.Mutex
				var targetMethod, targetBody, targetKey string
				var targetContentLength int64

				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get(ReplaySafeHeader) != "" {
						t.Errorf("internal %s header leaked onto the wire", ReplaySafeHeader)
					}
					switch r.URL.Path {
					case "/media/upload":
						originCalls.Add(1)
						_, _ = io.ReadAll(r.Body)
						w.Header().Set("Location", "/v2/media/upload")
						w.WriteHeader(redirectStatus)
					case "/v2/media/upload":
						targetCalls.Add(1)
						raw, _ := io.ReadAll(r.Body)
						mu.Lock()
						targetMethod = r.Method
						targetBody = string(raw)
						targetKey = r.Header.Get("Idempotency-Key")
						targetContentLength = r.ContentLength
						mu.Unlock()
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write([]byte(` + "`{\"uploaded\":true}`" + `))
					default:
						http.NotFound(w, r)
					}
				}))
				defer srv.Close()

				c := newHTTPTestClient(t, srv.URL, map[string]string{"Idempotency-Key": "max-attempts-1-redirect"})
				bindMaxAttemptsOne(t, c)

				_, status, err := c.PostWithHeaders(context.Background(), "/media/upload", map[string]string{"k": "v"}, map[string]string{ReplaySafeHeader: "true"})
				if err != nil || status != http.StatusOK {
					t.Fatalf("replay-safe keyed POST %d redirect with MaxAttempts=1 = status %d, err %v; want 200", redirectStatus, status, err)
				}
				if originCalls.Load() != 1 || targetCalls.Load() != 1 {
					t.Fatalf("originCalls=%d targetCalls=%d, want 1 and 1", originCalls.Load(), targetCalls.Load())
				}
				const wantBody = ` + "`{\"k\":\"v\"}`" + `
				mu.Lock()
				defer mu.Unlock()
				if targetMethod != http.MethodPost {
					t.Fatalf("redirect target method = %q, want POST", targetMethod)
				}
				if targetBody != wantBody {
					t.Fatalf("redirect target body = %q, want %q", targetBody, wantBody)
				}
				if targetContentLength != int64(len(wantBody)) {
					t.Fatalf("redirect target Content-Length = %d, want %d", targetContentLength, len(wantBody))
				}
				if targetKey != "max-attempts-1-redirect" {
					t.Fatalf("redirect target Idempotency-Key = %q, want %q", targetKey, "max-attempts-1-redirect")
				}
			})
		}
	})
}

func TestAmbiguousWrite_Preserves307And308Redirects(t *testing.T) {
	for _, redirectStatus := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		for _, method := range []string{http.MethodPost, http.MethodPatch} {
			name := http.StatusText(redirectStatus) + " " + method
			t.Run("keyed "+name+" delivers full body to redirect target", func(t *testing.T) {
				var originCalls, targetCalls atomic.Int32
				var mu sync.Mutex
				var targetMethod, targetBody, targetKey string
				var targetContentLength int64

				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/orders":
						originCalls.Add(1)
						_, _ = io.ReadAll(r.Body)
						w.Header().Set("Location", "/v2/orders")
						w.WriteHeader(redirectStatus)
					case "/v2/orders":
						targetCalls.Add(1)
						raw, _ := io.ReadAll(r.Body)
						mu.Lock()
						targetMethod = r.Method
						targetBody = string(raw)
						targetKey = r.Header.Get("Idempotency-Key")
						targetContentLength = r.ContentLength
						mu.Unlock()
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusOK)
						_, _ = w.Write([]byte(` + "`{\"redirected\":true}`" + `))
					default:
						http.NotFound(w, r)
					}
				}))
				defer srv.Close()

				c := newHTTPTestClient(t, srv.URL, map[string]string{"Idempotency-Key": "redirect-key-1"})
				respBody, status, err := c.do(context.Background(), method, "/orders", nil, map[string]string{"amount": "100"}, nil)
				if err != nil || status != http.StatusOK {
					t.Fatalf("do(%s) %d redirect = status %d, err %v, body %s; want 200", method, redirectStatus, status, err, string(respBody))
				}
				if originCalls.Load() != 1 || targetCalls.Load() != 1 {
					t.Fatalf("originCalls=%d targetCalls=%d, want 1 and 1", originCalls.Load(), targetCalls.Load())
				}
				const wantBody = ` + "`{\"amount\":\"100\"}`" + `
				mu.Lock()
				defer mu.Unlock()
				if targetMethod != method {
					t.Fatalf("redirect target method = %q, want %q", targetMethod, method)
				}
				if targetBody != wantBody {
					t.Fatalf("redirect target body = %q, want %q", targetBody, wantBody)
				}
				if targetContentLength != int64(len(wantBody)) {
					t.Fatalf("redirect target Content-Length = %d, want %d", targetContentLength, len(wantBody))
				}
				if targetKey != "redirect-key-1" {
					t.Fatalf("redirect target Idempotency-Key = %q, want %q", targetKey, "redirect-key-1")
				}
			})
		}

		t.Run("replay-safe POST "+http.StatusText(redirectStatus)+" follows redirect and retries 503", func(t *testing.T) {
			var originCalls, targetCalls atomic.Int32
			var mu sync.Mutex
			var targetBodies []string

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get(ReplaySafeHeader) != "" {
					t.Errorf("internal %s header leaked onto the wire", ReplaySafeHeader)
				}
				switch r.URL.Path {
				case "/media/upload":
					originCalls.Add(1)
					_, _ = io.ReadAll(r.Body)
					w.Header().Set("Location", "/v2/media/upload")
					w.WriteHeader(redirectStatus)
				case "/v2/media/upload":
					raw, _ := io.ReadAll(r.Body)
					mu.Lock()
					targetBodies = append(targetBodies, string(raw))
					mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					if targetCalls.Add(1) == 1 {
						w.WriteHeader(http.StatusServiceUnavailable)
						_, _ = w.Write([]byte(` + "`{\"error\":\"busy\"}`" + `))
						return
					}
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(` + "`{\"uploaded\":true}`" + `))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			c := newHTTPTestClient(t, srv.URL, map[string]string{"Idempotency-Key": "redirect-replay-safe"})
			_, status, err := c.PostWithHeaders(context.Background(), "/media/upload", map[string]string{"k": "v"}, map[string]string{ReplaySafeHeader: "true"})
			if err != nil || status != http.StatusOK {
				t.Fatalf("replay-safe POST %d redirect+503 = status %d, err %v; want 200", redirectStatus, status, err)
			}
			if originCalls.Load() != 2 || targetCalls.Load() != 2 {
				t.Fatalf("originCalls=%d targetCalls=%d, want 2 and 2", originCalls.Load(), targetCalls.Load())
			}
			const wantBody = ` + "`{\"k\":\"v\"}`" + `
			mu.Lock()
			defer mu.Unlock()
			for i, b := range targetBodies {
				if b != wantBody {
					t.Fatalf("redirect target attempt %d body = %q, want %q", i+1, b, wantBody)
				}
			}
		})
	}

	t.Run("redirected keyed POST does not transport-replay when target drops reused conn", func(t *testing.T) {
		var originCalls, targetCalls atomic.Int32
		var mu sync.Mutex
		var targetBody string

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/warmup":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(` + "`{\"warm\":true}`" + `))
			case "/orders":
				originCalls.Add(1)
				_, _ = io.ReadAll(r.Body)
				w.Header().Set("Location", "/v2/orders")
				w.WriteHeader(http.StatusTemporaryRedirect)
			case "/v2/orders":
				targetCalls.Add(1)
				raw, _ := io.ReadAll(r.Body)
				mu.Lock()
				targetBody = string(raw)
				mu.Unlock()
				hijackAndClose(w)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		c := newHTTPTestClient(t, srv.URL, map[string]string{"Idempotency-Key": "redirect-drop-1"})
		if _, err := c.Get(context.Background(), "/warmup", nil); err != nil {
			t.Fatalf("warmup GET failed: %v", err)
		}
		_, _, err := c.Post(context.Background(), "/orders", map[string]string{"amount": "100"})
		if err == nil {
			t.Fatal("expected transport error when redirect target hijacks reused conn")
		}
		if originCalls.Load() != 1 || targetCalls.Load() != 1 {
			t.Fatalf("originCalls=%d targetCalls=%d, want 1 and 1 (no transport replay on redirect target)", originCalls.Load(), targetCalls.Load())
		}
		mu.Lock()
		defer mu.Unlock()
		if want := ` + "`{\"amount\":\"100\"}`" + `; targetBody != want {
			t.Fatalf("redirect target body = %q, want %q", targetBody, want)
		}
	})

	t.Run("replaced HTTPClient still follows 307 and blocks transport replay", func(t *testing.T) {
		var originCalls, targetCalls atomic.Int32
		var mu sync.Mutex
		var targetBody string

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/warmup":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(` + "`{\"warm\":true}`" + `))
			case "/orders":
				originCalls.Add(1)
				_, _ = io.ReadAll(r.Body)
				w.Header().Set("Location", "/v2/orders")
				w.WriteHeader(http.StatusTemporaryRedirect)
			case "/v2/orders":
				targetCalls.Add(1)
				raw, _ := io.ReadAll(r.Body)
				mu.Lock()
				targetBody = string(raw)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(` + "`{\"ok\":true}`" + `))
			case "/drop":
				targetCalls.Add(1)
				_, _ = io.ReadAll(r.Body)
				hijackAndClose(w)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		c := newHTTPTestClient(t, srv.URL, map[string]string{"Idempotency-Key": "custom-client-key"})
		c.HTTPClient = srv.Client()
		origTransport := c.HTTPClient.Transport

		if _, err := c.Get(context.Background(), "/warmup", nil); err != nil {
			t.Fatalf("warmup GET failed: %v", err)
		}
		_, status, err := c.Post(context.Background(), "/orders", map[string]string{"amount": "100"})
		if err != nil || status != http.StatusOK || originCalls.Load() != 1 || targetCalls.Load() != 1 {
			t.Fatalf("replaced HTTPClient 307 = status %d err %v origin=%d target=%d; want 200, 1, 1", status, err, originCalls.Load(), targetCalls.Load())
		}
		mu.Lock()
		gotBody := targetBody
		mu.Unlock()
		if want := ` + "`{\"amount\":\"100\"}`" + `; gotBody != want {
			t.Fatalf("redirect target body = %q, want %q", gotBody, want)
		}

		// Warm up again, then verify hijacked reused keep-alive conn is not replayed.
		if _, err := c.Get(context.Background(), "/warmup", nil); err != nil {
			t.Fatalf("second warmup GET failed: %v", err)
		}
		_, _, err = c.Post(context.Background(), "/drop", map[string]string{"amount": "200"})
		if err == nil {
			t.Fatal("expected transport error on hijacked keep-alive conn with replaced HTTPClient")
		}
		if got := targetCalls.Load(); got != 2 {
			t.Fatalf("targetCalls = %d, want 2 (1 redirect target + 1 dropped write without replay)", got)
		}
		if c.HTTPClient.Transport != origTransport {
			t.Fatal("c.HTTPClient.Transport was mutated by doInternal")
		}
	})
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "client", "ambiguous_write_test.go"), []byte(runtimeTest), 0o644))
	runGoCommand(t, outputDir, "test", "./internal/client", "-run", "^TestAmbiguousWrite_", "-count=1")
}

package generator

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/require"
)

func TestGeneratedClientRetrySafety(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("retry-safety")
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	clientSrc := readGeneratedFile(t, outputDir, "internal", "client", "client.go")
	require.Contains(t, clientSrc, "func (c *Client) waitForRateLimitRefill(ctx context.Context, wait time.Duration) error")
	require.Contains(t, clientSrc, "func (c *Client) bindOperationDeadline(ctx context.Context) (context.Context, context.CancelFunc)")
	require.Contains(t, clientSrc, "timed out waiting %s for rate-limit budget to refill")
	require.Contains(t, clientSrc, "const maxRateLimitRefills = 1")
	require.Contains(t, clientSrc, "canRetryAmbiguousFailure := readOnlyIntent || (!mutationIntent && (method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions))")
	require.Contains(t, clientSrc, "httpClient = clientWithoutAmbiguousTransportReplay(httpClient)")
	require.Contains(t, clientSrc, "canRetryRejectedRequest := readOnlyIntent || (!mutationIntent && platform.CanRetryRequest(method, requestIdempotencyKey(c.Config, headerOverrides)))")
	require.Contains(t, clientSrc, "if canRetryRejectedRequest && maxRetries > 0 && attempt >= maxRetries && rateLimitRefills < maxRateLimitRefills {")
	require.NotContains(t, clientSrc, "canRetryAmbiguousFailure = true")
	require.NotContains(t, clientSrc, "canRetryAmbiguousFailure = requestIdempotencyKey")
	require.Contains(t, clientSrc, "if err := c.limiter.Wait(opCtx); err != nil {")
	require.NotContains(t, clientSrc, "c.limiter.Wait()")
	refillStart := strings.Index(clientSrc, "func (c *Client) waitForRateLimitRefill(ctx context.Context, wait time.Duration) error")
	require.NotEqual(t, -1, refillStart)
	refillRest := clientSrc[refillStart:]
	nextAfterRefill := strings.Index(refillRest[1:], "\nfunc ")
	require.NotEqual(t, -1, nextAfterRefill)
	require.NotContains(t, refillRest[:nextAfterRefill+1], "context.WithTimeout",
		"refill waits must use the operation deadline, not a fresh --timeout")

	const runtimeTest = `package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"retry-safety-pp-cli/internal/cliutil"
	"retry-safety-pp-cli/internal/config"
	"retry-safety-pp-cli/internal/platform"
)

type retryRoundTripFunc func(*http.Request) (*http.Response, error)

func (fn retryRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func retryResponse(req *http.Request, status int) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(` + "`{}`" + `)),
		Request:    req,
	}
}

func newRetrySafetyClient(t *testing.T, transport http.RoundTripper) *Client {
	t.Helper()
	t.Setenv("PRINTING_PRESS_VERIFY", "")
	t.Setenv("PRINTING_PRESS_VERIFY_LIVE_HTTP", "")
	t.Setenv("PRINTING_PRESS_DOGFOOD", "")
	c := New(&config.Config{
		BaseURL: "https://api.example.invalid",
		Path:    filepath.Join(t.TempDir(), "config.toml"),
	}, time.Second, 0)
	c.NoCache = true
	c.HTTPClient = &http.Client{Transport: transport}
	return c
}

func TestRetrySafety_MutatingMethodsDoNotRetryServerError(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			var calls int
			c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				return retryResponse(req, http.StatusServiceUnavailable), nil
			}))

			_, status, err := c.do(context.Background(), method, "/items", nil, map[string]string{"name": "one"}, nil)
			if err == nil || status != http.StatusServiceUnavailable {
				t.Fatalf("do(%s) = status %d, error %v; want HTTP 503 error", method, status, err)
			}
			if calls != 1 {
				t.Fatalf("%s calls = %d, want 1", method, calls)
			}
		})
	}
}

func TestRetrySafety_POSTWithIdempotencyKeyDoesNotRetryServerError(t *testing.T) {
	var calls int
	c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return retryResponse(req, http.StatusServiceUnavailable), nil
	}))
	c.Config.Headers = map[string]string{"Idempotency-Key": "synthetic-operation"}

	_, status, err := c.Post(context.Background(), "/items", map[string]string{"name": "one"})
	if err == nil || status != http.StatusServiceUnavailable {
		t.Fatalf("Post() = status %d, error %v; want HTTP 503 error", status, err)
	}
	if calls != 1 {
		t.Fatalf("POST with idempotency key calls = %d, want 1", calls)
	}
}

func TestRetrySafety_PATCHWithIdempotencyKeyDoesNotRetryServerError(t *testing.T) {
	var calls int
	c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return retryResponse(req, http.StatusServiceUnavailable), nil
	}))
	c.Config.Headers = map[string]string{"Idempotency-Key": "synthetic-operation"}

	_, status, err := c.do(context.Background(), http.MethodPatch, "/items", nil, map[string]string{"name": "one"}, nil)
	if err == nil || status != http.StatusServiceUnavailable {
		t.Fatalf("PATCH = status %d, error %v; want HTTP 503 error", status, err)
	}
	if calls != 1 {
		t.Fatalf("PATCH with idempotency key calls = %d, want 1", calls)
	}
}

func TestRetrySafety_ReplaySafeTrueDoesNotRetryPOSTServerError(t *testing.T) {
	var calls int
	c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return retryResponse(req, http.StatusServiceUnavailable), nil
	}))

	_, status, err := c.do(context.Background(), http.MethodPost, "/items", nil, map[string]string{"name": "one"}, map[string]string{ReplaySafeHeader: "true"})
	if err == nil || status != http.StatusServiceUnavailable {
		t.Fatalf("POST replay-safe=true = status %d, error %v; want HTTP 503 error", status, err)
	}
	if calls != 1 {
		t.Fatalf("POST replay-safe=true calls = %d, want 1", calls)
	}
}

func TestRetrySafety_ReplaySafeFalseBlocksGETServerError(t *testing.T) {
	var calls int
	c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return retryResponse(req, http.StatusServiceUnavailable), nil
	}))

	_, status, err := c.do(context.Background(), http.MethodGet, "/items", nil, nil, map[string]string{ReplaySafeHeader: "false"})
	if err == nil || status != http.StatusServiceUnavailable {
		t.Fatalf("GET replay-safe=false = status %d, error %v; want HTTP 503 error", status, err)
	}
	if calls != 1 {
		t.Fatalf("GET replay-safe=false calls = %d, want 1", calls)
	}
}

func TestRetrySafety_KeyedPOSTNotResentOnReusedConnection(t *testing.T) {
	t.Setenv("PRINTING_PRESS_VERIFY", "")
	t.Setenv("PRINTING_PRESS_VERIFY_LIVE_HTTP", "")
	t.Setenv("PRINTING_PRESS_DOGFOOD", "")
	var mu sync.Mutex
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/warm" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(` + "`{}`" + `))
			return
		}
		mu.Lock()
		posts++
		mu.Unlock()
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Errorf("response writer cannot hijack")
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		_ = conn.Close()
	}))
	defer srv.Close()

	c := New(&config.Config{
		BaseURL: srv.URL,
		Path:    filepath.Join(t.TempDir(), "config.toml"),
		Headers: map[string]string{"Idempotency-Key": "synthetic-operation"},
	}, 2*time.Second, 0)
	c.NoCache = true
	c.HTTPClient = srv.Client()

	if _, _, err := c.do(context.Background(), http.MethodGet, "/warm", nil, nil, nil); err != nil {
		t.Fatalf("warm GET: %v", err)
	}
	if _, _, err := c.do(context.Background(), http.MethodPost, "/write", nil, map[string]string{"name": "one"}, nil); err == nil {
		t.Fatal("POST = nil error; want transport failure after the server closed the connection")
	}
	mu.Lock()
	defer mu.Unlock()
	if posts != 1 {
		t.Fatalf("keyed POST calls = %d, want 1", posts)
	}
}

func TestRetrySafety_GETOptOutNotResentOnReusedConnection(t *testing.T) {
	t.Setenv("PRINTING_PRESS_VERIFY", "")
	t.Setenv("PRINTING_PRESS_VERIFY_LIVE_HTTP", "")
	t.Setenv("PRINTING_PRESS_DOGFOOD", "")
	var mu sync.Mutex
	reads := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/warm" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(` + "`{}`" + `))
			return
		}
		mu.Lock()
		reads++
		mu.Unlock()
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Errorf("response writer cannot hijack")
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		_ = conn.Close()
	}))
	defer srv.Close()

	c := New(&config.Config{
		BaseURL: srv.URL,
		Path:    filepath.Join(t.TempDir(), "config.toml"),
	}, 2*time.Second, 0)
	c.NoCache = true
	c.HTTPClient = srv.Client()

	if _, _, err := c.do(context.Background(), http.MethodGet, "/warm", nil, nil, nil); err != nil {
		t.Fatalf("warm GET: %v", err)
	}
	if _, _, err := c.do(context.Background(), http.MethodGet, "/items", nil, nil, map[string]string{ReplaySafeHeader: "false"}); err == nil {
		t.Fatal("GET replay-safe=false = nil error; want transport failure")
	}
	mu.Lock()
	defer mu.Unlock()
	if reads != 1 {
		t.Fatalf("GET replay-safe=false calls = %d, want 1", reads)
	}
}

func TestRetrySafety_BodylessKeyedPOSTKeepsLengthAndIsSentOnce(t *testing.T) {
	t.Setenv("PRINTING_PRESS_VERIFY", "")
	t.Setenv("PRINTING_PRESS_VERIFY_LIVE_HTTP", "")
	t.Setenv("PRINTING_PRESS_DOGFOOD", "")
	var mu sync.Mutex
	posts := 0
	var contentLength int64
	var transferEncoding []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/warm" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(` + "`{}`" + `))
			return
		}
		mu.Lock()
		posts++
		contentLength = r.ContentLength
		transferEncoding = append([]string(nil), r.TransferEncoding...)
		mu.Unlock()
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Errorf("response writer cannot hijack")
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		_ = conn.Close()
	}))
	defer srv.Close()

	c := New(&config.Config{
		BaseURL: srv.URL,
		Path:    filepath.Join(t.TempDir(), "config.toml"),
		Headers: map[string]string{"Idempotency-Key": "synthetic-operation"},
	}, 2*time.Second, 0)
	c.NoCache = true
	c.HTTPClient = srv.Client()

	if _, _, err := c.do(context.Background(), http.MethodGet, "/warm", nil, nil, nil); err != nil {
		t.Fatalf("warm GET: %v", err)
	}
	if _, _, err := c.do(context.Background(), http.MethodPost, "/write", nil, nil, nil); err == nil {
		t.Fatal("bodyless POST = nil error; want transport failure after the server closed the connection")
	}
	mu.Lock()
	defer mu.Unlock()
	if posts != 1 {
		t.Fatalf("bodyless keyed POST calls = %d, want 1", posts)
	}
	if contentLength != 0 {
		t.Fatalf("bodyless POST ContentLength = %d, want 0", contentLength)
	}
	if len(transferEncoding) != 0 {
		t.Fatalf("bodyless POST TransferEncoding = %v, want none", transferEncoding)
	}
}

func TestRetrySafety_SafeMethodsRetryServerError(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		t.Run(method, func(t *testing.T) {
			var calls int
			c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return retryResponse(req, http.StatusServiceUnavailable), nil
				}
				return retryResponse(req, http.StatusOK), nil
			}))

			_, status, err := c.do(context.Background(), method, "/items", nil, nil, nil)
			if err != nil || status != http.StatusOK {
				t.Fatalf("do(%s) = status %d, error %v; want HTTP 200", method, status, err)
			}
			if calls != 2 {
				t.Fatalf("%s calls = %d, want 2", method, calls)
			}
		})
	}
}

func TestRetrySafety_POSTDoesNotRetryRateLimitWithoutIdempotencyKey(t *testing.T) {
	var calls int
	c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		resp := retryResponse(req, http.StatusTooManyRequests)
		resp.Header.Set("Retry-After", "5")
		return resp, nil
	}))

	_, status, err := c.Post(context.Background(), "/items", map[string]string{"name": "one"})
	var rateErr *platform.RateLimitedError
	var cliRateErr *cliutil.RateLimitError
	var apiErr *APIError
	if !errors.As(err, &rateErr) || !errors.As(err, &cliRateErr) || !errors.As(err, &apiErr) || status != http.StatusTooManyRequests {
		t.Fatalf("Post() = status %d, error %v; want typed HTTP 429", status, err)
	}
	if cliRateErr.RetryAfter != 5*time.Second {
		t.Fatalf("cliutil.RateLimitError.RetryAfter = %s, want 5s", cliRateErr.RetryAfter)
	}
	if calls != 1 {
		t.Fatalf("POST calls = %d, want 1", calls)
	}
}

func TestRetrySafety_ServerErrorDoesNotMatchRateLimit(t *testing.T) {
	c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		return retryResponse(req, http.StatusInternalServerError), nil
	}))

	_, status, err := c.Post(context.Background(), "/items", map[string]string{"name": "one"})
	var cliRateErr *cliutil.RateLimitError
	if err == nil || status != http.StatusInternalServerError || errors.As(err, &cliRateErr) {
		t.Fatalf("Post() = status %d, error %v; want untyped HTTP 500 error", status, err)
	}
}

func TestRetrySafety_POSTRetriesRateLimitWithIdempotencyKey(t *testing.T) {
	var calls int
	c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			resp := retryResponse(req, http.StatusTooManyRequests)
			resp.Header.Set("Retry-After", "0")
			return resp, nil
		}
		return retryResponse(req, http.StatusCreated), nil
	}))
	c.Config.Headers = map[string]string{"Idempotency-Key": "synthetic-operation"}
	_, status, err := c.Post(context.Background(), "/items", map[string]string{"name": "one"})
	if err != nil || status != http.StatusCreated || calls != 2 {
		t.Fatalf("Post() = calls %d status %d error %v; want two calls and HTTP 201", calls, status, err)
	}
}

func TestRetrySafety_PUTRetriesRateLimit(t *testing.T) {
	var calls int
	c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			resp := retryResponse(req, http.StatusTooManyRequests)
			resp.Header.Set("Retry-After", "0")
			return resp, nil
		}
		return retryResponse(req, http.StatusOK), nil
	}))
	_, status, err := c.do(context.Background(), http.MethodPut, "/items", nil, map[string]string{"name": "one"}, nil)
	if err != nil || status != http.StatusOK || calls != 2 {
		t.Fatalf("PUT 429 = calls %d status %d error %v; want two calls and HTTP 200", calls, status, err)
	}
}

func TestRetrySafety_TransportErrorsRespectMethodSafety(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		t.Run(method+" retries with backoff", func(t *testing.T) {
			var calls int
			c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return nil, errors.New("connection reset")
				}
				return retryResponse(req, http.StatusOK), nil
			}))

			started := time.Now()
			_, status, err := c.do(context.Background(), method, "/items", nil, nil, nil)
			if err != nil || status != http.StatusOK {
				t.Fatalf("do(%s) = status %d, error %v; want HTTP 200", method, status, err)
			}
			if calls != 2 {
				t.Fatalf("%s calls = %d, want 2", method, calls)
			}
			if elapsed := time.Since(started); elapsed < 900*time.Millisecond {
				t.Fatalf("%s transport retry elapsed %s, want backoff near 1s", method, elapsed)
			}
		})
	}

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		t.Run(method+" does not retry", func(t *testing.T) {
			var calls int
			c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				return nil, errors.New("connection reset")
			}))

			_, _, err := c.do(context.Background(), method, "/items", nil, map[string]string{"name": "one"}, nil)
			if err == nil {
				t.Fatalf("do(%s) error = nil, want transport error", method)
			}
			if calls != 1 {
				t.Fatalf("%s calls = %d, want 1", method, calls)
			}
		})
	}

	t.Run("POST with idempotency key does not retry", func(t *testing.T) {
		var calls int
		c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			return nil, errors.New("connection reset")
		}))
		c.Config.Headers = map[string]string{"Idempotency-Key": "synthetic-operation"}

		_, _, err := c.Post(context.Background(), "/items", map[string]string{"name": "one"})
		if err == nil {
			t.Fatal("Post() error = nil, want transport error")
		}
		if calls != 1 {
			t.Fatalf("POST with idempotency key calls = %d, want 1", calls)
		}
	})
}

func TestRetrySafety_DNSFailureClassification(t *testing.T) {
	cases := []struct {
		name       string
		err        *net.DNSError
		wantCalls  int
		wantResult int
	}{
		{
			name: "NXDOMAIN is terminal",
			err: &net.DNSError{
				Err:        "no such host",
				Name:       "api.example.invalid",
				IsNotFound: true,
			},
			wantCalls:  1,
		},
		{
			name: "SERVFAIL retries",
			err: &net.DNSError{
				Err:  "server misbehaving",
				Name: "api.example.invalid",
			},
			wantCalls:  2,
			wantResult: http.StatusOK,
		},
		{
			name: "explicit REFUSED is terminal",
			err: &net.DNSError{
				Err:  "query refused",
				Name: "api.example.invalid",
			},
			wantCalls: 1,
		},
		{
			name: "unclassified DNS retries",
			err: &net.DNSError{
				Err:  "unclassified resolver failure",
				Name: "api.example.invalid",
			},
			wantCalls:  2,
			wantResult: http.StatusOK,
		},
		{
			name: "temporary DNS retries",
			err: &net.DNSError{
				Err:         "temporary failure",
				Name:        "api.example.invalid",
				IsTemporary: true,
			},
			wantCalls:  2,
			wantResult: http.StatusOK,
		},
		{
			name: "DNS timeout retries",
			err: &net.DNSError{
				Err:       "i/o timeout",
				Name:      "api.example.invalid",
				IsTimeout: true,
			},
			wantCalls:  2,
			wantResult: http.StatusOK,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return nil, tc.err
				}
				return retryResponse(req, tc.wantResult), nil
			}))

			_, status, err := c.do(context.Background(), http.MethodGet, "/items", nil, nil, nil)
			if calls != tc.wantCalls {
				t.Fatalf("calls = %d, want %d; error = %v", calls, tc.wantCalls, err)
			}
			if tc.wantResult == 0 {
				if err == nil || status != 0 {
					t.Fatalf("terminal DNS result = status %d, error %v; want immediate transport error", status, err)
				}
				return
			}
			if err != nil || status != tc.wantResult {
				t.Fatalf("retryable DNS result = status %d, error %v; want HTTP %d", status, err, tc.wantResult)
			}
		})
	}
}

func TestRetrySafety_ReadOnlyMutatingVerbHelpersRetryAmbiguousFailures(t *testing.T) {
	requests := []struct {
		name string
		do   func(*Client) (json.RawMessage, int, error)
	}{
		{name: http.MethodPost, do: func(c *Client) (json.RawMessage, int, error) {
			return c.PostQueryWithParams(context.Background(), "/search", nil, map[string]string{"query": "one"})
		}},
		{name: http.MethodPut, do: func(c *Client) (json.RawMessage, int, error) {
			return c.PutQueryWithParams(context.Background(), "/search", nil, map[string]string{"query": "one"})
		}},
		{name: http.MethodPatch, do: func(c *Client) (json.RawMessage, int, error) {
			return c.PatchQueryWithParams(context.Background(), "/search", nil, map[string]string{"query": "one"})
		}},
	}

	for _, request := range requests {
		t.Run(request.name+" server error", func(t *testing.T) {
			var calls int
			c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return retryResponse(req, http.StatusBadGateway), nil
				}
				return retryResponse(req, http.StatusOK), nil
			}))

			_, status, err := request.do(c)
			if err != nil || status != http.StatusOK {
				t.Fatalf("read-only %s = status %d, error %v; want HTTP 200", request.name, status, err)
			}
			if calls != 2 {
				t.Fatalf("read-only %s calls = %d, want 2", request.name, calls)
			}
		})

		t.Run(request.name+" transport error", func(t *testing.T) {
			var calls int
			c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return nil, errors.New("connection reset")
				}
				return retryResponse(req, http.StatusOK), nil
			}))

			_, status, err := request.do(c)
			if err != nil || status != http.StatusOK {
				t.Fatalf("read-only %s = status %d, error %v; want HTTP 200", request.name, status, err)
			}
			if calls != 2 {
				t.Fatalf("read-only %s calls = %d, want 2", request.name, calls)
			}
		})
	}
}

func TestRetrySafety_GetMutationDoesNotRetryAmbiguousFailures(t *testing.T) {
	t.Run("server error", func(t *testing.T) {
		var calls int
		c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			return retryResponse(req, http.StatusBadGateway), nil
		}))

		_, status, err := c.doMutation(context.Background(), http.MethodGet, "/items/start", nil, nil, nil)
		if err == nil || status != http.StatusBadGateway || calls != 1 {
			t.Fatalf("GET mutation = calls %d status %d error %v; want one HTTP 502 attempt", calls, status, err)
		}
	})

	t.Run("transport error", func(t *testing.T) {
		var calls int
		c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			return nil, errors.New("connection reset")
		}))

		_, status, err := c.doMutation(context.Background(), http.MethodGet, "/items/start", nil, nil, nil)
		if err == nil || status != 0 || calls != 1 {
			t.Fatalf("GET mutation = calls %d status %d error %v; want one transport attempt", calls, status, err)
		}
	})
}

func TestRetrySafety_GetMutationVerifyShortCircuitsWithoutDial(t *testing.T) {
	var calls int
	c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return retryResponse(req, http.StatusInternalServerError), nil
	}))
	t.Setenv("PRINTING_PRESS_VERIFY", "1")
	t.Setenv("PRINTING_PRESS_VERIFY_LIVE_HTTP", "")

	data, status, err := c.doMutation(context.Background(), http.MethodGet, "/items/start", nil, nil, nil)
	if err != nil || status != http.StatusOK || calls != 0 {
		t.Fatalf("GET mutation verify result = status %d error %v calls %d; want synthetic HTTP 200 without dialing", status, err, calls)
	}
	var envelope map[string]any
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatalf("verify envelope is not JSON: %v", err)
	}
	if envelope["__pp_verify_synthetic__"] != true {
		t.Fatalf("verify envelope = %#v; want synthetic sentinel", envelope)
	}
}

func TestRetrySafety_ThreeSequentialReadsPaceWithoutError(t *testing.T) {
	var calls int
	c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return retryResponse(req, http.StatusOK), nil
	}))
	c.limiter = newRateLimiter(2)

	started := time.Now()
	for i := 0; i < 3; i++ {
		if _, err := c.Get(context.Background(), "/items", nil); err != nil {
			t.Fatalf("Get(%d) = %v; want success without --rate-limit 0", i+1, err)
		}
	}
	elapsed := time.Since(started)
	if calls != 3 {
		t.Fatalf("calls = %d, want 3", calls)
	}
	if elapsed < 900*time.Millisecond {
		t.Fatalf("three paced reads elapsed %s, want the third visibly delayed", elapsed)
	}
}

func TestRetrySafety_WaitsAfterRetriesInsteadOfRateLimitedError(t *testing.T) {
	var calls int
	c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls <= 4 {
			resp := retryResponse(req, http.StatusTooManyRequests)
			resp.Header.Set("Retry-After", "0")
			return resp, nil
		}
		return retryResponse(req, http.StatusOK), nil
	}))

	started := time.Now()
	if _, err := c.Get(context.Background(), "/items", nil); err != nil {
		t.Fatalf("Get() after exhausted 429 retries = %v; want wait-for-refill then success", err)
	}
	elapsed := time.Since(started)
	if calls != 5 {
		t.Fatalf("calls = %d, want 4 exhausted 429s then 1 success", calls)
	}
	if elapsed < 900*time.Millisecond {
		t.Fatalf("refill wait elapsed %s, want ~1s fallback after Retry-After: 0", elapsed)
	}
}

func TestRetrySafety_ShortTimeoutDuringRefillIsRateLimitedError(t *testing.T) {
	var calls int
	c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		resp := retryResponse(req, http.StatusTooManyRequests)
		resp.Header.Set("Retry-After", "0")
		return resp, nil
	}))
	c.HTTPClient.Timeout = 80 * time.Millisecond

	started := time.Now()
	_, err := c.Get(context.Background(), "/items", nil)
	elapsed := time.Since(started)
	if err == nil {
		t.Fatal("Get() = nil; want rate-limit exhaustion when the refill wait hits the deadline")
	}
	var limited *platform.RateLimitedError
	if !errors.As(err, &limited) {
		t.Fatalf("Get() = %v; want RateLimitedError, not a wrapped deadline", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Get() = %v; deadline during the post-budget wait must not stay a timeout error", err)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("elapsed %s; the deadline should stop the 1s refill wait", elapsed)
	}
	if calls != 4 {
		t.Fatalf("calls = %d, want 4 (retry policy) before the refill wait times out", calls)
	}
}

func TestRetrySafety_Persistent429IsBoundedRateLimitedError(t *testing.T) {
	for _, timeout := range []time.Duration{0, 10 * time.Second} {
		t.Run(timeout.String(), func(t *testing.T) {
			var calls int
			c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				resp := retryResponse(req, http.StatusTooManyRequests)
				resp.Header.Set("Retry-After", "0")
				return resp, nil
			}))
			c.HTTPClient.Timeout = timeout

			started := time.Now()
			_, err := c.Get(context.Background(), "/items", nil)
			elapsed := time.Since(started)
			if err == nil {
				t.Fatal("Get() = nil; want RateLimitedError")
			}
			var limited *platform.RateLimitedError
			if !errors.As(err, &limited) {
				t.Fatalf("Get() = %v; want RateLimitedError", err)
			}
			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Get() = %v; persistent 429 must not surface as a deadline", err)
			}
			if calls != 5 {
				t.Fatalf("calls = %d, want 4 budget attempts plus one post-refill request", calls)
			}
			if elapsed < 900*time.Millisecond {
				t.Fatalf("elapsed %s, want the single 1s refill wait", elapsed)
			}
			if elapsed > 3*time.Second {
				t.Fatalf("elapsed %s; persistent 429 must stop after one refill, not at --timeout", elapsed)
			}
		})
	}
}

func TestRetrySafety_Transient429ThenSuccess(t *testing.T) {
	var calls int
	c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls <= 2 {
			resp := retryResponse(req, http.StatusTooManyRequests)
			resp.Header.Set("Retry-After", "0")
			return resp, nil
		}
		return retryResponse(req, http.StatusOK), nil
	}))

	if _, err := c.Get(context.Background(), "/items", nil); err != nil {
		t.Fatalf("Get() = %v; two 429s then 200 must succeed", err)
	}
	if calls != 3 {
		t.Fatalf("calls = %d, want 3", calls)
	}
}

func TestRetrySafety_DeadlineDuringRetryBudgetStaysTimeout(t *testing.T) {
	var calls int
	c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		resp := retryResponse(req, http.StatusTooManyRequests)
		resp.Header.Set("Retry-After", "5")
		return resp, nil
	}))
	c.HTTPClient.Timeout = 80 * time.Millisecond

	_, err := c.Get(context.Background(), "/items", nil)
	if err == nil {
		t.Fatal("Get() = nil; want timeout during the in-budget retry wait")
	}
	var limited *platform.RateLimitedError
	if errors.As(err, &limited) {
		t.Fatalf("Get() = %v; a deadline before the retry budget is spent must stay a timeout", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Get() = %v; want context deadline exceeded", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
}

func TestRetrySafety_CancelDuringRefillIsNotRateLimited(t *testing.T) {
	var calls int
	c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		resp := retryResponse(req, http.StatusTooManyRequests)
		resp.Header.Set("Retry-After", "0")
		return resp, nil
	}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(200*time.Millisecond, cancel)

	started := time.Now()
	_, err := c.Get(ctx, "/items", nil)
	elapsed := time.Since(started)
	if err == nil {
		t.Fatal("Get() = nil; want cancellation during the refill wait")
	}
	var limited *platform.RateLimitedError
	if errors.As(err, &limited) {
		t.Fatalf("Get() = %v; cancellation must not be reported as rate limiting", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Get() = %v; want context canceled", err)
	}
	if elapsed > time.Second {
		t.Fatalf("elapsed %s; cancel should interrupt the refill wait", elapsed)
	}
	if calls != 4 {
		t.Fatalf("calls = %d, want 4 before the refill wait is canceled", calls)
	}
}

func TestRetrySafety_VerifyDoesNotRefillPersistent429(t *testing.T) {
	var calls int
	c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		resp := retryResponse(req, http.StatusTooManyRequests)
		resp.Header.Set("Retry-After", "0")
		return resp, nil
	}))
	t.Setenv("PRINTING_PRESS_VERIFY", "1")
	t.Setenv("PRINTING_PRESS_VERIFY_LIVE_HTTP", "")

	started := time.Now()
	_, err := c.Get(context.Background(), "/items", nil)
	elapsed := time.Since(started)
	var limited *platform.RateLimitedError
	if !errors.As(err, &limited) {
		t.Fatalf("Get() = %v; want RateLimitedError", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1 (verify/dogfood fail-fast)", calls)
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("elapsed %s; verify must not refill-wait", elapsed)
	}
}

func TestRetrySafety_LimiterWaitHonorsTimeout(t *testing.T) {
	var calls int
	c := newRetrySafetyClient(t, retryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return retryResponse(req, http.StatusOK), nil
	}))
	c.limiter = newRateLimiter(0.5)
	if err := c.limiter.Wait(context.Background()); err != nil {
		t.Fatalf("prime Wait() = %v", err)
	}
	c.HTTPClient.Timeout = 80 * time.Millisecond

	started := time.Now()
	_, err := c.Get(context.Background(), "/items", nil)
	elapsed := time.Since(started)
	if err == nil {
		t.Fatal("Get() = nil; want timeout during proactive limiter wait")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Get() = %v; want context deadline exceeded", err)
	}
	if calls != 0 {
		t.Fatalf("calls = %d, want 0 (cancelled during Wait before HTTP)", calls)
	}
	if elapsed > 400*time.Millisecond {
		t.Fatalf("limiter wait elapsed %s, want cancel near 80ms not the ~2s pace", elapsed)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "client", "retry_safety_test.go"), []byte(runtimeTest), 0o644))
	requireGeneratedCompiles(t, outputDir)
	runGoCommand(t, outputDir, "test", "./internal/client", "-run", "^TestRetrySafety_", "-count=1")
}

func TestGeneratedGETReplaySafeFalseEmitsMarker(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("get-replay-opt-out")
	list := apiSpec.Resources["items"].Endpoints["list"]
	list.ReplaySafe = new(false)
	apiSpec.Resources["items"].Endpoints["list"] = list

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	commandSrc := readGeneratedCLIFileContaining(t, outputDir, `"pp:path": "/items"`)
	require.Contains(t, commandSrc, `"X-Printing-Press-Replay-Safe": "false"`)
	mcpSrc := readGeneratedFile(t, outputDir, "internal", "mcp", "tools.go")
	require.Contains(t, mcpSrc, `client.ReplaySafeHeader: "false"`)
	requireGeneratedCompiles(t, outputDir)
}

func TestGeneratedBrowserBodylessWriteDoesNotReplayOnHTTP1(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("browser-bodyless-write")
	apiSpec.SpecSource = "community"
	apiSpec.Auth = spec.AuthConfig{Type: "none"}
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	clientTest := `package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"browser-bodyless-write-pp-cli/internal/config"
)

func TestBrowserBodylessKeyedPOSTSentOnce(t *testing.T) {
	t.Setenv("PRINTING_PRESS_VERIFY", "")
	t.Setenv("PRINTING_PRESS_VERIFY_LIVE_HTTP", "")
	t.Setenv("PRINTING_PRESS_DOGFOOD", "")
	var mu sync.Mutex
	posts := 0
	var contentLength int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 1 {
			t.Errorf("request proto = %d, want 1", r.ProtoMajor)
		}
		if r.URL.Path == "/warm" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		mu.Lock()
		posts++
		contentLength = r.ContentLength
		mu.Unlock()
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Errorf("response writer cannot hijack")
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		_ = conn.Close()
	}))
	srv.EnableHTTP2 = false
	srv.StartTLS()
	defer srv.Close()

	c := New(&config.Config{
		BaseURL: srv.URL,
		Path:    filepath.Join(t.TempDir(), "config.toml"),
		Headers: map[string]string{"Idempotency-Key": "synthetic-operation"},
	}, 5*time.Second, 0)
	c.NoCache = true
	httpClient, err := newHTTPClient(5*time.Second, nil, tlsSettings{Insecure: true})
	if err != nil {
		t.Fatalf("newHTTPClient: %v", err)
	}
	c.HTTPClient = httpClient

	if _, _, err := c.do(context.Background(), http.MethodGet, "/warm", nil, nil, nil); err != nil {
		t.Fatalf("warm GET: %v", err)
	}
	if _, _, err := c.do(context.Background(), http.MethodPost, "/write", nil, nil, nil); err == nil {
		t.Fatal("bodyless POST = nil error; want transport failure")
	}
	mu.Lock()
	defer mu.Unlock()
	if posts != 1 {
		t.Fatalf("browser bodyless keyed POST calls = %d, want 1", posts)
	}
	if contentLength != 0 {
		t.Fatalf("browser bodyless POST ContentLength = %d, want 0", contentLength)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "client", "browser_bodyless_write_test.go"), []byte(clientTest), 0o644))
	requireGeneratedCompiles(t, outputDir)
	runGoCommand(t, outputDir, "test", "./internal/client", "-run", "TestBrowserBodylessKeyedPOSTSentOnce", "-count=1")
}

func TestGeneratedReadOnlyPutPatchDispatchUsesQueryHelpers(t *testing.T) {
	t.Parallel()

	readOnlyEndpoint := func(method, contentType string, headers bool) spec.Endpoint {
		endpoint := spec.Endpoint{
			Method:             method,
			Path:               "/query",
			Description:        "Read query results",
			RequestContentType: contentType,
			Meta:               map[string]string{"mcp:read-only": "true"},
			Body:               []spec.Param{{Name: "filter", Type: "string"}},
		}
		if contentType == "multipart/form-data" {
			endpoint.Body = append(endpoint.Body, spec.Param{Name: "document", Type: "string", Format: "binary"})
		}
		if headers {
			endpoint.HeaderOverrides = []spec.RequiredHeader{{Name: "Accept", Value: "application/json"}}
		}
		return endpoint
	}

	endpoints := map[string]spec.Endpoint{
		"readPutJSON":        readOnlyEndpoint(http.MethodPut, "application/json", false),
		"readPatchJSON":      readOnlyEndpoint(http.MethodPatch, "application/json", true),
		"readPutForm":        readOnlyEndpoint(http.MethodPut, "application/x-www-form-urlencoded", true),
		"readPatchForm":      readOnlyEndpoint(http.MethodPatch, "application/x-www-form-urlencoded", false),
		"readPutMultipart":   readOnlyEndpoint(http.MethodPut, "multipart/form-data", false),
		"readPatchMultipart": readOnlyEndpoint(http.MethodPatch, "multipart/form-data", true),
		"updateWidget": {
			Method: http.MethodPut, Path: "/widgets/{id}", Description: "Update a widget",
			Body: []spec.Param{{Name: "name", Type: "string"}},
		},
		"patchWidget": {
			Method: http.MethodPatch, Path: "/widgets/{id}", Description: "Patch a widget",
			Body: []spec.Param{{Name: "name", Type: "string"}},
		},
	}

	apiSpec := minimalSpec("readonly-put-patch")
	apiSpec.Resources = map[string]spec.Resource{
		"typed": {Description: "Typed endpoints", Endpoints: endpoints},
	}
	for name, endpoint := range endpoints {
		if name == "updateWidget" || name == "patchWidget" {
			continue
		}
		apiSpec.Resources["promoted"+name] = spec.Resource{
			Description: "Promoted endpoint",
			Endpoints:   map[string]spec.Endpoint{name: endpoint},
		}
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	clientSrc := readGeneratedFile(t, outputDir, "internal", "client", "client.go")
	for _, want := range []string{
		`func (c *Client) PutQueryWithParams(`,
		`func (c *Client) PutQueryFormWithParams(`,
		`func (c *Client) PutQueryMultipartWithParams(`,
		`func (c *Client) PatchQueryWithParams(`,
		`func (c *Client) PatchQueryFormWithParams(`,
		`func (c *Client) PatchQueryMultipartWithParams(`,
		`return c.doRead(ctx, "PUT"`,
		`return c.doRead(ctx, "PATCH"`,
	} {
		require.Contains(t, clientSrc, want)
	}

	var typedSrc, promotedSrc strings.Builder
	entries, err := os.ReadDir(filepath.Join(outputDir, "internal", "cli"))
	require.NoError(t, err)
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".go" {
			continue
		}
		src := readGeneratedFile(t, outputDir, "internal", "cli", entry.Name())
		if strings.HasPrefix(entry.Name(), "promoted_") {
			promotedSrc.WriteString(src)
		} else if strings.Contains(src, `"pp:endpoint": "typed.`) {
			typedSrc.WriteString(src)
		}
	}

	for surface, src := range map[string]string{
		"typed endpoint":   typedSrc.String(),
		"promoted command": promotedSrc.String(),
	} {
		for _, want := range []string{
			"c.PutQueryWithParams(",
			"c.PatchQueryWithParamsAndHeaders(",
			"c.PutQueryFormWithParamsAndHeaders(",
			"c.PatchQueryFormWithParams(",
			"c.PutQueryMultipartWithParams(",
			"c.PatchQueryMultipartWithParamsAndHeaders(",
		} {
			require.Contains(t, src, want, "%s must route through %s", surface, want)
		}
	}
	require.Contains(t, typedSrc.String(), "c.PutWithParams(")
	require.Contains(t, typedSrc.String(), "c.PatchWithParams(")

	mcpSrc := readGeneratedFile(t, outputDir, "internal", "mcp", "tools.go")
	for _, want := range []string{
		"c.PutQueryWithParams(ctx, path, params, bodyArgs)",
		"c.PatchQueryWithParamsAndHeaders(ctx, path, params, bodyArgs, headers)",
		"c.PutQueryFormWithParams(ctx, path, params, formFields)",
		"c.PatchQueryFormWithParamsAndHeaders(ctx, path, params, formFields, headers)",
		"c.PutQueryMultipartWithParams(ctx, path, params, multipartFields, multipartFileFields)",
		"c.PatchQueryMultipartWithParamsAndHeaders(ctx, path, params, multipartFields, multipartFileFields, headers)",
	} {
		require.Contains(t, mcpSrc, want)
	}
	require.Contains(t, mcpSrc, "data, _, err = c.PutWithParams(ctx, path, params, bodyArgs)")
	require.Contains(t, mcpSrc, "data, _, err = c.PatchWithParams(ctx, path, params, bodyArgs)")

	requireGeneratedCompiles(t, outputDir)
}

func TestGeneratedSessionInvalidationRetrySafety(t *testing.T) {
	t.Parallel()

	apiSpec := canonicalSessionHandshakeSpec()
	apiSpec.Name = "retry-safety-session"
	apiSpec.Auth.InvalidateOnStatus = []int{http.StatusUnauthorized, http.StatusInternalServerError}
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	const runtimeTest = `package client

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"retry-safety-session-pp-cli/internal/config"
)

type sessionRetryRoundTripFunc func(*http.Request) (*http.Response, error)

func (fn sessionRetryRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func sessionRetryResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func newSessionRetrySafetyClient(t *testing.T, transport http.RoundTripper) (*Client, *int) {
	t.Helper()
	t.Setenv("PRINTING_PRESS_VERIFY", "")
	t.Setenv("PRINTING_PRESS_VERIFY_LIVE_HTTP", "")
	t.Setenv("PRINTING_PRESS_DOGFOOD", "")
	c := New(&config.Config{
		BaseURL: "https://api.example.invalid",
		Path:    filepath.Join(t.TempDir(), "config.toml"),
	}, time.Second, 0)
	c.NoCache = true
	c.HTTPClient = &http.Client{Transport: transport}
	c.Session.token = "token-one"

	handshakeCalls := 0
	c.Session.client = &http.Client{Transport: sessionRetryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		handshakeCalls++
		return sessionRetryResponse(req, http.StatusOK, "token-two"), nil
	})}
	return c, &handshakeCalls
}

func TestSessionRetrySafety_MutatingMethodDoesNotInvalidateAndRetryServerError(t *testing.T) {
	var calls int
	c, handshakeCalls := newSessionRetrySafetyClient(t, sessionRetryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return sessionRetryResponse(req, http.StatusInternalServerError, "{}"), nil
	}))

	_, status, err := c.do(context.Background(), http.MethodPost, "/items", nil, map[string]string{"name": "one"}, nil)
	if err == nil || status != http.StatusInternalServerError {
		t.Fatalf("do(POST) = status %d, error %v; want HTTP 500 error", status, err)
	}
	if calls != 1 {
		t.Fatalf("POST calls = %d, want 1", calls)
	}
	if *handshakeCalls != 0 {
		t.Fatalf("handshake calls = %d, want 0", *handshakeCalls)
	}
	if token := c.Session.Token(); token != "token-one" {
		t.Fatalf("session token = %q, want original token", token)
	}
}

func TestSessionRetrySafety_ReplaySafeRequestsInvalidateAndRetryServerError(t *testing.T) {
	tests := []struct {
		name string
		do   func(*Client) (int, error)
	}{
		{
			name: "GET",
			do: func(c *Client) (int, error) {
				_, status, err := c.do(context.Background(), http.MethodGet, "/items", nil, nil, nil)
				return status, err
			},
		},
		{
			name: "read-only POST",
			do: func(c *Client) (int, error) {
				_, status, err := c.doRead(context.Background(), http.MethodPost, "/search", nil, map[string]string{"query": "one"}, nil)
				return status, err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls int
			c, handshakeCalls := newSessionRetrySafetyClient(t, sessionRetryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return sessionRetryResponse(req, http.StatusInternalServerError, "{}"), nil
				}
				return sessionRetryResponse(req, http.StatusOK, "{}"), nil
			}))

			status, err := tt.do(c)
			if err != nil || status != http.StatusOK {
				t.Fatalf("request = status %d, error %v; want HTTP 200", status, err)
			}
			if calls != 2 {
				t.Fatalf("request calls = %d, want 2", calls)
			}
			if *handshakeCalls != 2 {
				t.Fatalf("handshake calls = %d, want bootstrap and token fetch", *handshakeCalls)
			}
		})
	}
}

func TestSessionRetrySafety_MutatingMethodRetriesAuthRejection(t *testing.T) {
	var calls int
	c, handshakeCalls := newSessionRetrySafetyClient(t, sessionRetryRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return sessionRetryResponse(req, http.StatusUnauthorized, "{}"), nil
		}
		return sessionRetryResponse(req, http.StatusCreated, "{}"), nil
	}))

	_, status, err := c.do(context.Background(), http.MethodPost, "/items", nil, map[string]string{"name": "one"}, nil)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("do(POST) = status %d, error %v; want HTTP 201", status, err)
	}
	if calls != 2 {
		t.Fatalf("POST calls = %d, want 2", calls)
	}
	if *handshakeCalls != 2 {
		t.Fatalf("handshake calls = %d, want bootstrap and token fetch", *handshakeCalls)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "client", "session_retry_safety_test.go"), []byte(runtimeTest), 0o644))

	runGoCommand(t, outputDir, "test", "./internal/client", "-run", "^TestSessionRetrySafety_", "-count=1")
}

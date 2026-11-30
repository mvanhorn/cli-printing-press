package bench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mvanhorn/cli-printing-press/v4/internal/cartridge"
)

// Entry stores one real head-to-head measured benchmark comparing a Cartridge
// execution against a background browser capture of the same target page.
type Entry struct {
	App            string  `json:"app"`
	Command        string  `json:"command"`
	URL            string  `json:"url,omitempty"`
	Runs           int     `json:"runs"`
	CartridgeMS    int64   `json:"cartridge_ms"`
	CartridgeBytes int     `json:"cartridge_bytes"`
	CartridgeToks  int     `json:"cartridge_tokens"`
	BrowserMS      int64   `json:"browser_ms"`
	BrowserBytes   int     `json:"browser_bytes"`
	BrowserToks    int     `json:"browser_tokens"`
	SpeedupX       float64 `json:"speedup_x,omitempty"`
	TokenReduction float64 `json:"token_reduction_pct,omitempty"`
	BrowserSource  string  `json:"browser_source"`
	MeasuredAt     string  `json:"measured_at"`
}

// Store is the on-disk ~/.pp/bench.json file holding real measured savings per app.
type Store struct {
	SchemaVersion int              `json:"schema_version"`
	Entries       map[string]Entry `json:"entries"`
}

// Options configures a `pp bench <app> <command>` run.
type Options struct {
	Params         map[string]string
	Runs           int
	Limit          int
	BrowserCapture func(ctx context.Context, targetURL string) (bytesCount int, latencyMS int64, source string, err error)
	HTTPClient     *http.Client
}

// DefaultPath returns ~/.pp/bench.json (respecting PP_HOME).
func DefaultPath() (string, error) {
	home, err := cartridge.HomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "bench.json"), nil
}

// Load reads ~/.pp/bench.json, returning an empty store when it does not exist.
func Load(path string) (*Store, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &Store{SchemaVersion: 1, Entries: map[string]Entry{}}, nil
		}
		return nil, err
	}
	var st Store
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("parsing bench store %s: %w", path, err)
	}
	if st.Entries == nil {
		st.Entries = map[string]Entry{}
	}
	return &st, nil
}

// Save atomically persists the benchmark store to disk with 0600 permissions
// via a sibling temp file + fsync + rename so concurrent readers never see
// truncated JSON.
func Save(path string, st *Store) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	st.SchemaVersion = 1
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')

	tmpFile, err := os.CreateTemp(dir, ".bench-*.tmp")
	if err != nil {
		return fmt.Errorf("creating temp bench store: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("chmod temp bench store: %w", err)
	}
	if _, err := tmpFile.Write(raw); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("writing temp bench store: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("syncing temp bench store: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("closing temp bench store: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("committing bench store: %w", err)
	}
	cleanup = false
	return nil
}

// UpdateStore acquires an exclusive lockfile around Load -> mutate -> atomic
// Save so parallel `pp bench` invocations never overwrite each other's updates.
func UpdateStore(path string, fn func(*Store) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("creating bench store dir: %w", err)
	}
	unlock, err := acquireBenchLock(path+".lock", 10*time.Second)
	if err != nil {
		return fmt.Errorf("locking benchmark store: %w", err)
	}
	defer unlock()

	st, err := Load(path)
	if err != nil {
		return fmt.Errorf("loading benchmark store: %w", err)
	}
	if err := fn(st); err != nil {
		return err
	}
	if err := Save(path, st); err != nil {
		return fmt.Errorf("saving benchmark store: %w", err)
	}
	return nil
}

func acquireBenchLock(lockPath string, timeout time.Duration) (func(), error) {
	deadline := time.Now().Add(timeout)
	for {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
			_ = f.Close()
			return func() { _ = os.Remove(lockPath) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if info, statErr := os.Stat(lockPath); statErr == nil && time.Since(info.ModTime()) > 60*time.Second {
			_ = os.Remove(lockPath)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out waiting for lock %s", lockPath)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

// Lookup returns the latest measured benchmark entry for an app (if any).
func Lookup(app string) (*Entry, bool) {
	path, err := DefaultPath()
	if err != nil {
		return nil, false
	}
	st, err := Load(path)
	if err != nil {
		return nil, false
	}
	key := strings.ToLower(strings.TrimSpace(app))
	if e, ok := st.Entries[key]; ok {
		return &e, true
	}
	for k, e := range st.Entries {
		if strings.HasPrefix(k, key+".") {
			copyEntry := e
			return &copyEntry, true
		}
	}
	return nil, false
}

// Run executes a real read-only head-to-head latency + byte/token benchmark
// between a Cartridge command and a background browser DOM capture, persisting
// median results into ~/.pp/bench.json under a file lock.
func Run(ctx context.Context, c *cartridge.Cartridge, cmdName string, opts Options) (*Entry, error) {
	if c == nil {
		return nil, errors.New("cartridge is required")
	}
	cmd, ok := c.Commands[cmdName]
	if !ok {
		return nil, fmt.Errorf("unknown command %q on cartridge %q", cmdName, c.Name)
	}
	if c.IsMutating(cmdName) {
		return nil, fmt.Errorf("refusing to benchmark mutating command %s.%s", c.Name, cmdName)
	}
	runs := opts.Runs
	if runs <= 0 {
		runs = 1
	}

	targetURL, err := resolveBenchURL(c, cmd, opts.Params)
	if err != nil {
		return nil, err
	}

	var (
		cartLatencies []int64
		cartSizes     []int
	)
	for range runs {
		start := time.Now()
		res, err := cartridge.Execute(ctx, c, cmdName, cartridge.RunOptions{
			Params:     opts.Params,
			Compact:    true,
			Limit:      opts.Limit,
			NoAutoHeal: true,
			HTTPClient: opts.HTTPClient,
		})
		if err != nil {
			return nil, fmt.Errorf("cartridge benchmark failed: %w", err)
		}
		elapsed := time.Since(start).Milliseconds()
		encoded, err := json.Marshal(res.Data)
		if err != nil {
			return nil, err
		}
		cartLatencies = append(cartLatencies, max(elapsed, 1))
		cartSizes = append(cartSizes, len(encoded))
	}

	captureFn := opts.BrowserCapture
	if captureFn == nil {
		captureFn = func(callCtx context.Context, u string) (int, int64, string, error) {
			return defaultBrowserCapture(callCtx, c, u, opts.HTTPClient)
		}
	}

	var (
		browserLatencies []int64
		browserSizes     []int
		browserSource    string
	)
	for range runs {
		bBytes, bMS, src, err := captureFn(ctx, targetURL)
		if err != nil {
			return nil, fmt.Errorf("browser baseline capture failed: %w", err)
		}
		browserLatencies = append(browserLatencies, max(bMS, 1))
		browserSizes = append(browserSizes, max(bBytes, 1))
		browserSource = src
	}

	medCartMS := medianInt64(cartLatencies)
	medCartBytes := medianInt(cartSizes)
	medBrowserMS := medianInt64(browserLatencies)
	medBrowserBytes := medianInt(browserSizes)

	cartToks := max(medCartBytes/4, 1)
	browserToks := max(medBrowserBytes/4, 1)

	speedup := math.Round((float64(medBrowserMS)/float64(max(medCartMS, 1)))*10) / 10
	tokenRed := 0.0
	if browserToks > 0 {
		tokenRed = math.Round((1.0-float64(cartToks)/float64(browserToks))*1000) / 10
	}

	entry := Entry{
		App:            c.Name,
		Command:        cmdName,
		URL:            targetURL,
		Runs:           runs,
		CartridgeMS:    medCartMS,
		CartridgeBytes: medCartBytes,
		CartridgeToks:  cartToks,
		BrowserMS:      medBrowserMS,
		BrowserBytes:   medBrowserBytes,
		BrowserToks:    browserToks,
		SpeedupX:       speedup,
		TokenReduction: tokenRed,
		BrowserSource:  browserSource,
		MeasuredAt:     time.Now().UTC().Format(time.RFC3339),
	}

	path, err := DefaultPath()
	if err != nil {
		return nil, fmt.Errorf("resolving benchmark store path: %w", err)
	}
	if err := UpdateStore(path, func(st *Store) error {
		st.Entries[strings.ToLower(c.Name)] = entry
		st.Entries[strings.ToLower(c.Name+"."+cmdName)] = entry
		return nil
	}); err != nil {
		return nil, err
	}
	return &entry, nil
}

// resolveBenchURL selects a benchmark URL strictly constrained to c.Trust.AllowedHosts.
// Untrusted Homepage values are rejected so benchmarking can never contact hosts
// outside the cartridge's allowlist, and `{param}` placeholders are expanded
// from provided params or defaults before checking validity.
func resolveBenchURL(c *cartridge.Cartridge, cmd cartridge.CommandSpec, provided map[string]string) (string, error) {
	candidates := []string{c.Homepage, cmd.URL}
	if len(cmd.Steps) > 0 {
		candidates = append(candidates, cmd.Steps[0].URL)
	}
	for _, raw := range candidates {
		trimmed := expandBenchURLTemplate(strings.TrimSpace(raw), cmd.Params, provided)
		if trimmed == "" || strings.Contains(trimmed, "{") || strings.Contains(trimmed, "}") {
			continue
		}
		u, err := url.Parse(trimmed)
		if err != nil || u.Hostname() == "" {
			continue
		}
		if c.HostAllowed(u.Hostname()) {
			return trimmed, nil
		}
	}
	return "", fmt.Errorf("no benchmark URL within trust.allowed_hosts (%v) for cartridge %q", c.Trust.AllowedHosts, c.Name)
}

func expandBenchURLTemplate(raw string, specs map[string]cartridge.ParamSpec, provided map[string]string) string {
	if !strings.Contains(raw, "{") {
		return raw
	}
	out := raw
	for name, spec := range specs {
		val := strings.TrimSpace(provided[name])
		if val == "" {
			val = strings.TrimSpace(spec.Default)
		}
		if val != "" {
			out = strings.ReplaceAll(out, "{"+name+"}", url.PathEscape(val))
		}
	}
	for name, val := range provided {
		if trimmed := strings.TrimSpace(val); trimmed != "" {
			out = strings.ReplaceAll(out, "{"+name+"}", url.PathEscape(trimmed))
		}
	}
	return out
}

func defaultBrowserCapture(ctx context.Context, c *cartridge.Cartridge, targetURL string, baseClient *http.Client) (int, int64, string, error) {
	parsed, err := url.Parse(targetURL)
	if err != nil || parsed.Hostname() == "" || !c.HostAllowed(parsed.Hostname()) {
		return 0, 0, "", fmt.Errorf("benchmark target URL %q is not in trust.allowed_hosts", targetURL)
	}

	// Build a host-allowlisted HTTP client for preflight and HTTP baseline fallback.
	transport := http.DefaultTransport
	if baseClient != nil && baseClient.Transport != nil {
		transport = baseClient.Transport
	}
	safeClient := &http.Client{
		Transport: transport,
		Timeout:   20 * time.Second,
		CheckRedirect: func(next *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("stopped after 5 redirects")
			}
			if !c.HostAllowed(next.URL.Hostname()) {
				return fmt.Errorf("benchmark redirect to disallowed host %q blocked by trust.allowed_hosts", next.URL.Hostname())
			}
			if len(via) > 0 && !strings.EqualFold(via[len(via)-1].URL.Hostname(), next.URL.Hostname()) {
				next.Header.Del("Cookie")
				next.Header.Del("Authorization")
			}
			return nil
		},
	}

	// Prefer a real background Ardia browser snapshot capture (zero focus steal)
	// only when no custom test HTTPClient was injected and Ardia is on PATH.
	if baseClient == nil {
		if ardiaBin, err := exec.LookPath("ardia"); err == nil {
			// Preflight redirects against trust.allowed_hosts before Ardia navigates.
			if preflightErr := preflightBenchRedirects(ctx, c, targetURL, transport); preflightErr != nil {
				return 0, 0, "", preflightErr
			}
			start := time.Now()
			sessionID := fmt.Sprintf("pp-bench-%d", time.Now().UnixNano())
			runArdia := func(callCtx context.Context, args ...string) ([]byte, error) {
				full := append([]string{"browse", "--session", sessionID, "--no-changes", "--no-content-boundaries", "--full"}, args...)
				proc := exec.CommandContext(callCtx, ardiaBin, full...)
				proc.Env = append(os.Environ(), "ARDIA_BACKGROUND=1")
				return proc.CombinedOutput()
			}
			if _, openErr := runArdia(ctx, "open", targetURL); openErr == nil {
				defer func() {
					cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					_, _ = runArdia(cleanCtx, "close", "--all")
				}()
				landedOut, lErr := runArdia(ctx, "get", "url")
				if lErr == nil {
					if lu, pErr := url.Parse(strings.TrimSpace(string(landedOut))); pErr == nil && lu.Hostname() != "" && !c.HostAllowed(lu.Hostname()) {
						return 0, 0, "", fmt.Errorf("benchmark browser landed on disallowed host %q", lu.Hostname())
					}
				}
				snapOut, snapErr := runArdia(ctx, "snapshot")
				if snapErr == nil && len(snapOut) > 0 {
					return len(snapOut), time.Since(start).Milliseconds(), "ardia-snapshot", nil
				}
			}
		}
	}

	// Host-allowlisted HTTP HTML baseline fallback.
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return 0, 0, "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)")
	resp, err := safeClient.Do(req)
	if err != nil {
		return 0, 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, 0, "", fmt.Errorf("baseline URL %s returned HTTP %d (refusing to record error page as benchmark)", targetURL, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return 0, 0, "", err
	}
	return len(raw), time.Since(start).Milliseconds(), "http-html-baseline", nil
}

func preflightBenchRedirects(ctx context.Context, c *cartridge.Cartridge, rawURL string, transport http.RoundTripper) error {
	if transport == nil {
		transport = http.DefaultTransport
	}
	cur := rawURL
	for range 5 {
		parsed, err := url.Parse(cur)
		if err != nil || parsed.Hostname() == "" || !c.HostAllowed(parsed.Hostname()) {
			return fmt.Errorf("benchmark URL %q is outside trust.allowed_hosts", cur)
		}
		reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodHead, cur, nil)
		if err != nil {
			cancel()
			return nil
		}
		resp, err := transport.RoundTrip(req)
		cancel()
		if err != nil {
			return nil
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			loc := strings.TrimSpace(resp.Header.Get("Location"))
			if loc == "" {
				return fmt.Errorf("benchmark redirect HTTP %d missing Location", resp.StatusCode)
			}
			next, err := parsed.Parse(loc)
			if err != nil || next == nil || next.Hostname() == "" {
				return fmt.Errorf("benchmark redirect has invalid Location %q", loc)
			}
			if !c.HostAllowed(next.Hostname()) {
				return fmt.Errorf("benchmark redirect to disallowed host %q blocked by trust.allowed_hosts", next.Hostname())
			}
			cur = next.String()
			continue
		}
		return nil
	}
	return errors.New("benchmark preflight stopped after 5 redirects")
}

func medianInt64(vals []int64) int64 {
	if len(vals) == 0 {
		return 0
	}
	cp := append([]int64(nil), vals...)
	slices.Sort(cp)
	return cp[len(cp)/2]
}

func medianInt(vals []int) int {
	if len(vals) == 0 {
		return 0
	}
	cp := append([]int(nil), vals...)
	slices.Sort(cp)
	return cp[len(cp)/2]
}

package bench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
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

// Save writes the benchmark store to disk with 0600 permissions.
func Save(path string, st *Store) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	st.SchemaVersion = 1
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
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
// median results into ~/.pp/bench.json.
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

	targetURL := resolveBenchURL(c, cmd)
	captureFn := opts.BrowserCapture
	if captureFn == nil {
		captureFn = func(callCtx context.Context, u string) (int, int64, string, error) {
			return defaultBrowserCapture(callCtx, u, opts.HTTPClient)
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
	st, err := Load(path)
	if err != nil {
		return nil, fmt.Errorf("loading benchmark store: %w", err)
	}
	st.Entries[strings.ToLower(c.Name)] = entry
	st.Entries[strings.ToLower(c.Name+"."+cmdName)] = entry
	if err := Save(path, st); err != nil {
		return nil, fmt.Errorf("saving benchmark store: %w", err)
	}
	return &entry, nil
}

func resolveBenchURL(c *cartridge.Cartridge, cmd cartridge.CommandSpec) string {
	if strings.TrimSpace(c.Homepage) != "" {
		return strings.TrimSpace(c.Homepage)
	}
	if strings.TrimSpace(cmd.URL) != "" {
		return strings.TrimSpace(cmd.URL)
	}
	if len(cmd.Steps) > 0 {
		return strings.TrimSpace(cmd.Steps[0].URL)
	}
	return ""
}

func defaultBrowserCapture(ctx context.Context, targetURL string, client *http.Client) (int, int64, string, error) {
	if targetURL == "" {
		return 0, 0, "", errors.New("no benchmark URL available")
	}
	// Prefer a real background Ardia browser snapshot capture (zero focus steal).
	if ardiaBin, err := exec.LookPath("ardia"); err == nil {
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
			snapOut, snapErr := runArdia(ctx, "snapshot")
			if snapErr == nil && len(snapOut) > 0 {
				return len(snapOut), time.Since(start).Milliseconds(), "ardia-snapshot", nil
			}
		}
	}

	// Fallback: direct full HTML fetch so headless CI / non-Ardia hosts still get real byte measurements.
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return 0, 0, "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)")
	resp, err := client.Do(req)
	if err != nil {
		return 0, 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return 0, 0, "", err
	}
	return len(raw), time.Since(start).Milliseconds(), "http-html-baseline", nil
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

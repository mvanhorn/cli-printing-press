package registry

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mvanhorn/cli-printing-press/v4/internal/bench"
	"github.com/mvanhorn/cli-printing-press/v4/internal/cartridge"
	"github.com/mvanhorn/cli-printing-press/v4/internal/shellargs"
)

const (
	DefaultRegistryURL     = "https://raw.githubusercontent.com/mvanhorn/printing-press-library/main/registry.json"
	DefaultReleaseBaseURL  = "https://github.com/mvanhorn/printing-press-library/releases/download"
	DefaultSkillBaseURL    = "https://raw.githubusercontent.com/mvanhorn/printing-press-library/main/cli-skills"
	CacheTTL               = 6 * time.Hour
	CapabilityShoppingCart = "shopping_cart"
)

// Catalog mirrors printing-press-library's registry.json v2 schema.
type Catalog struct {
	SchemaVersion int     `json:"schema_version"`
	Entries       []Entry `json:"entries"`
}

// Entry represents one printed CLI in the Printing Press Library.
type Entry struct {
	Name         string       `json:"name"`
	Category     string       `json:"category"`
	API          string       `json:"api"`
	Description  string       `json:"description"`
	Homepage     string       `json:"homepage,omitempty"`
	SearchTerms  []string     `json:"search_terms,omitempty"`
	Capabilities []string     `json:"capabilities,omitempty"`
	Retailers    []string     `json:"retailers,omitempty"`
	Path         string       `json:"path"`
	Release      *ReleaseInfo `json:"release,omitempty"`
	MCP          *MCPInfo     `json:"mcp,omitempty"`
	Printer      string       `json:"printer,omitempty"`
	PrinterName  string       `json:"printer_name,omitempty"`
}

// ReleaseInfo describes the prebuilt binary release metadata for an entry.
type ReleaseInfo struct {
	CLIName      string `json:"cli_name"`
	Version      string `json:"version"`
	ReleasedAt   string `json:"released_at"`
	SourceCommit string `json:"source_commit"`
}

// MCPInfo summarizes an entry's MCP readiness and auth requirements.
type MCPInfo struct {
	Binary     string   `json:"binary"`
	Transports []string `json:"transports"`
	ToolCount  int      `json:"tool_count"`
	AuthType   string   `json:"auth_type"`
	EnvVars    []string `json:"env_vars"`
	MCPReady   string   `json:"mcp_ready"`
}

// Client manages catalog caching, search, URL fast-path routing, and zero-Go
// prebuilt binary installation.
type Client struct {
	RegistryURL    string
	ReleaseBaseURL string
	SkillBaseURL   string
	HTTPClient     *http.Client
	CachePath      string
	LocalRepoPath  string
}

// NewClient creates a registry client rooted under ~/.pp/cache/registry.json.
func NewClient() (*Client, error) {
	home, err := cartridge.HomeDir()
	if err != nil {
		return nil, err
	}
	userHome, _ := os.UserHomeDir()
	localRepo := ""
	if userHome != "" {
		candidate := filepath.Join(userHome, "printing-press-library", "registry.json")
		if _, err := os.Stat(candidate); err == nil {
			localRepo = candidate
		}
	}
	return &Client{
		RegistryURL:    DefaultRegistryURL,
		ReleaseBaseURL: DefaultReleaseBaseURL,
		SkillBaseURL:   DefaultSkillBaseURL,
		HTTPClient:     &http.Client{Timeout: 3 * time.Minute},
		CachePath:      filepath.Join(home, "cache", "registry.json"),
		LocalRepoPath:  localRepo,
	}, nil
}

// Load fetches the catalog from fresh cache or GitHub raw URL, falling back to
// stale cache or a local printing-press-library clone only when offline.
func (c *Client) Load(ctx context.Context, forceRefresh bool) (*Catalog, error) {
	if !forceRefresh && c.CachePath != "" {
		if info, err := os.Stat(c.CachePath); err == nil && time.Since(info.ModTime()) < CacheTTL {
			if cat, err := readCatalogFile(c.CachePath); err == nil {
				return cat, nil
			}
		}
	}

	if c.RegistryURL != "" {
		metaCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(metaCtx, http.MethodGet, c.RegistryURL, nil)
		if err != nil {
			return nil, err
		}
		resp, err := c.httpClient().Do(req)
		if err == nil {
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode == http.StatusOK {
				raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
				if readErr == nil {
					var cat Catalog
					if json.Unmarshal(raw, &cat) == nil && len(cat.Entries) > 0 {
						if c.CachePath != "" {
							_ = os.MkdirAll(filepath.Dir(c.CachePath), 0o700)
							_ = os.WriteFile(c.CachePath, raw, 0o600)
						}
						return &cat, nil
					}
				}
			}
		}
	}

	// Offline fallback to stale cache or local repo.
	if c.CachePath != "" {
		if cat, err := readCatalogFile(c.CachePath); err == nil {
			return cat, nil
		}
	}
	if c.LocalRepoPath != "" {
		if cat, err := readCatalogFile(c.LocalRepoPath); err == nil {
			return cat, nil
		}
	}
	return &Catalog{SchemaVersion: 2}, nil
}

func (c *Client) loadCachedCatalog() *Catalog {
	cat, err := c.LoadCachedOnly()
	if err != nil {
		return nil
	}
	return cat
}

func catalogRouteDecision(trimmed, host string, match *Entry, alternatives []string, fallback string) *RouteDecision {
	_, isInstalled := InstalledBinaryPath(match.Name)
	var examples []string
	if isInstalled {
		examples = ExtractSkillExamples(match.Name, 4)
	}
	return &RouteDecision{
		Matched:         true,
		Input:           trimmed,
		Host:            host,
		App:             match.Name,
		Mode:            "prebuilt-binary",
		Installed:       isInstalled,
		Description:     match.Description,
		Examples:        examples,
		Alternatives:    alternatives,
		MCPCall:         map[string]any{"tool": "pp_run", "arguments": map[string]any{"app": match.Name, "command": "--help"}},
		RecommendedCmd:  fmt.Sprintf("pp run %s --help", match.Name),
		InstallCmd:      fmt.Sprintf("pp use %s", match.Name),
		BrowserFallback: fallback,
		EstimatedSavings: &SavingsEstimate{
			BrowserMS:     4500,
			PPMS:          180,
			BrowserTokens: 12000,
			PPTokens:      180,
		},
	}
}

// Search ranks catalog entries matching query and optional category.
func (c *Client) Search(cat *Catalog, query, category string, limit int) []Entry {
	if cat == nil {
		return nil
	}
	q := strings.ToLower(strings.TrimSpace(query))
	catFilter := strings.ToLower(strings.TrimSpace(category))

	type scored struct {
		entry Entry
		score int
	}
	var hits []scored
	for _, e := range cat.Entries {
		if catFilter != "" && strings.ToLower(e.Category) != catFilter {
			continue
		}
		if q == "" {
			hits = append(hits, scored{entry: e, score: 1})
			continue
		}
		score := scoreEntry(e, q)
		if score > 0 {
			hits = append(hits, scored{entry: e, score: score})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].entry.Name < hits[j].entry.Name
	})
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]Entry, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.entry)
	}
	return out
}

func scoreEntry(e Entry, q string) int {
	name := strings.ToLower(e.Name)
	if name == q || name+"-pp-cli" == q {
		return 100
	}
	score := 0
	if strings.Contains(name, q) {
		score += 50
	}
	if strings.Contains(strings.ToLower(e.Homepage), q) {
		score += 35
	}
	if strings.Contains(strings.ToLower(e.Description), q) {
		score += 20
	}
	if strings.Contains(strings.ToLower(e.Category), q) {
		score += 15
	}
	for _, term := range e.SearchTerms {
		if strings.Contains(strings.ToLower(term), q) {
			score += 10
			break
		}
	}
	return score
}

// RouteDecision tells a browser/computer-use agent (Ardia, OpenCode Browse,
// Claude Code, OpenClaw, Hermes, Codex) whether to take the 50ms Printing Press
// fast path instead of opening a browser tab.
type RouteDecision struct {
	Matched          bool             `json:"matched"`
	Input            string           `json:"input"`
	Host             string           `json:"host,omitempty"`
	App              string           `json:"app,omitempty"`
	Mode             string           `json:"mode,omitempty"` // "cartridge", "prebuilt-binary", "browser-fallback"
	Installed        bool             `json:"installed"`
	Description      string           `json:"description,omitempty"`
	Commands         []string         `json:"commands,omitempty"`
	Examples         []string         `json:"examples,omitempty"`
	Alternatives     []string         `json:"alternatives,omitempty"`
	MCPCall          map[string]any   `json:"mcp_call,omitempty"`
	MCPHint          string           `json:"mcp_hint,omitempty"`
	RecommendedCmd   string           `json:"recommended_cmd,omitempty"`
	InstallCmd       string           `json:"install_cmd,omitempty"`
	CompileCmd       string           `json:"compile_cmd,omitempty"`
	BrowserFallback  string           `json:"browser_fallback,omitempty"`
	WebMCPHint       string           `json:"webmcp_hint,omitempty"`
	EstimatedSavings *SavingsEstimate `json:"estimated_savings,omitempty"`
}

// SavingsEstimate gives agents concrete latency/token numbers for choosing PP over pixels.
type SavingsEstimate struct {
	BrowserMS     int    `json:"browser_ms"`
	PPMS          int    `json:"pp_ms"`
	BrowserTokens int    `json:"browser_tokens"`
	PPTokens      int    `json:"pp_tokens"`
	Measured      bool   `json:"measured,omitempty"`
	MeasuredAt    string `json:"measured_at,omitempty"`
}

// LoadCachedOnly reads the local registry cache file, falling back to
// LocalRepoPath when no cache file is available, without making any network
// requests. Returns os.ErrNotExist when neither local file exists.
func (c *Client) LoadCachedOnly() (*Catalog, error) {
	var firstErr error
	if c.CachePath != "" {
		cat, err := readCatalogFile(c.CachePath)
		if err == nil {
			return cat, nil
		}
		firstErr = err
	}
	if c.LocalRepoPath != "" {
		cat, err := readCatalogFile(c.LocalRepoPath)
		if err == nil {
			return cat, nil
		}
		if firstErr == nil || errors.Is(firstErr, os.ErrNotExist) {
			firstErr = err
		}
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return nil, os.ErrNotExist
}

// Route resolves a URL or intent string against installed cartridges, built-in
// cartridges, and the 616-app PPL registry in milliseconds.
func (c *Client) Route(ctx context.Context, input string) (*RouteDecision, error) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return nil, errors.New("url or query is required")
	}

	host := extractHost(trimmed)
	fallback, compileBackend, webmcpHint := detectBrowserFallbacks(trimmed, host)

	// 1. Check installed user cartridges first.
	installed, _ := cartridge.Installed()
	for _, cart := range installed {
		if (host != "" && cart.MatchDomain(host)) || strings.EqualFold(cart.Name, trimmed) {
			return buildCartridgeDecision(trimmed, host, cart, true, fallback), nil
		}
	}

	// 2. Check embedded starter cartridges (ready immediately with zero install).
	builtins, _ := cartridge.Builtins()
	for _, cart := range builtins {
		if (host != "" && cart.MatchDomain(host)) || strings.EqualFold(cart.Name, trimmed) {
			return buildCartridgeDecision(trimmed, host, cart, true, fallback), nil
		}
	}

	// 2b. For natural-language queries (no URL host), check explicit cartridge
	// names across all installed and built-in candidates before checking the
	// catalog or falling back to topic aliases.
	if host == "" {
		for _, cart := range installed {
			if matchCartridgeName(cart, trimmed) {
				return buildCartridgeDecision(trimmed, host, cart, true, fallback), nil
			}
		}
		for _, cart := range builtins {
			if matchCartridgeName(cart, trimmed) {
				return buildCartridgeDecision(trimmed, host, cart, true, fallback), nil
			}
		}
	}

	// 3a. Check locally cached/repo registry entries without hitting the network.
	if cat := c.loadCachedCatalog(); cat != nil {
		if match, alts := matchCatalogEntry(cat, trimmed, host); match != nil {
			return catalogRouteDecision(trimmed, host, match, alts, fallback), nil
		}
	}

	// 3b. Check topic aliases on installed and built-in cartridges before
	// blocking on a cold network fetch.
	if host == "" {
		for _, cart := range installed {
			if matchCartridgeAlias(cart, trimmed) {
				return buildCartridgeDecision(trimmed, host, cart, true, fallback), nil
			}
		}
		for _, cart := range builtins {
			if matchCartridgeAlias(cart, trimmed) {
				return buildCartridgeDecision(trimmed, host, cart, true, fallback), nil
			}
		}
	}

	// 4. Cold-cache network lookup against the full Printing Press Library.
	cat, _ := c.Load(ctx, false)
	if cat != nil {
		if match, alts := matchCatalogEntry(cat, trimmed, host); match != nil {
			return catalogRouteDecision(trimmed, host, match, alts, fallback), nil
		}
	}

	compileTarget := trimmed
	if host == "" {
		compileTarget = "<url>"
	}
	return &RouteDecision{
		Matched:         false,
		Input:           trimmed,
		Host:            host,
		Mode:            "browser-fallback",
		Installed:       false,
		CompileCmd:      fmt.Sprintf("pp record --backend %s %s", compileBackend, compileTarget),
		BrowserFallback: fallback,
		WebMCPHint:      webmcpHint,
	}, nil
}

func detectBrowserFallbacks(trimmed, host string) (fallback, compileBackend, webmcpHint string) {
	target := trimmed
	if host == "" {
		target = "<url>"
	}
	if hasBinary("ardia") {
		return fmt.Sprintf("ARDIA_BACKGROUND=1 ardia browse open %s", target),
			"ardia",
			"check page-native WebMCP tools with `ARDIA_BACKGROUND=1 ardia browse tools`, or compile once with `pp record`"
	}
	if hasBinary("browse") {
		return fmt.Sprintf("browse navigate %s", target),
			"browse",
			"check page-native WebMCP tools with `browse webmcp`, or compile once with `pp record --backend browse`"
	}
	return fmt.Sprintf("ARDIA_BACKGROUND=1 ardia browse open %s", target),
		"auto",
		"install Ardia (`ardia browse`) or OpenCode `browse` for zero-popup browser fallback and recording"
}

func hasBinary(name string) bool {
	if _, err := exec.LookPath(name); err == nil {
		return true
	}
	if home, err := os.UserHomeDir(); err == nil {
		if info, err := os.Stat(filepath.Join(home, ".local", "bin", name)); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

func buildCartridgeDecision(input, host string, cart *cartridge.Cartridge, installed bool, fallback string) *RouteDecision {
	firstCmd := pickCommandName(cart, input)
	cmdNames := make([]string, 0, len(cart.Commands))
	for name := range cart.Commands {
		cmdNames = append(cmdNames, name)
	}
	sort.Strings(cmdNames)
	savings := &SavingsEstimate{
		BrowserMS:     4000,
		PPMS:          150,
		BrowserTokens: 12000,
		PPTokens:      140,
	}
	if measured, ok := bench.Lookup(cart.Name); ok {
		savings = &SavingsEstimate{
			BrowserMS:     int(measured.BrowserMS),
			PPMS:          int(measured.CartridgeMS),
			BrowserTokens: measured.BrowserToks,
			PPTokens:      measured.CartridgeToks,
			Measured:      true,
			MeasuredAt:    measured.MeasuredAt,
		}
	}
	return &RouteDecision{
		Matched:          true,
		Input:            input,
		Host:             host,
		App:              cart.Name,
		Mode:             "cartridge",
		Installed:        installed,
		Description:      cart.Description,
		Commands:         cmdNames,
		MCPCall:          map[string]any{"tool": "pp_run", "arguments": map[string]any{"app": cart.Name, "command": firstCmd, "compact": true}},
		RecommendedCmd:   fmt.Sprintf("pp run %s %s --compact", cart.Name, firstCmd),
		BrowserFallback:  fallback,
		EstimatedSavings: savings,
	}
}

func pickCommandName(cart *cartridge.Cartridge, input string) string {
	lowerInput := strings.ToLower(input)
	names := make([]string, 0, len(cart.Commands))
	for k := range cart.Commands {
		names = append(names, k)
	}
	sort.Strings(names)
	// Prefer a command name explicitly echoed in the URL path or user intent.
	for _, n := range names {
		if strings.Contains(lowerInput, strings.ToLower(n)) {
			return n
		}
	}
	for _, n := range names {
		if cart.Commands[n].SyncDefault {
			return n
		}
	}
	if len(names) > 0 {
		return names[0]
	}
	return ""
}

func matchCartridgeName(cart *cartridge.Cartridge, input string) bool {
	lower := strings.ToLower(strings.TrimSpace(input))
	if lower == "" {
		return false
	}
	tokens := splitIntentTokens(lower)
	name := strings.ToLower(cart.Name)
	if slices.Contains(tokens, name) {
		return true
	}
	// Match hyphenated names expressed with spaces (e.g. "github trending").
	return strings.Contains(name, "-") && strings.Contains(lower, strings.ReplaceAll(name, "-", " "))
}

func matchCartridgeAlias(cart *cartridge.Cartridge, input string) bool {
	lower := strings.ToLower(strings.TrimSpace(input))
	if lower == "" {
		return false
	}
	tokens := splitIntentTokens(lower)
	name := strings.ToLower(cart.Name)
	for _, alias := range cartridgeIntentAliases[name] {
		if strings.Contains(alias, " ") {
			if strings.Contains(lower, alias) {
				return true
			}
			continue
		}
		if slices.Contains(tokens, alias) {
			return true
		}
	}
	return false
}

var cartridgeIntentAliases = map[string][]string{
	"espn":            {"basketball", "football", "baseball", "hockey", "soccer", "nba", "nfl", "mlb", "nhl", "ncaa", "wnba", "mls", "scoreboard", "boxscore", "standings"},
	"hackernews":      {"hacker news", "ycombinator"},
	"weather":         {"weather", "forecast", "temperature"},
	"github-trending": {"github trending", "trending repos", "trending repositories"},
	"chrome-history":  {"chrome history", "browser history", "visited pages"},
	"techmeme":        {"techmeme", "tech news"},
	"digg":            {"digg", "di.gg"},
	"amazon-orders":   {"amazon orders", "amazon packages", "my amazon order"},
}

func splitIntentTokens(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-'
	})
}

var (
	shoppingCartActionVerbs = []string{"add", "cart", "buy", "restock", "reorder"}
	shoppingCartTopics      = []string{"grocery", "groceries"}
)

func matchCatalogEntry(cat *Catalog, input, host string) (*Entry, []string) {
	if host != "" {
		for i := range cat.Entries {
			e := &cat.Entries[i]
			if e.Homepage == "" {
				continue
			}
			eh := extractHost(e.Homepage)
			if eh != "" && (host == eh || strings.HasSuffix(host, "."+eh)) {
				return e, nil
			}
		}
	}
	// Exact slug match.
	lower := strings.ToLower(strings.TrimSpace(input))
	for i := range cat.Entries {
		e := &cat.Entries[i]
		if strings.ToLower(e.Name) == lower || strings.ToLower(e.Name)+"-pp-cli" == lower {
			return e, nil
		}
	}
	if host != "" {
		return nil, nil
	}

	tokens := splitIntentTokens(lower)
	var tokenMatches []*Entry
	seen := make(map[string]bool)
	for _, tok := range tokens {
		if len(tok) < 3 {
			continue
		}
		for i := range cat.Entries {
			e := &cat.Entries[i]
			name := strings.ToLower(e.Name)
			if name == tok && !seen[name] {
				seen[name] = true
				tokenMatches = append(tokenMatches, e)
			}
		}
	}

	// Route shopping/cart action intents to catalog entries that declare the
	// shopping_cart capability and cover the named retailer or shopping topic,
	// surfacing matched retailer CLIs in alternatives for disambiguation.
	if match, alts := matchShoppingCapabilityEntry(cat, tokens, tokenMatches); match != nil {
		return match, alts
	}

	if len(tokenMatches) == 0 {
		return nil, nil
	}
	// Prefer an already-installed binary over an uninstalled catalog match when
	// multiple apps match natural-language tokens.
	bestIdx := 0
	for i, m := range tokenMatches {
		if _, ok := InstalledBinaryPath(m.Name); ok {
			bestIdx = i
			break
		}
	}
	best := tokenMatches[bestIdx]
	var alts []string
	for i, m := range tokenMatches {
		if i != bestIdx {
			alts = append(alts, m.Name)
		}
	}
	return best, alts
}

func matchShoppingCapabilityEntry(cat *Catalog, tokens []string, tokenMatches []*Entry) (*Entry, []string) {
	if !hasAnyToken(tokens, shoppingCartActionVerbs) {
		return nil, nil
	}
	var matches []*Entry
	for i := range cat.Entries {
		e := &cat.Entries[i]
		if !entryHasCapability(e, CapabilityShoppingCart) {
			continue
		}
		if matchesAnySlugOrPhrase(e.Retailers, tokens) {
			matches = append(matches, e)
			continue
		}
		// Only fall back to topic/search-term matching when the query does not
		// name an unrelated catalog app that this entry does not cover.
		if !hasUnrelatedTokenMatch(e, tokenMatches) &&
			(hasAnyToken(tokens, shoppingCartTopics) || matchesAnySlugOrPhrase(e.SearchTerms, tokens)) {
			matches = append(matches, e)
		}
	}
	if len(matches) == 0 {
		return nil, nil
	}
	bestIdx := 0
	for i, m := range matches {
		if _, ok := InstalledBinaryPath(m.Name); ok {
			bestIdx = i
			break
		}
	}
	best := matches[bestIdx]
	seenAlt := map[string]bool{strings.ToLower(best.Name): true}
	var alts []string
	for _, m := range tokenMatches {
		key := strings.ToLower(m.Name)
		if !seenAlt[key] {
			seenAlt[key] = true
			alts = append(alts, m.Name)
		}
	}
	for i, m := range matches {
		if i == bestIdx {
			continue
		}
		key := strings.ToLower(m.Name)
		if !seenAlt[key] {
			seenAlt[key] = true
			alts = append(alts, m.Name)
		}
	}
	return best, alts
}

func entryHasCapability(e *Entry, capability string) bool {
	for _, c := range e.Capabilities {
		if strings.EqualFold(strings.TrimSpace(c), capability) {
			return true
		}
	}
	return false
}

func hasUnrelatedTokenMatch(entry *Entry, tokenMatches []*Entry) bool {
	for _, m := range tokenMatches {
		if !strings.EqualFold(m.Name, entry.Name) {
			return true
		}
	}
	return false
}

func matchesAnySlugOrPhrase(candidates, tokens []string) bool {
	for _, c := range candidates {
		if matchSlugOrPhrase(c, tokens) {
			return true
		}
	}
	return false
}

func matchSlugOrPhrase(candidate string, tokens []string) bool {
	s := strings.ToLower(strings.TrimSpace(candidate))
	if s == "" {
		return false
	}
	if slices.Contains(tokens, s) {
		return true
	}
	if strings.ContainsAny(s, "- ") {
		phrase := splitIntentTokens(strings.ReplaceAll(s, "-", " "))
		if len(phrase) > 1 {
			return containsTokenSequence(tokens, phrase)
		}
	}
	return false
}

func containsTokenSequence(tokens, seq []string) bool {
	if len(seq) == 0 || len(seq) > len(tokens) {
		return false
	}
	for i := 0; i <= len(tokens)-len(seq); i++ {
		if slices.Equal(tokens[i:i+len(seq)], seq) {
			return true
		}
	}
	return false
}

func hasAnyToken(tokens, candidates []string) bool {
	for _, c := range candidates {
		if slices.Contains(tokens, c) {
			return true
		}
	}
	return false
}

// ExtractSkillExamples parses up to max diverse, actionable CLI examples from
// an installed app's cached ~/.pp/skills/pp-<app>/SKILL.md file (0ms local read).
func ExtractSkillExamples(app string, max int) []string {
	if max <= 0 {
		max = 4
	}
	clean := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(app)), "-pp-cli")
	if clean == "" {
		return nil
	}
	ppHome, err := cartridge.HomeDir()
	if err != nil {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(ppHome, "skills", "pp-"+clean, "SKILL.md"))
	if err != nil {
		return nil
	}
	prefixes := []string{clean + "-pp-cli ", clean + " "}
	skipSubcmds := map[string]bool{
		"auth": true, "doctor": true, "capture": true, "feedback": true,
		"profile": true, "completion": true, "help": true, "version": true,
		"--help": true, "-h": true, "--version": true, "-v": true,
	}

	inFence := false
	seenSub := make(map[string]bool)
	var out []string
	var pending string
	flushLine := func(rawLine string) bool {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			return false
		}
		matchedPrefix := ""
		for _, p := range prefixes {
			if strings.HasPrefix(trimmed, p) {
				matchedPrefix = p
				break
			}
		}
		if matchedPrefix == "" {
			return false
		}
		rest := stripShellCommentAndPipe(strings.TrimSpace(strings.TrimPrefix(trimmed, matchedPrefix)))
		if rest == "" || strings.Contains(rest, "<command>") {
			return false
		}
		fields, err := shellargs.Split(rest)
		if err != nil || len(fields) == 0 {
			return false
		}
		sub := strings.ToLower(fields[0])
		if skipSubcmds[sub] || strings.HasPrefix(sub, "-") || seenSub[sub] {
			return false
		}
		// Never emit examples carrying --yes/-y since pp_run blocks them via MCP.
		if hasYesFlag(fields[1:]) {
			return false
		}
		seenSub[sub] = true
		out = append(out, clean+" "+rest)
		return len(out) >= max
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			if inFence && pending != "" {
				if flushLine(pending) {
					break
				}
				pending = ""
			}
			inFence = !inFence
			continue
		}
		if !inFence {
			continue
		}
		if pending != "" {
			if before, ok := strings.CutSuffix(trimmed, `\`); ok {
				pending += " " + strings.TrimSpace(before)
				continue
			}
			full := pending + " " + trimmed
			pending = ""
			if flushLine(full) {
				break
			}
			continue
		}
		if before, ok := strings.CutSuffix(trimmed, `\`); ok {
			pending = strings.TrimSpace(before)
			continue
		}
		if flushLine(trimmed) {
			break
		}
	}
	if pending != "" && len(out) < max {
		flushLine(pending)
	}
	return out
}

// stripShellCommentAndPipe returns the first command in s before any unquoted,
// unescaped shell comment (# at word start) or pipe (|). Single quotes, double
// quotes, and POSIX backslash escapes are respected.
func stripShellCommentAndPipe(s string) string {
	var quote byte
	escaped := false
	wordStart := true
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			escaped = false
			wordStart = false
			continue
		}
		if quote == '\'' {
			if ch == '\'' {
				quote = 0
			}
			wordStart = false
			continue
		}
		if quote == '"' {
			switch ch {
			case '\\':
				escaped = true
			case '"':
				quote = 0
			}
			wordStart = false
			continue
		}
		switch ch {
		case '\\':
			escaped = true
			wordStart = false
		case '\'', '"':
			quote = ch
			wordStart = false
		case ' ', '\t':
			wordStart = true
		case '#':
			if wordStart {
				return strings.TrimSpace(s[:i])
			}
			wordStart = false
		case '|':
			return strings.TrimSpace(s[:i])
		default:
			wordStart = false
		}
	}
	return strings.TrimSpace(s)
}

func hasYesFlag(tokens []string) bool {
	for _, tok := range tokens {
		if tok == "--" {
			break
		}
		s := strings.TrimSpace(tok)
		if len(s) < 2 || !strings.HasPrefix(s, "-") {
			continue
		}
		if strings.HasPrefix(s, "--") {
			name, _, _ := strings.Cut(strings.ToLower(s[2:]), "=")
			if name == "yes" {
				return true
			}
			continue
		}
		shortSpec, _, _ := strings.Cut(s[1:], "=")
		if shortSpec == "" || (shortSpec[0] >= '0' && shortSpec[0] <= '9') {
			continue
		}
		lowerSpec := strings.ToLower(shortSpec)
		if lowerSpec == "yes" || lowerSpec[0] == 'y' {
			return true
		}
		if isPlainShortCluster(lowerSpec) && strings.ContainsRune(lowerSpec, 'y') {
			return true
		}
	}
	return false
}

func isPlainShortCluster(s string) bool {
	if len(s) < 2 || len(s) > 4 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 'a' || s[i] > 'z' {
			return false
		}
	}
	return true
}

func extractHost(raw string) string {
	s := strings.TrimSpace(raw)
	if !strings.Contains(s, "://") && strings.Contains(s, ".") && !strings.ContainsAny(s, " \t\n") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	h := strings.ToLower(u.Hostname())
	h = strings.TrimPrefix(h, "www.")
	return h
}

// InstallResult describes what `pp use <slug>` installed.
type InstallResult struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"` // "cartridge" or "binary"
	Version   string `json:"version,omitempty"`
	Path      string `json:"path"`
	SHA256    string `json:"sha256"`
	SkillPath string `json:"skill_path,omitempty"`
	ZeroGo    bool   `json:"zero_go"`
}

// Install installs an app by slug with zero Go compiler required:
// embedded cartridge -> pinned immediately; otherwise downloads the prebuilt
// cross-platform binary from printing-press-library GitHub Releases and verifies
// its SHA-256 against checksums.txt.
func (c *Client) Install(ctx context.Context, slug string) (*InstallResult, error) {
	clean := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(slug)), "-pp-cli")
	if clean == "" {
		return nil, errors.New("app name is required")
	}

	// 1. Embedded starter cartridge?
	if raw, ok := cartridge.BuiltinRaw(clean); ok {
		cart, path, err := cartridge.InstallBytes(raw, "builtin:"+clean+".yaml")
		if err != nil {
			return nil, err
		}
		return &InstallResult{
			Name:    cart.Name,
			Kind:    "cartridge",
			Version: cart.Version,
			Path:    path,
			SHA256:  cart.SHA256,
			ZeroGo:  true,
		}, nil
	}

	// 2. Lookup in Printing Press Library catalog & download prebuilt binary.
	cat, err := c.Load(ctx, false)
	if err != nil {
		return nil, err
	}
	var entry *Entry
	for i := range cat.Entries {
		if strings.EqualFold(cat.Entries[i].Name, clean) {
			entry = &cat.Entries[i]
			break
		}
	}
	if entry == nil {
		return nil, fmt.Errorf("app %q not found in catalog (try `pp search %s` or `pp record <url>`)", clean, clean)
	}

	// Releases in printing-press-library publish binaries named `<slug>-pp-cli`,
	// even when entry.Release.CLIName omits a suffix from the slug.
	cliName := clean + "-pp-cli"
	version := "current"
	if entry.Release != nil && entry.Release.Version != "" {
		version = entry.Release.Version
	}

	assetName := releaseAssetName(cliName, runtime.GOOS, runtime.GOARCH)
	tag := clean + "-current"
	baseURL := strings.TrimRight(c.ReleaseBaseURL, "/")
	checksumsURL := fmt.Sprintf("%s/%s/checksums.txt", baseURL, tag)
	assetURL := fmt.Sprintf("%s/%s/%s", baseURL, tag, assetName)

	expectedHash, err := c.fetchExpectedChecksum(ctx, checksumsURL, assetName)
	if err != nil {
		return nil, fmt.Errorf("verifying release checksums for %s: %w", clean, err)
	}

	binBytes, err := c.downloadBytes(ctx, assetURL, 100<<20)
	if err != nil {
		return nil, fmt.Errorf("downloading prebuilt binary %s: %w", assetName, err)
	}
	actualHash := sha256Hex(binBytes)
	if expectedHash != "" && !strings.EqualFold(expectedHash, actualHash) {
		return nil, fmt.Errorf("checksum mismatch for %s: expected %s, got %s", assetName, expectedHash, actualHash)
	}

	home, err := cartridge.HomeDir()
	if err != nil {
		return nil, err
	}
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		return nil, err
	}
	localName := cliName
	if runtime.GOOS == "windows" {
		localName += ".exe"
	}
	destPath := filepath.Join(binDir, localName)

	// Best-effort focused SKILL.md download (network, outside the app lock).
	var skillBytes []byte
	if c.SkillBaseURL != "" {
		skillURL := fmt.Sprintf("%s/pp-%s/SKILL.md", strings.TrimRight(c.SkillBaseURL, "/"), clean)
		if b, err := c.downloadBytes(ctx, skillURL, 2<<20); err == nil && len(b) > 0 {
			skillBytes = b
		}
	}

	lockPath, err := cartridge.LockfilePath()
	if err != nil {
		return nil, err
	}

	// Hold a per-app lock while publishing the binary, its skill and its pin so
	// concurrent installs of the same app cannot interleave: the binary on disk
	// and the lockfile pin always come from the same install.
	skillPath := ""
	installLock := filepath.Join(home, "locks", "install-"+clean+".lock")
	err = cartridge.WithFileLock(installLock, 2*time.Minute, func() error {
		if err := writeExecutableAtomic(binDir, destPath, binBytes); err != nil {
			return err
		}
		if len(skillBytes) > 0 {
			skillDir := filepath.Join(home, "skills", "pp-"+clean)
			if os.MkdirAll(skillDir, 0o700) == nil {
				target := filepath.Join(skillDir, "SKILL.md")
				if os.WriteFile(target, skillBytes, 0o600) == nil {
					skillPath = target
				}
			}
		}
		return cartridge.UpdateLockfile(lockPath, func(lf *cartridge.Lockfile) error {
			lf.Pin(cartridge.LockEntry{
				Kind:    "binary",
				Name:    clean,
				Version: version,
				SHA256:  actualHash,
				Path:    destPath,
				Source:  assetURL,
			})
			return nil
		})
	})
	if err != nil {
		return nil, err
	}

	return &InstallResult{
		Name:      clean,
		Kind:      "binary",
		Version:   version,
		Path:      destPath,
		SHA256:    actualHash,
		SkillPath: skillPath,
		ZeroGo:    true,
	}, nil
}

// writeExecutableAtomic writes data to a uniquely named temp file in dir and
// renames it over destPath, so a concurrent writer never shares the temp path.
func writeExecutableAtomic(dir, destPath string, data []byte) error {
	f, err := os.CreateTemp(dir, "."+filepath.Base(destPath)+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := f.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		cleanup()
		return err
	}
	return nil
}

// InstalledBinaryPath locates a previously installed prebuilt PPL binary under ~/.pp/bin/.
func InstalledBinaryPath(slug string) (string, bool) {
	home, err := cartridge.HomeDir()
	if err != nil {
		return "", false
	}
	clean := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(slug)), "-pp-cli")
	name := clean + "-pp-cli"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	p := filepath.Join(home, "bin", name)
	if info, err := os.Stat(p); err == nil && !info.IsDir() {
		return p, true
	}
	return "", false
}

// VerifyInstalledBinary checks the SHA-256 of an installed prebuilt binary
// against ~/.pp/lock.json, failing closed on missing pin, corrupt lockfile, or
// digest mismatch.
func VerifyInstalledBinary(slug, binPath string) error {
	lockPath, err := cartridge.LockfilePath()
	if err != nil {
		return fmt.Errorf("resolving lockfile path: %w", err)
	}
	lf, err := cartridge.LoadLockfile(lockPath)
	if err != nil {
		return fmt.Errorf("loading lockfile for binary verification: %w", err)
	}
	return lf.VerifyBinary(slug, binPath)
}

// LookupEntry finds an exact catalog entry by app slug.
func (c *Client) LookupEntry(ctx context.Context, slug string) (*Entry, error) {
	clean := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(slug)), "-pp-cli")
	if clean == "" {
		return nil, errors.New("app slug is required")
	}
	cat, err := c.Load(ctx, false)
	if err != nil {
		return nil, err
	}
	for i := range cat.Entries {
		if strings.EqualFold(cat.Entries[i].Name, clean) {
			cp := cat.Entries[i]
			return &cp, nil
		}
	}
	return nil, fmt.Errorf("app %q not found in printing-press-library catalog", clean)
}

// EnsureInstalled enables zero-install auto-hydration for all 616+ library apps:
// if the binary is already installed, it verifies its SHA-256 pin and returns it;
// otherwise it confirms exact slug membership in registry.json, downloads and
// SHA-256-verifies the prebuilt binary, pins it in lock.json, and returns the path.
func (c *Client) EnsureInstalled(ctx context.Context, slug string) (string, bool, error) {
	clean := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(slug)), "-pp-cli")
	if clean == "" {
		return "", false, errors.New("app slug is required")
	}
	if binPath, ok := InstalledBinaryPath(clean); ok {
		if err := VerifyInstalledBinary(clean, binPath); err != nil {
			return "", false, err
		}
		return binPath, false, nil
	}
	if _, err := c.LookupEntry(ctx, clean); err != nil {
		return "", false, err
	}
	res, err := c.Install(ctx, clean)
	if err != nil {
		return "", false, err
	}
	if err := VerifyInstalledBinary(clean, res.Path); err != nil {
		return "", false, err
	}
	return res.Path, true, nil
}

func releaseAssetName(cliName, goos, goarch string) string {
	name := fmt.Sprintf("%s-%s-%s", cliName, goos, goarch)
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

func (c *Client) fetchExpectedChecksum(ctx context.Context, checksumsURL, assetName string) (string, error) {
	metaCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	raw, err := c.downloadBytes(metaCtx, checksumsURL, 1<<20)
	if err != nil {
		return "", err
	}
	scanner := bufio.NewScanner(strings.NewReader(string(raw)))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		target := strings.TrimPrefix(fields[1], "*")
		if target == assetName {
			return fields[0], nil
		}
	}
	return "", fmt.Errorf("asset %q not listed in checksums.txt", assetName)
}

func (c *Client) downloadBytes(ctx context.Context, rawURL string, maxBytes int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "pp/2.0 (Printing Press Local Runtime)")
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d from %s", resp.StatusCode, rawURL)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("download from %s exceeds %d-byte limit", rawURL, maxBytes)
	}
	return data, nil
}

func (c *Client) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 3 * time.Minute}
}

func readCatalogFile(path string) (*Catalog, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cat Catalog
	if err := json.Unmarshal(raw, &cat); err != nil {
		return nil, err
	}
	return &cat, nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

package registry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mvanhorn/cli-printing-press/v4/internal/cartridge"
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

func TestRouteMatchesBuiltinCatalogAndFallback(t *testing.T) {
	isolatePP(t)

	cat := Catalog{
		SchemaVersion: 2,
		Entries: []Entry{
			{
				Name:         "instacart",
				Category:     "commerce",
				Description:  "Instacart GraphQL CLI",
				Homepage:     "https://www.instacart.com",
				Capabilities: []string{CapabilityShoppingCart},
				Retailers:    []string{"costco"},
			},
			{
				Name:        "doordash",
				Category:    "commerce",
				Description: "DoorDash delivery CLI",
				Homepage:    "https://www.doordash.com",
			},
			{
				Name:        "costco",
				Category:    "commerce",
				Description: "Costco warehouse receipt history CLI",
				Homepage:    "https://www.costco.com",
			},
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(cat)
	}))
	defer srv.Close()

	client := &Client{
		RegistryURL: srv.URL,
		CachePath:   filepath.Join(t.TempDir(), "registry.json"),
	}

	// 1. Embedded starter cartridge match.
	espnDec, err := client.Route(context.Background(), "https://www.espn.com/nba/scoreboard")
	require.NoError(t, err)
	assert.True(t, espnDec.Matched)
	assert.Equal(t, "espn", espnDec.App)
	assert.Equal(t, "cartridge", espnDec.Mode)
	assert.True(t, espnDec.Installed)
	assert.Contains(t, espnDec.Commands, "scoreboard")
	assert.Contains(t, espnDec.Commands, "schedule")
	assert.Contains(t, espnDec.Commands, "summary")
	require.NotNil(t, espnDec.MCPCall)
	assert.Equal(t, "pp_run", espnDec.MCPCall["tool"])

	// 1b. Built-in v2 cartridges (instacart, techmeme, digg, amazon-orders) match directly.
	instaDec, err := client.Route(context.Background(), "https://www.instacart.com/store/costco")
	require.NoError(t, err)
	assert.True(t, instaDec.Matched)
	assert.Equal(t, "instacart", instaDec.App)
	assert.Equal(t, "cartridge", instaDec.Mode)
	assert.True(t, instaDec.Installed)
	assert.Contains(t, instaDec.Commands, "search")
	assert.Contains(t, instaDec.Commands, "carts")
	assert.Contains(t, instaDec.Commands, "add")

	// 2. Catalog-only homepage match routes to prebuilt-binary.
	ddDec, err := client.Route(context.Background(), "https://www.doordash.com/home")
	require.NoError(t, err)
	assert.True(t, ddDec.Matched)
	assert.Equal(t, "doordash", ddDec.App)
	assert.Equal(t, "prebuilt-binary", ddDec.Mode)
	assert.Equal(t, "pp use doordash", ddDec.InstallCmd)
	require.NotNil(t, ddDec.MCPCall)
	assert.Equal(t, "pp_run", ddDec.MCPCall["tool"])
	ddArgs, ok := ddDec.MCPCall["arguments"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "doordash", ddArgs["app"])
	assert.Equal(t, "--help", ddArgs["command"])

	// 3. Unknown site falls back with compile command and WebMCP hint.
	unkDec, err := client.Route(context.Background(), "https://unknown-portal.example/dashboard")
	require.NoError(t, err)
	assert.False(t, unkDec.Matched)
	assert.Contains(t, unkDec.CompileCmd, "pp record --backend ")
	assert.NotEmpty(t, unkDec.WebMCPHint)

	// 4. Natural-language intents match built-in cartridges cleanly without URLs.
	nlSports, err := client.Route(context.Background(), "who won the arizona wildcats men's college basketball game")
	require.NoError(t, err)
	assert.True(t, nlSports.Matched)
	assert.Equal(t, "espn", nlSports.App)
	assert.Equal(t, "cartridge", nlSports.Mode)

	nlHN, err := client.Route(context.Background(), "top 5 stories on hacker news right now")
	require.NoError(t, err)
	assert.True(t, nlHN.Matched)
	assert.Equal(t, "hackernews", nlHN.App)
	assert.Equal(t, "cartridge", nlHN.Mode)

	// Explicit named apps (both built-in and catalog) must beat topic aliases.
	namedBeatsTopic, err := client.Route(context.Background(), "hackernews stories about basketball")
	require.NoError(t, err)
	assert.True(t, namedBeatsTopic.Matched)
	assert.Equal(t, "hackernews", namedBeatsTopic.App)

	catalogBeatsTopic, err := client.Route(context.Background(), "instacart basketball snacks")
	require.NoError(t, err)
	assert.True(t, catalogBeatsTopic.Matched)
	assert.Equal(t, "instacart", catalogBeatsTopic.App)

	// 5. Grocery/cart action verbs route to instacart over retailer receipt CLIs
	// and surface the retailer CLI in alternatives plus installed skill examples.
	ppHome, err := cartridge.HomeDir()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(ppHome, "bin"), 0o700))
	instaBinName := "instacart-pp-cli"
	if runtime.GOOS == "windows" {
		instaBinName += ".exe"
	}
	require.NoError(t, os.WriteFile(filepath.Join(ppHome, "bin", instaBinName), []byte("#!/bin/sh\n"), 0o755))
	skillDir := filepath.Join(ppHome, "skills", "pp-instacart")
	require.NoError(t, os.MkdirAll(skillDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(
		"```bash\ninstacart auth login\ninstacart add costco \"2% milk\" \\\n  --dry-run --json # add\ninstacart delete old --yes --json\ninstacart cart show costco --json\n```\n",
	), 0o600))

	milkRoute, err := client.Route(context.Background(), "Can you add 2% milk to Costco?")
	require.NoError(t, err)
	assert.True(t, milkRoute.Matched)
	assert.Equal(t, "instacart", milkRoute.App)
	assert.True(t, milkRoute.Installed)
	assert.Contains(t, milkRoute.Alternatives, "costco")
	assert.Equal(t, []string{
		`instacart add costco "2% milk" --dry-run --json`,
		`instacart cart show costco --json`,
	}, milkRoute.Examples)

	// Non-cart Costco queries (including "grocery receipts") still route to costco.
	receiptRoute, err := client.Route(context.Background(), "show my Costco grocery receipts")
	require.NoError(t, err)
	assert.True(t, receiptRoute.Matched)
	assert.Equal(t, "costco", receiptRoute.App)
}

func TestZeroGoPrebuiltBinaryInstallVerifiesChecksum(t *testing.T) {
	isolatePP(t)

	fakeBin := []byte("#!/bin/sh\necho hello\n")
	sum := sha256.Sum256(fakeBin)
	goodHash := hex.EncodeToString(sum[:])
	asset := releaseAssetName("acme-pp-cli", runtime.GOOS, runtime.GOARCH)

	cat := Catalog{
		SchemaVersion: 2,
		Entries: []Entry{
			{
				Name:        "acme",
				Category:    "developer-tools",
				Description: "Acme CLI",
				Release:     &ReleaseInfo{CLIName: "acme-pp-cli", Version: "2026.11.1"},
			},
		},
	}

	tamperChecksum := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/registry.json":
			_ = json.NewEncoder(w).Encode(cat)
		case "/releases/acme-current/checksums.txt":
			h := goodHash
			if tamperChecksum {
				h = "0000000000000000000000000000000000000000000000000000000000000000"
			}
			_, _ = fmt.Fprintf(w, "%s  %s\n", h, asset)
		case "/releases/acme-current/" + asset:
			_, _ = w.Write(fakeBin)
		case "/skills/pp-acme/SKILL.md":
			_, _ = w.Write([]byte("# Acme Skill\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := &Client{
		RegistryURL:    srv.URL + "/registry.json",
		ReleaseBaseURL: srv.URL + "/releases",
		SkillBaseURL:   srv.URL + "/skills",
		CachePath:      filepath.Join(t.TempDir(), "registry.json"),
	}

	res, err := client.Install(context.Background(), "acme")
	require.NoError(t, err)
	assert.Equal(t, "binary", res.Kind)
	assert.Equal(t, goodHash, res.SHA256)
	assert.True(t, res.ZeroGo)
	assert.NotEmpty(t, res.SkillPath)

	binPath, ok := InstalledBinaryPath("acme")
	require.True(t, ok)
	assert.Equal(t, res.Path, binPath)

	// Tampered checksum must fail closed.
	tamperChecksum = true
	_, err = client.Install(context.Background(), "acme")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "checksum mismatch")
}

func TestEnsureInstalledAutoHydratesCatalogAppOnce(t *testing.T) {
	isolatePP(t)

	fakeBin := []byte("#!/bin/sh\necho hydrated\n")
	sum := sha256.Sum256(fakeBin)
	goodHash := hex.EncodeToString(sum[:])
	asset := releaseAssetName("hyd-pp-cli", runtime.GOOS, runtime.GOARCH)

	cat := Catalog{
		SchemaVersion: 2,
		Entries: []Entry{
			{
				Name:        "hyd",
				Category:    "productivity",
				Description: "Hydrated app",
				Release:     &ReleaseInfo{CLIName: "hyd-pp-cli", Version: "2026.11.1"},
			},
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/registry.json":
			_ = json.NewEncoder(w).Encode(cat)
		case "/releases/hyd-current/checksums.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n", goodHash, asset)
		case "/releases/hyd-current/" + asset:
			_, _ = w.Write(fakeBin)
		case "/skills/pp-hyd/SKILL.md":
			_, _ = w.Write([]byte("# Hyd Skill\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := &Client{
		RegistryURL:    srv.URL + "/registry.json",
		ReleaseBaseURL: srv.URL + "/releases",
		SkillBaseURL:   srv.URL + "/skills",
		CachePath:      filepath.Join(t.TempDir(), "registry.json"),
	}

	// First call auto-hydrates.
	p1, downloaded1, err := client.EnsureInstalled(context.Background(), "hyd")
	require.NoError(t, err)
	assert.True(t, downloaded1)
	assert.FileExists(t, p1)

	// Second call reuses verified pin without re-downloading.
	p2, downloaded2, err := client.EnsureInstalled(context.Background(), "hyd")
	require.NoError(t, err)
	assert.False(t, downloaded2)
	assert.Equal(t, p1, p2)

	// Unknown slug fails closed.
	_, _, err = client.EnsureInstalled(context.Background(), "not-in-catalog")
	require.Error(t, err)
}

func TestRouteGithubRepoURLSkipsTrendingAndTopicAliasSkipsNetwork(t *testing.T) {
	isolatePP(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))

	emptySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schema_version":2,"entries":[]}`))
	}))
	defer emptySrv.Close()

	c := &Client{
		RegistryURL: emptySrv.URL + "/registry.json",
		HTTPClient:  emptySrv.Client(),
		CachePath:   filepath.Join(t.TempDir(), "missing-cache.json"),
	}

	dec, err := c.Route(context.Background(), "https://github.com/org/repo/issues/1")
	require.NoError(t, err)
	assert.False(t, dec.Matched)
	assert.NotEqual(t, "github-trending", dec.App)

	dec, err = c.Route(context.Background(), "github-trending")
	require.NoError(t, err)
	assert.True(t, dec.Matched)
	assert.Equal(t, "github-trending", dec.App)

	dec, err = c.Route(context.Background(), "trending repos")
	require.NoError(t, err)
	assert.True(t, dec.Matched)
	assert.Equal(t, "github-trending", dec.App)

	var hits atomic.Int32
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		<-r.Context().Done()
	}))
	defer slowSrv.Close()

	slowClient := &Client{
		RegistryURL: slowSrv.URL + "/registry.json",
		HTTPClient:  &http.Client{Timeout: 5 * time.Second},
		CachePath:   filepath.Join(t.TempDir(), "cold-cache.json"),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	dec, err = slowClient.Route(ctx, "nba scores")
	require.NoError(t, err)
	assert.True(t, dec.Matched)
	assert.Equal(t, "espn", dec.App)
	assert.Zero(t, hits.Load(), "topic alias match must not wait on remote catalog fetch")
}

func TestInstallUsesSlugBinaryNameWhenCLINameDiffers(t *testing.T) {
	isolatePP(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))

	slug := "paperclip-self-hosted"
	payload := []byte("#!/bin/sh\necho ok\n")
	sumBytes := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sumBytes[:])
	expectedAsset := releaseAssetName(slug+"-pp-cli", runtime.GOOS, runtime.GOARCH)

	mux := http.NewServeMux()
	mux.HandleFunc("/registry.json", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(Catalog{
			SchemaVersion: 2,
			Entries: []Entry{{
				Name:    slug,
				Release: &ReleaseInfo{CLIName: "paperclip-pp-cli", Version: "v1.0.0"},
			}},
		})
	})
	mux.HandleFunc("/"+slug+"-current/checksums.txt", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "%s  %s\n", sumHex, expectedAsset)
	})
	mux.HandleFunc("/"+slug+"-current/"+expectedAsset, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := &Client{
		RegistryURL:    srv.URL + "/registry.json",
		ReleaseBaseURL: srv.URL,
		SkillBaseURL:   srv.URL,
		HTTPClient:     srv.Client(),
		CachePath:      filepath.Join(home, ".pp", "cache", "registry.json"),
	}
	res, err := c.Install(context.Background(), slug)
	require.NoError(t, err)
	expectedBin := slug + "-pp-cli"
	if runtime.GOOS == "windows" {
		expectedBin += ".exe"
	}
	assert.Equal(t, expectedBin, filepath.Base(res.Path))
	assert.Equal(t, sumHex, res.SHA256)
	_, err = os.Stat(res.Path)
	assert.NoError(t, err)
}

func TestConcurrentInstallsOfSameAppDoNotCollide(t *testing.T) {
	isolatePP(t)

	fakeBin := bytes.Repeat([]byte("#!/bin/sh\necho hello\n"), 64<<10)
	sum := sha256.Sum256(fakeBin)
	goodHash := hex.EncodeToString(sum[:])
	asset := releaseAssetName("acme-pp-cli", runtime.GOOS, runtime.GOARCH)

	cat := Catalog{
		SchemaVersion: 2,
		Entries: []Entry{{
			Name:        "acme",
			Category:    "developer-tools",
			Description: "Acme CLI",
			Release:     &ReleaseInfo{CLIName: "acme-pp-cli", Version: "2026.11.1"},
		}},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/registry.json":
			_ = json.NewEncoder(w).Encode(cat)
		case "/releases/acme-current/checksums.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n", goodHash, asset)
		case "/releases/acme-current/" + asset:
			_, _ = w.Write(fakeBin)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			client := &Client{
				RegistryURL:    srv.URL + "/registry.json",
				ReleaseBaseURL: srv.URL + "/releases",
				CachePath:      filepath.Join(t.TempDir(), fmt.Sprintf("registry-%d.json", i)),
			}
			_, err := client.Install(context.Background(), "acme")
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	binPath, ok := InstalledBinaryPath("acme")
	require.True(t, ok)
	got, err := os.ReadFile(binPath)
	require.NoError(t, err)
	gotSum := sha256.Sum256(got)
	assert.Equal(t, goodHash, hex.EncodeToString(gotSum[:]))

	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(binPath), "*.tmp"))
	require.NoError(t, err)
	assert.Empty(t, leftovers)
}

func TestLoadCachedOnlyFallsBackToLocalRepoPath(t *testing.T) {
	tmp := t.TempDir()
	localPath := filepath.Join(tmp, "local-registry.json")
	cachePath := filepath.Join(tmp, "cache-registry.json")

	localCat := Catalog{SchemaVersion: 2, Entries: []Entry{{Name: "local-only"}}}
	localRaw, err := json.Marshal(localCat)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(localPath, localRaw, 0o600))

	// Missing cache file falls back to LocalRepoPath without network.
	c := &Client{
		CachePath:     filepath.Join(tmp, "missing.json"),
		LocalRepoPath: localPath,
	}
	got, err := c.LoadCachedOnly()
	require.NoError(t, err)
	require.Len(t, got.Entries, 1)
	assert.Equal(t, "local-only", got.Entries[0].Name)

	// CachePath takes precedence over LocalRepoPath when both exist.
	cacheCat := Catalog{SchemaVersion: 2, Entries: []Entry{{Name: "from-cache"}}}
	cacheRaw, err := json.Marshal(cacheCat)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(cachePath, cacheRaw, 0o600))
	c.CachePath = cachePath
	got, err = c.LoadCachedOnly()
	require.NoError(t, err)
	require.Len(t, got.Entries, 1)
	assert.Equal(t, "from-cache", got.Entries[0].Name)

	// Missing both paths returns os.ErrNotExist.
	empty := &Client{
		CachePath:     filepath.Join(tmp, "nope-cache.json"),
		LocalRepoPath: filepath.Join(tmp, "nope-local.json"),
	}
	_, err = empty.LoadCachedOnly()
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestRouteCapabilityMetadataDrivesShoppingRouting(t *testing.T) {
	isolatePP(t)

	cat := Catalog{
		SchemaVersion: 2,
		Entries: []Entry{
			{
				Name:         "acme-grocer",
				Category:     "commerce",
				Description:  "Multi-store grocery cart CLI",
				Homepage:     "https://acme-grocer.example",
				SearchTerms:  []string{"pantry", "grocery"},
				Capabilities: []string{CapabilityShoppingCart},
				Retailers:    []string{"corner-mart", "fresh-foods"},
			},
			{
				Name:        "corner-mart",
				Category:    "commerce",
				Description: "Corner Mart receipt history CLI",
				Homepage:    "https://corner-mart.example",
			},
			{
				Name:        "tracker",
				Category:    "productivity",
				Description: "Issue tracker CLI",
				Homepage:    "https://tracker.example",
			},
		},
	}
	catPath := filepath.Join(t.TempDir(), "registry.json")
	raw, err := json.Marshal(cat)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(catPath, raw, 0o600))

	client := &Client{CachePath: catPath}

	// 1. Retailer relationship + shopping capability routes to acme-grocer with corner-mart as alternative.
	dec, err := client.Route(context.Background(), "add oat milk to corner-mart")
	require.NoError(t, err)
	assert.True(t, dec.Matched)
	assert.Equal(t, "acme-grocer", dec.App)
	assert.Equal(t, []string{"corner-mart"}, dec.Alternatives)

	// 2. Hyphenated retailer slug matches spaced natural-language phrase.
	dec, err = client.Route(context.Background(), "restock apples at fresh foods")
	require.NoError(t, err)
	assert.True(t, dec.Matched)
	assert.Equal(t, "acme-grocer", dec.App)

	// 3. Generic grocery/search-term shopping action routes without naming a retailer.
	dec, err = client.Route(context.Background(), "buy groceries for dinner")
	require.NoError(t, err)
	assert.True(t, dec.Matched)
	assert.Equal(t, "acme-grocer", dec.App)

	// 4. Non-cart query for the retailer still routes to the retailer CLI.
	dec, err = client.Route(context.Background(), "show my corner-mart grocery receipts")
	require.NoError(t, err)
	assert.True(t, dec.Matched)
	assert.Equal(t, "corner-mart", dec.App)

	// 5. Unrelated app named alongside a shopping verb/topic is not hijacked.
	dec, err = client.Route(context.Background(), "add grocery tag to tracker")
	require.NoError(t, err)
	assert.True(t, dec.Matched)
	assert.Equal(t, "tracker", dec.App)

	// 6. Without capability metadata in the catalog, no hardcoded app routing occurs.
	noCapCat := Catalog{
		SchemaVersion: 2,
		Entries: []Entry{
			{Name: "acme-grocer", Category: "commerce"},
			{Name: "corner-mart", Category: "commerce"},
		},
	}
	noCapPath := filepath.Join(t.TempDir(), "nocap.json")
	noCapRaw, err := json.Marshal(noCapCat)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(noCapPath, noCapRaw, 0o600))
	noCapClient := &Client{CachePath: noCapPath}

	dec, err = noCapClient.Route(context.Background(), "add oat milk to corner-mart")
	require.NoError(t, err)
	assert.True(t, dec.Matched)
	assert.Equal(t, "corner-mart", dec.App)
}

func TestExtractSkillExamplesRespectsQuotesEscapesAndSkipsYes(t *testing.T) {
	isolatePP(t)

	ppHome, err := cartridge.HomeDir()
	require.NoError(t, err)
	skillDir := filepath.Join(ppHome, "skills", "pp-demo")
	require.NoError(t, os.MkdirAll(skillDir, 0o700))

	skill := strings.Join([]string{
		"```bash",
		`demo search "issue #123" --json`,
		`demo filter "a | b" --json | jq .`,
		`demo show 'item #42 | raw' # trailing comment`,
		`demo path 'dir\' # single-quote backslash is literal`,
		`demo find "say \"hi #1\"" --json # trailing comment`,
		`demo tag \#123 \|pipe --json # escaped operators`,
		`demo note foo\ #123 --json # escaped space before hash`,
		`demo remove 1 --yes`,
		`demo purge 2 --yes=true`,
		`demo drop 3 -y`,
		`demo nuke 4 -fy`,
		`demo confirm 5 -- --yes`,
		"```",
	}, "\n") + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skill), 0o600))

	got := ExtractSkillExamples("demo", 20)
	assert.Equal(t, []string{
		`demo search "issue #123" --json`,
		`demo filter "a | b" --json`,
		`demo show 'item #42 | raw'`,
		`demo path 'dir\'`,
		`demo find "say \"hi #1\"" --json`,
		`demo tag \#123 \|pipe --json`,
		`demo note foo\ #123 --json`,
		`demo confirm 5 -- --yes`,
	}, got)
}

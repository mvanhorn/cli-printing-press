package generator

import (
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/mvanhorn/cli-printing-press/v4/internal/profiler"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFreshnessCommandPaths_PromotedResourceMirrorsRuntimeMap verifies that
// rendered freshness docs use the same command-path coverage as the generated
// auto-refresh hook, including the fallback list/get/search paths.
func TestFreshnessCommandPaths_PromotedResourceMirrorsRuntimeMap(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("hn")
	apiSpec.Cache.Enabled = true
	// `ask` has a single endpoint named `list`; the generator promotes it to
	// the resource-level command, but the runtime map still accepts the
	// fallback resource paths.
	apiSpec.Resources["ask"] = spec.Resource{
		Description: "Ask HN",
		Endpoints: map[string]spec.Endpoint{
			"list": {Method: "GET", Path: "/askstories.json"},
		},
	}

	g := &Generator{
		Spec: apiSpec,
		profile: &profiler.APIProfile{
			SyncableResources: []profiler.SyncableResource{
				{Name: "ask", Path: "/askstories.json"},
			},
		},
		PromotedResourceNames: map[string]bool{"ask": true},
		PromotedEndpointNames: map[string]string{"ask": "list"},
	}

	got := g.freshnessCommandPaths()
	assert.Equal(t, []string{
		"hn-pp-cli ask",
		"hn-pp-cli ask get",
		"hn-pp-cli ask list",
		"hn-pp-cli ask search",
	}, got, "docs should mirror auto_refresh.go.tmpl command coverage")
}

// TestFreshnessCommandPaths_MultiEndpointResourceMirrorsRuntimeMap verifies
// that docs stay aligned with auto_refresh.go.tmpl instead of independently
// deriving endpoint names from the spec.
func TestFreshnessCommandPaths_MultiEndpointResourceMirrorsRuntimeMap(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("hn")
	apiSpec.Cache.Enabled = true
	// The freshness coverage should not drift to endpoint-specific names such
	// as top/new/best; the generated hook accepts the fixed resource paths.
	apiSpec.Resources["stories"] = spec.Resource{
		Description: "Stories",
		Endpoints: map[string]spec.Endpoint{
			"top":  {Method: "GET", Path: "/topstories.json"},
			"new":  {Method: "GET", Path: "/newstories.json"},
			"best": {Method: "GET", Path: "/beststories.json"},
			"get":  {Method: "GET", Path: "/item/{itemId}.json"},
		},
	}

	g := &Generator{
		Spec: apiSpec,
		profile: &profiler.APIProfile{
			SyncableResources: []profiler.SyncableResource{
				{Name: "stories", Path: "/topstories.json"},
			},
		},
		PromotedResourceNames: map[string]bool{},
	}

	got := g.freshnessCommandPaths()
	sort.Strings(got)

	want := []string{
		"hn-pp-cli stories",
		"hn-pp-cli stories get",
		"hn-pp-cli stories list",
		"hn-pp-cli stories search",
	}
	assert.Equal(t, want, got, "should emit the runtime command coverage")

	for _, endpointPath := range []string{
		"hn-pp-cli stories best",
		"hn-pp-cli stories new",
		"hn-pp-cli stories top",
	} {
		assert.NotContains(t, got, endpointPath,
			"endpoint path %q must not appear unless auto_refresh.go.tmpl maps it", endpointPath)
	}
}

// TestFreshnessCommandPaths_CacheCommandsAdded verifies that explicit
// custom command paths declared in spec.Cache.Commands are still emitted
// alongside the syncable-resource paths.
func TestFreshnessCommandPaths_CacheCommandsAdded(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("hn")
	apiSpec.Cache.Enabled = true
	apiSpec.Cache.Commands = []spec.CacheCommand{
		{Name: "controversial", Resources: []string{"stories"}},
	}
	apiSpec.Resources["stories"] = spec.Resource{
		Description: "Stories",
		Endpoints: map[string]spec.Endpoint{
			"top": {Method: "GET", Path: "/topstories.json"},
		},
	}

	g := &Generator{
		Spec: apiSpec,
		profile: &profiler.APIProfile{
			SyncableResources: []profiler.SyncableResource{
				{Name: "stories", Path: "/topstories.json"},
			},
		},
		PromotedResourceNames: map[string]bool{"stories": true},
		PromotedEndpointNames: map[string]string{"stories": "top"},
	}

	got := g.freshnessCommandPaths()
	sort.Strings(got)

	assert.Contains(t, got, "hn-pp-cli stories",
		"bare resource path should be present")
	assert.Contains(t, got, "hn-pp-cli controversial",
		"explicit Cache.Commands entry should be emitted")
}

// TestFreshnessCommandPaths_DisabledReturnsNil verifies the early return
// when cache is disabled.
func TestFreshnessCommandPaths_DisabledReturnsNil(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("hn")
	apiSpec.Cache.Enabled = false

	g := &Generator{Spec: apiSpec, profile: &profiler.APIProfile{}}
	assert.Nil(t, g.freshnessCommandPaths(),
		"should return nil when cache is disabled")
}

// TestFreshnessCommandPaths_NoProfileReturnsNil verifies the early return
// when no profile has been computed (defensive).
func TestFreshnessCommandPaths_NoProfileReturnsNil(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("hn")
	apiSpec.Cache.Enabled = true

	g := &Generator{Spec: apiSpec, profile: nil}
	assert.Nil(t, g.freshnessCommandPaths(),
		"should return nil when profile is missing")
}

// multiWordFreshnessSpec has one resource whose Cobra name differs from its
// spec key and one whose name is the same in both places.
func multiWordFreshnessSpec(name string) *spec.APISpec {
	apiSpec := minimalSpec(name)
	apiSpec.Auth = spec.AuthConfig{Type: "none"}
	apiSpec.Cache.Enabled = true
	apiSpec.Resources["wp_types"] = spec.Resource{
		Description: "Manage types",
		Endpoints: map[string]spec.Endpoint{
			"list": {Method: "GET", Path: "/wp_types", Description: "List types"},
			"get": {Method: "GET", Path: "/wp_types/{id}", Description: "Get a type", Params: []spec.Param{
				{Name: "id", Type: "string", Required: true, Positional: true},
			}},
		},
	}
	return apiSpec
}

// TestGeneratedAutoRefreshCoversMultiWordResource runs the printed CLI: the
// hook looks commands up by CommandPath(), so a key built from the spec name
// is never found and the read skips its refresh without saying so.
func TestGeneratedAutoRefreshCoversMultiWordResource(t *testing.T) {
	t.Parallel()

	apiSpec := multiWordFreshnessSpec("multi-word-refresh")
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, gen.Generate())

	for _, doc := range []string{"README.md", "SKILL.md"} {
		content := readGeneratedFile(t, outputDir, doc)
		assert.Contains(t, content, "- `multi-word-refresh-pp-cli wp-types list`", doc)
		assert.NotContains(t, content, "multi-word-refresh-pp-cli wp_types", doc)
	}

	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "multi_word_refresh_test.go"), []byte(`package cli

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestMultiWordResourceRefreshes(t *testing.T) {
	for _, tc := range []struct {
		args     []string
		listPath string
	}{
		{[]string{"wp-types", "list"}, "/wp_types"},
		{[]string{"wp-types", "get", "1"}, "/wp_types"},
		{[]string{"items"}, "/items"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var mu sync.Mutex
			var paths []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				paths = append(paths, r.URL.Path)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == tc.listPath {
					_, _ = w.Write([]byte("[{\"id\":\"1\"}]"))
					return
				}
				_, _ = w.Write([]byte("{\"id\":\"1\"}"))
			}))
			defer srv.Close()

			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
			t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
			t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
			t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
			t.Setenv("MULTI_WORD_REFRESH_BASE_URL", srv.URL)
			t.Setenv("MULTI_WORD_REFRESH_NO_AUTO_REFRESH", "")
			t.Setenv("MULTI_WORD_REFRESH_NO_LOCAL_DATA", "")
			t.Setenv("MULTI_WORD_REFRESH_DATA_SOURCE", "")

			root := RootCmd()
			cmd, _, err := root.Find(tc.args)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := readCommandResources[cmd.CommandPath()]; !ok {
				t.Fatalf("%q is not registered for auto-refresh", cmd.CommandPath())
			}

			root.SetArgs(append(append([]string{}, tc.args...), "--json"))
			if err := root.Execute(); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			// One request refreshes the store and one serves the read.
			if len(paths) != 2 || paths[0] != tc.listPath {
				t.Fatalf("requests = %v, want a refresh of %s before the read", paths, tc.listPath)
			}
		})
	}
}
`), 0o644))
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "test", "./internal/cli", "-run", "^TestMultiWordResourceRefreshes$", "-count=1")
}

// TestFreshnessResourceCommands_MergesSharedCommandName guards the emitted map
// literal: two resources with the same Cobra name must not repeat a key.
func TestFreshnessResourceCommands_MergesSharedCommandName(t *testing.T) {
	t.Parallel()

	got := freshnessResourceCommands([]profiler.SyncableResource{
		{Name: "items"},
		{Name: "wp-types"},
		{Name: "wp_types"},
		{Name: "hidden_things", SkipAutoRefresh: true},
	})
	require.Equal(t, []freshnessResourceCommand{
		{Name: "items", Resources: []string{"items"}},
		{Name: "wp-types", Resources: []string{"wp-types", "wp_types"}},
	}, got)
	assert.Equal(t, `"wp-types", "wp_types"`, got[1].ResourcesLiteral())
}

// TestGenerateFreshnessRejectsMultiWordCommandCollision verifies that
// cache.commands is checked against Cobra names, which is what it declares.
func TestGenerateFreshnessRejectsMultiWordCommandCollision(t *testing.T) {
	t.Parallel()

	apiSpec := multiWordFreshnessSpec("multi-word-collision")
	apiSpec.Cache.Commands = []spec.CacheCommand{
		{Name: "wp-types list", Resources: []string{"wp_types"}},
	}
	err := New(apiSpec, filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))).Generate()
	require.ErrorContains(t, err, "already covered by generated resource freshness")
}

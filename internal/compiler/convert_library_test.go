package compiler

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/cartridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConvertLibraryGeneratesSignedCartridgesAndManifest(t *testing.T) {
	libDir := t.TempDir()
	outDir := t.TempDir()

	// Create two synthetic Printing Press library specs under <category>/<app>/spec.yaml.
	app1Dir := filepath.Join(libDir, "commerce", "acme-shop")
	require.NoError(t, os.MkdirAll(app1Dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(app1Dir, "spec.yaml"), []byte(`
name: acme-shop
description: Acme Shop API
base_url: https://api.acme.example
auth:
  type: cookie
  cookie_domain: .acme.example
  cookies:
    - session_id
resources:
  orders:
    endpoints:
      list:
        method: GET
        path: /v1/orders
        description: List orders
`), 0o600))

	app2Dir := filepath.Join(libDir, "news", "wire-feed")
	require.NoError(t, os.MkdirAll(app2Dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(app2Dir, "spec.yaml"), []byte(`
name: wire-feed
description: Wire news API
base_url: https://api.wire.example
auth:
  type: none
resources:
  stories:
    endpoints:
      top:
        method: GET
        path: /v1/top
        description: Top stories
`), 0o600))

	rep, err := ConvertLibrary(ConvertLibraryOptions{
		LibraryDir: libDir,
		OutDir:     outDir,
	})
	require.NoError(t, err)
	assert.Empty(t, rep.Skipped)
	assert.Equal(t, 2, rep.Converted)
	assert.Equal(t, 0, rep.SkippedCount)

	// Verify manifest and SHA-256 digests match written YAML files.
	rawManifest, err := os.ReadFile(rep.ManifestPath)
	require.NoError(t, err)
	var manifest CartridgeManifest
	require.NoError(t, json.Unmarshal(rawManifest, &manifest))
	require.Equal(t, 2, manifest.Count)

	for _, entry := range manifest.Cartridges {
		cartRaw, rErr := os.ReadFile(filepath.Join(outDir, entry.File))
		require.NoError(t, rErr)
		assert.Equal(t, cartridge.DigestBytes(cartRaw), entry.SHA256)
		loaded, pErr := cartridge.Parse(cartRaw, entry.File)
		require.NoError(t, pErr)
		assert.Equal(t, cartridge.SchemaVersionV2, loaded.Schema)
	}

	// Colliding normalized output names across two categories (cat1/foo-bar and
	// cat2/foo-bar) must not silently overwrite each other or corrupt cartridges.json.
	colLib := t.TempDir()
	colOut := t.TempDir()
	for _, catName := range []string{"cat1", "cat2"} {
		d := filepath.Join(colLib, catName, "foo-bar")
		require.NoError(t, os.MkdirAll(d, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(d, "spec.yaml"), []byte(`
name: foo-bar
description: Colliding app `+catName+`
base_url: https://api.`+catName+`.example
auth:
  type: none
resources:
  items:
    endpoints:
      list:
        method: GET
        path: /v1/items
`), 0o600))
	}
	colRep, err := ConvertLibrary(ConvertLibraryOptions{LibraryDir: colLib, OutDir: colOut})
	require.NoError(t, err)
	assert.Equal(t, 1, colRep.Converted)
	assert.Equal(t, 1, colRep.SkippedCount)
	assert.Contains(t, colRep.Skipped[0].Reason, "duplicate output cartridge name")
}

func TestCompileFromSpecFilePreservesOpenAPIErrorPast2KBPrefix(t *testing.T) {
	dir := t.TempDir()
	specPath := filepath.Join(dir, "long-header.json")
	longDesc := strings.Repeat("x", 3000)
	// Put a >3 KB leading info.description before the top-level "openapi" key
	// and omit paths so openapi.ParseFile returns an OpenAPI error rather than
	// falling back to internal spec validation ("name is required").
	content := `{"info":{"title":"Long Header API","version":"1.0.0","description":"` + longDesc + `"},"openapi":"3.0.3","paths":{}}`
	require.NoError(t, os.WriteFile(specPath, []byte(content), 0o600))

	_, err := CompileFromSpecFile(specPath, "long-header")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "name is required")
}

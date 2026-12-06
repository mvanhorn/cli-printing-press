package generator

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/require"
)

// TestGenerateShareRoundtripAcrossSnapshotTables proves the emitted share
// suite passes for an allowlist that includes sync_state and one that does
// not. The roundtrip must actually run; a skip would hide an empty assertion.
func TestGenerateShareRoundtripAcrossSnapshotTables(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("generated CLI compile tests run in the full generated-test CI lane")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatal("git is required to prove the share roundtrip")
	}

	cases := []struct {
		name   string
		tables []string
		full   bool
	}{
		{name: "without_sync_state", tables: []string{"users"}, full: true},
		{name: "with_sync_state", tables: []string{"users", "sync_state"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			apiSpec := shareRoundtripSpec(t, tc.tables)
			outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
			gen := New(apiSpec, outputDir)
			require.NoError(t, gen.Generate())

			out, err := runGoCommandOutput(t, outputDir, "test", "-count=1", "-v", "./internal/share/...")
			require.NoError(t, err, out)
			require.Contains(t, out, "--- PASS: TestShare_ExportThenImportRoundtrip")
			require.NotContains(t, out, "--- SKIP: TestShare_ExportThenImportRoundtrip")
			if tc.name == "with_sync_state" {
				require.Contains(t, out, "--- PASS: TestShare_ImportedSyncFiltersAreUnknown")
			} else {
				require.Contains(t, out, "--- PASS: TestShare_ImportClearsReplacedTableFilters")
			}
			if tc.full {
				runGoCommand(t, outputDir, "test", "-count=1", "./...")
			}
		})
	}
}

// TestGenerateShareImportClearsKebabResourceFilters proves an import that
// replaces a typed table clears the checkpoint of the resource behind it when
// the resource key ("work-items") differs from the table name ("work_items").
func TestGenerateShareImportClearsKebabResourceFilters(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("generated CLI compile tests run in the full generated-test CI lane")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatal("git is required to prove the share import")
	}
	apiSpec := shareRoundtripSpec(t, []string{"work_items"})
	users, ok := apiSpec.Resources["users"]
	require.True(t, ok, "stytch fixture lost its users resource")
	delete(apiSpec.Resources, "users")
	apiSpec.Resources["work-items"] = users
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	require.Contains(t, string(storeSrc), `"work-items": "work_items"`, "fixture must emit a typed table whose name differs from its resource key")

	inlineTest := `package share

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestShare_ImportClearsKebabResourceFilters(t *testing.T) {
	skipIfNoGit(t)
	ctx := context.Background()
	opts := Options{RepoPath: filepath.Join(t.TempDir(), "share-repo")}
	if _, err := Export(ctx, openStore(t), opts); err != nil {
		t.Fatalf("export: %v", err)
	}
	dst := openStore(t)
	if _, err := dst.DB().ExecContext(ctx, "INSERT INTO sync_state (resource_type, last_cursor, last_synced_at, total_count, last_attempt_complete, scope_key, filters_hash) VALUES ('work-items', '', '2026-01-02T03:04:05Z', 3, 1, '', '')"); err != nil {
		t.Fatal(err)
	}
	if _, err := Import(ctx, dst, opts); err != nil {
		t.Fatalf("import: %v", err)
	}
	var hash sql.NullString
	if err := dst.DB().QueryRowContext(ctx, "SELECT filters_hash FROM sync_state WHERE resource_type = 'work-items'").Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if hash.Valid {
		t.Fatalf("filters_hash of work-items after its table was replaced = %+v, want NULL", hash)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "share", "kebab_filters_test.go"), []byte(inlineTest), 0o644))
	out, err := runGoCommandOutput(t, outputDir, "test", "-count=1", "-v", "-run", "TestShare_ImportClearsKebabResourceFilters", "./internal/share/...")
	require.NoError(t, err, out)
	require.Contains(t, out, "--- PASS: TestShare_ImportClearsKebabResourceFilters")
}

func shareRoundtripSpec(t *testing.T, tables []string) *spec.APISpec {
	t.Helper()
	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "stytch.yaml"))
	require.NoError(t, err)
	apiSpec.Cache = spec.CacheConfig{Enabled: true, StaleAfter: "6h"}
	apiSpec.Share = spec.ShareConfig{
		Enabled:        true,
		SnapshotTables: tables,
	}
	return apiSpec
}

func TestShareAllowlistOmittingSyncStateValidates(t *testing.T) {
	t.Parallel()
	apiSpec := shareRoundtripSpec(t, []string{"users"})
	require.NotContains(t, apiSpec.Share.SnapshotTables, "sync_state")
	require.NoError(t, apiSpec.Validate())

	apiSpec.Share.SnapshotTables = nil
	err := apiSpec.Validate()
	require.Error(t, err)
	require.Contains(t, err.Error(), "non-empty share.snapshot_tables")
}

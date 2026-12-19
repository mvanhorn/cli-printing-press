package generator

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/profiler"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/require"
)

// TestGeneratedStoreMigratesExponentNumericIDs exercises the emitted store,
// not the template text. A pre-4.18 database keys numeric ids with
// fmt %v ("1.234567e+06"). Opening it with the current binary rewrites
// those keys from each row's own JSON and leaves a string id that merely
// contains "e+" alone.
func TestGeneratedStoreMigratesExponentNumericIDs(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("numeric-id-migration")
	apiSpec.Auth = spec.AuthConfig{Type: "none"}
	apiSpec.Learn.Disabled = true
	apiSpec.Resources = map[string]spec.Resource{
		"accounts": {
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:   "GET",
					Path:     "/accounts",
					Response: spec.ResponseDef{Type: "array", Item: "Account"},
					IDField:  "id",
				},
			},
		},
		"transactions": {
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:   "GET",
					Path:     "/accounts/{account_id}/transactions",
					Response: spec.ResponseDef{Type: "array", Item: "Transaction"},
					IDField:  "id",
					Walker: &spec.WalkerConfig{
						Parent:   "accounts",
						KeyField: "id",
						KeyParam: "account_id",
					},
				},
			},
		},
		"branches": {
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:   "GET",
					Path:     "/branches",
					Response: spec.ResponseDef{Type: "array", Item: "Branch"},
					IDField:  "id",
				},
			},
		},
		"widgets": {
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:   "GET",
					Path:     "/widgets",
					Response: spec.ResponseDef{Type: "array", Item: "Widget"},
					IDField:  "id",
				},
			},
		},
	}
	textFields := []spec.TypeField{
		{Name: "name", Type: "string"},
		{Name: "description", Type: "string"},
		{Name: "summary", Type: "string"},
	}
	apiSpec.Types = map[string]spec.TypeDef{
		"Account": {Fields: append([]spec.TypeField{{Name: "id", Type: "string"}}, textFields...)},
		"Transaction": {Fields: append([]spec.TypeField{
			{Name: "id", Type: "string"},
			{Name: "parent_id", Type: "string"},
			{Name: "account_id", Type: "string"},
			{Name: "external_id", Type: "string"},
		}, textFields...)},
		"Branch": {Fields: append([]spec.TypeField{{Name: "id", Type: "string"}}, textFields...)},
		"Widget": {Fields: append([]spec.TypeField{{Name: "id", Type: "string"}}, textFields...)},
	}

	outputDir := filepath.Join(t.TempDir(), "numeric-id-migration-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	source := readGeneratedFile(t, outputDir, "internal", "store", "store.go")
	require.Contains(t, source, "const StoreSchemaVersion = 9")
	require.Contains(t, source, "const numericIDCanonicalSchemaVersion = 9")
	require.Contains(t, source, "s.migrateCanonicalNumericIDs(ctx, conn)")
	require.Contains(t, source, "WHERE (resource_type, id) > (?, ?)")
	require.Contains(t, source, "if current < numericIDCanonicalSchemaVersion")
	require.Contains(t, source, `"transactions": {"parent_id"`)
	parentKey := strings.Index(source, "s.migrateParentKeyStorageIDs(ctx, conn)")
	numeric := strings.Index(source, "s.migrateCanonicalNumericIDs(ctx, conn)")
	require.GreaterOrEqual(t, parentKey, 0)
	require.Greater(t, numeric, parentKey)

	_, thisFile, _, ok := runtime.Caller(0)
	require.True(t, ok)
	inline, err := os.ReadFile(filepath.Join(filepath.Dir(thisFile), "testdata", "numeric_id_migration_inline_test.go"))
	require.NoError(t, err)
	testPath := filepath.Join(outputDir, "internal", "store", "numeric_id_migration_test.go")
	require.NoError(t, os.WriteFile(testPath, inline, 0o644))

	requireGeneratedCompiles(t, outputDir)
	runGoCommand(t, outputDir, "test", "./internal/store", "-run", "TestMigrateCanonicalNumericIDs|TestNumericIDRewriteRules|TestNumericIDNoLegacyRowsUnchanged|TestNumericIDStringIDKeepsFTS", "-count=1")
}

func TestInjectedParentIDKeyEntriesSkipsIdentityFields(t *testing.T) {
	entries := injectedParentIDKeyEntries([]profiler.DependentResource{
		{
			Name:           "transactions",
			ParentResource: "accounts",
			ParentIDParam:  "account_id",
			PathParams: []profiler.DependentPathParam{
				{Param: "account_id", Field: "id"},
				{Param: "account_id", Field: "bare_id"},
			},
		},
		{
			Name:          "notes",
			ParentIDParam: "id",
			PathParams: []profiler.DependentPathParam{
				{Param: "id", Field: "id"},
			},
		},
		{Name: "", ParentResource: "accounts", ParentIDParam: "account_id"},
	})
	require.Equal(t, []resourceParentKeyColumnEntry{
		{Name: "notes", Values: []string{"parent_id"}},
		{Name: "transactions", Values: []string{"account_id", "accounts_id", "parent_id"}},
	}, entries)
}

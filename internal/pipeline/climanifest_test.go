package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mvanhorn/cli-printing-press/v4/internal/openapi"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/mvanhorn/cli-printing-press/v4/internal/version"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriteCLIManifest(t *testing.T) {
	dir := t.TempDir()

	m := CLIManifest{
		SchemaVersion:        CurrentCLIManifestSchemaVersion,
		GeneratedAt:          time.Date(2026, 3, 28, 15, 4, 5, 0, time.UTC),
		PrintingPressVersion: "0.4.0",
		APIName:              "notion",
		CLIName:              "notion-pp-cli",
		SpecURL:              "https://example.com/spec.json",
		SpecPath:             "/tmp/spec.json",
		SpecFormat:           "openapi3",
		SpecChecksum:         "sha256:abc123",
		RunID:                "20260328T150405Z-abcd1234",
		Category:             "productivity",
		Regions:              []string{"NL"},
		APILanguage:          "nl",
		Description:          "Notion workspace API",
	}

	err := WriteCLIManifest(dir, m)
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)

	var got CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))

	assert.Equal(t, CurrentCLIManifestSchemaVersion, got.SchemaVersion)
	assert.Equal(t, "notion", got.APIName)
	assert.Equal(t, "notion-pp-cli", got.CLIName)
	assert.Equal(t, "0.4.0", got.PrintingPressVersion)
	assert.Equal(t, "https://example.com/spec.json", got.SpecURL)
	assert.Equal(t, "/tmp/spec.json", got.SpecPath)
	assert.Equal(t, "openapi3", got.SpecFormat)
	assert.Equal(t, "sha256:abc123", got.SpecChecksum)
	assert.Equal(t, "20260328T150405Z-abcd1234", got.RunID)
	assert.Equal(t, "productivity", got.Category)
	assert.Equal(t, []string{"NL"}, got.Regions)
	assert.Equal(t, "nl", got.APILanguage)
	assert.Equal(t, "Notion workspace API", got.Description)
	assert.Equal(t, m.GeneratedAt, got.GeneratedAt)

	_, err = os.Stat(filepath.Join(dir, CLIReleaseManifestFilename))
	assert.True(t, os.IsNotExist(err), "fresh print must not emit blank %s", CLIReleaseManifestFilename)

	changelog, err := os.ReadFile(filepath.Join(dir, CLIChangelogFilename))
	require.NoError(t, err)
	assert.Contains(t, string(changelog), "printing-press-library release automation")
}

func TestReadCLIBinaryNameRejectsPathComponents(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		cliName  string
		wantName string
	}{
		{name: "valid", cliName: "notion-pp-cli", wantName: "notion-pp-cli"},
		{name: "trims whitespace", cliName: " notion-pp-cli ", wantName: "notion-pp-cli"},
		{name: "parent traversal", cliName: "../notion-pp-cli"},
		{name: "absolute path", cliName: "/tmp/notion-pp-cli"},
		{name: "backslash path", cliName: `..\\notion-pp-cli`},
		{name: "dot", cliName: "."},
		{name: "empty", cliName: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			data, err := json.Marshal(CLIManifest{CLIName: tc.cliName})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(dir, CLIManifestFilename), data, 0o644))

			assert.Equal(t, tc.wantName, ReadCLIBinaryName(dir))
		})
	}
}

func TestWriteCLIManifestPreservesResolvedAuthEnvVarsForPlatformRuntime(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "internal", "platform"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "internal", "platform", "profile.go"), []byte("package platform\n"), 0o644))
	require.NoError(t, WriteCLIManifest(dir, CLIManifest{
		SchemaVersion: CurrentCLIManifestSchemaVersion, APIName: "shopify", CLIName: "shopify-pp-cli",
		AuthType: "api_key", AuthEnvVars: []string{"SHOPIFY_ACCESS_TOKEN"},
		AuthEnvVarSpecs: []spec.AuthEnvVar{{Name: "SHOPIFY_ACCESS_TOKEN", Kind: spec.AuthEnvVarKindPerCall, Required: true, Sensitive: true}},
	}))
	got, err := ReadCLIManifest(dir)
	require.NoError(t, err)
	assert.Equal(t, []string{"SHOPIFY_ACCESS_TOKEN"}, got.AuthEnvVars)
	require.Len(t, got.AuthEnvVarSpecs, 1)
	assert.Equal(t, "SHOPIFY_ACCESS_TOKEN", got.AuthEnvVarSpecs[0].Name)
	assert.True(t, got.AuthEnvVarSpecs[0].Required)
	assert.True(t, got.AuthEnvVarSpecs[0].Sensitive)
	assert.NotContains(t, got.AuthEnvVars, "PRINTING_PRESS_CLIENT_PROFILE")
}

func TestWriteCLIManifestPreservesExistingReleaseLedger(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, CLIReleaseManifestFilename), []byte(`{"schema_version":1,"version":"2026.6.2"}`+"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, CLIChangelogFilename), []byte("# Changelog\n\n## 2026.6.2 - 2026-06-08\n\n- Existing history.\n"), 0o644))

	err := WriteCLIManifest(dir, CLIManifest{
		SchemaVersion:        1,
		PrintingPressVersion: "4.23.1",
		APIName:              "notion",
		CLIName:              "notion-pp-cli",
		RunID:                "20260608-000000",
	})
	require.NoError(t, err)

	releaseData, err := os.ReadFile(filepath.Join(dir, CLIReleaseManifestFilename))
	require.NoError(t, err)
	assert.Contains(t, string(releaseData), `"version":"2026.6.2"`)

	changelog, err := os.ReadFile(filepath.Join(dir, CLIChangelogFilename))
	require.NoError(t, err)
	assert.Contains(t, string(changelog), "Existing history")
}

func TestPersistScorecardToManifestWritesScoreAndBuiltFeatures(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, CLIManifestFilename), []byte(`{
  "schema_version": 1,
  "api_name": "example",
  "cli_name": "example-pp-cli",
  "description": "keep me"
}
`), 0o644))

	researchDir := t.TempDir()
	require.NoError(t, writeResearchJSON(&ResearchResult{
		NovelFeaturesBuilt: &[]NovelFeature{{
			Name:        "IRMAA",
			Command:     "irmaa",
			Description: "Calculate premium brackets.",
		}},
	}, researchDir))

	sc := &Scorecard{
		OverallGrade:         "A",
		UnverifiedDimensions: []string{DimLiveAPIVerification},
		Steinberger: SteinerScore{
			Percentage: 96,
			Total:      96,
		},
	}

	changed, err := PersistScorecardToManifest(filepath.Join(dir, CLIManifestFilename), sc, researchDir)
	require.NoError(t, err)
	require.True(t, changed)

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(data, &raw))

	scorecard := raw["scorecard"].(map[string]any)
	steinberger := scorecard["steinberger"].(map[string]any)
	assert.Equal(t, float64(96), steinberger["percentage"])
	assert.Equal(t, "A", steinberger["grade"])
	assert.Equal(t, []any{DimLiveAPIVerification}, scorecard["unverified_dimensions"])
	assert.Equal(t, "keep me", raw["description"])

	built := raw["novel_features_built"].([]any)
	require.Len(t, built, 1)
	assert.Equal(t, "irmaa", built[0].(map[string]any)["command"])
}

func TestPersistVerifyToManifestWritesVerifySummary(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, CLIManifestFilename), []byte(`{"schema_version":1,"api_name":"example"}`+"\n"), 0o644))

	changed, err := PersistVerifyToManifest(filepath.Join(dir, CLIManifestFilename), &VerifyReport{
		Mode:                   "live",
		Total:                  8,
		Passed:                 7,
		Failed:                 1,
		PassRate:               87.5,
		DataPipeline:           true,
		BrowserSessionRequired: true,
		BrowserSessionProof:    "valid",
		Verdict:                "WARN",
	})
	require.NoError(t, err)
	require.True(t, changed)

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(data, &raw))

	verify := raw["verify"].(map[string]any)
	assert.Equal(t, "live", verify["mode"])
	assert.Equal(t, float64(87.5), verify["pass_rate"])
	assert.Equal(t, float64(7), verify["passed"])
	assert.Equal(t, float64(8), verify["total"])
	assert.Equal(t, true, verify["data_pipeline"])
	assert.Equal(t, true, verify["browser_session_required"])
	assert.Equal(t, "valid", verify["browser_session_proof"])
	assert.Equal(t, "WARN", verify["verdict"])

	loaded, err := LoadVerifyReportFromManifest(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)
	require.NotNil(t, loaded)
	assert.Equal(t, "live", loaded.Mode)
	assert.Equal(t, 87.5, loaded.PassRate)
	assert.True(t, loaded.DataPipeline)
	assert.True(t, loaded.BrowserSessionRequired)
	assert.Equal(t, "valid", loaded.BrowserSessionProof)
}

func TestLoadVerifyReportFromManifestUsesExactPath(t *testing.T) {
	dir := t.TempDir()
	defaultPath := filepath.Join(dir, CLIManifestFilename)
	customPath := filepath.Join(dir, "custom-manifest.json")

	require.NoError(t, os.WriteFile(defaultPath, []byte(`{"schema_version":1,"verify":{"mode":"default"}}`+"\n"), 0o644))
	require.NoError(t, os.WriteFile(customPath, []byte(`{"schema_version":1,"verify":{"mode":"custom"}}`+"\n"), 0o644))

	loaded, err := LoadVerifyReportFromManifest(customPath)
	require.NoError(t, err)
	require.NotNil(t, loaded)
	assert.Equal(t, "custom", loaded.Mode)
}

func TestPersistVerifyToManifestNoopsWhenManifestMissing(t *testing.T) {
	changed, err := PersistVerifyToManifest(filepath.Join(t.TempDir(), CLIManifestFilename), &VerifyReport{
		Total:    1,
		Passed:   1,
		PassRate: 100,
		Verdict:  "PASS",
	})
	require.NoError(t, err)
	assert.False(t, changed)
}

func TestWriteCLIManifestSchemaVersionUsesCurrentContract(t *testing.T) {
	dir := t.TempDir()
	m := CLIManifest{SchemaVersion: CurrentCLIManifestSchemaVersion, APIName: "test"}

	err := WriteCLIManifest(dir, m)
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)

	var got CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, CurrentCLIManifestSchemaVersion, got.SchemaVersion)
}

func TestSanitizeManifestSpecPath(t *testing.T) {
	assert.Equal(t, "openapi.json", sanitizeManifestSpecPath("/Users/someone/Downloads/openapi.json"))
	assert.Equal(t, "https://example.com/openapi.yaml", sanitizeManifestSpecPath("https://example.com/openapi.yaml"))
	assert.Equal(t, "openapi.json", sanitizeManifestSpecPath("openapi.json"))
	// file:// URLs embed the local path, so they are basenamed too.
	assert.Equal(t, "openapi.json", sanitizeManifestSpecPath("file:///Users/someone/Downloads/openapi.json"))
}

func TestCLIManifestIsLocalDatastore(t *testing.T) {
	tests := []struct {
		name string
		m    CLIManifest
		want bool
	}{
		{name: "sqlite spec format", m: CLIManifest{SpecFormat: "sqlite"}, want: true},
		{name: "local spec format without sqlite is not enough", m: CLIManifest{SpecFormat: "local"}, want: false},
		{name: "local sqlite spec source", m: CLIManifest{SpecSource: "local-sqlite"}, want: true},
		{name: "openapi spec format", m: CLIManifest{SpecFormat: "openapi3"}, want: false},
		{name: "remote sqlite wording is not local", m: CLIManifest{SpecSource: "remote-sqlite"}, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.m.IsLocalDatastore())
		})
	}
}

func TestWriteCLIManifestOmitsEmptyOptionalFields(t *testing.T) {
	dir := t.TempDir()

	m := CLIManifest{
		SchemaVersion:        1,
		GeneratedAt:          time.Now().UTC(),
		PrintingPressVersion: "0.4.0",
		APIName:              "test",
		CLIName:              "test-pp-cli",
		SpecURL:              "https://example.com/spec.json",
		// SpecPath intentionally omitted
	}

	err := WriteCLIManifest(dir, m)
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)

	// Verify optional fields are not present in JSON
	var raw map[string]any
	require.NoError(t, json.Unmarshal(data, &raw))

	_, hasSpecPath := raw["spec_path"]
	assert.False(t, hasSpecPath, "spec_path should be omitted when empty")

	_, hasCategory := raw["category"]
	assert.False(t, hasCategory, "category should be omitted when empty")

	_, hasDescription := raw["description"]
	assert.False(t, hasDescription, "description should be omitted when empty")

	_, hasRegions := raw["regions"]
	assert.False(t, hasRegions, "regions should be omitted when empty")

	_, hasAPILanguage := raw["api_language"]
	assert.False(t, hasAPILanguage, "api_language should be omitted when empty")
}

func TestWriteCLIManifestNonexistentDir(t *testing.T) {
	err := WriteCLIManifest("/nonexistent/path", CLIManifest{})
	assert.Error(t, err)
}

func TestEnsurePatchesDir(t *testing.T) {
	dir := t.TempDir()

	err := EnsurePatchesDir(dir)
	require.NoError(t, err)

	// Fresh print ships the empty per-patch directory kept by a .gitkeep, and
	// must NOT leave behind the legacy single-array file.
	info, err := os.Stat(filepath.Join(dir, PatchesDirName))
	require.NoError(t, err)
	assert.True(t, info.IsDir(), "%s should be a directory", PatchesDirName)

	_, err = os.Stat(filepath.Join(dir, PatchesDirName, PatchesGitKeepName))
	assert.NoError(t, err, ".gitkeep should keep the empty dir tracked")

	_, err = os.Stat(filepath.Join(dir, PatchesIndexFilename))
	assert.True(t, os.IsNotExist(err), "legacy single-array file must not be emitted")
}

func TestEnsurePatchesDirPreservesExistingDir(t *testing.T) {
	dir := t.TempDir()
	patchesDir := filepath.Join(dir, PatchesDirName)
	require.NoError(t, os.Mkdir(patchesDir, 0o755))

	// Pre-place an agent-authored patch file.
	patch := []byte(`{"schema_version": 2, "id": "test-patch", "summary": "preserved across regen"}` + "\n")
	patchPath := filepath.Join(patchesDir, "test-patch.json")
	require.NoError(t, os.WriteFile(patchPath, patch, 0o644))

	// Regen must not clobber it (no .gitkeep churn either).
	require.NoError(t, EnsurePatchesDir(dir))

	got, err := os.ReadFile(patchPath)
	require.NoError(t, err)
	assert.Equal(t, patch, got, "existing patch file must be preserved byte-for-byte on regen")
}

func TestEnsurePatchesDirPreservesLegacyFile(t *testing.T) {
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, PatchesIndexFilename)

	// A CLI that still ships the legacy single-array file (older Press, or one
	// not yet normalized) must be left untouched — the public library converts
	// it post-merge, not the generator.
	preExisting := []byte(`{
  "schema_version": 1,
  "applied_at": "2026-01-15",
  "base_run_id": "20260115-000000",
  "base_printing_press_version": "3.0.0",
  "patches": [
    {"id": "test-patch", "summary": "preserved across regen"}
  ]
}
`)
	require.NoError(t, os.WriteFile(legacyPath, preExisting, 0o644))

	require.NoError(t, EnsurePatchesDir(dir))

	got, err := os.ReadFile(legacyPath)
	require.NoError(t, err)
	assert.Equal(t, preExisting, got, "existing legacy patches file must be preserved byte-for-byte on regen")
	_, err = os.Stat(filepath.Join(dir, PatchesDirName))
	assert.True(t, os.IsNotExist(err), "must not create the directory alongside a preserved legacy file")
}

func TestEnsurePatchesDirNonexistentDir(t *testing.T) {
	err := EnsurePatchesDir("/nonexistent/path/that/does/not/exist")
	assert.Error(t, err)
}

func TestWriteManifestForGenerateEmitsPatchesIndex(t *testing.T) {
	dir := t.TempDir()

	// Place an OpenAPI spec so the manifest writer has format/checksum to populate.
	specContent := []byte(`{"openapi": "3.0.0", "info": {"title": "Test"}}`)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "spec.json"), specContent, 0o644))

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "test-api",
		SpecSrcs:  []string{"https://example.com/openapi.json"},
		OutputDir: dir,
		RunID:     "20260517-091036",
	})
	require.NoError(t, err)

	// The CLI manifest and the per-patch directory (kept by .gitkeep) must land.
	// (MCPB manifest.json is conditional on populated MCP metadata, which this
	// minimal test doesn't trigger; the existing TestWriteManifestForGenerateWithSpecURL
	// siblings cover MCPB-emit cases.)
	_, err = os.Stat(filepath.Join(dir, CLIManifestFilename))
	assert.NoError(t, err, "expected %s to exist after WriteManifestForGenerate", CLIManifestFilename)
	_, err = os.Stat(filepath.Join(dir, CLIReleaseManifestFilename))
	assert.True(t, os.IsNotExist(err), "fresh print must not emit blank %s", CLIReleaseManifestFilename)
	_, err = os.Stat(filepath.Join(dir, CLIChangelogFilename))
	assert.NoError(t, err, "expected %s to exist after WriteManifestForGenerate", CLIChangelogFilename)
	_, err = os.Stat(filepath.Join(dir, PatchesDirName, PatchesGitKeepName))
	assert.NoError(t, err, "expected %s/%s to exist after WriteManifestForGenerate", PatchesDirName, PatchesGitKeepName)
	_, err = os.Stat(filepath.Join(dir, PatchesIndexFilename))
	assert.True(t, os.IsNotExist(err), "fresh print must not emit the legacy single-array file")
}

func TestPersistValidateGateFailurePreservesOtherFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, CLIManifestFilename)
	require.NoError(t, os.WriteFile(path, []byte(`{
  "schema_version": 1,
  "api_name": "example",
  "cli_name": "example-pp-cli",
  "run_id": "20260101-000000",
  "validate_gate_failure": "govulncheck ./...",
  "research_only_field": "keep-me"
}
`), 0o644))

	require.NoError(t, PersistValidateGateFailure(dir, ""))
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "validate_gate_failure")
	assert.Contains(t, string(raw), `"research_only_field": "keep-me"`)
	assert.Contains(t, string(raw), `"cli_name": "example-pp-cli"`)

	require.NoError(t, PersistValidateGateFailure(dir, "go test ./..."))
	got, err := ReadCLIManifest(dir)
	require.NoError(t, err)
	assert.Equal(t, "go test ./...", got.ValidateGateFailure)
	raw, err = os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"research_only_field": "keep-me"`)
}

func TestPersistValidateGateFailureMissingManifest(t *testing.T) {
	err := PersistValidateGateFailure(t.TempDir(), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reading CLI manifest")
}

func TestWriteManifestForGenerateRecordsAndClearsValidateGateFailure(t *testing.T) {
	dir := t.TempDir()
	params := GenerateManifestParams{
		APIName:   "test-api",
		SpecSrcs:  []string{"https://example.com/openapi.json"},
		OutputDir: dir,
		RunID:     "20260517-091036",
	}
	params.ValidateGateFailure = "govulncheck ./..."
	require.NoError(t, WriteManifestForGenerate(params))

	got, err := ReadCLIManifest(dir)
	require.NoError(t, err)
	assert.Equal(t, "govulncheck ./...", got.ValidateGateFailure)
	raw, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"validate_gate_failure": "govulncheck ./..."`)

	params.ValidateGateFailure = ""
	require.NoError(t, WriteManifestForGenerate(params))
	raw, err = os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "validate_gate_failure")
	got, err = ReadCLIManifest(dir)
	require.NoError(t, err)
	assert.Empty(t, got.ValidateGateFailure)
}

func TestWriteManifestForGeneratePreservesPatchesIndexOnRegen(t *testing.T) {
	dir := t.TempDir()
	specContent := []byte(`{"openapi": "3.0.0", "info": {"title": "Test"}}`)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "spec.json"), specContent, 0o644))

	// First generate, then drop an agent-authored patch file into the dir.
	require.NoError(t, WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "test-api",
		SpecSrcs:  []string{"https://example.com/openapi.json"},
		OutputDir: dir,
		RunID:     "20260517-091036",
	}))
	patchPath := filepath.Join(dir, PatchesDirName, "test-patch.json")
	patch := []byte(`{"schema_version": 2, "id": "test-patch", "summary": "survives regen"}` + "\n")
	require.NoError(t, os.WriteFile(patchPath, patch, 0o644))

	// Second generate (simulates `generate --force` regen) with a different
	// run-ID — the agent-authored patch file must be preserved byte-for-byte.
	require.NoError(t, WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "test-api",
		SpecSrcs:  []string{"https://example.com/openapi.json"},
		OutputDir: dir,
		RunID:     "20260601-120000",
	}))
	secondContent, err := os.ReadFile(patchPath)
	require.NoError(t, err)

	assert.Equal(t, patch, secondContent, "agent-authored patch file must survive regen unchanged")
}

func TestSyncCLIManifestNovelFeaturesPreservesManifestContract(t *testing.T) {
	dir := t.TempDir()
	manifest := []byte(`{
  "schema_version": 1,
  "generated_at": "2026-05-09T17:28:02Z",
  "printing_press_version": "4.2.0",
  "api_name": "openrouter",
  "display_name": "OpenRouter",
  "cli_name": "openrouter-pp-cli",
  "printer": "rvdlaar",
  "printer_name": "Rick van de Laar",
  "spec_url": "https://example.com/openapi.json",
  "category": "ai",
  "description": "Access OpenRouter models.",
  "x_future_manifest_field": {
    "keep": true
  },
  "novel_features": [
    {
      "name": "Old",
      "command": "old",
      "description": "Old feature."
    }
  ]
}
`)
	require.NoError(t, os.WriteFile(filepath.Join(dir, CLIManifestFilename), manifest, 0o644))

	changed, err := SyncCLIManifestNovelFeatures(dir, []NovelFeature{
		{Name: "Model finder", Command: "models find", Description: "Find a model for a prompt."},
	})
	require.NoError(t, err)
	assert.True(t, changed)

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)

	var got map[string]any
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, float64(1), got["schema_version"])
	assert.Equal(t, "4.2.0", got["printing_press_version"])
	assert.Equal(t, "openrouter", got["api_name"])
	assert.Equal(t, "openrouter-pp-cli", got["cli_name"])
	assert.Equal(t, "rvdlaar", got["printer"])
	assert.Equal(t, "Rick van de Laar", got["printer_name"])
	assert.Equal(t, "https://example.com/openapi.json", got["spec_url"])
	assert.Equal(t, "ai", got["category"])
	assert.Equal(t, "Access OpenRouter models.", got["description"])

	future, ok := got["x_future_manifest_field"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, true, future["keep"])

	features, ok := got["novel_features"].([]any)
	require.True(t, ok)
	require.Len(t, features, 1)
	feature, ok := features[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "Model finder", feature["name"])
	assert.Equal(t, "models find", feature["command"])
	assert.Equal(t, "Find a model for a prompt.", feature["description"])
}

func TestSpecChecksum(t *testing.T) {
	dir := t.TempDir()
	content := []byte(`{"openapi": "3.0.0"}`)
	specPath := filepath.Join(dir, "spec.json")
	require.NoError(t, os.WriteFile(specPath, content, 0o644))

	checksum, err := specChecksum(specPath)
	require.NoError(t, err)

	h := sha256.Sum256(content)
	expected := "sha256:" + hex.EncodeToString(h[:])
	assert.Equal(t, expected, checksum)
}

func TestSpecChecksumNonexistentFile(t *testing.T) {
	checksum, err := specChecksum("/nonexistent/file.json")
	require.NoError(t, err)
	assert.Empty(t, checksum)
}

func TestPublishWorkingCLIWritesManifest(t *testing.T) {
	home := setPressTestEnv(t)

	// Create a working directory with a minimal CLI structure and spec
	workingDir := filepath.Join(home, "working", "test-pp-cli")
	require.NoError(t, os.MkdirAll(workingDir, 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(workingDir, "main.go"),
		[]byte("package main\nfunc main() {}"),
		0o644,
	))

	specContent := []byte(`{"openapi": "3.0.0", "info": {"title": "Test"}}`)
	require.NoError(t, os.WriteFile(
		filepath.Join(workingDir, "spec.json"),
		specContent,
		0o644,
	))

	// Create a PipelineState pointing to the working directory.
	// SpecURL is a real URL, SpecPath is a different local path —
	// both should appear in the manifest.
	state := NewState("test-api", workingDir)
	state.SpecURL = "https://example.com/spec.json"
	state.SpecPath = "/tmp/test-spec.json"

	// Ensure state directory exists so Save() works
	require.NoError(t, os.MkdirAll(filepath.Dir(state.StatePath()), 0o755))
	require.NoError(t, state.Save())

	// Publish to a new directory
	publishDir := filepath.Join(home, "library", "test-pp-cli")
	finalDir, err := PublishWorkingCLI(state, publishDir)
	require.NoError(t, err)
	assert.Equal(t, publishDir, finalDir)

	// Verify .printing-press.json exists in published directory
	manifestPath := filepath.Join(finalDir, CLIManifestFilename)
	data, err := os.ReadFile(manifestPath)
	require.NoError(t, err)

	var got CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))

	assert.Equal(t, CurrentCLIManifestSchemaVersion, got.SchemaVersion)
	assert.Equal(t, "test-api", got.APIName)
	assert.Equal(t, "test-api-pp-cli", got.CLIName)
	assert.Equal(t, version.Version, got.PrintingPressVersion)
	assert.Equal(t, "https://example.com/spec.json", got.SpecURL)
	assert.Equal(t, "test-spec.json", got.SpecPath)
	assert.Equal(t, "openapi3", got.SpecFormat)
	assert.NotEmpty(t, got.RunID)
	assert.False(t, got.GeneratedAt.IsZero())

	// Verify checksum matches independently computed value
	h := sha256.Sum256(specContent)
	expectedChecksum := "sha256:" + hex.EncodeToString(h[:])
	assert.Equal(t, expectedChecksum, got.SpecChecksum)
}

func TestPublishManifestNormalizesLocalPathInSpecURL(t *testing.T) {
	home := setPressTestEnv(t)

	workingDir := filepath.Join(home, "working", "local-spec-cli")
	require.NoError(t, os.MkdirAll(workingDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(workingDir, "main.go"),
		[]byte("package main\nfunc main() {}"), 0o644))

	// Simulate the fullrun --spec /path/to/spec.json behavior:
	// SpecURL = local path, SpecPath = same local path
	state := NewState("local-test", workingDir)
	state.SpecURL = "/tmp/my-spec.yaml"
	state.SpecPath = "/tmp/my-spec.yaml"

	require.NoError(t, os.MkdirAll(filepath.Dir(state.StatePath()), 0o755))
	require.NoError(t, state.Save())

	publishDir := filepath.Join(home, "library", "local-spec-pp-cli")
	finalDir, err := PublishWorkingCLI(state, publishDir)
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(finalDir, CLIManifestFilename))
	require.NoError(t, err)

	var got CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))

	// Local path should be in spec_path, NOT in spec_url
	assert.Empty(t, got.SpecURL, "local file path should not appear in spec_url")
	assert.Equal(t, "my-spec.yaml", got.SpecPath)
}

func TestPublishManifestNormalizesURLDuplicatedInBothFields(t *testing.T) {
	home := setPressTestEnv(t)

	workingDir := filepath.Join(home, "working", "dup-url-cli")
	require.NoError(t, os.MkdirAll(workingDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(workingDir, "main.go"),
		[]byte("package main\nfunc main() {}"), 0o644))

	// Simulate the fullrun --spec https://... behavior:
	// SpecURL = URL, SpecPath = same URL (duplicated)
	state := NewState("dup-url", workingDir)
	state.SpecURL = "https://example.com/spec.json"
	state.SpecPath = "https://example.com/spec.json"

	require.NoError(t, os.MkdirAll(filepath.Dir(state.StatePath()), 0o755))
	require.NoError(t, state.Save())

	publishDir := filepath.Join(home, "library", "dup-url-pp-cli")
	finalDir, err := PublishWorkingCLI(state, publishDir)
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(finalDir, CLIManifestFilename))
	require.NoError(t, err)

	var got CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))

	// URL should be in spec_url only, not duplicated into spec_path
	assert.Equal(t, "https://example.com/spec.json", got.SpecURL)
	assert.Empty(t, got.SpecPath, "URL should not be duplicated in spec_path")
}

func TestPublishWorkingCLIWritesManifestForYAMLSpec(t *testing.T) {
	home := setPressTestEnv(t)

	workingDir := filepath.Join(home, "working", "yaml-spec-pp-cli")
	require.NoError(t, os.MkdirAll(workingDir, 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(workingDir, "main.go"),
		[]byte("package main\nfunc main() {}"),
		0o644,
	))

	specContent := []byte("openapi: 3.0.0\ninfo:\n  title: YAML Test\n  version: 1.0.0\npaths: {}\n")
	require.NoError(t, os.WriteFile(
		filepath.Join(workingDir, "spec.yaml"),
		specContent,
		0o644,
	))

	state := NewState("yaml-api", workingDir)
	require.NoError(t, os.MkdirAll(filepath.Dir(state.StatePath()), 0o755))
	require.NoError(t, state.Save())

	publishDir := filepath.Join(home, "library", "yaml-spec-pp-cli")
	finalDir, err := PublishWorkingCLI(state, publishDir)
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(finalDir, CLIManifestFilename))
	require.NoError(t, err)

	var got CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))

	assert.Equal(t, "openapi3", got.SpecFormat, "publish must detect format of YAML-archived specs")

	h := sha256.Sum256(specContent)
	expectedChecksum := "sha256:" + hex.EncodeToString(h[:])
	assert.Equal(t, expectedChecksum, got.SpecChecksum, "publish must checksum YAML-archived specs")
}

func TestPublishWorkingCLIPreservesManifestAuthPreference(t *testing.T) {
	const openAPISpecTemplate = `openapi: 3.0.3
info:
  title: Dual Auth
  version: 1.0.0
servers:
  - url: https://api.example.com
security:
%s
components:
  securitySchemes:
    accountToken:
      type: apiKey
      in: header
      name: X-Account-Token
    serverToken:
      type: apiKey
      in: header
      name: X-Server-Token
paths:
  /items:
    get:
      operationId: listItems
      responses:
        "200":
          description: ok
`

	cases := []struct {
		name                 string
		securityRequirements string
		preference           string
		wantScheme           string
		wantAdditionalScheme string
		wantAdditionalHeader string
	}{
		{
			name: "non-default preference",
			securityRequirements: "  - accountToken: []\n" +
				"  - serverToken: []",
			preference: "serverToken",
			wantScheme: "serverToken",
		},
		{
			name: "default preference",
			securityRequirements: "  - accountToken: []\n" +
				"  - serverToken: []",
			wantScheme: "accountToken",
		},
		{
			name: "preference with required companion credential",
			securityRequirements: "  - accountToken: []\n" +
				"    serverToken: []",
			preference:           "serverToken",
			wantScheme:           "serverToken",
			wantAdditionalScheme: "accountToken",
			wantAdditionalHeader: "X-Account-Token",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			openAPISpec := fmt.Sprintf(openAPISpecTemplate, tc.securityRequirements)
			home := setPressTestEnv(t)
			workingDir := filepath.Join(home, "working", "dual-auth-pp-cli")
			researchSpec := filepath.Join(home, "research", "dual-auth.yaml")
			require.NoError(t, os.MkdirAll(filepath.Dir(researchSpec), 0o755))
			require.NoError(t, os.WriteFile(researchSpec, []byte(openAPISpec), 0o644))
			require.NoError(t, os.MkdirAll(workingDir, 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(workingDir, "main.go"), []byte("package main\nfunc main() {}"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(workingDir, "spec.yaml"), []byte(openAPISpec), 0o644))

			parsed, err := openapi.ParseWithOptions([]byte(openAPISpec), openapi.ParseOptions{AuthPreference: tc.preference})
			require.NoError(t, err)
			require.Equal(t, tc.wantScheme, parsed.Auth.Scheme)
			require.NoError(t, WriteManifestForGenerate(GenerateManifestParams{
				APIName:         parsed.Name,
				SpecSrcs:        []string{researchSpec},
				SpecArchiveName: "spec.yaml",
				OutputDir:       workingDir,
				Spec:            parsed,
				AuthPreference:  tc.preference,
			}))

			state := NewState(parsed.Name, workingDir)
			state.SpecPath = researchSpec
			require.NoError(t, os.MkdirAll(filepath.Dir(state.StatePath()), 0o755))
			require.NoError(t, state.Save())

			finalDir, err := PublishWorkingCLI(state, filepath.Join(home, "library", "dual-auth-pp-cli"))
			require.NoError(t, err)
			got := readPublishedManifest(t, finalDir)
			assert.Equal(t, parsed.Auth.Scheme, got.AuthPreference)
			assert.Equal(t, parsed.Auth.Type, got.AuthType)
			assert.Equal(t, parsed.Auth.EnvVars, got.AuthEnvVars)
			assert.Equal(t, "spec.yaml", got.SpecPath)
			if tc.wantAdditionalScheme != "" {
				require.Len(t, got.AuthAdditionalHeaders, 1)
				assert.Equal(t, tc.wantAdditionalScheme, got.AuthAdditionalHeaders[0].Scheme)
				assert.Equal(t, tc.wantAdditionalHeader, got.AuthAdditionalHeaders[0].Header)
			}
		})
	}
}

func TestPublishWorkingCLIRemovesOutputWhenMCPBManifestFails(t *testing.T) {
	home := setPressTestEnv(t)

	workingDir := filepath.Join(home, "working", "mcpb-fail-pp-cli")
	require.NoError(t, os.MkdirAll(filepath.Join(workingDir, "internal", "mcp"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(workingDir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644))

	state := NewState("mcpb-fail", workingDir)
	require.NoError(t, os.MkdirAll(filepath.Dir(state.StatePath()), 0o755))
	require.NoError(t, state.Save())

	publishDir := filepath.Join(home, "library", "mcpb-fail-pp-cli")
	_, err := PublishWorkingCLI(state, publishDir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no cmd/*-pp-mcp entry point")
	_, statErr := os.Stat(publishDir)
	assert.True(t, os.IsNotExist(statErr))
	assert.Empty(t, state.PublishedDir)
}

func TestPublishWorkingCLIManifestWithoutSpec(t *testing.T) {
	home := setPressTestEnv(t)

	// Working directory without spec.json
	workingDir := filepath.Join(home, "working", "no-spec-pp-cli")
	require.NoError(t, os.MkdirAll(workingDir, 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(workingDir, "main.go"),
		[]byte("package main\nfunc main() {}"),
		0o644,
	))

	state := NewState("no-spec", workingDir)
	require.NoError(t, os.MkdirAll(filepath.Dir(state.StatePath()), 0o755))
	require.NoError(t, state.Save())

	publishDir := filepath.Join(home, "library", "no-spec-pp-cli")
	finalDir, err := PublishWorkingCLI(state, publishDir)
	require.NoError(t, err)

	// Manifest should still be written with empty spec fields
	data, err := os.ReadFile(filepath.Join(finalDir, CLIManifestFilename))
	require.NoError(t, err)

	var got CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))

	assert.Equal(t, CurrentCLIManifestSchemaVersion, got.SchemaVersion)
	assert.Equal(t, "no-spec", got.APIName)
	assert.Empty(t, got.SpecChecksum)
	assert.Empty(t, got.SpecFormat)
}

func TestPublishWorkingCLIWritesMCPMetadataForInternalSpec(t *testing.T) {
	home := setPressTestEnv(t)

	workingDir := filepath.Join(home, "working", "internal-spec-pp-cli")
	require.NoError(t, os.MkdirAll(workingDir, 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(workingDir, "main.go"),
		[]byte("package main\nfunc main() {}"),
		0o644,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(workingDir, "spec.json"),
		[]byte(`
name: internal-spec
base_url: https://api.example.com
auth:
  type: bearer_token
  env_vars:
    - INTERNAL_SPEC_TOKEN
resources:
  items:
    description: Items
    endpoints:
      list:
        method: GET
        path: /items
        no_auth: true
`),
		0o644,
	))

	state := NewState("internal-spec", workingDir)
	require.NoError(t, os.MkdirAll(filepath.Dir(state.StatePath()), 0o755))
	require.NoError(t, state.Save())

	finalDir, err := PublishWorkingCLI(state, filepath.Join(home, "library", "internal-spec-pp-cli"))
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(finalDir, CLIManifestFilename))
	require.NoError(t, err)

	var got CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, "internal", got.SpecFormat)
	assert.Equal(t, "internal-spec-pp-mcp", got.MCPBinary)
	assert.Equal(t, 1, got.MCPToolCount)
	assert.Equal(t, 1, got.MCPPublicToolCount)
	assert.Equal(t, "full", got.MCPReady)
	assert.Equal(t, "bearer_token", got.AuthType)
	assert.Empty(t, got.SpecKind)
	assert.Equal(t, []string{"INTERNAL_SPEC_TOKEN"}, got.AuthEnvVars)
}

func TestWriteManifestForGenerateWithSpecURL(t *testing.T) {
	dir := t.TempDir()

	// Place an OpenAPI spec in the output dir so format/checksum are detected.
	specContent := []byte(`{"openapi": "3.0.0", "info": {"title": "Test"}}`)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "spec.json"), specContent, 0o644))

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "test-api",
		SpecSrcs:  []string{"https://example.com/openapi.json"},
		OutputDir: dir,
	})
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)

	var got CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))

	assert.Equal(t, CurrentCLIManifestSchemaVersion, got.SchemaVersion)
	assert.Equal(t, "test-api", got.APIName)
	assert.Equal(t, "test-api-pp-cli", got.CLIName)
	assert.Equal(t, version.Version, got.PrintingPressVersion)
	assert.Equal(t, "https://example.com/openapi.json", got.SpecURL)
	assert.Empty(t, got.SpecPath)
	assert.Equal(t, "openapi3", got.SpecFormat)
	assert.NotEmpty(t, got.SpecChecksum)
	assert.False(t, got.GeneratedAt.IsZero())
}

func TestWriteManifestForGenerateRecordsSpecSourceFromSpec(t *testing.T) {
	dir := t.TempDir()

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "sniffed-api",
		OutputDir: dir,
		Spec:      &spec.APISpec{Name: "sniffed-api", SpecSource: "sniffed"},
	})
	require.NoError(t, err)

	got := readManifest(t, dir)
	assert.Equal(t, "sniffed", got.SpecSource)
}

func TestWriteManifestForGenerateRecordsAuthPreference(t *testing.T) {
	dir := t.TempDir()

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:        "multi-auth",
		OutputDir:      dir,
		AuthPreference: "ApiKeyAuth",
		Spec: &spec.APISpec{
			Name: "multi-auth",
			Auth: spec.AuthConfig{
				Type:   "api_key",
				Scheme: "ApiKeyAuth",
				In:     "header",
				Header: "x-api-key",
			},
		},
	})
	require.NoError(t, err)

	got := readPublishedManifest(t, dir)
	assert.Equal(t, "api_key", got.AuthType)
	assert.Equal(t, "ApiKeyAuth", got.AuthPreference)
}

func TestWriteManifestForGenerateDefaultsMissingAuthTypeToNone(t *testing.T) {
	for _, authType := range []string{"", "   "} {
		t.Run(authType, func(t *testing.T) {
			dir := t.TempDir()

			err := WriteManifestForGenerate(GenerateManifestParams{
				APIName:   "public-api",
				OutputDir: dir,
				Spec: &spec.APISpec{
					Name: "public-api",
					Auth: spec.AuthConfig{Type: authType},
					Resources: map[string]spec.Resource{
						"items": {Endpoints: map[string]spec.Endpoint{
							"list": {Method: "GET", Path: "/items"},
						}},
					},
				},
			})
			require.NoError(t, err)

			data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
			require.NoError(t, err)
			var raw map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(data, &raw))
			assert.Equal(t, json.RawMessage(`"none"`), raw["auth_type"])

			got := readPublishedManifest(t, dir)
			assert.Equal(t, "none", got.AuthType)
		})
	}
}

func TestWriteManifestForGenerateClearsStaleAuthPreference(t *testing.T) {
	dir := t.TempDir()
	writeManifest(t, dir, CLIManifest{
		APIName:        "multi-auth",
		CLIName:        "multi-auth-pp-cli",
		AuthType:       "api_key",
		AuthPreference: "ApiKeyAuth",
	})

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "multi-auth",
		OutputDir: dir,
		Spec: &spec.APISpec{
			Name: "multi-auth",
			Auth: spec.AuthConfig{Type: "none"},
		},
	})
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &raw))
	assert.NotContains(t, raw, "auth_preference")

	got := readPublishedManifest(t, dir)
	assert.Equal(t, "none", got.AuthType)
	assert.Empty(t, got.AuthPreference)
}

func TestWriteManifestForGenerateWithLocalSpec(t *testing.T) {
	dir := t.TempDir()

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "local-test",
		SpecSrcs:  []string{"/tmp/my-spec.yaml"},
		OutputDir: dir,
	})
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)

	var got CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))

	assert.Empty(t, got.SpecURL, "local path should not appear in spec_url")
	// Repointed to the shipped archive name: the source basename is not in the
	// packaged tree.
	assert.Equal(t, "spec.yaml", got.SpecPath)
}

func TestWriteManifestForGenerateStampsLocalSQLiteSpecFormat(t *testing.T) {
	dir := t.TempDir()
	localSpec := &spec.APISpec{
		Name:   "local-data",
		Source: spec.SourceLocalSQLite,
		Auth:   spec.AuthConfig{Type: "none"},
		Resources: map[string]spec.Resource{
			"items": {Endpoints: map[string]spec.Endpoint{"list": {Method: "GET", Path: "/items"}}},
		},
	}

	for range 2 {
		require.NoError(t, WriteManifestForGenerate(GenerateManifestParams{
			APIName:   "local-data",
			SpecSrcs:  []string{"/tmp/local-data.yaml"},
			OutputDir: dir,
			Spec:      localSpec,
		}))
	}

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)

	var got CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, spec.SourceLocalSQLite, got.SpecFormat)
	assert.True(t, got.IsLocalDatastore())
	assert.Equal(t, "spec.yaml", got.SpecPath)
}

func TestWriteManifestForGenerateStampsSyntheticSpecKind(t *testing.T) {
	dir := t.TempDir()
	syntheticSpec := &spec.APISpec{
		Name: "aws-billing",
		Kind: spec.KindSynthetic,
		Auth: spec.AuthConfig{Type: "none"},
		Resources: map[string]spec.Resource{
			"costs": {Endpoints: map[string]spec.Endpoint{"list": {Method: "GET", Path: "/costs"}}},
		},
	}

	require.NoError(t, WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "aws-billing",
		OutputDir: dir,
		Spec:      syntheticSpec,
	}))

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)

	var got CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, spec.KindSynthetic, got.SpecKind)
	assert.True(t, got.IsSyntheticSpec())
}

func TestWriteManifestForGenerateMCPBManifestUsesResolvedMCPBinarySlug(t *testing.T) {
	dir := t.TempDir()

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "foo-bar",
		OutputDir: dir,
		Spec: &spec.APISpec{
			Name:        "foo.bar",
			Description: "Foo.Bar API",
			Auth:        spec.AuthConfig{Type: "none"},
		},
	})
	require.NoError(t, err)

	got := readMCPBManifest(t, dir)
	assert.Equal(t, "foo-bar-pp-mcp", got.Name)
	assert.Equal(t, "bin/foo-bar-pp-mcp", got.Server.EntryPoint)
	assert.Equal(t, "${__dirname}/bin/foo-bar-pp-mcp", got.Server.MCPConfig.Command)

	data, err := os.ReadFile(filepath.Join(dir, MCPBManifestFilename))
	require.NoError(t, err)
	assert.NotContains(t, string(data), "foo.bar")
}

func TestWriteManifestForGenerateKeepsGeneratedDisplayNameOverExplicitSpecName(t *testing.T) {
	dir := t.TempDir()

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:     "synthetic-display-name",
		OutputDir:   dir,
		DisplayName: "Research Narrative Name",
		Spec: &spec.APISpec{
			Name:        "synthetic-display-name",
			DisplayName: "Explicit Spec Name",
			Auth:        spec.AuthConfig{Type: "none"},
		},
	})
	require.NoError(t, err)

	got := readPublishedManifest(t, dir)
	assert.Equal(t, "Research Narrative Name", got.DisplayName)
}

func TestWriteManifestForGenerateWithDocsURL(t *testing.T) {
	dir := t.TempDir()

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "docs-api",
		DocsURL:   "https://docs.example.com/api",
		OutputDir: dir,
	})
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)

	var got CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))

	assert.Equal(t, "https://docs.example.com/api", got.SpecURL)
	assert.Equal(t, "docs", got.SpecFormat)
}

func TestWriteManifestForGenerateNoSpec(t *testing.T) {
	dir := t.TempDir()

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "bare-api",
		OutputDir: dir,
	})
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)

	var got CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))

	assert.Equal(t, "bare-api", got.APIName)
	assert.Empty(t, got.SpecURL)
	assert.Empty(t, got.SpecPath)
	assert.Empty(t, got.SpecChecksum)
}

func TestWriteManifestForGenerateStampsRunID(t *testing.T) {
	dir := t.TempDir()

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "runid-test",
		RunID:     "20260504-190931",
		OutputDir: dir,
	})
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)

	var got CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, "20260504-190931", got.RunID)
}

func TestWriteManifestForGenerateAutoFillsEmptyRunID(t *testing.T) {
	dir := t.TempDir()

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "norunid-test",
		OutputDir: dir,
	})
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)
	// publish-validate requires run_id to be non-empty. When the caller has no
	// research-dir-derived run_id, the emitter falls back to a fresh
	// YYYYMMDD-HHMMSS so the manifest contract still holds.
	var got CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Regexp(t, `^\d{8}-\d{6}$`, got.RunID)
}

func TestDeriveRunIDFromResearchDir(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		expected string
	}{
		{"canonical run_id basename", "/tmp/runs/20260504-190931", "20260504-190931"},
		{"skill-allocated suffixed basename", "/tmp/runs/20260504-190931-a1b2c3d4", "20260504-190931-a1b2c3d4"},
		{"trailing slash", "/tmp/runs/20260504-190931/", "20260504-190931"},
		{"basename only", "20260101-000000", "20260101-000000"},
		{"empty input", "", ""},
		{"non-matching basename", "/tmp/runs/research", ""},
		{"partial match (date only)", "/tmp/runs/20260504", ""},
		{"legacy basename with suffix", "/tmp/runs/20260504-190931-x", "20260504-190931-x"},
		{"wrong shape (T separator)", "/tmp/runs/20260504T190931", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, DeriveRunIDFromResearchDir(tc.input))
		})
	}
}

func TestResolveRunIDFromResearchDir(t *testing.T) {
	t.Parallel()

	t.Run("state json wins over basename", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "20260504-190931")
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(
			filepath.Join(dir, "state.json"),
			[]byte(`{"api_name":"canvas","run_id":"20260606-102750-a1b2c3d4"}`),
			0o644,
		))
		assert.Equal(t, "20260606-102750-a1b2c3d4", ResolveRunIDFromResearchDir(dir))
	})

	t.Run("falls back to legacy basename", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, "20260504-190931", ResolveRunIDFromResearchDir("/tmp/runs/20260504-190931"))
	})

	t.Run("empty string when state and basename are not usable", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, "", ResolveRunIDFromResearchDir(t.TempDir()))
	})
}

func TestLoadAPINameFromResearchDir(t *testing.T) {
	t.Parallel()

	t.Run("returns api_name when state.json present", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(
			filepath.Join(dir, "state.json"),
			[]byte(`{"api_name":"canvas","run_id":"20260514-070718"}`),
			0o644,
		))
		assert.Equal(t, "canvas", LoadAPINameFromResearchDir(dir))
	})

	t.Run("trims whitespace from api_name", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(
			filepath.Join(dir, "state.json"),
			[]byte(`{"api_name":"  canvas  "}`),
			0o644,
		))
		assert.Equal(t, "canvas", LoadAPINameFromResearchDir(dir))
	})

	t.Run("empty string when researchDir empty", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, "", LoadAPINameFromResearchDir(""))
	})

	t.Run("empty string when state.json absent", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, "", LoadAPINameFromResearchDir(t.TempDir()))
	})

	t.Run("empty string when state.json malformed", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "state.json"), []byte(`not json`), 0o644))
		assert.Equal(t, "", LoadAPINameFromResearchDir(dir))
	})

	t.Run("empty string when api_name field missing", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"run_id":"20260514-070718"}`), 0o644))
		assert.Equal(t, "", LoadAPINameFromResearchDir(dir))
	})
}

func TestArchiveRunArtifactsCopiesDiscovery(t *testing.T) {
	home := setPressTestEnv(t)

	workingDir := filepath.Join(home, "working", "disc-test-pp-cli")
	require.NoError(t, os.MkdirAll(workingDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(workingDir, "main.go"),
		[]byte("package main\nfunc main() {}"), 0o644))

	state := NewState("disc-test", workingDir)
	require.NoError(t, os.MkdirAll(filepath.Dir(state.StatePath()), 0o755))
	require.NoError(t, state.Save())

	// Create research, proofs, and discovery dirs with test content
	require.NoError(t, os.MkdirAll(state.ResearchDir(), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(state.ResearchDir(), "brief.md"), []byte("brief"), 0o644))

	require.NoError(t, os.MkdirAll(state.DiscoveryDir(), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(state.DiscoveryDir(), "browser-sniff-report.md"), []byte("report"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(state.DiscoveryDir(), "browser-sniff-unique-paths.txt"), []byte("/api/v1\n/api/v2"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(state.DiscoveryDir(), "browser-sniff-capture.har"), []byte(`{"request":{"headers":[{"name":"Cookie","value":"session=secret"}]}}`), 0o644))
	largeCapture := filepath.Join(state.DiscoveryDir(), "browser-sniff-capture.json")
	largeFile, err := os.Create(largeCapture)
	require.NoError(t, err)
	require.NoError(t, largeFile.Truncate(101*1024*1024))
	require.NoError(t, largeFile.Close())

	archiveDir, err := ArchiveRunArtifacts(state)
	require.NoError(t, err)
	assert.DirExists(t, archiveDir)

	// Verify discovery/ was copied
	archivedDiscovery := ArchivedDiscoveryDir(state.APIName, state.RunID)
	assert.DirExists(t, archivedDiscovery)
	report, err := os.ReadFile(filepath.Join(archivedDiscovery, "browser-sniff-report.md"))
	require.NoError(t, err)
	assert.Equal(t, "report", string(report))
	paths, err := os.ReadFile(filepath.Join(archivedDiscovery, "browser-sniff-unique-paths.txt"))
	require.NoError(t, err)
	assert.Equal(t, "/api/v1\n/api/v2", string(paths))
	assert.NoFileExists(t, filepath.Join(archivedDiscovery, "browser-sniff-capture.har"))
	assert.NoFileExists(t, filepath.Join(archivedDiscovery, "browser-sniff-capture.json"))

	// Verify research/ was also copied
	assert.DirExists(t, ArchivedResearchDir(state.APIName, state.RunID))
}

func TestArchiveRunArtifactsSkipsMissingDiscovery(t *testing.T) {
	home := setPressTestEnv(t)

	workingDir := filepath.Join(home, "working", "no-disc-pp-cli")
	require.NoError(t, os.MkdirAll(workingDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(workingDir, "main.go"),
		[]byte("package main\nfunc main() {}"), 0o644))

	state := NewState("no-disc", workingDir)
	require.NoError(t, os.MkdirAll(filepath.Dir(state.StatePath()), 0o755))
	require.NoError(t, state.Save())

	// Create only research/, no discovery/
	require.NoError(t, os.MkdirAll(state.ResearchDir(), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(state.ResearchDir(), "brief.md"), []byte("brief"), 0o644))

	archiveDir, err := ArchiveRunArtifacts(state)
	require.NoError(t, err)
	assert.DirExists(t, archiveDir)

	// Verify discovery/ was NOT created (silently skipped)
	archivedDiscovery := ArchivedDiscoveryDir(state.APIName, state.RunID)
	_, err = os.Stat(archivedDiscovery)
	assert.True(t, os.IsNotExist(err), "discovery/ should not exist when source is absent")

	// Research should still be archived
	assert.DirExists(t, ArchivedResearchDir(state.APIName, state.RunID))
}

func TestComputeMCPReady(t *testing.T) {
	// composed/cookie auth always reports "partial" — the older `if
	// publicTools > 0` gate produced false-negative "cli-only" labels for
	// CLIs whose spec authors hadn't yet tagged endpoints with `no_auth:
	// true`. Pagliacci-pizza is the canonical case: composed auth, 67
	// registered tools (account_register, account_login, store/menu
	// lookups all unauthenticated), but mcp_public_tool_count was 0 so
	// the readiness label was wrong and downstream manifest emission
	// was suppressed.
	tests := []struct {
		name     string
		authType string
		want     string
	}{
		{"none", "none", "full"},
		{"api_key", "api_key", "full"},
		{"bearer_token", "bearer_token", "full"},
		{"oauth2 defaults to full", "oauth2", "full"},
		{"oauth2_refresh defaults to full", "oauth2_refresh", "full"},
		{"cookie always partial", "cookie", "partial"},
		{"composed always partial", "composed", "partial"},
		{"empty auth type", "", "full"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := computeMCPReady(tt.authType)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestWriteMCPBManifest(t *testing.T) {
	t.Run("no manifest file → no MCPB manifest written", func(t *testing.T) {
		dir := t.TempDir()
		err := WriteMCPBManifest(dir)
		require.NoError(t, err)
		_, statErr := os.Stat(filepath.Join(dir, MCPBManifestFilename))
		assert.True(t, os.IsNotExist(statErr))
	})

	t.Run("cli-only readiness still emits manifest", func(t *testing.T) {
		// Earlier behavior: cli-only readiness skipped manifest emission
		// entirely, on the theory that "the bundle won't work standalone."
		// In practice that suppressed bundles for composed/cookie-auth CLIs
		// with unauthenticated tools (registration, login, public lookups).
		// The manifest now ships regardless; user_config's required flag
		// communicates auth-required-or-optional. See Pagliacci-pizza.
		dir := t.TempDir()
		writeManifest(t, dir, CLIManifest{
			APIName:   "test",
			MCPBinary: "test-pp-mcp",
			MCPReady:  "cli-only",
		})

		require.NoError(t, WriteMCPBManifest(dir))
		_, statErr := os.Stat(filepath.Join(dir, MCPBManifestFilename))
		require.NoError(t, statErr, "cli-only readiness should NOT skip manifest emission")
	})

	t.Run("missing MCP binary → skipped", func(t *testing.T) {
		dir := t.TempDir()
		writeManifest(t, dir, CLIManifest{APIName: "no-mcp", MCPReady: "full"})

		require.NoError(t, WriteMCPBManifest(dir))
		_, statErr := os.Stat(filepath.Join(dir, MCPBManifestFilename))
		assert.True(t, os.IsNotExist(statErr))
	})

	t.Run("infers MCP binary from command directory", func(t *testing.T) {
		dir := t.TempDir()
		writeManifest(t, dir, CLIManifest{APIName: "demo", CLIName: "demo-pp-cli"})
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "cmd", "demo-pp-mcp"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "cmd", "demo-pp-mcp", "main.go"), []byte("package main\nfunc main() {}\n"), 0o644))

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)
		assert.Equal(t, "demo-pp-mcp", got.Name)
		assert.Equal(t, "bin/demo-pp-mcp", got.Server.EntryPoint)

		manifest, err := ReadCLIManifest(dir)
		require.NoError(t, err)
		assert.Empty(t, manifest.MCPBinary)
	})

	t.Run("internal mcp package without a command entry point is an error", func(t *testing.T) {
		dir := t.TempDir()
		writeManifest(t, dir, CLIManifest{APIName: "demo", CLIName: "demo-pp-cli"})
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "internal", "mcp"), 0o755))

		err := WriteMCPBManifest(dir)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no cmd/*-pp-mcp entry point")
		_, statErr := os.Stat(filepath.Join(dir, MCPBManifestFilename))
		assert.True(t, os.IsNotExist(statErr))

		err = EnsureMCPBManifest(dir)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no cmd/*-pp-mcp entry point")
		_, statErr = os.Stat(filepath.Join(dir, MCPBManifestFilename))
		assert.True(t, os.IsNotExist(statErr))
	})

	t.Run("MCP surface without CLI manifest is an error at package time", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "cmd", "demo-pp-mcp"), 0o755))

		require.NoError(t, WriteMCPBManifest(dir))
		err := EnsureMCPBManifest(dir)
		require.Error(t, err)
		assert.Contains(t, err.Error(), CLIManifestFilename)
		_, statErr := os.Stat(filepath.Join(dir, MCPBManifestFilename))
		assert.True(t, os.IsNotExist(statErr))
	})

	t.Run("uses API version before printing press version", func(t *testing.T) {
		dir := t.TempDir()
		writeManifest(t, dir, CLIManifest{
			APIName:              "demo",
			MCPBinary:            "demo-pp-mcp",
			MCPReady:             "full",
			APIVersion:           "0.1.0",
			PrintingPressVersion: "4.11.0",
		})

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)

		assert.Equal(t, "0.1.0", got.Version)
	})

	t.Run("falls back when API version is not semver", func(t *testing.T) {
		dir := t.TempDir()
		writeManifest(t, dir, CLIManifest{
			APIName:              "demo",
			MCPBinary:            "demo-pp-mcp",
			MCPReady:             "full",
			APIVersion:           "2026-04",
			PrintingPressVersion: "4.11.0",
		})

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)

		assert.Equal(t, "4.11.0", got.Version)
	})

	t.Run("falls back to printing press version", func(t *testing.T) {
		dir := t.TempDir()
		writeManifest(t, dir, CLIManifest{
			APIName:              "demo",
			MCPBinary:            "demo-pp-mcp",
			MCPReady:             "full",
			PrintingPressVersion: "4.11.0",
		})

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)

		assert.Equal(t, "4.11.0", got.Version)
	})

	t.Run("falls back to valid placeholder when versions are not semver", func(t *testing.T) {
		prevVersion := version.Version
		version.Version = "dev"
		t.Cleanup(func() { version.Version = prevVersion })

		dir := t.TempDir()
		writeManifest(t, dir, CLIManifest{
			APIName:              "demo",
			MCPBinary:            "demo-pp-mcp",
			MCPReady:             "full",
			APIVersion:           "2026-04",
			PrintingPressVersion: "dev",
		})

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)

		assert.Equal(t, "0.0.0", got.Version)
	})

	t.Run("api_key auth emits required user_config fields", func(t *testing.T) {
		dir := t.TempDir()
		writeManifest(t, dir, CLIManifest{
			APIName:     "stripe",
			DisplayName: "Stripe",
			MCPBinary:   "stripe-pp-mcp",
			MCPReady:    "full",
			AuthType:    "api_key",
			AuthEnvVars: []string{"STRIPE_API_KEY"},
			AuthKeyURL:  "https://dashboard.stripe.com/apikeys",
			Description: "Stripe payments API",
		})

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)

		assert.Equal(t, MCPBManifestVersion, got.ManifestVersion)
		assert.Equal(t, "stripe-pp-mcp", got.Name)
		assert.Equal(t, "Stripe", got.DisplayName)
		assert.Equal(t, "Stripe payments API", got.Description)
		assert.Equal(t, "binary", got.Server.Type)
		assert.Equal(t, "bin/stripe-pp-mcp", got.Server.EntryPoint)
		assert.Equal(t, "${__dirname}/bin/stripe-pp-mcp", got.Server.MCPConfig.Command)
		assert.Equal(t, "${user_config.stripe_api_key}", got.Server.MCPConfig.Env["STRIPE_API_KEY"])

		key, ok := got.UserConfig["stripe_api_key"]
		require.True(t, ok, "user_config must include the env var key")
		assert.Equal(t, "STRIPE_API_KEY", key.Title)
		assert.True(t, key.Sensitive)
		assert.True(t, key.Required, "api_key auth must be required")
		assert.Contains(t, key.Description, "https://dashboard.stripe.com/apikeys")
	})

	t.Run("platform runtime emits resolved credentials plus required endpoint template vars", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "internal", "platform"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "internal", "platform", "profile.go"), []byte("package platform\n"), 0o644))
		writeManifest(t, dir, CLIManifest{
			APIName: "shopify", DisplayName: "Shopify", MCPBinary: "shopify-pp-mcp", MCPReady: "full",
			AuthType: "api_key", AuthEnvVars: []string{"SHOPIFY_ACCESS_TOKEN"}, EndpointTemplateVars: []string{"shop"},
		})

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)
		assert.Equal(t, map[string]string{
			"SHOPIFY_ACCESS_TOKEN": "${user_config.shopify_access_token}",
			"SHOPIFY_SHOP":         "${user_config.shopify_shop}",
		}, got.Server.MCPConfig.Env)
		_, hasProfile := got.Server.MCPConfig.Env["PRINTING_PRESS_CLIENT_PROFILE"]
		assert.False(t, hasProfile, "tenant profile selector is not a credential the binary reads")
		require.Len(t, got.UserConfig, 2)
		token := got.UserConfig["shopify_access_token"]
		assert.Equal(t, "SHOPIFY_ACCESS_TOKEN", token.Title)
		assert.True(t, token.Required)
		assert.True(t, token.Sensitive)
		shop, ok := got.UserConfig["shopify_shop"]
		require.True(t, ok, "required {shop} must still be collected alongside the credential")
		assert.Equal(t, "SHOPIFY_SHOP", shop.Title)
		assert.True(t, shop.Required, "{shop} has no spec-level default; user must supply it")
		assert.False(t, shop.Sensitive)
		assert.Contains(t, shop.Description, "{shop}")
	})

	t.Run("registered platform source binds client profile alongside credentials", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "internal", "cli"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "internal", "cli", "adapter.go"), []byte(`package cli

func init() {
	registerPlatformSource(platformSourceRegistration{Source: "shopify"})
}
`), 0o644))
		writeManifest(t, dir, CLIManifest{
			APIName: "shopify", DisplayName: "Shopify", MCPBinary: "shopify-pp-mcp", MCPReady: "full",
			AuthType: "api_key", AuthEnvVars: []string{"SHOPIFY_ACCESS_TOKEN"},
		})

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)

		assert.Equal(t, "${user_config.shopify_access_token}", got.Server.MCPConfig.Env["SHOPIFY_ACCESS_TOKEN"],
			"installer must still collect the credential the binary reads")
		assert.Equal(t, "${user_config.printing_press_client_profile}", got.Server.MCPConfig.Env["PRINTING_PRESS_CLIENT_PROFILE"],
			"fresh MCPB installs have no default profile; startup requires the selector")
		token, ok := got.UserConfig["shopify_access_token"]
		require.True(t, ok)
		assert.True(t, token.Required)
		assert.True(t, token.Sensitive)
		profile, ok := got.UserConfig["printing_press_client_profile"]
		require.True(t, ok, "missing-client-profile at MCP startup when no default_client_profile is configured")
		assert.Equal(t, "Client profile", profile.Title)
		assert.True(t, profile.Required)
		assert.False(t, profile.Sensitive)
	})

	t.Run("registered platform source binds client profile even without credentials", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "internal", "cli"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "internal", "cli", "adapter.go"), []byte(`package cli

func init() {
	registerPlatformSource(platformSourceRegistration{Source: "public-site"})
}
`), 0o644))
		writeManifest(t, dir, CLIManifest{
			APIName: "espn", MCPBinary: "espn-pp-mcp", MCPReady: "full", AuthType: "none",
		})

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)
		assert.Equal(t, "${user_config.printing_press_client_profile}", got.Server.MCPConfig.Env["PRINTING_PRESS_CLIENT_PROFILE"])
		profile, ok := got.UserConfig["printing_press_client_profile"]
		require.True(t, ok)
		assert.True(t, profile.Required)
		assert.False(t, profile.Sensitive)
	})

	t.Run("platform runtime rejects auth-named endpoint override", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "internal", "platform"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "internal", "platform", "profile.go"), []byte("package platform\n"), 0o644))
		require.NoError(t, WriteCLIManifest(dir, CLIManifest{
			SchemaVersion: CurrentCLIManifestSchemaVersion,
			APIName:       "shopify",
			DisplayName:   "Shopify",
			CLIName:       "shopify-pp-cli",
			MCPBinary:     "shopify-pp-mcp",
			MCPReady:      "full",
			AuthType:      "api_key",
			AuthEnvVars:   []string{"SHOPIFY_ACCESS_TOKEN"},
			AuthEnvVarSpecs: []spec.AuthEnvVar{{
				Name: "SHOPIFY_ACCESS_TOKEN", Kind: spec.AuthEnvVarKindPerCall,
				Required: true, Sensitive: true,
			}},
			EndpointTemplateVars:         []string{"shop"},
			EndpointTemplateEnvOverrides: map[string]string{"shop": "SHOPIFY_ACCESS_TOKEN"},
		}))

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)

		assert.Equal(t, "${user_config.shopify_access_token}", got.Server.MCPConfig.Env["SHOPIFY_ACCESS_TOKEN"],
			"resolved credential must still reach the installer after a colliding {shop} override is rejected")
		tokenField, hasTokenField := got.UserConfig["shopify_access_token"]
		require.True(t, hasTokenField, "installer must prompt for the credential the binary reads")
		assert.True(t, tokenField.Sensitive, "the access token must stay masked")
		_, hasProfile := got.Server.MCPConfig.Env["PRINTING_PRESS_CLIENT_PROFILE"]
		assert.False(t, hasProfile)

		assert.Equal(t, "${user_config.shopify_shop}", got.Server.MCPConfig.Env["SHOPIFY_SHOP"])
		shop, ok := got.UserConfig["shopify_shop"]
		require.True(t, ok, "rejected credential override must fall back to the default {shop} env name")
		assert.Equal(t, "SHOPIFY_SHOP", shop.Title)
		assert.True(t, shop.Required)
		assert.False(t, shop.Sensitive)
	})

	t.Run("platform runtime keeps required credential-shaped endpoint default", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "internal", "platform"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "internal", "platform", "profile.go"), []byte("package platform\n"), 0o644))
		writeManifest(t, dir, CLIManifest{
			APIName:     "shopify",
			DisplayName: "Shopify",
			MCPBinary:   "shopify-pp-mcp",
			MCPReady:    "full",
			AuthType:    "api_key",
			AuthEnvVars: []string{"PRINTING_PRESS_CLIENT_PROFILE"},
			AuthEnvVarSpecs: []spec.AuthEnvVar{{
				Name: "PRINTING_PRESS_CLIENT_PROFILE", Kind: spec.AuthEnvVarKindPerCall,
				Required: true, Sensitive: false,
			}},
			EndpointTemplateVars: []string{"access_token"},
		})

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)

		assert.Equal(t, "${user_config.printing_press_client_profile}", got.Server.MCPConfig.Env["PRINTING_PRESS_CLIENT_PROFILE"])
		assert.Equal(t, "${user_config.shopify_access_token}", got.Server.MCPConfig.Env["SHOPIFY_ACCESS_TOKEN"],
			"required {access_token} must still be collected when its default env name is credential-shaped")
		token, ok := got.UserConfig["shopify_access_token"]
		require.True(t, ok, "omitting the binding leaves the generated client unset")
		assert.Equal(t, "SHOPIFY_ACCESS_TOKEN", token.Title)
		assert.True(t, token.Required)
		assert.True(t, token.Sensitive, "credential-shaped endpoint defaults stay masked")
		profile, ok := got.UserConfig["printing_press_client_profile"]
		require.True(t, ok, "a CLI that only declares the profile variable keeps that binding")
		assert.False(t, profile.Sensitive)
	})

	t.Run("endpoint template vars emit required user_config fields", func(t *testing.T) {
		dir := t.TempDir()
		writeManifest(t, dir, CLIManifest{
			APIName:              "shopify",
			DisplayName:          "Shopify",
			MCPBinary:            "shopify-pp-mcp",
			MCPReady:             "full",
			APIVersion:           "2026-04",
			AuthType:             "api_key",
			AuthEnvVars:          []string{"SHOPIFY_ACCESS_TOKEN"},
			EndpointTemplateVars: []string{"shop", "api_version"},
		})

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)

		assert.Equal(t, "${user_config.shopify_shop}", got.Server.MCPConfig.Env["SHOPIFY_SHOP"])
		assert.Equal(t, "${user_config.shopify_api_version}", got.Server.MCPConfig.Env["SHOPIFY_API_VERSION"])

		shop, ok := got.UserConfig["shopify_shop"]
		require.True(t, ok)
		assert.Equal(t, "SHOPIFY_SHOP", shop.Title)
		assert.True(t, shop.Required, "{shop} has no spec-level default; user must supply it")
		assert.False(t, shop.Sensitive)
		assert.Contains(t, shop.Description, "{shop}")

		apiVersion, ok := got.UserConfig["shopify_api_version"]
		require.True(t, ok)
		assert.Equal(t, "SHOPIFY_API_VERSION", apiVersion.Title)
		assert.False(t, apiVersion.Required, "spec-defaulted vars are optional in MCPB user_config; presenting Required+Default together is contradictory and causes strict MCPB hosts to block install with the default pre-filled")
		assert.Equal(t, "2026-04", apiVersion.Default)
		assert.Contains(t, apiVersion.Description, "{api_version}")
	})

	t.Run("endpoint template var with spec-declared default is optional in user_config", func(t *testing.T) {
		dir := t.TempDir()
		writeManifest(t, dir, CLIManifest{
			APIName:                     "freshservice",
			DisplayName:                 "Freshservice",
			MCPBinary:                   "freshservice-pp-mcp",
			MCPReady:                    "full",
			AuthType:                    "api_key",
			AuthEnvVars:                 []string{"FRESHSERVICE_API_KEY"},
			EndpointTemplateVars:        []string{"domain"},
			EndpointTemplateVarDefaults: map[string]string{"domain": "yourcompany.freshservice.com"},
		})

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)

		domain, ok := got.UserConfig["freshservice_domain"]
		require.True(t, ok)
		assert.Equal(t, "yourcompany.freshservice.com", domain.Default,
			"spec-declared default flows through to MCPB user_config")
		assert.False(t, domain.Required,
			"Required: false avoids the install-blocking contradiction when MCPB hosts honor `required` strictly")
	})

	t.Run("composed auth emits optional user_config fields", func(t *testing.T) {
		dir := t.TempDir()
		writeManifest(t, dir, CLIManifest{
			APIName:     "pizza",
			MCPBinary:   "pizza-pp-mcp",
			MCPReady:    "partial",
			AuthType:    "composed",
			AuthEnvVars: []string{"PIZZA_AUTH"},
		})

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)

		key, ok := got.UserConfig["pizza_auth"]
		require.True(t, ok)
		assert.False(t, key.Required, "composed auth keeps user_config optional")
		assert.Contains(t, key.Description, "Optional.")
	})

	t.Run("api_key auth with auth_optional=true flips Required to false", func(t *testing.T) {
		// recipe-goat shape: USDA_FDC_API_KEY is api_key but only powers
		// opt-in `recipe get --nutrition`. spec.yaml's `auth.optional: true`
		// must override authRequiresCredential's per-type heuristic so the
		// MCPB Configure modal doesn't mark it Required.
		dir := t.TempDir()
		writeManifest(t, dir, CLIManifest{
			APIName:      "recipe-goat",
			DisplayName:  "Recipe Goat",
			MCPBinary:    "recipe-goat-pp-mcp",
			MCPReady:     "full",
			AuthType:     "api_key",
			AuthEnvVars:  []string{"USDA_FDC_API_KEY"},
			AuthKeyURL:   "https://fdc.nal.usda.gov/api-key-signup",
			AuthOptional: true,
		})

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)

		key, ok := got.UserConfig["usda_fdc_api_key"]
		require.True(t, ok)
		assert.False(t, key.Required, "auth_optional=true must flip Required to false even on api_key")
		assert.Contains(t, key.Description, "Optional.", "description prefix should reflect optional state")
		assert.Contains(t, key.Description, "https://fdc.nal.usda.gov/api-key-signup")
	})

	t.Run("rich auth user_config includes all declared env vars", func(t *testing.T) {
		dir := t.TempDir()
		writeManifest(t, dir, CLIManifest{
			APIName:     "rich-auth",
			DisplayName: "Rich Auth",
			MCPBinary:   "rich-auth-pp-mcp",
			MCPReady:    "full",
			AuthType:    "api_key",
			AuthKeyURL:  "https://rich-auth.example.com/oauth",
			AuthEnvVars: []string{"RICH_API_KEY", "RICH_CLIENT_SECRET", "RICH_SESSION"},
			AuthEnvVarSpecs: []spec.AuthEnvVar{
				{Name: "RICH_API_KEY", Kind: spec.AuthEnvVarKindPerCall, Required: true, Sensitive: true, Description: "Per-call API key."},
				{Name: "RICH_OPTIONAL", Kind: spec.AuthEnvVarKindPerCall, Required: false, Sensitive: false, Description: "Optional public selector."},
				{Name: "RICH_CLIENT_SECRET", Kind: spec.AuthEnvVarKindAuthFlowInput, Required: false, Sensitive: true, Description: "Sensitive setup secret."},
				{Name: "RICH_SESSION", Kind: spec.AuthEnvVarKindHarvested, Required: false, Sensitive: true},
			},
		})

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)

		assert.Equal(t, "${user_config.rich_api_key}", got.Server.MCPConfig.Env["RICH_API_KEY"])
		assert.Equal(t, "${user_config.rich_optional}", got.Server.MCPConfig.Env["RICH_OPTIONAL"])
		assert.Equal(t, "${user_config.rich_client_secret}", got.Server.MCPConfig.Env["RICH_CLIENT_SECRET"])
		assert.Equal(t, "${user_config.rich_session}", got.Server.MCPConfig.Env["RICH_SESSION"])

		required, ok := got.UserConfig["rich_api_key"]
		require.True(t, ok)
		assert.True(t, required.Required)
		assert.Equal(t, "Per-call API key.", required.Description)

		optional, ok := got.UserConfig["rich_optional"]
		require.True(t, ok)
		assert.False(t, optional.Required)
		assert.False(t, optional.Sensitive)
		assert.Equal(t, "Optional. Optional public selector.", optional.Description)

		secret, ok := got.UserConfig["rich_client_secret"]
		require.True(t, ok)
		assert.False(t, secret.Required)
		assert.True(t, secret.Sensitive)
		assert.Equal(t, "Optional. Sensitive setup secret.", secret.Description)

		session, ok := got.UserConfig["rich_session"]
		require.True(t, ok)
		assert.False(t, session.Required)
		assert.True(t, session.Sensitive)
		assert.Equal(t, "Optional. Stores RICH_SESSION after it is harvested by the auth setup flow for the Rich Auth MCP server.", session.Description)
		assert.NotContains(t, session.Description, "Get a credential from")
	})

	t.Run("composed apiKey + bearer surfaces sibling creds in user_config and env", func(t *testing.T) {
		dir := t.TempDir()
		writeManifest(t, dir, CLIManifest{
			APIName:     "stcompose",
			DisplayName: "ServiceTitan Compose",
			MCPBinary:   "stcompose-pp-mcp",
			MCPReady:    "full",
			AuthType:    "bearer_token",
			AuthEnvVars: []string{"ST_CLIENT_ID", "ST_CLIENT_SECRET"},
			AuthEnvVarSpecs: []spec.AuthEnvVar{
				{Name: "ST_CLIENT_ID", Kind: spec.AuthEnvVarKindAuthFlowInput, Required: true, Sensitive: false},
				{Name: "ST_CLIENT_SECRET", Kind: spec.AuthEnvVarKindAuthFlowInput, Required: true, Sensitive: true},
			},
			AuthAdditionalHeaders: []spec.AdditionalAuthHeader{
				{
					Header: "ST-App-Key",
					In:     "header",
					Scheme: "apiKeyHeader",
					EnvVar: spec.AuthEnvVar{
						Name:      "ST_APP_KEY",
						Kind:      spec.AuthEnvVarKindPerCall,
						Required:  true,
						Sensitive: true,
					},
				},
			},
		})

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)

		assert.Equal(t, "${user_config.st_app_key}", got.Server.MCPConfig.Env["ST_APP_KEY"],
			"sibling credential must forward through the launch env block")
		assert.Equal(t, "${user_config.st_client_id}", got.Server.MCPConfig.Env["ST_CLIENT_ID"])
		assert.Equal(t, "${user_config.st_client_secret}", got.Server.MCPConfig.Env["ST_CLIENT_SECRET"])
		uc, ok := got.UserConfig["st_app_key"]
		require.True(t, ok, "user_config must prompt for the sibling apiKey credential")
		assert.True(t, uc.Required)
		assert.True(t, uc.Sensitive)
		clientID, ok := got.UserConfig["st_client_id"]
		require.True(t, ok, "auth flow inputs must surface in user_config")
		assert.True(t, clientID.Required)
		assert.False(t, clientID.Sensitive)
		assert.Equal(t, "Collects ST_CLIENT_ID for the auth setup flow used by the ServiceTitan Compose MCP server.", clientID.Description)
		clientSecret, ok := got.UserConfig["st_client_secret"]
		require.True(t, ok, "auth flow secrets must surface in user_config")
		assert.True(t, clientSecret.Required)
		assert.True(t, clientSecret.Sensitive)
		assert.Equal(t, "Collects ST_CLIENT_SECRET for the auth setup flow used by the ServiceTitan Compose MCP server.", clientSecret.Description)
	})

	t.Run("sibling header credential surfaces even when primary env vars are absent", func(t *testing.T) {
		// Defensive: a manifest carrying AuthAdditionalHeaders but no primary
		// env vars (no AuthEnvVarSpecs, no AuthEnvVars) must still emit the
		// sibling credential into user_config and the env block. The generator
		// does not produce this combination today, but hand-crafted manifests
		// and future auth shapes (e.g. OAuth where the primary credential is
		// minted via a non-env code path) would otherwise silently 401.
		dir := t.TempDir()
		writeManifest(t, dir, CLIManifest{
			APIName:   "siblings-only",
			MCPBinary: "siblings-only-pp-mcp",
			MCPReady:  "full",
			AuthType:  "bearer_token",
			AuthAdditionalHeaders: []spec.AdditionalAuthHeader{
				{
					Header: "X-Sibling-Key",
					In:     "header",
					Scheme: "apiKeyHeader",
					EnvVar: spec.AuthEnvVar{
						Name:      "SIBLINGS_ONLY_KEY",
						Kind:      spec.AuthEnvVarKindPerCall,
						Required:  true,
						Sensitive: true,
					},
				},
			},
		})

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)

		assert.Equal(t, "${user_config.siblings_only_key}", got.Server.MCPConfig.Env["SIBLINGS_ONLY_KEY"])
		uc, ok := got.UserConfig["siblings_only_key"]
		require.True(t, ok, "sibling credential must surface in user_config")
		assert.True(t, uc.Required)
		assert.True(t, uc.Sensitive)
	})

	t.Run("auth metadata overrides user_config title and description", func(t *testing.T) {
		dir := t.TempDir()
		writeManifest(t, dir, CLIManifest{
			APIName:         "flightgoat",
			DisplayName:     "Flight GOAT",
			MCPBinary:       "flightgoat-pp-mcp",
			MCPReady:        "full",
			AuthType:        "api_key",
			AuthEnvVars:     []string{"FLIGHTAWARE_API_KEY"},
			AuthOptional:    true,
			AuthKeyURL:      "https://flightaware.com/commercial/aeroapi/",
			AuthTitle:       "FlightAware AeroAPI Key",
			AuthDescription: "Optional FlightAware AeroAPI credential for enriched flight data.",
		})

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)

		assert.Equal(t, "${user_config.flightaware_api_key}", got.Server.MCPConfig.Env["FLIGHTAWARE_API_KEY"])
		key, ok := got.UserConfig["flightaware_api_key"]
		require.True(t, ok)
		assert.Equal(t, "FlightAware AeroAPI Key", key.Title)
		assert.Equal(t, "Optional FlightAware AeroAPI credential for enriched flight data.", key.Description)
		assert.False(t, key.Required)
		assert.True(t, key.Sensitive)
	})

	t.Run("multiple optional env vars (company-goat shape)", func(t *testing.T) {
		dir := t.TempDir()
		writeManifest(t, dir, CLIManifest{
			APIName:     "company-goat",
			DisplayName: "Company GOAT",
			MCPBinary:   "company-goat-pp-mcp",
			MCPReady:    "full",
			AuthType:    "none",
			AuthEnvVars: []string{"GITHUB_TOKEN", "COMPANIES_HOUSE_API_KEY"},
		})

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)

		// Both env vars surface as user_config slots; auth_type "none" keeps
		// them optional even when env vars exist (sub-source credentials).
		assert.Len(t, got.UserConfig, 2)
		for _, key := range []string{"github_token", "companies_house_api_key"} {
			v, ok := got.UserConfig[key]
			require.True(t, ok, "user_config must include %q", key)
			assert.False(t, v.Required, "auth_type=none keeps env vars optional")
		}
	})

	t.Run("oauth2_refresh env vars are required", func(t *testing.T) {
		dir := t.TempDir()
		writeManifest(t, dir, CLIManifest{
			APIName:     "exact-online",
			DisplayName: "Exact Online",
			MCPBinary:   "exact-online-pp-mcp",
			MCPReady:    "full",
			AuthType:    "oauth2_refresh",
			AuthEnvVars: []string{"EXACT_ONLINE_CLIENT_ID", "EXACT_ONLINE_CLIENT_SECRET", "EXACT_ONLINE_REFRESH_TOKEN"},
		})

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)

		assert.Len(t, got.UserConfig, 3)
		for _, key := range []string{"exact_online_client_id", "exact_online_client_secret", "exact_online_refresh_token"} {
			v, ok := got.UserConfig[key]
			require.True(t, ok, "user_config must include %q", key)
			assert.True(t, v.Required, "oauth2_refresh credentials gate API calls")
		}
	})

	t.Run("no auth env vars → no user_config or env block", func(t *testing.T) {
		dir := t.TempDir()
		writeManifest(t, dir, CLIManifest{
			APIName:   "espn",
			MCPBinary: "espn-pp-mcp",
			MCPReady:  "full",
			AuthType:  "none",
		})

		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)

		assert.Empty(t, got.UserConfig)
		assert.Empty(t, got.Server.MCPConfig.Env)
	})
}

func TestEndpointTemplateEnvVarRejectsAuthCollision(t *testing.T) {
	m := CLIManifest{
		APIName:                      "shopify",
		AuthEnvVars:                  []string{"PRINTING_PRESS_CLIENT_PROFILE"},
		EndpointTemplateVars:         []string{"shop", "access_token"},
		EndpointTemplateEnvOverrides: map[string]string{"shop": "SHOPIFY_ACCESS_TOKEN"},
	}

	assert.True(t, isAuthOrCredentialEnvVar(m, "SHOPIFY_ACCESS_TOKEN"))
	assert.True(t, isAuthOrCredentialEnvVar(m, "PRINTING_PRESS_CLIENT_PROFILE"))
	assert.False(t, isAuthOrCredentialEnvVar(m, "SHOPIFY_SHOP"))
	assert.False(t, isAuthOrCredentialEnvVar(m, "ST_TENANT_ID"))

	assert.Equal(t, "SHOPIFY_SHOP", endpointTemplateEnvVar(m, "shop"),
		"credential-named override must fall back to the default endpoint env name")
	assert.Equal(t, "SHOPIFY_ACCESS_TOKEN", endpointTemplateEnvVar(m, "access_token"),
		"a placeholder whose own default name is credential-shaped is kept")

	legacy := m
	legacy.generatedEnvReads = map[string]struct{}{"SHOPIFY_ACCESS_TOKEN": {}}
	assert.Equal(t, "SHOPIFY_ACCESS_TOKEN", endpointTemplateEnvVar(legacy, "shop"),
		"scan-confirmed legacy Getenv must keep the colliding installer name")
	both := m
	both.generatedEnvReads = map[string]struct{}{
		"SHOPIFY_ACCESS_TOKEN": {},
		"SHOPIFY_SHOP":         {},
	}
	assert.Equal(t, "SHOPIFY_SHOP", endpointTemplateEnvVar(both, "shop"),
		"fresh source that already reads the default must not keep the colliding override")

	env := map[string]string{}
	vars := map[string]MCPBVar{}
	bindEndpointTemplateVars(m, env, vars)
	assert.Equal(t, "${user_config.shopify_shop}", env["SHOPIFY_SHOP"])
	assert.Equal(t, "${user_config.shopify_access_token}", env["SHOPIFY_ACCESS_TOKEN"],
		"required {access_token} must bind even though the default name looks like a credential")
	shop, ok := vars["shopify_shop"]
	require.True(t, ok)
	assert.False(t, shop.Sensitive)
	token, ok := vars["shopify_access_token"]
	require.True(t, ok)
	assert.True(t, token.Sensitive)
	assert.True(t, token.Required)
}

func TestWriteMCPBManifestPreservesExistingDisplayName(t *testing.T) {
	cases := []struct {
		name     string
		apiSlug  string
		existing string
		want     string
	}{
		{"single-word title-case brand (Wikipedia)", "wikipedia", "Wikipedia", "Wikipedia"},
		{"single-word title-case brand (Stripe)", "stripe", "Stripe", "Stripe"},
		{"all-caps brand (ESPN)", "espn", "ESPN", "ESPN"},
		{"branded with punctuation (Cal.com)", "cal-com", "Cal.com", "Cal.com"},
		{"multi-word brand (Company GOAT)", "company-goat", "Company GOAT", "Company GOAT"},
		{"lowercase slug treated as derived fallback", "espn", "espn", "espn"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeMCPBManifest(t, dir, MCPBManifest{
				ManifestVersion: MCPBManifestVersion,
				Name:            tc.apiSlug + "-pp-mcp",
				DisplayName:     tc.existing,
				Description:     "stale description",
			})
			// CLIManifest WITHOUT DisplayName forces the chain to fall
			// through to the existing manifest.
			writeManifest(t, dir, CLIManifest{
				APIName:   tc.apiSlug,
				MCPBinary: tc.apiSlug + "-pp-mcp",
				MCPReady:  "full",
			})

			require.NoError(t, WriteMCPBManifest(dir))
			assert.Equal(t, tc.want, readMCPBManifest(t, dir).DisplayName)
		})
	}
}

func TestWriteMCPBManifestDescription(t *testing.T) {
	t.Run("hand-edited description preserved over canonical", func(t *testing.T) {
		dir := t.TempDir()
		handEdit := "Find the best version of any recipe across 37 trusted sites with trust-aware ranking weights real reader signal."
		writeMCPBManifest(t, dir, MCPBManifest{
			ManifestVersion: MCPBManifestVersion,
			Name:            "recipe-goat-pp-mcp",
			DisplayName:     "Recipe Goat",
			Description:     handEdit,
		})
		writeManifest(t, dir, CLIManifest{
			APIName:     "recipe-goat",
			DisplayName: "Recipe Goat",
			MCPBinary:   "recipe-goat-pp-mcp",
			MCPReady:    "full",
			Description: "Recipe GOAT aggregates recipes from canonical-description-source.json",
		})

		require.NoError(t, WriteMCPBManifest(dir))
		assert.Equal(t, handEdit, readMCPBManifest(t, dir).Description)
	})

	t.Run("literal ellipsis description refreshed from canonical", func(t *testing.T) {
		dir := t.TempDir()
		writeMCPBManifest(t, dir, MCPBManifest{
			ManifestVersion: MCPBManifestVersion,
			Name:            "recipe-goat-pp-mcp",
			DisplayName:     "Recipe Goat",
			Description:     "Recipe GOAT aggregates recipes from...",
		})
		writeManifest(t, dir, CLIManifest{
			APIName:     "recipe-goat",
			DisplayName: "Recipe Goat",
			MCPBinary:   "recipe-goat-pp-mcp",
			MCPReady:    "full",
			Description: "Recipe GOAT aggregates recipes from canonical-description-source.json",
		})

		require.NoError(t, WriteMCPBManifest(dir))
		assert.Equal(t, "Recipe GOAT aggregates recipes from canonical-description-source.json", readMCPBManifest(t, dir).Description)
	})

	t.Run("derived-default existing description refreshed from canonical", func(t *testing.T) {
		dir := t.TempDir()
		writeMCPBManifest(t, dir, MCPBManifest{
			ManifestVersion: MCPBManifestVersion,
			Name:            "wikipedia-pp-mcp",
			DisplayName:     "Wikipedia",
			Description:     "Wikipedia API surface as MCP tools.",
		})
		writeManifest(t, dir, CLIManifest{
			APIName:     "wikipedia",
			DisplayName: "Wikipedia",
			MCPBinary:   "wikipedia-pp-mcp",
			MCPReady:    "full",
			Description: "Wikipedia REST API. Article summaries, search, related topics.",
		})

		require.NoError(t, WriteMCPBManifest(dir))
		assert.Equal(t, "Wikipedia REST API. Article summaries, search, related topics.", readMCPBManifest(t, dir).Description)
	})
}

func TestWriteMCPBManifest_DerivedDescriptionTrimsAPIFromDisplayName(t *testing.T) {
	// Spec authors commonly suffix " API" on info.title and
	// x-display-name. Without trimming, the derived description
	// concatenates "Stripe API" + " API surface as MCP tools." into
	// "Stripe API API surface as MCP tools." Single-source the trim
	// at concat sites; the manifest's display_name field still keeps
	// the unmodified spec value.
	tests := []struct {
		name        string
		displayName string
		want        string
	}{
		{"trailing API trimmed", "Stripe API", "Stripe API surface as MCP tools."},
		{"branded with punctuation+API trimmed", "Cal.com API", "Cal.com API surface as MCP tools."},
		{"no trailing API unchanged", "Stripe", "Stripe API surface as MCP tools."},
		{"embedded API not trimmed", "API Gateway", "API Gateway API surface as MCP tools."},
		{"trailing APIs (plural) not trimmed", "Stripe APIs", "Stripe APIs API surface as MCP tools."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeManifest(t, dir, CLIManifest{
				APIName:     "test",
				DisplayName: tc.displayName,
				MCPBinary:   "test-pp-mcp",
				MCPReady:    "full",
			})
			require.NoError(t, WriteMCPBManifest(dir))
			assert.Equal(t, tc.want, readMCPBManifest(t, dir).Description)
			// display_name field itself stays unmodified — only concat
			// sites trim the redundant " API" suffix.
			assert.Equal(t, tc.displayName, readMCPBManifest(t, dir).DisplayName)
		})
	}
}

func TestWriteMCPBManifest_MigratesPriorDoubledAPIDescription(t *testing.T) {
	// Manifests written before this fix carry the doubled form
	// "Stripe API API surface as MCP tools." On the next mcp-sync,
	// the new derived default ("Stripe API surface as MCP tools.")
	// no longer matches; a naive "preserve when not matching"
	// preserves the doubled form forever. Recognize the prior form
	// too so the regen refreshes to the trimmed default.
	dir := t.TempDir()
	writeMCPBManifest(t, dir, MCPBManifest{
		ManifestVersion: MCPBManifestVersion,
		Name:            "stripe-pp-mcp",
		DisplayName:     "Stripe API",
		Description:     "Stripe API API surface as MCP tools.",
	})
	writeManifest(t, dir, CLIManifest{
		APIName:     "stripe",
		DisplayName: "Stripe API",
		MCPBinary:   "stripe-pp-mcp",
		MCPReady:    "full",
	})
	require.NoError(t, WriteMCPBManifest(dir))
	assert.Equal(t, "Stripe API surface as MCP tools.", readMCPBManifest(t, dir).Description)
}

func TestWriteMCPBManifest_EnvVarDescriptionTrimsAPIFromDisplayName(t *testing.T) {
	// The user_config env var description's "<displayName> MCP server"
	// substring uses the same trim so "Stripe API MCP server" reads
	// as "Stripe MCP server" — slightly more natural English and
	// keeps the surfaces consistent.
	dir := t.TempDir()
	writeManifest(t, dir, CLIManifest{
		APIName:     "stripe",
		DisplayName: "Stripe API",
		MCPBinary:   "stripe-pp-mcp",
		MCPReady:    "full",
		AuthType:    "bearer_token",
		AuthEnvVars: []string{"STRIPE_TOKEN"},
	})
	require.NoError(t, WriteMCPBManifest(dir))
	got := readMCPBManifest(t, dir)
	require.NotNil(t, got.UserConfig)
	stripe, ok := got.UserConfig["stripe_token"]
	require.True(t, ok, "stripe_token user_config entry must exist")
	assert.Equal(t, "Sets STRIPE_TOKEN for the Stripe MCP server.", stripe.Description)
}

func TestRefreshCLIManifestFromSpecRefreshesDisplayName(t *testing.T) {
	// RefreshCLIManifestFromSpec must overwrite an existing
	// DisplayName, not preserve it — otherwise stale slug-derived
	// values survive across mcp-sync cycles.
	dir := t.TempDir()
	writeManifest(t, dir, CLIManifest{
		APIName:     "cal-com",
		DisplayName: "Cal Com", // stale slug-derived value
		MCPBinary:   "cal-com-pp-mcp",
		MCPReady:    "full",
	})
	parsed := &spec.APISpec{
		Name:        "cal-com",
		DisplayName: "Cal.com", // authoritative value from upstream preservation
	}

	require.NoError(t, RefreshCLIManifestFromSpec(dir, parsed))

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)
	var got CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, "Cal.com", got.DisplayName)
}

func TestRefreshCLIManifestFromSpecPreservesNovelFeaturesBuilt(t *testing.T) {
	dir := t.TempDir()
	built := []NovelFeatureManifest{
		{Name: "Health", Command: "health", Description: "Summarize health."},
		{Name: "Stale", Command: "stale", Description: "Find stale items."},
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, CLIManifestFilename), []byte(`{
  "schema_version": 1,
  "api_name": "example",
  "cli_name": "example-pp-cli",
  "auth_type": "api_key",
  "novel_features": [{"name":"Health","command":"health","description":"Summarize health."}],
  "novel_features_built": [
    {"name":"Health","command":"health","description":"Summarize health."},
    {"name":"Stale","command":"stale","description":"Find stale items."}
  ],
  "research_note": "keep-me"
}
`), 0o644))

	require.NoError(t, RefreshCLIManifestFromSpec(dir, &spec.APISpec{
		Name: "example",
		Auth: spec.AuthConfig{Type: "none"},
	}))

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &raw))
	assert.JSONEq(t, `[{"name":"Health","command":"health","description":"Summarize health."},{"name":"Stale","command":"stale","description":"Find stale items."}]`, string(raw["novel_features_built"]))
	assert.JSONEq(t, `"keep-me"`, string(raw["research_note"]), "unknown research-originated keys must survive refresh")

	got, err := ReadCLIManifest(dir)
	require.NoError(t, err)
	assert.Equal(t, "none", got.AuthType, "spec-derived auth_type must still refresh")
	require.Len(t, got.NovelFeaturesBuilt, 2)
	assert.Equal(t, built, got.NovelFeaturesBuilt)
	require.Len(t, got.NovelFeatures, 1)
}

func TestRefreshCLIManifestFromSpecPreservesHomepage(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, CLIManifestFilename), []byte(`{
  "schema_version": 1,
  "api_name": "example",
  "cli_name": "example-pp-cli",
  "homepage": "https://example.com"
}
`), 0o644))

	require.NoError(t, RefreshCLIManifestFromSpec(dir, &spec.APISpec{
		Name:       "example",
		WebsiteURL: "https://docs.example.com",
	}))

	got, err := ReadCLIManifest(dir)
	require.NoError(t, err)
	assert.Equal(t, "https://example.com", got.Homepage)
}

func TestRefreshCLIManifestFromSpecPreservesDataSources(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, CLIManifestFilename), []byte(`{
  "schema_version": 1,
  "api_name": "example",
  "cli_name": "example-pp-cli",
  "data_sources": [{"name": "Example Feed", "homepage": "https://example.com"}]
}
`), 0o644))

	require.NoError(t, RefreshCLIManifestFromSpec(dir, &spec.APISpec{Name: "example"}))

	got, err := ReadCLIManifest(dir)
	require.NoError(t, err)
	assert.Equal(t, []DataSource{{Name: "Example Feed", Homepage: "https://example.com"}}, got.DataSources)
}

func TestCLIManifestCatalogKeyOrderMatchesAcrossWritePaths(t *testing.T) {
	m := CLIManifest{
		SchemaVersion: 1,
		APIName:       "example",
		CLIName:       "example-pp-cli",
		Description:   "Example CLI.",
		Homepage:      "https://example.com",
		DataSources:   []DataSource{{Name: "Example Feed"}},
		MCPBinary:     "example-pp-mcp",
	}

	typedDir := t.TempDir()
	require.NoError(t, WriteCLIManifest(typedDir, m))
	typed, err := os.ReadFile(filepath.Join(typedDir, CLIManifestFilename))
	require.NoError(t, err)

	rawDir := t.TempDir()
	require.NoError(t, writeCLIManifestPreservingRaw(rawDir, m, map[string]json.RawMessage{
		"research_note": json.RawMessage(`"keep-me"`),
	}))
	merged, err := os.ReadFile(filepath.Join(rawDir, CLIManifestFilename))
	require.NoError(t, err)

	keyOrder := func(data []byte) []string {
		var keys []string
		for line := range strings.SplitSeq(string(data), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, `"`) && strings.Contains(line, `":`) {
				keys = append(keys, line[1:strings.Index(line[1:], `"`)+1])
			}
		}
		return keys
	}
	typedKeys := keyOrder(typed)
	mergedKeys := keyOrder(merged)
	require.Contains(t, typedKeys, "homepage")
	require.Contains(t, typedKeys, "data_sources")
	assert.Equal(t, "data_sources", typedKeys[slices.Index(typedKeys, "homepage")+1], "data_sources sits right after homepage")
	assert.Equal(t, typedKeys, mergedKeys[:len(typedKeys)], "homepage and data_sources must sit in the same position on both write paths")
}

func TestRefreshCLIManifestFromSpecPreservesCompactNovelFeaturesBuilt(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, CLIManifestFilename), []byte(`{
  "schema_version": 1,
  "api_name": "example",
  "cli_name": "example-pp-cli",
  "novel_features_built": [{"name":"Health","command":"health"}]
}
`), 0o644))

	require.NoError(t, RefreshCLIManifestFromSpec(dir, &spec.APISpec{Name: "example"}))

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &raw))
	assert.JSONEq(t, `[{"name":"Health","command":"health"}]`, string(raw["novel_features_built"]))

	got, err := ReadCLIManifest(dir)
	require.NoError(t, err)
	require.Len(t, got.NovelFeaturesBuilt, 1)
	assert.Equal(t, "Health", got.NovelFeaturesBuilt[0].Name)
	assert.Equal(t, "health", got.NovelFeaturesBuilt[0].Command)
	assert.Empty(t, got.NovelFeaturesBuilt[0].Description)
}

func writeManifest(t *testing.T, dir string, m CLIManifest) {
	t.Helper()
	data, err := json.Marshal(m)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, CLIManifestFilename), data, 0o644))
}

func writeMCPBManifest(t *testing.T, dir string, m MCPBManifest) {
	t.Helper()
	data, err := json.Marshal(m)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, MCPBManifestFilename), data, 0o644))
}

func readMCPBManifest(t *testing.T, dir string) MCPBManifest {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, MCPBManifestFilename))
	require.NoError(t, err)
	var got MCPBManifest
	require.NoError(t, json.Unmarshal(data, &got))
	return got
}

func TestDetectSpecFormat(t *testing.T) {
	tests := []struct {
		name     string
		data     []byte
		expected string
	}{
		{
			name:     "openapi json",
			data:     []byte(`{"openapi": "3.0.0", "info": {}}`),
			expected: "openapi3",
		},
		{
			name:     "openapi yaml",
			data:     []byte("openapi: 3.0.0\ninfo:\n  title: Test"),
			expected: "openapi3",
		},
		{
			name:     "swagger",
			data:     []byte(`{"swagger": "2.0"}`),
			expected: "openapi3",
		},
		{
			name:     "graphql",
			data:     []byte("type Query {\n  hello: String\n}"),
			expected: "graphql",
		},
		{
			name:     "internal spec",
			data:     []byte("name: test\nbase_url: https://api.example.com"),
			expected: "internal",
		},
		{
			name:     "internal spec with type prose in description",
			data:     []byte("name: payments\nbase_url: https://api.example.com\nresources:\n  payments:\n    endpoints:\n      list:\n        method: GET\n        path: /payments\n        params:\n          - name: payment_type\n            description: Free-text payment type label mentioning type Query and a scalar value\n"),
			expected: "internal",
		},
		{
			name:     "empty",
			data:     []byte{},
			expected: "internal",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, detectSpecFormat(tt.data))
		})
	}
}

func TestPopulateMCPMetadata(t *testing.T) {
	var m CLIManifest
	populateMCPMetadata(&m, &spec.APISpec{
		Name: "test",
		Auth: spec.AuthConfig{
			Type:        "cookie",
			EnvVars:     []string{"TEST_AUTH"},
			KeyURL:      "https://auth.example.com",
			Optional:    true,
			Title:       "Test Auth",
			Description: "Use this test credential.",
		},
		Resources: map[string]spec.Resource{
			"items": {
				Endpoints: map[string]spec.Endpoint{
					"list":   {Method: "GET", Path: "/items", NoAuth: true},
					"create": {Method: "POST", Path: "/items"},
				},
			},
		},
	})

	assert.Equal(t, "test-pp-mcp", m.MCPBinary)
	assert.Equal(t, 2, m.MCPToolCount)
	assert.Equal(t, 1, m.MCPPublicToolCount)
	assert.Equal(t, "partial", m.MCPReady)
	assert.Equal(t, "cookie", m.AuthType)
	assert.Equal(t, []string{"TEST_AUTH"}, m.AuthEnvVars)
	assert.Empty(t, m.AuthEnvVarSpecs)
	assert.Equal(t, "https://auth.example.com", m.AuthKeyURL)
	assert.True(t, m.AuthOptional)
	assert.Equal(t, "Test Auth", m.AuthTitle)
	assert.Equal(t, "Use this test credential.", m.AuthDescription)
}

func TestPopulateMCPMetadataPreservesManifestAuthPromptMetadata(t *testing.T) {
	m := CLIManifest{
		AuthKeyURL:      "https://auth.example.com",
		AuthTitle:       "Existing Auth",
		AuthDescription: "Existing credential instructions.",
		AuthOptional:    true,
	}
	populateMCPMetadata(&m, &spec.APISpec{
		Name: "test",
		Auth: spec.AuthConfig{Type: "api_key"},
	})

	assert.Equal(t, "https://auth.example.com", m.AuthKeyURL)
	assert.Equal(t, "Existing Auth", m.AuthTitle)
	assert.Equal(t, "Existing credential instructions.", m.AuthDescription)
	assert.True(t, m.AuthOptional)
}

func TestPopulateMCPMetadataRefreshesSpecAuthPromptMetadata(t *testing.T) {
	m := CLIManifest{
		AuthKeyURL:      "https://old.example.com",
		AuthTitle:       "Old Auth",
		AuthDescription: "Old credential instructions.",
	}
	populateMCPMetadata(&m, &spec.APISpec{
		Name: "test",
		Auth: spec.AuthConfig{
			Type:        "api_key",
			KeyURL:      "https://new.example.com",
			Title:       "New Auth",
			Description: "New credential instructions.",
			Optional:    true,
		},
	})

	assert.Equal(t, "https://new.example.com", m.AuthKeyURL)
	assert.Equal(t, "New Auth", m.AuthTitle)
	assert.Equal(t, "New credential instructions.", m.AuthDescription)
	assert.True(t, m.AuthOptional)
}

func TestPopulateMCPMetadataDoesNotMutateLargeMCPSurfaceDefault(t *testing.T) {
	parsed := &spec.APISpec{
		Name:      "test",
		Auth:      spec.AuthConfig{Type: "none"},
		Resources: map[string]spec.Resource{},
	}
	r := spec.Resource{Endpoints: map[string]spec.Endpoint{}}
	for i := range spec.DefaultOrchestrationThreshold + 1 {
		name := fmt.Sprintf("get_%d", i)
		r.Endpoints[name] = spec.Endpoint{Method: "GET", Path: fmt.Sprintf("/items/%d", i)}
	}
	parsed.Resources["items"] = r

	var m CLIManifest
	populateMCPMetadata(&m, parsed)

	assert.Equal(t, spec.DefaultOrchestrationThreshold+1, m.MCPToolCount)
	assert.Empty(t, parsed.MCP.Orchestration)
	assert.Empty(t, parsed.MCP.EndpointTools)
	assert.Empty(t, parsed.MCP.Transport)
}

func TestPopulateMCPMetadataMCPBinaryUsesAPINameWhenPresent(t *testing.T) {
	t.Run("uses canonical api_name slug over parsed title slug", func(t *testing.T) {
		m := CLIManifest{APIName: "youtube"}
		populateMCPMetadata(&m, &spec.APISpec{
			Name: "youtube-data",
			Auth: spec.AuthConfig{Type: "none"},
		})

		assert.Equal(t, "youtube-pp-mcp", m.MCPBinary)
	})

	t.Run("falls back to parsed name when api_name missing", func(t *testing.T) {
		var m CLIManifest
		populateMCPMetadata(&m, &spec.APISpec{
			Name: "youtube-data",
			Auth: spec.AuthConfig{Type: "none"},
		})

		assert.Equal(t, "youtube-data-pp-mcp", m.MCPBinary)
	})
}

func TestPopulateMCPMetadataIncludesTierEnvVars(t *testing.T) {
	var m CLIManifest
	populateMCPMetadata(&m, &spec.APISpec{
		Name: "tiered",
		Auth: spec.AuthConfig{
			Type:    "bearer_token",
			EnvVars: []string{"GLOBAL_TOKEN"},
		},
		TierRouting: spec.TierRoutingConfig{
			Tiers: map[string]spec.TierConfig{
				"free": {Auth: spec.AuthConfig{Type: "none"}},
				"paid": {
					Auth: spec.AuthConfig{
						Type:    "api_key",
						EnvVars: []string{"PAID_KEY", "GLOBAL_TOKEN"},
					},
				},
			},
		},
		Resources: map[string]spec.Resource{
			"items": {
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/items"},
				},
			},
		},
	})

	assert.Equal(t, []string{"GLOBAL_TOKEN", "PAID_KEY"}, m.AuthEnvVars)
}

func TestPopulateMCPMetadataMergesTierEnvVarSpecsWithTierOverride(t *testing.T) {
	var m CLIManifest
	populateMCPMetadata(&m, &spec.APISpec{
		Name: "tiered-rich",
		Auth: spec.AuthConfig{
			Type: "bearer_token",
			EnvVarSpecs: []spec.AuthEnvVar{
				{Name: "SHARED_TOKEN", Kind: spec.AuthEnvVarKindPerCall, Required: true, Sensitive: true, Description: "Global shared token."},
				{Name: "GLOBAL_ONLY", Kind: spec.AuthEnvVarKindPerCall, Required: true, Sensitive: true},
			},
		},
		TierRouting: spec.TierRoutingConfig{
			Tiers: map[string]spec.TierConfig{
				"enterprise": {
					Auth: spec.AuthConfig{
						Type:    "api_key",
						EnvVars: []string{"LEGACY_TIER_ONLY"},
					},
				},
				"paid": {
					Auth: spec.AuthConfig{
						Type: "api_key",
						EnvVarSpecs: []spec.AuthEnvVar{
							{Name: "SHARED_TOKEN", Kind: spec.AuthEnvVarKindPerCall, Required: false, Sensitive: true, Description: "Tier shared token."},
						},
					},
				},
			},
		},
	})

	assert.Equal(t, []string{"SHARED_TOKEN", "GLOBAL_ONLY", "LEGACY_TIER_ONLY"}, m.AuthEnvVars)
	assert.Equal(t, []spec.AuthEnvVar{
		{Name: "SHARED_TOKEN", Kind: spec.AuthEnvVarKindPerCall, Required: false, Sensitive: true, Description: "Tier shared token."},
		{Name: "GLOBAL_ONLY", Kind: spec.AuthEnvVarKindPerCall, Required: true, Sensitive: true},
		{Name: "LEGACY_TIER_ONLY", Kind: spec.AuthEnvVarKindPerCall, Required: true, Sensitive: true, Inferred: true},
	}, m.AuthEnvVarSpecs)
}

// TestPopulateMCPMetadataDisplayNamePrecedence pins:
//
//	spec.DisplayName (explicit) > existing m.DisplayName > EffectiveDisplayName fallback
func TestPopulateMCPMetadataDisplayNamePrecedence(t *testing.T) {
	t.Run("spec explicit wins over existing manifest value", func(t *testing.T) {
		m := CLIManifest{DisplayName: "Existing Name"}
		populateMCPMetadata(&m, &spec.APISpec{
			Name:        "test",
			DisplayName: "Spec Name",
			Auth:        spec.AuthConfig{Type: "none"},
		})
		assert.Equal(t, "Spec Name", m.DisplayName)
	})

	t.Run("existing manifest value preserved when spec is silent", func(t *testing.T) {
		m := CLIManifest{DisplayName: "Existing Name"}
		populateMCPMetadata(&m, &spec.APISpec{
			Name: "twoword",
			Auth: spec.AuthConfig{Type: "none"},
		})
		assert.Equal(t, "Existing Name", m.DisplayName)
	})

	t.Run("existing manifest value preserved over title-derived fallback", func(t *testing.T) {
		m := CLIManifest{DisplayName: "Existing Name"}
		populateMCPMetadata(&m, &spec.APISpec{
			Name:                        "existing-name",
			DisplayName:                 "Existing Name API",
			DisplayNameDerivedFromTitle: true,
			Auth:                        spec.AuthConfig{Type: "none"},
		})
		assert.Equal(t, "Existing Name", m.DisplayName)
	})

	t.Run("title-case fallback fires only when both spec and existing are empty", func(t *testing.T) {
		var m CLIManifest
		populateMCPMetadata(&m, &spec.APISpec{
			Name: "test-api",
			Auth: spec.AuthConfig{Type: "none"},
		})
		assert.Equal(t, "Test Api", m.DisplayName)
	})
}

// TestPopulateMCPMetadataCLIDescription pins that spec.cli_description
// overrides existing m.Description.
func TestPopulateMCPMetadataCLIDescription(t *testing.T) {
	t.Run("cli_description overrides existing description", func(t *testing.T) {
		m := CLIManifest{Description: "API-shaped description."}
		populateMCPMetadata(&m, &spec.APISpec{
			Name:           "test",
			CLIDescription: "CLI-shaped description.",
			Auth:           spec.AuthConfig{Type: "none"},
		})
		assert.Equal(t, "CLI-shaped description.", m.Description)
	})

	t.Run("empty cli_description leaves existing description in place", func(t *testing.T) {
		m := CLIManifest{Description: "Existing description."}
		populateMCPMetadata(&m, &spec.APISpec{
			Name: "test",
			Auth: spec.AuthConfig{Type: "none"},
		})
		assert.Equal(t, "Existing description.", m.Description)
	})
}

func TestPopulateMCPMetadataRegionLanguage(t *testing.T) {
	t.Run("spec values populate empty manifest", func(t *testing.T) {
		var m CLIManifest
		populateMCPMetadata(&m, &spec.APISpec{
			Name:        "pdok-location",
			Regions:     []string{"NL"},
			APILanguage: "nl",
			Auth:        spec.AuthConfig{Type: "none"},
		})

		assert.Equal(t, []string{"NL"}, m.Regions)
		assert.Equal(t, "nl", m.APILanguage)
	})

	t.Run("empty spec values preserve existing manifest values", func(t *testing.T) {
		m := CLIManifest{
			Regions:     []string{"EU"},
			APILanguage: "en",
		}
		populateMCPMetadata(&m, &spec.APISpec{
			Name: "pvgis",
			Auth: spec.AuthConfig{Type: "none"},
		})

		assert.Equal(t, []string{"EU"}, m.Regions)
		assert.Equal(t, "en", m.APILanguage)
	})
}

func TestRefreshCLIManifestFromSpecPreservesDurableDescription(t *testing.T) {
	dir := t.TempDir()
	existing := "Curated manifest description."
	writeManifest(t, dir, CLIManifest{
		APIName:     "asana",
		Description: existing,
	})

	err := RefreshCLIManifestFromSpec(dir, &spec.APISpec{
		Name:           "asana",
		CLIDescription: "Parsed spec fallback.",
		Auth:           spec.AuthConfig{Type: "none"},
	})
	require.NoError(t, err)

	got := readPublishedManifest(t, dir)
	assert.Equal(t, existing, got.Description)
}

func TestRefreshCLIManifestFromSpecReplacesLiteralEllipsisDescription(t *testing.T) {
	dir := t.TempDir()
	writeManifest(t, dir, CLIManifest{
		APIName:     "asana",
		Description: "Legacy truncated manifest description...",
	})

	err := RefreshCLIManifestFromSpec(dir, &spec.APISpec{
		Name:           "asana",
		CLIDescription: "Parsed spec fallback.",
		Auth:           spec.AuthConfig{Type: "none"},
	})
	require.NoError(t, err)

	got := readPublishedManifest(t, dir)
	assert.Equal(t, "Parsed spec fallback.", got.Description)
}

func TestWriteManifestForGenerateUsesExplicitGeneratedDescription(t *testing.T) {
	dir := t.TempDir()
	rich := "Local-first CLI for the Roam HQ API (chat, On-Air events, transcripts, SCIM, webhooks) with offline FTS search and agent-friendly JSON output."

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:     "asana",
		OutputDir:   dir,
		Description: rich,
		Spec: &spec.APISpec{
			Name:           "asana",
			CLIDescription: "Manage Asana workspaces from the terminal.",
			Auth:           spec.AuthConfig{Type: "none"},
		},
	})
	require.NoError(t, err)

	got := readPublishedManifest(t, dir)
	assert.Equal(t, rich, got.Description)
	assert.False(t, strings.HasSuffix(got.Description, "..."))
}

func TestWriteManifestForGenerateUsesExplicitGeneratedDisplayName(t *testing.T) {
	dir := t.TempDir()

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:     "alaska-airlines",
		OutputDir:   dir,
		DisplayName: "Alaska Airlines",
		Spec: &spec.APISpec{
			Name:                        "alaska-airlines",
			DisplayName:                 "Alaska Airlines API",
			DisplayNameDerivedFromTitle: true,
			Auth:                        spec.AuthConfig{Type: "none"},
		},
	})
	require.NoError(t, err)

	got := readPublishedManifest(t, dir)
	assert.Equal(t, "Alaska Airlines", got.DisplayName)
}

func TestWriteManifestForGeneratePreservesExistingDurableDescription(t *testing.T) {
	dir := t.TempDir()
	existing := "Curated CLI description that should survive force regeneration."
	writeManifest(t, dir, CLIManifest{
		APIName:     "asana",
		Description: existing,
	})

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:     "asana",
		OutputDir:   dir,
		Description: "Fresh generated fallback copy.",
		Spec: &spec.APISpec{
			Name: "asana",
			Auth: spec.AuthConfig{Type: "none"},
		},
	})
	require.NoError(t, err)

	got := readPublishedManifest(t, dir)
	assert.Equal(t, existing, got.Description)
}

func TestWriteManifestForGeneratePreservesExistingManifestExtras(t *testing.T) {
	dir := t.TempDir()
	existingRaw := `{
  "schema_version": 1,
  "api_name": "synthetic-polymarket",
  "cli_name": "synthetic-polymarket-pp-cli",
  "run_id": "20260523-171100",
  "owner": "original-owner",
  "printer": "original-printer",
  "printer_name": "Original Printer",
  "spec_url": "https://example.com/openapi.json",
  "api_version": "2026-05-23",
  "category": "other",
  "novel_features": [
    {
      "name": "Market scanner",
      "command": "markets scan",
      "description": "Finds active markets"
    }
  ],
  "operator_note": "published-library override"
}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, CLIManifestFilename), []byte(existingRaw), 0o644))

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "synthetic-polymarket",
		OutputDir: dir,
		Spec: &spec.APISpec{
			Name: "synthetic-polymarket",
			Auth: spec.AuthConfig{Type: "none"},
		},
	})
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &raw))
	assert.JSONEq(t, `"published-library override"`, string(raw["operator_note"]))

	got := readPublishedManifest(t, dir)
	assert.Equal(t, "20260523-171100", got.RunID)
	assert.Equal(t, "original-owner", got.Owner)
	assert.Equal(t, "original-printer", got.Printer)
	assert.Equal(t, "Original Printer", got.PrinterName)
	assert.Equal(t, "https://example.com/openapi.json", got.SpecURL)
	assert.Equal(t, "2026-05-23", got.APIVersion)
	assert.Equal(t, "other", got.Category)
	require.Len(t, got.NovelFeatures, 1)
	assert.Equal(t, "Market scanner", got.NovelFeatures[0].Name)
}

func TestWriteManifestForGenerateDropsLegacyCatalogEntry(t *testing.T) {
	dir := t.TempDir()
	existingRaw := `{
  "schema_version": 1,
  "api_name": "synthetic-polymarket",
  "cli_name": "synthetic-polymarket-pp-cli",
  "run_id": "20260523-171100",
  "catalog_entry": {
    "source": "embedded catalog"
  },
  "operator_note": "published-library override"
}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, CLIManifestFilename), []byte(existingRaw), 0o644))

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "synthetic-polymarket",
		OutputDir: dir,
		Spec: &spec.APISpec{
			Name: "synthetic-polymarket",
			Auth: spec.AuthConfig{Type: "none"},
		},
	})
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &raw))
	assert.NotContains(t, raw, "catalog_entry")
	assert.Contains(t, raw, "operator_note")

	got := readPublishedManifest(t, dir)
	assert.Equal(t, CurrentCLIManifestSchemaVersion, got.SchemaVersion)
}

func TestWriteManifestForGenerateDoesNotPreserveCrossAPIManifestExtras(t *testing.T) {
	dir := t.TempDir()
	existingRaw := `{
  "schema_version": 1,
  "api_name": "old-api",
  "cli_name": "old-api-pp-cli",
  "run_id": "20260523-171100",
  "owner": "old-owner",
  "printer": "old-printer",
  "category": "other",
  "novel_features": [
    {
      "name": "Old scanner",
      "command": "old scan",
      "description": "Old feature"
    }
  ],
  "operator_note": "published-library override"
}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, CLIManifestFilename), []byte(existingRaw), 0o644))

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "new-api",
		OutputDir: dir,
		Spec: &spec.APISpec{
			Name: "new-api",
			Auth: spec.AuthConfig{Type: "none"},
		},
	})
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &raw))
	assert.NotContains(t, raw, "operator_note")

	got := readPublishedManifest(t, dir)
	assert.Equal(t, "new-api", got.APIName)
	assert.NotEqual(t, "20260523-171100", got.RunID)
	assert.Empty(t, got.Owner)
	assert.Empty(t, got.Printer)
	assert.Empty(t, got.Category)
	assert.Empty(t, got.NovelFeatures)
}

func TestWriteManifestForGenerateDoesNotPreserveStaleSpecURLWhenFreshSourceIsPath(t *testing.T) {
	dir := t.TempDir()
	specPath := filepath.Join(dir, "openapi.json")
	require.NoError(t, os.WriteFile(specPath, []byte(`{"openapi":"3.0.0","info":{"title":"Synthetic Polymarket","version":"1.0.0"},"paths":{}}`), 0o644))
	existingRaw := `{
  "schema_version": 1,
  "api_name": "synthetic-polymarket",
  "cli_name": "synthetic-polymarket-pp-cli",
  "spec_url": "https://example.com/old-openapi.json",
  "operator_note": "published-library override"
}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, CLIManifestFilename), []byte(existingRaw), 0o644))

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "synthetic-polymarket",
		SpecSrcs:  []string{specPath},
		OutputDir: dir,
		Spec: &spec.APISpec{
			Name: "synthetic-polymarket",
			Auth: spec.AuthConfig{Type: "none"},
		},
	})
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &raw))
	assert.NotContains(t, raw, "operator_note")
	assert.NotContains(t, raw, "spec_url")

	got := readPublishedManifest(t, dir)
	assert.Empty(t, got.SpecURL)
	// Repointed to the shipped archive name.
	assert.Equal(t, "spec.json", got.SpecPath)
}

func TestWriteManifestForGenerateFreshValuesReplaceExistingManifestExtras(t *testing.T) {
	dir := t.TempDir()
	existingRaw := `{
  "schema_version": 1,
  "api_name": "synthetic-polymarket",
  "cli_name": "synthetic-polymarket-pp-cli",
  "category": "other",
  "display_name": "Stale Display",
  "owner": "stale-owner",
  "printer": "stale-printer",
  "printer_name": "Stale Printer",
  "novel_features": [
    {
      "name": "Stale scanner",
      "command": "stale scan",
      "description": "Old feature"
    }
  ],
  "operator_note": "published-library override"
}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, CLIManifestFilename), []byte(existingRaw), 0o644))

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:     "synthetic-polymarket",
		OutputDir:   dir,
		DisplayName: "Fresh Display",
		Owner:       "fresh-owner",
		Printer:     "fresh-printer",
		PrinterName: "Fresh Printer",
		NovelFeatures: []NovelFeatureManifest{
			{
				Name:        "Fresh scanner",
				Command:     "fresh scan",
				Description: "Fresh feature",
			},
		},
		Spec: &spec.APISpec{
			Name:     "synthetic-polymarket",
			Category: "travel",
			Auth:     spec.AuthConfig{Type: "none"},
		},
	})
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &raw))
	assert.JSONEq(t, `"published-library override"`, string(raw["operator_note"]))

	got := readPublishedManifest(t, dir)
	assert.Equal(t, "travel", got.Category)
	assert.Equal(t, "Fresh Display", got.DisplayName)
	assert.Equal(t, "fresh-owner", got.Owner)
	assert.Equal(t, "fresh-printer", got.Printer)
	assert.Equal(t, "Fresh Printer", got.PrinterName)
	require.Len(t, got.NovelFeatures, 1)
	assert.Equal(t, "Fresh scanner", got.NovelFeatures[0].Name)
}

func TestWriteManifestForGenerateEmptyFreshNovelFeaturesClearExisting(t *testing.T) {
	dir := t.TempDir()
	writeManifest(t, dir, CLIManifest{
		APIName:  "synthetic-polymarket",
		CLIName:  "synthetic-polymarket-pp-cli",
		Category: "other",
		NovelFeatures: []NovelFeatureManifest{
			{
				Name:        "Stale scanner",
				Command:     "stale scan",
				Description: "Old feature",
			},
		},
	})

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:       "synthetic-polymarket",
		OutputDir:     dir,
		NovelFeatures: []NovelFeatureManifest{},
		Spec: &spec.APISpec{
			Name: "synthetic-polymarket",
			Auth: spec.AuthConfig{Type: "none"},
		},
	})
	require.NoError(t, err)

	got := readPublishedManifest(t, dir)
	assert.Empty(t, got.NovelFeatures)
}

func TestWriteManifestForGenerateReplacesLiteralEllipsisDescription(t *testing.T) {
	dir := t.TempDir()
	fresh := "Curated description without a truncation marker."
	writeManifest(t, dir, CLIManifest{
		APIName:     "asana",
		Description: "Legacy truncated description...",
	})

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:     "asana",
		OutputDir:   dir,
		Description: fresh,
		Spec: &spec.APISpec{
			Name: "asana",
			Auth: spec.AuthConfig{Type: "none"},
		},
	})
	require.NoError(t, err)

	got := readPublishedManifest(t, dir)
	assert.Equal(t, fresh, got.Description)
}

// TestWriteManifestForGeneratePopulatesCategoryFromSpec pins that generated
// CLIs carry their spec.Category through to .printing-press.json. Without this,
// verify-skill's canonical-sections check expects the install URL to use
// "other" while the rendered SKILL (which reads category from the spec
// via the template's .Category) uses the real category — a structural
// drift that breaks publish for any synthetic-CLI category.
func TestWriteManifestForGeneratePopulatesCategoryFromSpec(t *testing.T) {
	dir := t.TempDir()

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "synthetic-travel-cli",
		OutputDir: dir,
		Spec: &spec.APISpec{
			Name:     "synthetic-travel-cli",
			Category: "travel",
			Auth:     spec.AuthConfig{Type: "none"},
		},
	})
	require.NoError(t, err)

	got := readPublishedManifest(t, dir)
	assert.Equal(t, "travel", got.Category, "spec.Category should populate manifest.Category for synthetic CLIs")
}

// TestWriteManifestForGenerateNoCategoryAnywhere pins that the manifest's
// category stays empty when the spec does not carry one.
// (verify-skill / install_section.go then default to "other" downstream;
// that fallback is the intended behavior for un-categorized CLIs.)
func TestWriteManifestForGenerateNoCategoryAnywhere(t *testing.T) {
	dir := t.TempDir()

	err := WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "synthetic-uncategorized",
		OutputDir: dir,
		Spec: &spec.APISpec{
			Name: "synthetic-uncategorized",
			Auth: spec.AuthConfig{Type: "none"},
		},
	})
	require.NoError(t, err)

	got := readPublishedManifest(t, dir)
	assert.Empty(t, got.Category, "manifest.Category should stay empty when no source provides one")
}

func TestPersistGenerateCategoryWritesResearchStateAndPipelineState(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("PRINTING_PRESS_HOME", tmp)
	t.Setenv("PRINTING_PRESS_SCOPE", "test-scope")
	t.Setenv("PRINTING_PRESS_REPO_ROOT", tmp)

	workDir := filepath.Join(tmp, "working", "test-pp-cli")
	require.NoError(t, os.MkdirAll(workDir, 0o755))
	state := NewStateWithRun("test", workDir, "run-persist-cat", "test-scope")
	require.NoError(t, state.Save())

	researchDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(researchDir, "state.json"), []byte(`{"api_name":"test","run_id":"run-persist-cat"}`+"\n"), 0o644))

	require.NoError(t, PersistGenerateCategory(researchDir, workDir, "ai"))

	loaded, err := FindStateByWorkingDir(workDir)
	require.NoError(t, err)
	assert.Equal(t, "ai", loaded.Category)

	rs, ok := loadGenerateResearchState(researchDir)
	require.True(t, ok)
	assert.Equal(t, "ai", rs.Category)
}

func TestPersistGenerateCategoryReturnsParseError(t *testing.T) {
	researchDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(researchDir, "state.json"), []byte("not json"), 0o644))
	err := PersistGenerateCategory(researchDir, "", "ai")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parsing research state")
}

func TestWriteManifestForGenerateRepointsSpecPathToArchivedSpec(t *testing.T) {
	dir := t.TempDir()
	specContent := []byte(`{"openapi": "3.0.0", "info": {"title": "Test"}}`)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "spec.json"), specContent, 0o644))

	// Local source spec basename (exa-openapi.json) does not exist in the
	// packaged tree; the manifest must point at the shipped spec.json.
	require.NoError(t, WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "test-api",
		SpecSrcs:  []string{filepath.Join(t.TempDir(), "exa-openapi.json")},
		OutputDir: dir,
		RunID:     "20260517-091036",
	}))

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)
	var got CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, "spec.json", got.SpecPath,
		"spec_path must resolve to the shipped archived spec, not the source basename")
}

func TestWriteManifestForGenerateKeepsSourceBasenameWhenNoArchivedSpec(t *testing.T) {
	dir := t.TempDir()
	// No spec.json/spec.yaml/spec.yml in OutputDir: a direct caller without an
	// archive name must keep the source basename instead of fabricating one.
	require.NoError(t, WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "test-api",
		SpecSrcs:  []string{filepath.Join(t.TempDir(), "schema.graphql")},
		OutputDir: dir,
		RunID:     "20260517-091036",
	}))

	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	require.NoError(t, err)
	var got CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, "schema.graphql", got.SpecPath,
		"without an archive name, an unrecognized source extension stays unchanged")
}

func TestWriteManifestForGenerateUsesSelectedArchiveName(t *testing.T) {
	tests := []struct {
		name     string
		sources  []string
		archive  string
		wantPath string
	}{
		{
			name:     "merged specs use JSON archive",
			sources:  []string{"v1.yaml", "v2.yaml"},
			archive:  "spec.json",
			wantPath: "spec.json",
		},
		{
			name:     "nonstandard source uses selected YAML archive",
			sources:  []string{"schema.graphql"},
			archive:  "spec.yaml",
			wantPath: "spec.yaml",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, WriteManifestForGenerate(GenerateManifestParams{
				APIName:         "test-api",
				SpecSrcs:        tt.sources,
				SpecArchiveName: tt.archive,
				OutputDir:       dir,
				RunID:           "20260517-091036",
			}))

			got := readPublishedManifest(t, dir)
			assert.Equal(t, tt.wantPath, got.SpecPath)
		})
	}
}

func TestSourceRegistersPlatformSource(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		src  string
		want bool
	}{
		{name: "definition only", src: "func registerPlatformSource(registration platformSourceRegistration) {\n}\n", want: false},
		{name: "call in init", src: "func init() {\n\tregisterPlatformSource(platformSourceRegistration{Source: \"shopify\"})\n}\n", want: true},
		{name: "definition then call", src: "func registerPlatformSource(registration platformSourceRegistration) {}\nfunc init() { registerPlatformSource(platformSourceRegistration{}) }\n", want: true},
		{name: "unrelated", src: "package cli\n", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, sourceRegistersPlatformSource(tt.src))
		})
	}
}

func TestNeedsMCPBClientProfileBindingSkipsGeneratedDefinition(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "internal", "cli"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "internal", "cli", "platform_cli.go"), []byte(`package cli

func registerPlatformSource(registration platformSourceRegistration) {
}
`), 0o644))
	assert.False(t, needsMCPBClientProfileBinding(dir))

	require.NoError(t, os.WriteFile(filepath.Join(dir, "internal", "cli", "adapter.go"), []byte(`package cli

func init() {
	registerPlatformSource(platformSourceRegistration{Source: "shopify"})
}
`), 0o644))
	assert.True(t, needsMCPBClientProfileBinding(dir))
}

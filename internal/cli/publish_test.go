package cli

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/artifacts"
	"github.com/mvanhorn/cli-printing-press/v4/internal/generator"
	"github.com/mvanhorn/cli-printing-press/v4/internal/govulncheck"
	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/mvanhorn/cli-printing-press/v4/internal/pipeline"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// skipIfRootCannotSimulateUnreadable skips tests that rely on chmod 0
// making a file unreadable. Root bypasses file-mode checks on Linux, so
// these tests can't produce the expected copy failure when euid == 0
// (CI sandboxes, devcontainers, some cloud runners).
func skipIfRootCannotSimulateUnreadable(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("running as root; chmod 0 does not block reads — cannot simulate an unreadable-file failure")
	}
}

func publishCheckByName(t *testing.T, result ValidateResult, name string) CheckResult {
	t.Helper()
	for _, check := range result.Checks {
		if check.Name == name {
			return check
		}
	}
	t.Fatalf("missing %q check in %#v", name, result.Checks)
	return CheckResult{}
}

func stubPublishPackageValidation(t *testing.T) {
	t.Helper()
	previous := runValidationForPublishPackage
	runValidationForPublishPackage = func(dir string) ValidateResult {
		return ValidateResult{
			Passed:  true,
			CLIName: "test-pp-cli",
			APIName: "test",
			Checks:  []CheckResult{{Name: "test validation stub", Passed: true}},
		}
	}
	t.Cleanup(func() {
		runValidationForPublishPackage = previous
	})
}

func stubPublishIdentityCommands(t *testing.T, gitScript, ghScript string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake shell scripts are Unix-only")
	}
	dir := t.TempDir()
	if gitScript != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "git"), []byte(gitScript), 0o755))
	}
	if ghScript != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "gh"), []byte(ghScript), 0o755))
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestPublishValidateMissingManifest(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	require.NoError(t, os.MkdirAll(cliDir, 0o755))

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"validate", "--dir", cliDir, "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	// Should fail with ExitPublishError
	require.Error(t, err)

	var result ValidateResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	assert.False(t, result.Passed)

	// Find the manifest check
	var manifestCheck *CheckResult
	for i := range result.Checks {
		if result.Checks[i].Name == "manifest" {
			manifestCheck = &result.Checks[i]
			break
		}
	}
	require.NotNil(t, manifestCheck)
	assert.False(t, manifestCheck.Passed)
	assert.Contains(t, manifestCheck.Error, "missing")
}

func TestPublishValidateManifestMissingFields(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	require.NoError(t, os.MkdirAll(cliDir, 0o755))

	// Write a manifest missing required fields
	writeTestManifest(t, cliDir, pipeline.CLIManifest{SchemaVersion: 1})

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"validate", "--dir", cliDir, "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.Error(t, err)

	var result ValidateResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	assert.False(t, result.Passed)

	var manifestCheck *CheckResult
	for i := range result.Checks {
		if result.Checks[i].Name == "manifest" {
			manifestCheck = &result.Checks[i]
			break
		}
	}
	require.NotNil(t, manifestCheck)
	assert.False(t, manifestCheck.Passed)
	assert.Contains(t, manifestCheck.Error, "missing required manifest fields")
}

func TestPublishValidateRejectsStaleAttributionManifest(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "openrouter-pp-cli")
	require.NoError(t, os.MkdirAll(cliDir, 0o755))

	writeTestManifest(t, cliDir, pipeline.CLIManifest{
		SchemaVersion:        0,
		PrintingPressVersion: "4.2.0",
		APIName:              "openrouter",
		CLIName:              "openrouter-pp-cli",
		RunID:                "20260509-165428",
		Printer:              "rvdlaar",
	})

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"validate", "--dir", cliDir, "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.Error(t, err)

	var result ValidateResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	assert.False(t, result.Passed)

	manifestCheck := publishCheckByName(t, result, "manifest")
	assert.False(t, manifestCheck.Passed)
	assert.Contains(t, manifestCheck.Error, fmt.Sprintf("schema_version must be %d", pipeline.CurrentCLIManifestSchemaVersion))
}

func TestPublishManifestContractRejectsPrinterSentinel(t *testing.T) {
	stubPublishIdentityCommands(t,
		"#!/bin/sh\nexit 1\n",
		"#!/bin/sh\nexit 1\n",
	)

	issues := validatePublishManifestContract(t.TempDir(), pipeline.CLIManifest{
		SchemaVersion:        pipeline.CurrentCLIManifestSchemaVersion,
		PrintingPressVersion: "4.2.1",
		APIName:              "test",
		CLIName:              "test-pp-cli",
		RunID:                "20260509-000000",
		Printer:              "USER",
		PrinterName:          "Test User",
	})

	// A sentinel printer backfills into a sentinel creator, so both are flagged.
	require.Len(t, issues, 2)
	assert.Contains(t, issues[0], "creator.handle must not be the literal sentinel")
	assert.Contains(t, issues[1], "printer must not be the literal sentinel")
}

func TestPublishManifestContractBackfillsPrinterSentinelFromCurrentIdentity(t *testing.T) {
	stubPublishIdentityCommands(t,
		`#!/bin/sh
if [ "$1" = "config" ] && [ "$2" = "github.user" ]; then
  echo tmchow
  exit 0
fi
if [ "$1" = "config" ] && [ "$2" = "user.name" ]; then
  echo "Trevin Chow"
  exit 0
fi
exit 1
`,
		`#!/bin/sh
if [ "$1" = "api" ] && [ "$2" = "users/tmchow" ]; then
  echo '{"login":"tmchow","name":"Trevin Chow"}'
  exit 0
fi
exit 1
`,
	)

	issues := validatePublishManifestContract(t.TempDir(), pipeline.CLIManifest{
		SchemaVersion:        pipeline.CurrentCLIManifestSchemaVersion,
		PrintingPressVersion: "4.2.1",
		APIName:              "test",
		CLIName:              "test-pp-cli",
		RunID:                "20260509-000000",
		Printer:              "USER",
		PrinterName:          "USER",
	})

	assert.Empty(t, issues)
}

func TestPublishManifestContractBackfillsAttributionFromGh(t *testing.T) {
	stubPublishIdentityCommands(t,
		"#!/bin/sh\nexit 0\n",
		`#!/bin/sh
if [ "$1" = "api" ] && [ "$2" = "user" ]; then
  echo '{"login":"nlarkin1986","name":"Nick Larkin"}'
  exit 0
fi
if [ "$1" = "api" ] && [ "$2" = "users/nlarkin1986" ]; then
  echo '{"login":"nlarkin1986","name":"Nick Larkin"}'
  exit 0
fi
exit 1
`,
	)

	issues := validatePublishManifestContract(t.TempDir(), pipeline.CLIManifest{
		SchemaVersion:        pipeline.CurrentCLIManifestSchemaVersion,
		PrintingPressVersion: "4.2.1",
		APIName:              "test",
		CLIName:              "test-pp-cli",
		RunID:                "20260509-000000",
	})

	assert.Empty(t, issues)
}

func TestPublishManifestContractDoesNotMixGitAndGhAttributionFallbacks(t *testing.T) {
	stubPublishIdentityCommands(t,
		`#!/bin/sh
if [ "$1" = "config" ] && [ "$2" = "github.user" ]; then
  echo stalebot
  exit 0
fi
exit 1
`,
		`#!/bin/sh
if [ "$1" = "api" ] && [ "$2" = "user" ]; then
  echo '{"login":"nlarkin1986","name":"Nick Larkin"}'
  exit 0
fi
if [ "$1" = "api" ] && [ "$2" = "users/nlarkin1986" ]; then
  echo '{"login":"nlarkin1986","name":"Nick Larkin"}'
  exit 0
fi
exit 1
`,
	)

	issues := validatePublishManifestContract(t.TempDir(), pipeline.CLIManifest{
		SchemaVersion:        pipeline.CurrentCLIManifestSchemaVersion,
		PrintingPressVersion: "4.2.1",
		APIName:              "test",
		CLIName:              "test-pp-cli",
		RunID:                "20260509-000000",
	})

	assert.Empty(t, issues)
}

func TestPublishManifestContractBackfillsPrinterNameFromExistingPrinter(t *testing.T) {
	stubPublishIdentityCommands(t,
		"",
		`#!/bin/sh
if [ "$1" = "api" ] && [ "$2" = "users/amitav13" ]; then
  echo '{"login":"amitav13","name":"Amitav Khandelwal"}'
  exit 0
fi
exit 1
`,
	)

	issues := validatePublishManifestContract(t.TempDir(), pipeline.CLIManifest{
		SchemaVersion:        pipeline.CurrentCLIManifestSchemaVersion,
		PrintingPressVersion: "4.2.1",
		APIName:              "test",
		CLIName:              "test-pp-cli",
		RunID:                "20260509-000000",
		Printer:              "amitav13",
	})

	assert.Empty(t, issues)
}

func TestBackfillPackagedManifestAttributionPreservesUnknownFields(t *testing.T) {
	stubPublishIdentityCommands(t,
		"#!/bin/sh\nexit 0\n",
		`#!/bin/sh
if [ "$1" = "api" ] && [ "$2" = "user" ]; then
  echo '{"login":"amitav13","name":"Amitav Khandelwal"}'
  exit 0
fi
exit 1
`,
	)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, pipeline.CLIManifestFilename), []byte(`{
  "schema_version": 1,
  "printing_press_version": "4.2.1",
  "api_name": "test",
  "cli_name": "test-pp-cli",
  "run_id": "20260509-000000",
  "custom_field": {"keep": true}
}`+"\n"), 0o644))

	require.NoError(t, backfillPackagedManifestAttribution(dir))

	data, err := os.ReadFile(filepath.Join(dir, pipeline.CLIManifestFilename))
	require.NoError(t, err)
	var got map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &got))
	assert.JSONEq(t, `"amitav13"`, string(got["printer"]))
	assert.JSONEq(t, `"Amitav Khandelwal"`, string(got["printer_name"]))
	assert.JSONEq(t, `{"keep": true}`, string(got["custom_field"]))
	var creator spec.Person
	require.NoError(t, json.Unmarshal(got["creator"], &creator))
	assert.Equal(t, "amitav13", creator.Handle)
	assert.Equal(t, "Amitav Khandelwal", creator.Name)
}

func TestBackfillPackagedManifestAttributionPreservesManifestMode(t *testing.T) {
	stubPublishIdentityCommands(t,
		"#!/bin/sh\nexit 0\n",
		`#!/bin/sh
if [ "$1" = "api" ] && [ "$2" = "user" ]; then
  echo '{"login":"amitav13","name":"Amitav Khandelwal"}'
  exit 0
fi
exit 1
`,
	)
	dir := t.TempDir()
	manifestPath := filepath.Join(dir, pipeline.CLIManifestFilename)
	require.NoError(t, os.WriteFile(manifestPath, []byte(`{
  "schema_version": 1,
  "printing_press_version": "4.2.1",
  "api_name": "test",
  "cli_name": "test-pp-cli",
  "run_id": "20260509-000000"
}`+"\n"), 0o600))

	require.NoError(t, backfillPackagedManifestAttribution(dir))

	info, err := os.Stat(manifestPath)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o600), info.Mode().Perm())
}

func TestBackfillPackagedManifestAttributionReplacesPrinterSentinel(t *testing.T) {
	stubPublishIdentityCommands(t,
		`#!/bin/sh
if [ "$1" = "config" ] && [ "$2" = "github.user" ]; then
  echo tmchow
  exit 0
fi
if [ "$1" = "config" ] && [ "$2" = "user.name" ]; then
  echo "Trevin Chow"
  exit 0
fi
exit 1
`,
		"#!/bin/sh\nexit 1\n",
	)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, pipeline.CLIManifestFilename), []byte(`{
  "schema_version": 1,
  "printing_press_version": "4.2.1",
  "api_name": "test",
  "cli_name": "test-pp-cli",
  "run_id": "20260509-000000",
  "printer": "USER",
  "printer_name": "USER"
}`+"\n"), 0o644))

	require.NoError(t, backfillPackagedManifestAttribution(dir))

	data, err := os.ReadFile(filepath.Join(dir, pipeline.CLIManifestFilename))
	require.NoError(t, err)
	var got map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &got))
	assert.JSONEq(t, `"tmchow"`, string(got["printer"]))
	assert.JSONEq(t, `"Trevin Chow"`, string(got["printer_name"]))
	var creator spec.Person
	require.NoError(t, json.Unmarshal(got["creator"], &creator))
	assert.Equal(t, "tmchow", creator.Handle)
	assert.Equal(t, "Trevin Chow", creator.Name)
}

func TestBackfillPackagedManifestAttributionPreservesExistingCreator(t *testing.T) {
	stubPublishIdentityCommands(t,
		`#!/bin/sh
if [ "$1" = "config" ] && [ "$2" = "github.user" ]; then
  echo tmchow
  exit 0
fi
if [ "$1" = "config" ] && [ "$2" = "user.name" ]; then
  echo "Trevin Chow"
  exit 0
fi
exit 1
`,
		"#!/bin/sh\nexit 1\n",
	)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, pipeline.CLIManifestFilename), []byte(`{
  "schema_version": 1,
  "printing_press_version": "4.2.1",
  "api_name": "test",
  "cli_name": "test-pp-cli",
  "run_id": "20260509-000000",
  "printer": "jane-doe",
  "printer_name": "Jane Doe",
  "creator": {"handle":"jane-doe","name":"Jane Doe"}
}`+"\n"), 0o644))

	require.NoError(t, backfillPackagedManifestAttribution(dir))

	data, err := os.ReadFile(filepath.Join(dir, pipeline.CLIManifestFilename))
	require.NoError(t, err)
	var got pipeline.CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))
	require.NotNil(t, got.Creator)
	assert.Equal(t, "jane-doe", got.Creator.Handle)
	assert.Equal(t, "Jane Doe", got.Creator.Name)
}

func TestBackfillPackagedManifestAttributionFailsWithoutFallback(t *testing.T) {
	stubPublishIdentityCommands(t,
		"#!/bin/sh\nexit 1\n",
		"#!/bin/sh\nexit 1\n",
	)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, pipeline.CLIManifestFilename), []byte(`{
  "schema_version": 1,
  "printing_press_version": "4.2.1",
  "api_name": "test",
  "cli_name": "test-pp-cli",
  "run_id": "20260509-000000"
}`+"\n"), 0o644))

	err := backfillPackagedManifestAttribution(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "attribution")
	assert.Contains(t, err.Error(), "fallback")
}

func TestPublishManifestContractRejectsUnresolvablePrinterHandle(t *testing.T) {
	stubPublishIdentityCommands(t,
		"",
		`#!/bin/sh
if [ "$1" = "api" ] && [ "$2" = "users/vinnypasceri" ]; then
  echo "gh: Not Found (HTTP 404)" >&2
  exit 1
fi
exit 1
`,
	)

	issues := validatePublishManifestContract(t.TempDir(), pipeline.CLIManifest{
		SchemaVersion:        pipeline.CurrentCLIManifestSchemaVersion,
		PrintingPressVersion: "4.2.1",
		APIName:              "test",
		CLIName:              "test-pp-cli",
		RunID:                "20260509-000000",
		Printer:              "vinnypasceri",
		PrinterName:          "Vinny Pasceri",
	})

	require.Len(t, issues, 1)
	assert.Contains(t, issues[0], `printer "vinnypasceri" does not resolve to a GitHub user`)
}

func TestPublishManifestContractRejectsUnverifiedPrinterHandle(t *testing.T) {
	stubPublishIdentityCommands(t,
		"",
		`#!/bin/sh
if [ "$1" = "api" ] && [ "$2" = "users/vinnypasceri" ]; then
  echo "gh: authentication required" >&2
  exit 1
fi
exit 1
`,
	)

	issues := validatePublishManifestContract(t.TempDir(), pipeline.CLIManifest{
		SchemaVersion:        pipeline.CurrentCLIManifestSchemaVersion,
		PrintingPressVersion: "4.2.1",
		APIName:              "test",
		CLIName:              "test-pp-cli",
		RunID:                "20260509-000000",
		Printer:              "vinnypasceri",
		PrinterName:          "Vinny Pasceri",
	})

	require.Len(t, issues, 1)
	assert.Contains(t, issues[0], `could not verify printer "vinnypasceri" with gh`)
	assert.Contains(t, issues[0], "authentication required")
}

func TestPublishManifestContractRequiresMCPMetadataFiles(t *testing.T) {
	stubPublishIdentityCommands(t,
		"",
		`#!/bin/sh
if [ "$1" = "api" ] && [ "$2" = "users/tmchow" ]; then
  echo '{"login":"tmchow","name":"Trevin Chow"}'
  exit 0
fi
exit 1
`,
	)

	issues := validatePublishManifestContract(t.TempDir(), pipeline.CLIManifest{
		SchemaVersion:        pipeline.CurrentCLIManifestSchemaVersion,
		PrintingPressVersion: "4.2.1",
		APIName:              "test",
		CLIName:              "test-pp-cli",
		RunID:                "20260509-000000",
		Printer:              "tmchow",
		PrinterName:          "Trevin Chow",
		MCPBinary:            "test-pp-mcp",
	})

	assert.Contains(t, strings.Join(issues, "\n"), "manifest.json")
	assert.Contains(t, strings.Join(issues, "\n"), "tools-manifest.json")
}

func TestPublishValidateMissingDirFlag(t *testing.T) {
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"validate", "--json"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--dir is required")
}

func TestPublishValidateManuscriptsWarnOnly(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	require.NoError(t, os.MkdirAll(cliDir, 0o755))

	writeTestManifest(t, cliDir, pipeline.CLIManifest{
		SchemaVersion: 1,
		APIName:       "test",
		CLIName:       "test-pp-cli",
	})

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"validate", "--dir", cliDir, "--json"})

	output, _ := runWithCapturedStdout(t, cmd.Execute)

	var result ValidateResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))

	// Find the manuscripts check
	var msCheck *CheckResult
	for i := range result.Checks {
		if result.Checks[i].Name == "manuscripts" {
			msCheck = &result.Checks[i]
			break
		}
	}
	require.NotNil(t, msCheck, "manuscripts check should always be present")
	// Manuscripts missing should be a warning, not a failure
	assert.True(t, msCheck.Passed, "manuscripts check should pass (warn-only)")
	assert.NotEmpty(t, msCheck.Warning, "should have a warning about missing manuscripts")
}

func TestPublishValidateJSONHasAllChecks(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	require.NoError(t, os.MkdirAll(cliDir, 0o755))

	writeTestManifest(t, cliDir, pipeline.CLIManifest{
		SchemaVersion: 1,
		APIName:       "test",
		CLIName:       "test-pp-cli",
	})

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"validate", "--dir", cliDir, "--json"})

	output, _ := runWithCapturedStdout(t, cmd.Execute)

	var result ValidateResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))

	// Should have all publish validation check names
	checkNames := make(map[string]bool)
	for _, c := range result.Checks {
		checkNames[c.Name] = true
	}

	// All checks should be present (they may fail in test env, but must exist)
	expectedChecks := []string{"manifest", "transcendence", "phase5", "go mod tidy", "module path", "govulncheck", "go vet", "go build", "--help", "--version", "verify-skill", "patches", "manuscripts"}
	for _, name := range expectedChecks {
		assert.True(t, checkNames[name], "should have %q check", name)
	}
	assert.Len(t, result.Checks, len(expectedChecks), "should have exactly the expected checks")
}

func TestCheckPatchRecordsFailsWhenCallSiteMissing(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, pipeline.EnsurePatchesDir(dir))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "internal", "store"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "internal", "store", "sync.go"), []byte("package store\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, pipeline.PatchesDirName, "drop-envelope.json"), []byte(`{
  "schema_version": 2,
  "id": "drop-envelope",
  "files": ["internal/store/sync.go"],
  "call_sites": ["if guardAgainstErrorEnvelope("]
}
`), 0o644))

	check := checkPatchRecords(dir)
	assert.False(t, check.Passed)
	assert.Equal(t, "patches", check.Name)
	assert.Contains(t, check.Error, `patch "drop-envelope"`)
	assert.Contains(t, check.Error, "absent from recorded files")
}

func TestPublishValidateFailsWithoutPhase5Marker(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	writeTestManifest(t, cliDir, pipeline.CLIManifest{
		SchemaVersion:        pipeline.CurrentCLIManifestSchemaVersion,
		PrintingPressVersion: "test-version",
		APIName:              "test",
		CLIName:              "test-pp-cli",
		RunID:                "run-missing-phase5",
		Printer:              "tmchow",
		PrinterName:          "Trevin Chow",
		AuthType:             "api_key",
		NovelFeatures: []pipeline.NovelFeatureManifest{
			{Name: "Insight", Command: "insight", Description: "Show test insight."},
		},
	})

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"validate", "--dir", cliDir, "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.Error(t, err)

	var result ValidateResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	assert.False(t, result.Passed)

	var phase5Check *CheckResult
	for i := range result.Checks {
		if result.Checks[i].Name == "phase5" {
			phase5Check = &result.Checks[i]
			break
		}
	}
	require.NotNil(t, phase5Check)
	assert.False(t, phase5Check.Passed)
	assert.Contains(t, phase5Check.Error, "missing")
}

func TestPublishValidateRequiresTranscendenceFeatures(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	require.NoError(t, os.MkdirAll(cliDir, 0o755))

	data, err := json.MarshalIndent(pipeline.CLIManifest{
		SchemaVersion:        pipeline.CurrentCLIManifestSchemaVersion,
		PrintingPressVersion: "test-version",
		APIName:              "test",
		CLIName:              "test-pp-cli",
		RunID:                "20260301-000000",
		Printer:              "tmchow",
		PrinterName:          "Trevin Chow",
	}, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, pipeline.CLIManifestFilename), data, 0o644))

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"validate", "--dir", cliDir, "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.Error(t, err)

	var result ValidateResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	assert.False(t, result.Passed)

	var check *CheckResult
	for i := range result.Checks {
		if result.Checks[i].Name == "transcendence" {
			check = &result.Checks[i]
			break
		}
	}
	require.NotNil(t, check)
	assert.False(t, check.Passed)
	assert.Contains(t, check.Error, "no novel features recorded")
}

func TestPublishValidateExitCode(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	require.NoError(t, os.MkdirAll(cliDir, 0o755))
	// No manifest -> validation fails

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"validate", "--dir", cliDir, "--json"})

	_, err := runWithCapturedStdout(t, cmd.Execute)
	require.Error(t, err)

	var exitErr *ExitError
	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, ExitPublishError, exitErr.Code, "should use ExitPublishError exit code")
}

func TestRunGoVulnCheckRequiresGoMod(t *testing.T) {
	result := runGoVulnCheck(t.TempDir())
	assert.False(t, result.Passed)
	assert.Equal(t, govulncheck.Name, result.Name)
	assert.Equal(t, "go.mod not found", result.Error)
}

func TestRunGoVulnCheckUsesPinnedDefaultCommandWithModuleToolchain(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake shell go binary is Unix-only")
	}
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/test\n\ngo 1.26.12\n"), 0o644))

	fakeBin := t.TempDir()
	callsPath := filepath.Join(t.TempDir(), "go-calls.txt")
	fakeGo := filepath.Join(fakeBin, "go")
	require.NoError(t, os.WriteFile(fakeGo, []byte(`#!/bin/sh
printf 'args=%s\n' "$*" >> "$FAKE_GO_CALLS"
printf 'toolchain=%s\n' "$GOTOOLCHAIN" >> "$FAKE_GO_CALLS"
echo "fake govulncheck failure" >&2
exit 42
`), 0o755))
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_GO_CALLS", callsPath)
	t.Setenv("GOTOOLCHAIN", "auto")

	result := runGoVulnCheck(dir)
	assert.False(t, result.Passed)
	assert.Equal(t, govulncheck.Name, result.Name)
	assert.Contains(t, result.Error, "fake govulncheck failure")

	calls, err := os.ReadFile(callsPath)
	require.NoError(t, err)
	assert.Equal(t, "args=run "+govulncheck.ToolModule+" ./...\ntoolchain=go1.26.12\n", string(calls))
	assert.NotContains(t, string(calls), "-show")
	assert.NotContains(t, string(calls), "verbose")
}

func TestPublishPackageMissingDirFlag(t *testing.T) {
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--json"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--dir is required")
}

func TestPublishPackageMissingCategoryFlag(t *testing.T) {
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", "/tmp/fake", "--json"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--category is required")
}

func TestPublishPackageMissingTargetAndDestFlags(t *testing.T) {
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", "/tmp/fake", "--category", "ai", "--json"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--target or --dest is required")
}

func TestPublishPackageTargetAndDestMutuallyExclusive(t *testing.T) {
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", "/tmp/fake", "--category", "ai", "--target", "/tmp/a", "--dest", "/tmp/b", "--json"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mutually exclusive")
}

func TestPublishPackageTargetExists(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	require.NoError(t, os.MkdirAll(cliDir, 0o755))

	writeTestManifest(t, cliDir, pipeline.CLIManifest{
		SchemaVersion: 1,
		APIName:       "test",
		CLIName:       "test-pp-cli",
	})

	// Create target directory (already exists)
	target := filepath.Join(home, "staging")
	require.NoError(t, os.MkdirAll(target, 0o755))

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "developer-tools", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/developer-tools/test", "--json"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already exists")
}

func TestPublishPackageCategoryPathTraversal(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	require.NoError(t, os.MkdirAll(cliDir, 0o755))

	writeTestManifest(t, cliDir, pipeline.CLIManifest{
		SchemaVersion: 1,
		APIName:       "test",
		CLIName:       "test-pp-cli",
	})

	tests := []struct {
		name     string
		category string
		wantErr  string
	}{
		{"dotdot traversal", "../../../escape", "simple slug"},
		{"forward slash", "foo/bar", "simple slug"},
		{"backslash", "foo\\bar", "simple slug"},
		{"dotdot only", "..", "simple slug"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "staging")
			cmd := newPublishCmd()
			cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", tt.category, "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/" + tt.category + "/test", "--json"})

			err := cmd.Execute()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestPublishPackageRejectsUnknownCategory(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "banana", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/banana/test", "--json"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--category must be one of:")
}

func TestPublishPackageBackfillsPatchesIndexForLegacyCLI(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)
	require.NoFileExists(t, filepath.Join(cliDir, pipeline.PatchesIndexFilename))
	require.NoDirExists(t, filepath.Join(cliDir, pipeline.PatchesDirName))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))

	// A legacy CLI with no patches index gets the empty per-patch directory
	// backfilled (kept by .gitkeep), not the legacy single-array file.
	gitkeep := filepath.Join(result.StagedDir, pipeline.PatchesDirName, pipeline.PatchesGitKeepName)
	require.FileExists(t, gitkeep)
	require.NoFileExists(t, filepath.Join(result.StagedDir, pipeline.PatchesIndexFilename))
}

func TestPublishPackageRemovesBlankReleaseManifest(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, pipeline.CLIReleaseManifestFilename), []byte(`{
  "schema_version": 1,
  "slug": "test",
  "cli_name": "test-pp-cli",
  "version": "",
  "released_at": "",
  "source_commit": ""
}`+"\n"), 0o644))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	require.NoFileExists(t, filepath.Join(result.StagedDir, pipeline.CLIReleaseManifestFilename))
}

func TestPublishPackagePreservesPopulatedReleaseManifest(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)
	releaseLedger := []byte(`{
  "schema_version": 1,
  "slug": "test",
  "cli_name": "test-pp-cli",
  "version": "2026.6.2",
  "released_at": "2026-06-02T00:00:00Z",
  "source_commit": "abc123",
  "changes": [{
    "title": "feat(test): preserve release history",
    "pr": 1372,
    "url": "https://github.com/mvanhorn/printing-press-library/pull/1372",
    "commit": "14a3685ce9929e28fe44aabd980d8bda8f53088b"
  }]
}` + "\n")
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, pipeline.CLIReleaseManifestFilename), releaseLedger, 0o644))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	got, err := os.ReadFile(filepath.Join(result.StagedDir, pipeline.CLIReleaseManifestFilename))
	require.NoError(t, err)
	assert.Equal(t, releaseLedger, got)
}

func TestPublishPackageNormalizesManifestCategoryToPublishCategory(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	manifestPath := filepath.Join(cliDir, pipeline.CLIManifestFilename)
	data, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	var manifest map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &manifest))
	manifest["category"] = json.RawMessage(`"productivity"`)
	data, err = json.MarshalIndent(manifest, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifestPath, append(data, '\n'), 0o644))
	skillInstall := generator.CanonicalSkillInstallSection("test", "productivity")
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "SKILL.md"), []byte("# Test CLI\n\n"+skillInstall+"\n## Command Reference\n\n- `test-pp-cli insight` — Show test insight\n\n## Usage\n\n```bash\ntest-pp-cli insight --agent\n```\n"), 0o644))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))

	data, err = os.ReadFile(filepath.Join(result.StagedDir, pipeline.CLIManifestFilename))
	require.NoError(t, err)
	var got pipeline.CLIManifest
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, "other", got.Category)

	data, err = os.ReadFile(manifestPath)
	require.NoError(t, err)
	var source pipeline.CLIManifest
	require.NoError(t, json.Unmarshal(data, &source))
	assert.Equal(t, "productivity", source.Category, "publish package should normalize only the staged copy")
}

func TestPublishPackageFailsWhenSkillReferencesUnknownCommand(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)

	// Regression guard: library CI caught SKILL.md references such as
	// `wikipedia-pp-cli feed get-on-this-day` where the shipped CLI only had
	// `feed`. publish package should fail locally before staging that PR.
	skillPath := filepath.Join(cliDir, "SKILL.md")
	f, err := os.OpenFile(skillPath, os.O_APPEND|os.O_WRONLY, 0o644)
	require.NoError(t, err)
	_, err = f.WriteString("\n```bash\ntest-pp-cli hallucinated-command --agent\n```\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "validation failed")

	var result ValidateResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	assert.False(t, result.Passed)

	var skillCheck *CheckResult
	for i := range result.Checks {
		if result.Checks[i].Name == "verify-skill" {
			skillCheck = &result.Checks[i]
			break
		}
	}
	require.NotNil(t, skillCheck)
	assert.False(t, skillCheck.Passed)
	assert.Contains(t, skillCheck.Error, "unknown-command")

	_, statErr := os.Stat(target)
	assert.ErrorIs(t, statErr, os.ErrNotExist, "failed verification should not create staging target")
}

func TestPublishPackageDoesNotStageCompiledBinary(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))

	_, sourceErr := os.Stat(filepath.Join(cliDir, "test-pp-cli"))
	assert.ErrorIs(t, sourceErr, os.ErrNotExist, "validation should not leave a root binary behind")

	_, stagedErr := os.Stat(filepath.Join(result.StagedDir, "test-pp-cli"))
	assert.ErrorIs(t, stagedErr, os.ErrNotExist, "packaged source should not include a compiled binary")
}

func TestPublishPackageStripsBuildDir(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	// Simulate autoBundleForHost output: build/ exists in the source
	// dir with a host-platform .mcpb and a staged binary copy.
	buildDir := filepath.Join(cliDir, "build")
	require.NoError(t, os.MkdirAll(filepath.Join(buildDir, "stage", "bin"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(buildDir, "test-pp-mcp-darwin-arm64.mcpb"), []byte("zip-bytes"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(buildDir, "stage", "bin", "test-pp-mcp"), []byte("staged-binary"), 0o755))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))

	// Source build/ stays intact — we don't touch the user's working tree.
	_, sourceErr := os.Stat(buildDir)
	assert.NoError(t, sourceErr, "package must not delete the source build/ dir")

	// Staged tree must have no build/ — CI is canonical for distribution.
	_, stagedErr := os.Stat(filepath.Join(result.StagedDir, "build"))
	assert.ErrorIs(t, stagedErr, os.ErrNotExist, "staged dir must not include build/")
}

func TestPublishPackageExcludesLiveCheckDirsAndStrayExecutables(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	plant := func(path string, data []byte, mode os.FileMode) {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, data, mode))
	}
	staleExe := filepath.Join(cliDir, ".printing-press-live-check-2895911864", "foo-pp-cli.exe")
	nestedExe := filepath.Join(cliDir, "nested", "deep", ".printing-press-live-check-3501810456", "foo-pp-cli.exe")
	strayExe := filepath.Join(cliDir, "nested", "stray.exe")
	strayELF := filepath.Join(cliDir, "internal", "cli", "stray-bin")
	helper := filepath.Join(cliDir, "scripts", "helper.sh")
	plant(staleExe, []byte("MZ leftover"), 0o755)
	plant(nestedExe, []byte("still here"), 0o644)
	plant(strayExe, []byte("not a real image"), 0o644)
	plant(strayELF, []byte{0x7f, 'E', 'L', 'F', 0x02}, 0o755)
	plant(helper, []byte("#!/bin/sh\necho ok\n"), 0o755)

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))

	for _, path := range []string{staleExe, nestedExe, strayExe, strayELF, helper} {
		_, srcErr := os.Stat(path)
		assert.NoError(t, srcErr, "package must not delete source-tree file %s", path)
	}

	assert.NoDirExists(t, filepath.Join(result.StagedDir, ".printing-press-live-check-2895911864"))
	assert.NoDirExists(t, filepath.Join(result.StagedDir, "nested", "deep", ".printing-press-live-check-3501810456"))
	assert.NoFileExists(t, filepath.Join(result.StagedDir, "nested", "stray.exe"))
	assert.NoFileExists(t, filepath.Join(result.StagedDir, "internal", "cli", "stray-bin"))
	require.FileExists(t, filepath.Join(result.StagedDir, "scripts", "helper.sh"))
	require.FileExists(t, filepath.Join(result.StagedDir, "cmd", "test-pp-cli", "main.go"))
}

func TestPublishPackageStripsRootBinaries(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	// Simulate an operator who ran `go build ./cmd/...` (or `make build` /
	// `make build-mcp` without `-o bin/...`): binaries land at the CLI
	// dir root, named per the generator convention. None of these should
	// reach the staged tree, regardless of which one the publish skill's
	// rm -f line happened to enumerate.
	for _, name := range []string{
		"test",        // phantom bare-slug binary
		"test-pp-cli", // primary CLI binary
		"test-pp-mcp", // MCP peer binary (now covered by both code-level strip and skill cleanup)
		"cli.test",    // compiled `go test -c` binary
	} {
		require.NoError(t, os.WriteFile(filepath.Join(cliDir, name), []byte("\x7fELF"), 0o755))
	}
	require.NoError(t, os.MkdirAll(filepath.Join(cliDir, "cmd", "test-pp-mcp"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "cmd", "test-pp-mcp", "main.go"), []byte("package main\nfunc main() {}\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "root_test.go"), []byte("package main\n"), 0o644))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))

	// Source binaries stay — we don't mutate the operator's working tree.
	for _, name := range []string{"test", "test-pp-cli", "test-pp-mcp", "cli.test", "root_test.go"} {
		_, srcErr := os.Stat(filepath.Join(cliDir, name))
		assert.NoError(t, srcErr, "package must not delete source-tree file %s", name)
	}

	// Staged tree must have none of them.
	for _, name := range []string{"test", "test-pp-cli", "test-pp-mcp", "cli.test"} {
		_, stagedErr := os.Stat(filepath.Join(result.StagedDir, name))
		assert.ErrorIs(t, stagedErr, os.ErrNotExist, "staged dir must not include root-level binary %s", name)
	}
	require.FileExists(t, filepath.Join(result.StagedDir, "cmd", "test-pp-cli", "main.go"), "staged dir should keep CLI command source")
	require.FileExists(t, filepath.Join(result.StagedDir, "cmd", "test-pp-mcp", "main.go"), "staged dir should keep MCP command source")
	require.FileExists(t, filepath.Join(result.StagedDir, "root_test.go"), "staged dir should keep Go test source files")
	require.FileExists(t, filepath.Join(result.StagedDir, pipeline.MCPBManifestFilename), "MCP command directory should emit an MCPB manifest")
}

func TestPublishPackageStampsRuntimeVersionFromBaseDir(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "internal", "cli", "version.go"), []byte("package cli\n\n// version is the printed CLI's version, overridable at build time via ldflags.\nvar version = \"0.0.0-dev\"\n\nfunc newVersionCmd() {}\n"), 0o644))

	base := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(base, "internal", "cli"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(base, "internal", "cli", "root.go"), []byte("package cli\n\nvar version = \"2026.8.1\"\n"), 0o644))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--base-dir", base, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	root, err := os.ReadFile(filepath.Join(result.StagedDir, "internal", "cli", "root.go"))
	require.NoError(t, err)
	assert.Contains(t, string(root), "var version = \"2026.8.1\"")
	version, err := os.ReadFile(filepath.Join(result.StagedDir, "internal", "cli", "version.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(version), "var version")
	assert.Contains(t, string(version), "func newVersionCmd()")
}

func TestPublishPackageKeepsBaseDirHomepage(t *testing.T) {
	tests := []struct {
		name   string
		base   string
		source string
		want   string
	}{
		{name: "base entry homepage wins", base: "https://test.com", source: "https://test.io", want: "https://test.com"},
		{name: "base entry homepage fills an empty source", base: "https://test.com", want: "https://test.com"},
		{name: "source homepage kept when base has none", source: "https://test.io", want: "https://test.io"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := setLibraryTestEnv(t)
			cliDir := filepath.Join(home, "library", "test-pp-cli")
			writePublishableTestCLI(t, cliDir)
			stubPublishPackageValidation(t)
			if tt.source != "" {
				manifest, err := pipeline.ReadCLIManifest(cliDir)
				require.NoError(t, err)
				manifest.Homepage = tt.source
				writeTestManifest(t, cliDir, manifest)
			}

			base := t.TempDir()
			writeTestManifest(t, base, pipeline.CLIManifest{
				SchemaVersion: pipeline.CurrentCLIManifestSchemaVersion,
				APIName:       "test",
				CLIName:       "test-pp-cli",
				Homepage:      tt.base,
			})

			target := filepath.Join(t.TempDir(), "staging")
			cmd := newPublishCmd()
			cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--base-dir", base, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

			output, err := runWithCapturedStdout(t, cmd.Execute)
			require.NoError(t, err)
			var result PackageResult
			require.NoError(t, json.Unmarshal([]byte(output), &result))

			staged, err := pipeline.ReadCLIManifest(result.StagedDir)
			require.NoError(t, err)
			assert.Equal(t, tt.want, staged.Homepage)
		})
	}
}

func TestPublishPackageKeepsBaseDirDataSources(t *testing.T) {
	baseList := []pipeline.DataSource{{Name: "Base Feed", Homepage: "https://test.com"}}
	sourceList := []pipeline.DataSource{{Name: "Source Feed"}}
	tests := []struct {
		name   string
		base   []pipeline.DataSource
		source []pipeline.DataSource
		want   []pipeline.DataSource
	}{
		{name: "base entry list wins", base: baseList, source: sourceList, want: baseList},
		{name: "base entry list fills an empty source", base: baseList, want: baseList},
		{name: "source list kept when base has none", source: sourceList, want: sourceList},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := setLibraryTestEnv(t)
			cliDir := filepath.Join(home, "library", "test-pp-cli")
			writePublishableTestCLI(t, cliDir)
			stubPublishPackageValidation(t)
			if tt.source != nil {
				manifest, err := pipeline.ReadCLIManifest(cliDir)
				require.NoError(t, err)
				manifest.DataSources = tt.source
				writeTestManifest(t, cliDir, manifest)
			}

			base := t.TempDir()
			writeTestManifest(t, base, pipeline.CLIManifest{
				SchemaVersion: pipeline.CurrentCLIManifestSchemaVersion,
				APIName:       "test",
				CLIName:       "test-pp-cli",
				DataSources:   tt.base,
			})

			target := filepath.Join(t.TempDir(), "staging")
			cmd := newPublishCmd()
			cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--base-dir", base, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

			output, err := runWithCapturedStdout(t, cmd.Execute)
			require.NoError(t, err)
			var result PackageResult
			require.NoError(t, json.Unmarshal([]byte(output), &result))

			staged, err := pipeline.ReadCLIManifest(result.StagedDir)
			require.NoError(t, err)
			assert.Equal(t, tt.want, staged.DataSources)
		})
	}
}

func TestPublishPackageStampsRuntimeVersionFromDestStash(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "internal", "cli", "version.go"), []byte("package cli\n\nvar version = \"0.0.0-dev\"\n\nfunc newVersionCmd() {}\n"), 0o644))

	destDir := filepath.Join(t.TempDir(), "publish-repo")
	existing := filepath.Join(destDir, "library", "other", "test", "internal", "cli")
	require.NoError(t, os.MkdirAll(existing, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(existing, "root.go"), []byte("package cli\n\nvar version = \"2026.8.1\"\n"), 0o644))

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--dest", destDir, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	root, err := os.ReadFile(filepath.Join(result.StagedDir, "internal", "cli", "root.go"))
	require.NoError(t, err)
	assert.Contains(t, string(root), "var version = \"2026.8.1\"")
	version, err := os.ReadFile(filepath.Join(result.StagedDir, "internal", "cli", "version.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(version), "var version")
}

func TestPublishPackagePreservesOperatorMCPBManifest(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)
	require.NoError(t, os.MkdirAll(filepath.Join(cliDir, "cmd", "test-pp-mcp"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "cmd", "test-pp-mcp", "main.go"), []byte("package main\nfunc main() {}\n"), 0o644))

	manifest, err := pipeline.ReadCLIManifest(cliDir)
	require.NoError(t, err)
	manifest.AuthType = "api_key"
	manifest.AuthEnvVars = []string{"TEST_API_KEY"}
	manifest.MCPBinary = "test-pp-mcp"
	writeTestManifest(t, cliDir, manifest)

	configDir := filepath.Join(cliDir, "internal", "config")
	require.NoError(t, os.MkdirAll(configDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "hooks.go"), []byte(`package config

import "os"

func probe() {
	_ = os.Getenv("APPDATA")
	_ = os.Getenv("TEST_API_KEY")
	_ = os.Getenv("TEST_QUOTA_PROJECT")
	_ = os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")
}
`), 0o644))
	require.NoError(t, pipeline.WriteMCPBManifest(cliDir))

	data, err := os.ReadFile(filepath.Join(cliDir, pipeline.MCPBManifestFilename))
	require.NoError(t, err)
	var edited pipeline.MCPBManifest
	require.NoError(t, json.Unmarshal(data, &edited))
	apiKey := edited.UserConfig["test_api_key"]
	require.True(t, apiKey.Required, "classifier starts the spec credential required")
	apiKey.Required = false
	apiKey.Description = "Operator kept the token optional for ADC."
	edited.UserConfig["test_api_key"] = apiKey
	if edited.Server.MCPConfig.Env == nil {
		edited.Server.MCPConfig.Env = map[string]string{}
	}
	edited.Server.MCPConfig.Env["APPDATA"] = "${user_config.appdata}"
	edited.UserConfig["appdata"] = pipeline.MCPBVar{
		Type: "string", Title: "APPDATA", Required: true, Sensitive: true,
	}
	rewritten, err := json.MarshalIndent(edited, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, pipeline.MCPBManifestFilename), append(rewritten, '\n'), 0o644))

	packageOnce := func(t *testing.T) pipeline.MCPBManifest {
		t.Helper()
		target := filepath.Join(t.TempDir(), "staging")
		cmd := newPublishCmd()
		cmd.SetArgs([]string{
			"package", "--dir", cliDir, "--category", "other", "--target", target,
			"--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json",
		})
		output, err := runWithCapturedStdout(t, cmd.Execute)
		require.NoError(t, err)
		var result PackageResult
		require.NoError(t, json.Unmarshal([]byte(output), &result))
		staged, err := os.ReadFile(filepath.Join(result.StagedDir, pipeline.MCPBManifestFilename))
		require.NoError(t, err)
		var got pipeline.MCPBManifest
		require.NoError(t, json.Unmarshal(staged, &got))
		return got
	}

	first := packageOnce(t)
	assertPublishedMCPBOperatorEdit(t, first)
	second := packageOnce(t)
	assertPublishedMCPBOperatorEdit(t, second)
	assert.Equal(t, first.UserConfig["test_api_key"], second.UserConfig["test_api_key"])
}

func assertPublishedMCPBOperatorEdit(t *testing.T, got pipeline.MCPBManifest) {
	t.Helper()
	apiKey, ok := got.UserConfig["test_api_key"]
	require.True(t, ok)
	assert.False(t, apiKey.Required, "publish package must keep the operator required=false correction")
	assert.True(t, apiKey.Sensitive)
	assert.Equal(t, "Operator kept the token optional for ADC.", apiKey.Description)
	_, hasAppData := got.Server.MCPConfig.Env["APPDATA"]
	assert.False(t, hasAppData)
	_, hasAppConfig := got.UserConfig["appdata"]
	assert.False(t, hasAppConfig)
	quota, ok := got.UserConfig["test_quota_project"]
	require.True(t, ok)
	assert.False(t, quota.Required)
	assert.False(t, quota.Sensitive)
	adc, ok := got.UserConfig["google_application_credentials"]
	require.True(t, ok)
	assert.False(t, adc.Required)
	assert.False(t, adc.Sensitive)
}

func TestPublishPackageWritesMCPBManifestForMCPSurface(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)
	require.NoError(t, os.MkdirAll(filepath.Join(cliDir, "cmd", "test-pp-mcp"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "cmd", "test-pp-mcp", "main.go"), []byte("package main\nfunc main() {}\n"), 0o644))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	data, err := os.ReadFile(filepath.Join(result.StagedDir, pipeline.MCPBManifestFilename))
	require.NoError(t, err)
	assert.Contains(t, string(data), `"name": "test-pp-mcp"`)
}

func TestPublishPackageFailsWhenMCPBManifestCannotBeWritten(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)
	require.NoError(t, os.MkdirAll(filepath.Join(cliDir, "cmd", "test-pp-mcp"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(cliDir, pipeline.MCPBManifestFilename), 0o755))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	_, err := runWithCapturedStdout(t, cmd.Execute)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "writing MCPB manifest")
	_, statErr := os.Stat(target)
	assert.ErrorIs(t, statErr, os.ErrNotExist)
	info, err := os.Stat(filepath.Join(cliDir, pipeline.MCPBManifestFilename))
	require.NoError(t, err)
	assert.True(t, info.IsDir(), "package must not rewrite the source tree when MCPB emission fails")
}

func TestPublishPackageRejectsMissingBaseDir(t *testing.T) {
	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", t.TempDir(), "--category", "other", "--target", target, "--base-dir", filepath.Join(t.TempDir(), "missing")})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--base-dir")
	_, statErr := os.Stat(target)
	assert.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestPublishPackageStripsRootShipcheckReports(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	for _, name := range stagedShipcheckReportNames() {
		require.NoError(t, os.WriteFile(filepath.Join(cliDir, name), []byte(`{"passed":true}`+"\n"), 0o644))
	}
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "config.json"), []byte(`{"name":"test"}`+"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "internal", "cli", "extra.go"), []byte("package cli\n"), 0o644))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))

	for _, name := range stagedShipcheckReportNames() {
		assert.FileExists(t, filepath.Join(cliDir, name), "package must not delete source-tree shipcheck report %s", name)
		assert.NoFileExists(t, filepath.Join(result.StagedDir, name), "staged dir must not include root-level shipcheck report %s", name)
	}
	assert.FileExists(t, filepath.Join(result.StagedDir, "config.json"), "legitimate root JSON source should remain staged")
	assert.FileExists(t, filepath.Join(result.StagedDir, "internal", "cli", "extra.go"), "legitimate Go source should remain staged")
}

func TestStagedBinaryNamesDeduplicates(t *testing.T) {
	t.Parallel()

	got := stagedBinaryNames("foo-pp-cli", "foo")
	want := []string{"foo", "foo-pp-cli", "foo-pp-cli-dogfood", "foo-pp-mcp"}
	assert.Equal(t, want, got)

	// Empty slug returns only the cliName (no -pp-cli/-pp-mcp suffix expansion).
	got = stagedBinaryNames("custom-binary", "")
	want = []string{"custom-binary", "custom-binary-dogfood"}
	assert.Equal(t, want, got)

	// Empty both is empty.
	assert.Empty(t, stagedBinaryNames("", ""))
}

func TestPublishPackageFailsWhenManuscriptsCopyFails(t *testing.T) {
	skipIfRootCannotSimulateUnreadable(t)
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	runID := "20260328-132022"
	setPublishableTestRunID(t, cliDir, runID)
	manuscriptFile := filepath.Join(home, "manuscripts", "test", runID, "research", "brief.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(manuscriptFile), 0o755))
	require.NoError(t, os.WriteFile(manuscriptFile, []byte("brief"), 0o600))
	require.NoError(t, os.Chmod(manuscriptFile, 0))
	defer func() {
		_ = os.Chmod(manuscriptFile, 0o600)
	}()

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "copying manuscripts")

	_, statErr := os.Stat(target)
	assert.ErrorIs(t, statErr, os.ErrNotExist, "failed packaging should clean up the staging target")
}

func TestPublishPackageIncludesManuscripts(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	require.NoError(t, os.MkdirAll(filepath.Join(cliDir, ".manuscripts", "stale-run", "discovery"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, ".manuscripts", "stale-run", "discovery", "stale-capture.har"), []byte("cookie: stale\n"), 0o644))

	// Create manuscripts at the archived location where publish package looks
	runID := "20260329-100000"
	setPublishableTestRunID(t, cliDir, runID)
	researchDir := filepath.Join(home, "manuscripts", "test", runID, "research")
	proofsDir := filepath.Join(home, "manuscripts", "test", runID, "proofs")
	discoveryDir := filepath.Join(home, "manuscripts", "test", runID, "discovery")
	require.NoError(t, os.MkdirAll(researchDir, 0o755))
	require.NoError(t, os.MkdirAll(proofsDir, 0o755))
	require.NoError(t, os.MkdirAll(discoveryDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(researchDir, "brief.md"), []byte("# Research Brief"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(proofsDir, "shipcheck.md"), []byte("# Shipcheck"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(researchDir, "test-browser-sniff-spec-samples"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(researchDir, "test-browser-sniff-spec-samples", "sample.json"), []byte(`{"email":"customer@gmail.com"}`+"\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(discoveryDir, "bundles"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(discoveryDir, "probe-001.json"), []byte(`{"email":"customer@gmail.com"}`+"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(discoveryDir, "bundles", "app.js"), []byte("window.email='customer@gmail.com'"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(discoveryDir, "browser-sniff-capture.har"), []byte("cookie: session=secret\nemail: user@example.com\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(discoveryDir, "traffic-analysis.json"), []byte(`{"auth_stripped":true}`+"\n"), 0o644))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	assert.True(t, result.ManuscriptsIncluded, "manuscripts should be included")
	assert.Equal(t, runID, result.RunID, "run ID should match the most recent run")

	// Verify manuscripts are in the staged package
	stagedResearch := filepath.Join(result.StagedDir, ".manuscripts", runID, "research", "brief.md")
	stagedProofs := filepath.Join(result.StagedDir, ".manuscripts", runID, "proofs", "shipcheck.md")
	stagedHAR := filepath.Join(result.StagedDir, ".manuscripts", runID, "discovery", "browser-sniff-capture.har")
	stagedProbe := filepath.Join(result.StagedDir, ".manuscripts", runID, "discovery", "probe-001.json")
	stagedBundles := filepath.Join(result.StagedDir, ".manuscripts", runID, "discovery", "bundles")
	stagedSamples := filepath.Join(result.StagedDir, ".manuscripts", runID, "research", "test-browser-sniff-spec-samples")
	stagedTrafficAnalysis := filepath.Join(result.StagedDir, ".manuscripts", runID, "discovery", "traffic-analysis.json")

	_, err = os.Stat(stagedResearch)
	assert.NoError(t, err, "research brief should be in staged package")

	_, err = os.Stat(stagedProofs)
	assert.NoError(t, err, "shipcheck proofs should be in staged package")
	assert.NoFileExists(t, stagedHAR, "raw HAR captures should not be bundled into publishable manuscripts")
	assert.NoFileExists(t, stagedProbe, "raw probe captures should not be bundled into publishable manuscripts")
	assert.NoDirExists(t, stagedBundles, "raw browser JS bundles should not be bundled into publishable manuscripts")
	assert.NoDirExists(t, stagedSamples, "raw browser-sniff sample responses should not be bundled into publishable manuscripts")

	_, err = os.Stat(stagedTrafficAnalysis)
	assert.NoError(t, err, "auth-stripped traffic analysis should remain in staged package")
	assert.NoFileExists(t, filepath.Join(result.StagedDir, ".manuscripts", "stale-run", "discovery", "stale-capture.har"))
}

func TestPublishPackageOmitsLiveDogfoodTranscripts(t *testing.T) {
	const leak = "/Users/operator/printing-press/library/example"
	transcript := []byte(`{"dir":"` + leak + `","output_sample":"account balance"}` + "\n")

	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	runID := "20260329-100000"
	setPublishableTestRunID(t, cliDir, runID)
	runDir := filepath.Join(home, "manuscripts", "test", runID)
	proofsDir := filepath.Join(runDir, "proofs")
	require.NoError(t, os.MkdirAll(filepath.Join(runDir, "research"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(runDir, "pipeline"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(runDir, "research", "brief.md"), []byte("# Research Brief\n"), 0o644))
	writeTestPhase5GateMarker(t, proofsDir, pipeline.Phase5AcceptanceFilename, pipeline.Phase5GateMarker{
		SchemaVersion: 1,
		APIName:       "test",
		RunID:         runID,
		Status:        "pass",
		Level:         "full",
		MatrixSize:    1,
		TestsPassed:   1,
		AuthContext:   pipeline.Phase5AuthContext{Type: "none"},
	})
	writeTestPhase5GateMarker(t, proofsDir, pipeline.Phase5SkipFilename, pipeline.Phase5GateMarker{
		SchemaVersion: 1,
		APIName:       "test",
		RunID:         runID,
		Status:        "skip",
		Level:         "none",
		SkipReason:    "auth_required_no_credential",
		AuthContext:   pipeline.Phase5AuthContext{Type: "none"},
	})
	shaped := []byte(`{"dir":"` + leak + `","binary":"` + leak + `/example-pp-cli","verdict":"PASS","tests":[{"command":"items list","output_sample":"account balance"}]}` + "\n")
	require.NoError(t, os.WriteFile(filepath.Join(proofsDir, "publish-live-gate.json"), transcript, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(proofsDir, "test-20260329-100000-publish-live-gate.json"), transcript, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(proofsDir, "20260829T160251Z-dogfood-results.json"), transcript, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(proofsDir, "dogfood-live.json"), shaped, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(runDir, "research", "run-notes.md"), []byte("cli "+leak+"\nstate /Users/operator/printing-press/.runstate/scope/out.json\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(runDir, "pipeline", "state.json"), []byte(`{"binary":"`+leak+`/bin"}`+"\n"), 0o644))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	assert.True(t, result.ManuscriptsIncluded)
	staged := filepath.Join(result.StagedDir, ".manuscripts", runID)
	assert.FileExists(t, filepath.Join(staged, "research", "brief.md"))
	assert.FileExists(t, filepath.Join(staged, "proofs", pipeline.Phase5AcceptanceFilename))
	assert.FileExists(t, filepath.Join(staged, "proofs", pipeline.Phase5SkipFilename))
	assert.NoFileExists(t, filepath.Join(staged, "proofs", "publish-live-gate.json"))
	assert.NoFileExists(t, filepath.Join(staged, "proofs", "test-20260329-100000-publish-live-gate.json"))
	assert.NoFileExists(t, filepath.Join(staged, "proofs", "20260829T160251Z-dogfood-results.json"))
	assert.NoFileExists(t, filepath.Join(staged, "proofs", "dogfood-live.json"))
	assert.NoDirExists(t, filepath.Join(staged, "pipeline"))
	gotNotes, err := os.ReadFile(filepath.Join(staged, "research", "run-notes.md"))
	require.NoError(t, err)
	assert.Contains(t, string(gotNotes), artifacts.CLIDirPlaceholder+"/printing-press/library/example")
	assert.Contains(t, string(gotNotes), artifacts.RunStatePlaceholder+"/scope/out.json")
	assert.NotContains(t, string(gotNotes), leak)

	var leaked []string
	walkErr := filepath.WalkDir(result.StagedDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if strings.Contains(string(data), leak) {
			leaked = append(leaked, path)
		}
		return nil
	})
	require.NoError(t, walkErr)
	assert.Empty(t, leaked)
}

func TestPublishPackageUsesManifestRunInsteadOfNewerArchive(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	manifestRunID := "20260711-203553-d9c009c7"
	writeTestManifest(t, cliDir, pipeline.CLIManifest{
		SchemaVersion:        pipeline.CurrentCLIManifestSchemaVersion,
		PrintingPressVersion: "test-version",
		APIName:              "test",
		CLIName:              "test-pp-cli",
		RunID:                manifestRunID,
		Printer:              "tmchow",
		PrinterName:          "Trevin Chow",
		AuthType:             "none",
	})

	manifestBrief := filepath.Join(home, "manuscripts", "test", manifestRunID, "research", "brief.md")
	staleProof := filepath.Join(home, "manuscripts", "test", "amend-2026-07-11T0357", "proofs", "stale.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(manifestBrief), 0o755))
	require.NoError(t, os.WriteFile(manifestBrief, []byte("manifest run"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Dir(staleProof), 0o755))
	require.NoError(t, os.WriteFile(staleProof, []byte("stale amend"), 0o644))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	assert.Equal(t, manifestRunID, result.RunID)
	assert.FileExists(t, filepath.Join(result.StagedDir, ".manuscripts", manifestRunID, "research", "brief.md"))
	assert.NoDirExists(t, filepath.Join(result.StagedDir, ".manuscripts", "amend-2026-07-11T0357"))
}

func TestPublishPackageWarnsWhenManifestRunFallsBack(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)

	require.NoError(t, os.RemoveAll(filepath.Join(home, "manuscripts", "test")))
	fallbackRunID := "amend-2026-07-11T0357"
	fallbackProofs := filepath.Join(home, "manuscripts", "test", fallbackRunID, "proofs")
	writeTestPhase5GateMarker(t, fallbackProofs, pipeline.Phase5AcceptanceFilename, pipeline.Phase5GateMarker{
		SchemaVersion: 1,
		APIName:       "test",
		RunID:         fallbackRunID,
		Status:        "pass",
		Level:         "full",
		MatrixSize:    1,
		TestsPassed:   1,
		AuthContext:   pipeline.Phase5AuthContext{Type: "none"},
	})

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	stderr, err := runWithCapturedStderr(t, cmd.Execute)
	require.NoError(t, err)
	assert.Contains(t, stderr, `manifest manuscripts run "20260301-000000" not found`)
	assert.Contains(t, stderr, `packaging fallback run "amend-2026-07-11T0357"`)
	stagedDir := filepath.Join(target, "library", "other", "test")
	assert.FileExists(t, filepath.Join(stagedDir, ".manuscripts", fallbackRunID, "proofs", pipeline.Phase5AcceptanceFilename))
	manifest, manifestErr := pipeline.ReadCLIManifest(stagedDir)
	require.NoError(t, manifestErr)
	assert.Equal(t, fallbackRunID, manifest.RunID)
	// The staged tree's go.mod was rewritten by --module-path, so the fallback
	// marker (captured against the source tree's bare-module fingerprint) no
	// longer matches byte-for-byte; the gate check runs against the source
	// tree before staging, and this assertion only needs the marker to be
	// carried into the staged tree.
	markerPath := filepath.Join(stagedDir, ".manuscripts", fallbackRunID, "proofs", pipeline.Phase5AcceptanceFilename)
	assert.FileExists(t, markerPath)
}

func TestPublishPackageRejectsUnsafeManifestRunID(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)
	setPublishableTestRunID(t, cliDir, "../outside")

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "manifest run_id must be a single path component")
	assert.NoDirExists(t, target)
}

func TestPublishPackageRejectsUnsafeManifestLookupNames(t *testing.T) {
	for _, field := range []string{"api_name", "cli_name"} {
		t.Run(field, func(t *testing.T) {
			home := setLibraryTestEnv(t)
			cliDir := filepath.Join(home, "library", "test-pp-cli")
			writePublishableTestCLI(t, cliDir)
			stubPublishPackageValidation(t)
			manifest, err := pipeline.ReadCLIManifest(cliDir)
			require.NoError(t, err)
			if field == "api_name" {
				manifest.APIName = "../outside"
			} else {
				manifest.CLIName = "../outside"
			}
			writeTestManifest(t, cliDir, manifest)

			target := filepath.Join(t.TempDir(), "staging")
			cmd := newPublishCmd()
			cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

			err = cmd.Execute()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "manifest cli_name and api_name must be single path components")
			assert.NoDirExists(t, target)
		})
	}
}

func TestRunPackageValidationUsesSelectedFuzzyManuscriptDir(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "steam-web-pp-cli")
	require.NoError(t, os.MkdirAll(cliDir, 0o755))
	runID := "amend-2026-07-11T0357"
	writeTestManifest(t, cliDir, pipeline.CLIManifest{
		APIName: "steam-web",
		CLIName: "steam-web-pp-cli",
		RunID:   "missing-run",
	})
	selectedDir := filepath.Join(home, "manuscripts", "steam")
	writeTestPhase5GateMarker(t, filepath.Join(selectedDir, runID, "proofs"), pipeline.Phase5AcceptanceFilename, pipeline.Phase5GateMarker{
		SchemaVersion: 1,
		APIName:       "steam-web",
		RunID:         runID,
		Status:        "pass",
		Level:         "full",
		MatrixSize:    1,
		TestsPassed:   1,
		AuthContext:   pipeline.Phase5AuthContext{Type: "none"},
	})
	previous := runValidationForPublishPackage
	runValidationForPublishPackage = func(string) ValidateResult {
		return ValidateResult{Checks: []CheckResult{{Name: "phase5", Passed: false, Error: "manifest run missing"}}}
	}
	t.Cleanup(func() { runValidationForPublishPackage = previous })

	result := runPackageValidation(cliDir, selectedDir, runID)

	assert.True(t, result.Passed)
	assert.True(t, publishCheckByName(t, result, "phase5").Passed)
}

func TestPublishPackageNormalizesTrimmedManifestRunID(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)
	setPublishableTestRunID(t, cliDir, " 20260301-000000 ")

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})
	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)
	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	manifest, err := pipeline.ReadCLIManifest(result.StagedDir)
	require.NoError(t, err)
	assert.Equal(t, "20260301-000000", manifest.RunID)
}

func TestPublishPackageRejectsFallbackWithMismatchedPhase5Proof(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)

	require.NoError(t, os.RemoveAll(filepath.Join(home, "manuscripts", "test")))
	fallbackRunID := "amend-2026-07-11T0357"
	fallbackProofs := filepath.Join(home, "manuscripts", "test", fallbackRunID, "proofs")
	writeTestPhase5GateMarker(t, fallbackProofs, pipeline.Phase5AcceptanceFilename, pipeline.Phase5GateMarker{
		SchemaVersion: 1,
		APIName:       "test",
		RunID:         "different-run",
		Status:        "pass",
		Level:         "full",
		MatrixSize:    1,
		TestsPassed:   1,
		AuthContext:   pipeline.Phase5AuthContext{Type: "none"},
	})

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "validation failed, cannot package")
	assert.NoDirExists(t, target)
}

func TestPhase5ProofsDirPrefersCanonicalAPIArchive(t *testing.T) {
	home := setLibraryTestEnv(t)
	runID := "20260711-203553-d9c009c7"
	apiProofs := filepath.Join(home, "manuscripts", "test", runID, "proofs")
	legacyProofs := filepath.Join(home, "manuscripts", "test-pp-cli", runID, "proofs")
	require.NoError(t, os.MkdirAll(apiProofs, 0o755))
	require.NoError(t, os.MkdirAll(legacyProofs, 0o755))

	got := phase5ProofsDir(t.TempDir(), pipeline.CLIManifest{
		APIName: "test",
		CLIName: "test-pp-cli",
		RunID:   runID,
	})

	assert.Equal(t, apiProofs, got)
}

func TestPhase5ProofsDirPrefersCLIManuscripts(t *testing.T) {
	home := setLibraryTestEnv(t)
	runID := "20260711-203553-cli-first"
	cliDir := t.TempDir()
	cliProofs := filepath.Join(cliDir, ".manuscripts", runID, "proofs")
	apiProofs := filepath.Join(home, "manuscripts", "test", runID, "proofs")
	require.NoError(t, os.MkdirAll(cliProofs, 0o755))
	require.NoError(t, os.MkdirAll(apiProofs, 0o755))

	got := phase5ProofsDir(cliDir, pipeline.CLIManifest{
		APIName: "test",
		CLIName: "test-pp-cli",
		RunID:   runID,
	})

	assert.Equal(t, cliProofs, got)
}

func TestPublishPackageCanIncludeRawCaptures(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	runID := "20260329-100000"
	setPublishableTestRunID(t, cliDir, runID)
	researchDir := filepath.Join(home, "manuscripts", "test", runID, "research")
	discoveryDir := filepath.Join(home, "manuscripts", "test", runID, "discovery")
	require.NoError(t, os.MkdirAll(filepath.Join(researchDir, "test-browser-sniff-spec-samples"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(discoveryDir, "bundles"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(researchDir, "brief.md"), []byte("# Research Brief"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(researchDir, "test-browser-sniff-spec-samples", "sample.json"), []byte(`{"status":"sample"}`+"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(discoveryDir, "probe-001.json"), []byte(`{"status":"sample"}`+"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(discoveryDir, "browser-sniff-capture.har"), []byte("sample har"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(discoveryDir, "bundles", "app.js"), []byte("console.log('sample')"), 0o644))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--include-raw-captures", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	assert.FileExists(t, filepath.Join(result.StagedDir, ".manuscripts", runID, "discovery", "probe-001.json"))
	assert.FileExists(t, filepath.Join(result.StagedDir, ".manuscripts", runID, "discovery", "browser-sniff-capture.har"))
	assert.FileExists(t, filepath.Join(result.StagedDir, ".manuscripts", runID, "discovery", "bundles", "app.js"))
	assert.FileExists(t, filepath.Join(result.StagedDir, ".manuscripts", runID, "research", "test-browser-sniff-spec-samples", "sample.json"))
}

func TestPublishPackageDiscoveryAllowlist(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	runID := "20260329-100000"
	setPublishableTestRunID(t, cliDir, runID)
	runDir := filepath.Join(home, "manuscripts", "test", runID)
	allowed := []string{
		"discovery/browser-sniff-report.md",
		"discovery/traffic-analysis.json",
		"discovery/crowd-sniff-provenance.json",
		"discovery/browser-sniff-unique-paths.txt",
	}
	raw := []string{
		"discovery/resp-entitydetail.json",
		"discovery/requests-search.json",
		"discovery/direct-response-search.json",
		"discovery/direct-probe-search.json",
		"discovery/browser-sniff-capture.json",
		"discovery/browser-sniff-capture.har",
		"discovery/probe-001.json",
		"discovery/page.html",
		"discovery/app.js",
		"discovery/bundles/app.js",
		"discovery/raw/home.html",
		"discovery/contract/out-01/sample.body",
		"discovery/oracle-check/r1_body",
		"discovery/terms/General-Terms-of-Use.txt",
		"discovery/pdf/share-pct.pdf",
		"discovery/sniff-urls.txt",
	}
	untouched := []string{
		"research/brief.md",
		"research/captured.json",
		"research/page.html",
		"proofs/shipcheck.md",
		"proofs/notes.txt",
	}
	for _, rel := range append(append([]string{}, allowed...), append(raw, untouched...)...) {
		path := filepath.Join(runDir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(rel+"\n"), 0o644))
	}

	packageAt := func(t *testing.T, target string, includeRaw bool) string {
		t.Helper()
		args := []string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"}
		if includeRaw {
			args = append(args, "--include-raw-captures")
		}
		cmd := newPublishCmd()
		cmd.SetArgs(args)
		output, err := runWithCapturedStdout(t, cmd.Execute)
		require.NoError(t, err)
		var result PackageResult
		require.NoError(t, json.Unmarshal([]byte(output), &result))
		assert.True(t, result.ManuscriptsIncluded)
		return filepath.Join(result.StagedDir, ".manuscripts", runID)
	}

	staged := packageAt(t, filepath.Join(t.TempDir(), "staging"), false)
	var want []string
	want = append(want, allowed...)
	want = append(want, untouched...)
	sort.Strings(want)
	assert.Equal(t, want, relFilesUnder(t, staged))
	for _, rel := range untouched {
		body, err := os.ReadFile(filepath.Join(staged, filepath.FromSlash(rel)))
		require.NoError(t, err)
		assert.Equal(t, rel+"\n", string(body))
	}

	included := packageAt(t, filepath.Join(t.TempDir(), "staging-raw"), true)
	for _, rel := range append(append([]string{}, allowed...), append(raw, untouched...)...) {
		assert.FileExists(t, filepath.Join(included, filepath.FromSlash(rel)), rel)
	}
	body, err := os.ReadFile(filepath.Join(included, "research", "page.html"))
	require.NoError(t, err)
	assert.Equal(t, "research/page.html\n", string(body))
	body, err = os.ReadFile(filepath.Join(included, "proofs", "notes.txt"))
	require.NoError(t, err)
	assert.Equal(t, "proofs/notes.txt\n", string(body))
}

func relFilesUnder(t *testing.T, root string) []string {
	t.Helper()
	var got []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || path == root || d.IsDir() {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		got = append(got, filepath.ToSlash(rel))
		return nil
	})
	require.NoError(t, err)
	sort.Strings(got)
	return got
}

func TestPublishPackageFiltersEmbeddedManuscriptsFallback(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	runID := "20260301-000000"
	require.NoError(t, os.RemoveAll(filepath.Join(home, "manuscripts", "test")))
	embeddedDiscovery := filepath.Join(cliDir, ".manuscripts", runID, "discovery")
	embeddedProofs := filepath.Join(cliDir, ".manuscripts", runID, "proofs")
	embeddedResearch := filepath.Join(cliDir, ".manuscripts", runID, "research")
	require.NoError(t, os.MkdirAll(embeddedDiscovery, 0o755))
	require.NoError(t, os.MkdirAll(embeddedProofs, 0o755))
	require.NoError(t, os.MkdirAll(embeddedResearch, 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(embeddedDiscovery, "bundles"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(embeddedResearch, "test-browser-sniff-spec-samples"), 0o755))
	writeTestPhase5GateMarker(t, embeddedProofs, pipeline.Phase5AcceptanceFilename, pipeline.Phase5GateMarker{
		SchemaVersion: 1,
		APIName:       "test",
		RunID:         runID,
		Status:        "pass",
		Level:         "full",
		MatrixSize:    1,
		TestsPassed:   1,
		TestsFailed:   0,
		AuthContext:   pipeline.Phase5AuthContext{Type: "none"},
	})
	require.NoError(t, os.WriteFile(filepath.Join(embeddedDiscovery, "browser-sniff-capture.har"), []byte("cookie: session=secret\nemail: user@example.com\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(embeddedDiscovery, "probe-001.json"), []byte(`{"email":"customer@gmail.com"}`+"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(embeddedDiscovery, "bundles", "app.js"), []byte("window.email='customer@gmail.com'"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(embeddedDiscovery, "traffic-analysis.json"), []byte(`{"auth_stripped":true}`+"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(embeddedResearch, "test-browser-sniff-spec-samples", "sample.json"), []byte(`{"email":"customer@gmail.com"}`+"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(embeddedResearch, "brief.md"), []byte("# Research Brief"), 0o644))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	assert.True(t, result.ManuscriptsIncluded, "embedded manuscripts should be included when archive root is absent")
	assert.Equal(t, runID, result.RunID)
	assert.NoFileExists(t, filepath.Join(result.StagedDir, ".manuscripts", runID, "discovery", "browser-sniff-capture.har"))
	assert.NoFileExists(t, filepath.Join(result.StagedDir, ".manuscripts", runID, "discovery", "probe-001.json"))
	assert.NoDirExists(t, filepath.Join(result.StagedDir, ".manuscripts", runID, "discovery", "bundles"))
	assert.NoDirExists(t, filepath.Join(result.StagedDir, ".manuscripts", runID, "research", "test-browser-sniff-spec-samples"))
	assert.FileExists(t, filepath.Join(result.StagedDir, ".manuscripts", runID, "discovery", "traffic-analysis.json"))
	assert.FileExists(t, filepath.Join(result.StagedDir, ".manuscripts", runID, "research", "brief.md"))
}

func TestPublishPackageOmitsPrivateManuscripts(t *testing.T) {
	for _, source := range []string{"archived", "embedded"} {
		t.Run(source, func(t *testing.T) {
			home := setLibraryTestEnv(t)
			cliDir := filepath.Join(home, "library", "test-pp-cli")
			writePublishableTestCLI(t, cliDir)
			stubPublishPackageValidation(t)

			runID := "20260329-100000"
			setPublishableTestRunID(t, cliDir, runID)
			var runDir string
			if source == "embedded" {
				require.NoError(t, os.RemoveAll(filepath.Join(home, "manuscripts", "test")))
				runDir = filepath.Join(cliDir, ".manuscripts", runID)
			} else {
				runDir = filepath.Join(home, "manuscripts", "test", runID)
			}
			writePrivateManuscriptFixture(t, runDir)

			packageAt := func(t *testing.T, target string, includeRaw bool) (PackageResult, string) {
				t.Helper()
				args := []string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"}
				if includeRaw {
					args = append(args, "--include-raw-captures")
				}
				cmd := newPublishCmd()
				cmd.SetArgs(args)
				stdout, stderr, err := runWithCapturedStdoutAndStderr(t, cmd.Execute)
				require.NoError(t, err)
				var result PackageResult
				require.NoError(t, json.Unmarshal([]byte(stdout), &result))
				assert.True(t, result.ManuscriptsIncluded)
				assert.Equal(t, runID, result.RunID)
				return result, stderr
			}

			result, stderr := packageAt(t, filepath.Join(t.TempDir(), "staging"), false)
			staged := filepath.Join(result.StagedDir, ".manuscripts", runID)
			assertPrivateManuscriptsFiltered(t, staged, result.ExcludedManuscripts, false)
			assert.Contains(t, stderr, "warning: excluded")
			assert.Contains(t, stderr, "review")
			assert.Contains(t, stderr, "proofs/novel-samples")
			assert.Contains(t, stderr, "proofs/listings.db")

			rawResult, _ := packageAt(t, filepath.Join(t.TempDir(), "staging-raw"), true)
			rawStaged := filepath.Join(rawResult.StagedDir, ".manuscripts", runID)
			assertPrivateManuscriptsFiltered(t, rawStaged, rawResult.ExcludedManuscripts, true)
			assert.NotContains(t, rawResult.ExcludedManuscripts, "discovery/probe-001.json")
		})
	}
}

func TestPublishPackageRejectsSQLiteThatReachesTheScan(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)
	require.NoError(t, os.MkdirAll(filepath.Join(cliDir, "internal"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "internal", "blob.bin"), []byte{0, 1, 2, 3}, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "internal", "notes.db.md"), []byte("authored database notes\n"), 0o644))
	require.NoError(t, os.WriteFile(
		filepath.Join(cliDir, "internal", "Store.DB"),
		append([]byte("SQLite format 3\x00"), []byte("private-listing-row")...),
		0o644,
	))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unscanned SQLite database in staged package")
	assert.Contains(t, err.Error(), "internal/Store.DB")
	assert.NotContains(t, err.Error(), "blob.bin")
	assert.NotContains(t, err.Error(), "notes.db.md")
	assert.NoDirExists(t, target)
}

func writePrivateManuscriptFixture(t *testing.T, runDir string) {
	t.Helper()
	const marker = "private-listing-row"
	write := func(rel, body string) {
		t.Helper()
		path := filepath.Join(runDir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
	}
	write("research/brief.md", "# brief\n")
	write("research/field-samples/notes.md", "authored field notes\n")
	write("proofs/shipcheck.md", "# shipcheck\n")
	write("proofs/sample-notes.md", "authored sample notes\n")
	write("proofs/"+pipeline.Phase5AcceptanceFilename, "{\"status\":\"pass\"}\n")
	write("discovery/traffic-analysis.json", "{\"auth_stripped\":true}\n")
	write("discovery/probe-001.json", "{\"raw\":true}\n")
	write("review.md", "top-level review note\n")
	write("notes.db.md", "authored database notes\n")
	write("review/session.md", marker+"\n")
	write("proofs/novel-samples/out.txt", marker+"\n")
	write("proofs/novel-sample/listing.txt", marker+"\n")
	db := filepath.Join(runDir, "proofs", "listings.db")
	require.NoError(t, os.MkdirAll(filepath.Dir(db), 0o755))
	require.NoError(t, os.WriteFile(db, append([]byte("SQLite format 3\x00"), []byte(marker)...), 0o644))
	write("proofs/listings.db-wal", marker+"\n")
	write("proofs/listings.db-shm", marker+"\n")
	write("research/cache.sqlite", marker+"\n")
	write("schema.db", marker+"\n")
}

func assertPrivateManuscriptsFiltered(t *testing.T, staged string, excluded []string, rawIncluded bool) {
	t.Helper()
	for _, rel := range []string{
		"research/brief.md",
		"research/field-samples/notes.md",
		"proofs/shipcheck.md",
		"proofs/sample-notes.md",
		"proofs/" + pipeline.Phase5AcceptanceFilename,
		"discovery/traffic-analysis.json",
		"review.md",
		"notes.db.md",
	} {
		assert.FileExists(t, filepath.Join(staged, filepath.FromSlash(rel)), rel)
	}
	for _, rel := range []string{
		"review/session.md",
		"proofs/novel-samples/out.txt",
		"proofs/novel-sample/listing.txt",
		"proofs/listings.db",
		"proofs/listings.db-wal",
		"proofs/listings.db-shm",
		"research/cache.sqlite",
		"schema.db",
	} {
		assert.NoFileExists(t, filepath.Join(staged, filepath.FromSlash(rel)), rel)
	}
	assert.NoDirExists(t, filepath.Join(staged, "review"))
	assert.NoDirExists(t, filepath.Join(staged, "proofs", "novel-samples"))
	assert.NoDirExists(t, filepath.Join(staged, "proofs", "novel-sample"))
	if rawIncluded {
		assert.FileExists(t, filepath.Join(staged, "discovery", "probe-001.json"))
	} else {
		assert.NoFileExists(t, filepath.Join(staged, "discovery", "probe-001.json"))
		assert.Contains(t, excluded, "discovery/probe-001.json")
	}
	for _, rel := range []string{
		"review",
		"proofs/novel-samples",
		"proofs/novel-sample",
		"proofs/listings.db",
		"proofs/listings.db-wal",
		"research/cache.sqlite",
		"schema.db",
	} {
		assert.Contains(t, excluded, rel)
	}
	assert.NotContains(t, excluded, "review.md")
	assert.NotContains(t, excluded, "notes.db.md")
	assert.NotContains(t, excluded, "proofs/sample-notes.md")
	assert.NotContains(t, excluded, "research/brief.md")
	err := filepath.WalkDir(staged, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		body, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if strings.Contains(string(body), "private-listing-row") {
			t.Errorf("staged manuscript %s still contains private-listing-row", path)
		}
		return nil
	})
	require.NoError(t, err)
}

func TestPublishPackageRejectsVendorPrefixSecretsInStagedCLI(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "spec.json"), []byte("{\n  \"token\": \""+testSecret("sk", "-or-v1-", "abcdefghijklmnopqrstuvwxyz1234567890")+"\"\n}\n"), 0o644))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "vendor-prefix tokens detected")
	assert.Contains(t, err.Error(), "spec.json:2 openrouter-api-key")

	_, statErr := os.Stat(target)
	assert.ErrorIs(t, statErr, os.ErrNotExist, "failed packaging should clean up the staging target")
}

func TestPublishPackageRecordsAnnotatedPublicVendorPrefixSecrets(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)
	publicKey := testSecret("AI", "za", "ABCDEFGHIJKLMNOPQRSTUVWXYZ1234")
	require.NoError(t, os.MkdirAll(filepath.Join(cliDir, "internal", "huckleberry"), 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(cliDir, "internal", "huckleberry", "firestore.go"),
		[]byte(`package huckleberry

const firebaseWebAPIKey = "`+publicKey+`" // pp:public-secret Firebase web API key is documented public; access is gated by Firestore rules.
`),
		0o644,
	))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	manifest, err := pipeline.ReadCLIManifest(result.StagedDir)
	require.NoError(t, err)
	require.Len(t, manifest.ReviewedSecretSuppressions, 1)
	assert.Equal(t, "internal/huckleberry/firestore.go", manifest.ReviewedSecretSuppressions[0].Path)
	assert.Equal(t, 3, manifest.ReviewedSecretSuppressions[0].Line)
	assert.Equal(t, "google-api-key", manifest.ReviewedSecretSuppressions[0].Kind)
	assert.Contains(t, manifest.ReviewedSecretSuppressions[0].Reason, "documented public")
}

func TestPublishPackageRejectsSpecDeclaredCookieValuesInStagedCLI(t *testing.T) {
	for _, authType := range []string{"cookie", "composed"} {
		t.Run(authType, func(t *testing.T) {
			home := setLibraryTestEnv(t)
			cliDir := filepath.Join(home, "library", "test-pp-cli")
			writePublishableTestCLI(t, cliDir)
			stubPublishPackageValidation(t)
			require.NoError(t, os.WriteFile(filepath.Join(cliDir, "tools-manifest.json"), []byte(`{"auth":{"type":"`+authType+`","cookies":["session-id"]}}`+"\n"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(cliDir, "README.md"), []byte("Cookie: session-id=actuallyrealcookievaluexyz\n"), 0o644))

			target := filepath.Join(t.TempDir(), "staging")
			cmd := newPublishCmd()
			cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

			err := cmd.Execute()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "vendor-prefix tokens detected")
			assert.Contains(t, err.Error(), "README.md:1 cookie-value:session-id")
			assert.NotContains(t, err.Error(), "actuallyrealcookievaluexyz")

			_, statErr := os.Stat(target)
			assert.ErrorIs(t, statErr, os.ErrNotExist, "failed packaging should clean up the staging target")
		})
	}
}

func TestPublishPackageRejectsPIIInStagedCLI(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)
	// Plant real-shaped PII in a high-risk file
	require.NoError(t, os.WriteFile(
		filepath.Join(cliDir, "data.json"),
		[]byte(`{"customer_email": "alice@gmail.com"}`+"\n"),
		0o644,
	))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "customer PII detected")
	assert.Contains(t, err.Error(), "email")

	_, statErr := os.Stat(target)
	assert.ErrorIs(t, statErr, os.ErrNotExist, "failed packaging should clean up the staging target")
}

func TestPublishPackageAllowsReservedSyntheticPII(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)
	require.NoError(t, os.WriteFile(
		filepath.Join(cliDir, "data.json"),
		[]byte(`{"customer_email": "alice@example.com", "docs_email": "team@app.test", "phone": "(415) 555-0123"}`+"\n"),
		0o644,
	))

	runID := "20260329-100000"
	setPublishableTestRunID(t, cliDir, runID)
	researchFile := filepath.Join(home, "manuscripts", "test", runID, "research", "captured.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(researchFile), 0o755))
	require.NoError(t, os.WriteFile(
		researchFile,
		[]byte(`{"recipient_email": "new@example.com", "phone": "5555550100"}`+"\n"),
		0o644,
	))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	assert.DirExists(t, result.StagedDir)
}

func TestPublishPackageRejectsPIIInManuscripts(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)
	runID := "20260329-100000"
	setPublishableTestRunID(t, cliDir, runID)
	researchFile := filepath.Join(home, "manuscripts", "test", runID, "research", "captured.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(researchFile), 0o755))
	require.NoError(t, os.WriteFile(researchFile, []byte(`{"recipient_email": "leak@gmail.com"}`+"\n"), 0o644))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "customer PII detected")
	assert.Contains(t, err.Error(), "captured.json")

	_, statErr := os.Stat(target)
	assert.ErrorIs(t, statErr, os.ErrNotExist, "failed packaging should clean up the staging target")
}

func TestPublishPackageCombinesSecretAndPIIReports(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)
	// Plant both a secret AND PII
	require.NoError(t, os.WriteFile(
		filepath.Join(cliDir, "spec.json"),
		[]byte("{\n  \"token\": \""+testSecret("sk", "-or-v1-", "abcdefghijklmnopqrstuvwxyz1234567890")+"\"\n}\n"),
		0o644,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(cliDir, "data.json"),
		[]byte(`{"customer_email": "alice@gmail.com"}`+"\n"),
		0o644,
	))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "vendor-prefix tokens detected")
	assert.Contains(t, err.Error(), "customer PII detected")

	_, statErr := os.Stat(target)
	assert.ErrorIs(t, statErr, os.ErrNotExist, "failed packaging should clean up the staging target even on combined-error path")
}

func TestPublishPackageRejectsVendorPrefixSecretsInManuscripts(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)
	runID := "20260329-100000"
	setPublishableTestRunID(t, cliDir, runID)
	researchFile := filepath.Join(home, "manuscripts", "test", runID, "research", "openapi.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(researchFile), 0o755))
	require.NoError(t, os.WriteFile(researchFile, []byte("Authorization: Bearer "+testSecret("sk", "_live_", "1234567890abcdefghijklmnop")+"\n"), 0o644))

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "vendor-prefix tokens detected")
	assert.Contains(t, err.Error(), ".manuscripts/20260329-100000/research/openapi.json:1 stripe-secret-key")

	_, statErr := os.Stat(target)
	assert.ErrorIs(t, statErr, os.ErrNotExist, "failed packaging should clean up the staging target")
}

func TestFindMostRecentRun(t *testing.T) {
	dir := t.TempDir()

	// Create run directories with timestamp-prefixed names and content
	for _, run := range []string{"20260327-100000", "20260328-132022", "20260326-090000"} {
		researchDir := filepath.Join(dir, run, "research")
		require.NoError(t, os.MkdirAll(researchDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(researchDir, "brief.md"), []byte("test"), 0o644))
	}

	runID, err := findMostRecentRun(dir)
	require.NoError(t, err)
	assert.Equal(t, "20260328-132022", runID, "should pick the most recent by lexicographic sort")
}

func TestFindMostRecentRunSkipsEmptyDirectories(t *testing.T) {
	dir := t.TempDir()

	// Most recent run is empty (interrupted archive)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "20260329-100000"), 0o755))

	// Older run has actual content
	researchDir := filepath.Join(dir, "20260328-132022", "research")
	require.NoError(t, os.MkdirAll(researchDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(researchDir, "brief.md"), []byte("test"), 0o644))

	runID, err := findMostRecentRun(dir)
	require.NoError(t, err)
	assert.Equal(t, "20260328-132022", runID, "should skip empty run and use older one with content")
}

func TestFindMostRecentRunAllEmpty(t *testing.T) {
	dir := t.TempDir()

	// All runs are empty (no actual manuscript content)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "20260328-132022"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "20260327-100000"), 0o755))

	runID, err := findMostRecentRun(dir)
	require.NoError(t, err)
	assert.Empty(t, runID, "should return empty when all runs are empty directories")
}

func TestFindMostRecentRunEmpty(t *testing.T) {
	dir := t.TempDir()

	runID, err := findMostRecentRun(dir)
	require.NoError(t, err)
	assert.Empty(t, runID)
}

func TestFindMostRecentRunNonexistentDir(t *testing.T) {
	_, err := findMostRecentRun("/nonexistent/path")
	assert.Error(t, err)
}

func TestPublishPackageDestWritesDirectly(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	// Create manuscripts
	runID := "20260329-100000"
	setPublishableTestRunID(t, cliDir, runID)
	researchDir := filepath.Join(home, "manuscripts", "test", runID, "research")
	require.NoError(t, os.MkdirAll(researchDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(researchDir, "brief.md"), []byte("# Brief"), 0o644))

	// Create a dest directory (simulating the publish repo)
	destDir := filepath.Join(t.TempDir(), "publish-repo")
	require.NoError(t, os.MkdirAll(destDir, 0o755))

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--dest", destDir, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	assert.True(t, result.ManuscriptsIncluded, "manuscripts should be included")
	assert.Equal(t, runID, result.RunID)

	// Verify CLI is at dest/library/<category>/<api-slug>/
	cliOut := filepath.Join(destDir, "library", "other", "test")
	assert.Equal(t, cliOut, result.StagedDir)

	_, err = os.Stat(filepath.Join(cliOut, "go.mod"))
	assert.NoError(t, err, "go.mod should exist in dest")

	// Verify .manuscripts is written directly (not in a staging dir)
	msPath := filepath.Join(cliOut, ".manuscripts", runID, "research", "brief.md")
	_, err = os.Stat(msPath)
	assert.NoError(t, err, ".manuscripts should be written into dest")
}

func TestPublishPackageDestRemovesOldCLI(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	// Create a dest with an existing CLI in a different category (slug-keyed)
	destDir := filepath.Join(t.TempDir(), "publish-repo")
	oldCLIDir := filepath.Join(destDir, "library", "productivity", "test")
	require.NoError(t, os.MkdirAll(oldCLIDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(oldCLIDir, "old-file.go"), []byte("old"), 0o644))

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--dest", destDir, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))

	// Old CLI directory should be gone (both original and .old stash)
	_, err = os.Stat(oldCLIDir)
	assert.ErrorIs(t, err, os.ErrNotExist, "old CLI in different category should be removed")
	_, err = os.Stat(oldCLIDir + ".old")
	assert.ErrorIs(t, err, os.ErrNotExist, "stash dir should be cleaned up after success")

	// New CLI should exist at new category (slug-keyed)
	newCLIDir := filepath.Join(destDir, "library", "other", "test")
	_, err = os.Stat(filepath.Join(newCLIDir, "go.mod"))
	assert.NoError(t, err, "new CLI should exist at new category")
}

func TestPublishPackageDestRestoresOldCLIOnFailure(t *testing.T) {
	skipIfRootCannotSimulateUnreadable(t)
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	// Create manuscripts with an unreadable file to trigger copy failure
	runID := "20260329-100000"
	setPublishableTestRunID(t, cliDir, runID)
	manuscriptFile := filepath.Join(home, "manuscripts", "test", runID, "research", "brief.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(manuscriptFile), 0o755))
	require.NoError(t, os.WriteFile(manuscriptFile, []byte("brief"), 0o600))
	require.NoError(t, os.Chmod(manuscriptFile, 0))
	defer func() { _ = os.Chmod(manuscriptFile, 0o600) }()

	// Create dest with existing CLI in a different category (slug-keyed)
	destDir := filepath.Join(t.TempDir(), "publish-repo")
	oldCLIDir := filepath.Join(destDir, "library", "productivity", "test")
	require.NoError(t, os.MkdirAll(oldCLIDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(oldCLIDir, "old-file.go"), []byte("old"), 0o644))

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--dest", destDir, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	err := cmd.Execute()
	require.Error(t, err, "should fail due to unreadable manuscript")

	// Old CLI should be restored to its original location
	_, err = os.Stat(filepath.Join(oldCLIDir, "old-file.go"))
	assert.NoError(t, err, "old CLI should be restored after failure")

	// No stash leftovers
	_, err = os.Stat(oldCLIDir + ".old")
	assert.ErrorIs(t, err, os.ErrNotExist, "stash dir should not remain after restore")

	// New CLI dir should be cleaned up (slug-keyed)
	newCLIDir := filepath.Join(destDir, "library", "other", "test")
	_, err = os.Stat(newCLIDir)
	assert.ErrorIs(t, err, os.ErrNotExist, "failed new CLI dir should be cleaned up")
}

func TestPublishPackageDestNonexistent(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--dest", "/nonexistent/path", "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not exist")
}

func TestPublishRenameMissingFlags(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"missing dir", []string{"rename", "--old-name", "a-pp-cli", "--new-name", "b-pp-cli", "--json"}, "--dir is required"},
		{"missing old-name", []string{"rename", "--dir", "/tmp/x", "--new-name", "b-pp-cli", "--json"}, "--old-name is required"},
		{"missing new-name", []string{"rename", "--dir", "/tmp/x", "--old-name", "a-pp-cli", "--json"}, "--new-name is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := newPublishCmd()
			cmd.SetArgs(tt.args)
			err := cmd.Execute()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestPublishRenameJSONSuccess(t *testing.T) {
	root := t.TempDir()
	oldName := "test-pp-cli"
	newName := "test-alt-pp-cli"
	cliDir := filepath.Join(root, oldName)
	require.NoError(t, os.MkdirAll(filepath.Join(cliDir, "cmd", oldName), 0o755))

	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "cmd", oldName, "main.go"), []byte(`package main
func main() {}
`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "README.md"), []byte("# "+oldName+"\n"), 0o644))

	writeTestManifest(t, cliDir, pipeline.CLIManifest{
		SchemaVersion: 1,
		APIName:       "test",
		CLIName:       oldName,
	})

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"rename", "--dir", cliDir, "--old-name", oldName, "--new-name", newName, "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result RenameResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	assert.True(t, result.Success)
	assert.Equal(t, oldName, result.OldName)
	assert.Equal(t, newName, result.NewName)
	assert.Equal(t, filepath.Join(root, naming.LibraryDirName(newName)), result.NewDir)
	assert.Greater(t, result.FilesModified, 0)
}

func TestPublishRenameAPINameTracksNewName(t *testing.T) {
	root := t.TempDir()
	oldName := "test-pp-cli"
	newName := "test-alt-pp-cli"
	cliDir := filepath.Join(root, oldName)
	require.NoError(t, os.MkdirAll(cliDir, 0o755))

	writeTestManifest(t, cliDir, pipeline.CLIManifest{
		SchemaVersion: 1,
		APIName:       "test",
		CLIName:       oldName,
	})

	cmd := newPublishCmd()
	// The legacy flag is accepted for old callers but no longer controls
	// metadata; the final public slug follows --new-name.
	cmd.SetArgs([]string{"rename", "--dir", cliDir, "--old-name", oldName, "--new-name", newName, "--api-name", "test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result RenameResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	assert.True(t, result.Success)

	// Verify manifest has the final public API slug after rename.
	newDir := filepath.Join(root, naming.LibraryDirName(newName))
	mData, err := os.ReadFile(filepath.Join(newDir, pipeline.CLIManifestFilename))
	require.NoError(t, err)
	var m pipeline.CLIManifest
	require.NoError(t, json.Unmarshal(mData, &m))
	assert.Equal(t, "test-alt", m.APIName, "api_name should track the final public slug")
	assert.Equal(t, newName, m.CLIName)
}

func TestPublishRenameJSONError(t *testing.T) {
	root := t.TempDir()
	cliDir := filepath.Join(root, "test-pp-cli")
	require.NoError(t, os.MkdirAll(cliDir, 0o755))

	cmd := newPublishCmd()
	// Invalid new name — will fail validation
	cmd.SetArgs([]string{"rename", "--dir", cliDir, "--old-name", "test-pp-cli", "--new-name", "bad-name", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.Error(t, err)

	var result RenameResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	assert.False(t, result.Success)
	assert.NotEmpty(t, result.Error)
}

func writePublishableTestCLI(t *testing.T, dir string) {
	t.Helper()

	stubPublishIdentityCommands(t,
		"",
		`#!/bin/sh
if [ "$1" = "api" ] && [ "$2" = "users/tmchow" ]; then
  if [ "$3" = "--jq" ]; then
    echo "tmchow"
  else
    echo '{"login":"tmchow","name":"Trevin Chow"}'
  fi
  exit 0
fi
exit 1
`,
	)

	require.NoError(t, os.MkdirAll(filepath.Join(dir, "cmd", "test-pp-cli"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte(`module test-pp-cli

go 1.24

require github.com/spf13/cobra v1.10.2

require (
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/spf13/pflag v1.0.9 // indirect
)
`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cmd", "test-pp-cli", "main.go"), []byte(`package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--help":
			fmt.Println("help")
			return
		case "--version":
			fmt.Println("v0.0.0")
			return
		}
	}
	fmt.Println("ok")
}
`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.sum"), []byte(`github.com/cpuguy83/go-md2man/v2 v2.0.6/go.mod h1:oOW0eioCTA6cOiMLiUPZOpcVxMig6NIQQ7OS05n1F4g=
github.com/inconshreveable/mousetrap v1.1.0 h1:wN+x4NVGpMsO7ErUn/mUI3vEoE6Jt13X2s0bqwp9tc8=
github.com/inconshreveable/mousetrap v1.1.0/go.mod h1:vpF70FUmC8bwa3OWnCshd2FqLfsEA9PFc4w1p2J65bw=
github.com/russross/blackfriday/v2 v2.1.0/go.mod h1:+Rmxgy9KzJVeS9/2gXHxylqXiyQDYRxCVz55jmeOWTM=
github.com/spf13/cobra v1.10.2 h1:DMTTonx5m65Ic0GOoRY2c16WCbHxOOw6xxezuLaBpcU=
github.com/spf13/cobra v1.10.2/go.mod h1:7C1pvHqHw5A4vrJfjNwvOdzYu0Gml16OCs2GRiTUUS4=
github.com/spf13/pflag v1.0.9 h1:9exaQaMOCwffKiiiYk6/BndUBv+iRViNW+4lEMi0PvY=
github.com/spf13/pflag v1.0.9/go.mod h1:McXfInJRrz4CZXVZOBLb0bTZqETkiAhM9Iw0y3An2Bg=
go.yaml.in/yaml/v3 v3.0.4/go.mod h1:DhzuOOF2ATzADvBadXxruRBLzYTpT36CKvDb3+aBEFg=
gopkg.in/check.v1 v0.0.0-20161208181325-20d25e280405/go.mod h1:Co6ibVJAznAaIkqp8huTwlJQCZ016jof/cbN4VW5Yz0=
`), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "internal", "cli"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "internal", "cli", "root.go"), []byte(`package cli

import "github.com/spf13/cobra"

func newRootCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "test-pp-cli"}
	var agent bool
	cmd.PersistentFlags().BoolVar(&agent, "agent", false, "Agent mode")
	cmd.AddCommand(newInsightCmd())
	return cmd
}

func newInsightCmd() *cobra.Command {
	return &cobra.Command{Use: "insight", Short: "Show test insight"}
}
`), 0o644))
	skillInstall := generator.CanonicalSkillInstallSection("test", "")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# Test CLI\n\n"+skillInstall+"\n## Command Reference\n\n- `test-pp-cli insight` — Show test insight\n\n## Usage\n\n```bash\ntest-pp-cli insight --agent\n```\n"), 0o644))

	writeTestManifest(t, dir, pipeline.CLIManifest{
		SchemaVersion:        pipeline.CurrentCLIManifestSchemaVersion,
		PrintingPressVersion: "test-version",
		APIName:              "test",
		CLIName:              "test-pp-cli",
		RunID:                "20260301-000000",
		Printer:              "tmchow",
		PrinterName:          "Trevin Chow",
		AuthType:             "none",
		NovelFeatures: []pipeline.NovelFeatureManifest{
			{Name: "Insight", Command: "insight", Description: "Show test insight."},
		},
	})
	writePublishablePhase5Pass(t)
}

func setPublishableTestRunID(t *testing.T, cliDir, runID string) {
	t.Helper()
	manifest, err := pipeline.ReadCLIManifest(cliDir)
	require.NoError(t, err)
	manifest.RunID = runID
	writeTestManifest(t, cliDir, manifest)
}

func TestPublishValidateRejectsPhase5ProofAfterSourceDrift(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)

	manifest, err := pipeline.ReadCLIManifest(cliDir)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "README.md"), []byte("documentation-only edit\n"), 0o644))

	check := checkPhase5Gate(cliDir, manifest)
	require.True(t, check.Passed, check.Error)

	rootPath := filepath.Join(cliDir, "internal", "cli", "root.go")
	require.NoError(t, os.WriteFile(rootPath, []byte("package cli\n\nvar drifted = true\n"), 0o644))
	check = checkPhase5Gate(cliDir, manifest)
	assert.False(t, check.Passed)
	assert.Contains(t, check.Error, "source fingerprint")
	assert.Contains(t, check.Error, "internal/cli/root.go")
}

func writePublishablePhase5Pass(t *testing.T) {
	t.Helper()
	home := os.Getenv("PRINTING_PRESS_HOME")
	require.NotEmpty(t, home)
	proofsDir := filepath.Join(home, "manuscripts", "test", "20260301-000000", "proofs")
	writeTestPhase5GateMarker(t, proofsDir, pipeline.Phase5AcceptanceFilename, pipeline.Phase5GateMarker{
		SchemaVersion: 1,
		APIName:       "test",
		RunID:         "20260301-000000",
		Status:        "pass",
		Level:         "full",
		MatrixSize:    1,
		TestsPassed:   1,
		TestsFailed:   0,
		AuthContext:   pipeline.Phase5AuthContext{Type: "none"},
	})
}

func testSecret(parts ...string) string {
	return strings.Join(parts, "")
}

func TestPublishPackageAllowMirrorDeletionsRequiresDest(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--allow-mirror-deletions", "--json"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--allow-mirror-deletions requires --dest")
}

func TestListMirrorOnlyFiles(t *testing.T) {
	srcDir := t.TempDir()
	mirrorDir := t.TempDir()

	// Files in both.
	for _, p := range []string{"go.mod", "README.md", filepath.Join("internal", "cli", "root.go")} {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(srcDir, p)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(srcDir, p), []byte("src"), 0o644))
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(mirrorDir, p)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(mirrorDir, p), []byte("mirror"), 0o644))
	}

	// Files only in mirror (the deletion risk).
	for _, p := range []string{
		filepath.Join("internal", "source", "resy", "client.go"),
		filepath.Join("internal", "source", "resy", "types.go"),
	} {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(mirrorDir, p)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(mirrorDir, p), []byte("mirror-only"), 0o644))
	}

	// Files only in mirror but under excluded prefixes (should be ignored).
	require.NoError(t, os.MkdirAll(filepath.Join(mirrorDir, ".manuscripts", "20260101-000000", "research"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(mirrorDir, ".manuscripts", "20260101-000000", "research", "brief.md"), []byte("old"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(mirrorDir, "build"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(mirrorDir, "build", "host.tar.gz"), []byte("artifact"), 0o644))

	// Shipcheck reports are stripped from the staged tree, then restored from
	// the replaced entry. They must not trip the pre-overlay divergence guard.
	for _, name := range stagedShipcheckReportNames() {
		require.NoError(t, os.WriteFile(filepath.Join(mirrorDir, name), []byte(`{"passed":true}`+"\n"), 0o644))
	}

	// File only in source (not a deletion risk).
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "NEW.md"), []byte("new in source"), 0o644))

	got, err := listMirrorOnlyFiles(mirrorDir, srcDir)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"internal/source/resy/client.go",
		"internal/source/resy/types.go",
	}, got)
}

func TestListMirrorOnlyFilesNothingMissing(t *testing.T) {
	srcDir := t.TempDir()
	mirrorDir := t.TempDir()
	for _, p := range []string{"go.mod", "README.md"} {
		require.NoError(t, os.WriteFile(filepath.Join(srcDir, p), []byte("src"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(mirrorDir, p), []byte("mirror"), 0o644))
	}

	got, err := listMirrorOnlyFiles(mirrorDir, srcDir)
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestListMirrorOnlyFilesTopLevelFileNamedLikeExcludedDir(t *testing.T) {
	srcDir := t.TempDir()
	mirrorDir := t.TempDir()

	// Mirror has a top-level FILE (not directory) literally named
	// .manuscripts. The exclusion targets the .manuscripts/ directory,
	// not files with that name, so this should be reported.
	require.NoError(t, os.WriteFile(filepath.Join(mirrorDir, ".manuscripts"), []byte("not a dir"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(mirrorDir, "build"), []byte("also not a dir"), 0o644))

	got, err := listMirrorOnlyFiles(mirrorDir, srcDir)
	require.NoError(t, err)
	assert.Equal(t, []string{".manuscripts", "build"}, got)
}

func TestPublishPackageDestDivergenceMessageTruncatesAndUsesSingular(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)

	destDir := filepath.Join(t.TempDir(), "publish-repo")
	mirrorCLIDir := filepath.Join(destDir, "library", "other", "test")
	require.NoError(t, os.MkdirAll(mirrorCLIDir, 0o755))

	// Singular case: exactly one mirror-only file.
	soloDir := filepath.Join(mirrorCLIDir, "internal", "extra")
	require.NoError(t, os.MkdirAll(soloDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(soloDir, "only.go"), []byte("package extra\n"), 0o644))

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--dest", destDir, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mirror has 1 file not present")

	// Truncation case: more mirror-only files than mirrorDivergenceExampleLimit.
	overflowDir := filepath.Join(mirrorCLIDir, "internal", "overflow")
	require.NoError(t, os.MkdirAll(overflowDir, 0o755))
	total := mirrorDivergenceExampleLimit + 3
	for i := range total {
		require.NoError(t, os.WriteFile(filepath.Join(overflowDir, fmt.Sprintf("f%02d.go", i)), []byte("package overflow\n"), 0o644))
	}

	err = cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), fmt.Sprintf("mirror has %d files not present", total+1))
	assert.Contains(t, err.Error(), fmt.Sprintf("... and %d more", total+1-mirrorDivergenceExampleLimit))
}

func TestPublishPackageDestRefusesMirrorOnlyContent(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)

	destDir := filepath.Join(t.TempDir(), "publish-repo")
	mirrorCLIDir := filepath.Join(destDir, "library", "other", "test")
	require.NoError(t, os.MkdirAll(mirrorCLIDir, 0o755))

	// Mirror has a package the source does not. Without the guard, the
	// publish overlay would silently delete it.
	resyDir := filepath.Join(mirrorCLIDir, "internal", "source", "resy")
	require.NoError(t, os.MkdirAll(resyDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(resyDir, "client.go"), []byte("package resy\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(resyDir, "types.go"), []byte("package resy\n"), 0o644))

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--dest", destDir, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mirror has 2 files not present in source library")
	assert.Contains(t, err.Error(), "internal/source/resy/client.go")
	assert.Contains(t, err.Error(), "internal/source/resy/types.go")
	assert.Contains(t, err.Error(), "--allow-mirror-deletions")

	// Mirror content must remain intact after refusal.
	_, err = os.Stat(filepath.Join(resyDir, "client.go"))
	assert.NoError(t, err, "mirror content should remain after refusal")
	_, err = os.Stat(mirrorCLIDir + ".old")
	assert.ErrorIs(t, err, os.ErrNotExist, "should not have stashed before failing")
}

func TestPublishPackageDestAllowMirrorDeletionsOverride(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)

	destDir := filepath.Join(t.TempDir(), "publish-repo")
	mirrorCLIDir := filepath.Join(destDir, "library", "other", "test")
	resyDir := filepath.Join(mirrorCLIDir, "internal", "source", "resy")
	require.NoError(t, os.MkdirAll(resyDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(resyDir, "client.go"), []byte("package resy\n"), 0o644))

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--dest", destDir, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--allow-mirror-deletions", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)
	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	assert.Equal(t, filepath.Join(destDir, "library", "other", "test"), result.StagedDir)

	// Mirror-only file is gone after the override.
	_, err = os.Stat(filepath.Join(resyDir, "client.go"))
	assert.ErrorIs(t, err, os.ErrNotExist, "mirror-only file should be deleted with override")
}

func TestPublishPackageDestPreservesMirrorShipcheckReports(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	// Source carries the reports (the hole: the pre-overlay guard compares
	// mirror vs source, so it does not fire, then the stager strips them).
	for _, name := range stagedShipcheckReportNames() {
		require.NoError(t, os.WriteFile(filepath.Join(cliDir, name), []byte(`{"source":true}`+"\n"), 0o644))
	}

	destDir := filepath.Join(t.TempDir(), "publish-repo")
	mirrorCLIDir := filepath.Join(destDir, "library", "other", "test")
	require.NoError(t, os.MkdirAll(mirrorCLIDir, 0o755))
	for _, name := range stagedShipcheckReportNames() {
		require.NoError(t, os.WriteFile(filepath.Join(mirrorCLIDir, name), []byte(`{"mirror":true}`+"\n"), 0o644))
	}

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--dest", destDir, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err)

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	assert.Equal(t, filepath.Join(destDir, "library", "other", "test"), result.StagedDir)

	for _, name := range stagedShipcheckReportNames() {
		got, readErr := os.ReadFile(filepath.Join(result.StagedDir, name))
		require.NoError(t, readErr, "republish must keep catalog shipcheck report %s", name)
		assert.Equal(t, `{"mirror":true}`+"\n", string(got), "preserved %s should be the catalog copy, not the local source", name)
		src, srcErr := os.ReadFile(filepath.Join(cliDir, name))
		require.NoError(t, srcErr)
		assert.Equal(t, `{"source":true}`+"\n", string(src), "package must not mutate the source-tree report %s", name)
	}
}

func TestPublishPackageDestPreservesMirrorOnlyShipcheckReports(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	destDir := filepath.Join(t.TempDir(), "publish-repo")
	mirrorCLIDir := filepath.Join(destDir, "library", "other", "test")
	require.NoError(t, os.MkdirAll(mirrorCLIDir, 0o755))
	for _, name := range stagedShipcheckReportNames() {
		require.NoError(t, os.WriteFile(filepath.Join(mirrorCLIDir, name), []byte(`{"mirror":true}`+"\n"), 0o644))
	}

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--dest", destDir, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err, "catalog-only shipcheck reports must not trip the divergence guard")

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))

	for _, name := range stagedShipcheckReportNames() {
		got, readErr := os.ReadFile(filepath.Join(result.StagedDir, name))
		require.NoError(t, readErr, "republish must restore catalog-only shipcheck report %s", name)
		assert.Equal(t, `{"mirror":true}`+"\n", string(got))
	}
}

func TestRestoreStashedShipcheckReportsSkipsNonRegularFiles(t *testing.T) {
	outDir := t.TempDir()
	stashed := t.TempDir()
	secret := filepath.Join(t.TempDir(), "secret.txt")
	require.NoError(t, os.WriteFile(secret, []byte("operator-local-secret\n"), 0o600))

	names := stagedShipcheckReportNames()
	require.GreaterOrEqual(t, len(names), 2)

	if err := os.Symlink(secret, filepath.Join(stashed, names[0])); err != nil {
		t.Skipf("cannot create symlink in this environment: %v", err)
	}
	require.NoError(t, os.Mkdir(filepath.Join(stashed, names[1]), 0o755))

	require.NoError(t, restoreStashedShipcheckReports(outDir, []stashedDir{{stashed: stashed}}))

	for _, name := range names {
		_, err := os.Lstat(filepath.Join(outDir, name))
		assert.ErrorIs(t, err, os.ErrNotExist, "must not restore non-regular shipcheck report %s", name)
	}
}

func TestPublishPackageDestIgnoresManuscriptsDivergence(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)

	// Create manuscripts for the new run.
	runID := "20260329-100000"
	researchDir := filepath.Join(home, "manuscripts", "test", runID, "research")
	require.NoError(t, os.MkdirAll(researchDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(researchDir, "brief.md"), []byte("# Brief"), 0o644))

	destDir := filepath.Join(t.TempDir(), "publish-repo")
	mirrorCLIDir := filepath.Join(destDir, "library", "other", "test")

	// Mirror has an old manuscripts run and a stale build/ dir. Neither
	// represents real divergence; both are managed by the publish flow.
	oldMSDir := filepath.Join(mirrorCLIDir, ".manuscripts", "20260101-000000", "research")
	require.NoError(t, os.MkdirAll(oldMSDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(oldMSDir, "brief.md"), []byte("old"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(mirrorCLIDir, "build"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(mirrorCLIDir, "build", "host.tar.gz"), []byte("artifact"), 0o644))

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--dest", destDir, "--module-path", "github.com/mvanhorn/printing-press-library/library/other/test", "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err, "manuscripts/build divergence should not block the overlay")

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	assert.True(t, result.ManuscriptsIncluded)
}

func TestCheckModulePath(t *testing.T) {
	dir := t.TempDir()

	t.Run("canonical prefix passes", func(t *testing.T) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"),
			[]byte("module github.com/mvanhorn/printing-press-library/library/ai/exa\n\ngo 1.26.12\n"), 0o644))
		res := checkModulePath(dir, "")
		assert.True(t, res.Passed, res.Error)
		assert.Equal(t, "module path", res.Name)
	})

	t.Run("canonical prefix passes when requested explicitly", func(t *testing.T) {
		const canonical = "github.com/mvanhorn/printing-press-library/library/ai/exa"
		require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"),
			[]byte("module "+canonical+"\n\ngo 1.26.12\n"), 0o644))
		res := checkModulePath(dir, canonical)
		assert.True(t, res.Passed, res.Error)
	})

	t.Run("custom requested path passes when go.mod matches", func(t *testing.T) {
		const custom = "github.com/acme/my-library/library/ai/exa"
		require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"),
			[]byte("module "+custom+"\n\ngo 1.26.12\n"), 0o644))
		res := checkModulePath(dir, custom)
		assert.True(t, res.Passed, res.Error)
	})

	t.Run("declared path that differs from the requested path fails", func(t *testing.T) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"),
			[]byte("module github.com/acme/my-library/library/ai/exa\n\ngo 1.26.12\n"), 0o644))
		res := checkModulePath(dir, "github.com/acme/my-library/library/ai/other")
		assert.False(t, res.Passed)
		assert.Contains(t, res.Error, "does not match the requested --module-path")
	})

	t.Run("bare CLI name fails", func(t *testing.T) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"),
			[]byte("module exa-pp-cli\n\ngo 1.26.12\n"), 0o644))
		res := checkModulePath(dir, "")
		assert.False(t, res.Passed)
		assert.Contains(t, res.Error, "does not start with the canonical library prefix")
	})

	t.Run("bare CLI name fails even when requested explicitly", func(t *testing.T) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"),
			[]byte("module exa-pp-cli\n\ngo 1.26.12\n"), 0o644))
		res := checkModulePath(dir, "exa-pp-cli")
		assert.False(t, res.Passed)
		assert.Contains(t, res.Error, "is a bare CLI name")
	})

	t.Run("missing go.mod fails", func(t *testing.T) {
		res := checkModulePath(filepath.Join(t.TempDir(), "nope"), "")
		assert.False(t, res.Passed)
		assert.Contains(t, res.Error, "go.mod not found")
	})

	t.Run("no module line fails", func(t *testing.T) {
		emptyDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(emptyDir, "go.mod"), []byte("go 1.26.12\n"), 0o644))
		res := checkModulePath(emptyDir, "")
		assert.False(t, res.Passed)
		assert.Contains(t, res.Error, "declares no module line")
	})
}

func TestPublishValidateModulePathCheckWired(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	// Force a bare module path to exercise the new check end-to-end.
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "go.mod"),
		[]byte("module test-pp-cli\n\ngo 1.26.12\n"), 0o644))

	cmd := newPublishCmd()
	cmd.SetArgs([]string{"validate", "--dir", cliDir, "--json"})

	// The fixture tree fails other checks in the test env (missing phase5
	// marker, verify-skill artifacts); the point of this test is that the
	// module-path check surfaces as a warning, not as a failing check, on a
	// pre-rewrite source tree.
	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.Error(t, err)

	var result ValidateResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))

	var modulePathCheck *CheckResult
	for i := range result.Checks {
		if result.Checks[i].Name == "module path" {
			modulePathCheck = &result.Checks[i]
			break
		}
	}
	require.NotNil(t, modulePathCheck, "module path check not wired into validate")
	// Informational in standalone validate (source trees are pre-rewrite); the
	// authoritative failure lives in the package flow's staged-tree check.
	assert.NotEmpty(t, modulePathCheck.Warning)
	assert.Contains(t, modulePathCheck.Warning, "canonical library prefix")
}

func TestPublishPackageHonorsCustomModulePath(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	const custom = "github.com/acme/my-library/library/other/test"
	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", custom, "--json"})

	output, err := runWithCapturedStdout(t, cmd.Execute)
	require.NoError(t, err, "a custom --module-path must not be rejected by the module-path check")

	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	assert.Equal(t, custom, result.ModulePath)

	staged, err := os.ReadFile(filepath.Join(result.StagedDir, "go.mod"))
	require.NoError(t, err)
	assert.Contains(t, string(staged), "module "+custom)
}

func TestPublishPackageRejectsBareModulePathRequest(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{"package", "--dir", cliDir, "--category", "other", "--target", target, "--module-path", "test-pp-cli", "--json"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is a bare CLI name")
}

func TestValidatePublishManifestContractRejectsValidateGateFailure(t *testing.T) {
	dir := t.TempDir()
	manifest := pipeline.CLIManifest{
		SchemaVersion:        pipeline.CurrentCLIManifestSchemaVersion,
		APIName:              "example",
		CLIName:              "example-pp-cli",
		RunID:                "20260101-000000",
		PrintingPressVersion: "v0.0.0",
		Creator:              &spec.Person{Handle: "octocat", Name: "Octo Cat"},
		Printer:              "octocat",
		PrinterName:          "Octo Cat",
		ValidateGateFailure:  "govulncheck ./...",
	}
	issues := validatePublishManifestContract(dir, manifest)
	assert.Contains(t, strings.Join(issues, "\n"), "validate_gate_failure is set (govulncheck ./...)")
	assert.Contains(t, strings.Join(issues, "\n"), "validate --dir")

	manifest.ValidateGateFailure = ""
	issues = validatePublishManifestContract(dir, manifest)
	assert.NotContains(t, strings.Join(issues, "\n"), "validate_gate_failure")
}

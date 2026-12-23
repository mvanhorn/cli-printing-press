package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/pipeline"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateCmdRequiresDir(t *testing.T) {
	t.Parallel()

	cmd := newValidateCmd()
	cmd.SetArgs([]string{})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--dir is required")
	var exitErr *ExitError
	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, ExitInputError, exitErr.Code)
}

func TestValidateCmdRejectsMissingAndInvalidDir(t *testing.T) {
	t.Parallel()

	missing := filepath.Join(t.TempDir(), "no-such-cli")
	cmd := newValidateCmd()
	cmd.SetArgs([]string{"--dir", missing})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not exist")

	file := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))
	cmd = newValidateCmd()
	cmd.SetArgs([]string{"--dir", file})
	err = cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is not a directory")
}

func TestValidateCmdRejectsMissingCommandDir(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, pipeline.CLIManifestFilename), []byte(`{"cli_name":"example-pp-cli"}`), 0o644))
	cmd := newValidateCmd()
	cmd.SetArgs([]string{"--dir", dir})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "command directory")
}

func TestValidateCmdRejectsMissingAndInvalidManifest(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "cmd", "example-pp-cli"), 0o755))
	cmd := newValidateCmd()
	cmd.SetArgs([]string{"--dir", dir})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), pipeline.CLIManifestFilename)
	assert.Contains(t, err.Error(), "missing")

	require.NoError(t, os.WriteFile(filepath.Join(dir, pipeline.CLIManifestFilename), []byte("{"), 0o644))
	cmd = newValidateCmd()
	cmd.SetArgs([]string{"--dir", dir})
	err = cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reading "+pipeline.CLIManifestFilename)
}

func TestValidateCmdClearsGateFailureAndHolds(t *testing.T) {
	prev := runGeneratedCLIValidation
	t.Cleanup(func() { runGeneratedCLIValidation = prev })
	runGeneratedCLIValidation = func(outputDir, cliName string) error { return nil }

	dir := writeValidateFixture(t, "govulncheck ./...")
	cmd := newValidateCmd()
	cmd.SetArgs([]string{"--dir", dir})
	require.NoError(t, cmd.Execute())

	manifest, err := pipeline.ReadCLIManifest(dir)
	require.NoError(t, err)
	assert.Empty(t, manifest.ValidateGateFailure)
	assert.Equal(t, "example", manifest.APIName)
	assert.Equal(t, "keep-me", readManifestField(t, dir, "research_only_field"))
	raw, err := os.ReadFile(filepath.Join(dir, pipeline.CLIManifestFilename))
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "validate_gate_failure")

	human := captureStdout(t, func() {
		scorecard := newScorecardCmd()
		scorecard.SetArgs([]string{"--dir", dir})
		require.NoError(t, scorecard.Execute())
	})
	assert.NotContains(t, human, "validate gate failed")

	results := []shipcheckLegResult{{Name: "scorecard", ExitCode: 0}}
	applyShipcheckScorecardHold(results, dir)
	assert.NotContains(t, results[0].Detail, "validate gate failed")

	issues := validatePublishManifestContract(dir, manifest)
	assert.NotContains(t, strings.Join(issues, "\n"), "validate_gate_failure")
}

func TestValidateCmdPersistsFailingGate(t *testing.T) {
	prev := runGeneratedCLIValidation
	t.Cleanup(func() { runGeneratedCLIValidation = prev })
	runGeneratedCLIValidation = func(outputDir, cliName string) error {
		return fmt.Errorf("gate \"go test ./...\" failed: generated test failure")
	}

	dir := writeValidateFixture(t, "")
	cmd := newValidateCmd()
	cmd.SetArgs([]string{"--dir", dir, "--json"})
	stdout, err := runWithCapturedStdout(t, cmd.Execute)
	require.Error(t, err)
	var exitErr *ExitError
	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, ExitGenerationError, exitErr.Code)

	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &payload))
	assert.Equal(t, false, payload["passed"])
	assert.Equal(t, "go test ./...", payload["validate_gate_failure"])
	assert.Equal(t, "gate \"go test ./...\" failed: generated test failure", payload["error"])

	manifest, readErr := pipeline.ReadCLIManifest(dir)
	require.NoError(t, readErr)
	assert.Equal(t, "go test ./...", manifest.ValidateGateFailure)
	assert.Equal(t, "keep-me", readManifestField(t, dir, "research_only_field"))

	results := []shipcheckLegResult{{Name: "scorecard", ExitCode: 0}}
	applyShipcheckScorecardHold(results, dir)
	assert.True(t, results[0].Unverified)
	assert.Contains(t, results[0].Detail, "validate gate failed: go test ./...")
}

func TestValidateCmdCureTreeClearsRealGateFailure(t *testing.T) {
	isolateValidateTestHome(t)

	dir := t.TempDir()
	specPath := filepath.Join(dir, "spec.yaml")
	outputDir := filepath.Join(dir, "validatecure")
	require.NoError(t, os.WriteFile(specPath, forceRegenMatrixSpec("validatecure"), 0o644))

	gen := newGenerateCmd()
	gen.SetArgs([]string{"--spec", specPath, "--output", outputDir, "--validate=false"})
	require.NoError(t, gen.Execute())

	broken := filepath.Join(outputDir, "internal", "cli", "broken_validate.go")
	require.NoError(t, os.WriteFile(broken, []byte("package cli\n\nvar _ = definitelyUndefinedValidateCure\n"), 0o644))

	fail := newValidateCmd()
	fail.SetArgs([]string{"--dir", outputDir})
	err := fail.Execute()
	require.Error(t, err)
	manifest, readErr := pipeline.ReadCLIManifest(outputDir)
	require.NoError(t, readErr)
	require.NotEmpty(t, manifest.ValidateGateFailure)

	require.NoError(t, os.Remove(broken))
	pass := newValidateCmd()
	pass.SetArgs([]string{"--dir", outputDir})
	require.NoError(t, pass.Execute())

	manifest, readErr = pipeline.ReadCLIManifest(outputDir)
	require.NoError(t, readErr)
	assert.Empty(t, manifest.ValidateGateFailure)
	raw, readErr := os.ReadFile(filepath.Join(outputDir, pipeline.CLIManifestFilename))
	require.NoError(t, readErr)
	assert.NotContains(t, string(raw), "validate_gate_failure")

	human := captureStdout(t, func() {
		scorecard := newScorecardCmd()
		scorecard.SetArgs([]string{"--dir", outputDir})
		require.NoError(t, scorecard.Execute())
	})
	assert.NotContains(t, human, "validate gate failed")

	results := []shipcheckLegResult{{Name: "scorecard", ExitCode: 0}}
	applyShipcheckScorecardHold(results, outputDir)
	assert.NotContains(t, results[0].Detail, "validate gate failed")

	issues := validatePublishManifestContract(outputDir, manifest)
	assert.NotContains(t, strings.Join(issues, "\n"), "validate_gate_failure")
}

func isolateValidateTestHome(t *testing.T) {
	t.Helper()
	origHome := os.Getenv("HOME")
	origUserProfile := os.Getenv("USERPROFILE")
	gopath := os.Getenv("GOPATH")
	if gopath == "" {
		base := origHome
		if base == "" {
			base = origUserProfile
		}
		if base != "" {
			gopath = filepath.Join(base, "go")
		}
	}
	modCache := os.Getenv("GOMODCACHE")
	if modCache == "" && gopath != "" {
		modCache = filepath.Join(gopath, "pkg", "mod")
	}

	home := t.TempDir()
	for _, dir := range []string{
		filepath.Join(home, ".config"),
		filepath.Join(home, ".local", "share"),
		filepath.Join(home, ".local", "state"),
		filepath.Join(home, ".cache"),
	} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	// Downloaded modules are often read-only, so keep the cache off the decoy home.
	if gopath != "" {
		t.Setenv("GOPATH", gopath)
	}
	if modCache != "" {
		t.Setenv("GOMODCACHE", modCache)
	}
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("PRINTING_PRESS_HOME", filepath.Join(home, "printing-press"))
	for _, key := range []string{
		"PRINTING_PRESS_VERIFY",
		"PRINTING_PRESS_DOGFOOD",
		"PRINTING_PRESS_VERIFY_LIVE_HTTP",
		"PRINTING_PRESS_SCOPE",
		"PRINTING_PRESS_REPO_ROOT",
	} {
		t.Setenv(key, "")
	}
}

func writeValidateFixture(t *testing.T, gate string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "cmd", "example-pp-cli"), 0o755))
	manifest := map[string]any{
		"schema_version":         pipeline.CurrentCLIManifestSchemaVersion,
		"api_name":               "example",
		"cli_name":               "example-pp-cli",
		"run_id":                 "20260101-000000",
		"research_only_field":    "keep-me",
		"printing_press_version": "v0.0.0",
	}
	if gate != "" {
		manifest["validate_gate_failure"] = gate
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, pipeline.CLIManifestFilename), append(data, '\n'), 0o644))
	return dir
}

func readManifestField(t *testing.T, dir, key string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, pipeline.CLIManifestFilename))
	require.NoError(t, err)
	var payload map[string]any
	require.NoError(t, json.Unmarshal(raw, &payload))
	value, _ := payload[key].(string)
	return value
}

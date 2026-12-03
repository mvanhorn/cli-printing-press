// Copyright 2026 mvanhorn. Licensed under Apache-2.0. See LICENSE.

package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/mvanhorn/cli-printing-press/v4/internal/pipeline"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRecordedValidateGate(t *testing.T) {
	t.Parallel()

	assert.Empty(t, recordedValidateGate(nil))
	assert.Equal(t, "govulncheck ./...", recordedValidateGate(fmt.Errorf("gate \"govulncheck ./...\" failed: reachable")))
	assert.Equal(t, "first line", recordedValidateGate(fmt.Errorf("first line\nsecond line")))
	long := strings.Repeat("x", 200)
	assert.Len(t, recordedValidateGate(fmt.Errorf("%s", long)), 160)
	split := strings.Repeat("a", 159) + "é"
	splitGate := recordedValidateGate(fmt.Errorf("%s", split))
	assert.Equal(t, strings.Repeat("a", 159), splitGate)
	assert.True(t, utf8.ValidString(splitGate))
	kept := strings.Repeat("a", 158) + "é"
	assert.Equal(t, kept, recordedValidateGate(fmt.Errorf("%s", kept)))
	three := strings.Repeat("a", 158) + "日"
	threeGate := recordedValidateGate(fmt.Errorf("%s", three))
	assert.Equal(t, strings.Repeat("a", 158), threeGate)
	assert.True(t, utf8.ValidString(threeGate))
	assert.Equal(t, "validate", recordedValidateGate(fmt.Errorf("")))
	assert.Equal(t, `gate " failed`, recordedValidateGate(fmt.Errorf(`gate " failed`)))

	plain := fmt.Errorf("classifying snapshot vs fresh: boom")
	gate, ok := validationGateOf(plain)
	assert.False(t, ok)
	assert.Empty(t, gate)

	_, ok = validationGateOf(nil)
	assert.False(t, ok)

	emptyGate := &generateValidationError{err: fmt.Errorf("validate failed")}
	gate, ok = validationGateOf(emptyGate)
	assert.True(t, ok)
	assert.Equal(t, "validate", gate)

	wrapped := validationExit("validating generated project", fmt.Errorf("gate \"go test ./...\" failed: generated test failure"), "")
	gate, ok = validationGateOf(wrapped)
	assert.True(t, ok)
	assert.Equal(t, "go test ./...", gate)
	assert.Contains(t, wrapped.Error(), "validating generated project")
	assert.Contains(t, wrapped.Error(), "go test ./...")

	postMerge := validationExit("validating post-merge generated project", fmt.Errorf("gate \"go vet ./...\" failed"), "; snapshot preserved at /tmp/snap")
	assert.Contains(t, postMerge.Error(), "snapshot preserved at /tmp/snap")
	assert.Contains(t, postMerge.Error(), "go vet ./...")
	var exitErr *ExitError
	require.ErrorAs(t, postMerge, &exitErr)
	assert.Equal(t, ExitGenerationError, exitErr.Code)
}

func TestWriteSpecGenerateArtifactsIgnoresNonGateErrors(t *testing.T) {
	dir := t.TempDir()
	apiSpec := &spec.APISpec{Name: "gatefail", Version: "0.1.0", BaseURL: "https://api.example.com"}
	raw := [][]byte{[]byte("name: gatefail\n")}
	result := generateProjectResult{DisplayName: "Gatefail"}

	writeSpecGenerateArtifacts(dir, apiSpec, []*spec.APISpec{apiSpec}, raw, []string{"spec.yaml"}, "", "", "", result, fmt.Errorf("classifying snapshot vs fresh: boom"))

	manifest, err := pipeline.ReadCLIManifest(dir)
	require.NoError(t, err)
	assert.Empty(t, manifest.ValidateGateFailure)
	assert.FileExists(t, filepath.Join(dir, "spec.yaml"))
	assert.FileExists(t, filepath.Join(dir, pipeline.PatchesDirName, pipeline.PatchesGitKeepName))
	rawManifest, err := os.ReadFile(filepath.Join(dir, pipeline.CLIManifestFilename))
	require.NoError(t, err)
	assert.NotContains(t, string(rawManifest), "validate_gate_failure")
}

func TestGenerateValidateFailureLeavesOwnedArtifacts(t *testing.T) {
	// Swaps runGeneratedValidation. A parallel test would race that swap.
	prev := runGeneratedValidation
	t.Cleanup(func() { runGeneratedValidation = prev })
	runGeneratedValidation = func(validate func() error) error {
		return fmt.Errorf("gate \"go test ./...\" failed: generated test failure")
	}

	dir := t.TempDir()
	specPath := filepath.Join(dir, "spec.yaml")
	outputDir := filepath.Join(dir, "gatefail")
	require.NoError(t, os.WriteFile(specPath, forceRegenMatrixSpec("gatefail"), 0o644))

	cmd := newGenerateCmd()
	cmd.SetArgs([]string{"--spec", specPath, "--output", outputDir, "--validate=true"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "validating generated project")
	assert.Contains(t, err.Error(), `gate "go test ./..." failed`)
	assert.FileExists(t, filepath.Join(outputDir, pipeline.CLIManifestFilename))
	assert.FileExists(t, filepath.Join(outputDir, "spec.yaml"))
	assert.FileExists(t, filepath.Join(outputDir, pipeline.PatchesDirName, pipeline.PatchesGitKeepName))

	manifest, readErr := pipeline.ReadCLIManifest(outputDir)
	require.NoError(t, readErr)
	assert.Equal(t, "go test ./...", manifest.ValidateGateFailure)

	results := []shipcheckLegResult{{Name: "scorecard", ExitCode: 0}}
	applyShipcheckScorecardHold(results, outputDir)
	assert.True(t, results[0].Unverified)
	assert.Contains(t, results[0].Detail, "scorecard hold: validate gate failed: go test ./...")
	assert.NotContains(t, results[0].Detail, "manifest evidence unavailable")

	human := captureStdout(t, func() {
		scorecard := newScorecardCmd()
		scorecard.SetArgs([]string{"--dir", outputDir})
		require.NoError(t, scorecard.Execute())
	})
	assert.Contains(t, human, "validate gate failed: go test ./...")

	jsonOut := captureStdout(t, func() {
		scorecard := newScorecardCmd()
		scorecard.SetArgs([]string{"--dir", outputDir, "--json"})
		require.NoError(t, scorecard.Execute())
	})
	assert.Contains(t, jsonOut, `"validate_gate_failure": "go test ./..."`)

	deviceDir := filepath.Join(dir, "gatefail-device")
	deviceSpec := filepath.Join(dir, "device.yaml")
	require.NoError(t, os.WriteFile(deviceSpec, []byte(`version: 1
name: gatefail-device
display_name: Gatefail Device
protocol: ble
ble:
  services:
    - uuid: "ff00"
      characteristics:
        - uuid: "ff01"
          properties: [read]
capabilities:
  telemetry:
    - name: battery
      source_characteristic_uuid: "ff01"
session:
  mode: one-shot
`), 0o644))
	deviceCmd := newGenerateCmd()
	deviceCmd.SetArgs([]string{"--spec", deviceSpec, "--output", deviceDir, "--validate=true"})
	deviceErr := deviceCmd.Execute()
	require.Error(t, deviceErr)
	assert.Contains(t, deviceErr.Error(), "validating generated device project")
	assert.Contains(t, deviceErr.Error(), `gate "go test ./..." failed`)
	assert.FileExists(t, filepath.Join(deviceDir, "device-spec.yaml"))

	runGeneratedValidation = func(validate func() error) error { return nil }
	regen := newGenerateCmd()
	regen.SetArgs([]string{"--spec", specPath, "--output", outputDir, "--validate=true", "--force", "--yes"})
	require.NoError(t, regen.Execute())
	manifest, readErr = pipeline.ReadCLIManifest(outputDir)
	require.NoError(t, readErr)
	assert.Empty(t, manifest.ValidateGateFailure)
	cleared, readErr := os.ReadFile(filepath.Join(outputDir, pipeline.CLIManifestFilename))
	require.NoError(t, readErr)
	assert.NotContains(t, string(cleared), "validate_gate_failure")
	assert.FileExists(t, filepath.Join(outputDir, "spec.yaml"))
	// PreservePatchRecords skips .gitkeep, so a later --force leaves the directory without that placeholder.
	patchesInfo, statErr := os.Stat(filepath.Join(outputDir, pipeline.PatchesDirName))
	require.NoError(t, statErr)
	assert.True(t, patchesInfo.IsDir())

	clearedHuman := captureStdout(t, func() {
		scorecard := newScorecardCmd()
		scorecard.SetArgs([]string{"--dir", outputDir})
		require.NoError(t, scorecard.Execute())
	})
	assert.NotContains(t, clearedHuman, "validate gate failed")

	runGeneratedValidation = func(validate func() error) error {
		return fmt.Errorf("gate \"govulncheck ./...\" failed: reachable")
	}
	forceFail := newGenerateCmd()
	forceFail.SetArgs([]string{"--spec", specPath, "--output", outputDir, "--validate=true", "--force", "--yes"})
	forceErr := forceFail.Execute()
	require.Error(t, forceErr)
	assert.Contains(t, forceErr.Error(), "validating post-merge generated project")
	assert.Contains(t, forceErr.Error(), "snapshot preserved")
	assert.Contains(t, forceErr.Error(), `gate "govulncheck ./..." failed`)
	assert.FileExists(t, filepath.Join(outputDir, pipeline.CLIManifestFilename))
	assert.FileExists(t, filepath.Join(outputDir, "spec.yaml"))
	patchesInfo, statErr = os.Stat(filepath.Join(outputDir, pipeline.PatchesDirName))
	require.NoError(t, statErr)
	assert.True(t, patchesInfo.IsDir())
	manifest, readErr = pipeline.ReadCLIManifest(outputDir)
	require.NoError(t, readErr)
	assert.Equal(t, "govulncheck ./...", manifest.ValidateGateFailure)
}

func TestForceMergeRepairExitClassifiesBuildBreak(t *testing.T) {
	t.Parallel()

	build := &preserveBuildBreakError{err: fmt.Errorf("preserved files reintroduced a fresh-generation build break: go build ./...: exit status 1")}
	wrapped := forceMergeRepairExit(build, "/tmp/snap")
	gate, ok := validationGateOf(wrapped)
	require.True(t, ok)
	assert.Contains(t, gate, "preserved files reintroduced a fresh-generation build break")
	assert.Contains(t, wrapped.Error(), "snapshot preserved at /tmp/snap")
	assert.True(t, utf8.ValidString(gate))

	restore := fmt.Errorf("restoring fresh tree after preserve build break: removing merged tree: boom")
	restoreExit := forceMergeRepairExit(restore, "/tmp/snap")
	_, ok = validationGateOf(restoreExit)
	assert.False(t, ok)
	assert.Contains(t, restoreExit.Error(), "restoring fresh tree")

	merge := fmt.Errorf("merging snapshot: conflict")
	mergeExit := forceMergeRepairExit(merge, "/tmp/snap")
	_, ok = validationGateOf(mergeExit)
	assert.False(t, ok)
	assert.Contains(t, mergeExit.Error(), "merging snapshot")

	already := &ExitError{Code: ExitGenerationError, Err: fmt.Errorf("validator unavailable")}
	assert.Equal(t, already, forceMergeRepairExit(already, "/tmp/snap"))
}

func TestGenerateForcePreserveBuildBreakLeavesOwnedArtifacts(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	specPath := filepath.Join(dir, "spec.yaml")
	outputDir := filepath.Join(dir, "buildbreak")
	require.NoError(t, os.WriteFile(specPath, forceRegenMatrixSpec("buildbreak"), 0o644))

	cmd := newGenerateCmd()
	cmd.SetArgs([]string{"--spec", specPath, "--output", outputDir, "--validate=false"})
	require.NoError(t, cmd.Execute())

	novel := filepath.Join(outputDir, "internal", "cli", "novel_build_break.go")
	require.NoError(t, os.WriteFile(novel, []byte("package cli\n\nvar _ = definitelyUndefinedNovelBuildBreak\n"), 0o644))

	force := newGenerateCmd()
	force.SetArgs([]string{"--spec", specPath, "--output", outputDir, "--validate=true", "--force", "--yes"})
	err := force.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "validating post-merge generated project")
	assert.Contains(t, err.Error(), "preserved files reintroduced a fresh-generation build break")
	assert.Contains(t, err.Error(), "snapshot preserved")

	manifest, readErr := pipeline.ReadCLIManifest(outputDir)
	require.NoError(t, readErr)
	assert.Contains(t, manifest.ValidateGateFailure, "preserved files reintroduced a fresh-generation build break")
	assert.True(t, utf8.ValidString(manifest.ValidateGateFailure))
	assert.FileExists(t, filepath.Join(outputDir, "spec.yaml"))
	patchesInfo, statErr := os.Stat(filepath.Join(outputDir, pipeline.PatchesDirName))
	require.NoError(t, statErr)
	assert.True(t, patchesInfo.IsDir())

	results := []shipcheckLegResult{{Name: "scorecard", ExitCode: 0}}
	applyShipcheckScorecardHold(results, outputDir)
	assert.True(t, results[0].Unverified)
	assert.Contains(t, results[0].Detail, "scorecard hold: validate gate failed:")
	assert.NotContains(t, results[0].Detail, "manifest evidence unavailable")
}

func TestWriteDocsGenerateArtifactsRecordsGate(t *testing.T) {
	dir := t.TempDir()
	parsed := &spec.APISpec{Name: "docsfail", Version: "0.1.0", BaseURL: "https://api.example.com"}
	err := validationExit("validating generated project", fmt.Errorf("gate \"go vet ./...\" failed: vet"), "")

	writeDocsGenerateArtifacts(dir, parsed, "https://docs.example.com", "", generateProjectResult{DisplayName: "Docsfail"}, err)

	manifest, readErr := pipeline.ReadCLIManifest(dir)
	require.NoError(t, readErr)
	assert.Equal(t, "go vet ./...", manifest.ValidateGateFailure)
	assert.FileExists(t, filepath.Join(dir, pipeline.PatchesDirName, pipeline.PatchesGitKeepName))
	assert.NoFileExists(t, filepath.Join(dir, "spec.yaml"))
}

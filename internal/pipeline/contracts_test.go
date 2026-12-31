package pipeline

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mvanhorn/cli-printing-press/v4/internal/generator"
	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/mvanhorn/cli-printing-press/v4/internal/openapi"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGeneratedOutputContractSupportsClaimedDirs(t *testing.T) {
	setPressTestEnv(t)

	apiSpec := loadContractPetstoreSpec(t)
	baseDir := DefaultOutputDir(apiSpec.Name)

	firstDir, err := ClaimOutputDir(baseDir)
	require.NoError(t, err)
	secondDir, err := ClaimOutputDir(baseDir)
	require.NoError(t, err)

	assert.Equal(t, baseDir, firstDir)
	assert.Equal(t, baseDir+"-2", secondDir)

	for _, dir := range []string{firstDir, secondDir} {
		gen := generator.New(apiSpec, dir)
		require.NoError(t, gen.Generate())
		runGoContractCommand(t, dir, "mod", "tidy")
		assert.DirExists(t, filepath.Join(dir, "cmd", naming.CLI(apiSpec.Name)))
	}

	report, err := RunVerify(VerifyConfig{Dir: secondDir})
	require.NoError(t, err)
	assert.NotEqual(t, "FAIL", report.Verdict)
	assert.Greater(t, report.Total, 0)
	assert.FileExists(t, report.Binary)
}

func TestSkillSetupBlocksMatchWorkspaceContract(t *testing.T) {
	tests := []struct {
		path               string
		expectsManuscripts bool
	}{
		{path: filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"), expectsManuscripts: true},
		{path: filepath.Join("..", "..", "skills", "printing-press-score", "SKILL.md"), expectsManuscripts: true},
		{path: filepath.Join("..", "..", "skills", "printing-press-publish", "SKILL.md"), expectsManuscripts: true},
		{path: filepath.Join("..", "..", "skills", "printing-press-amend", "SKILL.md"), expectsManuscripts: true},
	}

	for _, tt := range tests {
		t.Run(filepath.Base(filepath.Dir(tt.path)), func(t *testing.T) {
			full := readContractFile(t, tt.path)
			block := extractContractBlock(t, full)

			// Binary on PATH check
			assert.Contains(t, block, `command -v cli-printing-press`)
			// Version comments for frontmatter parity
			assert.Contains(t, block, `# min-binary-version:`)
			if filepath.Base(filepath.Dir(tt.path)) == "printing-press" {
				assert.Contains(t, block, `# skill-version:`)
				assert.Contains(t, block, `[skill-stale]`)
				assert.Contains(t, block, `min_skill_version`)
			}
			// Symlink-safe canonicalization
			assert.Contains(t, block, `pwd -P`)

			// Core workspace variables
			assert.Contains(t, block, `PRESS_HOME="${PRINTING_PRESS_HOME:-$HOME/printing-press}"`)
			assert.Contains(t, block, `PRESS_SCOPE=`)
			assert.Contains(t, block, `PRESS_RUNSTATE="$PRESS_HOME/.runstate/$PRESS_SCOPE"`)
			assert.Contains(t, block, `PRESS_LIBRARY="$PRESS_HOME/library"`)

			// May reference local build for repo-internal development.
			// Only /printing-press may rebuild it, and only after a stale local
			// binary is detected against the checked-out source version.
			if filepath.Base(filepath.Dir(tt.path)) == "printing-press" {
				assert.Contains(t, block, `_rebuild_local_press_bin_if_stale`)
				assert.Contains(t, block, `[local-binary-stale]`)
				assert.Contains(t, block, `go build -o ./cli-printing-press ./cmd/cli-printing-press`)
			} else {
				assert.NotContains(t, block, `go build`)
			}
			// Must NOT contain REPO_ROOT or cd to repo
			assert.NotContains(t, block, `REPO_ROOT`)
			assert.NotContains(t, block, `cd "$REPO_ROOT"`)

			assert.NotContains(t, full, "~/cli-printing-press")

			if tt.expectsManuscripts {
				assert.Contains(t, block, `PRESS_MANUSCRIPTS="$PRESS_HOME/manuscripts"`)
			}
		})
	}
}

const setupBinaryFloor = "4.36.3"

func TestPrintingPressSetupContractRebuildsStaleRepoLocalBinary(t *testing.T) {
	t.Parallel()

	output, goLog := runPrintingPressSetupContract(t, "4.36.2", setupBinaryFloor)

	assert.Contains(t, output, "[local-binary-stale] local build v4.36.2 is older than source v"+setupBinaryFloor)
	assert.Contains(t, output, "[local-binary-rebuilt] rebuilt")
	assert.Contains(t, output, "PRINTING_PRESS_BIN=")
	assert.Contains(t, goLog, "build -o ./cli-printing-press ./cmd/cli-printing-press")
}

func TestPrintingPressSetupContractLeavesFreshRepoLocalBinaryAlone(t *testing.T) {
	t.Parallel()

	output, goLog := runPrintingPressSetupContract(t, setupBinaryFloor, setupBinaryFloor)

	assert.NotContains(t, output, "[local-binary-stale]")
	assert.NotContains(t, output, "[local-binary-rebuilt]")
	assert.Contains(t, output, "PRINTING_PRESS_BIN=")
	assert.NotContains(t, goLog, "build -o ./cli-printing-press ./cmd/cli-printing-press")
}

func TestPrintingPressSetupContractEmitsSkillStaleWhenSkillBelowBinaryFloor(t *testing.T) {
	t.Parallel()

	output, _, err := runPrintingPressSetupContractWithSkillFloor(t, setupBinaryFloor, setupBinaryFloor, "9.0.0", "")
	require.Error(t, err, "skill-stale must fail the setup contract; err=%v output=%q", err, output)

	assert.Contains(t, output, "[skill-stale] printing-press skill v")
	assert.Contains(t, output, "PRESS_SKILL_INSTALLED=")
	assert.Contains(t, output, "PRESS_SKILL_REQUIRED=9.0.0")
	assert.Contains(t, output, "PRESS_SKILL_REINSTALL=")
	assert.Contains(t, output, "--skills-only")
}

func TestPrintingPressSetupContractOmitsSkillStaleWhenSkillMeetsBinaryFloor(t *testing.T) {
	t.Parallel()

	output, _, err := runPrintingPressSetupContractWithSkillFloor(t, setupBinaryFloor, setupBinaryFloor, "3.0.0", "")
	require.NoError(t, err, output)

	assert.NotContains(t, output, "[skill-stale]")
	assert.NotContains(t, output, "[binary-below-min]")
	assert.Contains(t, output, "PRINTING_PRESS_BIN=")
}

func TestPrintingPressSetupContractCodexModeNeedsExplicitToken(t *testing.T) {
	t.Parallel()

	cases := []struct {
		arguments string
		enabled   bool
	}{
		{"Discord codex", true},
		{"codex Discord", true},
		{"Discord --codex", true},
		{"--codex Discord", true},
		{"Discord --codex wire the account on the Mac", true},
		{"Discord CODEX", true},
		{"codex", true},
		{" codex ", true},
		{"Discord codex\n", true},
		{"Discord", false},
		{"Discord wire the codex account on the Mac", false},
		{"Discord\nwire codex (Mac) as the target\nthen ship", false},
		{"Discord codex-cli wiring", false},
	}
	for _, tc := range cases {
		t.Run(tc.arguments, func(t *testing.T) {
			t.Parallel()

			output, _, err := runPrintingPressSetupContractWithSkillFloor(t, setupBinaryFloor, setupBinaryFloor, "", tc.arguments)
			require.NoError(t, err, output)
			if tc.enabled {
				assert.Contains(t, output, "Codex mode enabled")
			} else {
				assert.NotContains(t, output, "Codex mode enabled")
			}
		})
	}
}

func TestPrintingPressSetupContractStopsBelowMinBinaryDespiteFreshCache(t *testing.T) {
	t.Parallel()

	output, netLog, err := runPrintingPressStandaloneContract(t, "4.36.2")
	require.Error(t, err, output)

	assert.Contains(t, output, "[binary-below-min] cli-printing-press binary v4.36.2 is older than the minimum required v"+setupBinaryFloor)
	assert.Contains(t, output, "PRESS_BINARY_INSTALLED=4.36.2")
	assert.Contains(t, output, "PRESS_BINARY_REQUIRED="+setupBinaryFloor)
	assert.NotContains(t, output, "[upgrade-available]")
	assert.NotContains(t, output, "[upgrade-required]")
	assert.NotContains(t, output, "[browser-tools-missing]")
	assert.NotContains(t, netLog, "go list")
	assert.NotContains(t, netLog, "curl")
}

func TestPrintingPressSetupContractAllowsCurrentBinaryWithoutNetwork(t *testing.T) {
	t.Parallel()

	output, netLog, err := runPrintingPressStandaloneContract(t, setupBinaryFloor)
	require.NoError(t, err, output)

	assert.NotContains(t, output, "[binary-below-min]")
	assert.NotContains(t, output, "[upgrade-available]")
	assert.NotContains(t, output, "[upgrade-required]")
	assert.Contains(t, output, "PRINTING_PRESS_BIN=")
	assert.NotContains(t, netLog, "go list")
	assert.NotContains(t, netLog, "curl")
}

func TestPrintingPressLiveHappyPathFloorRunsBeforeVersionCheckTTL(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))
	require.Contains(t, skill, "pp:live-happy-path")

	block := extractContractBlock(t, skill)
	below := strings.Index(block, "[binary-below-min]")
	ttl := strings.Index(block, "_should_check=true")
	require.GreaterOrEqual(t, below, 0)
	require.Greater(t, ttl, below, "min-binary enforcement must run before the version-check TTL gate")

	branch := block[below:]
	if end := strings.Index(branch, "\n  fi"); end > 0 {
		branch = branch[:end]
	}
	assert.Contains(t, branch, `return 1 2>/dev/null || exit 1`)
	assert.Contains(t, branch, `git -C \"$_scope_dir\" pull --ff-only origin main`)
	assert.NotContains(t, branch, "curl")
	assert.NotContains(t, branch, "go list")
	assert.Contains(t, block, "PRESS_VERCHECK_TTL=86400")

	checks := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "references", "setup-checks.md"))
	repoAdvice := substringBetween(t, checks, "When `PRESS_REPO_MODE=true`, tell the user to update the printing-press checkout", "When `PRESS_REPO_MODE=false`")
	assert.Contains(t, repoAdvice, "_scope_dir")
	assert.Contains(t, repoAdvice, `git -C "<repo>" pull --ff-only origin main`)
	assert.Contains(t, repoAdvice, `go build -o ./cli-printing-press ./cmd/cli-printing-press`)
	assert.NotContains(t, repoAdvice, "directory containing the captured `PRINTING_PRESS_BIN`")
	assert.Contains(t, checks, "go install github.com/mvanhorn/cli-printing-press/v4/cmd/cli-printing-press@latest")
}

func TestSkillsEnforceCurrencyFloor(t *testing.T) {
	const floorURL = "https://raw.githubusercontent.com/mvanhorn/cli-printing-press/main/supported-versions.txt"

	// The published floor file exists and declares a parseable semver minimum
	// plus a reason the skills surface to the user.
	floor := readContractFile(t, filepath.Join("..", "..", "supported-versions.txt"))
	assert.Regexp(t, regexp.MustCompile(`(?m)^min_supported=\d+\.\d+\.\d+$`), floor,
		"supported-versions.txt must declare min_supported=<major.minor.patch>")
	assert.Regexp(t, regexp.MustCompile(`(?m)^reason=\S`), floor,
		"supported-versions.txt must declare a non-empty reason")

	// printing-press: the floor fetch is throttled by the version-check TTL, but
	// the installed-vs-floor comparison runs every invocation (outside the
	// _should_check gate) and only fires for a floor that is itself <= latest, so
	// a bad floor above the newest release cannot brick every install.
	pp := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))
	ppBlock := extractContractBlock(t, pp)
	assert.Contains(t, ppBlock, floorURL)
	assert.Contains(t, ppBlock, "[upgrade-required] printing-press")
	assert.Contains(t, ppBlock, "PRESS_REQUIRED_MIN=")
	assert.Contains(t, ppBlock, "PRESS_REQUIRED_INSTALLED=")
	assert.Contains(t, ppBlock, "PRESS_REQUIRED_REASON=")
	assert.Contains(t, ppBlock, `[ "$_press_repo" != "true" ] && [ -f "$PRESS_VERCHECK_FILE" ]`)
	assert.Contains(t, ppBlock, `PP_SEMVER_A="$_floor_installed" PP_SEMVER_B="$_floor_min" _semver_lt`)
	assert.Contains(t, ppBlock, `! PP_SEMVER_A="$_floor_latest" PP_SEMVER_B="$_floor_min" _semver_lt`)

	// Skill-too-old-for-binary: the contract duplicates frontmatter version and
	// compares it to the binary's min_skill_version every run.
	assert.Contains(t, ppBlock, `# skill-version:`)
	assert.Contains(t, ppBlock, `_this_skill_version=`)
	assert.Contains(t, ppBlock, `[skill-stale] printing-press`)
	assert.Contains(t, ppBlock, `PRESS_SKILL_INSTALLED=`)
	assert.Contains(t, ppBlock, `PRESS_SKILL_REQUIRED=`)
	assert.Contains(t, ppBlock, `PRESS_SKILL_REINSTALL=`)
	assert.Contains(t, ppBlock, `min_skill_version`)
	assert.Contains(t, ppBlock, `PP_SEMVER_A="$_this_skill_version" PP_SEMVER_B="$_min_skill" _semver_lt`)
	staleIdx := strings.Index(ppBlock, `[skill-stale] printing-press`)
	require.GreaterOrEqual(t, staleIdx, 0)
	staleBranch := ppBlock[staleIdx:]
	if end := strings.Index(staleBranch, "\n  fi"); end > 0 {
		staleBranch = staleBranch[:end]
	}
	assert.Contains(t, staleBranch, `return 1 2>/dev/null || exit 1`,
		"skill-stale must fail closed like other hard preflight gates")

	// setup-checks.md documents the hard gate as reinstall-or-abort, distinct from
	// the binary-too-old min-binary-version check.
	checks := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "references", "setup-checks.md"))
	assert.Contains(t, checks, "[upgrade-required]")
	assert.Contains(t, checks, "PRESS_REQUIRED_MIN")
	assert.Contains(t, checks, "Update required")
	assert.Contains(t, checks, "no skip-and-continue")
	assert.Contains(t, checks, "[skill-stale]")
	assert.Contains(t, checks, "PRESS_SKILL_REQUIRED")
	assert.Contains(t, checks, "Skill-too-old-for-binary")

	// amend regenerates too, so it carries the same hard floor. Assert the full
	// signal set inside the contract block (parity with printing-press) so the
	// two independent copies cannot drift; the prose hard-gate is checked too.
	amend := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-amend", "SKILL.md"))
	amendBlock := extractContractBlock(t, amend)
	assert.Contains(t, amendBlock, floorURL)
	assert.Contains(t, amendBlock, "[upgrade-required] printing-press")
	assert.Contains(t, amendBlock, "PRESS_REQUIRED_MIN=")
	assert.Contains(t, amendBlock, "PRESS_REQUIRED_INSTALLED=")
	assert.Contains(t, amendBlock, "PRESS_REQUIRED_REASON=")
	assert.Contains(t, amendBlock, `PP_SEMVER_A="$_floor_installed" PP_SEMVER_B="$_floor_min" _semver_lt`)
	assert.Contains(t, amendBlock, `! PP_SEMVER_A="$_floor_latest" PP_SEMVER_B="$_floor_min" _semver_lt`)
	assert.Contains(t, amend, "no skip-and-continue")
}

func TestSkillFilesHonorPrintingPressHomeEnv(t *testing.T) {
	skillPaths, err := filepath.Glob(filepath.Join("..", "..", "skills", "*", "SKILL.md"))
	require.NoError(t, err)
	require.NotEmpty(t, skillPaths)

	referencePaths, err := filepath.Glob(filepath.Join("..", "..", "skills", "*", "references", "*"))
	require.NoError(t, err)

	phasePaths, err := filepath.Glob(filepath.Join("..", "..", "skills", "*", "phases", "*.md"))
	require.NoError(t, err)

	for _, path := range append(append(skillPaths, referencePaths...), phasePaths...) {
		t.Run(filepath.Base(filepath.Dir(path)), func(t *testing.T) {
			full := readContractFile(t, path)
			assert.NotContains(t, full, `PRESS_HOME="$HOME/printing-press"`)
			assert.NotContains(t, full, `$HOME/printing-press/`)
			assert.NotContains(t, full, `"$HOME/printing-press"`)
			assert.NotContains(t, full, `~/printing-press/library/`)
			assert.NotContains(t, full, `~/printing-press/manuscripts/`)
		})
	}
}

func TestPrintingPressImportScriptsHonorPrintingPressHomeEnv(t *testing.T) {
	pressHome := t.TempDir()
	home := t.TempDir()
	apiSlug := "fixture-api"

	staging := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(staging, "README.md"), []byte("# fixture\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(staging, ".manuscripts", "run-1"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(staging, ".manuscripts", "run-1", "research.json"), []byte("{}\n"), 0o644))

	placeScript := filepath.Join("..", "..", "skills", "printing-press-import", "references", "import-place.sh")
	runContractScript(t, placeScript, []string{
		"PRINTING_PRESS_HOME=" + pressHome,
		"HOME=" + home,
	}, staging, apiSlug)

	assert.FileExists(t, filepath.Join(pressHome, "library", apiSlug, "README.md"))
	assert.FileExists(t, filepath.Join(pressHome, "manuscripts", apiSlug, "run-1", "research.json"))
	assert.NoDirExists(t, filepath.Join(home, "printing-press"))

	defaultHome := t.TempDir()
	defaultStaging := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(defaultStaging, "README.md"), []byte("# default\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(defaultStaging, ".manuscripts", "run-1"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(defaultStaging, ".manuscripts", "run-1", "research.json"), []byte("{}\n"), 0o644))
	runContractScript(t, placeScript, []string{
		"PRINTING_PRESS_HOME=",
		"HOME=" + defaultHome,
	}, defaultStaging, apiSlug)

	assert.FileExists(t, filepath.Join(defaultHome, "printing-press", "library", apiSlug, "README.md"))
	assert.FileExists(t, filepath.Join(defaultHome, "printing-press", "manuscripts", apiSlug, "run-1", "research.json"))

	require.NoError(t, os.WriteFile(filepath.Join(pressHome, "library", apiSlug, "state.json"), []byte("{}\n"), 0o644))
	fakeBin := t.TempDir()
	fakeZip := filepath.Join(fakeBin, "zip")
	require.NoError(t, os.WriteFile(fakeZip, []byte("#!/usr/bin/env bash\nset -euo pipefail\ntouch \"$2\"\n"), 0o755))

	backupScript := filepath.Join("..", "..", "skills", "printing-press-import", "references", "import-backup.sh")
	out := runContractScript(t, backupScript, []string{
		"PRINTING_PRESS_HOME=" + pressHome,
		"HOME=" + home,
		"PATH=" + fakeBin + string(os.PathListSeparator) + os.Getenv("PATH"),
	}, apiSlug)

	assert.Contains(t, out, "/tmp/printing-press/"+apiSlug+"-")
	assert.NoDirExists(t, filepath.Join(home, "printing-press"))

	defaultBackupHome := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(defaultBackupHome, "printing-press", "library", apiSlug), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(defaultBackupHome, "printing-press", "library", apiSlug, "state.json"), []byte("{}\n"), 0o644))
	defaultFakeBin := t.TempDir()
	defaultFakeZip := filepath.Join(defaultFakeBin, "zip")
	require.NoError(t, os.WriteFile(defaultFakeZip, []byte("#!/usr/bin/env bash\nset -euo pipefail\ntouch \"$2\"\n"), 0o755))
	defaultOut := runContractScript(t, backupScript, []string{
		"PRINTING_PRESS_HOME=",
		"HOME=" + defaultBackupHome,
		"PATH=" + defaultFakeBin + string(os.PathListSeparator) + os.Getenv("PATH"),
	}, apiSlug)

	assert.Contains(t, defaultOut, "/tmp/printing-press/"+apiSlug+"-")
}

func TestPrintingPressSetupChecksSkipSnippetIsSelfContained(t *testing.T) {
	setupChecks := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "references", "setup-checks.md"))
	skipSnippet := substringBetween(t, setupChecks, "If the user picks **Skip**", "Prompt again only when")

	assert.Contains(t, skipSnippet, `PRESS_HOME="${PRINTING_PRESS_HOME:-$HOME/printing-press}"`)
	assert.Contains(t, skipSnippet, `> "$PRESS_HOME/.version-check"`)
	assert.NotContains(t, skipSnippet, `> "$HOME/printing-press/.version-check"`)
}

func TestPrintingPressSkillUsesRunRootStateFile(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))

	assert.Contains(t, skill, `STATE_FILE="$API_RUN_DIR/state.json"`)
	assert.NotContains(t, skill, `STATE_FILE="$PIPELINE_DIR/state.json"`)
	assert.Contains(t, skill, `"working_dir": "$CLI_WORK_DIR"`)
	assert.Contains(t, skill, `CANDIDATE_RUN_ID="$(date +%Y%m%d-%H%M%S)-$RUN_SUFFIX"`)
	assert.Contains(t, skill, `if mkdir "$CANDIDATE_RUN_DIR" 2>/dev/null; then`)
	assert.Contains(t, skill, "state file the source of truth for generate, dogfood acceptance, promote")
}

func TestPrintingPressSkillWarnsOnMultiSpecDirectories(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))
	block := substringBetween(t, skill, "#### Directory spec-source guard", "2. Check for prior research")

	assert.Contains(t, block, "If any resolved spec source is a local directory")
	assert.Contains(t, block, "do not silently pick the first")
	assert.Contains(t, block, `find "$SPEC_SOURCE_DIR" -type f`)
	assert.Contains(t, block, "When the filtered candidate list is empty")
	assert.Contains(t, block, "No OpenAPI/Swagger spec found under <directory>")
	assert.Contains(t, block, "Do not continue with the raw directory as the spec source")
	assert.Contains(t, block, "N OpenAPI/Swagger specs found under <directory>")
	assert.Contains(t, block, "`spec_candidates` is the sorted list")
	assert.Contains(t, block, "After the user confirms the selection")
	assert.Contains(t, block, "`selected_spec_paths` set to the list that will be generated")
	assert.Contains(t, block, "stop after printing the warning")
	assert.Contains(t, block, "one independent printed CLI per")
}

func TestPrintingPressSkillPreflightChecksGoToolchain(t *testing.T) {
	skillPath := filepath.Join("..", "..", "skills", "printing-press", "SKILL.md")
	full := readContractFile(t, skillPath)
	block := extractContractBlock(t, full)

	// The Go-toolchain presence check fires after the binary detection block
	// exits cleanly (binary found or PATH-augmented). It catches binary-present
	// + Go-absent and fails fast instead of crashing 5+ minutes later in the
	// post-generation `go mod tidy` quality gate.
	assert.Contains(t, block, `if ! command -v go >/dev/null 2>&1; then`)
	assert.Contains(t, block, `[setup-error] Go toolchain not found.`)
	assert.Contains(t, block, `https://go.dev/dl/`)
}

func TestSetupContractsRequireGoToolchain(t *testing.T) {
	t.Parallel()

	for _, skill := range goRequiredSetupSkills() {
		t.Run(skill.name, func(t *testing.T) {
			t.Parallel()

			output, err := runSkillSetupContract(t, skill, setupContractOptions{includeGo: false})

			require.Error(t, err, output)
			assert.Contains(t, output, "[setup-error] Go toolchain not found.")
		})
	}
}

func TestSetupContractsStayQuietInHealthyEnvironment(t *testing.T) {
	t.Parallel()

	for _, skill := range diskCheckedSetupSkills() {
		t.Run(skill.name, func(t *testing.T) {
			t.Parallel()

			output, err := runSkillSetupContract(t, skill, setupContractOptions{
				includeGo:       true,
				goInstalled:     "1.26.12",
				goBinary:        "1.26.12",
				diskAvailableKB: "4194304",
			})

			require.NoError(t, err, output)
			assert.NotContains(t, output, "[setup-error]")
			assert.NotContains(t, output, "[go-toolchain-old]")
			assert.NotContains(t, output, "[low-disk]")
		})
	}
}

func TestSetupContractsWarnOnOldGoToolchain(t *testing.T) {
	t.Parallel()

	for _, skill := range goCurrencySetupSkills() {
		t.Run(skill.name, func(t *testing.T) {
			t.Parallel()

			output, err := runSkillSetupContract(t, skill, setupContractOptions{
				includeGo:       true,
				goInstalled:     "1.25.0",
				goBinary:        "1.26.12",
				diskAvailableKB: "4194304",
			})

			require.NoError(t, err, output)
			assert.Contains(t, output, "[go-toolchain-old]")
			assert.Contains(t, output, "PRESS_GO_INSTALLED=1.25.0")
			assert.Contains(t, output, "PRESS_GO_REQUIRED=1.26.12")
		})
	}
}

func TestSetupContractsBlockOldGoWhenToolchainLocal(t *testing.T) {
	t.Parallel()

	for _, skill := range goCurrencySetupSkills() {
		t.Run(skill.name, func(t *testing.T) {
			t.Parallel()

			output, err := runSkillSetupContract(t, skill, setupContractOptions{
				includeGo:       true,
				goInstalled:     "1.25.0",
				goBinary:        "1.26.12",
				goToolchain:     "local",
				diskAvailableKB: "4194304",
			})

			require.Error(t, err, output)
			assert.Contains(t, output, "[setup-error] Go 1.26.12 or newer is required")
			assert.NotContains(t, output, "[go-toolchain-old]")
		})
	}
}

func TestSetupContractsWarnOnLowDisk(t *testing.T) {
	t.Parallel()

	for _, skill := range diskCheckedSetupSkills() {
		t.Run(skill.name, func(t *testing.T) {
			t.Parallel()

			output, err := runSkillSetupContract(t, skill, setupContractOptions{
				includeGo:       true,
				goInstalled:     "1.26.12",
				goBinary:        "1.26.12",
				diskAvailableKB: "1048576",
			})

			require.NoError(t, err, output)
			assert.Contains(t, output, "[low-disk]")
			assert.Contains(t, output, "PRESS_DISK_AVAIL_KB=1048576")
			assert.Contains(t, output, "PRESS_DISK_WARN_KB=3145728")
		})
	}
}

func TestSetupContractsBlockCriticallyLowDisk(t *testing.T) {
	t.Parallel()

	for _, skill := range diskCheckedSetupSkills() {
		t.Run(skill.name, func(t *testing.T) {
			t.Parallel()

			output, err := runSkillSetupContract(t, skill, setupContractOptions{
				includeGo:       true,
				goInstalled:     "1.26.12",
				goBinary:        "1.26.12",
				diskAvailableKB: "1024",
			})

			require.Error(t, err, output)
			assert.Contains(t, output, "[setup-error] Critically low disk space")
			assert.Contains(t, output, "PRESS_DISK_AVAIL_KB=1024")
			assert.Contains(t, output, "PRESS_DISK_FAIL_KB=524288")
		})
	}
}

func TestPrintingPressSkillPreflightSmokeTestsGoStdlib(t *testing.T) {
	skillPath := filepath.Join("..", "..", "skills", "printing-press", "SKILL.md")
	full := readContractFile(t, skillPath)
	block := extractContractBlock(t, full)

	smokeBlock := substringBetween(t, block, `_go_smoke_root=`, `# Resolve and emit the absolute path`)

	assert.Contains(t, smokeBlock, `$HOME/.printing-press-smoke`)
	assert.Contains(t, smokeBlock, `mktemp -d "$_go_smoke_root/stdlib.XXXXXX"`)
	assert.Contains(t, smokeBlock, `GOFLAGS= GOWORK=off go run .`)
	assert.Contains(t, smokeBlock, `"fmt"`)
	assert.Contains(t, smokeBlock, `"io"`)
	assert.Contains(t, smokeBlock, `"net/http"`)
	assert.Contains(t, smokeBlock, `"encoding/json"`)
	assert.Contains(t, smokeBlock, `"regexp"`)
	assert.Contains(t, smokeBlock, `"context"`)
	assert.Contains(t, smokeBlock, `[setup-error] Go std library is incomplete (truncated or corrupted install).`)
	assert.Contains(t, smokeBlock, `Reinstall Go from https://go.dev/dl/`)
	assert.Contains(t, smokeBlock, `rm -rf "$_go_smoke_dir"`)
	assert.NotContains(t, smokeBlock, `${TMPDIR`)
	assert.NotContains(t, smokeBlock, `/tmp`)
}

func TestPrintingPressSkillDistinguishesBearerFromRawAPIKey(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))
	block := substringBetween(t, skill, "### Pre-Generation Auth Enrichment", "**Why enrich before generation")

	assert.Contains(t, block, "choose the security scheme by wire format")
	assert.Contains(t, block, "Authorization: Bearer <token>")
	assert.Contains(t, block, "model it as `http` bearer")
	assert.Contains(t, block, "no scheme prefix")
	assert.Contains(t, block, "model it")
	assert.Contains(t, block, "as `apiKey`")
	assert.Contains(t, block, "Do not")
	assert.Contains(t, block, "switch to `apiKey` just to attach the richer metadata.")
	assert.Contains(t, block, "type: http")
	assert.Contains(t, block, "scheme: bearer")
	assert.Contains(t, block, "bearerFormat: xoxp")
	assert.Contains(t, block, "rawHeaderKey:")
	assert.Contains(t, block, "name: X-API-Key")
}

func TestSkillsProhibitProposalFallbackForRequestedArtifacts(t *testing.T) {
	collapse := func(s string) string {
		return strings.Join(strings.Fields(s), " ")
	}

	agents := collapse(readContractFile(t, filepath.Join("..", "..", "AGENTS.md")))
	agentsBlock := substringBetween(t, agents, "## PR intent: implementation, publish, or proposal", "## Automated code review with Greptile")
	assert.Contains(t, agentsBlock, "A request to generate, fix, or implement means produce the requested artifact, not a docs-only, plan, proposal, or spec PR.")
	assert.Contains(t, agentsBlock, "Do not substitute one PR shape for another")
	assert.Contains(t, agentsBlock, "When implementation or generation is blocked, report the exact blocker and stop.")
	assert.Contains(t, agentsBlock, "Do not open a docs-only, plan, proposal, or spec PR here or in `printing-press-library` unless the user explicitly requested that shape")

	publish := collapse(readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-publish", "SKILL.md")))
	publishBlock := substringBetween(t, publish, "## PR shape guard", "## Direct User Invocation Required")
	assert.Contains(t, publishBlock, "This skill opens only a generated CLI publish PR or, with `--blocked-api-journal`, a `blocked-apis.json` journal PR.")
	assert.Contains(t, publishBlock, "It never opens a docs-only, plan, proposal, or spec PR as a substitute for a CLI that is not ready to publish.")
	assert.Contains(t, publishBlock, "If generation, validation, or live testing is blocked, report the exact blocker and stop.")

	printingPress := collapse(readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md")))
	holdBlock := substringBetween(t, printingPress, "### Hold-path menu", "#### If \"Run retro\"")
	assert.Contains(t, holdBlock, "A hold is not permission to change PR shape.")
	assert.Contains(t, holdBlock, "Do not substitute a docs-only, plan, proposal, or spec PR for the requested generated CLI.")
	assert.Contains(t, holdBlock, "The only public-library PR this menu may lead to is the explicit `blocked-apis.json` journal option")
}

func TestRetroIssueTaxonomyAndRelationshipContracts(t *testing.T) {
	t.Parallel()

	agents := readContractFile(t, filepath.Join("..", "..", "AGENTS.md"))
	ownershipEnd := strings.Index(agents, "## Commit Style")
	taxonomyStart := strings.Index(agents, "## Issue Taxonomy and Relationships")
	require.GreaterOrEqual(t, taxonomyStart, 0, "AGENTS.md must define the issue taxonomy")
	require.Greater(t, taxonomyStart, strings.Index(agents, "## Issue Work Ownership"))
	require.Less(t, taxonomyStart, ownershipEnd, "taxonomy must immediately follow Issue Work Ownership")
	taxonomy := substringBetween(t, agents, "## Issue Taxonomy and Relationships", "## Commit Style")
	assert.Contains(t, taxonomy, "exactly one `priority:P1|P2`")
	assert.Contains(t, taxonomy, "`priority:P1` means the printed CLI is broken or unsafe")
	assert.Contains(t, taxonomy, "`priority:P2` means a real generalizing defect exists but the printed CLI still works")
	assert.Contains(t, taxonomy, "Do not keep P3 as a backlog rank")
	assert.Contains(t, taxonomy, "exactly one real issue type (`bug` or `enhancement`)")
	assert.Contains(t, taxonomy, "exactly one primary `comp:<slug>`")
	assert.Contains(t, taxonomy, "`source:retro` is optional provenance")
	assert.Contains(t, taxonomy, "`surface:cli`, `surface:auth`, `surface:sync`, `surface:store`, `surface:mcp`, `surface:docs`, `surface:verify`, `surface:sniff`, and `surface:publish`")
	assert.Contains(t, taxonomy, "normally apply one, and never more than two")
	assert.Contains(t, taxonomy, "Components identify ownership; surfaces identify affected behavior")
	assert.Contains(t, taxonomy, "Routing outcomes `duplicate`, `invalid`, `wontfix`, and `question`")
	assert.Contains(t, taxonomy, "`documentation` and `good first issue` are overlays")
	assert.Contains(t, taxonomy, "PR-only, outside the issue taxonomy")
	assert.Contains(t, taxonomy, "native `blocked-by`/`blocking` relationship")
	assert.Contains(t, taxonomy, "ordinary related-area or prior-retro references remain prose links")
	assert.Contains(t, taxonomy, "`pp-fix-batch` queue derives readiness")
	assert.NotContains(t, taxonomy, "ready-to-merge")
	assert.NotContains(t, taxonomy, "queued")
	assert.NotContains(t, taxonomy, "dequeued")
	assert.NotContains(t, taxonomy, "ready-for-maintainer")
	assert.Contains(t, agents[:taxonomyStart], "classify findings as systemic")
	assert.NotContains(t, agents[:taxonomyStart], "label findings as systemic")

	claude := strings.TrimSpace(readContractFile(t, filepath.Join("..", "..", "CLAUDE.md")))
	assert.Equal(t, "@AGENTS.md", claude, "CLAUDE.md must import AGENTS.md instead of duplicating the contract")

	retroSkill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-retro", "SKILL.md"))
	typeMapping := substringBetween(t, retroSkill, "### Actionable issue type mapping", "**4. Where in the Printing Press does this originate?**")
	for _, category := range []string{
		"| Bug | `bug` |",
		"| Scorer bug | `bug` |",
		"| Assumption mismatch | `bug` |",
		"| Default gap | `bug` |",
		"| Template gap | `enhancement` |",
		"| Recurring friction | `enhancement` |",
		"| Missing scaffolding | `enhancement` |",
		"| Discovered optimization | `enhancement` |",
		"| Skill instruction gap | `enhancement` |",
	} {
		assert.Contains(t, typeMapping, category)
	}
	assert.Contains(t, typeMapping, "`bug` wins")
	assert.Contains(t, retroSkill, "source:retro")
	assert.Contains(t, retroSkill, "native `blocked-by`/`blocking` relationships")
	assert.NotContains(t, retroSkill, "Each new issue carries `retro`,")

	issueTemplate := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-retro", "references", "issue-template.md"))
	labelBlock := substringBetween(t, issueTemplate, "## Step 1: Ensure labels exist", "## Step 2: Sort work units")
	assert.Contains(t, labelBlock, "all 10 canonical labels")
	assert.Contains(t, labelBlock, `"bug" "enhancement" "source:retro"`)
	assert.Contains(t, labelBlock, `ensure_label "source:retro"`)
	assert.NotContains(t, labelBlock, `ensure_label "retro"`)
	assert.Contains(t, labelBlock, `ensure_label "priority:P1" "b60205" "Broken or unsafe printed CLI"`)
	assert.Contains(t, labelBlock, `ensure_label "priority:P2" "d93f0b" "Current generalizing defect; printed CLI still works"`)
	assert.NotContains(t, labelBlock, `ensure_label "priority:P3"`)
	assert.Contains(t, labelBlock, `ensure_label "source:retro" "c59c0f" "Issue produced by /printing-press-retro; systemic Printing Press finding"`)
	assert.Contains(t, labelBlock, "RETRO_PROVENANCE_LABEL=\"source:retro\"")
	assert.Contains(t, labelBlock, "RETRO_PROVENANCE_LABEL=\"retro\"")

	dedupBlock := substringBetween(t, issueTemplate, "### Fetch open retro issues", "### Classify each WU against the candidate set")
	assert.Contains(t, dedupBlock, "--label source:retro")
	assert.Contains(t, dedupBlock, "--label retro")
	assert.Contains(t, dedupBlock, "unique_by(.number)")

	createBlock := substringBetween(t, issueTemplate, "### Parallel execution", "# Cleanup is conditional on scrub-failed WUs.")
	assert.Contains(t, createBlock, `--label "$RETRO_PROVENANCE_LABEL"`)
	assert.Contains(t, createBlock, `--label "$WU_TYPE_LABEL"`)
	assert.NotContains(t, createBlock, "--label retro")
	assert.Contains(t, createBlock, "--remove-label bug")
	assert.Contains(t, createBlock, "--remove-label enhancement")
	assert.Contains(t, createBlock, "--add-blocked-by")
	assert.Contains(t, createBlock, "Related-area references")
	assert.Contains(t, createBlock, "declare -A OUTCOME_ISSUE_NUM_BY_WU_ID SORTED_WU_ID_SEEN")
	assert.Contains(t, createBlock, "extract_wu_id")
	assert.Contains(t, issueTemplate, "never sort a work-unit array and an ID array independently")
	assert.NotContains(t, createBlock, "SORTED_WU_IDS")
	assert.Contains(t, createBlock, "WU-2|wu:WU-1")
	assert.Contains(t, createBlock, "OUTCOME_ISSUE_NUM_BY_WU_ID[$dependent_id]")
	assert.Contains(t, createBlock, "OUTCOME_ISSUE_NUM_BY_WU_ID[$prerequisite_id]")
	assert.Contains(t, createBlock, "remains correct when a P1 WU-2 sorts before a P2 WU-1")
	assert.NotContains(t, createBlock, "dependent_wu_index|wu:<prerequisite_wu_index>")
	assert.NotContains(t, createBlock, "OUTCOME_ISSUE_NUM[$")
	assert.Contains(t, issueTemplate, "Apply labels: $RETRO_PROVENANCE_LABEL, bug or enhancement")
	assert.Contains(t, issueTemplate, "Each record retains its own `Stable ID: WU-N` field")
	assert.Contains(t, issueTemplate, "Dependency edges use the stable ID extracted from each sorted record")
}

func TestRetroDependencyStableIDsSurvivePriorityReorder(t *testing.T) {
	// WU-2 was originally second, but its P1 priority sorts it before WU-1.
	sortedWUIds := []string{"WU-2", "WU-1"}
	issueNumbersByWUId := map[string]string{
		"WU-2": "202",
		"WU-1": "201",
	}

	edgeParts := strings.SplitN("WU-2|wu:WU-1", "|", 2)
	dependentID := edgeParts[0]
	prerequisiteID := strings.TrimPrefix(edgeParts[1], "wu:")

	assert.Equal(t, "WU-2", sortedWUIds[0])
	assert.Equal(t, "202", issueNumbersByWUId[dependentID])
	assert.Equal(t, "201", issueNumbersByWUId[prerequisiteID])
	assert.NotEqual(t, issueNumbersByWUId[dependentID], issueNumbersByWUId[prerequisiteID])
}

func TestPrintingPressSkillRunERequiredInputContract(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))
	template := substringBetween(t, skill, "#### Verify-friendly RunE template", "If the command reads a file or directory")
	starters := substringBetween(t, skill, "**Starter templates for novel commands.**", "For flat-only resources")

	assert.Contains(t, template, "if len(args) == 0 && cmd.Flags().NFlag() == 0 {")
	assert.Regexp(t, regexp.MustCompile(`if len\(args\) == 0 && cmd\.Flags\(\)\.NFlag\(\) == 0 \{\s+return cmd\.Help\(\)\s+\}`), template)
	assert.Contains(t, template, "if dryRunOK(flags) {")
	assert.Regexp(t, regexp.MustCompile(`if dryRunOK\(flags\) \{\s+return writeDryRun\(cmd\.OutOrStdout\(\), flags, "<command name>"\)\s+\}`), template)
	assert.NotRegexp(t, regexp.MustCompile(`if dryRunOK\(flags\) \{\s+return nil\s+\}`), template)
	assert.Contains(t, template, "Never `return nil` from this branch")
	assert.Contains(t, template, "novel_feature_command.go.tmpl")
	assert.Contains(t, template, "_ = cmd.Usage()")
	assert.Contains(t, template, `return usageErr(fmt.Errorf("<flag-or-arg> is required"))`)
	assert.Contains(t, template, "Do not collapse the first and third branches")
	assert.Contains(t, template, "Multi-positional commands (N >= 2 required args) must use a two-check shape")
	assert.Contains(t, template, "if len(args) < N {")
	assert.Contains(t, template, `return usageErr(fmt.Errorf("missing required positional argument"))`)
	// The multi-positional block specifically must print usage before the
	// error (the bare Contains for "_ = cmd.Usage()" above is satisfied by the
	// single-positional block, so scope this assertion to the new branch).
	assert.Regexp(t, regexp.MustCompile(`if len\(args\) < N \{\s+_ = cmd\.Usage\(\)\s+return usageErr\(fmt\.Errorf\("missing required positional argument"\)\)`), template,
		"multi-positional block must call cmd.Usage() before returning the usage error")

	multi := substringBetween(t, template, "Multi-positional commands (N >= 2 required args)", "Do not collapse")
	dryIdx := strings.Index(multi, "if dryRunOK(flags) {")
	posIdx := strings.Index(multi, "if len(args) < N {")
	require.GreaterOrEqual(t, dryIdx, 0, "multi-positional template must include a dryRunOK short-circuit")
	require.GreaterOrEqual(t, posIdx, 0, "multi-positional template must include the positional gate")
	assert.Less(t, dryIdx, posIdx, "dry-run short-circuit must precede the positional gate so <cmd> --dry-run works without positionals")
	assert.Contains(t, multi, `return writeDryRun(cmd.OutOrStdout(), flags, "<command name>")`)
	assert.Contains(t, multi, "before the `len(args) < N` gate")
	assert.NotContains(t, multi, "after the `len(args) < N` gate")

	assert.Equal(t, 3, strings.Count(starters, "if len(args) == 0 && cmd.Flags().NFlag() == 0 {"))
	assert.Equal(t, 3, strings.Count(starters, "return cmd.Help()"))
	assert.Equal(t, 3, strings.Count(starters, "if dryRunOK(flags) {"))
	assert.Equal(t, 3, strings.Count(starters, `return writeDryRun(cmd.OutOrStdout(), flags, "<command name>")`))
	assert.NotContains(t, starters, "if dryRunOK(flags) {\n\t\treturn nil\n")
	assert.Equal(t, 3, strings.Count(starters, "ctx, cancel := boundCtx(cmd.Context(), flags)"))
	assert.Equal(t, 3, strings.Count(starters, "defer cancel()"))
	assert.Equal(t, 3, strings.Count(starters, "_ = cmd.Usage()"))
	assert.Equal(t, 3, strings.Count(starters, `return usageErr(fmt.Errorf("<flag-or-arg> is required"))`))
	assert.Contains(t, starters, "**RunE skeleton — parallel-fetch aggregation shape**")
	assert.Contains(t, starters, "successfulItems = append(successfulItems, entry)")
	assert.Contains(t, starters, "Items:         successfulItems")
	assert.Contains(t, starters, `json tag: `+"`json:\"fetch_failures,omitempty\"`")
	assert.Contains(t, starters, "averages computed over the remaining %d items")
	assert.Contains(t, starters, "partial results: %d of %d fetches failed; average computed over %d items")
}

func TestPrintingPressSkillRequiresPerCommandTimeoutBoundary(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))
	checklist := substringBetween(t, skill, "### Agent Build Checklist (per command)", "#### Verify-friendly RunE template")
	helpers := substringBetween(t, skill, "**Helpers already emitted by the generator.**", "```go")
	review := substringBetween(t, skill, "## 17-local-code-review (Phase 4.95: Local Code Review)", "**Tool selection")

	assert.Contains(t, checklist, "11. **Per-command timeout boundary**")
	assert.Contains(t, checklist, "boundCtx(cmd.Context(), flags)")
	assert.Contains(t, checklist, "Generated endpoint commands already pass `flags.timeout` into `client.New`")
	assert.Contains(t, helpers, "`boundCtx(parent context.Context, flags *rootFlags) (context.Context, context.CancelFunc)`")
	assert.Contains(t, review, "**Native timeout-boundary check.**")
	assert.Contains(t, review, "Files that only use `flags.newClient()` / generated `internal/client`")
}

func TestPrintingPressSkillRoutesNovelFeatureDescriptionFixesThroughResearchJSON(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))
	skillReview := substringBetween(t, skill, "## 14-agentic-skill-review (Phase 4.8: Agentic SKILL Review)", "## 15-readme-skill-agents-correctness-audit (Phase 4.9: README/SKILL/AGENTS Correctness Audit)")
	docsReview := substringBetween(t, skill, "## 15-readme-skill-agents-correctness-audit (Phase 4.9: README/SKILL/AGENTS Correctness Audit)", "## 16-agentic-output-review (Phase 4.85: Agentic Output Review)")
	codeReview := substringUntilNextHeader(t, skill, "## 17-local-code-review (Phase 4.95: Local Code Review)", "##")

	for name, block := range map[string]string{
		"skill review": skillReview,
		"docs review":  docsReview,
		"code review":  codeReview,
	} {
		t.Run(name, func(t *testing.T) {
			assert.Contains(t, block, "research.json")
			assert.Contains(t, block, "novel_features[].description")
			assert.Contains(t, block, "novel_features[].narrative")
			assert.Contains(t, block, "novel_features_built")
			assert.Contains(t, block, `README "Unique Features"`)
			assert.Contains(t, block, `SKILL "Unique Capabilities"`)
			assert.Contains(t, block, "internal/cli/root.go")
			assert.Contains(t, block, "internal/cli/which.go")
			assert.Contains(t, block, "internal/mcp/tools.go")
			assert.Contains(t, block, ".printing-press.json")
		})
	}

	assert.Contains(t, skillReview, "Do not patch only\nREADME.md or SKILL.md")
	assert.Contains(t, docsReview, "Do not patch only\nREADME.md, SKILL.md, or AGENTS.md")
	assert.Contains(t, codeReview, "do not patch those files directly")
}

func TestPrintingPressSkillRequiresScanAndFilterCaps(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))
	block := substringBetween(t, skill, "13. **Scan-and-filter caps**", "#### Verify-friendly RunE template")

	assert.Contains(t, block, `"list, filter locally, fan out to detail"`)
	assert.Contains(t, block, "**`--max-scan-pages int`**")
	assert.Contains(t, block, "**`scanned_<unit>` in the JSON envelope**")
	assert.Contains(t, block, "**`note` in zero-match JSON output**")
	assert.Contains(t, block, "**Clear separation between output and scan caps**")
	assert.Contains(t, block, "`--limit` controls how")
	assert.Contains(t, block, "`--max-scan-pages` controls how")
	assert.Contains(t, block, "cliutil.IsDogfoodEnv()")
	assert.Contains(t, block, "raise --max-scan-pages to widen the search")
}

func TestAgentBrowserInstallRequiresPostInstallSetup(t *testing.T) {
	setup := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "references", "setup-checks.md"))
	capture := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "references", "browser-sniff-capture.md"))

	tests := []struct {
		name    string
		content string
	}{
		{name: "setup-checks", content: setup},
		{name: "browser-sniff-capture", content: capture},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Contains(t, tt.content, "! agent-browser install")
			assert.Contains(t, tt.content, "The leading `!` is intentional")
			assert.Contains(t, tt.content, "Do not treat `command -v agent-browser` alone as a complete install")
		})
	}

	assert.Contains(t, setup, "Only do this post-install step when this section just installed `agent-browser`; if `PRESS_AGENT_BROWSER_MISSING=false`, skip redundant setup for the already-present binary.")
	assert.Contains(t, setup, "If the user declines the manual step, it fails, or completion is unclear, do not run it through the agent shell")
	assert.Contains(t, setup, "If `PRESS_AGENT_BROWSER_MISSING=false`, do not require post-install confirmation for the already-installed binary.")
	assert.Contains(t, setup, "if a later browser-sniff step reports missing browser binaries, surface `! agent-browser install` then")

	assert.Contains(t, capture, "If the user declines the manual step or completion is unclear, do not run it yourself; fall back to manual HAR.")
	assert.Contains(t, capture, "do not let a second detection pass select the half-installed binary")
	assert.Contains(t, capture, "If a pre-existing agent-browser later reports missing browser binaries, surface `! agent-browser install`")
}

func TestBrowserSniffEscalates200ChallengeShells(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))
	capture := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "references", "browser-sniff-capture.md"))

	assert.Contains(t, skill, "HTTP `200` but only a content-less shell, interstitial, or deterministic-size truncation")
	assert.Contains(t, skill, "Do not conclude `IP-blocked`, `rate-limited`, or `wait it out`")
	assert.Contains(t, skill, "Use chrome-MCP to understand the wall")

	assert.Contains(t, capture, "HTTP `200` responses that only contain a content-less shell, interstitial, deterministic-size truncation")
	assert.Contains(t, capture, "Do not treat a 200-served shell as evidence for `IP-blocked`, `rate-limited`, or `wait it out`")
	assert.Contains(t, capture, "HTTP 200 challenge shells or truncations")
}

func TestBrowserSniffManualHARGuidesReliableBodyCapture(t *testing.T) {
	capture := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "references", "browser-sniff-capture.md"))

	assert.Contains(t, capture, "Chrome can export page responses from disk cache as `206` partial-content entries with empty `response.content.text`")
	assert.Contains(t, capture, "check **Disable cache**, then hard-reload each page while DevTools stays open before exporting the HAR")
	assert.Contains(t, capture, "ask for a Firefox HAR export instead")
	assert.Contains(t, capture, "Hard-reload each page, then reproduce the user flow")
}

func TestPrintingPressSkillUsesRunstateForBuilds(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))

	// Phase 2-5 should use $CLI_WORK_DIR, not $PRESS_LIBRARY/<api>-pp-cli for --output.
	assert.Contains(t, skill, `CLI_WORK_DIR="$API_RUN_DIR/working/<api>-pp-cli"`)
	assert.Contains(t, skill, `--output "$CLI_WORK_DIR"`)
	assert.NotContains(t, skill, `--output "$PRESS_LIBRARY/<api>-pp-cli"`)

	// Lock acquire should appear before generation.
	assert.Contains(t, skill, `cli-printing-press lock acquire --cli <api>-pp-cli --scope "$PRESS_SCOPE"`)

	// Lock promote should use the preflight-selected binary, not PATH.
	assert.Contains(t, skill, `"$PRINTING_PRESS_BIN" lock promote --cli <api>-pp-cli --dir "$CLI_WORK_DIR"`)

	// Phase 6 should still reference $PRESS_LIBRARY (reads from promoted location, slug-keyed).
	assert.Contains(t, skill, `$PRESS_LIBRARY/<api>`)
}

func TestPrintingPressSkillPolishRetryUsesPromotionGates(t *testing.T) {
	t.Parallel()

	steps := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "phases", "21-next-steps.md"))
	// An inline swap anywhere in this phase bypasses the reprint dry run.
	assert.NotContains(t, steps, "lock promote ")
	retry := substringBetween(t, steps, `#### If "Polish to retry"`, `#### If "Add to blocked-API journal"`)
	gates := substringBetween(t, retry, `"$PRINTING_PRESS_BIN" lock acquire --cli <api>-pp-cli --scope "$PRESS_SCOPE"`, `--next "20-promote-and-archive"`)
	assert.Contains(t, gates, "18-dogfood-testing.md")
	assert.Contains(t, gates, "phase5-acceptance.json")
	assert.Contains(t, gates, "phase5-skip.json")
	assert.Contains(t, gates, "lock status --cli <api>-pp-cli --json")
	assert.Contains(t, retry, `--evidence "$RETRY_PROOF"`)
}

func TestPrintingPressSkillReprintPromoteRoutingHandlesRebuiltNovels(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))
	reprint := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-reprint", "SKILL.md"))

	promote := substringBetween(t, skill, "### Promote to Library", "`ship-with-gaps` is promoted")

	assert.Contains(t, promote, "Before choosing Path B for `NOVEL_COUNT > 0`, distinguish preservation")
	assert.Contains(t, promote, "creator attribution is guarded in two places")
	assert.Contains(t, promote, "restores the library creator, prepends the staged creator as contributor")
	assert.Contains(t, promote, "must never silently replace the library creator with the operator's git identity")
	assert.Contains(t, promote, "from-scratch reprint whose fresh tree reimplements all prior novels")
	assert.Contains(t, promote, "REGEN_DRY_RUN_REPORT=\"$PROOFS_DIR/regen-merge-dry-run-report.json\"")
	assert.Contains(t, promote, "regen-merge dry-run failed; see $REGEN_DRY_RUN_REPORT")
	assert.Contains(t, promote, `DRY_RUN_BLOCKERS=$(jq '[.files[]? | select(.verdict == "NOVEL"`)
	assert.Contains(t, promote, `or .verdict == "NOVEL-COLLISION")] | length' "$REGEN_DRY_RUN_REPORT")`)
	assert.Contains(t, promote, `MISSING_REFERENTS=$(jq '[.lost_registrations[]?`)
	assert.Contains(t, promote, `select((.skipped_for_missing_referent // []) | length > 0)] | length'`)
	assert.Contains(t, promote, "Treat")
	assert.Contains(t, promote, "generated-file `TEMPLATED-BODY-DRIFT`, `TEMPLATED-VALUE-DRIFT`, and stale")
	assert.Contains(t, promote, "templated-helper `TEMPLATED-WITH-ADDITIONS` as expected overwrite noise")
	assert.Contains(t, promote, "any prior novel file still reports `NOVEL`")
	assert.Contains(t, promote, "any file reports `NOVEL-COLLISION`")
	assert.Contains(t, promote, "`lost_registrations[].skipped_for_missing_referent` is non-empty")
	assert.Contains(t, promote, "A false Path A clobbers hand work; a")
	assert.Contains(t, promote, "false Path B only asks for review")

	assert.Contains(t, reprint, "Phase 5.6 first\ndry-runs `\"$PRINTING_PRESS_BIN\" regen-merge")
	assert.Contains(t, reprint, "fresh tree contains all prior novel work")
	assert.Contains(t, reprint, "genuine `NOVEL-COLLISION` / missing-referent cases halt")
	assert.Contains(t, reprint, "preserve the existing\nlibrary manifest's permanent `creator`")
	assert.Contains(t, reprint, "Do not repair this by hand-editing")
}

func TestPrintingPressSkillSetsPublicLibraryCategoryBeforeGenerate(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))
	block := substringBetween(t, skill, "### Pre-Generation Category Enrichment", "### Pre-Generation Auth Enrichment")
	generateBlocks := substringBetween(t, skill, "OpenAPI / internal YAML:", "GraphQL-only APIs:")

	assert.Contains(t, block, "public-library category enum")
	assert.Contains(t, block, "set the spec's top-level `category` before")
	assert.Contains(t, block, "before the final `generate` invocation")
	assert.Contains(t, block, "`--category <public-library-category>`")
	assert.Contains(t, block, "verify-skill canonical-sections")
	assert.GreaterOrEqual(t, strings.Count(generateBlocks, "--category <public-library-category>"), 7)
}

func TestPrintingPressSkillRecordsResearchedHomepage(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))
	block := substringBetween(t, skill, "**Homepage rule**", "**Narrative rules**")

	assert.Contains(t, skill, "- Homepage:")
	assert.Contains(t, skill, `"homepage": "<https URL of the product's public website, omit when unconfirmed>"`)
	assert.Contains(t, block, "Omit `homepage`")
	assert.Contains(t, block, "API host")
	assert.Contains(t, block, "not the docs site")
	assert.Contains(t, block, "never overwrites")
}

func TestPrintingPressSkillRecordsResearchedDataSources(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))
	block := substringBetween(t, skill, "**Data sources rule**", "**Narrative rules**")

	assert.Contains(t, skill, "- Data sources:")
	assert.Contains(t, skill, `"data_sources": [`)
	assert.Contains(t, block, "Omit `data_sources`")
	assert.Contains(t, block, "booking")
	assert.Contains(t, block, "12")
	assert.Contains(t, block, "`sources/`")
	assert.Contains(t, block, "never overwrites")
}

func TestPrintingPressSkillExamplesUseCurrentCLINaming(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))

	assert.Contains(t, skill, "/printing-press emboss notion")
	assert.NotContains(t, skill, "/printing-press emboss notion-cli")
	assert.Contains(t, skill, "discord-pp-cli/internal/store/store.go")
	assert.NotContains(t, skill, "discord-cli/internal/store/store.go")
	assert.Contains(t, skill, "linear-pp-cli stale --days 30 --team ENG")
	assert.NotContains(t, skill, "linear-cli stale --days 30 --team ENG")
	assert.Contains(t, skill, "github.com/mvanhorn/discord-pp-cli")
	assert.NotContains(t, skill, "github.com/mvanhorn/discord-cli")
}

func TestPublishSkillTracksCanonicalUpstreamAndOverwriteFlow(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-publish", "SKILL.md"))

	assert.Contains(t, skill, "git remote add upstream")
	assert.Contains(t, skill, "mvanhorn/printing-press-library")
	assert.Contains(t, skill, "git fetch --filter=blob:none --depth 1 upstream")
	assert.Contains(t, skill, "git fetch --filter=blob:none --depth 1 origin")
	assert.Contains(t, skill, "git reset --hard upstream/main")
	assert.Contains(t, skill, "git push --force-with-lease")

	subsequentStart := strings.Index(skill, "### Subsequent publishes")
	require.NotEqual(t, -1, subsequentStart)
	subsequentBlock := skill[subsequentStart:]
	assert.Contains(t, subsequentBlock, "sparse-checkout set tools cli-skills library/<category>")
}

func TestPublishSkillSkipsCliSkillsMirrorRegen(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-publish", "SKILL.md"))

	assert.Contains(t, skill, "Do not\nedit `registry.json`, README catalog cells, or `cli-skills/pp-<api-slug>/SKILL.md`")
	// Post mvanhorn/printing-press-library#659, the library's verify
	// workflow replaced the Guard + auto-fix + fork-only drift trio
	// with a single `Fail on changes to generated artifacts` check.
	// The publish skill must reference the current gate name so an
	// agent reading it knows what failure to expect, and must still
	// tell the agent not to regenerate or commit either generated
	// file (cli-skills/pp-*/SKILL.md or registry.json) — the library
	// no longer has an in-PR auto-fix path for either.
	assert.Contains(t, skill, "Fail on changes to generated artifacts")
	assert.Contains(t, skill, "Do NOT regenerate or commit `cli-skills/pp-<api-slug>/SKILL.md` or")
	assert.Contains(t, skill, "git clean -fdq library/")
	assert.Contains(t, skill, "git add -A library/")
	assert.Contains(t, skill, `git add -f "library/<category>/<api-slug>/"`)
	assert.Contains(t, skill, "publish package removes `.printing-press-live-check-*` directories and")
	assert.Contains(t, skill, "compiled executables at any depth")
	assert.Contains(t, skill, "UNEXPECTED_STAGED")
	assert.Contains(t, skill, `git commit -m "feat(<api-slug>): add <api-slug>"`)
	assert.NotContains(t, skill, `git add -f "library/<category>/<api-slug>/cmd/<api-slug>-pp-mcp/"`)
	assert.NotContains(t, skill, "git add library/ cli-skills/")
	assert.NotContains(t, skill, "git add library/ cli-skills/ registry.json")
	assert.NotContains(t, skill, "REGISTRY_HAS_ENTRY")
	assert.NotContains(t, skill, "seed one registry")
	assert.NotContains(t, skill, "go run ./tools/generate-skills/main.go")

	copyIntoLibrary := strings.Index(skill, `cp -R "$STAGED_CLI_DIR/." "$PUBLISH_SWAP_DIR/"`)
	require.NotEqual(t, -1, copyIntoLibrary)
	assert.Contains(t, skill, `trap 'rm -rf "$RELEASE_LEDGER_TMP" "$PUBLISH_SWAP_DIR"' EXIT`)
	assert.Contains(t, skill, `mv "$PUBLISH_SWAP_DIR" "$DEST_CLI_DIR"`)
	assert.Contains(t, skill, "New CLIs omit .printing-press-release.json")
	assert.Contains(t, skill, "dogfood-results.json")
	assert.Contains(t, skill, "workflow-verify-report.json")
	assert.Contains(t, skill, `for LEDGER_FILE in CHANGELOG.md .printing-press-release.json dogfood-results.json workflow-verify-report.json; do`)
	assert.NotContains(t, skill, "New CLIs keep the blank skeletons")
}

func TestPublishSkillReadsBaseDirDriftBeforeCopy(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-publish", "SKILL.md"))
	drift := strings.Index(skill, "base_dir_drift")
	copyIntoLibrary := strings.Index(skill, `cp -R "$STAGED_CLI_DIR/." "$PUBLISH_SWAP_DIR/"`)
	require.NotEqual(t, -1, drift)
	require.NotEqual(t, -1, copyIntoLibrary)
	assert.Less(t, drift, copyIntoLibrary, "operators must see catalog drift before the staged tree replaces the library entry")
	assert.Contains(t, skill, "Read that list before the copy below")
}

func TestPublishSkillReconcilesRuntimeVersionLayoutForReprints(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-publish", "SKILL.md"))

	copyIntoLibrary := strings.Index(skill, `mv "$PUBLISH_SWAP_DIR" "$DEST_CLI_DIR"`)
	require.NotEqual(t, -1, copyIntoLibrary)
	reconciliation := skill[copyIntoLibrary:]

	assert.Contains(t, reconciliation, "runtime version declaration layout")
	assert.Contains(t, reconciliation, `VERSION_DECL_BASE_REF=upstream/main`)
	assert.Contains(t, reconciliation, `git rev-parse --verify --quiet "$VERSION_DECL_BASE_REF"`)
	assert.Contains(t, reconciliation, `VERSION_DECL_BASE_REF=origin/main`)
	assert.Contains(t, reconciliation, `VERSION_DECL_DIFF="$(git diff --unified=0 "$VERSION_DECL_BASE_REF" --`)
	assert.Contains(t, reconciliation, "failed to compare runtime version declarations with ${VERSION_DECL_BASE_REF}")
	assert.Contains(t, reconciliation, `internal/cli/root.go`)
	assert.Contains(t, reconciliation, `internal/cli/version.go`)
	assert.Contains(t, reconciliation, `cmd/<api-slug>-pp-mcp/main.go`)
	assert.Contains(t, reconciliation, `^[+-][[:space:]]*var version[[:space:]]*=`)
	assert.Contains(t, reconciliation, "root.go declaration")
	assert.Contains(t, reconciliation, "version.go declaration")
	assert.Contains(t, reconciliation, "MCP main declaration")
	assert.Contains(t, reconciliation, "no declaration")
	assert.Contains(t, reconciliation, "Do not continue until the command prints no matching lines")
	assert.Less(t,
		strings.Index(reconciliation, "runtime version declaration layout"),
		strings.Index(reconciliation, "# Verify this changed/new CLI builds"),
		"version layout must be reconciled before the packaged CLI is verified")
}

func TestPublishSkillDisablesAutocrlfInManagedClone(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-publish", "SKILL.md"))
	firstTimeSetup := substringBetween(t, skill, "### First-time setup", "### Subsequent publishes")

	assert.GreaterOrEqual(t, strings.Count(firstTimeSetup, `git -C "$PUBLISH_REPO_DIR" config core.autocrlf false`), 2,
		"both push-access and fork managed-clone setup paths must force LF checkout behavior")
	assert.Contains(t, firstTimeSetup, "Skill-managed clones are owned by this flow")
}

func TestPolishSkillPreservesStandaloneFreeTextScope(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-polish", "SKILL.md"))
	resolveBlock := substringBetween(t, skill, "### Resolve CLI", "### Phase 3 gate bundle")

	assert.Contains(t, resolveBlock, "free-text scope")
	assert.Contains(t, resolveBlock, "STANDALONE_MODE=true")
	assert.Contains(t, resolveBlock, "trusted user scope")
	assert.Contains(t, resolveBlock, "Mid-pipeline")
	assert.Contains(t, resolveBlock, "strict grammar")
	assert.Contains(t, resolveBlock, "asks which CLI to polish")
}

func TestAmendSkillHasDocumentationCheckpoint(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-amend", "SKILL.md"))
	checkpointBlock := substringBetween(t, skill, "### Step 6 — Documentation update checkpoint", "### Output")
	prDraftBlock := substringBetween(t, skill, "## Phase 6 — PR Draft Review Checkpoint", "### Assemble the draft")

	assert.Contains(t, checkpointBlock, "new, renamed, or changed user-facing command")
	assert.Contains(t, checkpointBlock, "cookbook recipe in both `SKILL.md` and `README.md`")
	assert.Contains(t, checkpointBlock, "Unique Features")
	assert.Contains(t, checkpointBlock, "verify_skill.py --dir")
	assert.Contains(t, checkpointBlock, "blocking checklist")
	assert.Contains(t, prDraftBlock, "documentation checkpoint")
}

func TestImportRewriteHandlesCRLFGoMod(t *testing.T) {
	t.Parallel()

	staging := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(staging, "go.mod"), []byte("module github.com/mvanhorn/printing-press-library/library/productivity/sample\r\n\r\ngo 1.26.12\r\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(staging, "internal", "cli"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(staging, "internal", "cli", "root.go"), []byte("package cli\r\n\r\nimport \"github.com/mvanhorn/printing-press-library/library/productivity/sample/internal/client\"\r\n\r\nvar _ = client.New\r\n"), 0o644))

	script := filepath.Join("..", "..", "skills", "printing-press-import", "references", "import-rewrite.sh")
	out, err := exec.Command("bash", script, staging, "sample").CombinedOutput()
	require.NoError(t, err, "import-rewrite.sh should tolerate CRLF go.mod: %s", string(out))

	goMod, err := os.ReadFile(filepath.Join(staging, "go.mod"))
	require.NoError(t, err)
	assert.Contains(t, string(goMod), "module sample-pp-cli\r\n")
	assert.NotContains(t, string(goMod), "github.com/mvanhorn/printing-press-library")
	assert.NotContains(t, string(goMod), "\r\r\n")

	root, err := os.ReadFile(filepath.Join(staging, "internal", "cli", "root.go"))
	require.NoError(t, err)
	assert.Contains(t, string(root), `"sample-pp-cli/internal/client"`)
	assert.NotContains(t, string(root), "github.com/mvanhorn/printing-press-library")
	assert.NotContains(t, string(root), "\r\r\n")
}

func TestPrintingPressSkillArchivesManuscriptContents(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))

	archive := substringBetween(t, skill, "### Archive Manuscripts", "# Archive discovery artifacts")
	assert.Contains(t, archive, `mkdir -p "$PRESS_MANUSCRIPTS/$API_SLUG/$RUN_ID/research" "$PRESS_MANUSCRIPTS/$API_SLUG/$RUN_ID/proofs"`)
	assert.Contains(t, archive, `cp -r "$RESEARCH_DIR/." "$PRESS_MANUSCRIPTS/$API_SLUG/$RUN_ID/research/"`)
	assert.Contains(t, archive, `cp -r "$PROOFS_DIR/." "$PRESS_MANUSCRIPTS/$API_SLUG/$RUN_ID/proofs/"`)
	assert.NotContains(t, archive, `cp -r "$PROOFS_DIR" "$PRESS_MANUSCRIPTS/$API_SLUG/$RUN_ID/proofs"`)
}

func TestPrintingPressSkillChecksBlockedAPIJournal(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))

	assert.Contains(t, skill, "blocked-apis.json")
	assert.Contains(t, skill, "Blocked-API journal check skipped")
	assert.Contains(t, skill, "Read the blocked journal before reasoning about registry matches")
	assert.Contains(t, skill, "Add to blocked-API journal")
	assert.Contains(t, skill, "/printing-press-publish --blocked-api-journal <api>")
	assert.Contains(t, skill, "Offer journaling only when the one-line hold reason is a reachability or buildability blocker")
	assert.Contains(t, skill, " (tracking #<entry.blocking_issue>; marked permanent)")
}

func TestPrintingPressRegistryCheckFailsClosedWhenRegistryUnavailable(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))

	assert.Contains(t, skill, "Public-library check failed: registry.json is unreachable")
	assert.Contains(t, skill, "Stop here instead of treating the API as unpublished")
	assert.Contains(t, skill, "Do not continue past a registry fetch/parse failure")
	assert.NotContains(t, skill, "Public-library check skipped: registry.json unreachable. Proceeding to Phase 1.")
}

func TestPublishSkillDocumentsBlockedAPIJournalMode(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-publish", "SKILL.md"))

	assert.Contains(t, skill, "Blocked API Journal Mode")
	assert.Contains(t, skill, "git add blocked-apis.json")
	assert.Contains(t, skill, "Do not continue into normal")
	assert.Contains(t, skill, "printed-CLI package, live-test, registry, or skill-mirror steps")
	assert.Contains(t, skill, "Journal-only PRs may edit `blocked-apis.json`")
	assert.Contains(t, skill, "/printing-press publish notion --blocked-api-journal notion")
	assert.Contains(t, skill, "' blocked-apis.json > blocked-apis.json.tmp || {")
	assert.Contains(t, skill, "Error: jq failed to update blocked-apis.json")
	assert.Contains(t, skill, "Error: blocked-apis.json update produced invalid JSON")
	assert.NotContains(t, skill, "git add library/ blocked-apis.json")
}

func TestPublishSkillDocumentsPatchesIndexContract(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-publish", "SKILL.md"))

	step65 := strings.Index(skill, "## Step 6.5: Record Customizations")
	step7 := strings.Index(skill, "## Step 7: Collision Detection & Resolution")
	require.NotEqual(t, -1, step65)
	require.NotEqual(t, -1, step7)
	assert.Less(t, step65, step7)

	block := skill[step65:step7]
	assert.Contains(t, block, ".printing-press-patches.json")
	assert.Contains(t, block, "if ! jq -e")
	assert.Contains(t, block, `(.schema_version | type == "number")`)
	assert.Contains(t, block, `(.patches | type == "array")`)
	assert.Contains(t, block, "Reprint with a current cli-printing-press binary before publishing")
	assert.Contains(t, block, "malformed .printing-press-patches.json")
	assert.Contains(t, block, "rather than synthesizing the")
	assert.Contains(t, block, "deterministic provenance fields by hand")
	assert.Contains(t, block, "one concise entry per customization")
	assert.Contains(t, block, "`patches[]`")
	assert.Contains(t, block, "README/SKILL.md-only polish does not need a patch")
	assert.Contains(t, block, "manifest entry")
	assert.Contains(t, block, "Inline `// PATCH(...)` source comments are optional navigation aids")
	assert.Contains(t, block, "does not require a marker/comment pairing")
	assert.Contains(t, block, "`publish validate` reads the records")
	assert.Contains(t, block, "`files[]` is required for every `call_sites`")
	assert.Contains(t, block, "Needles are checked only in those recorded files")
	assert.Contains(t, block, "`removed_files` is optional")
	assert.Contains(t, block, "a typo in `files` still")
}

func TestAmendSkillRequiresUpstreamBreadcrumbsForTemporaryPatches(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-amend", "SKILL.md"))
	patchContract := substringBetween(t, skill, "### Step 3 — Execute the plan", "### Step 4 — Validate")

	assert.Contains(t, patchContract, `"id": "<api-slug>-refresh-token-expiry"`)
	assert.Contains(t, patchContract, `"reason": "The generated CLI hid an expired refresh token`)
	assert.Contains(t, patchContract, `"validated_outcome": "publish validate passed`)
	assert.Contains(t, skill, `"deferred_to_upstream": [`)
	assert.Contains(t, skill, `"upstream_issue": "https://github.com/mvanhorn/cli-printing-press/issues/<n>"`)
	assert.Contains(t, skill, "Do not leave a machine-level or API-publication dependency only in the PR body")
	assert.Contains(t, skill, "Inline `// PATCH(...)` source comments are optional navigation aids")
	assert.Contains(t, skill, "the public library verifier no longer enforces a marker/comment pairing")
	assert.NotContains(t, skill, "source comments AND `.printing-press-patches.json` entries")
	assert.NotContains(t, skill, "workflow rejects PRs where one is present without the other")
}

func TestAmendSkillResolvesPublishedStatusByPublicLibrarySlug(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-amend", "SKILL.md"))
	transcript := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-amend", "references", "transcript-parsing.md"))

	assert.Contains(t, skill, "Resolve target paths and publish status")
	assert.Contains(t, skill, "Normalize the input to the bare CLI slug")
	assert.Contains(t, skill, "looking up that slug in the public library")
	assert.Contains(t, skill, "`~/printing-press-library/library/*/<slug>`")
	assert.Contains(t, skill, "Do not infer publish status from the local working copy's git remotes")
	assert.Contains(t, skill, "do not treat a missing `$PRESS_LIBRARY/<slug>` working copy as unpublished")
	assert.Contains(t, skill, "Only use `published_status: local-only` when the slug is absent from the public library")
	assert.Contains(t, skill, "target_binary_check: { local: \"1.0.0\", published: \"1.0.0\", status: \"current\" }\npublished_status: published")
	assert.Contains(t, skill, "published_status: published\nscope_tier: bugs+features")

	assert.Contains(t, transcript, "resolve publish status by slug lookup in the public library before consulting local working-copy state")
	assert.Contains(t, transcript, "First enumerate top-level categories with `gh api repos/mvanhorn/printing-press-library/contents/library")
	assert.Contains(t, transcript, "then iterate those category names with `gh api repos/mvanhorn/printing-press-library/contents/library/<category>/<slug>`")
	assert.Contains(t, transcript, "Do not infer publish status from the local CLI working copy's git remotes")
	assert.Contains(t, transcript, "a remote-less local checkout may still correspond to a published CLI")
	assert.Contains(t, transcript, "do not treat a missing `$PRESS_LIBRARY/<slug>` working copy as unpublished")
	assert.Contains(t, transcript, "published_status: published")
	assert.Contains(t, transcript, "not on local git remotes or `$PRESS_LIBRARY/<slug>` presence")
}

func TestAmendSkillFiltersMissingTargetRepoLabels(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-amend", "SKILL.md"))

	assert.Contains(t, skill, "gh label list --repo mvanhorn/printing-press-library")
	assert.Contains(t, skill, "apply only labels that exist there")
	assert.Contains(t, skill, "do not let a missing per-CLI or priority label fail the amend flow")
}

func TestGeneratedAgentsTemplatePointsToPublicLibraryForPatchMechanics(t *testing.T) {
	template := readContractFile(t, filepath.Join("..", "generator", "templates", "agents.md.tmpl"))

	// The per-CLI guide keeps CLI-local orientation plus a pointer to where
	// customizations are recorded, but must NOT duplicate the patch-entry
	// mechanics (schema, deferred_to_upstream, upstream_issue) -- those live once
	// in the public library's AGENTS.md, the single source of truth. Duplicating
	// ecosystem schema into every generated CLI is what let published AGENTS.md
	// drift to the legacy patch form; a stable pointer cannot rot.
	assert.Contains(t, template, "## Local Customizations")
	assert.Contains(t, template, ".printing-press-patches/")
	assert.Contains(t, template, "fail closed")
	assert.Contains(t, template, "public library's `AGENTS.md`")

	// Mechanics must not be re-inlined into the per-CLI template.
	assert.NotContains(t, template, "deferred_to_upstream")
	assert.NotContains(t, template, "upstream_issue")
	assert.NotContains(t, template, "schema_version")
	assert.NotContains(t, template, "Minimum shape:")
}

func TestPolishSkillHardGatesPublishValidate(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-polish", "SKILL.md"))

	assert.Contains(t, skill, `"$PRINTING_PRESS_BIN" publish validate --dir "$CLI_DIR" --json`)
	assert.Contains(t, skill, "Publish validation failures")
	assert.Contains(t, skill, "The publish-validate leg is a hard ship-gate")
	assert.Contains(t, skill, "phase5 acceptance")
	assert.Contains(t, skill, "ship cannot fire while publish validate fails")
}

func TestPolishSkillInheritsPrintingPressBinaryFromParent(t *testing.T) {
	mainSkill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))
	polishSkill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-polish", "SKILL.md"))

	assert.Contains(t, mainSkill, "printing_press_bin: <captured PRINTING_PRESS_BIN>")
	assert.Contains(t, polishSkill, "printing_press_bin: <abs-path>")
	assert.Contains(t, polishSkill, `"$PRINTING_PRESS_BIN" lock update --cli "$CLI_NAME" --phase polish`)
	assert.Contains(t, polishSkill, `"$PRINTING_PRESS_BIN" mcp-sync "$CLI_DIR"`)
	assert.Contains(t, polishSkill, "mcp-sync refused")
	assert.Contains(t, polishSkill, "reprint required")
	assert.Contains(t, polishSkill, "/printing-press-reprint")
	assert.Contains(t, polishSkill, "confirm `MCP Surface: PASS` before shipping")
	assert.Contains(t, polishSkill, "Do not rerun dogfood against the stale `$CLI_DIR`")
	assert.Contains(t, polishSkill, `"$PRINTING_PRESS_BIN" verify-skill --dir "$CLI_DIR"`)
	assert.NotContains(t, polishSkill, "cli-printing-press lock update --cli \"$CLI_NAME\"")
	assert.NotContains(t, polishSkill, "cli-printing-press mcp-sync \"$CLI_DIR\"")
}

func TestReprintSkillInitializesPrintingPressBinary(t *testing.T) {
	reprintSkill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-reprint", "SKILL.md"))

	assert.Contains(t, reprintSkill, "printing_press_bin: <abs-path>")
	assert.Contains(t, reprintSkill, `PRINTING_PRESS_BIN="${PRINTING_PRESS_BIN:-}"`)
	assert.Contains(t, reprintSkill, `command -v cli-printing-press`)
	assert.Contains(t, reprintSkill, `"$PRINTING_PRESS_BIN" scorecard --dir "$LIB_TARGET" --json`)
}

func TestReprintSkillSurfacesManifestDiffBeforeHandoff(t *testing.T) {
	reprintSkill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-reprint", "SKILL.md"))

	assert.Contains(t, reprintSkill, "Before the hand-off, compare regenerated manifest files against the tracked")
	assert.Contains(t, reprintSkill, "$LIB_TARGET/manifest.json")
	assert.Contains(t, reprintSkill, "$LIB_TARGET/tools-manifest.json")
	assert.Contains(t, reprintSkill, "Do not continue silently when tracked manifest fields")
}

func TestPolishSkillBuildsGosecThatLoadsCurrentGo(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-polish", "SKILL.md"))

	// Released gosec bundles an x/tools that cannot read newer Go export data;
	// the fallback must build gosec against a pinned current x/tools.
	assert.Contains(t, skill, "go get github.com/securego/gosec/v2/cmd/gosec@v2.29.0 golang.org/x/tools@v0.52.0")
	assert.Contains(t, skill, "polish_gosec /tmp/polish-gosec-before.json")
	assert.Contains(t, skill, "polish_gosec /tmp/polish-gosec-after.json")
	// Each skill block runs in its own shell, so both scans carry the same
	// definition; nothing is sourced from a shared, pre-creatable path.
	helpers := polishGosecHelpers(skill)
	require.Len(t, helpers, 2)
	assert.Equal(t, helpers[0], helpers[1], "baseline and after-fix gosec helpers must match")
	assert.Contains(t, helpers[0], "export GOWORK=off")
	assert.Equal(t, 2, strings.Count(helpers[0], `rm -rf "$built"`))
	assert.NotContains(t, skill, "/tmp/polish-gosec.sh")
	assert.Contains(t, skill, `non-empty `+"`"+`"Golang errors"`+"`"+` map`)
	assert.NotContains(t, skill, "go run github.com/securego/gosec/v2/cmd/gosec@")
}

func polishGosecHelpers(skill string) []string {
	var out []string
	for rest := skill; ; {
		start := strings.Index(rest, "polish_gosec() {\n")
		if start < 0 {
			return out
		}
		end := strings.Index(rest[start:], "\n}\n")
		if end < 0 {
			return out
		}
		out = append(out, rest[start:start+end+3])
		rest = rest[start+end+3:]
	}
}

func TestPolishSkillGosecHelperFallsBackAndReportsBuildFailures(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Skip("jq not available")
	}
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-polish", "SKILL.md"))
	helpers := polishGosecHelpers(skill)
	require.NotEmpty(t, helpers)

	const fullReport = `{"Issues":[],"Golang errors":{}}`
	const partialReport = `{"Issues":[],"Golang errors":{"pkg":[{"error":"export data version 5"}]}}`
	writeReporter := func(path, report string) {
		script := "#!/bin/sh\nfor a in \"$@\"; do case $a in -out=*) printf '%s' '" + report + "' > \"${a#-out=}\";; esac; done\n"
		require.NoError(t, os.WriteFile(path, []byte(script), 0o755))
	}
	// Fake go: "go build -o <path>" installs a reporter that writes a full report;
	// FAKE_GO_FAIL makes "go get" fail like a proxy or network outage. A
	// GOWORK value other than off fails the way a scratch module outside the
	// caller's workspace would.
	fakeGo := func(dir string) {
		writeReporter(filepath.Join(dir, "full-reporter"), fullReport)
		script := "#!/bin/sh\n" +
			"echo \"GOWORK=${GOWORK-} $*\" >> \"$FAKE_GO_LOG\"\n" +
			"if [ -n \"$GOWORK\" ] && [ \"$GOWORK\" != off ]; then echo 'directory is not in the workspace' >&2; exit 1; fi\n" +
			"case $1 in\n" +
			"get) if [ -n \"$FAKE_GO_FAIL\" ]; then echo 'proxy unreachable' >&2; exit 1; fi;;\n" +
			"build)\n" +
			"printf '%s\\n' '#!/bin/sh' 'echo \"SCAN_GOWORK=${GOWORK-}\" >> \"$FAKE_GO_LOG\"' > \"$3\"\n" +
			"cat \"$FAKE_FULL_REPORTER\" >> \"$3\"\n" +
			"chmod +x \"$3\"\n" +
			";;\n" +
			"esac\n"
		require.NoError(t, os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0o755))
	}

	run := func(t *testing.T, installed string, failBuild bool, extraEnv ...string) (string, string, error) {
		t.Helper()
		bin := t.TempDir()
		fakeGo(bin)
		// jq lives in the fake bin so PATH does not include its real directory,
		// where a package manager may also install gosec.
		require.NoError(t, os.Symlink(jq, filepath.Join(bin, "jq")))
		if installed != "" {
			writeReporter(filepath.Join(bin, "gosec"), installed)
		}
		work := t.TempDir()
		out := filepath.Join(work, "report.json")
		goLog := filepath.Join(work, "go.log")
		scratch := t.TempDir()
		cmd := exec.Command("bash", "-c", helpers[0]+"polish_gosec \""+out+"\"")
		cmd.Dir = work
		cmd.Env = []string{
			"PATH=" + bin + string(os.PathListSeparator) + "/usr/bin:/bin",
			"TMPDIR=" + scratch,
			"FAKE_GO_LOG=" + goLog,
			"FAKE_FULL_REPORTER=" + filepath.Join(bin, "full-reporter"),
		}
		if failBuild {
			cmd.Env = append(cmd.Env, "FAKE_GO_FAIL=1")
		}
		cmd.Env = append(cmd.Env, extraEnv...)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		err := cmd.Run()
		entries, readErr := os.ReadDir(scratch)
		require.NoError(t, readErr)
		require.Empty(t, entries, "scratch gosec build dir must be removed")
		report, _ := os.ReadFile(out)
		logged, _ := os.ReadFile(goLog)
		return string(report) + "|" + string(logged), stderr.String(), err
	}

	t.Run("complete installed scan is used as-is", func(t *testing.T) {
		got, _, err := run(t, fullReport, false)
		require.NoError(t, err)
		assert.Contains(t, got, fullReport)
		assert.NotContains(t, got, "build -o", "a complete installed scan must not build the fallback")
	})
	t.Run("partial installed scan rebuilds and rescans", func(t *testing.T) {
		got, stderr, err := run(t, partialReport, false)
		require.NoError(t, err)
		assert.Contains(t, got, fullReport, "the fallback scan must replace the partial report")
		assert.Contains(t, got, "build -o gosec")
		assert.Contains(t, stderr, "could not load every package")
	})
	t.Run("missing gosec builds the fallback", func(t *testing.T) {
		got, _, err := run(t, "", false)
		require.NoError(t, err)
		assert.Contains(t, got, fullReport)
	})
	t.Run("fallback build failure is reported", func(t *testing.T) {
		got, stderr, err := run(t, "", true)
		require.Error(t, err, "a failed fallback build must return non-zero")
		assert.Contains(t, stderr, "could not build the gosec fallback")
		assert.Contains(t, stderr, "proxy unreachable")
		assert.True(t, strings.HasPrefix(got, "|"), "no report may be written when the build fails: %q", got)
	})
	t.Run("inherited workspace does not reject the scratch module", func(t *testing.T) {
		workspaceDir := t.TempDir()
		workspace := filepath.Join(workspaceDir, "go.work")
		require.NoError(t, os.WriteFile(workspace, []byte("go 1.22\n\nuse .\n"), 0o644))
		got, stderr, err := run(t, "", false, "GOWORK="+workspace)
		require.NoError(t, err, stderr)
		assert.Contains(t, got, fullReport)
		assert.NotContains(t, stderr, "not in the workspace")
		log := strings.SplitN(got, "|", 2)[1]
		var sawScan bool
		for line := range strings.SplitSeq(strings.TrimSpace(log), "\n") {
			if rest, ok := strings.CutPrefix(line, "SCAN_GOWORK="); ok {
				assert.Equal(t, workspace, rest, "the CLI scan must keep the caller workspace")
				sawScan = true
				continue
			}
			assert.Truef(t, strings.HasPrefix(line, "GOWORK=off "), "scratch go saw %q", line)
			assert.NotContains(t, line, workspace)
		}
		assert.True(t, sawScan, "fallback scan should record the workspace it inherited")
		assert.Contains(t, log, "mod init polish-gosec")
		assert.Contains(t, log, "build -o gosec")
	})
}

func TestPublishSkillRerunsLiveGateBeforeManagedClone(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-publish", "SKILL.md"))
	validateStart := strings.Index(skill, "## Step 4: Validate")
	liveGateStart := strings.Index(skill, "## Step 4.5: Live End-to-End Gate")
	cloneStart := strings.Index(skill, "## Step 5: Managed Clone")
	require.NotEqual(t, -1, validateStart)
	require.NotEqual(t, -1, liveGateStart)
	require.NotEqual(t, -1, cloneStart)
	require.Less(t, validateStart, liveGateStart)
	require.Less(t, liveGateStart, cloneStart)

	liveGateBlock := skill[liveGateStart:cloneStart]
	assert.Contains(t, liveGateBlock, `dogfood`)
	assert.Contains(t, liveGateBlock, `--live`)
	assert.Contains(t, liveGateBlock, `--level full`)
	assert.Contains(t, liveGateBlock, `--timeout 120s`)
	assert.Contains(t, liveGateBlock, `--write-acceptance "$PROOFS_DIR/phase5-acceptance.json"`)
	assert.Contains(t, liveGateBlock, `LIVE_GATE_DIR=$(mktemp -d "${TMPDIR:-/tmp}/printing-press-publish.XXXXXX")`)
	assert.Contains(t, liveGateBlock, `chmod 700 "$LIVE_GATE_DIR"`)
	assert.Contains(t, liveGateBlock, `umask 077`)
	assert.Contains(t, liveGateBlock, `set +e`)
	assert.Contains(t, liveGateBlock, `chmod 600 "$LIVE_GATE_JSON"`)
	assert.Contains(t, liveGateBlock, `rm -rf "$LIVE_GATE_DIR"`)
	assert.Contains(t, liveGateBlock, `LIVE_GATE_JSON="$LIVE_GATE_DIR/${API_SLUG}-${RUN_ID}-publish-live-gate.json"`)
	assert.NotContains(t, liveGateBlock, `LIVE_GATE_JSON="$PROOFS_DIR/publish-live-gate.json"`)
	assert.NotContains(t, liveGateBlock, `LIVE_GATE_DIR="${TMPDIR:-/tmp}/printing-press-publish"`)
	assert.Contains(t, liveGateBlock, "publish package")
	assert.Contains(t, liveGateBlock, "phase5-skip.json")
	assert.Contains(t, liveGateBlock, `"$PRINTING_PRESS_BIN" publish validate --dir "$CLI_DIR" --json`)
	assert.Contains(t, liveGateBlock, `--skip-live-test=<reason>`)
	assert.Contains(t, liveGateBlock, `--write-skip "$PROOFS_DIR/phase5-skip.json"`)
	assert.Contains(t, liveGateBlock, `--reason "$SKIP_LIVE_TEST_REASON"`)
	assert.Contains(t, liveGateBlock, `--auth-env "$AUTH_ENV"`)
	assert.Contains(t, liveGateBlock, `lan-unreachable-from-generation-host`)
	assert.Contains(t, liveGateBlock, `oauth2_refresh`)
	assert.NotContains(t, liveGateBlock, `shasum -a 256`)
	assert.NotContains(t, liveGateBlock, `API_KEY_AVAILABLE=true`)
	assert.NotContains(t, liveGateBlock, `api_key_available: $api_key_available`)
	assert.NotContains(t, liveGateBlock, `local_network_only = true`)
	assert.Contains(t, skill, "### Publish Live Gate")
}

func TestDogfoodPhaseRecordsSkipWithPressCommand(t *testing.T) {
	phase := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "phases", "18-dogfood-testing.md"))
	assert.Contains(t, phase, `--write-skip "$PROOFS_DIR/phase5-skip.json"`)
	assert.Contains(t, phase, `--reason auth_required_no_credential`)
	assert.Contains(t, phase, `--auth-env "<AUTH_ENV>"`)
	assert.Contains(t, phase, `--reason lan-unreachable-from-generation-host`)
	assert.Contains(t, phase, "do not pass `cookie-auth-no-harness-session` to `--write-skip`")
	assert.NotContains(t, phase, `"skip_reason": "auth_required_no_credential"`)
	assert.NotContains(t, phase, "shasum")
}

func TestPolishPublishOfferRequiresFreshUserTurn(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-polish", "SKILL.md"))
	reference := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-polish", "references", "publish-turn-boundary.md"))

	assert.Contains(t, skill, "references/publish-turn-boundary.md")
	assert.Contains(t, skill, "fresh user-authored message")
	assert.Contains(t, skill, "Do not invoke `/printing-press-publish <cli-name>` from this same turn")
	assert.Contains(t, skill, "After printing the handoff, stop")
	assert.Contains(t, skill, "**Publish separately** (recommended)")
	assert.Contains(t, skill, "show the publish command for the next user message")
	assert.Contains(t, skill, "/printing-press-publish <cli-name> --from-polish")
	assert.Contains(t, skill, "post-publish retro offer")
	assert.Contains(t, reference, "--from-polish")
	assert.Contains(t, reference, "Treat the menu answer as intent to hand off, not permission to execute")
	assert.NotContains(t, skill, "Then invoke `/printing-press-publish <cli-name>`")
	assert.NotContains(t, skill, "**Publish now** (recommended)")
	assert.NotContains(t, skill, "validate, package, and open a PR")
	assert.NotContains(t, reference, "Publish now")
}

func TestPublishSkillRejectsChainedPublishInvocations(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-publish", "SKILL.md"))
	guardStart := strings.Index(skill, "## Direct User Invocation Required")
	setupStart := strings.Index(skill, "## Setup")
	require.NotEqual(t, -1, guardStart)
	require.NotEqual(t, -1, setupStart)
	require.Less(t, guardStart, setupStart)
	guardBlock := skill[guardStart:setupStart]

	assert.Contains(t, guardBlock, "chained continuation from `printing-press-polish`'s")
	assert.Contains(t, guardBlock, "auto-resolved")
	assert.Contains(t, guardBlock, "recommendation")
	assert.Contains(t, guardBlock, "stop immediately")
	assert.Contains(t, guardBlock, "fresh user-authored")
	assert.Contains(t, guardBlock, "--from-polish")
	assert.Contains(t, guardBlock, "POLISH_HANDOFF=true")
	assert.Contains(t, guardBlock, "ignore that marker when")
}

func TestPublishSkillOffersRetroForPolishHandoff(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-publish", "SKILL.md"))
	terminalStart := strings.Index(skill, "### Terminal state")
	require.NotEqual(t, -1, terminalStart)
	terminalBlock := skill[terminalStart:]

	assert.Contains(t, terminalBlock, "direct human invocation without `--from-polish` just ends here")
	assert.Contains(t, terminalBlock, "If `POLISH_HANDOFF=true`, offer retro")
	assert.Contains(t, terminalBlock, "standalone polish")
	assert.Contains(t, terminalBlock, "AskUserQuestion")
	assert.Contains(t, terminalBlock, "/printing-press-retro")
}

func TestPublishSkillPRBodyIncludesStableNovelCommands(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-publish", "SKILL.md"))

	snapshotState := strings.Index(skill, "PREEXISTING_MERGED_PATHS=$(")
	packageCopy := strings.Index(skill, `cp -R "$STAGED_CLI_DIR/." "$PUBLISH_SWAP_DIR/"`)
	require.NotEqual(t, -1, snapshotState)
	require.NotEqual(t, -1, packageCopy)
	assert.Less(t, snapshotState, packageCopy)

	assert.Contains(t, skill, "The manifest's `novel_features` array from the packaged CLI after Step 6")
	assert.Contains(t, skill, "Do not derive\nthis section from README prose, SKILL prose, root help, or memory of the run")
	assert.Contains(t, skill, "Step 6 has already copied the\nnew package into that path")
	assert.Contains(t, skill, "PREEXISTING_MERGED_COLLISION=true")
	assert.Contains(t, skill, "### Publication Path")
	assert.Contains(t, skill, "### Novel Commands")
	assert.Contains(t, skill, "| Command | Name | Description |")
	assert.Contains(t, skill, "`New print`")
	assert.Contains(t, skill, "`Update existing PR #<N>`")
	assert.Contains(t, skill, "`Reprint/replace`")
	assert.Contains(t, skill, "`Alongside print`")
	assert.Contains(t, skill, "--body-file \"$PR_BODY_FILE\"")
	assert.NotContains(t, skill, "--body \"<constructed PR body>\"")
}

func newPublishSkillRepo(t *testing.T) string {
	t.Helper()
	for key, value := range scopedConfigHomeOverrides(t.TempDir()) {
		t.Setenv(key, value)
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	return t.TempDir()
}

func runPublishSkillScript(t *testing.T, shell, repo, script, mergedPaths string) (string, error) {
	t.Helper()
	cmd := exec.Command(shell, "-c", script)
	cmd.Dir = repo
	cmd.Env = applyScopedConfigHome([]string{
		"PATH=" + os.Getenv("PATH"),
		"GIT_CONFIG_NOSYSTEM=1",
		"PUBLISH_REPO_DIR=" + repo,
		"PREEXISTING_MERGED_PATHS=" + mergedPaths,
	}, os.Getenv("HOME"))
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestPublishSkillAlongside(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-publish", "SKILL.md"))
	original := strings.NewReplacer("<category>", "other", "<api-slug>", "acme")
	snapshot := original.Replace(firstBashBlockAfter(t, skill, "### Pre-package publication-state snapshot"))
	swap, _, found := strings.Cut(firstBashBlockAfter(t, skill, "Then copy the staged CLI"), "# Reprints must preserve")
	require.True(t, found)
	restore := firstBashBlockAfter(t, skill, "Restore the original CLI")
	commit := strings.NewReplacer("<category>", "other", "<api-slug>", "acme-2").Replace(firstBashBlockAfter(t, skill, "### Commit and push"))

	t.Run("failed restore stops before commit", func(t *testing.T) {
		repo := newPublishSkillRepo(t)
		writeTreeFile(t, filepath.Join(repo, "README.md"), "base\n")
		base := initGitRepository(t, repo)
		writeTreeFile(t, filepath.Join(repo, "library/other/acme-2/main.go"), "new\n")
		out, err := runPublishSkillScript(t, "bash", repo, restore+"\n"+commit, "library/tools/missing")
		require.Error(t, err, out)
		assert.Equal(t, base, runGit(t, repo, "rev-parse", "HEAD"))
	})

	for _, shell := range []string{"bash", "zsh"} {
		if _, err := exec.LookPath(shell); err != nil {
			continue
		}
		for _, tc := range []struct {
			name       string
			categories []string
			after      string
			wantError  string
		}{
			{name: "same category", categories: []string{"other"}},
			{name: "across categories", categories: []string{"other", "tools"}},
			{name: "open PR only"},
			{
				name:       "original no longer in scope",
				categories: []string{"tools"},
				after:      "mv library/tools/acme/main.go library/other/acme-2/copied.go",
				wantError:  "library/tools/acme/main.go",
			},
		} {
			t.Run(shell+"/"+tc.name, func(t *testing.T) {
				repo := newPublishSkillRepo(t)
				writeTreeFile(t, filepath.Join(repo, "README.md"), "base\n")
				for _, category := range tc.categories {
					writeTreeFile(t, filepath.Join(repo, "library", category, "acme", "main.go"), category+" original\n")
				}
				base := initGitRepository(t, repo)
				runGit(t, repo, "sparse-checkout", "set", "--cone", "library/other")

				// Run the skill's swap up to the build checks, then use the same
				// rename implementation as the publish command.
				setup := `set -eu
STAGING_DIR="$HOME/staging"
mkdir -p "$STAGING_DIR/library/other/acme"
echo new > "$STAGING_DIR/library/other/acme/main.go"
` + snapshot + "\n" + original.Replace(swap) + `printf '%s' "$PREEXISTING_MERGED_PATHS"`
				paths, err := runPublishSkillScript(t, shell, repo, setup, "")
				require.NoError(t, err, paths)
				_, err = RenameCLI(filepath.Join(repo, "library", "other", "acme"), "acme-pp-cli", "acme-2-pp-cli", "")
				require.NoError(t, err)

				out, err := runPublishSkillScript(t, shell, repo, restore+"\n"+tc.after+"\n"+commit, paths)
				if tc.wantError != "" {
					require.Error(t, err, out)
					assert.Contains(t, out, "publish staged paths outside the expected CLI scope")
					assert.Contains(t, out, tc.wantError)
					assert.Equal(t, base, runGit(t, repo, "rev-parse", "HEAD"))
					return
				}
				require.NoError(t, err, out)
				assert.Equal(t, "A\tlibrary/other/acme-2/main.go", runGit(t, repo, "diff", "--no-renames", "--name-status", base, "HEAD"))
				assert.Empty(t, runGit(t, repo, "status", "--porcelain"))
			})
		}
	}
}

func TestPublishSkillCommitStageForceAddsIgnoredPackageArtifactsAndRejectsOutOfScopeStaging(t *testing.T) {
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-publish", "SKILL.md"))
	commit := strings.NewReplacer("<category>", "other", "<api-slug>", "acme").Replace(firstBashBlockAfter(t, skill, "### Commit and push"))
	repo := newPublishSkillRepo(t)
	writeTreeFile(t, filepath.Join(repo, ".gitignore"), "*-pp-cli\n*-pp-mcp\n.manuscripts/\nworkflow-verify-report.json\n")
	// A category change needs two allowed paths. macOS awk rejected the
	// old guard's multiline -v argument and let every staged file through.
	const oldPath = "library/tools/acme"
	writeTreeFile(t, filepath.Join(repo, oldPath, "main.go"), "old\n")
	base := initGitRepository(t, repo)
	require.NoError(t, os.RemoveAll(filepath.Join(repo, oldPath)))

	packageDir := filepath.Join(repo, "library", "other", "acme")
	writeTreeFile(t, filepath.Join(packageDir, "cmd", "acme-pp-cli", "main.go"), "package main\n")
	writeTreeFile(t, filepath.Join(packageDir, "cmd", "acme-pp-mcp", "main.go"), "package main\n")
	writeTreeFile(t, filepath.Join(packageDir, ".manuscripts", "run-1", "research", "brief.md"), "# research\n")
	writeTreeFile(t, filepath.Join(packageDir, "workflow-verify-report.json"), "{}\n")

	for _, stray := range []string{"library/other/stale-fragment", "library/other/acme-extra", "library/tools/acme-extra"} {
		writeTreeFile(t, filepath.Join(repo, stray, "README.md"), "stray\n")
		out, err := runPublishSkillScript(t, "bash", repo, commit, oldPath)
		require.Error(t, err, out)
		assert.Contains(t, out, "publish staged paths outside the expected CLI scope")
		assert.Contains(t, out, stray+"/README.md")
		runGit(t, repo, "reset")
		require.NoError(t, os.RemoveAll(filepath.Join(repo, stray)))
	}

	out, err := runPublishSkillScript(t, "bash", repo, commit, oldPath)
	require.NoError(t, err, out)
	changed := runGit(t, repo, "diff", "--no-renames", "--name-only", base, "HEAD")
	assert.Contains(t, changed, oldPath+"/main.go")
	assert.Contains(t, changed, "library/other/acme/cmd/acme-pp-cli/main.go")
	assert.Contains(t, changed, "library/other/acme/cmd/acme-pp-mcp/main.go")
	assert.Contains(t, changed, "library/other/acme/.manuscripts/run-1/research/brief.md")
	assert.Contains(t, changed, "library/other/acme/workflow-verify-report.json")
}

func TestREADMEOutputContract(t *testing.T) {
	readme := readContractFile(t, filepath.Join("..", "..", "README.md"))

	assert.Contains(t, readme, "~/printing-press/.runstate/<scope>/runs/<run-id>/working/<api>-pp-cli")
	assert.Contains(t, readme, "~/printing-press/library/<api>")
	assert.Contains(t, readme, "~/printing-press/manuscripts/<api>/<run-id>/")
	assert.Contains(t, readme, "`research/`, `proofs/`, `discovery/`, and `pipeline/`")
	assert.NotContains(t, readme, "cd ~/cli-printing-press")
}

func TestGenerateHelpMentionsPublishedLibraryDefault(t *testing.T) {
	root := readContractFile(t, filepath.Join("..", "..", "internal", "cli", "root.go"))

	assert.Contains(t, root, "Output directory (default: ~/printing-press/library/<name>)")
	assert.Contains(t, root, "Recreate the base output directory while preserving hand-edits to generated files via AST-based merge")
	assert.NotContains(t, root, "~/printing-press/workspaces/<scope>/library")
}

func TestOnboardingReflectsCurrentPipelinePhaseCount(t *testing.T) {
	onboarding := readContractFile(t, filepath.Join("..", "..", "ONBOARDING.md"))

	assert.Contains(t, onboarding, "9-phase pipeline")
	assert.Contains(t, onboarding, "agent-readiness")
	assert.Contains(t, onboarding, "~/printing-press/.runstate/<scope>/runs/<run-id>/")
	assert.Contains(t, onboarding, "~/printing-press/library/<name>/")
	assert.Contains(t, onboarding, "~/printing-press/manuscripts/<api>/<run-id>/")
	assert.NotContains(t, onboarding, "8-phase pipeline")
}

func loadContractPetstoreSpec(t *testing.T) *spec.APISpec {
	t.Helper()

	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "openapi", "petstore.yaml"))
	require.NoError(t, err)

	apiSpec, err := openapi.Parse(data)
	require.NoError(t, err)
	return apiSpec
}

func readContractFile(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var content strings.Builder
	content.Write(data)

	// A skill router is a thin SKILL.md plus per-phase files; contract text may
	// live in either, so read any SKILL.md together with its phases as one bundle.
	if filepath.Base(path) == "SKILL.md" {
		phasePaths, err := filepath.Glob(filepath.Join(filepath.Dir(path), "phases", "*.md"))
		require.NoError(t, err)
		for _, phasePath := range phasePaths {
			phaseData, err := os.ReadFile(phasePath)
			require.NoError(t, err)
			content.WriteByte('\n')
			content.Write(phaseData)
		}
	}
	return content.String()
}

func extractContractBlock(t *testing.T, content string) string {
	t.Helper()

	const start = "<!-- PRESS_SETUP_CONTRACT_START -->"
	const end = "<!-- PRESS_SETUP_CONTRACT_END -->"

	startIdx := strings.Index(content, start)
	require.NotEqual(t, -1, startIdx, "missing contract start marker")
	startIdx += len(start)

	endIdx := strings.Index(content[startIdx:], end)
	require.NotEqual(t, -1, endIdx, "missing contract end marker")

	return content[startIdx : startIdx+endIdx]
}

func substringUntilNextHeader(t *testing.T, content, start, headerPrefix string) string {
	t.Helper()

	startIdx := strings.Index(content, start)
	require.NotEqual(t, -1, startIdx, "missing start marker %q", start)
	startIdx += len(start)

	endIdx := strings.Index(content[startIdx:], "\n"+headerPrefix+" ")
	require.NotEqual(t, -1, endIdx, "missing next header after %q", start)

	return content[startIdx : startIdx+endIdx]
}

func runPrintingPressSetupContract(t *testing.T, localVersion, sourceVersion string) (output string, goLog string) {
	t.Helper()
	output, goLog, err := runPrintingPressSetupContractWithSkillFloor(t, localVersion, sourceVersion, "", "")
	require.NoError(t, err, output)
	return output, goLog
}

func runPrintingPressSetupContractWithSkillFloor(t *testing.T, localVersion, sourceVersion, minSkillVersion, arguments string) (output string, goLog string, err error) {
	t.Helper()

	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	fakeBin := filepath.Join(root, "bin")
	home := filepath.Join(root, "home")
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "cmd", "cli-printing-press"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "internal", "version"), 0o755))
	require.NoError(t, os.MkdirAll(fakeBin, 0o755))
	require.NoError(t, os.MkdirAll(home, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/press\n\ngo 1.20\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "internal", "version", "version.go"), []byte(`package version

var Version = "`+sourceVersion+`" // x-release-please-version
`), 0o644))
	writeExecutable(t, filepath.Join(repo, "cli-printing-press"), versionJSONScript(localVersion, minSkillVersion))

	goLogPath := filepath.Join(root, "go.log")
	require.NoError(t, os.WriteFile(goLogPath, nil, 0o644))
	writeExecutable(t, filepath.Join(fakeBin, "go"), `#!/bin/sh
echo "$@" >> "$GO_LOG"
if [ "$1" = "run" ]; then
  exit 0
fi
if [ "$1" = "build" ]; then
  out=""
  while [ "$#" -gt 0 ]; do
    if [ "$1" = "-o" ]; then
      shift
      out="$1"
      break
    fi
    shift
  done
  if [ -z "$out" ]; then
    echo "missing -o" >&2
    exit 1
  fi
  cat > "$out" <<'__PP_FAKE_BINARY__'
`+versionJSONScript(sourceVersion, minSkillVersion)+`__PP_FAKE_BINARY__
  chmod +x "$out"
  exit 0
fi
exit 0
`)

	// Codex mode stays off without an opt-in, so a codex binary only matters for that test
	writeExecutable(t, filepath.Join(fakeBin, "codex"), "#!/bin/sh\nexit 0\n")

	gitInit := exec.Command("git", "init")
	gitInit.Dir = repo
	gitInitOutput, err := gitInit.CombinedOutput()
	require.NoError(t, err, string(gitInitOutput))

	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))
	contract := extractContractBlock(t, skill)
	contract = strings.ReplaceAll(contract, "```bash\n", "")
	contract = strings.ReplaceAll(contract, "\n```", "")
	scriptPath := filepath.Join(root, "setup-contract.sh")
	writeExecutable(t, scriptPath, "#!/bin/sh\n"+contract)

	cmd := exec.Command("/bin/sh", scriptPath)
	cmd.Dir = repo
	cmd.Env = append(os.Environ(),
		"ARGUMENTS="+arguments,
		"CODEX_SANDBOX=",
		"CODEX_SESSION_ID=",
		"GO_LOG="+goLogPath,
		"HOME="+home,
		"PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"PRINTING_PRESS_HOME="+filepath.Join(home, "printing-press"),
	)
	out, err := cmd.CombinedOutput()
	logBytes, logErr := os.ReadFile(goLogPath)
	require.NoError(t, logErr)
	return string(out), string(logBytes), err
}

func runPrintingPressStandaloneContract(t *testing.T, binaryVersion string) (output string, netLog string, err error) {
	t.Helper()

	root := t.TempDir()
	work := filepath.Join(root, "work")
	fakeBin := filepath.Join(root, "bin")
	home := filepath.Join(root, "home")
	pressHome := filepath.Join(home, "printing-press")
	netLogPath := filepath.Join(root, "net.log")
	require.NoError(t, os.MkdirAll(work, 0o755))
	require.NoError(t, os.MkdirAll(fakeBin, 0o755))
	require.NoError(t, os.MkdirAll(pressHome, 0o755))
	require.NoError(t, os.WriteFile(netLogPath, nil, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(pressHome, ".version-check"), fmt.Appendf(nil,
		"last_check=%d\nlatest=4.32.6\nmode=standalone\nmin_supported=4.28.0\nreason=test\n",
		time.Now().Unix(),
	), 0o644))

	writeExecutable(t, filepath.Join(fakeBin, "cli-printing-press"), versionJSONScript(binaryVersion, "3.0.0"))
	writeExecutable(t, filepath.Join(fakeBin, "go"), `#!/bin/sh
if [ "$1" = "list" ]; then
  echo "go list $*" >> "$NET_LOG"
  exit 1
fi
exit 0
`)
	writeExecutable(t, filepath.Join(fakeBin, "curl"), `#!/bin/sh
echo "curl $*" >> "$NET_LOG"
exit 1
`)
	writeExecutable(t, filepath.Join(fakeBin, "df"), `#!/bin/sh
echo "Filesystem 1024-blocks Used Available Capacity Mounted on"
echo "fake 9999999 0 4194304 0% /"
`)

	gitInit := exec.Command("git", "init")
	gitInit.Dir = work
	gitInitOutput, err := gitInit.CombinedOutput()
	require.NoError(t, err, string(gitInitOutput))

	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press", "SKILL.md"))
	contract := extractContractBlock(t, skill)
	contract = strings.ReplaceAll(contract, "```bash\n", "")
	contract = strings.ReplaceAll(contract, "\n```", "")
	scriptPath := filepath.Join(root, "setup-contract.sh")
	writeExecutable(t, scriptPath, "#!/bin/sh\n"+contract)

	cmd := exec.Command("/bin/sh", scriptPath)
	cmd.Dir = work
	cmd.Env = append(os.Environ(),
		"ARGUMENTS=",
		"HOME="+home,
		"NET_LOG="+netLogPath,
		"PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"PRINTING_PRESS_HOME="+pressHome,
	)
	out, runErr := cmd.CombinedOutput()
	logBytes, logErr := os.ReadFile(netLogPath)
	require.NoError(t, logErr)
	return string(out), string(logBytes), runErr
}

func versionScript(version string) string {
	return versionJSONScript(version, "")
}

func versionJSONScript(version, minSkill string) string {
	payload := `{"version":"` + version + `"}`
	if minSkill != "" {
		payload = `{"version":"` + version + `","min_skill_version":"` + minSkill + `"}`
	}
	return `#!/bin/sh
if [ "$1" = "version" ] && [ "$2" = "--json" ]; then
  echo '` + payload + `'
  exit 0
fi
echo "cli-printing-press ` + version + `"
`
}

func writeExecutable(t *testing.T, path, content string) {
	t.Helper()
	tmp := path + ".tmp"
	require.NoError(t, os.WriteFile(tmp, []byte(content), 0o755))
	require.NoError(t, os.Rename(tmp, path))
}

func linkHostToolIfNeeded(t *testing.T, dir, name string) {
	t.Helper()

	target := filepath.Join(dir, name)
	if _, err := os.Stat(target); err == nil {
		return
	}
	hostPath, err := exec.LookPath(name)
	require.NoError(t, err)
	require.NoError(t, os.Symlink(hostPath, target))
}

type setupSkill struct {
	name string
	path string
}

type setupContractOptions struct {
	includeGo       bool
	goInstalled     string
	goBinary        string
	goToolchain     string
	diskAvailableKB string
}

func goRequiredSetupSkills() []setupSkill {
	// Issue #3365 is scoped to the generation/build/publish/import flows that
	// can fail late after writing generated files or cloning library repos.
	// printing-press-score has a setup contract too, but it is intentionally
	// outside this preflight-hardening selector.
	return []setupSkill{
		{name: "printing-press", path: filepath.Join("..", "..", "skills", "printing-press", "SKILL.md")},
		{name: "printing-press-amend", path: filepath.Join("..", "..", "skills", "printing-press-amend", "SKILL.md")},
		{name: "printing-press-polish", path: filepath.Join("..", "..", "skills", "printing-press-polish", "SKILL.md")},
		{name: "printing-press-publish", path: filepath.Join("..", "..", "skills", "printing-press-publish", "SKILL.md")},
		{name: "printing-press-import", path: filepath.Join("..", "..", "skills", "printing-press-import", "SKILL.md")},
	}
}

func goCurrencySetupSkills() []setupSkill {
	// printing-press-import resolves PRINTING_PRESS_BIN after setup, once the
	// imported CLI has been selected, so setup cannot compare Go currency yet.
	return []setupSkill{
		{name: "printing-press", path: filepath.Join("..", "..", "skills", "printing-press", "SKILL.md")},
		{name: "printing-press-amend", path: filepath.Join("..", "..", "skills", "printing-press-amend", "SKILL.md")},
		{name: "printing-press-polish", path: filepath.Join("..", "..", "skills", "printing-press-polish", "SKILL.md")},
		{name: "printing-press-publish", path: filepath.Join("..", "..", "skills", "printing-press-publish", "SKILL.md")},
	}
}

func diskCheckedSetupSkills() []setupSkill {
	return goRequiredSetupSkills()
}

func runSkillSetupContract(t *testing.T, skill setupSkill, opts setupContractOptions) (string, error) {
	t.Helper()

	if opts.goInstalled == "" {
		opts.goInstalled = "1.26.12"
	}
	if opts.goBinary == "" {
		opts.goBinary = opts.goInstalled
	}
	if opts.diskAvailableKB == "" {
		opts.diskAvailableKB = "4194304"
	}

	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	fakeBin := filepath.Join(root, "bin")
	home := filepath.Join(root, "home")
	pressHome := filepath.Join(home, "printing-press")
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "cmd", "cli-printing-press"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "internal", "version"), 0o755))
	require.NoError(t, os.MkdirAll(fakeBin, 0o755))
	require.NoError(t, os.MkdirAll(home, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/press\n\ngo 1.20\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "internal", "version", "version.go"), []byte(`package version

var Version = "`+setupBinaryFloor+`" // x-release-please-version
`), 0o644))
	writeExecutable(t, filepath.Join(repo, "cli-printing-press"), versionScript(setupBinaryFloor))
	writeExecutable(t, filepath.Join(fakeBin, "cli-printing-press"), versionScript(setupBinaryFloor))
	writeExecutable(t, filepath.Join(fakeBin, "curl"), "#!/bin/sh\nexit 1\n")
	writeExecutable(t, filepath.Join(fakeBin, "shasum"), "#!/bin/sh\ncat >/dev/null\necho \"0123456789abcdef  -\"\n")
	writeExecutable(t, filepath.Join(fakeBin, "df"), `#!/bin/sh
echo "Filesystem 1024-blocks Used Available Capacity Mounted on"
echo "fake 9999999 0 ${PP_FAKE_DF_AVAIL_KB:-4194304} 0% /"
`)
	if opts.includeGo {
		writeExecutable(t, filepath.Join(fakeBin, "go"), `#!/bin/sh
case "$1" in
  env)
    if [ "$2" = "GOVERSION" ]; then
      echo "go${PP_FAKE_GO_INSTALLED:-1.26.12}"
      exit 0
    fi
    exit 0
    ;;
  version)
    if [ "$#" -ge 2 ]; then
      echo "$2: go${PP_FAKE_GO_BINARY:-1.26.12}"
    else
      echo "go version go${PP_FAKE_GO_INSTALLED:-1.26.12} test/amd64"
    fi
    exit 0
    ;;
  run)
    exit 0
    ;;
  list)
    exit 1
    ;;
  build)
    exit 0
    ;;
esac
exit 0
`)
	}
	pathValue := fakeBin + string(os.PathListSeparator) + "/usr/bin:/bin:/usr/sbin:/sbin"
	if !opts.includeGo {
		for _, tool := range []string{"awk", "dirname", "git", "head", "sed"} {
			linkHostToolIfNeeded(t, fakeBin, tool)
		}
		pathValue = fakeBin
	}

	gitInit := exec.Command("git", "init")
	gitInit.Dir = repo
	gitInitOutput, err := gitInit.CombinedOutput()
	require.NoError(t, err, string(gitInitOutput))

	skillDir, err := filepath.Abs(filepath.Dir(skill.path))
	require.NoError(t, err)
	// An agent fills this placeholder in before running the block.
	contract := strings.ReplaceAll(setupBlockForSkill(t, skill.path), "<skill-dir>", skillDir)
	scriptPath := filepath.Join(root, "setup-contract.sh")
	writeExecutable(t, scriptPath, "#!/bin/sh\n"+contract)

	env := append(os.Environ(),
		"ARGUMENTS=",
		"HOME="+home,
		"PATH="+pathValue,
		"PRINTING_PRESS_HOME="+pressHome,
		"PP_FAKE_GO_INSTALLED="+opts.goInstalled,
		"PP_FAKE_GO_BINARY="+opts.goBinary,
		"PP_FAKE_DF_AVAIL_KB="+opts.diskAvailableKB,
	)
	if opts.goToolchain != "" {
		env = append(env, "GOTOOLCHAIN="+opts.goToolchain)
	} else {
		env = append(env, "GOTOOLCHAIN=auto")
	}

	cmd := exec.Command("bash", scriptPath)
	cmd.Dir = repo
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	return string(output), err
}

func setupBlockForSkill(t *testing.T, path string) string {
	t.Helper()

	full := readContractFile(t, path)
	var block string
	if strings.Contains(full, "<!-- PRESS_SETUP_CONTRACT_START -->") {
		block = extractContractBlock(t, full)
	} else {
		block = firstBashBlockAfter(t, full, "## Setup")
	}
	block = strings.ReplaceAll(block, "```bash\n", "")
	block = strings.ReplaceAll(block, "\n```", "")
	return block
}

func firstBashBlockAfter(t *testing.T, content, marker string) string {
	t.Helper()

	start := strings.Index(content, marker)
	require.NotEqual(t, -1, start, "missing setup marker %q", marker)
	fenceStart := strings.Index(content[start:], "```bash\n")
	require.NotEqual(t, -1, fenceStart, "missing setup bash fence after %q", marker)
	fenceStart = start + fenceStart + len("```bash\n")
	fenceEnd := strings.Index(content[fenceStart:], "\n```")
	require.NotEqual(t, -1, fenceEnd, "missing setup bash fence end after %q", marker)
	return content[fenceStart : fenceStart+fenceEnd]
}

func substringBetween(t *testing.T, content, start, end string) string {
	t.Helper()

	startIdx := strings.Index(content, start)
	require.NotEqual(t, -1, startIdx, "missing start marker %q", start)
	startIdx += len(start)

	endIdx := strings.Index(content[startIdx:], end)
	require.NotEqual(t, -1, endIdx, "missing end marker %q", end)

	return content[startIdx : startIdx+endIdx]
}

func runGoContractCommand(t *testing.T, dir string, args ...string) {
	t.Helper()

	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOCACHE="+filepath.Join(dir, ".cache", "go-build"))
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, string(output))
}

func runContractScript(t *testing.T, path string, env []string, args ...string) string {
	t.Helper()

	cmd := exec.Command(path, args...)
	cmd.Env = append(os.Environ(), env...)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, string(output))
	return string(output)
}

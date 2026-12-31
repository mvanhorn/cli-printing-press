package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/version"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"
	"gopkg.in/yaml.v3"
)

func TestGoreleaserLdflagsTargetMatchesVersionVar(t *testing.T) {
	// Keep the release configuration pointed at the version variable used by the binary.
	data, err := os.ReadFile("../../.goreleaser.yaml")
	require.NoError(t, err)

	var config struct {
		Builds []struct {
			Ldflags []string `yaml:"ldflags"`
		} `yaml:"builds"`
	}
	require.NoError(t, yaml.Unmarshal(data, &config))
	require.NotEmpty(t, config.Builds)

	ldflags := strings.Join(config.Builds[0].Ldflags, " ")
	assert.Contains(t, ldflags,
		"github.com/mvanhorn/cli-printing-press/v4/internal/version.Version",
		"goreleaser ldflags must target internal/version.Version")
}

func TestReleasePleaseAnnotationExists(t *testing.T) {
	// release-please uses the x-release-please-version annotation
	// to find and bump the hardcoded version. If the annotation is
	// removed, release-please silently stops updating it.
	data, err := os.ReadFile("../version/version.go")
	require.NoError(t, err)

	assert.Contains(t, string(data), "x-release-please-version",
		"version.go must have x-release-please-version annotation for automated version bumps")
}

func TestVersionConsistencyAcrossFiles(t *testing.T) {
	// The plugin's version lives in exactly two places:
	//   - .claude-plugin/plugin.json ($.version)
	//   - internal/version/version.go (Version const, ldflags target)
	// release-please keeps both in lockstep; this test catches manual drift.
	//
	// marketplace.json intentionally does NOT carry a per-plugin version —
	// its $.metadata.version describes the marketplace format itself, not
	// any individual plugin entry. If either of those separate versions
	// ever needs to be asserted, add its own test; do not re-couple them
	// here.

	pluginData, err := os.ReadFile("../../.claude-plugin/plugin.json")
	require.NoError(t, err)

	var plugin struct {
		Version string `json:"version"`
	}
	require.NoError(t, json.Unmarshal(pluginData, &plugin))

	assert.Equal(t, plugin.Version, version.Version,
		"plugin.json and version.go hardcoded version must match")
}

func TestInternalSkillMinimumBinaryVersions(t *testing.T) {
	// min-binary-version is the skill-requires-binary floor. Sibling skills
	// that do not document newer binary capabilities stay on the major
	// baseline. printing-press moves when its phase text depends on a newer
	// release; frontmatter, the setup comment, and _min_binary_version= must
	// match. printing-press-publish moves when its text does: Step 4.5 passes
	// --reuse-live-happy-path, and Step 6 reads base_dir_drift. Skill frontmatter `version` is the reverse contract (see
	// TestPrintingPressSkillVersionMatchesBinaryFloor).
	majorFloor := fmt.Sprintf("%d.0.0", majorVersion(t, version.Version))
	const liveHappyPathFloor = "4.33.0"
	const dogfoodHoldReceiptFloor = "4.33.5"
	const reuseLiveHappyPathFloor = "4.34.3"
	const postAcceptanceShipcheckFloor = "4.35.2"
	const phase5SkipWriterFloor = "4.35.4"
	const polishRetryReceiptFloor = "4.36.3"
	const baseDirDriftFloor = "4.36.3"
	const appSniffFloor = "4.37.0"
	paths := []struct {
		frontmatter string
		setup       string
	}{
		{"../../skills/printing-press/SKILL.md", "../../skills/printing-press/phases/01-preflight.md"},
		{"../../skills/printing-press-polish/SKILL.md", "../../skills/printing-press-polish/SKILL.md"},
		{"../../skills/printing-press-publish/SKILL.md", "../../skills/printing-press-publish/SKILL.md"},
		{"../../skills/printing-press-score/SKILL.md", "../../skills/printing-press-score/SKILL.md"},
	}

	frontmatterRe := regexp.MustCompile(`(?m)^min-binary-version:\s*"?([^"\n]+)"?\s*$`)
	commentRe := regexp.MustCompile(`(?m)^# min-binary-version:\s*([^\s]+)\s*$`)
	assignRe := regexp.MustCompile(`(?m)^_min_binary_version=([^\s]+)\s*$`)
	for _, paths := range paths {
		t.Run(paths.frontmatter, func(t *testing.T) {
			data, err := os.ReadFile(paths.frontmatter)
			require.NoError(t, err)
			content := string(data)

			frontmatter := frontmatterRe.FindStringSubmatch(content)
			require.Len(t, frontmatter, 2, "skill must declare min-binary-version frontmatter")
			require.True(t, semver.IsValid("v"+frontmatter[1]), "min-binary-version must be major.minor.patch")

			setupData, err := os.ReadFile(paths.setup)
			require.NoError(t, err)
			comment := commentRe.FindStringSubmatch(string(setupData))
			require.Len(t, comment, 2, "setup contract must duplicate min-binary-version")
			assert.Equal(t, frontmatter[1], comment[1])

			if paths.frontmatter == "../../skills/printing-press/SKILL.md" {
				assert.False(t, semver.Compare("v"+frontmatter[1], "v"+liveHappyPathFloor) < 0,
					"printing-press min-binary-version must cover pp:live-happy-path (%s)", liveHappyPathFloor)
				assert.False(t, semver.Compare("v"+frontmatter[1], "v"+dogfoodHoldReceiptFloor) < 0,
					"printing-press min-binary-version must cover the dogfood hold archive handoff (%s)", dogfoodHoldReceiptFloor)
				assert.False(t, semver.Compare("v"+frontmatter[1], "v"+postAcceptanceShipcheckFloor) < 0,
					"printing-press min-binary-version must cover read-only shipcheck verify after a valid phase5 acceptance marker (%s)", postAcceptanceShipcheckFloor)
				assert.False(t, semver.Compare("v"+frontmatter[1], "v"+phase5SkipWriterFloor) < 0,
					"printing-press min-binary-version must cover dogfood --write-skip (%s)", phase5SkipWriterFloor)
				assert.False(t, semver.Compare("v"+frontmatter[1], "v"+appSniffFloor) < 0,
					"printing-press min-binary-version must cover app-sniff (%s)", appSniffFloor)
				assert.False(t, semver.Compare("v"+frontmatter[1], "v"+polishRetryReceiptFloor) < 0,
					"printing-press min-binary-version must cover the polish retry handoff (%s)", polishRetryReceiptFloor)
				assign := assignRe.FindStringSubmatch(string(setupData))
				require.Len(t, assign, 2, "setup contract must assign _min_binary_version")
				assert.Equal(t, frontmatter[1], assign[1])
				return
			}
			if paths.frontmatter == "../../skills/printing-press-publish/SKILL.md" {
				assert.False(t, semver.Compare("v"+frontmatter[1], "v"+reuseLiveHappyPathFloor) < 0,
					"printing-press-publish min-binary-version must cover --reuse-live-happy-path (%s)", reuseLiveHappyPathFloor)
				assert.False(t, semver.Compare("v"+frontmatter[1], "v"+phase5SkipWriterFloor) < 0,
					"printing-press-publish min-binary-version must cover dogfood --write-skip (%s)", phase5SkipWriterFloor)
				assert.False(t, semver.Compare("v"+frontmatter[1], "v"+baseDirDriftFloor) < 0,
					"printing-press-publish min-binary-version must cover publish package --base-dir drift (%s)", baseDirDriftFloor)
				return
			}
			assert.Equal(t, majorFloor, frontmatter[1])
		})
	}
}

func TestPrintingPressSkillVersionMatchesBinaryFloor(t *testing.T) {
	skillData, err := os.ReadFile("../../skills/printing-press/SKILL.md")
	require.NoError(t, err)
	setupData, err := os.ReadFile("../../skills/printing-press/phases/01-preflight.md")
	require.NoError(t, err)

	versionRe := regexp.MustCompile(`(?m)^version:\s*"?([^"\n]+)"?\s*$`)
	commentRe := regexp.MustCompile(`(?m)^# skill-version:\s*([^\s]+)\s*$`)
	assignRe := regexp.MustCompile(`(?m)^_this_skill_version=([^\s]+)\s*$`)

	frontmatter := versionRe.FindStringSubmatch(string(skillData))
	require.Len(t, frontmatter, 2, "printing-press skill must declare version frontmatter")
	assert.Equal(t, MinSkillVersion, frontmatter[1])

	comment := commentRe.FindStringSubmatch(string(setupData))
	require.Len(t, comment, 2, "setup contract must duplicate skill-version")
	assert.Equal(t, frontmatter[1], comment[1])

	assign := assignRe.FindStringSubmatch(string(setupData))
	require.Len(t, assign, 2, "setup contract must assign _this_skill_version")
	assert.Equal(t, frontmatter[1], assign[1])
}

func TestMarketplaceJSONHasNoPluginVersion(t *testing.T) {
	// Guard against a reviewer (or release-please misconfiguration) re-adding
	// a per-plugin version field to marketplace.json. Plugin versions live
	// only in plugin.json; this file catalogs plugins, not their versions.
	marketData, err := os.ReadFile("../../.claude-plugin/marketplace.json")
	require.NoError(t, err)

	var market struct {
		Plugins []map[string]any `json:"plugins"`
	}
	require.NoError(t, json.Unmarshal(marketData, &market))
	require.NotEmpty(t, market.Plugins)

	for i, p := range market.Plugins {
		if _, has := p["version"]; has {
			t.Errorf("marketplace.json plugins[%d] should not declare a version (belongs in plugin.json only)", i)
		}
	}
}

func TestModulePathMatchesMajorVersion(t *testing.T) {
	// Go's Semantic Import Versioning rule (https://go.dev/ref/mod#major-version-suffixes)
	// requires that any module at v2 or higher embed `/vN` as a suffix on its
	// module path AND in every internal import. If the module path drifts
	// from the source-of-truth Version constant, `go install …@latest`
	// silently resolves to a pseudo-version derived from the highest
	// compatible tag, and the installed binary reports the wrong version.
	//
	// This test is the tripwire: when release-please proposes a major bump
	// (e.g. v2 → v3), this test fails until go.mod is also updated to the
	// new /vN and every internal import is rewritten.

	data, err := os.ReadFile("../../go.mod")
	require.NoError(t, err)

	mf, err := modfile.Parse("go.mod", data, nil)
	require.NoError(t, err)
	require.NotNil(t, mf.Module, "go.mod must declare a module")

	major := majorVersion(t, version.Version)
	wantSuffix := ""
	if major >= 2 {
		wantSuffix = fmt.Sprintf("/v%d", major)
	}

	got := mf.Module.Mod.Path
	if wantSuffix == "" {
		assert.NotRegexp(t, regexp.MustCompile(`/v\d+$`), got,
			"v0/v1 modules must not have a /vN suffix")
	} else {
		assert.True(t, strings.HasSuffix(got, wantSuffix),
			"version.go is at v%d but go.mod path %q is missing %q suffix — see https://go.dev/ref/mod#major-version-suffixes",
			major, got, wantSuffix)
	}
}

func majorVersion(t *testing.T, v string) int {
	t.Helper()
	parts := strings.SplitN(v, ".", 2)
	require.NotEmpty(t, parts[0], "Version must have a major component")
	major, err := strconv.Atoi(parts[0])
	require.NoError(t, err, "Version major %q must be an integer", parts[0])
	return major
}

func TestPlansDirectoryGitignored(t *testing.T) {
	// The cli-printing-press repo is public. Plans in docs/plans/ frequently
	// describe in-progress, unreleased, or third-party-collaborator work that
	// should not be world-readable. The /docs/plans/ gitignore line enforces
	// this; if someone removes it in a cleanup commit, plans silently start
	// landing on GitHub again.
	//
	// See AGENTS.md "Plan documents stay local" for the rule.
	data, err := os.ReadFile("../../.gitignore")
	require.NoError(t, err)

	gitignore := string(data)
	assert.Contains(t, gitignore, "\n/docs/plans/",
		".gitignore must ignore /docs/plans/ — see AGENTS.md 'Plan documents stay local'")
}

func TestPRTitleWorkflowAllowsReleasePleaseScope(t *testing.T) {
	// release-please uses the target branch as the conventional-commit scope
	// for generated release PR titles, e.g. chore(main): release 2.2.0.
	// The PR title workflow must accept that scope. Two valid configurations:
	//   - explicit scopes allow-list containing "main"
	//   - no allow-list at all (any scope passes), with requireScope: true
	// PR #463 removed the allow-list to stop friction with package-name
	// scopes like `regenmerge`; this test pins both shapes as acceptable.
	data, err := os.ReadFile("../../.github/workflows/pr-title.yml")
	require.NoError(t, err)

	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Uses string         `yaml:"uses"`
				With map[string]any `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(data, &workflow))

	lintJob, ok := workflow.Jobs["lint"]
	require.True(t, ok, "PR title workflow should have a lint job")

	for _, step := range lintJob.Steps {
		if !strings.HasPrefix(step.Uses, "amannn/action-semantic-pull-request@") {
			continue
		}

		if scopes, ok := step.With["scopes"].(string); ok {
			allowed := map[string]bool{}
			for scope := range strings.FieldsSeq(scopes) {
				allowed[scope] = true
			}
			assert.True(t, allowed["main"], "scope allow-list must include 'main' for release-please PR titles")
			return
		}

		// No allow-list — any scope is accepted, including release-please's "main".
		return
	}

	t.Fatal("PR title workflow should use amannn/action-semantic-pull-request")
}

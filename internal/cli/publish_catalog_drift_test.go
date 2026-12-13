package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/pipeline"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListBaseCatalogDrift(t *testing.T) {
	t.Parallel()

	const (
		sourceModule = "test-pp-cli"
		stagedModule = "github.com/mvanhorn/printing-press-library/library/other/test"
	)

	writeTree := func(t *testing.T, root string, files map[string]string) {
		t.Helper()
		for rel, body := range files {
			full := filepath.Join(root, filepath.FromSlash(rel))
			require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
			require.NoError(t, os.WriteFile(full, []byte(body), 0o644))
		}
	}

	sourceGoMod := "module test-pp-cli\n\ngo 1.24\n"
	stagedGoMod := "module github.com/mvanhorn/printing-press-library/library/other/test\n\ngo 1.24\n"
	neutralMessy := "package client\nimport (\n\"test-pp-cli/internal/cli\"\n\"fmt\"\n)\nfunc CatalogNeutral() {\nfmt.Println(\"neutral\")\n}\n"
	neutralClean := string(pipeline.NormalizePublishCompareContent("internal/client/neutral.go", []byte(neutralMessy), sourceModule, stagedModule))

	t.Run("lists content drift and base-only files", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		staged := t.TempDir()
		source := t.TempDir()
		writeTree(t, source, map[string]string{"go.mod": sourceGoMod})
		writeTree(t, staged, map[string]string{
			"go.mod":                       stagedGoMod,
			"internal/client/neutral.go":   neutralClean,
			"internal/client/client.go":    "package client\n\nfunc Call() string { return \"source\" }\n",
			"internal/cli/version.go":      "package cli\n\nvar version = \"0.0.0-dev\"\n",
			"internal/cli/new_source.go":   "package cli\n\nfunc NewSource() {}\n",
			"CHANGELOG.md":                 "# source\n",
			".printing-press-release.json": "{}\n",
		})
		writeTree(t, base, map[string]string{
			"go.mod":                          stagedGoMod,
			"internal/client/neutral.go":      neutralMessy,
			"internal/client/client.go":       "package client\n\nfunc Call() string { return \"fleet-pr\" }\n",
			"internal/catalog/fleet_only.go":  "package catalog\n\nfunc FromFleetPR() {}\n",
			"internal/cli/version.go":         "package cli\n\nvar version = \"2026.8.1\"\n",
			"cmd/test-pp-mcp/main.go":         "package main\n\nvar version = \"2026.8.1\"\n\nfunc main() {}\n",
			"CHANGELOG.md":                    "# catalog\n",
			".printing-press-release.json":    "{\"version\":\"1.2.3\"}\n",
			"dogfood-results.json":            "{\"passed\":true}\n",
			"workflow-verify-report.json":     "{\"passed\":true}\n",
			"manifest.json":                   "{\"name\":\"rewritten\"}\n",
			".printing-press-pii-polish.json": "{\"timestamp\":\"then\"}\n",
			".manuscripts/fleet-only.txt":     "catalog manuscript\n",
			"build/host.tar.gz":               "artifact\n",
		})
		// Staged MCP main differs only by the version literal.
		writeTree(t, staged, map[string]string{
			"cmd/test-pp-mcp/main.go": "package main\n\nvar version = \"0.0.0-dev\"\n\nfunc main() {}\n",
		})

		got, err := listBaseCatalogDrift(base, staged, source)
		require.NoError(t, err)
		assert.Equal(t, []string{
			"internal/catalog/fleet_only.go",
			"internal/client/client.go",
		}, got)
	})

	t.Run("version file with other code is drift", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		staged := t.TempDir()
		source := t.TempDir()
		writeTree(t, source, map[string]string{"go.mod": sourceGoMod})
		writeTree(t, staged, map[string]string{
			"go.mod":                  stagedGoMod,
			"internal/cli/version.go": "package cli\n\nvar version = \"0.0.0-dev\"\n\nfunc NewVersionCmd() {}\n",
		})
		writeTree(t, base, map[string]string{
			"go.mod":                  stagedGoMod,
			"internal/cli/version.go": "package cli\n\nvar version = \"2026.8.1\"\n\nfunc NewVersionCmd() { println(\"fleet\") }\n",
		})
		got, err := listBaseCatalogDrift(base, staged, source)
		require.NoError(t, err)
		assert.Equal(t, []string{"internal/cli/version.go"}, got)
	})

	t.Run("base-only version declaration is ignored", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		staged := t.TempDir()
		source := t.TempDir()
		writeTree(t, source, map[string]string{"go.mod": sourceGoMod})
		writeTree(t, staged, map[string]string{"go.mod": stagedGoMod})
		writeTree(t, base, map[string]string{
			"go.mod":                  stagedGoMod,
			"internal/cli/version.go": "package cli\n\n// version is stamped by the release workflow.\nvar version = \"2026.8.1\"\n",
		})
		got, err := listBaseCatalogDrift(base, staged, source)
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("base-only version file with code is drift", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		staged := t.TempDir()
		source := t.TempDir()
		writeTree(t, source, map[string]string{"go.mod": sourceGoMod})
		writeTree(t, staged, map[string]string{"go.mod": stagedGoMod})
		writeTree(t, base, map[string]string{
			"go.mod":                  stagedGoMod,
			"internal/cli/version.go": "package cli\n\nvar version = \"2026.8.1\"\n\nfunc NewVersionCmd() {}\n",
		})
		got, err := listBaseCatalogDrift(base, staged, source)
		require.NoError(t, err)
		assert.Equal(t, []string{"internal/cli/version.go"}, got)
	})

	t.Run("file named like a skipped directory is drift", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		staged := t.TempDir()
		source := t.TempDir()
		writeTree(t, source, map[string]string{"go.mod": sourceGoMod})
		writeTree(t, staged, map[string]string{"go.mod": stagedGoMod})
		require.NoError(t, os.WriteFile(filepath.Join(base, ".manuscripts"), []byte("not a dir\n"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(base, "build"), []byte("not a dir\n"), 0o644))
		got, err := listBaseCatalogDrift(base, staged, source)
		require.NoError(t, err)
		assert.Equal(t, []string{".manuscripts", "build"}, got)
	})

	t.Run("nested manifest is not the packaging rewrite", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		staged := t.TempDir()
		source := t.TempDir()
		writeTree(t, source, map[string]string{"go.mod": sourceGoMod})
		writeTree(t, staged, map[string]string{"go.mod": stagedGoMod})
		writeTree(t, base, map[string]string{
			"go.mod":                 stagedGoMod,
			"internal/manifest.json": "{\"fleet\":true}\n",
		})
		got, err := listBaseCatalogDrift(base, staged, source)
		require.NoError(t, err)
		assert.Equal(t, []string{"internal/manifest.json"}, got)
	})

	t.Run("previous library module path is not drift", func(t *testing.T) {
		t.Parallel()
		const previous = "github.com/mvanhorn/printing-press-library/library/productivity/test"
		base := t.TempDir()
		staged := t.TempDir()
		source := t.TempDir()
		writeTree(t, source, map[string]string{"go.mod": sourceGoMod})
		writeTree(t, base, map[string]string{
			"go.mod":                    "module " + previous + "\n\ngo 1.24\n",
			"internal/client/client.go": "package client\n\nimport \"" + previous + "/internal/cli\"\n\nfunc Call() {}\n",
		})
		writeTree(t, staged, map[string]string{
			"go.mod":                    stagedGoMod,
			"internal/client/client.go": "package client\n\nimport \"" + stagedModule + "/internal/cli\"\n\nfunc Call() {}\n",
		})
		got, err := listBaseCatalogDrift(base, staged, source)
		require.NoError(t, err)
		assert.Empty(t, got)

		writeTree(t, base, map[string]string{
			"internal/client/client.go": "package client\n\nimport \"" + previous + "/internal/cli\"\n\nfunc Call() {}\n\nfunc FromFleetPR() {}\n",
		})
		got, err = listBaseCatalogDrift(base, staged, source)
		require.NoError(t, err)
		assert.Equal(t, []string{"internal/client/client.go"}, got)
	})

	t.Run("identical trees are empty", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		staged := t.TempDir()
		source := t.TempDir()
		files := map[string]string{
			"go.mod":                    stagedGoMod,
			"internal/client/client.go": "package client\n\nfunc Call() string { return \"same\" }\n",
		}
		writeTree(t, source, map[string]string{"go.mod": sourceGoMod})
		writeTree(t, base, files)
		writeTree(t, staged, files)
		got, err := listBaseCatalogDrift(base, staged, source)
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("directory replaced by a file is drift", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		staged := t.TempDir()
		source := t.TempDir()
		writeTree(t, source, map[string]string{"go.mod": sourceGoMod})
		writeTree(t, base, map[string]string{
			"go.mod":          stagedGoMod,
			"docs/example.md": "catalog page\n",
		})
		writeTree(t, staged, map[string]string{
			"go.mod": stagedGoMod,
			"docs":   "not a directory\n",
		})
		got, err := listBaseCatalogDrift(base, staged, source)
		require.NoError(t, err)
		assert.Equal(t, []string{"docs"}, got)
	})

	t.Run("file replaced by a directory is drift", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		staged := t.TempDir()
		source := t.TempDir()
		writeTree(t, source, map[string]string{"go.mod": sourceGoMod})
		writeTree(t, base, map[string]string{
			"go.mod": stagedGoMod,
			"docs":   "catalog file\n",
		})
		writeTree(t, staged, map[string]string{
			"go.mod":          stagedGoMod,
			"docs/example.md": "packaged page\n",
		})
		got, err := listBaseCatalogDrift(base, staged, source)
		require.NoError(t, err)
		assert.Equal(t, []string{"docs"}, got)
	})

	t.Run("missing base is an error", func(t *testing.T) {
		t.Parallel()
		_, err := listBaseCatalogDrift(filepath.Join(t.TempDir(), "missing"), t.TempDir(), t.TempDir())
		require.Error(t, err)
	})

	t.Run("staged path that is not a directory is an error", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		stagedFile := filepath.Join(t.TempDir(), "not-a-dir")
		require.NoError(t, os.WriteFile(stagedFile, []byte("x"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(base, "note.txt"), []byte("note\n"), 0o644))
		_, err := listBaseCatalogDrift(base, stagedFile, t.TempDir())
		require.Error(t, err)
		assert.NotErrorIs(t, err, os.ErrNotExist)
	})
}

func TestListBaseCatalogDriftSymlinks(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	staged := t.TempDir()
	source := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(source, "go.mod"), []byte("module test-pp-cli\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(base, "go.mod"), []byte("module github.com/example/test\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(staged, "go.mod"), []byte("module github.com/example/test\n"), 0o644))

	if err := os.Symlink("only-base", filepath.Join(base, "base-link")); err != nil {
		t.Skipf("cannot create symlink in this environment: %v", err)
	}
	require.NoError(t, os.Symlink("same", filepath.Join(base, "both-link")))
	require.NoError(t, os.Symlink("same", filepath.Join(staged, "both-link")))
	require.NoError(t, os.Symlink("catalog-target", filepath.Join(base, "changed-link")))
	require.NoError(t, os.Symlink("staged-target", filepath.Join(staged, "changed-link")))
	require.NoError(t, os.Symlink("catalog-target", filepath.Join(base, "link-vs-file")))
	require.NoError(t, os.WriteFile(filepath.Join(staged, "link-vs-file"), []byte("file\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(base, "regular.go"), []byte("package p\n"), 0o644))
	require.NoError(t, os.Symlink("elsewhere", filepath.Join(staged, "regular.go")))

	got, err := listBaseCatalogDrift(base, staged, source)
	require.NoError(t, err)
	assert.Equal(t, []string{"base-link", "changed-link", "link-vs-file", "regular.go"}, got)
}

func TestListBaseCatalogDriftFollowsSymlinkedBase(t *testing.T) {
	t.Parallel()

	realBase := t.TempDir()
	staged := t.TempDir()
	source := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(source, "go.mod"), []byte("module test-pp-cli\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(realBase, "go.mod"), []byte("module github.com/example/test\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(staged, "go.mod"), []byte("module github.com/example/test\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(realBase, "fleet.go"), []byte("package p\n\nfunc FromFleetPR() {}\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(staged, "fleet.go"), []byte("package p\n\nfunc FromSource() {}\n"), 0o644))

	link := filepath.Join(t.TempDir(), "entry")
	if err := os.Symlink(realBase, link); err != nil {
		t.Skipf("cannot create symlink in this environment: %v", err)
	}
	got, err := listBaseCatalogDrift(link, staged, source)
	require.NoError(t, err)
	assert.Equal(t, []string{"fleet.go"}, got)
}

func TestFormatBaseCatalogDriftWarning(t *testing.T) {
	t.Parallel()

	one := formatBaseCatalogDriftWarning([]string{"internal/client/client.go"})
	assert.Contains(t, one, "1 file that differs")
	assert.NotContains(t, one, "1 files")
	assert.Contains(t, one, "  internal/client/client.go\n")

	two := formatBaseCatalogDriftWarning([]string{"a.go", "b.go"})
	assert.Contains(t, two, "2 files that differ")
	assert.Contains(t, two, "  a.go\n")
	assert.Contains(t, two, "  b.go\n")
}

func TestPublishPackageBaseDirCatalogDrift(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	require.NoError(t, os.MkdirAll(filepath.Join(cliDir, "internal", "client"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "internal", "client", "client.go"), []byte("package client\n\nfunc Call() string { return \"source\" }\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "internal", "client", "neutral.go"), []byte("package client\n\nimport (\n\t\"fmt\"\n\n\t\"test-pp-cli/internal/cli\"\n)\n\nfunc CatalogNeutral() {\n\tfmt.Println(\"neutral\")\n}\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "internal", "cli", "version.go"), []byte("package cli\n\nvar version = \"0.0.0-dev\"\n"), 0o644))

	const modulePath = "github.com/mvanhorn/printing-press-library/library/other/test"
	packageArgs := func(target, base string) []string {
		args := []string{
			"package", "--dir", cliDir, "--category", "other", "--target", target,
			"--module-path", modulePath, "--json",
		}
		if base != "" {
			args = append(args, "--base-dir", base)
		}
		return args
	}
	run := func(t *testing.T, target, base string) (PackageResult, string) {
		t.Helper()
		cmd := newPublishCmd()
		cmd.SetArgs(packageArgs(target, base))
		stdout, stderr, err := runWithCapturedStdoutAndStderr(t, cmd.Execute)
		require.NoError(t, err)
		var result PackageResult
		require.NoError(t, json.Unmarshal([]byte(stdout), &result))
		assert.NotContains(t, stdout, "would overwrite them")
		return result, stderr
	}

	firstTarget := filepath.Join(t.TempDir(), "staging")
	first, firstErr := run(t, firstTarget, "")
	assert.Empty(t, first.BaseDirDrift)
	assert.NotContains(t, firstErr, "would overwrite them")

	base := t.TempDir()
	require.NoError(t, pipeline.CopyDir(first.StagedDir, base))

	matchedTarget := filepath.Join(t.TempDir(), "staging")
	matched, matchedErr := run(t, matchedTarget, base)
	assert.Empty(t, matched.BaseDirDrift)
	assert.NotContains(t, matchedErr, "would overwrite them")

	clientPath := filepath.Join(base, "internal", "client", "client.go")
	require.NoError(t, os.WriteFile(clientPath, []byte("package client\n\nfunc Call() string { return \"fleet-pr\" }\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(base, "internal", "catalog"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(base, "internal", "catalog", "fleet_only.go"), []byte("package catalog\n\nfunc FromFleetPR() {}\n"), 0o644))
	// gofmt keeps an existing import-group blank line; it does not insert one.
	// The short path sits in the third-party group only after the rewrite.
	require.NoError(t, os.WriteFile(filepath.Join(base, "internal", "client", "neutral.go"), []byte("package client\nimport (\n\"fmt\"\n\n\"test-pp-cli/internal/cli\"\n)\nfunc CatalogNeutral() {\nfmt.Println(\"neutral\")\n}\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(base, "internal", "cli", "version.go"), []byte("package cli\n\nvar version = \"2026.8.1\"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(base, "CHANGELOG.md"), []byte("# Changelog\n\n## 1.2.3\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(base, ".printing-press-release.json"), []byte("{\"version\":\"1.2.3\",\"source_commit\":\"abc\"}\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(base, "dogfood-results.json"), []byte("{\"passed\":true}\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(base, ".manuscripts", "fleet-only.txt"), []byte("catalog only\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(base, "build"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(base, "build", "host.tar.gz"), []byte("artifact"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "internal", "cli", "new_source.go"), []byte("package cli\n\nfunc NewSource() {}\n"), 0o644))

	driftTarget := filepath.Join(t.TempDir(), "staging")
	got, stderr := run(t, driftTarget, base)
	assert.Equal(t, []string{
		"internal/catalog/fleet_only.go",
		"internal/client/client.go",
	}, got.BaseDirDrift)
	assert.Contains(t, stderr, "warning: --base-dir has 2 files that differ")
	assert.Contains(t, stderr, "  internal/catalog/fleet_only.go\n")
	assert.Contains(t, stderr, "  internal/client/client.go\n")
	assert.NotContains(t, stderr, "neutral.go")
	assert.NotContains(t, stderr, "CHANGELOG.md")
	assert.NotContains(t, stderr, ".printing-press-release.json")
	assert.NotContains(t, stderr, "dogfood-results.json")
	assert.NotContains(t, stderr, "version.go")
	assert.NotContains(t, stderr, "new_source.go")
	assert.NotContains(t, stderr, "fleet-only.txt")
}

func TestPublishPackageBaseDirScanErrorCleansStaging(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)

	previous := compareBaseCatalogDrift
	compareBaseCatalogDrift = func(string, string, string) ([]string, error) {
		return nil, errors.New("scan failed")
	}
	t.Cleanup(func() { compareBaseCatalogDrift = previous })

	target := filepath.Join(t.TempDir(), "staging")
	cmd := newPublishCmd()
	cmd.SetArgs([]string{
		"package", "--dir", cliDir, "--category", "other", "--target", target,
		"--base-dir", t.TempDir(),
		"--module-path", "github.com/mvanhorn/printing-press-library/library/other/test",
		"--json",
	})
	_, err := runWithCapturedStdout(t, cmd.Execute)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "comparing --base-dir with the staged package")
	assert.Contains(t, err.Error(), "scan failed")
	_, statErr := os.Stat(target)
	assert.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestPublishPackageDestContentDriftDoesNotWarn(t *testing.T) {
	home := setLibraryTestEnv(t)
	cliDir := filepath.Join(home, "library", "test-pp-cli")
	writePublishableTestCLI(t, cliDir)
	stubPublishPackageValidation(t)
	require.NoError(t, os.MkdirAll(filepath.Join(cliDir, "internal", "extra"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "internal", "extra", "note.go"), []byte("package extra\n\nfunc Note() string { return \"source\" }\n"), 0o644))

	destDir := filepath.Join(t.TempDir(), "publish-repo")
	mirrorNote := filepath.Join(destDir, "library", "other", "test", "internal", "extra")
	require.NoError(t, os.MkdirAll(mirrorNote, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(mirrorNote, "note.go"), []byte("package extra\n\nfunc Note() string { return \"catalog\" }\n"), 0o644))

	cmd := newPublishCmd()
	cmd.SetArgs([]string{
		"package", "--dir", cliDir, "--category", "other", "--dest", destDir,
		"--module-path", "github.com/mvanhorn/printing-press-library/library/other/test",
		"--json",
	})
	stdout, stderr, err := runWithCapturedStdoutAndStderr(t, cmd.Execute)
	require.NoError(t, err)
	var result PackageResult
	require.NoError(t, json.Unmarshal([]byte(stdout), &result))
	assert.Empty(t, result.BaseDirDrift)
	assert.NotContains(t, stderr, "would overwrite them")
	got, readErr := os.ReadFile(filepath.Join(result.StagedDir, "internal", "extra", "note.go"))
	require.NoError(t, readErr)
	assert.Contains(t, string(got), "return \"source\"")
}

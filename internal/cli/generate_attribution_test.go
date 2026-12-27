package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mvanhorn/cli-printing-press/v4/internal/pipeline"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

var generatedSkillAuthorRe = regexp.MustCompile(`(?m)^author:\s*"(.*)"\s*$`)
var generatedGoCopyrightHolderRe = regexp.MustCompile(`(?m)^//\s*Copyright\s+\d+\s+(.+?)\.\s+Licensed under Apache-2\.0`)

func TestGenerateCmdForcePreservesHandleFormAttribution(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("PRINTING_PRESS_HOME", tmp)

	specPath := filepath.Join(tmp, "spec.yaml")
	outputDir := filepath.Join(tmp, "attrapp")
	writeAttributionTestSpec(t, specPath, "attrapp")

	run := func() {
		cmd := newGenerateCmd()
		cmd.SetArgs([]string{"--spec", specPath, "--output", outputDir, "--validate=false", "--force"})
		require.NoError(t, cmd.Execute())
	}
	run()
	rewriteCLIAttributionToHandleForm(t, outputDir, "published-handle")

	run()

	year := fmt.Sprint(time.Now().Year())
	assertCLIAttribution(t, outputDir, year, "published-handle and contributors", "published-handle")
	runGoCommandForCLITest(t, outputDir, "mod", "tidy")
	runGoCommandForCLITest(t, outputDir, "build", "./...")
}

func TestGenerateCmdReprintPreservesLibraryHandleFormAttribution(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("PRINTING_PRESS_HOME", tmp)

	specPath := filepath.Join(tmp, "spec.yaml")
	writeAttributionTestSpec(t, specPath, "libattr")

	libDir := filepath.Join(pipeline.PublishedLibraryRoot(), "libattr")
	require.NoError(t, os.MkdirAll(libDir, 0o755))
	cmd := newGenerateCmd()
	cmd.SetArgs([]string{"--spec", specPath, "--output", libDir, "--validate=false", "--force"})
	require.NoError(t, cmd.Execute())
	rewriteCLIAttributionToHandleForm(t, libDir, "published-handle")
	require.NoError(t, pipeline.WriteCLIManifest(libDir, pipeline.CLIManifest{
		SchemaVersion: pipeline.CurrentCLIManifestSchemaVersion,
		APIName:       "libattr",
		CLIName:       "libattr-pp-cli",
		Creator:       &spec.Person{Handle: "published-handle", Name: "Published Person"},
		Owner:         "published-handle",
		Printer:       "published-handle",
		PrinterName:   "Published Person",
	}))

	workDir := filepath.Join(tmp, "work", "libattr")
	reprint := newGenerateCmd()
	reprint.SetArgs([]string{"--spec", specPath, "--output", workDir, "--validate=false", "--force"})
	require.NoError(t, reprint.Execute())

	year := fmt.Sprint(time.Now().Year())
	assertCLIAttribution(t, workDir, year, "published-handle and contributors", "published-handle")
	assert.Contains(t, readCLIFile(t, filepath.Join(workDir, "NOTICE")), "Created by Published Person (@published-handle).")
	runGoCommandForCLITest(t, workDir, "mod", "tidy")
	runGoCommandForCLITest(t, workDir, "build", "./...")
}

func TestGenerateCmdFreshPrintKeepsDisplayNameAttribution(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("PRINTING_PRESS_HOME", tmp)

	specPath := filepath.Join(tmp, "spec.yaml")
	outputDir := filepath.Join(tmp, "freshattr")
	writeAttributionTestSpec(t, specPath, "freshattr")

	cmd := newGenerateCmd()
	cmd.SetArgs([]string{"--spec", specPath, "--output", outputDir, "--validate=false"})
	require.NoError(t, cmd.Execute())

	manifest := readCLIManifestCreator(t, outputDir)
	require.NotEmpty(t, manifest.Name)
	year := fmt.Sprint(time.Now().Year())
	assertCLIAttribution(t, outputDir, year, manifest.Name+" and contributors", manifest.Name)
	assert.NotEqual(t, "published-handle", generatedSkillAuthor(t, outputDir))
	runGoCommandForCLITest(t, outputDir, "mod", "tidy")
	runGoCommandForCLITest(t, outputDir, "build", "./...")
}

func writeAttributionTestSpec(t *testing.T, path, name string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, `name: %s
description: Attribution API
version: 0.1.0
base_url: https://api.example.com
auth:
  type: none
config:
  format: toml
  path: ~/.config/%s-pp-cli/config.toml
resources:
  items:
    description: Manage items
    endpoints:
      list:
        method: GET
        path: /items
        description: List items
`, name, name), 0o644))
}

func rewriteCLIAttributionToHandleForm(t *testing.T, dir, handle string) {
	t.Helper()
	holder := generatedCopyrightHolder(t, dir)
	author := generatedSkillAuthor(t, dir)
	require.NotEmpty(t, holder)
	require.NotEmpty(t, author)
	handleHolder := handle + " and contributors"
	replaceCLIFile(t, filepath.Join(dir, "internal", "cli", "root.go"), holder, handleHolder)
	replaceCLIFile(t, filepath.Join(dir, "LICENSE"), holder, handleHolder)
	replaceCLIFile(t, filepath.Join(dir, "NOTICE"), holder, handleHolder)
	replaceCLIFile(t, filepath.Join(dir, "SKILL.md"), fmt.Sprintf("author: %q", author), fmt.Sprintf("author: %q", handle))
}

func assertCLIAttribution(t *testing.T, dir, year, holder, skillAuthor string) {
	t.Helper()
	assert.Contains(t, readCLIFile(t, filepath.Join(dir, "internal", "cli", "root.go")), fmt.Sprintf("// Copyright %s %s.", year, holder))
	assert.Contains(t, readCLIFile(t, filepath.Join(dir, "LICENSE")), fmt.Sprintf("Copyright %s %s", year, holder))
	assert.Contains(t, readCLIFile(t, filepath.Join(dir, "NOTICE")), fmt.Sprintf("Copyright %s %s", year, holder))
	assert.Equal(t, skillAuthor, generatedSkillAuthor(t, dir))
}

func generatedCopyrightHolder(t *testing.T, dir string) string {
	t.Helper()
	m := generatedGoCopyrightHolderRe.FindStringSubmatch(readCLIFile(t, filepath.Join(dir, "internal", "cli", "root.go")))
	require.Len(t, m, 2)
	return strings.TrimSpace(m[1])
}

func generatedSkillAuthor(t *testing.T, dir string) string {
	t.Helper()
	m := generatedSkillAuthorRe.FindStringSubmatch(readCLIFile(t, filepath.Join(dir, "SKILL.md")))
	require.Len(t, m, 2)
	var author string
	require.NoError(t, yaml.Unmarshal([]byte(`"`+m[1]+`"`), &author))
	return author
}

func readCLIManifestCreator(t *testing.T, dir string) spec.Person {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, ".printing-press.json"))
	require.NoError(t, err)
	var manifest struct {
		Creator spec.Person `json:"creator"`
	}
	require.NoError(t, json.Unmarshal(data, &manifest))
	return manifest.Creator
}

func replaceCLIFile(t *testing.T, path, old, new string) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	updated := strings.ReplaceAll(string(data), old, new)
	require.NotEqual(t, string(data), updated, path+" missing "+old)
	require.NoError(t, os.WriteFile(path, []byte(updated), 0o644))
}

func readCLIFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

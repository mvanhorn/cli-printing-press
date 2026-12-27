package generator

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFreshPrintUsesCreatorDisplayNameAttribution(t *testing.T) {
	t.Parallel()

	outputDir := filepath.Join(t.TempDir(), "acme-pp-cli")
	gen := New(creatorRenderSpec(), outputDir)
	require.NoError(t, gen.Generate())

	year := fmt.Sprint(time.Now().Year())
	assertGeneratedAttribution(t, outputDir, year, "Trevin Chow and contributors", "Trevin Chow")
	assert.Equal(t, "Trevin Chow", gen.Spec.Creator.Name)
	requireGeneratedCompiles(t, outputDir)
}

func TestReprintPreservesHandleFormPublishedAttribution(t *testing.T) {
	t.Parallel()

	outputDir := filepath.Join(t.TempDir(), "acme-pp-cli")
	spec := creatorRenderSpec()
	require.NoError(t, New(spec, outputDir).Generate())
	rewritePublishedAttributionToHandleForm(t, outputDir, "trevin-chow")

	regen := New(creatorRenderSpec(), outputDir)
	require.NoError(t, regen.Generate())

	year := fmt.Sprint(time.Now().Year())
	assertGeneratedAttribution(t, outputDir, year, "trevin-chow and contributors", "trevin-chow")
	assert.Equal(t, "Trevin Chow", regen.Spec.Creator.Name, "manifest creator display name stays put")
	assert.Contains(t, readFile(t, filepath.Join(outputDir, "NOTICE")), "Created by Trevin Chow (@trevin-chow).")
	requireGeneratedCompiles(t, outputDir)
}

func TestReprintPreservesHandleFormFromPreservedCLIDir(t *testing.T) {
	t.Parallel()

	baseDir := filepath.Join(t.TempDir(), "published")
	require.NoError(t, New(creatorRenderSpec(), baseDir).Generate())
	rewritePublishedAttributionToHandleForm(t, baseDir, "trevin-chow")

	outputDir := filepath.Join(t.TempDir(), "fresh")
	gen := New(creatorRenderSpec(), outputDir)
	gen.PreservedCLIDir = baseDir
	require.NoError(t, gen.Generate())

	year := fmt.Sprint(time.Now().Year())
	assertGeneratedAttribution(t, outputDir, year, "trevin-chow and contributors", "trevin-chow")
}

func TestReprintPreservesHandleFormFromAttributionBaseDir(t *testing.T) {
	t.Parallel()

	baseDir := filepath.Join(t.TempDir(), "library")
	require.NoError(t, New(creatorRenderSpec(), baseDir).Generate())
	rewritePublishedAttributionToHandleForm(t, baseDir, "trevin-chow")

	outputDir := filepath.Join(t.TempDir(), "work")
	gen := New(creatorRenderSpec(), outputDir)
	gen.AttributionBaseDir = baseDir
	require.NoError(t, gen.Generate())

	year := fmt.Sprint(time.Now().Year())
	assertGeneratedAttribution(t, outputDir, year, "trevin-chow and contributors", "trevin-chow")
}

func TestReprintDoesNotInheritCrossLineageAttribution(t *testing.T) {
	t.Parallel()

	baseDir := filepath.Join(t.TempDir(), "other")
	other := creatorRenderSpec()
	other.Name = "other"
	require.NoError(t, New(other, baseDir).Generate())
	rewritePublishedAttributionToHandleForm(t, baseDir, "other-handle")
	require.NoError(t, os.WriteFile(filepath.Join(baseDir, ".printing-press.json"), []byte(`{"api_name":"other","creator":{"handle":"other-handle","name":"Other Person"}}`), 0o644))

	outputDir := filepath.Join(t.TempDir(), "acme-pp-cli")
	gen := New(creatorRenderSpec(), outputDir)
	gen.AttributionBaseDir = baseDir
	require.NoError(t, gen.Generate())

	year := fmt.Sprint(time.Now().Year())
	assertGeneratedAttribution(t, outputDir, year, "Trevin Chow and contributors", "Trevin Chow")
	assert.NotContains(t, readFile(t, filepath.Join(outputDir, "SKILL.md")), `author: "other-handle"`)
}

func TestGenerateMCPSurfacePreservesHandleFormCopyright(t *testing.T) {
	t.Parallel()

	outputDir := filepath.Join(t.TempDir(), "acme-pp-cli")
	require.NoError(t, New(creatorRenderSpec(), outputDir).Generate())
	rewritePublishedAttributionToHandleForm(t, outputDir, "trevin-chow")

	gen := New(creatorRenderSpec(), outputDir)
	require.NoError(t, gen.GenerateMCPSurface())

	year := fmt.Sprint(time.Now().Year())
	pagecursor := readFile(t, filepath.Join(outputDir, "internal", "cli", "pagecursor.go"))
	assert.Contains(t, pagecursor, fmt.Sprintf("// Copyright %s trevin-chow and contributors.", year))
	assert.NotContains(t, pagecursor, "Trevin Chow and contributors")
}

func TestReadPublishedAttributionParsesHandleFormTree(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeHandleFormAttributionTree(t, dir, "acme", "trevin-chow")

	got := readPublishedAttribution(dir, "acme")
	assert.Equal(t, "trevin-chow and contributors", got.copyrightHolder)
	assert.Equal(t, "trevin-chow", got.skillAuthor)
}

func TestReadPublishedAttributionFallsBackToLicenseThenNotice(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "LICENSE"), []byte("   Copyright 2026 license-holder and contributors\n"), 0o644))
	got := readPublishedAttribution(dir, "")
	assert.Equal(t, "license-holder and contributors", got.copyrightHolder)

	require.NoError(t, os.Remove(filepath.Join(dir, "LICENSE")))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "NOTICE"), []byte("acme-pp-cli\nCopyright 2026 notice-holder and contributors\n"), 0o644))
	got = readPublishedAttribution(dir, "")
	assert.Equal(t, "notice-holder and contributors", got.copyrightHolder)
}

func TestReadPublishedAttributionRejectsMissingAndMalformedInputs(t *testing.T) {
	t.Parallel()

	assert.Equal(t, publishedAttribution{}, readPublishedAttribution("", "acme"))
	assert.Equal(t, publishedAttribution{}, readPublishedAttribution(filepath.Join(t.TempDir(), "missing"), "acme"))

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("author: orphan\n"), 0o644))
	got := readPublishedAttribution(dir, "")
	assert.Empty(t, got.skillAuthor)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nauthor: [unterminated\n---\n"), 0o644))
	got = readPublishedAttribution(dir, "")
	assert.Empty(t, got.skillAuthor)
}

func TestCleanPublishedAttributionStringStripsControls(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "trevin-chow", cleanPublishedAttributionString("  trevin-chow\n"))
	assert.Empty(t, cleanPublishedAttributionString("\n\t"))
}

func TestPlanGeneratePreservesExistingCopyrightHolder(t *testing.T) {
	t.Parallel()

	outputDir := filepath.Join(t.TempDir(), "plan-cli")
	plan := &PlanSpec{
		CLIName:     "plancli",
		Description: "plan scaffold",
		Commands:    []PlanCommand{{Name: "ping", Description: "Ping"}},
	}
	require.NoError(t, GenerateFromPlan(plan, outputDir))
	rootPath := filepath.Join(outputDir, "internal", "cli", "root.go")
	root := readFile(t, rootPath)
	holder := parsePublishedGoCopyrightHolder(rootPath)
	require.NotEmpty(t, holder)
	require.NoError(t, os.WriteFile(rootPath, []byte(strings.Replace(root, holder, "plan-handle and contributors", 1)), 0o644))

	require.NoError(t, GenerateFromPlan(plan, outputDir))
	assert.Contains(t, readFile(t, rootPath), "plan-handle and contributors")
}

func assertGeneratedAttribution(t *testing.T, outputDir, year, holder, skillAuthor string) {
	t.Helper()
	rootGo := readFile(t, filepath.Join(outputDir, "internal", "cli", "root.go"))
	assert.Contains(t, rootGo, fmt.Sprintf("// Copyright %s %s.", year, holder))
	license := readFile(t, filepath.Join(outputDir, "LICENSE"))
	assert.Contains(t, license, fmt.Sprintf("Copyright %s %s", year, holder))
	notice := readFile(t, filepath.Join(outputDir, "NOTICE"))
	assert.Contains(t, notice, fmt.Sprintf("Copyright %s %s", year, holder))
	skill := readFile(t, filepath.Join(outputDir, "SKILL.md"))
	assert.Contains(t, skill, fmt.Sprintf("author: %q", skillAuthor))
}

func rewritePublishedAttributionToHandleForm(t *testing.T, dir, handle string) {
	t.Helper()
	displayHolder := "Trevin Chow and contributors"
	handleHolder := handle + " and contributors"

	replaceInFile(t, filepath.Join(dir, "internal", "cli", "root.go"), displayHolder, handleHolder)
	replaceInFile(t, filepath.Join(dir, "LICENSE"), displayHolder, handleHolder)
	replaceInFile(t, filepath.Join(dir, "NOTICE"), displayHolder, handleHolder)
	replaceInFile(t, filepath.Join(dir, "SKILL.md"), `author: "Trevin Chow"`, fmt.Sprintf("author: %q", handle))

	require.NoError(t, os.WriteFile(filepath.Join(dir, ".printing-press.json"), fmt.Appendf(nil, `{"api_name":"acme","creator":{"handle":%q,"name":"Trevin Chow"}}`, handle), 0o644))
}

func writeHandleFormAttributionTree(t *testing.T, dir, apiName, handle string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "internal", "cli"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "internal", "cli", "root.go"), []byte("// Copyright 2026 "+handle+" and contributors. Licensed under Apache-2.0. See LICENSE.\npackage cli\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "LICENSE"), []byte("   Copyright 2026 "+handle+" and contributors\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "NOTICE"), []byte("Copyright 2026 "+handle+" and contributors\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nauthor: \""+handle+"\"\n---\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".printing-press.json"), fmt.Appendf(nil, `{"api_name":%q}`, apiName), 0o644))
}

func replaceInFile(t *testing.T, path, old, new string) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	updated := strings.ReplaceAll(string(data), old, new)
	require.NotEqual(t, string(data), updated, path)
	require.NoError(t, os.WriteFile(path, []byte(updated), 0o644))
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/mcpoverrides"
	"github.com/mvanhorn/cli-printing-press/v4/internal/pipeline"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenerateCmdForceAppliesAndPreservesMCPDescriptionOverrides(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	specPath := filepath.Join(dir, "spec.yaml")
	outputDir := filepath.Join(dir, "tagapp")
	require.NoError(t, os.WriteFile(specPath, []byte(`name: tagapp
description: Tag management API
version: 0.1.0
base_url: https://api.example.com
auth:
  type: none
config:
  format: toml
  path: ~/.config/tagapp-pp-cli/config.toml
resources:
  tags:
    description: Manage tags
    endpoints:
      create:
        method: POST
        path: /tags
        description: Create a tag
        body:
          - name: name
            type: string
            required: true
            description: Tag name
        response:
          type: object
          item: Tag
      list:
        method: GET
        path: /tags
        description: List tags
        response:
          type: array
          item: Tag
`), 0o644))

	runGenerate := func() {
		cmd := newGenerateCmd()
		cmd.SetArgs([]string{
			"--spec", specPath,
			"--output", outputDir,
			"--validate=false",
			"--force",
		})
		require.NoError(t, cmd.Execute())
	}

	// Initial generation without overrides emits raw spec descriptions.
	runGenerate()
	initialTools, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "tools.go"))
	require.NoError(t, err)
	assert.Contains(t, string(initialTools), "Create a tag. Required: name. Returns the new Tag.")

	// Plant mcp-descriptions.json and force-regenerate.
	const overrideV1 = "Create a workspace tag with color metadata. Required: name. Returns the tag id and slug."
	overridePath := filepath.Join(outputDir, mcpoverrides.Filename)
	overrideContentV1 := "{\n  \"descriptions\": {\n    \"tags_create\": \"" + overrideV1 + "\"\n  }\n}\n"
	require.NoError(t, os.WriteFile(overridePath, []byte(overrideContentV1), 0o644))

	runGenerate()

	// Override file itself survives force regen untouched.
	gotOverride, err := os.ReadFile(overridePath)
	require.NoError(t, err)
	assert.Equal(t, overrideContentV1, string(gotOverride))

	// Both internal/mcp/tools.go and tools-manifest.json reflect the override,
	// while non-overridden tools keep spec text and CLI command Short stays spec-derived.
	toolsV1, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "tools.go"))
	require.NoError(t, err)
	assert.Contains(t, string(toolsV1), overrideV1)
	assert.Contains(t, string(toolsV1), "List tags. Returns array of Tag.")

	manifestV1, err := pipeline.ReadToolsManifest(outputDir)
	require.NoError(t, err)
	byNameV1 := map[string]string{}
	for _, tool := range manifestV1.Tools {
		byNameV1[tool.Name] = tool.Description
	}
	assert.Equal(t, overrideV1, byNameV1["tags_create"])
	assert.Equal(t, "List tags. Returns array of Tag.", byNameV1["tags_list"])

	cliCreateSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "tags_create.go"))
	require.NoError(t, err)
	assert.Regexp(t, `Short:\s+"Create a tag"`, string(cliCreateSrc))
	assert.NotContains(t, string(cliCreateSrc), "color metadata")

	// Updating mcp-descriptions.json and force-regenerating again replaces the prior override.
	const overrideV2 = "Create a workspace tag with optional hex color. Required: name. Returns id, slug, and color."
	overrideContentV2 := "{\n  \"descriptions\": {\n    \"tags_create\": \"" + overrideV2 + "\"\n  }\n}\n"
	require.NoError(t, os.WriteFile(overridePath, []byte(overrideContentV2), 0o644))

	runGenerate()

	toolsV2, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "tools.go"))
	require.NoError(t, err)
	assert.Contains(t, string(toolsV2), overrideV2)
	assert.NotContains(t, string(toolsV2), overrideV1)

	manifestV2, err := pipeline.ReadToolsManifest(outputDir)
	require.NoError(t, err)
	for _, tool := range manifestV2.Tools {
		if tool.Name == "tags_create" {
			assert.Equal(t, overrideV2, tool.Description)
		}
	}

	runGoCommandForCLITest(t, outputDir, "mod", "tidy")
	runGoCommandForCLITest(t, outputDir, "build", "./...")
}

func TestGenerateCmdForceRefreshesCodeOrchOnMCPDescriptionOverrideEdit(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	specPath := filepath.Join(dir, "spec.yaml")
	outputDir := filepath.Join(dir, "codeapp")
	require.NoError(t, os.WriteFile(specPath, []byte(`name: codeapp
description: Code orchestration API
version: 0.1.0
base_url: https://api.example.com
auth:
  type: none
mcp:
  orchestration: code
config:
  format: toml
  path: ~/.config/codeapp-pp-cli/config.toml
resources:
  tags:
    description: Manage tags
    endpoints:
      create:
        method: POST
        path: /tags
        description: Create a tag
`), 0o644))

	runGenerate := func() {
		cmd := newGenerateCmd()
		cmd.SetArgs([]string{
			"--spec", specPath,
			"--output", outputDir,
			"--validate=false",
			"--force",
		})
		require.NoError(t, cmd.Execute())
	}

	runGenerate()

	overridePath := filepath.Join(outputDir, mcpoverrides.Filename)
	require.NoError(t, os.WriteFile(overridePath, []byte(`{"descriptions":{"tags_create":"Create tag summary v1"}}`), 0o644))
	runGenerate()

	codeOrchV1, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "code_orch.go"))
	require.NoError(t, err)
	assert.Contains(t, string(codeOrchV1), "Create tag summary v1")

	require.NoError(t, os.WriteFile(overridePath, []byte(`{"descriptions":{"tags_create":"Create tag summary v2"}}`), 0o644))
	runGenerate()

	codeOrchV2, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "code_orch.go"))
	require.NoError(t, err)
	assert.Contains(t, string(codeOrchV2), "Create tag summary v2")
	assert.NotContains(t, string(codeOrchV2), "Create tag summary v1")
}

func TestGenerateCmdForceMalformedMCPDescriptionsFailsWithoutMutatingTree(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	specPath := filepath.Join(dir, "spec.yaml")
	outputDir := filepath.Join(dir, "badoverrides")
	require.NoError(t, os.WriteFile(specPath, []byte(`name: badoverrides
description: Test API
version: 0.1.0
base_url: https://api.example.com
auth:
  type: none
config:
  format: toml
  path: ~/.config/badoverrides-pp-cli/config.toml
resources:
  tags:
    description: Manage tags
    endpoints:
      list:
        method: GET
        path: /tags
        description: List tags
`), 0o644))

	cmd := newGenerateCmd()
	cmd.SetArgs([]string{
		"--spec", specPath,
		"--output", outputDir,
		"--validate=false",
	})
	require.NoError(t, cmd.Execute())

	sentinelPath := filepath.Join(outputDir, "keep-me.txt")
	require.NoError(t, os.WriteFile(sentinelPath, []byte("untouched"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, mcpoverrides.Filename), []byte("{not json"), 0o644))

	regen := newGenerateCmd()
	regen.SetArgs([]string{
		"--spec", specPath,
		"--output", outputDir,
		"--validate=false",
		"--force",
	})
	err := regen.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), mcpoverrides.Filename)

	// Existing directory remains intact and no orphan .preserve-* dir was left behind.
	got, readErr := os.ReadFile(sentinelPath)
	require.NoError(t, readErr)
	assert.Equal(t, "untouched", string(got))

	orphans, orphanErr := findExistingPreserveSiblings(dir, filepath.Base(outputDir))
	require.NoError(t, orphanErr)
	assert.Empty(t, orphans)
}

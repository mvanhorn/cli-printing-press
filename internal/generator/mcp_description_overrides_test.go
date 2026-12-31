package generator

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/mcpoverrides"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mcpOverrideTestSpec() *spec.APISpec {
	return &spec.APISpec{
		Name:        "overrideapp",
		Description: "Test API for MCP description overrides",
		Version:     "0.1.0",
		BaseURL:     "https://api.example.com",
		Auth:        spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/overrideapp-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"tags": {
				Description: "Manage tags",
				Endpoints: map[string]spec.Endpoint{
					"create": {
						Method:      "POST",
						Path:        "/tags",
						Description: "Create a tag",
						Body: []spec.Param{
							{Name: "name", Type: "string", Required: true, Description: "Tag name"},
						},
						Response: spec.ResponseDef{Type: "object", Item: "Tag"},
					},
					"list": {
						Method:      "GET",
						Path:        "/tags",
						Description: "List all tags",
						Response:    spec.ResponseDef{Type: "array", Item: "Tag"},
					},
				},
				SubResources: map[string]spec.Resource{
					"members": {
						Description: "Tag members",
						Endpoints: map[string]spec.Endpoint{
							"add": {
								Method:      "POST",
								Path:        "/tags/{id}/members",
								Description: "Add tag member",
								Params: []spec.Param{
									{Name: "id", Type: "string", Required: true, Positional: true, PathParam: true, Description: "Tag ID"},
								},
								Response: spec.ResponseDef{Type: "object", Item: "Member"},
							},
						},
					},
				},
			},
		},
	}
}

func TestGenerateMCPDescriptionOverrides_AppliesFromOutputDir(t *testing.T) {
	t.Parallel()

	outputDir := filepath.Join(t.TempDir(), "overrideapp")
	require.NoError(t, os.MkdirAll(outputDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, mcpoverrides.Filename), []byte(`{
  "descriptions": {
    "tags_create": "Create a \"smart\" tag in the workspace.\nRequired: name. Returns id & slug (100% deterministic).",
    "tags_members_add": "Attach a member to an existing tag. Required: id. Returns the membership record."
  }
}`), 0o644))

	apiSpec := mcpOverrideTestSpec()
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	toolsSrc := readGeneratedFile(t, outputDir, "internal", "mcp", "tools.go")
	assert.Contains(t, toolsSrc, "Create a 'smart' tag in the workspace. Required: name. Returns id & slug (100% deterministic).")
	assert.Contains(t, toolsSrc, "Attach a member to an existing tag. Required: id. Returns the membership record.")
	assert.Contains(t, toolsSrc, "List all tags. Returns array of Tag.")

	// CLI command Short stays on the concise spec description, not the verbose MCP override.
	cliSrc := readGeneratedFile(t, outputDir, "internal", "cli", "tags_create.go")
	assert.Regexp(t, `Short:\s+"Create a tag"`, cliSrc)
	assert.NotContains(t, cliSrc, "100% deterministic")
	assert.Equal(t, "Create a tag", apiSpec.Resources["tags"].Endpoints["create"].Description)

	requireGeneratedCompiles(t, outputDir)
}

func TestGenerateMCPDescriptionOverrides_AppliesFromPreservedCLIDir(t *testing.T) {
	t.Parallel()

	preservedDir := filepath.Join(t.TempDir(), "preserved")
	require.NoError(t, os.MkdirAll(preservedDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(preservedDir, mcpoverrides.Filename), []byte(`{
  "descriptions": {
    "tags_create": "Create a workspace tag via preserved snapshot override. Required: name. Returns the tag."
  }
}`), 0o644))

	outputDir := filepath.Join(t.TempDir(), "fresh")
	gen := New(mcpOverrideTestSpec(), outputDir)
	gen.PreservedCLIDir = preservedDir
	require.NoError(t, gen.Generate())

	toolsSrc := readGeneratedFile(t, outputDir, "internal", "mcp", "tools.go")
	assert.Contains(t, toolsSrc, "Create a workspace tag via preserved snapshot override. Required: name. Returns the tag.")
	assert.Equal(t,
		"Create a workspace tag via preserved snapshot override. Required: name. Returns the tag.",
		gen.MCPSpec().Resources["tags"].Endpoints["create"].Description,
	)
}

func TestGenerateMCPDescriptionOverrides_CodeOrchestration(t *testing.T) {
	t.Parallel()

	outputDir := filepath.Join(t.TempDir(), "codeorch")
	require.NoError(t, os.MkdirAll(outputDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, mcpoverrides.Filename), []byte(`{
  "descriptions": {
    "tags_create": "Create a workspace tag with color and parent group"
  }
}`), 0o644))

	apiSpec := mcpOverrideTestSpec()
	apiSpec.MCP.Orchestration = "code"
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	codeOrchSrc := readGeneratedFile(t, outputDir, "internal", "mcp", "code_orch.go")
	assert.Contains(t, codeOrchSrc, "Create a workspace tag with color and parent group")
	requireGeneratedCompiles(t, outputDir)
}

func TestGenerateMCPDescriptionOverrides_AbsentAndEmptyLeaveOutputUnchanged(t *testing.T) {
	t.Parallel()

	baselineDir := filepath.Join(t.TempDir(), "baseline")
	emptyOverridesDir := filepath.Join(t.TempDir(), "empty")
	require.NoError(t, os.MkdirAll(emptyOverridesDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(emptyOverridesDir, mcpoverrides.Filename), []byte(`{"descriptions":{}}`), 0o644))

	require.NoError(t, New(mcpOverrideTestSpec(), baselineDir).Generate())
	require.NoError(t, New(mcpOverrideTestSpec(), emptyOverridesDir).Generate())

	assert.Equal(t,
		readGeneratedFile(t, baselineDir, "internal", "mcp", "tools.go"),
		readGeneratedFile(t, emptyOverridesDir, "internal", "mcp", "tools.go"),
	)
}

func TestGenerateMCPDescriptionOverrides_TracksUnmatchedKeysDeterministically(t *testing.T) {
	t.Parallel()

	outputDir := filepath.Join(t.TempDir(), "unmatched")
	require.NoError(t, os.MkdirAll(outputDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, mcpoverrides.Filename), []byte(`{
  "descriptions": {
    "tags_create": "Create a workspace tag. Required: name. Returns the tag.",
    "zeta_missing": "No such tool",
    "alpha_missing": "Also no such tool"
  }
}`), 0o644))

	gen := New(mcpOverrideTestSpec(), outputDir)
	require.NoError(t, gen.Generate())

	toolsSrc := readGeneratedFile(t, outputDir, "internal", "mcp", "tools.go")
	assert.Contains(t, toolsSrc, "Create a workspace tag. Required: name. Returns the tag.")
	assert.Equal(t, []string{"alpha_missing", "zeta_missing"}, gen.UnmatchedMCPOverrideKeys())
}

func TestGenerateMCPDescriptionOverrides_MalformedJSONFails(t *testing.T) {
	t.Parallel()

	outputDir := filepath.Join(t.TempDir(), "broken")
	require.NoError(t, os.MkdirAll(outputDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, mcpoverrides.Filename), []byte(`{not json`), 0o644))

	err := New(mcpOverrideTestSpec(), outputDir).Generate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), mcpoverrides.Filename)
	assert.NoFileExists(t, filepath.Join(outputDir, "internal", "mcp", "tools.go"))
}

func TestGenerateMCPDescriptionOverrides_SpaceInOutputDir(t *testing.T) {
	t.Parallel()

	dirName := "client "
	if runtime.GOOS == "windows" {
		dirName = " client"
	}
	parent := t.TempDir()
	trimmedDir := filepath.Join(parent, "client")
	spacedDir := filepath.Join(parent, dirName)
	require.NoError(t, os.MkdirAll(trimmedDir, 0o755))
	require.NoError(t, os.MkdirAll(spacedDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(trimmedDir, mcpoverrides.Filename), []byte(`{
  "descriptions": {
    "tags_create": "Wrong override from trimmed sibling directory."
  }
}`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(spacedDir, mcpoverrides.Filename), []byte(`{
  "descriptions": {
    "tags_create": "Exact override from spaced output directory. Required: name. Returns the tag."
  }
}`), 0o644))

	gen := New(mcpOverrideTestSpec(), spacedDir)
	require.NoError(t, gen.Generate())

	toolsSrc := readGeneratedFile(t, spacedDir, "internal", "mcp", "tools.go")
	assert.Contains(t, toolsSrc, "Exact override from spaced output directory. Required: name. Returns the tag.")
	assert.NotContains(t, toolsSrc, "Wrong override from trimmed sibling directory.")
}

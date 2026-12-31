package pipeline

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/mcpdesc"
	"github.com/mvanhorn/cli-printing-press/v4/internal/mcpoverrides"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriteToolsManifest_AppliesMCPDescriptionOverridesWithoutMutatingSpec(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, mcpoverrides.Filename), []byte(`{
  "descriptions": {
    "tags_create": "Create a workspace tag with color metadata. Required: name. Returns the tag record."
  }
}`), 0o644))

	parsed := &spec.APISpec{
		Name:    "tagapp",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Resources: map[string]spec.Resource{
			"tags": {
				Endpoints: map[string]spec.Endpoint{
					"create": {
						Method:                 "POST",
						Path:                   "/tags",
						Description:            "Create",
						DescriptionSynthesized: true,
						Body:                   []spec.Param{{Name: "name", Type: "string", Required: true}},
					},
					"list": {
						Method:      "GET",
						Path:        "/tags",
						Description: "List tags",
					},
				},
			},
		},
	}

	require.NoError(t, WriteToolsManifest(dir, parsed))

	// Original parsed spec must not be mutated.
	assert.Equal(t, "Create", parsed.Resources["tags"].Endpoints["create"].Description)
	assert.True(t, parsed.Resources["tags"].Endpoints["create"].DescriptionSynthesized)

	manifest, err := ReadToolsManifest(dir)
	require.NoError(t, err)
	require.Len(t, manifest.Tools, 2)

	byName := map[string]ManifestTool{}
	for _, tool := range manifest.Tools {
		byName[tool.Name] = tool
	}
	assert.Equal(t, "Create a workspace tag with color metadata. Required: name. Returns the tag record.", byName["tags_create"].Description)
	assert.NotEqual(t, mcpdesc.SourceGenerated, byName["tags_create"].DescriptionSource)
	assert.Equal(t, "List tags.", byName["tags_list"].Description)
}

func TestWriteToolsManifest_MalformedMCPDescriptionOverridesReturnsError(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, mcpoverrides.Filename), []byte(`{broken`), 0o644))

	parsed := &spec.APISpec{
		Name:    "tagapp",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Resources: map[string]spec.Resource{
			"tags": {
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/tags", Description: "List tags"},
				},
			},
		},
	}

	err := WriteToolsManifest(dir, parsed)
	require.Error(t, err)
	assert.Contains(t, err.Error(), mcpoverrides.Filename)
}

func TestWriteToolsManifest_NonStructuralOverrideClearsGeneratedSource(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, mcpoverrides.Filename), []byte(`{
  "descriptions": {
    "tags_create": "Create a workspace tag for organizing resources"
  }
}`), 0o644))

	parsed := &spec.APISpec{
		Name:    "tagapp",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Resources: map[string]spec.Resource{
			"tags": {
				Endpoints: map[string]spec.Endpoint{
					"create": {
						Method:                 "POST",
						Path:                   "/tags",
						Description:            "Create",
						DescriptionSynthesized: true,
						Body:                   []spec.Param{{Name: "name", Type: "string", Required: true}},
						Response:               spec.ResponseDef{Type: "object", Item: "Tag"},
					},
				},
			},
		},
	}

	require.NoError(t, WriteToolsManifest(dir, parsed))
	assert.True(t, parsed.Resources["tags"].Endpoints["create"].DescriptionSynthesized,
		"caller spec must not be mutated")

	manifest, err := ReadToolsManifest(dir)
	require.NoError(t, err)
	require.Len(t, manifest.Tools, 1)
	assert.Equal(t, "Create a workspace tag for organizing resources. Required: name. Returns the new Tag.", manifest.Tools[0].Description)
	assert.Empty(t, manifest.Tools[0].DescriptionSource,
		"non-structural override on a synthesized endpoint must clear description_source=generated")
}

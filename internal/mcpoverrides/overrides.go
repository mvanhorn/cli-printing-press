// Package mcpoverrides reads the per-CLI MCP description override file
// (mcp-descriptions.json at the cli-dir root) and applies it to a parsed
// spec before generation. The override file is the sanctioned path for
// hand-authored MCP tool descriptions on typed endpoint tools: direct
// edits to internal/mcp/tools.go and tools-manifest.json are wiped on
// the next regen because both files carry the generator's DO-NOT-EDIT
// header. The override file is hand-editable and survives regeneration
// because it lives outside the generator's emit set; generate and
// mcp-sync call Apply so the manifest writer and mcp_tools.go template
// see the overridden descriptions. Generate applies after CLI emission
// so command help keeps the spec text.
package mcpoverrides

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
)

// Filename is the per-CLI override file name. Lives at the cli-dir
// root alongside spec.yaml / spec.json / .printing-press.json.
const Filename = "mcp-descriptions.json"

// Overrides holds the user-authored description overrides keyed by
// MCP tool name. Tool name format matches tools-manifest.json's name
// field: snake_case resource name + "_" + snake_case endpoint name,
// optionally with a sub-resource segment in the middle (e.g.,
// "tags_create", "bookings_attendees_booking-add").
type Overrides struct {
	Descriptions map[string]string `json:"descriptions"`
}

// Load reads <cliDir>/mcp-descriptions.json. Returns an empty
// Overrides (not an error) when the file is absent — most CLIs don't
// have one and that's the expected steady state. Malformed JSON
// returns a wrapped error so the caller can decide whether to abort.
func Load(cliDir string) (Overrides, error) {
	path := filepath.Join(cliDir, Filename)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Overrides{}, nil
		}
		return Overrides{}, fmt.Errorf("reading %s: %w", path, err)
	}
	var o Overrides
	if err := json.Unmarshal(data, &o); err != nil {
		return Overrides{}, fmt.Errorf("parsing %s: %w", path, err)
	}
	return o, nil
}

// LoadFromDirs reads mcp-descriptions.json from the first directory that
// contains the file. A missing file in every directory is the empty
// steady state; a present but unreadable or malformed file is an error.
func LoadFromDirs(dirs ...string) (Overrides, error) {
	seen := make(map[string]struct{}, len(dirs))
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		key := filepath.Clean(dir)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		path := filepath.Join(dir, Filename)
		_, err := os.Stat(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return Overrides{}, fmt.Errorf("reading %s: %w", path, err)
		}
		return Load(dir)
	}
	return Overrides{}, nil
}

// Apply mutates parsed.Resources in place: for each endpoint whose
// computed tool name matches an override key, replace the endpoint's
// Description with the override text. Both the manifest writer and
// the mcp_tools.go template read from the same parsed spec, so this
// single in-place patch flows through to both surfaces.
//
// Returns the override keys that did not match any endpoint. A typo in
// the override file (`tags_creat` instead of `tags_create`, or a stale
// key from before a spec rename) would otherwise silently no-op; the
// caller should surface unmatched keys so the user can debug them.
//
// Tool name computation matches WriteToolsManifest's iteration:
// snake(resource) + "_" + snake(endpoint) for top-level endpoints,
// snake(resource) + "_" + snake(sub) + "_" + snake(endpoint) for
// sub-resource endpoints.
func (o Overrides) Apply(parsed *spec.APISpec) []string {
	if len(o.Descriptions) == 0 || parsed == nil {
		return nil
	}
	matched := make(map[string]bool, len(o.Descriptions))
	for rName, resource := range parsed.Resources {
		for eName, endpoint := range resource.Endpoints {
			name := ToolName(rName, "", eName)
			if override, ok := o.Descriptions[name]; ok {
				endpoint.Description = override
				resource.Endpoints[eName] = endpoint
				matched[name] = true
			}
		}
		for subName, sub := range resource.SubResources {
			for eName, endpoint := range sub.Endpoints {
				name := ToolName(rName, subName, eName)
				if override, ok := o.Descriptions[name]; ok {
					endpoint.Description = override
					sub.Endpoints[eName] = endpoint
					matched[name] = true
				}
			}
			resource.SubResources[subName] = sub
		}
		parsed.Resources[rName] = resource
	}
	var unmatched []string
	for name := range o.Descriptions {
		if !matched[name] {
			unmatched = append(unmatched, name)
		}
	}
	return unmatched
}

// descriptionSnapshotKey identifies one endpoint by its original spec names.
// MCP tool names are not unique: foo.bar_baz and foo.bar.baz both become
// foo_bar_baz, so restore cannot key off ToolName.
type descriptionSnapshotKey struct {
	resource string
	sub      string
	endpoint string
}

type DescriptionSnapshot map[descriptionSnapshotKey]string

// SnapshotDescriptions copies endpoint descriptions keyed by the original
// resource, sub-resource, and endpoint names. Generate uses this so Apply
// can feed the MCP surface without leaving override text on the spec that
// multi-spec generate later archives.
func SnapshotDescriptions(parsed *spec.APISpec) DescriptionSnapshot {
	if parsed == nil {
		return nil
	}
	snap := make(DescriptionSnapshot)
	for rName, resource := range parsed.Resources {
		for eName, endpoint := range resource.Endpoints {
			snap[descriptionSnapshotKey{resource: rName, endpoint: eName}] = endpoint.Description
		}
		for subName, sub := range resource.SubResources {
			for eName, endpoint := range sub.Endpoints {
				snap[descriptionSnapshotKey{resource: rName, sub: subName, endpoint: eName}] = endpoint.Description
			}
		}
	}
	return snap
}

func RestoreDescriptions(parsed *spec.APISpec, snap DescriptionSnapshot) {
	if parsed == nil || len(snap) == 0 {
		return
	}
	for rName, resource := range parsed.Resources {
		for eName, endpoint := range resource.Endpoints {
			if desc, ok := snap[descriptionSnapshotKey{resource: rName, endpoint: eName}]; ok {
				endpoint.Description = desc
				resource.Endpoints[eName] = endpoint
			}
		}
		for subName, sub := range resource.SubResources {
			for eName, endpoint := range sub.Endpoints {
				if desc, ok := snap[descriptionSnapshotKey{resource: rName, sub: subName, endpoint: eName}]; ok {
					endpoint.Description = desc
					sub.Endpoints[eName] = endpoint
				}
			}
			resource.SubResources[subName] = sub
		}
		parsed.Resources[rName] = resource
	}
}

// ToolName composes the snake_case MCP tool name from a resource +
// optional sub-resource + endpoint name. Mirrors the iteration in
// pipeline.WriteToolsManifest and the mcp_tools.go template's NewTool
// call. Exported so the override loader and the manifest writer share
// one definition; if the naming scheme ever changes, both follow.
func ToolName(resource, sub, endpoint string) string {
	if sub == "" {
		return naming.Snake(resource) + "_" + naming.Snake(endpoint)
	}
	return naming.Snake(resource) + "_" + naming.Snake(sub) + "_" + naming.Snake(endpoint)
}

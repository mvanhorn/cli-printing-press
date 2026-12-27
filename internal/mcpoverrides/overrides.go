// Package mcpoverrides reads the per-CLI MCP description override file
// (mcp-descriptions.json at the cli-dir root) and applies it to a parsed
// spec before MCP surface generation. The override file is the sanctioned
// path for hand-authored MCP tool descriptions on typed endpoint tools:
// direct edits to internal/mcp/tools.go and tools-manifest.json are wiped
// on the next regen because both files carry the generator's DO-NOT-EDIT
// header. The override file is hand-editable and survives regeneration
// because it lives outside the generator's emit set; both generate and
// mcp-sync load and apply it so the manifest writer and MCP templates see
// the overridden descriptions.
package mcpoverrides

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"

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
	o, _, err := loadFile(filepath.Join(cliDir, Filename))
	return o, err
}

// LoadFromDirs returns the overrides from the first candidate directory
// containing mcp-descriptions.json. Blank directory arguments are skipped
// so an empty path never falls back to the process working directory.
// Read or JSON parse errors fail immediately instead of falling through.
func LoadFromDirs(dirs ...string) (Overrides, error) {
	seen := make(map[string]struct{}, len(dirs))
	for _, dir := range dirs {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		clean := filepath.Clean(dir)
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}

		o, found, err := loadFile(filepath.Join(clean, Filename))
		if err != nil {
			return Overrides{}, err
		}
		if found {
			return o, nil
		}
	}
	return Overrides{}, nil
}

func loadFile(path string) (Overrides, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Overrides{}, false, nil
		}
		return Overrides{}, true, fmt.Errorf("reading %s: %w", path, err)
	}
	var o Overrides
	if err := json.Unmarshal(data, &o); err != nil {
		return Overrides{}, true, fmt.Errorf("parsing %s: %w", path, err)
	}
	return o, true, nil
}

// Apply mutates parsed.Resources in place: for each endpoint whose
// computed tool name matches an override key, replace the endpoint's
// Description with the override text. Both the manifest writer and
// the mcp_tools.go template read from the same parsed spec, so this
// single in-place patch flows through to both surfaces.
//
// Returns the sorted override keys that did not match any endpoint. A typo
// in the override file (`tags_creat` instead of `tags_create`, or a stale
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
				endpoint.DescriptionSynthesized = false
				resource.Endpoints[eName] = endpoint
				matched[name] = true
			}
		}
		for subName, sub := range resource.SubResources {
			for eName, endpoint := range sub.Endpoints {
				name := ToolName(rName, subName, eName)
				if override, ok := o.Descriptions[name]; ok {
					endpoint.Description = override
					endpoint.DescriptionSynthesized = false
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
	sort.Strings(unmatched)
	return unmatched
}

// ApplyCopy returns a shallow copy of parsed whose Resources, SubResources,
// and Endpoints maps are cloned and patched with o, leaving parsed intact.
// This lets full CLI generation apply MCP-only description overrides without
// altering Cobra command Shorts, README, or SKILL output.
func (o Overrides) ApplyCopy(parsed *spec.APISpec) (*spec.APISpec, []string) {
	if len(o.Descriptions) == 0 || parsed == nil {
		return parsed, nil
	}
	cp := *parsed
	if parsed.Resources != nil {
		cp.Resources = make(map[string]spec.Resource, len(parsed.Resources))
		for rName, resource := range parsed.Resources {
			if resource.Endpoints != nil {
				resource.Endpoints = maps.Clone(resource.Endpoints)
			}
			if resource.SubResources != nil {
				subs := make(map[string]spec.Resource, len(resource.SubResources))
				for subName, sub := range resource.SubResources {
					if sub.Endpoints != nil {
						sub.Endpoints = maps.Clone(sub.Endpoints)
					}
					subs[subName] = sub
				}
				resource.SubResources = subs
			}
			cp.Resources[rName] = resource
		}
	}
	unmatched := o.Apply(&cp)
	return &cp, unmatched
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

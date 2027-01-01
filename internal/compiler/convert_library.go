package compiler

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mvanhorn/cli-printing-press/v4/internal/cartridge"
)

// CartridgeManifest is the signed index emitted alongside converted 2 KB
// Cartridges (`cartridges.json`) so registries and runtimes can verify SHA-256
// digests before downloading or executing any Cartridge.
type CartridgeManifest struct {
	SchemaVersion int                      `json:"schema_version"`
	GeneratedAt   string                   `json:"generated_at"`
	Count         int                      `json:"count"`
	Cartridges    []CartridgeManifestEntry `json:"cartridges"`
}

// CartridgeManifestEntry describes one signed Cartridge inside cartridges.json.
type CartridgeManifestEntry struct {
	Name         string   `json:"name"`
	Category     string   `json:"category,omitempty"`
	Version      string   `json:"version"`
	Description  string   `json:"description"`
	Homepage     string   `json:"homepage,omitempty"`
	Domains      []string `json:"domains,omitempty"`
	AllowedHosts []string `json:"allowed_hosts,omitempty"`
	Commands     []string `json:"commands"`
	File         string   `json:"file"`
	SHA256       string   `json:"sha256"`
	SizeBytes    int      `json:"size_bytes"`
}

// ConvertLibraryOptions configures bulk conversion from a printing-press-library
// directory tree into signed 2 KB Cartridges + cartridges.json manifest.
type ConvertLibraryOptions struct {
	LibraryDir string
	OutDir     string
	Apps       []string
	Limit      int
}

// ConvertSkip records why a library entry could not be converted.
type ConvertSkip struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// ConvertLibraryReport summarizes a `pp convert-library` run.
type ConvertLibraryReport struct {
	Converted    int           `json:"converted"`
	SkippedCount int           `json:"skipped_count"`
	Skipped      []ConvertSkip `json:"skipped,omitempty"`
	OutDir       string        `json:"out_dir"`
	ManifestPath string        `json:"manifest_path"`
	TotalBytes   int           `json:"total_bytes"`
	ElapsedMS    int64         `json:"elapsed_ms"`
}

// ConvertLibrary walks libraryDir (<category>/<app>/spec.yaml or <app>/spec.yaml),
// compiles each spec into a validated pp-cartridge/v2 YAML file under outDir,
// and writes a SHA-256 signed cartridges.json manifest.
func ConvertLibrary(opts ConvertLibraryOptions) (*ConvertLibraryReport, error) {
	start := time.Now()
	if strings.TrimSpace(opts.LibraryDir) == "" {
		return nil, fmt.Errorf("library directory is required")
	}
	if strings.TrimSpace(opts.OutDir) == "" {
		return nil, fmt.Errorf("output directory is required")
	}

	candidates, err := discoverLibrarySpecs(opts.LibraryDir)
	if err != nil {
		return nil, err
	}

	wantApps := make(map[string]bool, len(opts.Apps))
	for _, a := range opts.Apps {
		if clean := strings.ToLower(strings.TrimSpace(a)); clean != "" {
			wantApps[clean] = true
		}
	}

	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
		return nil, fmt.Errorf("creating output dir %s: %w", opts.OutDir, err)
	}

	var (
		entries    []CartridgeManifestEntry
		skipped    []ConvertSkip
		totalBytes int
	)
	seenNames := make(map[string]string)

	for _, cand := range candidates {
		if len(wantApps) > 0 && !wantApps[strings.ToLower(cand.appName)] {
			continue
		}
		if opts.Limit > 0 && len(entries) >= opts.Limit {
			break
		}

		res, compErr := CompileFromSpecFile(cand.specPath, cand.appName)
		if compErr != nil {
			skipped = append(skipped, ConvertSkip{Name: cand.appName, Path: cand.specPath, Reason: compErr.Error()})
			continue
		}
		cart := res.Cartridge
		cart.Schema = cartridge.SchemaVersionV2
		if cand.category != "" && cart.Category == "" {
			cart.Category = cand.category
		}
		if strings.EqualFold(cart.Auth.Strategy, cartridge.AuthStrategyBrowserCookie) && cart.Transport == "" {
			cart.Transport = cartridge.TransportBrowser
		}
		if err := cart.Validate(); err != nil {
			skipped = append(skipped, ConvertSkip{Name: cand.appName, Path: cand.specPath, Reason: err.Error()})
			continue
		}

		outputKey := strings.ToLower(cart.Name)
		if prevPath, exists := seenNames[outputKey]; exists {
			skipped = append(skipped, ConvertSkip{
				Name:   cand.appName,
				Path:   cand.specPath,
				Reason: fmt.Sprintf("duplicate output cartridge name %q (collides with %s)", cart.Name, prevPath),
			})
			continue
		}
		seenNames[outputKey] = cand.specPath

		yamlBytes, err := cart.MarshalYAML()
		if err != nil {
			skipped = append(skipped, ConvertSkip{Name: cand.appName, Path: cand.specPath, Reason: err.Error()})
			continue
		}
		sha := cartridge.DigestBytes(yamlBytes)
		fileName := cart.Name + ".yaml"
		dstPath := filepath.Join(opts.OutDir, fileName)
		if err := os.WriteFile(dstPath, yamlBytes, 0o600); err != nil {
			return nil, fmt.Errorf("writing cartridge %s: %w", dstPath, err)
		}

		cmds := make([]string, 0, len(cart.Commands))
		for k := range cart.Commands {
			cmds = append(cmds, k)
		}
		sort.Strings(cmds)
		totalBytes += len(yamlBytes)

		entries = append(entries, CartridgeManifestEntry{
			Name:         cart.Name,
			Category:     cart.Category,
			Version:      cart.Version,
			Description:  cart.Description,
			Homepage:     cart.Homepage,
			Domains:      cart.Domains,
			AllowedHosts: cart.Trust.AllowedHosts,
			Commands:     cmds,
			File:         fileName,
			SHA256:       sha,
			SizeBytes:    len(yamlBytes),
		})
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	manifest := CartridgeManifest{
		SchemaVersion: 2,
		GeneratedAt:   time.Now().UTC().Format(time.RFC3339),
		Count:         len(entries),
		Cartridges:    entries,
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	manifestPath := filepath.Join(opts.OutDir, "cartridges.json")
	if err := os.WriteFile(manifestPath, manifestBytes, 0o600); err != nil {
		return nil, fmt.Errorf("writing manifest %s: %w", manifestPath, err)
	}

	return &ConvertLibraryReport{
		Converted:    len(entries),
		SkippedCount: len(skipped),
		Skipped:      skipped,
		OutDir:       opts.OutDir,
		ManifestPath: manifestPath,
		TotalBytes:   totalBytes,
		ElapsedMS:    time.Since(start).Milliseconds(),
	}, nil
}

type specCandidate struct {
	category string
	appName  string
	specPath string
}

func discoverLibrarySpecs(root string) ([]specCandidate, error) {
	topEntries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("reading library dir %s: %w", root, err)
	}
	var out []specCandidate
	specNames := []string{"spec.yaml", "spec.yml", "spec.json", "openapi.yaml", "openapi.json"}
	findSpec := func(dir string) string {
		for _, name := range specNames {
			p := filepath.Join(dir, name)
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				return p
			}
		}
		return ""
	}

	for _, top := range topEntries {
		if !top.IsDir() || strings.HasPrefix(top.Name(), ".") {
			continue
		}
		topPath := filepath.Join(root, top.Name())
		if sp := findSpec(topPath); sp != "" {
			out = append(out, specCandidate{appName: top.Name(), specPath: sp})
			continue
		}
		subEntries, err := os.ReadDir(topPath)
		if err != nil {
			continue
		}
		for _, sub := range subEntries {
			if !sub.IsDir() || strings.HasPrefix(sub.Name(), ".") {
				continue
			}
			if sp := findSpec(filepath.Join(topPath, sub.Name())); sp != "" {
				out = append(out, specCandidate{
					category: top.Name(),
					appName:  sub.Name(),
					specPath: sp,
				})
			}
		}
	}
	slices.SortFunc(out, func(a, b specCandidate) int {
		return strings.Compare(a.appName, b.appName)
	})
	return out, nil
}

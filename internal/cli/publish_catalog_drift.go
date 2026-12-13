package cli

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/mvanhorn/cli-printing-press/v4/internal/artifacts"
	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/mvanhorn/cli-printing-press/v4/internal/pipeline"
)

// compareBaseCatalogDrift is the catalog-drift scan publish package runs
// when --base-dir is set. Tests replace it to force the scan-error path.
var compareBaseCatalogDrift = listBaseCatalogDrift

// catalogDriftSkipDirs are trees publish package replaces or strips on its
// own, so a base-only file there is not a catalog edit the author must
// reconcile.
var catalogDriftSkipDirs = map[string]struct{}{
	".manuscripts": {},
	"build":        {},
	".git":         {},
}

var versionDeclLine = regexp.MustCompile(`(?m)^[ \t]*var[ \t]+version[ \t]*=.*(?:\r?\n)?`)

// listBaseCatalogDrift returns slash-separated paths under baseDir that the
// staged package would overwrite or drop. Module-path rewrites, the gofmt
// that follows them, release-ledger files, and runtime version declarations
// are not drift.
func listBaseCatalogDrift(baseDir, stagedDir, sourceDir string) ([]string, error) {
	// WalkDir does not follow a symlink root, so a linked --base-dir would
	// otherwise scan nothing after os.Stat already accepted it.
	resolvedBase, err := filepath.EvalSymlinks(baseDir)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", baseDir, err)
	}
	baseDir = resolvedBase

	sourceModule := readGoModulePath(sourceDir)
	stagedModule := readGoModulePath(stagedDir)
	baseModule := readGoModulePath(baseDir)

	var drift []string
	err = filepath.WalkDir(baseDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("%s: %w", path, walkErr)
		}
		if path == baseDir {
			return nil
		}
		rel, err := filepath.Rel(baseDir, path)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		stagedPath := filepath.Join(stagedDir, rel)
		if d.IsDir() {
			if _, skip := catalogDriftSkipDirs[relSlash]; skip {
				return fs.SkipDir
			}
			replaced, statErr := stagedReplacesDirectory(stagedPath)
			if statErr != nil {
				return statErr
			}
			if replaced {
				drift = append(drift, relSlash)
				return fs.SkipDir
			}
			return nil
		}
		if catalogDriftSkipFile(relSlash) {
			return nil
		}

		stagedInfo, statErr := os.Lstat(stagedPath)
		if statErr != nil && !os.IsNotExist(statErr) {
			return fmt.Errorf("%s: %w", stagedPath, statErr)
		}
		missing := os.IsNotExist(statErr)
		if !d.Type().IsRegular() {
			if missing {
				drift = append(drift, relSlash)
				return nil
			}
			differs, cmpErr := catalogNonRegularDiffers(path, d, stagedPath, stagedInfo)
			if cmpErr != nil {
				return cmpErr
			}
			if differs {
				drift = append(drift, relSlash)
			}
			return nil
		}
		if missing {
			skip, err := ignorableBaseOnly(relSlash, path)
			if err != nil {
				return err
			}
			if skip {
				return nil
			}
			drift = append(drift, relSlash)
			return nil
		}
		if !stagedInfo.Mode().IsRegular() {
			drift = append(drift, relSlash)
			return nil
		}

		baseContent, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		stagedContent, err := os.ReadFile(stagedPath)
		if err != nil {
			return fmt.Errorf("%s: %w", stagedPath, err)
		}
		if !catalogContentEqual(relSlash, baseContent, stagedContent, sourceModule, baseModule, stagedModule) {
			drift = append(drift, relSlash)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(drift)
	return drift, nil
}

func formatBaseCatalogDriftWarning(paths []string) string {
	noun := "files"
	verb := "differ"
	if len(paths) == 1 {
		noun = "file"
		verb = "differs"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "warning: --base-dir has %d %s that %s from the staged package; copying the package over the library entry would overwrite them:\n", len(paths), noun, verb)
	for _, p := range paths {
		fmt.Fprintf(&b, "  %s\n", p)
	}
	b.WriteString("Review each path before copying. A difference may be a catalog-side edit or a change in the packaged source.\n")
	return b.String()
}

// stagedReplacesDirectory reports whether stagedPath exists and is not a
// directory. Descending would then Lstat a child through that file and fail
// the package; the directory path itself is the drift.
func stagedReplacesDirectory(stagedPath string) (bool, error) {
	info, err := os.Lstat(stagedPath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("%s: %w", stagedPath, err)
	}
	return !info.IsDir(), nil
}

// catalogNonRegularDiffers compares symlink targets without following them.
// A link and a regular file at the same path differ. Other non-regular pairs
// that both exist are not byte-compared.
func catalogNonRegularDiffers(basePath string, baseEntry fs.DirEntry, stagedPath string, stagedInfo fs.FileInfo) (bool, error) {
	baseLink := baseEntry.Type()&os.ModeSymlink != 0
	stagedLink := stagedInfo.Mode()&os.ModeSymlink != 0
	if !baseLink && !stagedLink {
		return false, nil
	}
	if !baseLink || !stagedLink {
		return true, nil
	}
	baseTarget, err := os.Readlink(basePath)
	if err != nil {
		return false, fmt.Errorf("%s: %w", basePath, err)
	}
	stagedTarget, err := os.Readlink(stagedPath)
	if err != nil {
		return false, fmt.Errorf("%s: %w", stagedPath, err)
	}
	return baseTarget != stagedTarget, nil
}

// Release-ledger files are copied back by the publish skill. Packaging
// strips shipcheck reports, rewrites the MCPB manifest, and rewrites the
// PII ledger (a fresh timestamp) on every package.
func catalogDriftSkipFile(rel string) bool {
	switch rel {
	case "CHANGELOG.md", pipeline.CLIReleaseManifestFilename, pipeline.MCPBManifestFilename, artifacts.PIILedgerFilename:
		return true
	}
	_, stripped := stagedShipcheckReportNameSet()[rel]
	return stripped
}

func catalogContentEqual(rel string, baseContent, stagedContent []byte, sourceModule, baseModule, stagedModule string) bool {
	return bytes.Equal(
		normalizeCatalogContent(rel, baseContent, sourceModule, baseModule, stagedModule),
		normalizeCatalogContent(rel, stagedContent, sourceModule, baseModule, stagedModule),
	)
}

func normalizeCatalogContent(rel string, content []byte, sourceModule, baseModule, stagedModule string) []byte {
	content = pipeline.NormalizePublishCompareContent(rel, content, sourceModule, stagedModule)
	if baseModule != "" && baseModule != sourceModule && baseModule != stagedModule {
		content = pipeline.NormalizePublishCompareContent(rel, content, baseModule, stagedModule)
	}
	if isRuntimeVersionSource(rel) {
		content = stripVersionDeclLines(content)
	}
	return content
}

func ignorableBaseOnly(rel, path string) (bool, error) {
	if !isRuntimeVersionSource(rel) {
		return false, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	return runtimeVersionFileIsDeclOnly(data), nil
}

func isRuntimeVersionSource(rel string) bool {
	switch rel {
	case "internal/cli/root.go", "internal/cli/version.go":
		return true
	}
	prefix := "cmd/"
	suffix := naming.MCPSuffix + "/main.go"
	if !strings.HasPrefix(rel, prefix) || !strings.HasSuffix(rel, suffix) {
		return false
	}
	name := strings.TrimSuffix(strings.TrimPrefix(rel, prefix), suffix)
	return name != "" && !strings.Contains(name, "/")
}

func stripVersionDeclLines(content []byte) []byte {
	return versionDeclLine.ReplaceAll(content, nil)
}

func runtimeVersionFileIsDeclOnly(content []byte) bool {
	stripped := string(stripVersionDeclLines(content))
	for line := range strings.SplitSeq(stripped, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "package ") || strings.HasPrefix(trim, "//") {
			continue
		}
		return false
	}
	return true
}

func readGoModulePath(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(strings.TrimRight(line, "\r"))
		modulePath, ok := strings.CutPrefix(line, "module ")
		if !ok {
			continue
		}
		return strings.TrimSpace(modulePath)
	}
	return ""
}

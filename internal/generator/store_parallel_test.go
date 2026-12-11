package generator

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

var (
	storePkgRe  = regexp.MustCompile(`(?m)^package store(_test)?$`)
	storeTestRe = regexp.MustCompile(`(?m)^func (Test[^\(\n]+)\(t \*testing\.T\) \{\n`)
)

// TestStoreTestTemplates_RequireParallelOrSerialMarker guards against adding
// new serial tests to emitted internal/store test templates (#5238). Every
// top-level test must call t.Parallel() as its first statement unless it
// carries an explicit "// serial:" marker comment explaining why it cannot run
// in parallel (t.Setenv, t.Chdir, package-global state, or timing sensitivity).
func TestStoreTestTemplates_RequireParallelOrSerialMarker(t *testing.T) {
	t.Parallel()

	entries, err := filepath.Glob(filepath.Join("templates", "*_test.go.tmpl"))
	require.NoError(t, err)
	require.NotEmpty(t, entries)

	checkedFiles := 0
	for _, path := range entries {
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		src := string(raw)
		if !storePkgRe.MatchString(src) {
			continue
		}
		checkedFiles++

		matches := storeTestRe.FindAllStringSubmatchIndex(src, -1)
		require.NotEmpty(t, matches, "expected at least one Test* func in %s", path)

		for _, idx := range matches {
			name := src[idx[2]:idx[3]]
			bodyStart := idx[1]
			previewEnd := bodyStart + 200
			if previewEnd > len(src) {
				previewEnd = len(src)
			}
			firstLine := strings.TrimSpace(strings.SplitN(src[bodyStart:previewEnd], "\n", 2)[0])

			hasParallel := firstLine == "t.Parallel()"
			hasSerialMarker := strings.HasPrefix(firstLine, "// serial:")
			require.Truef(
				t,
				hasParallel || hasSerialMarker,
				"%s: %s must call t.Parallel() as its first statement or explain why with a `// serial: ...` comment (got %q)",
				path,
				name,
				firstLine,
			)
		}
	}

	require.GreaterOrEqual(t, checkedFiles, 6, "expected to guard all emitted store test templates")
}

// TestStoreTestTemplates_ParallelRacePass verifies that emitted internal/store
// tests compile and pass cleanly in parallel under the race detector (#5238).
func TestStoreTestTemplates_ParallelRacePass(t *testing.T) {
	t.Parallel()

	_, outputDir := generateLearnStore(t, "store-parallel", true)
	runGoCommand(t, outputDir, "test", "-race", "-parallel", "4", "./internal/store/...")
}

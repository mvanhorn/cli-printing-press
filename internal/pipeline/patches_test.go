package pipeline

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidatePatchRecordsZeroPatchesPass(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, ValidatePatchRecords(dir))

	require.NoError(t, EnsurePatchesDir(dir))
	require.NoError(t, ValidatePatchRecords(dir))
}

func TestValidatePatchRecordsPresentCallSitePass(t *testing.T) {
	t.Parallel()

	dir := writePatchTree(t, patchTree{
		files: map[string]string{
			"internal/store/sync.go": "package store\n\nfunc Sync() { guardAgainstErrorEnvelope(body) }\n",
		},
		records: []string{`{
  "schema_version": 2,
  "id": "drop-envelope",
  "files": ["internal/store/sync.go"],
  "call_sites": ["guardAgainstErrorEnvelope("]
}`},
	})

	require.NoError(t, ValidatePatchRecords(dir))
}

func TestValidatePatchRecordsMissingFileFails(t *testing.T) {
	t.Parallel()

	dir := writePatchTree(t, patchTree{
		records: []string{`{
  "schema_version": 2,
  "id": "drop-envelope",
  "files": ["internal/store/sync.go"]
}`},
	})

	err := ValidatePatchRecords(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `patch "drop-envelope"`)
	assert.Contains(t, err.Error(), "internal/store/sync.go")
	assert.Contains(t, err.Error(), "missing")
}

func TestValidatePatchRecordsMissingCallSiteFails(t *testing.T) {
	t.Parallel()

	dir := writePatchTree(t, patchTree{
		files: map[string]string{
			"internal/store/sync.go":     "package store\n\nfunc Sync() { fmt.Println(body) }\n",
			"internal/store/envelope.go": "package store\n\nfunc guardAgainstErrorEnvelope(body []byte) bool { return false }\n",
		},
		records: []string{`{
  "schema_version": 2,
  "id": "drop-envelope",
  "files": ["internal/store/sync.go", "internal/store/envelope.go"],
  "marker": "pp:patch drop-envelope",
  "call_sites": ["if guardAgainstErrorEnvelope("]
}`},
	})

	err := ValidatePatchRecords(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `patch "drop-envelope"`)
	assert.Contains(t, err.Error(), "if guardAgainstErrorEnvelope(")
	assert.Contains(t, err.Error(), "absent from recorded files")
}

func TestValidatePatchRecordsIgnoresNeedleInsidePatchJSON(t *testing.T) {
	t.Parallel()

	dir := writePatchTree(t, patchTree{
		files: map[string]string{
			"internal/store/sync.go": "package store\n\nfunc Sync() {}\n",
		},
		records: []string{`{
  "schema_version": 2,
  "id": "drop-envelope",
  "files": ["internal/store/sync.go"],
  "call_sites": ["guardAgainstErrorEnvelope("]
}`},
	})

	err := ValidatePatchRecords(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "absent from recorded files")
}

func TestValidatePatchRecordsIgnoresNeedleOutsideRecordedFiles(t *testing.T) {
	t.Parallel()

	dir := writePatchTree(t, patchTree{
		files: map[string]string{
			"internal/store/sync.go":  "package store\n\nfunc Sync() {}\n",
			"internal/cli/refresh.go": "package cli\n\nfunc printRefreshTokenExpiry() {}\n",
			"README.md":               "docs mention if guardAgainstErrorEnvelope(body)\n",
		},
		records: []string{`{
  "schema_version": 2,
  "id": "drop-envelope",
  "files": ["internal/store/sync.go"],
  "call_sites": ["if guardAgainstErrorEnvelope("]
}`},
	})

	err := ValidatePatchRecords(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `patch "drop-envelope"`)
	assert.Contains(t, err.Error(), "absent from recorded files")
}

func TestValidatePatchRecordsEmptyRecordFailsClosed(t *testing.T) {
	t.Parallel()

	dir := writePatchTree(t, patchTree{
		records: []string{`{
  "schema_version": 2,
  "id": "empty-claim",
  "summary": "claims a customization shipped"
}`},
	})

	err := ValidatePatchRecords(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `patch "empty-claim"`)
	assert.Contains(t, err.Error(), "declares no files or call sites")
}

func TestValidatePatchRecordsFilesLessCallSiteLeftoverFails(t *testing.T) {
	t.Parallel()

	dir := writePatchTree(t, patchTree{
		files: map[string]string{
			"internal/auth/refresh.go": "package auth\n\nfunc printRefreshTokenExpiry() {}\n",
			"internal/cli/login.go":    "package cli\n\nfunc Login() { _ = client.Refresh }\n",
		},
		records: []string{`{
  "schema_version": 2,
  "id": "refresh-guard",
  "call_sites": ["Refresh("]
}`},
	})

	err := ValidatePatchRecords(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `patch "refresh-guard"`)
	assert.Contains(t, err.Error(), "Refresh(")
	assert.Contains(t, err.Error(), "requires files[]")
}

func TestValidatePatchRecordsFilesLessPatchMarkerRequiresFiles(t *testing.T) {
	t.Parallel()

	dir := writePatchTree(t, patchTree{
		files: map[string]string{
			"internal/auth/refresh.go": "package auth\n\n// pp:patch refresh-guard\nfunc printRefreshTokenExpiry() {}\n",
		},
		records: []string{`{
  "schema_version": 2,
  "id": "refresh-guard",
  "marker": "pp:patch refresh-guard"
}`},
	})

	err := ValidatePatchRecords(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `patch "refresh-guard"`)
	assert.Contains(t, err.Error(), "pp:patch refresh-guard")
	assert.Contains(t, err.Error(), "requires files[]")
}

func TestValidatePatchRecordsRecordedFileMustContainNeedle(t *testing.T) {
	t.Parallel()

	dir := writePatchTree(t, patchTree{
		files: map[string]string{
			"internal/auth/refresh.go": "package auth\n\nfunc printRefreshTokenExpiry() {}\n",
			"internal/cli/login.go":    "package cli\n\nfunc Login() { client.Refresh(ctx) }\n",
		},
		records: []string{`{
  "schema_version": 2,
  "id": "refresh-guard",
  "files": ["internal/auth/refresh.go"],
  "call_sites": ["Refresh("]
}`},
	})

	err := ValidatePatchRecords(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `patch "refresh-guard"`)
	assert.Contains(t, err.Error(), "Refresh(")
	assert.Contains(t, err.Error(), "absent from recorded files")
}

func TestValidatePatchRecordsUnsupportedSchemaFails(t *testing.T) {
	t.Parallel()

	dir := writePatchTree(t, patchTree{
		files: map[string]string{
			"internal/store/sync.go": "package store\n\nfunc Sync() { guardAgainstErrorEnvelope(body) }\n",
		},
		records: []string{`{
  "schema_version": 99,
  "id": "future-schema",
  "files": ["internal/store/sync.go"],
  "call_sites": ["guardAgainstErrorEnvelope("]
}`},
	})

	err := ValidatePatchRecords(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `patch "future-schema"`)
	assert.Contains(t, err.Error(), "unsupported schema_version 99")
}

func TestValidatePatchRecordsOmittedSchemaFails(t *testing.T) {
	t.Parallel()

	dir := writePatchTree(t, patchTree{
		files: map[string]string{
			"internal/store/sync.go": "package store\n\nfunc Sync() { guardAgainstErrorEnvelope(body) }\n",
		},
		records: []string{`{
  "id": "omitted-schema",
  "files": ["internal/store/sync.go"],
  "call_sites": ["guardAgainstErrorEnvelope("]
}`},
	})

	err := ValidatePatchRecords(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `patch "omitted-schema"`)
	assert.Contains(t, err.Error(), "schema_version is required")
}

func TestValidatePatchRecordsSchemaV1StillAccepted(t *testing.T) {
	t.Parallel()

	dir := writePatchTree(t, patchTree{
		files: map[string]string{
			"internal/store/sync.go": "package store\n\nfunc Sync() { guardAgainstErrorEnvelope(body) }\n",
		},
		records: []string{`{
  "schema_version": 1,
  "id": "legacy-shape",
  "files": ["internal/store/sync.go"],
  "call_sites": ["guardAgainstErrorEnvelope("]
}`},
	})

	require.NoError(t, ValidatePatchRecords(dir))
}

func TestValidatePatchRecordsRemovedFileAbsentPasses(t *testing.T) {
	t.Parallel()

	dir := writePatchTree(t, patchTree{
		files: map[string]string{
			"internal/cli/search.go": "package cli\n\nfunc Search() {}\n",
		},
		records: []string{`{
  "schema_version": 2,
  "id": "drop-import",
  "files": ["internal/cli/search.go"],
  "removed_files": ["internal/cli/import.go"]
}`},
	})
	require.NoError(t, ValidatePatchRecords(dir))

	removalOnly := writePatchTree(t, patchTree{
		records: []string{`{
  "schema_version": 2,
  "id": "drop-import",
  "removed_files": ["./internal/cli/import.go"]
}`},
	})
	require.NoError(t, ValidatePatchRecords(removalOnly))
	records, err := LoadPatchRecords(removalOnly)
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Equal(t, []string{"./internal/cli/import.go"}, records[0].RemovedFiles)
}

func TestValidatePatchRecordsRemovedFilePresentFails(t *testing.T) {
	t.Parallel()

	dir := writePatchTree(t, patchTree{
		files: map[string]string{
			"internal/cli/import.go": "package cli\n\nfunc Import() {}\n",
		},
		records: []string{`{
  "schema_version": 2,
  "id": "drop-import",
  "removed_files": ["internal/cli/import.go"]
}`},
	})

	err := ValidatePatchRecords(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `patch "drop-import"`)
	assert.Contains(t, err.Error(), `recorded removed file "internal/cli/import.go" still exists`)
}

func TestValidatePatchRecordsRemovedFileUnsafePathFails(t *testing.T) {
	t.Parallel()

	dir := writePatchTree(t, patchTree{
		records: []string{`{
  "schema_version": 2,
  "id": "drop-import",
  "removed_files": ["../outside.go", "/tmp/abs.go", "internal/../../etc/passwd", "", ".", "   "]
}`},
	})

	err := ValidatePatchRecords(dir)
	require.Error(t, err)
	for _, raw := range []string{"../outside.go", "/tmp/abs.go", "internal/../../etc/passwd"} {
		assert.Contains(t, err.Error(), `recorded removed file "`+raw+`" is not a safe relative path`)
	}
	assert.Contains(t, err.Error(), "is not a safe relative path")
	assert.NotContains(t, err.Error(), "still exists")
	assert.NotContains(t, err.Error(), "declares no files or call sites")
}

func TestValidatePatchRecordsRemovedFileOverlapsFilesFails(t *testing.T) {
	t.Parallel()

	absent := writePatchTree(t, patchTree{
		records: []string{`{
  "schema_version": 2,
  "id": "drop-import",
  "files": ["./internal/cli/import.go"],
  "removed_files": ["internal/cli/import.go", "internal/cli/import.go"]
}`},
	})
	err := ValidatePatchRecords(absent)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `path "internal/cli/import.go" is listed in both files and removed_files`)
	assert.Contains(t, err.Error(), `recorded file "internal/cli/import.go" is missing`)
	assert.NotContains(t, err.Error(), "still exists")
	assert.Equal(t, 1, strings.Count(err.Error(), "listed in both files and removed_files"))

	present := writePatchTree(t, patchTree{
		files: map[string]string{
			"internal/cli/import.go": "package cli\n",
		},
		records: []string{`{
  "schema_version": 2,
  "id": "drop-import",
  "files": ["internal/cli/import.go"],
  "removed_files": ["internal/cli/import.go"]
}`},
	})
	err = ValidatePatchRecords(present)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `path "internal/cli/import.go" is listed in both files and removed_files`)
	assert.Contains(t, err.Error(), `recorded removed file "internal/cli/import.go" still exists`)
	assert.NotContains(t, err.Error(), "is missing")
}

func TestValidatePatchRecordsFilesTypoStillFailsWithRemovedFiles(t *testing.T) {
	t.Parallel()

	dir := writePatchTree(t, patchTree{
		records: []string{`{
  "schema_version": 2,
  "id": "drop-import",
  "files": ["internal/cli/typo.go"],
  "removed_files": ["internal/cli/import.go"]
}`},
	})

	err := ValidatePatchRecords(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `recorded file "internal/cli/typo.go" is missing`)
	assert.NotContains(t, err.Error(), "still exists")
}

func TestValidatePatchRecordsEmptyRemovedFilesStillFailsClosed(t *testing.T) {
	t.Parallel()

	dir := writePatchTree(t, patchTree{
		records: []string{`{
  "schema_version": 2,
  "id": "empty-claim",
  "removed_files": []
}`},
	})

	err := ValidatePatchRecords(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `patch "empty-claim"`)
	assert.Contains(t, err.Error(), "declares no files or call sites")
}

func TestValidatePatchRecordsRemovedFileStatErrorFails(t *testing.T) {
	t.Parallel()

	// A NUL in the path is rejected by the OS on Linux and Windows without
	// being a not-exist result, so a read error is not treated as absence.
	dir := writePatchTree(t, patchTree{
		records: []string{`{
  "schema_version": 2,
  "id": "drop-import",
  "removed_files": ["has\u0000nul.go"]
}`},
	})

	err := ValidatePatchRecords(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `patch "drop-import"`)
	assert.Contains(t, err.Error(), "checking recorded removed file")
	assert.NotContains(t, err.Error(), "still exists")
	assert.NotContains(t, err.Error(), "declares no files or call sites")
}

func TestValidatePatchRecordsDanglingRemovedSymlinkFails(t *testing.T) {
	t.Parallel()

	dir := writePatchTree(t, patchTree{
		records: []string{`{
  "schema_version": 2,
  "id": "drop-import",
  "removed_files": ["internal/cli/import.go"]
}`},
	})
	link := filepath.Join(dir, "internal", "cli", "import.go")
	require.NoError(t, os.MkdirAll(filepath.Dir(link), 0o755))
	if err := os.Symlink("gone.go", link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	err := ValidatePatchRecords(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `patch "drop-import"`)
	assert.Contains(t, err.Error(), `recorded removed file "internal/cli/import.go" still exists`)
}

func TestValidatePatchRecordsLegacyRecordWithoutRemovedFiles(t *testing.T) {
	t.Parallel()

	dir := writePatchTree(t, patchTree{
		files: map[string]string{
			"internal/store/sync.go": "package store\n\nfunc Sync() { guardAgainstErrorEnvelope(body) }\n",
		},
		records: []string{`{
  "schema_version": 2,
  "id": "drop-envelope",
  "files": ["internal/store/sync.go"],
  "call_sites": ["guardAgainstErrorEnvelope("]
}`},
	})

	require.NoError(t, ValidatePatchRecords(dir))
	records, err := LoadPatchRecords(dir)
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Nil(t, records[0].RemovedFiles)
}

func TestLoadPatchRecordsKeepsRemovedFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, PatchesIndexFilename), []byte(`{
  "schema_version": 1,
  "applied_at": "2026-08-24",
  "base_run_id": "test",
  "base_printing_press_version": "4.0.0",
  "patches": [
    {"id": "drop-import", "removed_files": ["internal/cli/import.go"]}
  ]
}`), 0o644))

	require.NoError(t, ValidatePatchRecords(dir))
	records, err := LoadPatchRecords(dir)
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Equal(t, []string{"internal/cli/import.go"}, records[0].RemovedFiles)
}

func TestReemittedRemovedFiles(t *testing.T) {
	t.Parallel()

	published := writePatchTree(t, patchTree{
		records: []string{`{
  "schema_version": 2,
  "id": "drop-import",
  "removed_files": ["internal/cli/import.go", "../outside.go", "internal/cli/import.go"]
}`},
	})
	fresh := t.TempDir()
	got, err := ReemittedRemovedFiles(published, fresh)
	require.NoError(t, err)
	assert.Empty(t, got)

	require.NoError(t, os.MkdirAll(filepath.Join(fresh, "internal", "cli"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(fresh, "internal", "cli", "import.go"), []byte("package cli\n"), 0o644))
	got, err = ReemittedRemovedFiles(published, fresh)
	require.NoError(t, err)
	assert.Equal(t, []string{"internal/cli/import.go"}, got)

	require.NoError(t, os.WriteFile(filepath.Join(published, PatchesDirName, "broken.json"), []byte("{"), 0o644))
	_, err = ReemittedRemovedFiles(published, fresh)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "broken.json")
}

func TestReemittedRemovedFilesReportsDanglingSymlink(t *testing.T) {
	t.Parallel()

	published := writePatchTree(t, patchTree{
		records: []string{`{
  "schema_version": 2,
  "id": "drop-import",
  "removed_files": ["internal/cli/import.go"]
}`},
	})
	fresh := t.TempDir()
	link := filepath.Join(fresh, "internal", "cli", "import.go")
	require.NoError(t, os.MkdirAll(filepath.Dir(link), 0o755))
	if err := os.Symlink("gone.go", link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	got, err := ReemittedRemovedFiles(published, fresh)
	require.NoError(t, err)
	assert.Equal(t, []string{"internal/cli/import.go"}, got)
}

func TestReemittedRemovedFilesStatError(t *testing.T) {
	t.Parallel()

	published := writePatchTree(t, patchTree{
		records: []string{`{
  "schema_version": 2,
  "id": "drop-import",
  "removed_files": ["has\u0000nul.go"]
}`},
	})

	_, err := ReemittedRemovedFiles(published, t.TempDir())
	require.Error(t, err)
	assert.Contains(t, err.Error(), `patch "drop-import"`)
	assert.Contains(t, err.Error(), "checking removed file")
	assert.Contains(t, err.Error(), "has\x00nul.go")
}

func TestValidatePatchRecordsLegacyIndex(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, PatchesIndexFilename), []byte(`{
  "schema_version": 1,
  "applied_at": "2026-08-24",
  "base_run_id": "test",
  "base_printing_press_version": "4.0.0",
  "patches": [
    {"id": "legacy-guard", "files": ["missing.go"]}
  ]
}`), 0o644))

	err := ValidatePatchRecords(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `patch "legacy-guard"`)
	assert.Contains(t, err.Error(), "missing.go")
}

func TestPreservePatchRecordsCopiesSnapshotJSON(t *testing.T) {
	t.Parallel()

	src := t.TempDir()
	dst := t.TempDir()
	require.NoError(t, EnsurePatchesDir(src))
	require.NoError(t, EnsurePatchesDir(dst))
	record := []byte(`{"schema_version":2,"id":"drop-envelope","files":["internal/store/sync.go"]}` + "\n")
	require.NoError(t, os.WriteFile(filepath.Join(src, PatchesDirName, "drop-envelope.json"), record, 0o644))

	require.NoError(t, PreservePatchRecords(src, dst))

	got, err := os.ReadFile(filepath.Join(dst, PatchesDirName, "drop-envelope.json"))
	require.NoError(t, err)
	assert.Equal(t, record, got)
}

func TestLoadPatchRecordsMalformedJSONFailsClosed(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, EnsurePatchesDir(dir))
	require.NoError(t, os.WriteFile(filepath.Join(dir, PatchesDirName, "broken.json"), []byte("{not-json"), 0o644))

	_, err := LoadPatchRecords(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "broken.json")
}

type patchTree struct {
	files   map[string]string
	records []string
}

func writePatchTree(t *testing.T, tree patchTree) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, EnsurePatchesDir(dir))
	for rel, body := range tree.files {
		path := filepath.Join(dir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
	}
	for _, raw := range tree.records {
		var rec PatchRecord
		require.NoError(t, json.Unmarshal([]byte(raw), &rec))
		name := rec.ID + ".json"
		if rec.ID == "" {
			name = "unnamed.json"
		}
		require.NoError(t, os.WriteFile(filepath.Join(dir, PatchesDirName, name), []byte(raw+"\n"), 0o644))
	}
	return dir
}

package generator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExportTemplate_PropagatesPersistenceErrors(t *testing.T) {
	t.Parallel()

	src, err := os.ReadFile(filepath.Join("templates", "export.go.tmpl"))
	require.NoError(t, err)
	content := string(src)

	require.NotContains(t, content, "defer writer.Flush()",
		"export must check flush errors explicitly, not defer-discard them")
	require.Contains(t, content, "finishExport")
	require.NotContains(t, content, "defer outFile.Close()",
		"export must check close errors in finishExport before success, not defer-discard them")
	require.Contains(t, content, `fmt.Errorf("closing export file: %w", err)`)
	require.Contains(t, content, "if err != nil && outFile != nil")
	require.Contains(t, content, `fmt.Errorf("flushing export: %w", err)`)
	require.Contains(t, content, `fmt.Errorf("writing export: %w", err)`)
}

func TestSyncTemplates_DoNotDiscardSaveSyncStateErrors(t *testing.T) {
	t.Parallel()

	for _, tmpl := range []string{"sync.go.tmpl", "graphql_sync.go.tmpl"} {
		t.Run(tmpl, func(t *testing.T) {
			t.Parallel()
			src, err := os.ReadFile(filepath.Join("templates", tmpl))
			require.NoError(t, err)
			content := string(src)
			require.NotContains(t, content, "_ = db.SaveSyncState",
				"%s must propagate SaveSyncState errors", tmpl)
			require.NotContains(t, content, "_ = db.SaveSyncProgress",
				"%s must propagate SaveSyncProgress errors", tmpl)
			require.NotContains(t, content, "warning: failed to save sync state",
				"%s must not downgrade checkpoint failures to warnings", tmpl)
			require.Equal(t, 0, strings.Count(content, "db.SaveSyncProgress("),
				"%s checkpoint writes must carry the bound scope", tmpl)
			require.Equal(t, 0, strings.Count(content, "db.SaveSyncState("),
				"%s checkpoint writes must carry the bound scope", tmpl)
			require.Equal(t, 0, strings.Count(content, "db.SaveSyncStateAt("),
				"%s checkpoint writes must carry the bound scope", tmpl)
			if tmpl == "sync.go.tmpl" {
				require.Equal(t, 0, strings.Count(content, "if err := db.SaveSyncStateInScope(resource"),
					"REST sync should keep cursor progress separate from watermark writes")
				require.Equal(t, 0, strings.Count(content, "if err := db.SaveSyncProgressInScope(resource"),
					"%s checkpoint writes after the attempt starts must be owned by the run", tmpl)
				require.Equal(t, 2, strings.Count(content, "if err := db.SaveSyncProgressInRun(resource"),
					"%s must check per-page and incomplete-final progress checkpoints", tmpl)
				require.Equal(t, 1, strings.Count(content, "claimedFilters, claimedKnown, err := syncClaimAttempt(db, resource, scopeKey, base,"),
					"%s must check the attempt checkpoint, which also records the run and filter set", tmpl)
				require.Contains(t, content, "SaveSyncStateAtInRun(resource, scopeKey, runID, finalCursor, cachedCount, watermark)")
			} else {
				require.Equal(t, 1, strings.Count(content, "if err := db.SaveSyncStateInScope(resource"),
					"%s must certify completion only at the natural final checkpoint", tmpl)
				require.Equal(t, 5, strings.Count(content, "if err := db.SaveSyncProgressInScope(resource"),
					"%s must check reset, attempt, lossy-page, per-page, and partial-final progress checkpoints", tmpl)
			}
			require.True(t, strings.Contains(content, "saving sync state for"),
				"%s should wrap final SaveSyncState failures", tmpl)
		})
	}
}

func TestSyncTemplate_TreatsPersistenceErrorsAsCritical(t *testing.T) {
	t.Parallel()

	src, err := os.ReadFile(filepath.Join("templates", "sync.go.tmpl"))
	require.NoError(t, err)
	content := string(src)

	require.Contains(t, content, "isSyncStatePersistenceError")
	require.Contains(t, content, "isSyncStatePersistenceError(res.Err) || criticalResources[res.Resource]")
}

func TestWorkflowArchiveTemplate_FailsOnPersistenceErrors(t *testing.T) {
	t.Parallel()

	src, err := os.ReadFile(filepath.Join("templates", "channel_workflow.go.tmpl"))
	require.NoError(t, err)
	content := string(src)

	require.Contains(t, content, "isSyncStatePersistenceError(res.Err)")
	require.Contains(t, content, `return fmt.Errorf("archiving %s: %w", resource, res.Err)`)
}

func TestGeneratedExport_FinishExportBeforeSuccessMessage(t *testing.T) {
	t.Parallel()

	outputDir := generatePetstore(t)
	exportGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "export.go"))
	require.NoError(t, err)
	content := string(exportGo)
	require.Contains(t, content, "finishExport")
	require.Contains(t, content, `fmt.Errorf("closing export file: %w", err)`)
	require.NotContains(t, content, "defer writer.Flush()")
	successIdx := strings.Index(content, "Exported %d records")
	finishIdx := strings.LastIndex(content, "finishExport()")
	require.Greater(t, successIdx, finishIdx, "success message must follow finishExport in generated export")
}

func TestGeneratedSync_PropagatesEveryResourceCheckpoint(t *testing.T) {
	t.Parallel()

	outputDir := generatePetstore(t)
	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	content := string(syncGo)

	require.NotContains(t, content, "warning: failed to save sync state")
	require.Equal(t, 0, strings.Count(content, "if err := db.SaveSyncStateInScope(resource"))
	require.Equal(t, 0, strings.Count(content, "if err := db.SaveSyncProgressInScope(resource"))
	require.Equal(t, 2, strings.Count(content, "if err := db.SaveSyncProgressInRun(resource"))
	// The walk-start write also records the run and filter set; it propagates its error the same way.
	require.Equal(t, 1, strings.Count(content, "claimedFilters, claimedKnown, err := syncClaimAttempt(db, resource, scopeKey, base,"))
	require.Contains(t, content, `Err: fmt.Errorf("saving sync progress for %s: starting attempt: %w", resource, err)`)
	require.Contains(t, content, "SaveSyncStateAtInRun(resource, scopeKey, runID, finalCursor, cachedCount, watermark)")
	require.Equal(t, 0, strings.Count(content, "db.SaveSyncProgress("))
	require.Equal(t, 0, strings.Count(content, "db.SaveSyncState("))
	require.Equal(t, 0, strings.Count(content, "db.SaveSyncStateAt("))
	require.Contains(t, content, `Err: fmt.Errorf("saving sync state for %s: %w", resource, stateErr)`)
}

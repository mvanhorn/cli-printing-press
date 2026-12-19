package generator

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/require"
)

// TestGenerate_EmitsDeriveScopeHyphenatedParent covers a hyphenated parent
// resource. The typed FK column is normalized ("agent_runners_id"), so the
// write-through backfill map must use the same key. A raw "agent-runners_id"
// key never matches the NOT NULL column, and the raw item strands in generic
// resources.
func TestGenerate_EmitsDeriveScopeHyphenatedParent(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("derive-scope-hyphen")
	apiSpec.Auth = spec.AuthConfig{Type: "none"}
	apiSpec.Resources = map[string]spec.Resource{
		"agent-runners": {
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:     "GET",
					Path:       "/agent-runners",
					Response:   spec.ResponseDef{Type: "array"},
					Pagination: &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					IDField:    "id",
				},
			},
			SubResources: map[string]spec.Resource{
				"sessions": {
					Endpoints: map[string]spec.Endpoint{
						"list": {
							Method:     "GET",
							Path:       "/agent-runners/{agentRunnerId}/sessions",
							Response:   spec.ResponseDef{Type: "array"},
							Pagination: &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
							IDField:    "id",
						},
					},
				},
			},
		},
	}
	outputDir := filepath.Join(t.TempDir(), "derive-scope-hyphen-pp-cli")
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true, MCP: true}
	require.NoError(t, gen.Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err, "generated store.go must exist")
	storeSrcStr := string(storeSrc)
	require.Contains(t, storeSrcStr, `"agent_runners_id" TEXT NOT NULL`,
		"sessions table must have the normalized NOT NULL parent FK column")
	require.Contains(t, storeSrcStr, `"agent_runners_id": "agent-runner"`,
		"childScopeColumnSources must key on the normalized typed FK column")
	require.NotContains(t, storeSrcStr, `"agent-runners_id"`,
		"a raw hyphenated scope key never matches the typed column")

	testSrc := `package store

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

// A raw write-through item carries only the singular parent reference. The
// backfill must fill the normalized NOT NULL FK so the typed insert lands.
func TestUpsertBatch_DerivesHyphenatedParentScope(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	items := []json.RawMessage{
		json.RawMessage(` + "`" + `{"id":"sess-001","agent-runner":"runner-X"}` + "`" + `),
	}
	stored, _, typedFailures, err := s.UpsertBatchDetailed("sessions", items)
	if err != nil || stored != 1 {
		t.Fatalf("UpsertBatchDetailed stored=%d err=%v", stored, err)
	}
	if typedFailures != 0 {
		t.Fatalf("typedFailures = %d, want 0 (scope not derived)", typedFailures)
	}
	var typed int
	if err := s.DB().QueryRow(` + "`" + `SELECT COUNT(*) FROM "sessions" WHERE agent_runners_id = ?` + "`" + `, "runner-X").Scan(&typed); err != nil {
		t.Fatalf("count typed sessions: %v", err)
	}
	if typed != 1 {
		t.Fatalf("typed sessions with agent_runners_id=runner-X = %d, want 1", typed)
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "store", "derive_scope_hyphen_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(testSrc), 0o644))

	runGoCommandRequired(t, outputDir, "mod", "tidy")
	runGoCommandRequired(t, outputDir, "test", "./internal/store",
		"-run", "TestUpsertBatch_DerivesHyphenatedParentScope", "-count=1", "-v")
	requireGeneratedCompiles(t, outputDir)
}

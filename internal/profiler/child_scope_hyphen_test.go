package profiler

import (
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestProfiler_ChildScopeColumnSources_HyphenatedParent asserts the scope
// column for a hyphenated parent matches the typed FK column the schema
// builder emits (hyphen to underscore, plus "_id"). The source stays the
// singular parent reference.
func TestProfiler_ChildScopeColumnSources_HyphenatedParent(t *testing.T) {
	// The hyphenated parent is declared with a sub-resource, the shape that
	// yields a hyphenated ParentResource in printed CLIs.
	s := &spec.APISpec{
		Name: "hyphen-parent",
		Resources: map[string]spec.Resource{
			"agent-runners": {
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:   "GET",
						Path:     "/agent-runners",
						Response: spec.ResponseDef{Type: "array"},
						IDField:  "id",
					},
				},
				SubResources: map[string]spec.Resource{
					"sessions": {
						Endpoints: map[string]spec.Endpoint{
							"list": {
								Method:     "GET",
								Path:       "/agent-runners/{agentRunnerId}/sessions",
								Response:   spec.ResponseDef{Type: "array"},
								IDField:    "id",
								Pagination: &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
							},
						},
					},
				},
			},
		},
	}
	prof := Profile(s)
	require.Len(t, prof.DependentSyncResources, 1)
	dep := prof.DependentSyncResources[0]
	assert.Equal(t, "agent-runners", dep.ParentResource)
	assert.Equal(t, ReconcileModePerParent, dep.ReconcileMode)
	assert.Equal(t, "agent_runners_id", dep.ParentScopeColumn)
	assert.Equal(t,
		[]ChildScopeSource{{Column: "agent_runners_id", Source: "agent-runner"}},
		prof.ChildScopeColumnSources())

	t.Run("fallback_without_reconcile_metadata", func(t *testing.T) {
		p := &APIProfile{DependentSyncResources: []DependentResource{
			{Name: "sessions", ParentResource: "agent-runners"},
		}}
		assert.Equal(t,
			[]ChildScopeSource{{Column: "agent_runners_id", Source: "agent-runner"}},
			p.ChildScopeColumnSources())
	})
}

func TestParentFKColumnName(t *testing.T) {
	assert.Equal(t, "projects_id", ParentFKColumnName("projects"))
	assert.Equal(t, "agent_runners_id", ParentFKColumnName("agent-runners"))
	assert.Equal(t, "chat_attendees_id", ParentFKColumnName("chat_attendees"))
}

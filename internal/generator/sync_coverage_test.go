package generator

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/require"
)

// TestSyncCoverageRecord generates one CLI and runs the sync coverage
// contract: each checkpoint records the sync run that wrote it and the
// filters that narrowed it, an incremental walk cannot clear a filtered
// record, every writer that does not keep the record resets it to unknown,
// an empty parent stamps its dependent complete only when that emptiness
// is proven by this run, a narrowing spec default counts as a filter, a
// dependent covers no more than its parent checkpoint, a walk that lost its
// checkpoint to another run does not stamp it, and a --latest-only head
// refresh keeps the filter record. A dependent's coverage time is bounded by
// the parent snapshot it enumerated, a walk claims its checkpoint only while
// the record it planned from is unchanged, and skipped parent partitions keep
// a dependent's record filtered, and only a finished attempt proves a record
// a later walk carries forward.
func TestSyncCoverageRecord(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("coverage")
	apiSpec.Auth = spec.AuthConfig{Type: "none"}
	apiSpec.BaseURL = "https://{server}.example.com"
	apiSpec.EndpointTemplateVars = []string{"server"}
	apiSpec.Resources = map[string]spec.Resource{
		"clients": {
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:     "GET",
					Path:       "/clients",
					Response:   spec.ResponseDef{Type: "array", Item: "Client"},
					Pagination: &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					IDField:    "id",
					Params: []spec.Param{
						{Name: "since", Type: "string"},
						{Name: "dates", Type: "string"},
						{Name: "account_id", Type: "string", GlobalScope: true},
					},
				},
			},
		},
		"projects": {
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:          "GET",
					Path:            "/projects",
					Response:        spec.ResponseDef{Type: "array", Item: "Project"},
					Pagination:      &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					IDField:         "id",
					MembershipField: "is_member",
				},
				"get": {
					Method:   "GET",
					Path:     "/projects/{projectId}",
					Response: spec.ResponseDef{Type: "object", Item: "Project"},
					IDField:  "id",
				},
			},
		},
		"orders": {
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:     "GET",
					Path:       "/orders",
					Response:   spec.ResponseDef{Type: "array", Item: "Order"},
					Pagination: &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					IDField:    "id",
					Params: []spec.Param{
						{Name: "status", In: "query", Type: "string", Default: "open", Enum: []string{"open", "closed"}},
					},
				},
			},
		},
		"notes": {
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:     "GET",
					Path:       "/notes",
					Response:   spec.ResponseDef{Type: "array", Item: "Note"},
					Pagination: &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					IDField:    "id",
					Params: []spec.Param{
						{Name: "order_by", In: "query", Type: "string", Default: "created"},
					},
				},
			},
		},
		"modules": {
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:     "GET",
					Path:       "/projects/{projectId}/modules",
					Response:   spec.ResponseDef{Type: "array", Item: "Module"},
					Pagination: &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					IDField:    "id",
				},
			},
		},
	}
	apiSpec.Types = map[string]spec.TypeDef{
		"Client":  {Fields: []spec.TypeField{{Name: "id", Type: "string"}, {Name: "name", Type: "string"}}},
		"Project": {Fields: []spec.TypeField{{Name: "id", Type: "string"}, {Name: "name", Type: "string"}, {Name: "is_member", Type: "boolean"}}},
		"Module":  {Fields: []spec.TypeField{{Name: "id", Type: "string"}, {Name: "name", Type: "string"}}},
		"Order":   {Fields: []spec.TypeField{{Name: "id", Type: "string"}, {Name: "name", Type: "string"}}},
		"Note":    {Fields: []spec.TypeField{{Name: "id", Type: "string"}, {Name: "name", Type: "string"}}},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	syncSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	for _, needle := range []string{"sync_run_id TEXT", "filters_hash TEXT", "func (s *Store) SyncCoverage(", "func (s *Store) StartSyncAttemptInScope(", "var ErrSyncCheckpointSuperseded", "func (s *Store) SaveSyncStateAtInRun(", "func (s *Store) ResetSyncHeadIfCurrent(", "func (s *Store) StartSyncAttemptFromBase(", "func (s *Store) SaveSyncStateBoundedInRun(", "covered_as_of DATETIME", "filters_proven INTEGER", "func (s *Store) HasStoredRows("} {
		require.Contains(t, string(storeSrc), needle)
	}
	for _, needle := range []string{"beginSyncRun()", "func syncFiltersHash(", "func syncStampEmptyParentChild(", "db.StartSyncAttemptInScope(resource, scopeKey,", "db.StartSyncAttemptInScope(dep.Name, scopeKey,", "func syncDependentRecordedFiltersHash(", "db.ResetSyncHeadIfCurrent(resource, scopeKey)", "func syncClaimAttempt(", `parentSkips = append(parentSkips, "membership")`} {
		require.Contains(t, string(syncSrc), needle)
	}

	inlineTest := `package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"` + naming.CLI(apiSpec.Name) + `/internal/store"
)

type covCall struct {
	path   string
	params map[string]string
}

type covClient struct {
	template map[string]string
	dry      bool
	calls    []covCall
	body     func(path string, params map[string]string) json.RawMessage
	fail     bool
	// onDryRunCheck runs at the walk's dry-run check, which sits between
	// its checkpoint read and its claim.
	onDryRunCheck func()
}

func (c *covClient) Get(_ context.Context, path string, params map[string]string) (json.RawMessage, error) {
	copied := map[string]string{}
	for k, v := range params {
		copied[k] = v
	}
	c.calls = append(c.calls, covCall{path: path, params: copied})
	if c.fail {
		return nil, errors.New("upstream unavailable")
	}
	if c.dry {
		return json.RawMessage("{\"dry_run\":true}"), nil
	}
	if c.body != nil {
		return c.body(path, copied), nil
	}
	return json.RawMessage("[]"), nil
}

func (c *covClient) RateLimit() float64 { return 0 }
func (c *covClient) IsDryRun() bool {
	if c.onDryRunCheck != nil {
		hook := c.onDryRunCheck
		c.onDryRunCheck = nil
		hook()
	}
	return c.dry
}
func (c *covClient) CurrentTemplateVars() map[string]string {
	if len(c.template) == 0 {
		return nil
	}
	return c.template
}

func covDB(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func covItems(ids ...string) json.RawMessage {
	items := make([]any, 0, len(ids))
	for _, id := range ids {
		items = append(items, map[string]any{"id": id, "name": id})
	}
	raw, _ := json.Marshal(items)
	return raw
}

func covFlat(t *testing.T, c *covClient, db *store.Store, resource, since string, full bool, params *syncUserParams) {
	t.Helper()
	var buf bytes.Buffer
	res := syncResource(context.Background(), c, db, resource, since, full, 0, false, false, "", params, &buf)
	if res.Err != nil || res.Warn != nil {
		t.Fatalf("sync %s err=%v warn=%v events=%s", resource, res.Err, res.Warn, buf.String())
	}
}

func covModules(t *testing.T) dependentResourceDef {
	t.Helper()
	for _, dep := range dependentResourceDefs() {
		if dep.Name == "modules" {
			return dep
		}
	}
	t.Fatal("modules dependent was not generated")
	return dependentResourceDef{}
}

func covDep(t *testing.T, c *covClient, db *store.Store, params *syncUserParams) {
	t.Helper()
	covDepRun(t, c, db, params, false)
}

func covDepRun(t *testing.T, c *covClient, db *store.Store, params *syncUserParams, latestOnly bool) {
	t.Helper()
	var buf bytes.Buffer
	res := syncDependentResource(context.Background(), c, db, covModules(t), "", true, 0, latestOnly, false, "", params, &buf, 1, nil)
	if res.Err != nil || res.Warn != nil {
		t.Fatalf("sync modules err=%v warn=%v events=%s", res.Err, res.Warn, buf.String())
	}
}

func covOf(t *testing.T, db *store.Store, resource, scope string) store.SyncCoverage {
	t.Helper()
	cov, err := db.SyncCoverage(resource, scope)
	if err != nil {
		t.Fatalf("coverage %s: %v", resource, err)
	}
	return cov
}

func covColumns(t *testing.T, db *store.Store, resource string) (sql.NullString, sql.NullString) {
	t.Helper()
	var run, hash sql.NullString
	if err := db.DB().QueryRow("SELECT sync_run_id, filters_hash FROM sync_state WHERE resource_type = ?", resource).Scan(&run, &hash); err != nil {
		t.Fatalf("columns %s: %v", resource, err)
	}
	return run, hash
}

func TestCoverageRecordsRunAndFilters(t *testing.T) {
	run := beginSyncRun()
	db := covDB(t)
	covFlat(t, &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("a", "b") }}, db, "clients", "", true, nil)
	cov := covOf(t, db, "clients", "")
	if !cov.Known || !cov.Complete || cov.Filtered || cov.RunID != run {
		t.Fatalf("unfiltered from-scratch walk = %+v, want known complete unfiltered run %s", cov, run)
	}
	if _, hash := covColumns(t, db, "clients"); !hash.Valid || hash.String != "" {
		t.Fatalf("unfiltered hash = %+v, want ''", hash)
	}

	for name, walk := range map[string]struct {
		since  string
		params *syncUserParams
	}{
		"param":          {params: &syncUserParams{flatGlobal: map[string]string{"statuses": "Online"}}},
		"global-param":   {params: &syncUserParams{trueGlobal: map[string]string{"region": "us"}}},
		"resource-param": {params: &syncUserParams{perResource: map[string]map[string]string{"clients": {"status": "Online"}}}},
		"since":          {since: "2024-01-01T00:00:00Z"},
	} {
		db := covDB(t)
		covFlat(t, &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("a") }}, db, "clients", walk.since, true, walk.params)
		cov := covOf(t, db, "clients", "")
		if !cov.Known || !cov.Complete || !cov.Filtered {
			t.Fatalf("%s walk = %+v, want known complete filtered", name, cov)
		}
		if _, hash := covColumns(t, db, "clients"); !hash.Valid || !strings.HasPrefix(hash.String, "sha256:") {
			t.Fatalf("%s hash = %+v", name, hash)
		}
	}

	// A global-scope selector keys the checkpoint instead of filtering it.
	db = covDB(t)
	params := &syncUserParams{trueGlobal: map[string]string{"account_id": "acct-a"}}
	covFlat(t, &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("a") }}, db, "clients", "", true, params)
	scope := syncCheckpointScope("clients", false, params, nil, nil)
	if cov := covOf(t, db, "clients", scope); !cov.Known || !cov.Complete || cov.Filtered {
		t.Fatalf("tenant-selected walk = %+v", cov)
	}
	if cov := covOf(t, db, "clients", ""); cov.Known || cov.Complete {
		t.Fatalf("another scope read as covered: %+v", cov)
	}
	if cov := covOf(t, db, "missing", ""); cov.Known || cov.Complete {
		t.Fatalf("missing row read as covered: %+v", cov)
	}
}

func TestFilteredThenIncrementalStaysFiltered(t *testing.T) {
	beginSyncRun()
	db := covDB(t)
	c := &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("online") }}
	covFlat(t, c, db, "clients", "", true, &syncUserParams{flatGlobal: map[string]string{"statuses": "Online"}})
	filtered := covOf(t, db, "clients", "")
	if !filtered.Filtered {
		t.Fatalf("filtered walk = %+v", filtered)
	}

	next := beginSyncRun()
	c.calls = nil
	covFlat(t, c, db, "clients", "", false, nil)
	if len(c.calls) == 0 || c.calls[0].params["since"] == "" {
		t.Fatalf("second walk was not incremental: %+v", c.calls)
	}
	cov := covOf(t, db, "clients", "")
	if !cov.Known || !cov.Complete || !cov.Filtered || cov.RunID != next {
		t.Fatalf("incremental walk after a filtered one = %+v, want filtered run %s", cov, next)
	}

	// Only a from-scratch unfiltered walk clears the record.
	covFlat(t, c, db, "clients", "", true, nil)
	if cov := covOf(t, db, "clients", ""); !cov.Complete || cov.Filtered {
		t.Fatalf("--full unfiltered walk = %+v", cov)
	}
}

func TestIncrementalKeepsUnknownRecord(t *testing.T) {
	beginSyncRun()
	db := covDB(t)
	c := &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("a") }}
	covFlat(t, c, db, "clients", "", true, nil)
	// An older writer stamps the watermark without a run or filter record.
	if err := db.SaveSyncStateAt("clients", "", 1, time.Now().UTC().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if cov := covOf(t, db, "clients", ""); cov.Known || cov.Complete {
		t.Fatalf("unscoped stamp read as covered: %+v", cov)
	}
	c.calls = nil
	covFlat(t, c, db, "clients", "", false, nil)
	if len(c.calls) == 0 || c.calls[0].params["since"] == "" {
		t.Fatalf("walk was not incremental: %+v", c.calls)
	}
	if cov := covOf(t, db, "clients", ""); cov.Known || cov.Complete {
		t.Fatalf("incremental walk over an unknown record = %+v, want unknown", cov)
	}
}

func TestRecordedFiltersHashRule(t *testing.T) {
	for _, tc := range []struct {
		own         string
		fromScratch bool
		stored      string
		storedKnown bool
		want        string
		wantKnown   bool
	}{
		{"sha256:x", false, "", true, "sha256:x", true},
		{"sha256:x", true, "", false, "sha256:x", true},
		{"", true, "sha256:y", true, "", true},
		{"", true, "", false, "", true},
		{"", false, "sha256:y", true, "sha256:y", true},
		{"", false, "", true, "", true},
		{"", false, "", false, "", false},
	} {
		got, known := syncRecordedFiltersHash(tc.own, tc.fromScratch, tc.stored, tc.storedKnown)
		if got != tc.want || known != tc.wantKnown {
			t.Fatalf("%+v = %q %t", tc, got, known)
		}
	}
	if syncFiltersHash("clients", false, "", "", nil) != "" {
		t.Fatal("unfiltered walk hashed")
	}
	a := syncFiltersHash("clients", false, "", "", &syncUserParams{flatGlobal: map[string]string{"statuses": "Online", "sort": "name"}})
	b := syncFiltersHash("clients", false, "", "", &syncUserParams{flatGlobal: map[string]string{"sort": "name", "statuses": "Online"}})
	if a == "" || a != b {
		t.Fatalf("hash not stable: %q %q", a, b)
	}
	if syncFiltersHash("clients", false, "", "", &syncUserParams{flatGlobal: map[string]string{"account_id": "a"}}) != "" {
		t.Fatal("global-scope selector hashed as a filter")
	}
	if syncFiltersHash("modules", true, "", "", &syncUserParams{flatGlobal: map[string]string{"statuses": "Online"}}) != "" {
		t.Fatal("flat --param hashed for a dependent walk it does not reach")
	}
}

func TestWritersResetRecord(t *testing.T) {
	c := &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("a") }}
	for name, write := range map[string]func(*store.Store) error{
		"clear":             func(db *store.Store) error { return db.ClearSyncScopeIfCurrent("clients", "") },
		"rebind":            func(db *store.Store) error { _, _, _, err := db.BindSyncScope("clients", "template:server=b"); return err },
		"SaveSyncStateAt":   func(db *store.Store) error { return db.SaveSyncStateAt("clients", "", 1, time.Now().UTC()) },
		"SaveSyncState":     func(db *store.Store) error { return db.SaveSyncState("clients", "", 1) },
		"SaveSyncProgress":  func(db *store.Store) error { return db.SaveSyncProgress("clients", "cur", 1) },
		"SaveSyncCursor":    func(db *store.Store) error { return db.SaveSyncCursor("clients", "cur") },
		"SaveSyncStateAtInScope": func(db *store.Store) error {
			return db.SaveSyncStateAtInScope("clients", "", "", 1, time.Now().UTC())
		},
		"SaveSyncProgressInScope": func(db *store.Store) error { return db.SaveSyncProgressInScope("clients", "", "cur", 1) },
	} {
		beginSyncRun()
		db := covDB(t)
		covFlat(t, c, db, "clients", "", true, nil)
		if run, hash := covColumns(t, db, "clients"); !run.Valid || !hash.Valid {
			t.Fatalf("%s: walk left no record: %+v %+v", name, run, hash)
		}
		if err := write(db); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if run, hash := covColumns(t, db, "clients"); run.Valid || hash.Valid {
			t.Fatalf("%s kept run=%+v hash=%+v", name, run, hash)
		}
		if cov := covOf(t, db, "clients", ""); cov.Known || cov.Complete {
			t.Fatalf("%s: coverage after reset = %+v", name, cov)
		}
	}
}

func TestLegacyStoreReadsUnknown(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		"CREATE TABLE sync_state (resource_type TEXT PRIMARY KEY, last_cursor TEXT, last_synced_at DATETIME, total_count INTEGER DEFAULT 0, last_attempt_complete INTEGER NOT NULL DEFAULT 0, scope_key TEXT NOT NULL DEFAULT '')",
		"INSERT INTO sync_state(resource_type, last_cursor, last_synced_at, total_count, last_attempt_complete, scope_key) VALUES ('clients', '', '2020-01-01T00:00:00Z', 3, 1, '')",
		"PRAGMA user_version = 14",
	} {
		if _, err := raw.Exec(stmt); err != nil {
			raw.Close()
			t.Fatalf("seed %s: %v", stmt, err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	defer db.Close()
	cov := covOf(t, db, "clients", "")
	if cov.Known || cov.Complete || cov.Filtered {
		t.Fatalf("upgraded complete checkpoint = %+v, want unknown", cov)
	}
}

func TestParentAndChildShareRun(t *testing.T) {
	run := beginSyncRun()
	db := covDB(t)
	c := &covClient{body: func(path string, _ map[string]string) json.RawMessage {
		if strings.Contains(path, "/modules") {
			return covItems("m1")
		}
		return covItems("p1")
	}}
	covFlat(t, c, db, "projects", "", true, nil)
	covDep(t, c, db, nil)
	parent, child := covOf(t, db, "projects", ""), covOf(t, db, "modules", "")
	if !parent.Complete || !child.Complete || parent.RunID != run || child.RunID != run || child.Filtered {
		t.Fatalf("parent=%+v child=%+v run=%s", parent, child, run)
	}
}

func TestEmptyParentStampsProvenChild(t *testing.T) {
	empty := func(t *testing.T) *covClient {
		return &covClient{body: func(path string, _ map[string]string) json.RawMessage {
			if strings.Contains(path, "/modules") {
				t.Errorf("empty parent made a child request: %s", path)
			}
			return covItems()
		}}
	}

	run := beginSyncRun()
	db := covDB(t)
	c := empty(t)
	covFlat(t, c, db, "projects", "", true, nil)
	covDep(t, c, db, nil)
	child := covOf(t, db, "modules", "")
	if !child.Known || !child.Complete || child.Filtered || child.RunID != run {
		t.Fatalf("proven empty parent: child = %+v, want complete unfiltered run %s", child, run)
	}
	if _, _, count, err := db.GetSyncState("modules"); err != nil || count != 0 {
		t.Fatalf("child count=%d err=%v", count, err)
	}

	skips := map[string]func(t *testing.T, db *store.Store) (*covClient, *syncUserParams){
		"parent from an earlier run": func(t *testing.T, db *store.Store) (*covClient, *syncUserParams) {
			c := empty(t)
			covFlat(t, c, db, "projects", "", true, nil)
			beginSyncRun()
			return c, nil
		},
		"parent incomplete": func(t *testing.T, db *store.Store) (*covClient, *syncUserParams) {
			c := empty(t)
			covFlat(t, c, db, "projects", "", true, nil)
			if err := db.MarkSyncAttemptIncompleteIfCurrent("projects", ""); err != nil {
				t.Fatal(err)
			}
			return c, nil
		},
		"parent filtered": func(t *testing.T, db *store.Store) (*covClient, *syncUserParams) {
			c := empty(t)
			params := &syncUserParams{flatGlobal: map[string]string{"statuses": "Online"}}
			covFlat(t, c, db, "projects", "", true, params)
			return c, params
		},
		"parent in another scope": func(t *testing.T, db *store.Store) (*covClient, *syncUserParams) {
			c := empty(t)
			c.template = map[string]string{"server": "a"}
			covFlat(t, c, db, "projects", "", true, nil)
			c.template = map[string]string{"server": "b"}
			return c, nil
		},
		"child filtered": func(t *testing.T, db *store.Store) (*covClient, *syncUserParams) {
			c := empty(t)
			covFlat(t, c, db, "projects", "", true, nil)
			return c, &syncUserParams{perResource: map[string]map[string]string{"modules": {"status": "Online"}}}
		},
		"never synced parent": func(t *testing.T, db *store.Store) (*covClient, *syncUserParams) {
			return empty(t), nil
		},
		"dry run": func(t *testing.T, db *store.Store) (*covClient, *syncUserParams) {
			c := empty(t)
			covFlat(t, c, db, "projects", "", true, nil)
			c.dry = true
			return c, nil
		},
	}
	for name, setup := range skips {
		beginSyncRun()
		db := covDB(t)
		c, params := setup(t, db)
		covDep(t, c, db, params)
		var n int
		if err := db.DB().QueryRow("SELECT COUNT(*) FROM sync_state WHERE resource_type = 'modules' AND last_attempt_complete = 1").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("%s: empty parent stamped the child complete", name)
		}
	}
}

func TestNarrowingDefaultIsAFilter(t *testing.T) {
	beginSyncRun()
	db := covDB(t)
	c := &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("o1") }}
	covFlat(t, c, db, "orders", "", true, nil)
	if len(c.calls) == 0 || c.calls[0].params["status"] != "open" {
		t.Fatalf("orders walk did not send the status=open default: %+v", c.calls)
	}
	if cov := covOf(t, db, "orders", ""); !cov.Known || !cov.Complete || !cov.Filtered {
		t.Fatalf("walk narrowed by a history-hiding default = %+v, want known complete filtered", cov)
	}
	def := syncFiltersHash("orders", false, "", "", nil)
	over := syncFiltersHash("orders", false, "", "", &syncUserParams{perResource: map[string]map[string]string{"orders": {"status": "closed"}}})
	if def == "" || over == "" || def == over {
		t.Fatalf("default hash %q, override hash %q: an override replaces the default entry", def, over)
	}

	// A default nothing classifies as narrowing (here a sort key) is not a filter.
	db = covDB(t)
	c = &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("n1") }}
	covFlat(t, c, db, "notes", "", true, nil)
	if len(c.calls) == 0 || c.calls[0].params["order_by"] != "created" {
		t.Fatalf("notes walk did not send its default: %+v", c.calls)
	}
	if cov := covOf(t, db, "notes", ""); !cov.Known || !cov.Complete || cov.Filtered {
		t.Fatalf("walk with an unclassified default = %+v, want known complete unfiltered", cov)
	}
}

func TestDependentRecordsParentCoverage(t *testing.T) {
	newClient := func() *covClient {
		return &covClient{body: func(path string, _ map[string]string) json.RawMessage {
			if strings.Contains(path, "/modules") {
				return covItems("m1")
			}
			return covItems("p1")
		}}
	}

	t.Run("complete unfiltered parent from an earlier run", func(t *testing.T) {
		beginSyncRun()
		db, c := covDB(t), newClient()
		covFlat(t, c, db, "projects", "", true, nil)
		run := beginSyncRun()
		covDep(t, c, db, nil)
		if child := covOf(t, db, "modules", ""); !child.Known || !child.Complete || child.Filtered || child.RunID != run {
			t.Fatalf("child = %+v, want known complete unfiltered run %s", child, run)
		}
	})
	t.Run("filtered parent", func(t *testing.T) {
		beginSyncRun()
		db, c := covDB(t), newClient()
		covFlat(t, c, db, "projects", "", true, &syncUserParams{flatGlobal: map[string]string{"statuses": "Online"}})
		covDep(t, c, db, nil)
		child := covOf(t, db, "modules", "")
		if !child.Known || !child.Complete || !child.Filtered {
			t.Fatalf("child of a filtered parent = %+v, want filtered", child)
		}
		_, parentHash := covColumns(t, db, "projects")
		if _, hash := covColumns(t, db, "modules"); hash.String == parentHash.String {
			t.Fatalf("child copied the parent hash %q instead of deriving one", hash.String)
		}
	})
	t.Run("incomplete parent", func(t *testing.T) {
		beginSyncRun()
		db, c := covDB(t), newClient()
		covFlat(t, c, db, "projects", "", true, nil)
		if err := db.MarkSyncAttemptIncompleteIfCurrent("projects", ""); err != nil {
			t.Fatal(err)
		}
		covDep(t, c, db, nil)
		if child := covOf(t, db, "modules", ""); !child.Known || !child.Filtered {
			t.Fatalf("child of an incomplete parent = %+v, want filtered", child)
		}
	})
	t.Run("unknown parent", func(t *testing.T) {
		beginSyncRun()
		db, c := covDB(t), newClient()
		covFlat(t, c, db, "projects", "", true, nil)
		if err := db.SaveSyncStateAt("projects", "", 1, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		covDep(t, c, db, nil)
		if child := covOf(t, db, "modules", ""); child.Known || child.Complete {
			t.Fatalf("child of an unknown parent = %+v, want unknown", child)
		}
	})
	t.Run("child filters win", func(t *testing.T) {
		beginSyncRun()
		db, c := covDB(t), newClient()
		covFlat(t, c, db, "projects", "", true, nil)
		params := &syncUserParams{perResource: map[string]map[string]string{"modules": {"status": "Online"}}}
		covDep(t, c, db, params)
		if _, hash := covColumns(t, db, "modules"); hash.String != syncFiltersHash("modules", true, "", "", params) {
			t.Fatalf("child hash %q, want its own filters", hash.String)
		}
	})
	t.Run("latest-only keeps an unknown record", func(t *testing.T) {
		beginSyncRun()
		db, c := covDB(t), newClient()
		covFlat(t, c, db, "projects", "", true, nil)
		covDep(t, c, db, nil)
		if err := db.SaveSyncStateAt("modules", "", 1, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		covDepRun(t, c, db, nil, true)
		if child := covOf(t, db, "modules", ""); child.Known {
			t.Fatalf("head refresh upgraded an unknown record: %+v", child)
		}
	})
	t.Run("latest-only carries the stored record", func(t *testing.T) {
		beginSyncRun()
		db, c := covDB(t), newClient()
		covFlat(t, c, db, "projects", "", true, nil)
		covDep(t, c, db, nil)
		// A head refresh leaves a multi-page parent incomplete; that alone
		// must not mark the child filtered.
		if err := db.MarkSyncAttemptIncompleteIfCurrent("projects", ""); err != nil {
			t.Fatal(err)
		}
		covDepRun(t, c, db, nil, true)
		if child := covOf(t, db, "modules", ""); !child.Known || child.Filtered {
			t.Fatalf("head refresh after a full walk = %+v, want the stored unfiltered record", child)
		}
	})
	t.Run("latest-only over an unfinished attempt records unknown", func(t *testing.T) {
		beginSyncRun()
		db, c := covDB(t), newClient()
		covFlat(t, c, db, "projects", "", true, nil)
		covDep(t, c, db, nil)
		// A new attempt that has not reached the end: its start writes a
		// known "" record that no walk has proven.
		if err := db.StartSyncAttemptInScope("modules", "", "", 0, "run-x", "", true); err != nil {
			t.Fatal(err)
		}
		covDepRun(t, c, db, nil, true)
		if child := covOf(t, db, "modules", ""); child.Known {
			t.Fatalf("head refresh over an unfinished child = %+v, want unknown", child)
		}
	})
	t.Run("latest-only keeps a filtered record", func(t *testing.T) {
		beginSyncRun()
		db, c := covDB(t), newClient()
		covFlat(t, c, db, "projects", "", true, nil)
		covDep(t, c, db, &syncUserParams{perResource: map[string]map[string]string{"modules": {"status": "Online"}}})
		covDepRun(t, c, db, nil, true)
		if child := covOf(t, db, "modules", ""); !child.Known || !child.Filtered {
			t.Fatalf("head refresh after a filtered walk = %+v, want filtered", child)
		}
	})
}

func TestSupersededCheckpointIsNotStamped(t *testing.T) {
	takeovers := map[string]func(db *store.Store, resource string) error{
		"another run": func(db *store.Store, resource string) error {
			return db.StartSyncAttemptInScope(resource, "", "", 0, "other-run", "sha256:other", true)
		},
		"a writer that does not track runs": func(db *store.Store, resource string) error {
			return db.ClearSyncScopeIfCurrent(resource, "")
		},
	}
	check := func(t *testing.T, name string, db *store.Store, resource string, res syncResult, events string) {
		t.Helper()
		if res.Err != nil || res.Warn == nil || !strings.Contains(res.Warn.Error(), "another sync run") {
			t.Fatalf("%s: err=%v warn=%v, want a takeover warning", name, res.Err, res.Warn)
		}
		if !strings.Contains(events, "checkpoint_superseded") {
			t.Fatalf("%s: events = %s", name, events)
		}
		var complete int
		if err := db.DB().QueryRow("SELECT last_attempt_complete FROM sync_state WHERE resource_type = ?", resource).Scan(&complete); err != nil {
			t.Fatal(err)
		}
		if complete != 0 {
			t.Fatalf("%s: the walk stamped a checkpoint it no longer owns", name)
		}
		run, hash := covColumns(t, db, resource)
		if strings.HasSuffix(name, "another run") && (run.String != "other-run" || hash.String != "sha256:other") {
			t.Fatalf("%s: the newer record was overwritten: run=%+v hash=%+v", name, run, hash)
		}
	}
	for name, take := range takeovers {
		beginSyncRun()
		db := covDB(t)
		taken := false
		c := &covClient{body: func(string, map[string]string) json.RawMessage {
			if !taken {
				taken = true
				if err := take(db, "clients"); err != nil {
					t.Errorf("takeover: %v", err)
				}
			}
			return covItems("a", "b")
		}}
		var buf bytes.Buffer
		res := syncResource(context.Background(), c, db, "clients", "", true, 0, false, false, "", nil, &buf)
		check(t, "flat "+name, db, "clients", res, buf.String())
		if n, err := db.Count("clients"); err != nil || n != 2 {
			t.Fatalf("flat %s: stored %d rows (err %v), want the fetched rows kept", name, n, err)
		}

		beginSyncRun()
		depDB := covDB(t)
		depTaken := false
		dc := &covClient{body: func(path string, _ map[string]string) json.RawMessage {
			if !strings.Contains(path, "/modules") {
				return covItems("p1")
			}
			if !depTaken {
				depTaken = true
				if err := take(depDB, "modules"); err != nil {
					t.Errorf("takeover: %v", err)
				}
			}
			return covItems("m1")
		}}
		covFlat(t, dc, depDB, "projects", "", true, nil)
		buf.Reset()
		res = syncDependentResource(context.Background(), dc, depDB, covModules(t), "", true, 0, false, false, "", nil, &buf, 1, nil)
		check(t, "dependent "+name, depDB, "modules", res, buf.String())
	}

	beginSyncRun()
	db := covDB(t)
	covFlat(t, &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("a") }}, db, "clients", "", true, nil)
	run, _ := covColumns(t, db, "clients")
	if err := db.SaveSyncStateAtInRun("clients", "", "not-the-run", "", 1, time.Now().UTC()); !errors.Is(err, store.ErrSyncCheckpointSuperseded) {
		t.Fatalf("write from another run = %v, want ErrSyncCheckpointSuperseded", err)
	}
	if err := db.SaveSyncProgressInRun("clients", "template:server=b", run.String, "", 1); err == nil || errors.Is(err, store.ErrSyncCheckpointSuperseded) {
		t.Fatalf("write for a rebound scope = %v, want the scope-changed error", err)
	}
	if err := db.SaveSyncProgressInRun("clients", "", run.String, "cur", 1); err != nil {
		t.Fatalf("owner write = %v", err)
	}
}

func TestHeadRefreshKeepsRecord(t *testing.T) {
	var failing bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failing {
			http.Error(w, "{\"error\":\"bad request\"}", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "[{\"id\":\"one\",\"name\":\"one\"}]")
	}))
	defer server.Close()
	t.Setenv("COVERAGE_BASE_URL", server.URL)

	trySync := func(t *testing.T, dbPath string, args ...string) error {
		t.Helper()
		cmd := newSyncCmd(&rootFlags{configPath: filepath.Join(t.TempDir(), "config.toml"), timeout: 5 * time.Second})
		var stdout bytes.Buffer
		cmd.SetOut(&stdout)
		cmd.SetErr(io.Discard)
		cmd.SetArgs(append([]string{"--db", dbPath, "--resources", "clients"}, args...))
		devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer devNull.Close()
		oldStderr, oldHuman := os.Stderr, humanFriendly
		os.Stderr, humanFriendly = devNull, false
		err = cmd.Execute()
		os.Stderr, humanFriendly = oldStderr, oldHuman
		return err
	}
	runSync := func(t *testing.T, dbPath string, args ...string) {
		t.Helper()
		if err := trySync(t, dbPath, args...); err != nil {
			t.Fatalf("sync %v: %v", args, err)
		}
	}
	coverage := func(t *testing.T, dbPath string) store.SyncCoverage {
		t.Helper()
		db, err := store.Open(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var scope string
		if err := db.DB().QueryRow("SELECT scope_key FROM sync_state WHERE resource_type = 'clients'").Scan(&scope); err != nil {
			t.Fatal(err)
		}
		return covOf(t, db, "clients", scope)
	}

	dbPath := filepath.Join(t.TempDir(), "unfiltered.db")
	runSync(t, dbPath, "--full")
	runSync(t, dbPath, "--latest-only")
	if cov := coverage(t, dbPath); !cov.Known || cov.Filtered {
		t.Fatalf("head refresh after an unfiltered full walk = %+v, want known unfiltered", cov)
	}

	dbPath = filepath.Join(t.TempDir(), "filtered.db")
	runSync(t, dbPath, "--full", "--param", "statuses=Online")
	runSync(t, dbPath, "--latest-only")
	if cov := coverage(t, dbPath); !cov.Known || !cov.Filtered {
		t.Fatalf("head refresh after a filtered walk = %+v, want known filtered", cov)
	}

	// A --full walk that fails before storing a page leaves an unfinished
	// record; the head refresh that follows must not inherit it.
	dbPath = filepath.Join(t.TempDir(), "unfinished.db")
	failing = true
	_ = trySync(t, dbPath, "--full")
	failing = false
	if cov := coverage(t, dbPath); cov.Complete {
		t.Fatalf("setup: failed --full = %+v", cov)
	}
	runSync(t, dbPath, "--latest-only")
	if cov := coverage(t, dbPath); cov.Known {
		t.Fatalf("head refresh after an unfinished walk = %+v, want unknown", cov)
	}
}

func TestDependentCoverageBoundedByParent(t *testing.T) {
	beginSyncRun()
	db := covDB(t)
	c := &covClient{body: func(path string, _ map[string]string) json.RawMessage {
		if strings.Contains(path, "/modules") {
			return covItems("m1")
		}
		return covItems("p1")
	}}
	covFlat(t, c, db, "projects", "", true, nil)
	parentAt := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if _, err := db.DB().Exec("UPDATE sync_state SET last_synced_at = ? WHERE resource_type = 'projects'", parentAt.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	beginSyncRun()
	walkStarted := time.Now().UTC().Add(-time.Minute)
	covDep(t, c, db, nil)
	child := covOf(t, db, "modules", "")
	if !child.Known || !child.Complete || child.Filtered {
		t.Fatalf("child = %+v, want known complete unfiltered", child)
	}
	if !child.SyncedAt.Equal(parentAt) {
		t.Fatalf("child coverage time = %s, want the parent snapshot %s", child.SyncedAt, parentAt)
	}
	// Freshness reads last_synced_at, which stays the walk time, so
	// auto-refresh does not see the child as stale and loop on it.
	if _, last, _, err := db.GetSyncState("modules"); err != nil || last.Before(walkStarted) {
		t.Fatalf("child last_synced_at = %s (err %v), want the walk time", last, err)
	}
	// A head refresh keeps the earlier bound.
	covDepRun(t, c, db, nil, true)
	if child := covOf(t, db, "modules", ""); child.SyncedAt.After(parentAt) {
		t.Fatalf("head refresh moved the coverage time to %s", child.SyncedAt)
	}
	// The next walk of a fresher parent moves the bound with it.
	covFlat(t, c, db, "projects", "", true, nil)
	covDep(t, c, db, nil)
	if child := covOf(t, db, "modules", ""); !child.SyncedAt.After(parentAt) {
		t.Fatalf("coverage time after a fresh parent = %s", child.SyncedAt)
	}
}

func TestClaimRequiresUnchangedBase(t *testing.T) {
	setup := func(t *testing.T) (*store.Store, store.SyncBase) {
		t.Helper()
		beginSyncRun()
		db := covDB(t)
		covFlat(t, &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("a") }}, db, "clients", "", true, &syncUserParams{flatGlobal: map[string]string{"statuses": "Online"}})
		if _, err := db.DB().Exec("UPDATE sync_state SET last_cursor = 'offset-40', last_attempt_complete = 0 WHERE resource_type = 'clients'"); err != nil {
			t.Fatal(err)
		}
		base, err := db.ReadSyncBase("clients", "")
		if err != nil {
			t.Fatal(err)
		}
		if base.Cursor != "offset-40" || !base.FiltersKnown || base.FiltersHash == "" {
			t.Fatalf("base = %+v, want the filtered resume point", base)
		}
		return db, base
	}
	// Another walk clears the row and starts an unfiltered attempt between
	// this walk's read and its claim.
	takeOver := func(t *testing.T, db *store.Store) {
		t.Helper()
		if err := db.ClearSyncScopeIfCurrent("clients", ""); err != nil {
			t.Fatal(err)
		}
		if err := db.StartSyncAttemptInScope("clients", "", "", 0, "run-b", "", true); err != nil {
			t.Fatal(err)
		}
	}

	db, base := setup(t)
	takeOver(t, db)
	if claimed, err := db.StartSyncAttemptFromBase("clients", "", base, "offset-40", 1, "run-a", base.FiltersHash, true, true); err != nil || claimed {
		t.Fatalf("claim over a changed base = %t, %v; want false", claimed, err)
	}
	if run, hash := covColumns(t, db, "clients"); run.String != "run-b" || !hash.Valid || hash.String != "" {
		t.Fatalf("failed claim wrote the row: run=%+v hash=%+v", run, hash)
	}

	// A walk that only carried the base record forward records unknown.
	db, base = setup(t)
	takeOver(t, db)
	got, known, err := syncClaimAttempt(db, "clients", "", base, "offset-40", 1, "run-a", base.FiltersHash, true, true, true)
	if err != nil || known || got != "" {
		t.Fatalf("carried claim over a changed base = %q %t %v, want unknown", got, known, err)
	}
	if run, hash := covColumns(t, db, "clients"); run.String != "run-a" || hash.Valid {
		t.Fatalf("row after the carried claim: run=%+v hash=%+v, want run-a and NULL", run, hash)
	}
	if cov := covOf(t, db, "clients", ""); cov.Known {
		t.Fatalf("coverage after the race = %+v, want unknown", cov)
	}

	// A record that does not depend on the base is claimed unchanged.
	db, base = setup(t)
	takeOver(t, db)
	if got, known, err := syncClaimAttempt(db, "clients", "", base, "", 0, "run-a", "sha256:own", true, false, false); err != nil || !known || got != "sha256:own" {
		t.Fatalf("own-filter claim = %q %t %v", got, known, err)
	}

	// The flat walk itself: it plans to resume the filtered cursor, another
	// walk takes the row over before the claim, and the walk must not inherit
	// that walk's unfiltered record.
	db, _ = setup(t)
	c := &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("a") }}
	c.onDryRunCheck = func() { takeOver(t, db) }
	covFlat(t, c, db, "clients", "", false, nil)
	if len(c.calls) == 0 || c.calls[0].params["after"] != "offset-40" {
		t.Fatalf("walk did not resume the planned cursor: %+v", c.calls)
	}
	if cov := covOf(t, db, "clients", ""); cov.Known {
		t.Fatalf("walk that lost its base race = %+v, want unknown", cov)
	}

	// An unchanged base is claimed with the carried record.
	db, base = setup(t)
	if got, known, err := syncClaimAttempt(db, "clients", "", base, "offset-40", 1, "run-a", base.FiltersHash, true, true, true); err != nil || !known || got != base.FiltersHash {
		t.Fatalf("claim over an unchanged base = %q %t %v", got, known, err)
	}
}

func TestSkippedParentsAreFiltered(t *testing.T) {
	c := &covClient{body: func(path string, _ map[string]string) json.RawMessage {
		if strings.Contains(path, "/modules") {
			return covItems("m-" + path)
		}
		return covItems("p1", "p2")
	}}
	run := func(t *testing.T, skip map[string]string) store.SyncCoverage {
		t.Helper()
		beginSyncRun()
		db := covDB(t)
		covFlat(t, c, db, "projects", "", true, nil)
		var buf bytes.Buffer
		res := syncDependentResource(context.Background(), c, db, covModules(t), "", true, 0, false, false, "", nil, &buf, 1, skip)
		if res.Err != nil {
			t.Fatalf("err=%v events=%s", res.Err, buf.String())
		}
		return covOf(t, db, "modules", "")
	}
	if cov := run(t, map[string]string{"p2": "not a member"}); !cov.Known || !cov.Filtered {
		t.Fatalf("child with a membership-skipped parent = %+v, want filtered", cov)
	}
	if cov := run(t, map[string]string{"p9": "not a member"}); !cov.Known || !cov.Complete || cov.Filtered {
		t.Fatalf("skip list naming no stored parent = %+v, want complete unfiltered", cov)
	}
}

func TestProofSurvivesHeadRefreshes(t *testing.T) {
	ctx := context.Background()
	// Every page says there is more, so a one-page head walk stops early.
	more := func(id string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf("{\"data\":[{\"id\":%q,\"name\":%q}],\"next_cursor\":\"next-%s\",\"has_more\":true}", id, id, id))
	}
	complete := func(t *testing.T, db *store.Store, resource string) int {
		t.Helper()
		var n int
		if err := db.DB().QueryRow("SELECT last_attempt_complete FROM sync_state WHERE resource_type = ?", resource).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Flat: a finished full walk, then two head refreshes (the reset sync
	// --latest-only makes, then a one-page walk) that each stop early. The
	// record stays known and unfiltered; Complete is false because the
	// latest attempt stopped early.
	beginSyncRun()
	db := covDB(t)
	covFlat(t, &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("a") }}, db, "clients", "", true, nil)
	for i := 0; i < 2; i++ {
		if err := db.ResetSyncHeadIfCurrent("clients", ""); err != nil {
			t.Fatal(err)
		}
		beginSyncRun()
		var buf bytes.Buffer
		head := &covClient{body: func(string, map[string]string) json.RawMessage { return more("h") }}
		if res := syncResource(ctx, head, db, "clients", "", false, 1, true, false, "", nil, &buf); res.Err != nil {
			t.Fatalf("head refresh %d: %v", i+1, res.Err)
		}
		if complete(t, db, "clients") != 0 {
			t.Fatalf("setup: head refresh %d finished; it must stop early", i+1)
		}
		if cov := covOf(t, db, "clients", ""); !cov.Known || cov.Filtered || cov.Complete {
			t.Fatalf("after head refresh %d: %+v, want known unfiltered, not complete", i+1, cov)
		}
	}
	// The head reset zeroed the sync time and no refresh finished, so no
	// coverage time is claimed.
	if cov := covOf(t, db, "clients", ""); !cov.SyncedAt.IsZero() {
		t.Fatalf("coverage time after unfinished refreshes = %s, want none", cov.SyncedAt)
	}

	// Dependent: the same two early stops after a finished child walk.
	beginSyncRun()
	db = covDB(t)
	c := &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("p1") }}
	covFlat(t, c, db, "projects", "", true, nil)
	covDep(t, c, db, nil)
	for i := 0; i < 2; i++ {
		if err := db.ResetSyncHeadIfCurrent("modules", ""); err != nil {
			t.Fatal(err)
		}
		beginSyncRun()
		var buf bytes.Buffer
		head := &covClient{body: func(path string, _ map[string]string) json.RawMessage {
			if strings.Contains(path, "/modules") {
				return more("m")
			}
			return covItems("p1")
		}}
		if res := syncDependentResource(ctx, head, db, covModules(t), "", true, 1, true, false, "", nil, &buf, 1, nil); res.Err != nil {
			t.Fatalf("dependent head refresh %d: %v", i+1, res.Err)
		}
		if complete(t, db, "modules") != 0 {
			t.Fatalf("setup: dependent head refresh %d finished; it must stop early", i+1)
		}
		if cov := covOf(t, db, "modules", ""); !cov.Known || cov.Filtered {
			t.Fatalf("after dependent head refresh %d: %+v, want known unfiltered", i+1, cov)
		}
	}
}

func TestEmptyParentNeedsEmptyTable(t *testing.T) {
	// The parent's key field is absent from every stored parent row, so the
	// enumeration finds nothing to walk although the parent table is not
	// empty. That is not a proven empty parent.
	beginSyncRun()
	db := covDB(t)
	c := &covClient{body: func(path string, _ map[string]string) json.RawMessage {
		if strings.Contains(path, "/modules") {
			t.Errorf("unaddressable parent made a child request: %s", path)
		}
		return covItems("p1")
	}}
	covFlat(t, c, db, "projects", "", true, nil)
	dep := covModules(t)
	params := append([]dependentPathParamDef(nil), dep.PathParams...)
	for i := range params {
		params[i].Field = "slug"
	}
	dep.PathParams = params
	dep.KeyField = "slug"
	var buf bytes.Buffer
	res := syncDependentResource(context.Background(), c, db, dep, "", true, 0, false, false, "", nil, &buf, 1, nil)
	if res.Err != nil {
		t.Fatalf("dependent walk: %v (%s)", res.Err, buf.String())
	}
	var n int
	if err := db.DB().QueryRow("SELECT COUNT(*) FROM sync_state WHERE resource_type = 'modules' AND last_attempt_complete = 1").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("unaddressable parents stamped the child complete: %+v", covOf(t, db, "modules", ""))
	}
}

func TestUnfinishedBaseIsNotCarried(t *testing.T) {
	ctx := context.Background()
	var buf bytes.Buffer

	// An initial unfiltered attempt fails before storing a page. Its start
	// wrote a known "" record on an unfinished row.
	beginSyncRun()
	db := covDB(t)
	res := syncResource(ctx, &covClient{fail: true}, db, "clients", "", true, 0, false, false, "", nil, &buf)
	if res.Err == nil {
		t.Fatalf("failing walk succeeded: %s", buf.String())
	}
	if _, hash := covColumns(t, db, "clients"); !hash.Valid || hash.String != "" {
		t.Fatalf("setup: failed attempt left hash %+v, want a known \"\"", hash)
	}

	// A head walk, as auto-refresh runs it, must not inherit that record.
	beginSyncRun()
	head := &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("a") }}
	res = syncResource(ctx, head, db, "clients", "", false, 1, true, false, "", nil, &buf)
	if res.Err != nil {
		t.Fatalf("head walk: %v", res.Err)
	}
	if cov := covOf(t, db, "clients", ""); cov.Known {
		t.Fatalf("head walk over an unfinished attempt = %+v, want unknown", cov)
	}

	// Resuming an unfinished attempt's own cursor continues that attempt and
	// may carry its record into a walk that reaches the end.
	beginSyncRun()
	db = covDB(t)
	c := &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("a") }}
	covFlat(t, c, db, "clients", "", true, nil)
	if err := db.StartSyncAttemptInScope("clients", "", "offset-40", 1, "run-x", "", true); err != nil {
		t.Fatal(err)
	}
	beginSyncRun()
	c.calls = nil
	covFlat(t, c, db, "clients", "", false, nil)
	if len(c.calls) == 0 || c.calls[0].params["after"] != "offset-40" {
		t.Fatalf("walk did not resume the unfinished cursor: %+v", c.calls)
	}
	if cov := covOf(t, db, "clients", ""); !cov.Known || !cov.Complete || cov.Filtered {
		t.Fatalf("resumed walk = %+v, want known complete unfiltered", cov)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "sync_coverage_test.go"), []byte(inlineTest), 0o644))
	requireGeneratedCompiles(t, outputDir)
	out, err := runGoCommandOutput(t, outputDir, "test", "-count=1", "-v", "-run", "Test(CoverageRecordsRunAndFilters|FilteredThenIncrementalStaysFiltered|IncrementalKeepsUnknownRecord|RecordedFiltersHashRule|WritersResetRecord|LegacyStoreReadsUnknown|ParentAndChildShareRun|EmptyParentStampsProvenChild|NarrowingDefaultIsAFilter|DependentRecordsParentCoverage|SupersededCheckpointIsNotStamped|HeadRefreshKeepsRecord|DependentCoverageBoundedByParent|ClaimRequiresUnchangedBase|SkippedParentsAreFiltered|UnfinishedBaseIsNotCarried|ProofSurvivesHeadRefreshes|EmptyParentNeedsEmptyTable)$", "./internal/cli")
	require.NoError(t, err, out)
	for _, name := range []string{"CoverageRecordsRunAndFilters", "FilteredThenIncrementalStaysFiltered", "IncrementalKeepsUnknownRecord", "RecordedFiltersHashRule", "WritersResetRecord", "LegacyStoreReadsUnknown", "ParentAndChildShareRun", "EmptyParentStampsProvenChild", "NarrowingDefaultIsAFilter", "DependentRecordsParentCoverage", "SupersededCheckpointIsNotStamped", "HeadRefreshKeepsRecord", "DependentCoverageBoundedByParent", "ClaimRequiresUnchangedBase", "SkippedParentsAreFiltered", "UnfinishedBaseIsNotCarried", "ProofSurvivesHeadRefreshes", "EmptyParentNeedsEmptyTable"} {
		require.Contains(t, out, "--- PASS: Test"+name, out)
	}
}

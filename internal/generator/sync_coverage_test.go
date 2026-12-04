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
// and an empty parent stamps its dependent complete only when that emptiness
// is proven by this run.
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
					Method:     "GET",
					Path:       "/projects",
					Response:   spec.ResponseDef{Type: "array", Item: "Project"},
					Pagination: &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					IDField:    "id",
				},
				"get": {
					Method:   "GET",
					Path:     "/projects/{projectId}",
					Response: spec.ResponseDef{Type: "object", Item: "Project"},
					IDField:  "id",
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
		"Project": {Fields: []spec.TypeField{{Name: "id", Type: "string"}, {Name: "name", Type: "string"}}},
		"Module":  {Fields: []spec.TypeField{{Name: "id", Type: "string"}, {Name: "name", Type: "string"}}},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	syncSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	for _, needle := range []string{"sync_run_id TEXT", "filters_hash TEXT", "func (s *Store) SyncCoverage(", "func (s *Store) StartSyncAttemptInScope("} {
		require.Contains(t, string(storeSrc), needle)
	}
	for _, needle := range []string{"beginSyncRun()", "func syncFiltersHash(", "func syncStampEmptyParentChild(", "db.StartSyncAttemptInScope(resource, scopeKey,", "db.StartSyncAttemptInScope(dep.Name, scopeKey,"} {
		require.Contains(t, string(syncSrc), needle)
	}

	inlineTest := `package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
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
}

func (c *covClient) Get(_ context.Context, path string, params map[string]string) (json.RawMessage, error) {
	copied := map[string]string{}
	for k, v := range params {
		copied[k] = v
	}
	c.calls = append(c.calls, covCall{path: path, params: copied})
	if c.dry {
		return json.RawMessage("{\"dry_run\":true}"), nil
	}
	if c.body != nil {
		return c.body(path, copied), nil
	}
	return json.RawMessage("[]"), nil
}

func (c *covClient) RateLimit() float64 { return 0 }
func (c *covClient) IsDryRun() bool      { return c.dry }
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
	var buf bytes.Buffer
	res := syncDependentResource(context.Background(), c, db, covModules(t), "", true, 0, false, false, "", params, &buf, 1)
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
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "sync_coverage_test.go"), []byte(inlineTest), 0o644))
	requireGeneratedCompiles(t, outputDir)
	out, err := runGoCommandOutput(t, outputDir, "test", "-count=1", "-v", "-run", "Test(CoverageRecordsRunAndFilters|FilteredThenIncrementalStaysFiltered|IncrementalKeepsUnknownRecord|RecordedFiltersHashRule|WritersResetRecord|LegacyStoreReadsUnknown|ParentAndChildShareRun|EmptyParentStampsProvenChild)$", "./internal/cli")
	require.NoError(t, err, out)
	for _, name := range []string{"CoverageRecordsRunAndFilters", "FilteredThenIncrementalStaysFiltered", "IncrementalKeepsUnknownRecord", "RecordedFiltersHashRule", "WritersResetRecord", "LegacyStoreReadsUnknown", "ParentAndChildShareRun", "EmptyParentStampsProvenChild"} {
		require.Contains(t, out, "--- PASS: Test"+name, out)
	}
}

package generator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/require"
)

// TestSyncFiltersRecord generates one CLI and runs the sync filter-record
// contract (sync_state.filters_hash): a filtered walk records its filters, an
// unfiltered from-scratch walk records "", a walk that only adds to an
// earlier one carries that walk's record when it is proven and records
// unknown otherwise, every writer that does not track the record resets it to
// unknown, a narrowing spec default counts as a filter, a dependent records
// its own filters, and an empty parent stamps its dependent complete only
// when that emptiness is proven.
func TestSyncFiltersRecord(t *testing.T) {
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
	for _, needle := range []string{"filters_hash TEXT", "type SyncFilters struct", "func (s *Store) ReadSyncCheckpoint(", "func (s *Store) SaveSyncStateAtInScopeWithFilters(", "func (s *Store) HasStoredRows("} {
		require.Contains(t, string(storeSrc), needle)
	}
	for _, needle := range []string{"func syncFiltersHash(", "func syncRecordedFilters(", "func syncStampEmptyParentChild(", "db.SaveSyncStateInScopeWithFilters(dep.Name, scopeKey"} {
		require.Contains(t, string(syncSrc), needle)
	}
	for _, gone := range []string{"sync_run_id", "SyncCoverage", "covered_as_of", "filters_proven"} {
		require.NotContains(t, string(storeSrc), gone)
		require.NotContains(t, string(syncSrc), gone)
	}

	inlineTest := `package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
func (c *covClient) IsDryRun() bool    { return c.dry }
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

func covDep(t *testing.T, c *covClient, db *store.Store, params *syncUserParams, skip map[string]string) {
	t.Helper()
	var buf bytes.Buffer
	res := syncDependentResource(context.Background(), c, db, covModules(t), "", true, 0, false, false, "", params, &buf, 1, skip)
	if res.Err != nil || res.Warn != nil {
		t.Fatalf("sync modules err=%v warn=%v events=%s", res.Err, res.Warn, buf.String())
	}
}

func covCP(t *testing.T, db *store.Store, resource, scope string) store.SyncCheckpoint {
	t.Helper()
	cp, err := db.ReadSyncCheckpoint(resource, scope)
	if err != nil {
		t.Fatalf("checkpoint %s: %v", resource, err)
	}
	return cp
}

func covUnfiltered(cp store.SyncCheckpoint) bool {
	return cp.Complete && cp.Filters.Known && cp.Filters.Hash == ""
}

func covFiltered(cp store.SyncCheckpoint) bool {
	return cp.Filters.Known && strings.HasPrefix(cp.Filters.Hash, "sha256:")
}

func covHash(t *testing.T, db *store.Store, resource string) sql.NullString {
	t.Helper()
	var hash sql.NullString
	if err := db.DB().QueryRow("SELECT filters_hash FROM sync_state WHERE resource_type = ?", resource).Scan(&hash); err != nil {
		t.Fatalf("filters_hash %s: %v", resource, err)
	}
	return hash
}

func TestWalkRecordsFilters(t *testing.T) {
	db := covDB(t)
	covFlat(t, &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("a", "b") }}, db, "clients", "", true, nil)
	if cp := covCP(t, db, "clients", ""); !covUnfiltered(cp) {
		t.Fatalf("unfiltered from-scratch walk = %+v, want complete with a known \"\" record", cp)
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
		if cp := covCP(t, db, "clients", ""); !cp.Complete || !covFiltered(cp) {
			t.Fatalf("%s walk = %+v, want complete and filtered", name, cp)
		}
	}

	// A resource with no incremental filter drops --since and walks every
	// page, so the walk is unfiltered.
	db = covDB(t)
	covFlat(t, &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("a") }}, db, "notes", "2024-01-01T00:00:00Z", true, nil)
	if cp := covCP(t, db, "notes", ""); !covUnfiltered(cp) {
		t.Fatalf("--since on a resource without an incremental filter = %+v, want complete and unfiltered", cp)
	}

	// A global-scope selector keys the checkpoint instead of filtering it.
	db = covDB(t)
	params := &syncUserParams{trueGlobal: map[string]string{"account_id": "acct-a"}}
	covFlat(t, &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("a") }}, db, "clients", "", true, params)
	scope := syncCheckpointScope("clients", false, params, nil, nil)
	if cp := covCP(t, db, "clients", scope); !covUnfiltered(cp) {
		t.Fatalf("tenant-selected walk = %+v", cp)
	}
	if cp := covCP(t, db, "clients", ""); cp.Complete || cp.Filters.Known {
		t.Fatalf("another scope read as %+v, want the empty checkpoint", cp)
	}
	if cp := covCP(t, db, "missing", ""); cp.Complete || cp.Filters.Known {
		t.Fatalf("missing row read as %+v, want the empty checkpoint", cp)
	}
}

func TestFilteredThenIncrementalStaysFiltered(t *testing.T) {
	db := covDB(t)
	c := &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("online") }}
	covFlat(t, c, db, "clients", "", true, &syncUserParams{flatGlobal: map[string]string{"statuses": "Online"}})
	filtered := covCP(t, db, "clients", "")
	if !covFiltered(filtered) {
		t.Fatalf("filtered walk = %+v", filtered)
	}
	c.calls = nil
	covFlat(t, c, db, "clients", "", false, nil)
	if len(c.calls) == 0 || c.calls[0].params["since"] == "" {
		t.Fatalf("second walk was not incremental: %+v", c.calls)
	}
	if cp := covCP(t, db, "clients", ""); !cp.Complete || cp.Filters != filtered.Filters {
		t.Fatalf("incremental walk after a filtered one = %+v, want the filtered record %+v", cp, filtered.Filters)
	}
	// Only a from-scratch unfiltered walk clears the record.
	covFlat(t, c, db, "clients", "", true, nil)
	if cp := covCP(t, db, "clients", ""); !covUnfiltered(cp) {
		t.Fatalf("--full unfiltered walk = %+v", cp)
	}
}

func TestIncrementalKeepsUnknownRecord(t *testing.T) {
	db := covDB(t)
	c := &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("a") }}
	covFlat(t, c, db, "clients", "", true, nil)
	// A writer that does not track filters stamps the watermark.
	if err := db.SaveSyncStateAt("clients", "", 1, time.Now().UTC().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	c.calls = nil
	covFlat(t, c, db, "clients", "", false, nil)
	if len(c.calls) == 0 || c.calls[0].params["since"] == "" {
		t.Fatalf("walk was not incremental: %+v", c.calls)
	}
	if cp := covCP(t, db, "clients", ""); !cp.Complete || cp.Filters.Known {
		t.Fatalf("incremental walk over an unknown record = %+v, want unknown", cp)
	}
}

func TestUnfinishedBaseIsNotCarried(t *testing.T) {
	ctx := context.Background()
	var buf bytes.Buffer

	// A filtered walk completes. An unfiltered attempt then starts, writes
	// its "" record and stops with no cursor, leaving the old watermark.
	db := covDB(t)
	c := &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("a") }}
	covFlat(t, c, db, "clients", "", true, &syncUserParams{flatGlobal: map[string]string{"statuses": "Online"}})
	if err := db.SaveSyncProgressInScopeWithFilters("clients", "", "", 1, store.SyncFilters{Known: true}); err != nil {
		t.Fatal(err)
	}
	c.calls = nil
	covFlat(t, c, db, "clients", "", false, nil)
	if len(c.calls) == 0 || c.calls[0].params["since"] == "" {
		t.Fatalf("walk was not incremental: %+v", c.calls)
	}
	if cp := covCP(t, db, "clients", ""); !cp.Complete || cp.Filters.Known {
		t.Fatalf("incremental walk over an unfinished attempt = %+v, want unknown", cp)
	}

	// An initial unfiltered attempt fails before storing a page; a head walk
	// must not inherit the "" record it wrote.
	db = covDB(t)
	res := syncResource(ctx, &covClient{fail: true}, db, "clients", "", true, 0, false, false, "", nil, &buf)
	if res.Err == nil {
		t.Fatalf("failing walk succeeded: %s", buf.String())
	}
	if hash := covHash(t, db, "clients"); !hash.Valid || hash.String != "" {
		t.Fatalf("setup: failed attempt left hash %+v, want a known \"\"", hash)
	}
	res = syncResource(ctx, c, db, "clients", "", false, 1, true, false, "", nil, &buf)
	if res.Err != nil {
		t.Fatalf("head walk: %v", res.Err)
	}
	if cp := covCP(t, db, "clients", ""); cp.Filters.Known {
		t.Fatalf("head walk over an unfinished attempt = %+v, want unknown", cp)
	}

	// Resuming an unfinished attempt's own cursor continues that attempt and
	// carries its record into a walk that reaches the end.
	db = covDB(t)
	covFlat(t, c, db, "clients", "", true, nil)
	if err := db.SaveSyncProgressInScopeWithFilters("clients", "", "offset-40", 1, store.SyncFilters{Known: true}); err != nil {
		t.Fatal(err)
	}
	c.calls = nil
	covFlat(t, c, db, "clients", "", false, nil)
	if len(c.calls) == 0 || c.calls[0].params["after"] != "offset-40" {
		t.Fatalf("walk did not resume the unfinished cursor: %+v", c.calls)
	}
	if cp := covCP(t, db, "clients", ""); !covUnfiltered(cp) {
		t.Fatalf("resumed walk = %+v, want complete with a known \"\" record", cp)
	}
}

func TestLatestOnlyRecordsUnknown(t *testing.T) {
	db := covDB(t)
	c := &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("a") }}
	covFlat(t, c, db, "clients", "", true, nil)
	// The sync command clears the checkpoint before a --latest-only walk.
	if err := db.ClearSyncScopeIfCurrent("clients", ""); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	res := syncResource(context.Background(), c, db, "clients", "", false, 1, true, false, "", nil, &buf)
	if res.Err != nil {
		t.Fatalf("head walk: %v", res.Err)
	}
	if cp := covCP(t, db, "clients", ""); cp.Filters.Known {
		t.Fatalf("--latest-only walk = %+v, want unknown", cp)
	}
}

func TestRecordedFiltersRule(t *testing.T) {
	complete := func(hash string, known bool) store.SyncCheckpoint {
		return store.SyncCheckpoint{Complete: true, Filters: store.SyncFilters{Hash: hash, Known: known}}
	}
	unfinished := func(hash string, known bool) store.SyncCheckpoint {
		return store.SyncCheckpoint{Filters: store.SyncFilters{Hash: hash, Known: known}}
	}
	for i, tc := range []struct {
		own         string
		fromScratch bool
		resuming    bool
		stored      store.SyncCheckpoint
		want        store.SyncFilters
	}{
		{"sha256:x", false, false, complete("", true), store.SyncFilters{Hash: "sha256:x", Known: true}},
		{"sha256:x", true, false, unfinished("", false), store.SyncFilters{Hash: "sha256:x", Known: true}},
		{"", true, false, complete("sha256:y", true), store.SyncFilters{Known: true}},
		{"", true, false, unfinished("", false), store.SyncFilters{Known: true}},
		{"", false, false, complete("sha256:y", true), store.SyncFilters{Hash: "sha256:y", Known: true}},
		{"", false, false, complete("", true), store.SyncFilters{Known: true}},
		{"", false, false, complete("", false), store.UnknownSyncFilters},
		{"", false, false, unfinished("", true), store.UnknownSyncFilters},
		{"", false, true, unfinished("", true), store.SyncFilters{Known: true}},
	} {
		if got := syncRecordedFilters(tc.own, tc.fromScratch, tc.resuming, tc.stored); got != tc.want {
			t.Fatalf("case %d %+v = %+v", i, tc, got)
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
		"clear":            func(db *store.Store) error { return db.ClearSyncScopeIfCurrent("clients", "") },
		"rebind":           func(db *store.Store) error { _, _, _, err := db.BindSyncScope("clients", "template:server=b"); return err },
		"SaveSyncStateAt":  func(db *store.Store) error { return db.SaveSyncStateAt("clients", "", 1, time.Now().UTC()) },
		"SaveSyncState":    func(db *store.Store) error { return db.SaveSyncState("clients", "", 1) },
		"SaveSyncProgress": func(db *store.Store) error { return db.SaveSyncProgress("clients", "cur", 1) },
		"SaveSyncCursor":   func(db *store.Store) error { return db.SaveSyncCursor("clients", "cur") },
		"SaveSyncStateInScope": func(db *store.Store) error {
			return db.SaveSyncStateInScope("clients", "", "", 1)
		},
		"SaveSyncStateAtInScope": func(db *store.Store) error {
			return db.SaveSyncStateAtInScope("clients", "", "", 1, time.Now().UTC())
		},
		"SaveSyncProgressInScope": func(db *store.Store) error { return db.SaveSyncProgressInScope("clients", "", "cur", 1) },
	} {
		db := covDB(t)
		covFlat(t, c, db, "clients", "", true, nil)
		if hash := covHash(t, db, "clients"); !hash.Valid {
			t.Fatalf("%s: walk left no record", name)
		}
		if err := write(db); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if hash := covHash(t, db, "clients"); hash.Valid {
			t.Fatalf("%s kept hash=%+v", name, hash)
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
	if cp := covCP(t, db, "clients", ""); !cp.Complete || cp.Filters.Known {
		t.Fatalf("upgraded complete checkpoint = %+v, want complete with an unknown record", cp)
	}
}

func TestNarrowingDefaultIsAFilter(t *testing.T) {
	db := covDB(t)
	c := &covClient{body: func(string, map[string]string) json.RawMessage { return covItems("o1") }}
	covFlat(t, c, db, "orders", "", true, nil)
	if len(c.calls) == 0 || c.calls[0].params["status"] != "open" {
		t.Fatalf("orders walk did not send the status=open default: %+v", c.calls)
	}
	if cp := covCP(t, db, "orders", ""); !cp.Complete || !covFiltered(cp) {
		t.Fatalf("walk narrowed by a history-hiding default = %+v, want complete and filtered", cp)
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
	if cp := covCP(t, db, "notes", ""); !covUnfiltered(cp) {
		t.Fatalf("walk with an unclassified default = %+v, want complete and unfiltered", cp)
	}
}

func TestDependentRecordsOwnFilters(t *testing.T) {
	c := &covClient{body: func(path string, _ map[string]string) json.RawMessage {
		if strings.Contains(path, "/modules") {
			return covItems("m-" + path)
		}
		return covItems("p1", "p2")
	}}
	db := covDB(t)
	covFlat(t, c, db, "projects", "", true, nil)
	covDep(t, c, db, nil, nil)
	if cp := covCP(t, db, "modules", ""); !covUnfiltered(cp) {
		t.Fatalf("unfiltered dependent = %+v", cp)
	}

	params := &syncUserParams{perResource: map[string]map[string]string{"modules": {"status": "Online"}}}
	covDep(t, c, db, params, nil)
	if cp := covCP(t, db, "modules", syncCheckpointScope("modules", true, params, nil, nil)); !cp.Complete || !covFiltered(cp) {
		t.Fatalf("filtered dependent = %+v", cp)
	}

	// The record covers the walk's own filters only: a filtered parent is
	// recorded on the parent's row, not inherited.
	db = covDB(t)
	covFlat(t, c, db, "projects", "", true, &syncUserParams{flatGlobal: map[string]string{"statuses": "Online"}})
	covDep(t, c, db, nil, nil)
	if !covFiltered(covCP(t, db, "projects", "")) || !covUnfiltered(covCP(t, db, "modules", "")) {
		t.Fatalf("parent=%+v child=%+v", covCP(t, db, "projects", ""), covCP(t, db, "modules", ""))
	}
}

func TestSkippedParentsAreUnknown(t *testing.T) {
	c := &covClient{body: func(path string, _ map[string]string) json.RawMessage {
		if strings.Contains(path, "/modules") {
			return covItems("m-" + path)
		}
		return covItems("p1", "p2")
	}}
	run := func(t *testing.T, skip map[string]string) store.SyncCheckpoint {
		t.Helper()
		db := covDB(t)
		covFlat(t, c, db, "projects", "", true, nil)
		var buf bytes.Buffer
		res := syncDependentResource(context.Background(), c, db, covModules(t), "", true, 0, false, false, "", nil, &buf, 1, skip)
		if res.Err != nil {
			t.Fatalf("err=%v events=%s", res.Err, buf.String())
		}
		return covCP(t, db, "modules", "")
	}
	if cp := run(t, map[string]string{"p2": "not a member"}); cp.Filters.Known {
		t.Fatalf("child with a membership-skipped parent = %+v, want unknown", cp)
	}
	if cp := run(t, map[string]string{"p9": "not a member"}); !covUnfiltered(cp) {
		t.Fatalf("skip list naming no stored parent = %+v, want complete and unfiltered", cp)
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

	db := covDB(t)
	c := empty(t)
	covFlat(t, c, db, "projects", "", true, nil)
	covDep(t, c, db, nil, nil)
	parent, child := covCP(t, db, "projects", ""), covCP(t, db, "modules", "")
	if !covUnfiltered(child) || child.Count != 0 {
		t.Fatalf("proven empty parent: child = %+v, want complete and unfiltered with 0 rows", child)
	}
	if !child.SyncedAt.Equal(parent.SyncedAt) {
		t.Fatalf("child stamped at %s, want the parent's watermark %s", child.SyncedAt, parent.SyncedAt)
	}

	skips := map[string]func(t *testing.T, db *store.Store) (*covClient, *syncUserParams){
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
		"parent unknown": func(t *testing.T, db *store.Store) (*covClient, *syncUserParams) {
			c := empty(t)
			if err := db.SaveSyncState("projects", "", 0); err != nil {
				t.Fatal(err)
			}
			return c, nil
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
		"child rows still stored": func(t *testing.T, db *store.Store) (*covClient, *syncUserParams) {
			c := empty(t)
			if err := db.Upsert("modules", "m-stale", []byte("{\"id\":\"m-stale\",\"name\":\"stale\"}")); err != nil {
				t.Fatal(err)
			}
			covFlat(t, c, db, "projects", "", true, nil)
			return c, nil
		},
		"dry run": func(t *testing.T, db *store.Store) (*covClient, *syncUserParams) {
			c := empty(t)
			covFlat(t, c, db, "projects", "", true, nil)
			c.dry = true
			return c, nil
		},
	}
	for name, setup := range skips {
		db := covDB(t)
		c, params := setup(t, db)
		covDep(t, c, db, params, nil)
		var n int
		if err := db.DB().QueryRow("SELECT COUNT(*) FROM sync_state WHERE resource_type = 'modules' AND last_attempt_complete = 1").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("%s: empty parent stamped the child complete", name)
		}
	}

	// A discriminator-dispatched parent stores its rows under the resources
	// they route to, so its own empty table proves nothing. The dispatcher is
	// installed only around this walk so it cannot mask the cases above.
	db = covDB(t)
	c = empty(t)
	covFlat(t, c, db, "projects", "", true, nil)
	prev, had := discriminatorDispatchers["projects"]
	discriminatorDispatchers["projects"] = discriminatorDispatch{Field: "kind", Values: map[string]string{"client": "clients"}}
	covDep(t, c, db, nil, nil)
	if had {
		discriminatorDispatchers["projects"] = prev
	} else {
		delete(discriminatorDispatchers, "projects")
	}
	if cp := covCP(t, db, "modules", ""); cp.Complete {
		t.Fatalf("discriminator-dispatched parent: empty parent stamped the child complete: %+v", cp)
	}
}

func TestEmptyParentNeedsEmptyTable(t *testing.T) {
	// The parent's key field is absent from every stored parent row, so the
	// enumeration finds nothing to walk although the parent table is not
	// empty. That is not a proven empty parent.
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
		t.Fatalf("unaddressable parents stamped the child complete: %+v", covCP(t, db, "modules", ""))
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "sync_filters_test.go"), []byte(inlineTest), 0o644))
	requireGeneratedCompiles(t, outputDir)
	names := []string{"WalkRecordsFilters", "FilteredThenIncrementalStaysFiltered", "IncrementalKeepsUnknownRecord", "UnfinishedBaseIsNotCarried", "LatestOnlyRecordsUnknown", "RecordedFiltersRule", "WritersResetRecord", "LegacyStoreReadsUnknown", "NarrowingDefaultIsAFilter", "DependentRecordsOwnFilters", "SkippedParentsAreUnknown", "EmptyParentStampsProvenChild", "EmptyParentNeedsEmptyTable"}
	out, err := runGoCommandOutput(t, outputDir, "test", "-count=1", "-v", "-run", "Test("+strings.Join(names, "|")+")$", "./internal/cli")
	require.NoError(t, err, out)
	for _, name := range names {
		require.Contains(t, out, "--- PASS: Test"+name, out)
	}
}

package store

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestGenericFTSBatchReplay(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// total_changes() is connection-local and includes FTS5 shadow tables.
	s.DB().SetMaxOpenConns(1)
	changes := func() int {
		t.Helper()
		var n int
		if err := s.DB().QueryRow("SELECT total_changes()").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// A generic-only resource has exactly one base-table write per item.
	const resource = "fts-probe"
	upsert := func(items ...json.RawMessage) {
		t.Helper()
		n, failed, typed, err := s.UpsertBatchDetailed(resource, items)
		if err != nil || n != len(items) || failed != 0 || typed != 0 {
			t.Fatalf("UpsertBatchDetailed = %d, %d, %d, %v; want %d, 0, 0, nil", n, failed, typed, err, len(items))
		}
	}
	assertHits := func(query string, want int) {
		t.Helper()
		rows, err := s.Search(query, 10, resource)
		if err != nil || len(rows) != want {
			t.Fatalf("Search(%q) = %q, %v; want %d hits", query, rows, err, want)
		}
	}
	first := json.RawMessage(`{"id":1,"title":"lighthouse","extra":{"z":["west","east"],"a":"coast"},"revision":1}`)
	second := json.RawMessage(`{"id":2,"title":"windmill"}`)
	upsert(first, second)
	assertHits("house", 1)
	assertHits("mill", 1)
	var content string
	if err := s.DB().QueryRow("SELECT content FROM resources_fts WHERE rowid = ?", ftsRowID(resource, "1")).Scan(&content); err != nil {
		t.Fatal(err)
	}
	if content != "coast west east lighthouse" {
		t.Errorf("indexed content = %q, want sorted object keys and original array order", content)
	}

	metadataOnly := json.RawMessage(`{"revision":2,"extra":{"a":"coast","z":["west","east"]},"title":"lighthouse","id":1}`)
	for i, item := range []json.RawMessage{first, metadataOnly} {
		if _, err := s.DB().Exec("UPDATE resources SET synced_at = NULL, updated_at = NULL"); err != nil {
			t.Fatal(err)
		}
		before := changes()
		upsert(item, second)
		if delta := changes() - before; delta != 2 {
			t.Errorf("replay %d wrote %d rows, want only the two resources", i, delta)
		}
		var refreshed int
		if err := s.DB().QueryRow(`SELECT count(*) FROM resources WHERE synced_at IS NOT NULL AND updated_at IS NOT NULL
			AND (id = '2' OR json_extract(data, '$.revision') = ?)`, i+1).Scan(&refreshed); err != nil || refreshed != 2 {
			t.Fatalf("replay %d refreshed %d resources, %v; want 2", i, refreshed, err)
		}
	}

	upsert(json.RawMessage(`{"id":1,"title":"watchtower"}`), second)
	assertHits("house", 0)
	assertHits("tower", 1)
	assertHits("coast", 1) // The merged resource retains detail omitted by the list.
	if deleted, err := s.ReconcileAll(resource, []string{"1"}, "", nil); err != nil || deleted != 1 {
		t.Fatalf("ReconcileAll = %d, %v; want one deletion", deleted, err)
	}
	assertHits("tower", 1)
	assertHits("mill", 0)
	// The search join alone would hide a leaked index row.
	var remaining int
	if err := s.DB().QueryRow("SELECT count(*) FROM resources_fts").Scan(&remaining); err != nil || remaining != 1 {
		t.Fatalf("remaining FTS rows = %d, %v; want 1", remaining, err)
	}
}

func TestGenericFTSRepairsIndex(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const resource = "fts-probe"
	item := json.RawMessage(`{"id":"one","title":"lighthouse"}`)
	if err := s.Upsert(resource, "one", item); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, damage string }{
		{"missing", "DELETE FROM resources_fts WHERE rowid = ?"},
		{"stale content", "UPDATE resources_fts SET content = 'outdated' WHERE rowid = ?"},
		{"wrong id", "UPDATE resources_fts SET id = 'two' WHERE rowid = ?"},
		{"wrong type", "UPDATE resources_fts SET resource_type = 'other' WHERE rowid = ?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.DB().Exec(tc.damage, ftsRowID(resource, "one")); err != nil {
				t.Fatal(err)
			}
			if rows, err := s.Search("house", 10, resource); err != nil || len(rows) != 0 {
				t.Fatalf("search after damage = %q, %v; want no hits", rows, err)
			}
			if _, _, err := s.UpsertBatch(resource, []json.RawMessage{item}); err != nil {
				t.Fatal(err)
			}
			if rows, err := s.Search("house", 10, resource); err != nil || len(rows) != 1 {
				t.Fatalf("search after repair = %q, %v; want one hit", rows, err)
			}
		})
	}
}

package generator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/stretchr/testify/require"
)

func TestGeneratedAnalyticsGroupByOrdersEqualCounts(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("analyticsgroupby")
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true, Analytics: true, MCP: true}
	require.NoError(t, gen.Generate())

	runtimeTest := strings.ReplaceAll(analyticsGroupByOrderRuntimeTest, "__MODULE_PATH__", generatedModulePath(t, outputDir))
	require.NoError(t, os.WriteFile(
		filepath.Join(outputDir, "internal", "cli", "analytics_groupby_order_test.go"),
		[]byte(runtimeTest),
		0o644,
	))
	requireGeneratedCompiles(t, outputDir)
	runGoCommand(t, outputDir, "test", "./internal/cli", "-run", "^TestAnalyticsGroupBy", "-count=1")
}

const analyticsGroupByOrderRuntimeTest = `package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"__MODULE_PATH__/internal/store"
)

func TestAnalyticsGroupByEqualCountsUseKeyOrder(t *testing.T) {
	dbPath := seedAnalyticsGroupByStore(t, []map[string]any{
		{"id": "1", "status": "Z"},
		{"id": "2", "status": "Z"},
		{"id": "3", "status": "Z"},
		{"id": "4", "status": "A"},
		{"id": "5", "status": "A"},
		{"id": "6", "status": "B"},
		{"id": "7", "status": "B"},
		{"id": "8", "status": "C"},
		{"id": "9", "status": "C"},
		{"id": "10", "status": "D"},
		{"id": "11", "status": "D"},
	})

	wantJSON := []groupByWant{
		{Value: "Z", Count: 3},
		{Value: "A", Count: 2},
		{Value: "B", Count: 2},
		{Value: "C", Count: 2},
		{Value: "D", Count: 2},
	}
	wantTable := "status\tCount\n---\t-----\nZ\t3\nA\t2\nB\t2\nC\t2\nD\t2\n"
	assertAnalyticsGroupByStable(t, dbPath, []string{"--type", "items", "--group-by", "status", "--limit", "0"}, wantJSON, wantTable)
}

func TestAnalyticsGroupByLimitKeepsDeterministicTopN(t *testing.T) {
	dbPath := seedAnalyticsGroupByStore(t, []map[string]any{
		{"id": "1", "status": "Z"},
		{"id": "2", "status": "Z"},
		{"id": "3", "status": "Z"},
		{"id": "4", "status": "A"},
		{"id": "5", "status": "A"},
		{"id": "6", "status": "B"},
		{"id": "7", "status": "B"},
		{"id": "8", "status": "C"},
		{"id": "9", "status": "C"},
		{"id": "10", "status": "D"},
		{"id": "11", "status": "D"},
	})

	wantJSON := []groupByWant{
		{Value: "Z", Count: 3},
		{Value: "A", Count: 2},
	}
	wantTable := "status\tCount\n---\t-----\nZ\t3\nA\t2\n"
	assertAnalyticsGroupByStable(t, dbPath, []string{"--type", "items", "--group-by", "status", "--limit", "2"}, wantJSON, wantTable)
}

func TestAnalyticsGroupByNilBucketTiesAreDeterministic(t *testing.T) {
	dbPath := seedAnalyticsGroupByStore(t, []map[string]any{
		{"id": "1", "status": ""},
		{"id": "2", "status": "(none)"},
		{"id": "3", "status": "<nil>"},
		{"id": "4", "status": "A"},
		{"id": "5", "status": nil},
		{"id": "6", "status": "A"},
		{"id": "7", "status": ""},
		{"id": "8", "status": "(none)"},
		{"id": "9", "status": "<nil>"},
		{"id": "10"},
	})

	wantJSON := []groupByWant{
		{Value: "", Count: 2},
		{Value: "(none)", Count: 2},
		{Value: "<nil>", Count: 2},
		{Value: "A", Count: 2},
		{Value: nil, Count: 2},
	}
	wantTable := "status\tCount\n---\t-----\n\t2\n\"(none)\"\t2\n<nil>\t2\nA\t2\n(none)\t2\n"
	assertAnalyticsGroupByStable(t, dbPath, []string{"--type", "items", "--group-by", "status", "--limit", "0"}, wantJSON, wantTable)
}

func TestAnalyticsGroupByHigherNilCountStillRanksFirst(t *testing.T) {
	dbPath := seedAnalyticsGroupByStore(t, []map[string]any{
		{"id": "1", "status": "B"},
		{"id": "2", "status": "A"},
		{"id": "3", "status": nil},
		{"id": "4"},
	})

	wantJSON := []groupByWant{
		{Value: nil, Count: 2},
		{Value: "A", Count: 1},
	}
	wantTable := "status\tCount\n---\t-----\n(none)\t2\nA\t1\n"
	assertAnalyticsGroupByStable(t, dbPath, []string{"--type", "items", "--group-by", "status", "--limit", "2"}, wantJSON, wantTable)
}

func TestAnalyticsGroupByLimitDropsNilWhenNamedKeysTie(t *testing.T) {
	dbPath := seedAnalyticsGroupByStore(t, []map[string]any{
		{"id": "1", "status": "B"},
		{"id": "2", "status": "A"},
		{"id": "3", "status": ""},
		{"id": "4", "status": nil},
	})

	wantJSON := []groupByWant{
		{Value: "", Count: 1},
		{Value: "A", Count: 1},
	}
	wantTable := "status\tCount\n---\t-----\n\t1\nA\t1\n"
	assertAnalyticsGroupByStable(t, dbPath, []string{"--type", "items", "--group-by", "status", "--limit", "2"}, wantJSON, wantTable)
}

func TestAnalyticsGroupByUnknownFieldStillErrors(t *testing.T) {
	dbPath := seedAnalyticsGroupByStore(t, []map[string]any{
		{"id": "1", "status": "open"},
	})
	stdout, stderr, err := runAnalyticsGroupByCmd(t, dbPath, "--type", "items", "--group-by", "bogus", "--json")
	if err == nil {
		t.Fatalf("unknown field exited 0; stdout=%q stderr=%q", stdout, stderr)
	}
	if !strings.Contains(err.Error(), ` + "`" + `group-by field "bogus" was not found` + "`" + `) {
		t.Fatalf("unknown field error = %v", err)
	}
}

type groupByWant struct {
	Value any
	Count int
}

func assertAnalyticsGroupByStable(t *testing.T, dbPath string, args []string, wantJSON []groupByWant, wantTable string) {
	t.Helper()
	jsonArgs := append(append([]string{}, args...), "--json")
	var firstJSON, firstTable string
	for i := 0; i < 40; i++ {
		stdout, stderr, err := runAnalyticsGroupByCmd(t, dbPath, jsonArgs...)
		if err != nil {
			t.Fatalf("json run %d: %v\nstderr=%s\nstdout=%s", i, err, stderr, stdout)
		}
		got := decodeAnalyticsGroupByJSON(t, stdout)
		if !groupByRowsEqual(got, wantJSON) {
			t.Fatalf("json run %d: got %#v, want %#v\nstdout=%s", i, got, wantJSON, stdout)
		}
		if i == 0 {
			firstJSON = stdout
		} else if stdout != firstJSON {
			t.Fatalf("json run %d drifted:\nfirst=%s\nlater=%s", i, firstJSON, stdout)
		}

		stdout, stderr, err = runAnalyticsGroupByCmd(t, dbPath, args...)
		if err != nil {
			t.Fatalf("table run %d: %v\nstderr=%s\nstdout=%s", i, err, stderr, stdout)
		}
		if stdout != wantTable {
			t.Fatalf("table run %d: got %q, want %q", i, stdout, wantTable)
		}
		if i == 0 {
			firstTable = stdout
		} else if stdout != firstTable {
			t.Fatalf("table run %d drifted:\nfirst=%q\nlater=%q", i, firstTable, stdout)
		}
	}
}

func decodeAnalyticsGroupByJSON(t *testing.T, stdout string) []groupByWant {
	t.Helper()
	var rows []struct {
		Value any ` + "`" + `json:"value"` + "`" + `
		Count int ` + "`" + `json:"count"` + "`" + `
	}
	if err := json.Unmarshal([]byte(stdout), &rows); err != nil {
		t.Fatalf("group-by json = %q: %v", stdout, err)
	}
	out := make([]groupByWant, 0, len(rows))
	for _, row := range rows {
		out = append(out, groupByWant{Value: row.Value, Count: row.Count})
	}
	return out
}

func groupByRowsEqual(got, want []groupByWant) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i].Count != want[i].Count {
			return false
		}
		if want[i].Value == nil {
			if got[i].Value != nil {
				return false
			}
			continue
		}
		if fmt.Sprint(got[i].Value) != fmt.Sprint(want[i].Value) {
			return false
		}
	}
	return true
}

func seedAnalyticsGroupByStore(t *testing.T, records []map[string]any) string {
	t.Helper()
	isolateAnalyticsGroupByHome(t)
	dbPath := filepath.Join(t.TempDir(), "data.db")
	db, err := store.OpenWithContext(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()
	for _, rec := range records {
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatalf("marshal seed: %v", err)
		}
		id, _ := rec["id"].(string)
		if err := db.Upsert("items", id, raw); err != nil {
			t.Fatalf("upsert seed: %v", err)
		}
	}
	return dbPath
}

func runAnalyticsGroupByCmd(t *testing.T, dbPath string, args ...string) (string, string, error) {
	t.Helper()
	root := RootCmd()
	var stdout, stderr strings.Builder
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	full := append([]string{"analytics"}, args...)
	full = append(full, "--db", dbPath)
	root.SetArgs(full)
	err := root.Execute()
	return stdout.String(), stderr.String(), err
}

func isolateAnalyticsGroupByHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("PRINTING_PRESS_VERIFY", "")
	t.Setenv("PRINTING_PRESS_DOGFOOD", "")
	t.Setenv("PRINTING_PRESS_VERIFY_LIVE_HTTP", "")
}
`

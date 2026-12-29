package generator

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/require"
)

func TestGeneratedListMetaReportsSeparateTotal(t *testing.T) {
	t.Parallel()

	apiSpec := dualCountSpec()
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, MCP: true}
	require.NoError(t, gen.Generate())

	skill, err := os.ReadFile(filepath.Join(outputDir, "SKILL.md"))
	require.NoError(t, err)
	require.Contains(t, string(skill), "meta.total_count")

	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "dual_count_behavior_test.go"), []byte(dualCountBehaviorTest()), 0o644))
	requireGeneratedCompiles(t, outputDir)
	runGoCommandRequired(t, outputDir, "test", "./internal/cli", "-run", "TestDualCount", "-count=1")
}

func dualCountSpec() *spec.APISpec {
	apiSpec := minimalSpec("dualcount")
	apiSpec.Auth = spec.AuthConfig{Type: "none"}
	apiSpec.Learn.Disabled = true
	apiSpec.Owner = "test-owner"
	apiSpec.OwnerName = "Test Author"
	apiSpec.Resources = map[string]spec.Resource{
		"widgets": {
			Description: "Widgets",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:       "GET",
					Path:         "/widgets",
					Description:  "List widgets",
					Response:     spec.ResponseDef{Type: "array"},
					ResponsePath: "data",
					Params: []spec.Param{
						{Name: "offset", Type: "integer"},
						{Name: "limit", Type: "integer"},
						{Name: "sample", Type: "string"},
					},
					Pagination: &spec.Pagination{Type: "offset", CursorParam: "offset", LimitParam: "limit"},
				},
				"get": {
					Method:      "GET",
					Path:        "/widgets/{id}",
					Description: "Get a widget",
					Params:      []spec.Param{{Name: "id", Type: "string", Required: true, Positional: true}},
				},
			},
		},
	}
	return apiSpec
}

func dualCountBehaviorTest() string {
	return `package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestDualCountCLIReportsSeparateTotal(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(dualCountHandler))
	t.Cleanup(server.Close)
	t.Setenv("DUALCOUNT_BASE_URL", server.URL)

	bothOut, _ := runDualCount(t, "widgets", "list", "--limit", "20", "--json")
	both := dualCountMeta(t, bothOut)
	if both["count"] != float64(20) || both["total_count"] != float64(57) || both["has_more"] != true || both["next_cursor"] != "20" || both["next_cursor_flag"] != "--offset" {
		t.Fatalf("both meta = %#v\n%s", both, bothOut)
	}
	if !strings.Contains(bothOut, "w0") || !strings.Contains(bothOut, "w19") || strings.Contains(bothOut, "w20") {
		t.Fatalf("both items = %s", bothOut)
	}

	selected, _ := runDualCount(t, "widgets", "list", "--limit", "20", "--json", "--select", "id")
	selectedMeta := dualCountMeta(t, selected)
	if selectedMeta["count"] != float64(20) || selectedMeta["total_count"] != float64(57) || selectedMeta["has_more"] != true || selectedMeta["next_cursor"] != "20" {
		t.Fatalf("select meta = %#v\n%s", selectedMeta, selected)
	}
	if strings.Contains(selected, "detail-") || !strings.Contains(selected, "w0") {
		t.Fatalf("select output = %s", selected)
	}

	compact, _ := runDualCount(t, "widgets", "list", "--limit", "20", "--json", "--compact")
	compactMeta := dualCountMeta(t, compact)
	if compactMeta["count"] != float64(20) || compactMeta["total_count"] != float64(57) || compactMeta["has_more"] != true || compactMeta["next_cursor"] != "20" {
		t.Fatalf("compact meta = %#v\n%s", compactMeta, compact)
	}
	if strings.Contains(compact, "detail-") || !strings.Contains(compact, "w0") {
		t.Fatalf("compact output = %s", compact)
	}

	nestedOut, _ := runDualCount(t, "widgets", "list", "--limit", "20", "--sample", "nested", "--json")
	nested := dualCountMeta(t, nestedOut)
	if nested["count"] != float64(20) || nested["total_count"] != float64(57) {
		t.Fatalf("nested meta = %#v\n%s", nested, nestedOut)
	}

	countOut, _ := runDualCount(t, "widgets", "list", "--limit", "20", "--sample", "count", "--json")
	countMeta := dualCountMeta(t, countOut)
	if countMeta["count"] != float64(20) || countMeta["has_more"] != false {
		t.Fatalf("count-only meta = %#v\n%s", countMeta, countOut)
	}
	if _, ok := countMeta["total_count"]; ok {
		t.Fatalf("count-only meta includes total_count: %#v", countMeta)
	}
	if _, ok := countMeta["next_cursor"]; ok {
		t.Fatalf("count-only meta includes next_cursor: %#v", countMeta)
	}

	totalOut, _ := runDualCount(t, "widgets", "list", "--limit", "20", "--sample", "total", "--json")
	totalMeta := dualCountMeta(t, totalOut)
	if totalMeta["count"] != float64(57) || totalMeta["has_more"] != true || totalMeta["next_cursor"] != "20" {
		t.Fatalf("total-only meta = %#v\n%s", totalMeta, totalOut)
	}
	if _, ok := totalMeta["total_count"]; ok {
		t.Fatalf("total-only meta includes total_count: %#v", totalMeta)
	}

	plainOut, _ := runDualCount(t, "widgets", "list", "--limit", "20", "--sample", "neither", "--json")
	plain := dualCountMeta(t, plainOut)
	if plain["has_more"] != false {
		t.Fatalf("neither meta = %#v\n%s", plain, plainOut)
	}
	if _, ok := plain["count"]; ok {
		t.Fatalf("neither meta includes count: %#v", plain)
	}
	if _, ok := plain["total_count"]; ok {
		t.Fatalf("neither meta includes total_count: %#v", plain)
	}
	if _, ok := plain["next_cursor"]; ok {
		t.Fatalf("neither meta includes next_cursor: %#v", plain)
	}
}

func TestDualCountMetaBranches(t *testing.T) {
	for _, key := range []string{"total", "total_count", "totalCount", "TotalCount", "totalResults", "Total"} {
		body := fmt.Sprintf("{\"count\":20,%q:57,\"data\":[{\"id\":\"w0\"}]}", key)
		meta := dualCountMetaFrom(body)
		if !dualCountIs(meta["count"], 20) || !dualCountIs(meta["total_count"], 57) {
			t.Fatalf("%s meta = %#v", key, meta)
		}
	}
	for _, wrap := range []string{"meta", "pagination", "paging", "metadata"} {
		body := fmt.Sprintf("{\"count\":20,%q:{\"total\":57},\"data\":[{\"id\":\"w0\"}]}", wrap)
		meta := dualCountMetaFrom(body)
		if !dualCountIs(meta["count"], 20) || !dualCountIs(meta["total_count"], 57) {
			t.Fatalf("%s meta = %#v", wrap, meta)
		}
	}

	equal := dualCountMetaFrom("{\"count\":20,\"totalCount\":20,\"data\":[{\"id\":\"w0\"}]}")
	if !dualCountIs(equal["count"], 20) || !dualCountIs(equal["total_count"], 20) {
		t.Fatalf("equal meta = %#v", equal)
	}
	zeroCount := dualCountMetaFrom("{\"count\":0,\"totalCount\":57,\"data\":[]}")
	if !dualCountIs(zeroCount["count"], 0) || !dualCountIs(zeroCount["total_count"], 57) {
		t.Fatalf("zero count meta = %#v", zeroCount)
	}
	zeroTotal := dualCountMetaFrom("{\"count\":20,\"totalCount\":0,\"data\":[{\"id\":\"w0\"}]}")
	if !dualCountIs(zeroTotal["count"], 20) {
		t.Fatalf("zero total meta = %#v", zeroTotal)
	}
	if _, ok := zeroTotal["total_count"]; ok {
		t.Fatalf("zero total meta includes total_count: %#v", zeroTotal)
	}
	badCount := dualCountMetaFrom("{\"count\":\"page\",\"totalCount\":57,\"data\":[{\"id\":\"w0\"}]}")
	if !dualCountIs(badCount["count"], 57) {
		t.Fatalf("bad count meta = %#v", badCount)
	}
	if _, ok := badCount["total_count"]; ok {
		t.Fatalf("bad count meta includes total_count: %#v", badCount)
	}
	negative := dualCountMetaFrom("{\"count\":-1,\"totalCount\":57,\"data\":[{\"id\":\"w0\"}]}")
	if !dualCountIs(negative["count"], 57) {
		t.Fatalf("negative count meta = %#v", negative)
	}
	if _, ok := negative["total_count"]; ok {
		t.Fatalf("negative count meta includes total_count: %#v", negative)
	}
	onlyCount := dualCountMetaFrom("{\"count\":20,\"data\":[{\"id\":\"w0\"}]}")
	if !dualCountIs(onlyCount["count"], 20) {
		t.Fatalf("only count meta = %#v", onlyCount)
	}
	if _, ok := onlyCount["total_count"]; ok {
		t.Fatalf("only count meta includes total_count: %#v", onlyCount)
	}
	onlyTotal := dualCountMetaFrom("{\"totalCount\":57,\"data\":[{\"id\":\"w0\"}]}")
	if !dualCountIs(onlyTotal["count"], 57) {
		t.Fatalf("only total meta = %#v", onlyTotal)
	}
	if _, ok := onlyTotal["total_count"]; ok {
		t.Fatalf("only total meta includes total_count: %#v", onlyTotal)
	}
	arrayMeta := dualCountMetaFrom("[{\"id\":\"w0\"}]")
	if _, ok := arrayMeta["count"]; ok {
		t.Fatalf("array meta includes count: %#v", arrayMeta)
	}
	if _, ok := arrayMeta["total_count"]; ok {
		t.Fatalf("array meta includes total_count: %#v", arrayMeta)
	}

	ctx := listPageContext(context.Background(), "--offset")
	rememberListPage(ctx, json.RawMessage("not-json"), "", "", "offset", "offset", "limit", map[string]string{"limit": "20"}, "/widgets")
	slot, ok := listPageSlotFrom(ctx)
	if !ok || slot.Set {
		t.Fatalf("invalid json slot set=%v ok=%v", slot != nil && slot.Set, ok)
	}
	meta := map[string]any{"source": "live"}
	applyListPageMetaMap(ctx, meta)
	if _, exists := meta["count"]; exists {
		t.Fatalf("invalid json meta = %#v", meta)
	}
	if _, exists := meta["total_count"]; exists {
		t.Fatalf("invalid json meta = %#v", meta)
	}
	attachSeparateCollectionTotal(nil, json.RawMessage("{\"count\":20,\"totalCount\":57}"))
}

func TestDualCountPageWalkUsesSeparateTotal(t *testing.T) {
	both := dualCountObject(t, "{\"count\":20,\"totalCount\":57,\"results\":[{\"id\":\"w0\"}]}")
	if n, ok := walkCollectionSize(both); !ok || n != 57 {
		t.Fatalf("walk size = %d ok %v", n, ok)
	}
	if !pageWalkBlocked(both, 20) || pageWalkBlocked(both, 57) {
		t.Fatal("both page-size count hid the total")
	}
	pageSized := dualCountObject(t, "{\"count\":5,\"totalCount\":1,\"results\":[{\"id\":\"w0\"}]}")
	if pageWalkBlocked(pageSized, 1) {
		t.Fatal("page size was compared instead of the smaller total")
	}
	if n, ok := walkCollectionSize(pageSized); !ok || n != 1 {
		t.Fatalf("smaller total size = %d ok %v", n, ok)
	}
	countOnly := dualCountObject(t, "{\"count\":5,\"results\":[{\"id\":\"w0\"}]}")
	if n, ok := walkCollectionSize(countOnly); !ok || n != 5 || !pageWalkBlocked(countOnly, 1) || pageWalkBlocked(countOnly, 5) {
		t.Fatalf("count-only size = %d ok %v", n, ok)
	}
	totalOnly := dualCountObject(t, "{\"totalCount\":5,\"results\":[{\"id\":\"w0\"}]}")
	if n, ok := walkCollectionSize(totalOnly); !ok || n != 5 || !pageWalkBlocked(totalOnly, 1) {
		t.Fatalf("total-only size = %d ok %v", n, ok)
	}
	zeroTotal := dualCountObject(t, "{\"count\":5,\"totalCount\":0,\"results\":[{\"id\":\"w0\"}]}")
	if n, ok := walkCollectionSize(zeroTotal); !ok || n != 5 || !pageWalkBlocked(zeroTotal, 1) || pageWalkBlocked(zeroTotal, 5) {
		t.Fatalf("zero total size = %d ok %v", n, ok)
	}
	neither := dualCountObject(t, "{\"results\":[{\"id\":\"w0\"}]}")
	if _, ok := walkCollectionSize(neither); ok || pageWalkBlocked(neither, 0) {
		t.Fatal("neither reported a collection size")
	}
	if pageWalkBlocked(nil, 1) || pageWalkBlocked(map[string]json.RawMessage{}, 1) {
		t.Fatal("empty page looked blocked")
	}
	followed := dualCountObject(t, "{\"count\":1,\"totalCount\":1,\"next\":\"https://example.test/items?page=2\",\"results\":[{\"id\":\"w0\"}]}")
	if !pageWalkBlocked(followed, 1) {
		t.Fatal("followable next was ignored")
	}
	stopped := dualCountObject(t, "{\"count\":1,\"totalCount\":5,\"next\":null,\"results\":[{\"id\":\"w0\"}]}")
	if pageWalkBlocked(stopped, 1) {
		t.Fatal("null next still looked blocked")
	}

	more := dualCountWalk(t, "{\"results\":[{\"id\":\"1\"}],\"count\":1,\"totalCount\":5}")
	if strings.Contains(more, "\"event\":\"complete\"") || !strings.Contains(more, "pagination_cursor_missing") {
		t.Fatalf("more stderr = %s", more)
	}
	reached := dualCountWalk(t, "{\"results\":[{\"id\":\"1\"}],\"count\":5,\"totalCount\":1}")
	if !strings.Contains(reached, "\"event\":\"complete\"") || strings.Contains(reached, "pagination_cursor_missing") {
		t.Fatalf("reached stderr = %s", reached)
	}
	nullNext := dualCountWalk(t, "{\"results\":[{\"id\":\"1\"}],\"count\":1,\"totalCount\":5,\"next\":null}")
	if !strings.Contains(nullNext, "\"event\":\"complete\"") || strings.Contains(nullNext, "pagination_cursor_missing") {
		t.Fatalf("null next stderr = %s", nullNext)
	}
}

func dualCountIs(v any, want int) bool {
	switch n := v.(type) {
	case int:
		return n == want
	case int64:
		return n == int64(want)
	case float64:
		return n == float64(want)
	default:
		return false
	}
}

func dualCountMetaFrom(body string) map[string]any {
	ctx := listPageContext(context.Background(), "--offset")
	rememberListPage(ctx, json.RawMessage(body), "", "", "offset", "offset", "limit", map[string]string{"limit": "20"}, "/widgets")
	meta := map[string]any{}
	applyListPageMetaMap(ctx, meta)
	return meta
}

func dualCountObject(t *testing.T, body string) map[string]json.RawMessage {
	t.Helper()
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &obj); err != nil {
		t.Fatal(err)
	}
	return obj
}

type dualCountClient struct {
	body json.RawMessage
}

func (c *dualCountClient) GetWithHeaders(context.Context, string, map[string]string, map[string]string) (json.RawMessage, error) {
	return append(json.RawMessage(nil), c.body...), nil
}

func dualCountWalk(t *testing.T, body string) string {
	t.Helper()
	return dualCountCaptureStderr(t, func() {
		_, err := paginatedGet(context.Background(), &dualCountClient{body: json.RawMessage(body)}, "/items", map[string]string{}, nil, true, "", "page", "", 0, "", "")
		if err != nil {
			t.Fatalf("paginatedGet: %v", err)
		}
	})
}

func dualCountHandler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/widgets" {
		http.NotFound(w, r)
		return
	}
	if r.URL.Query().Get("limit") != "20" {
		http.Error(w, "limit", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	sample := r.URL.Query().Get("sample")
	if sample == "" {
		sample = "both"
	}
	n := 20
	if sample == "neither" {
		n = 1
	}
	items := make([]map[string]string, n)
	for i := range items {
		items[i] = map[string]string{"id": fmt.Sprintf("w%d", i), "description": fmt.Sprintf("detail-w%d", i)}
	}
	body := map[string]any{"data": items}
	switch sample {
	case "both":
		body["count"] = 20
		body["totalCount"] = 57
	case "count":
		body["count"] = 20
	case "total":
		body["totalCount"] = 57
	case "neither":
	case "nested":
		body["count"] = 20
		body["pagination"] = map[string]any{"total": 57}
	default:
		http.Error(w, "sample", http.StatusBadRequest)
		return
	}
	_ = json.NewEncoder(w).Encode(body)
}

func runDualCount(t *testing.T, args ...string) (string, string) {
	t.Helper()
	var stdout bytes.Buffer
	var flags rootFlags
	root := newRootCmd(&flags)
	root.SetOut(&stdout)
	root.SetErr(io.Discard)
	root.SetArgs(append([]string{"--home", t.TempDir()}, args...))
	var execErr error
	stderr := dualCountCaptureStderr(t, func() {
		execErr = root.Execute()
	})
	if execErr != nil {
		t.Fatalf("%v: %v\nstderr: %s\nstdout: %s", args, execErr, stderr, stdout.String())
	}
	return stdout.String(), stderr
}

func dualCountCaptureStderr(t *testing.T, fn func()) string {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = write
	done := make(chan string, 1)
	go func() {
		buf := &bytes.Buffer{}
		_, _ = io.Copy(buf, read)
		done <- buf.String()
	}()
	fn()
	_ = write.Close()
	os.Stderr = old
	return <-done
}

func dualCountMeta(t *testing.T, stdout string) map[string]any {
	t.Helper()
	var envelope struct {
		Meta map[string]any ` + "`" + `json:"meta"` + "`" + `
	}
	if err := json.Unmarshal([]byte(stdout), &envelope); err != nil {
		t.Fatalf("unmarshal meta: %v\n%s", err, stdout)
	}
	if envelope.Meta == nil {
		t.Fatalf("missing meta: %s", stdout)
	}
	return envelope.Meta
}
`
}

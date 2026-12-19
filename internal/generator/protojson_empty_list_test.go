package generator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/mvanhorn/cli-printing-press/v4/internal/platform"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/require"
)

func TestGeneratedProtoJSONOmittedList(t *testing.T) {
	t.Parallel()

	var hits sync.Map
	var walk atomic.Int32
	var tokenPages atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		token := r.URL.Query().Get("pageToken")
		recordHit(&hits, r.URL.Path, token)
		switch r.URL.Path {
		case "/notebooks":
			_, _ = w.Write([]byte(`{}`))
		case "/token-notebooks":
			n := tokenPages.Add(1)
			if n > 5 {
				http.Error(w, `{"error":"loop"}`, http.StatusInternalServerError)
				return
			}
			fmt.Fprintf(w, `{"nextPageToken":"tok-%d"}`, n)
		case "/bad-notebooks":
			_, _ = w.Write([]byte(`{"unexpected":true}`))
		case "/object-notebooks":
			_, _ = w.Write([]byte(`{"notebooks":{"id":"n1"}}`))
		case "/scalar-notebooks":
			_, _ = w.Write([]byte(`"nope"`))
		case "/dotted-pages":
			_, _ = w.Write([]byte(`{}`))
		case "/walk-notebooks":
			n := walk.Add(1)
			switch n {
			case 1:
				_, _ = w.Write([]byte(`{"notebooks":[{"id":"n1","name":"One"}],"nextPageToken":"tok-2"}`))
			case 2:
				_, _ = w.Write([]byte(`{"nextPageToken":"tok-3"}`))
			default:
				_, _ = w.Write([]byte(`{}`))
			}
		case "/notebook/n1":
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	apiSpec := protoJSONSpec(server.URL)
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "protojson_omitted_list_test.go"), []byte(protoJSONOmittedListBehaviorTest), 0o644))
	requireGeneratedCompiles(t, outputDir)
	runGoCommand(t, outputDir, "test", "./internal/cli", "-run", "TestProtoJSON", "-count=1")

	bin := platform.ExecutablePath(filepath.Join(outputDir, naming.CLI(apiSpec.Name)))
	runGoCommand(t, outputDir, "build", "-o", bin, "./cmd/"+naming.CLI(apiSpec.Name))

	stdout, stderr, err := runProtoJSONCLI(t, bin, "--json", "notebooks")
	require.NoError(t, err, "stdout=%s stderr=%s", stdout, stderr)
	requireEmptyListOutput(t, stdout)
	require.Equal(t, []string{""}, hitTokens(&hits, "/notebooks"))

	resetHits(&hits)
	stdout, stderr, err = runProtoJSONCLI(t, bin, "--json", "token-notebooks")
	require.NoError(t, err, "stdout=%s stderr=%s", stdout, stderr)
	requireEmptyListOutput(t, stdout)
	require.NotContains(t, stderr, "truncated")
	require.Equalf(t, 1, len(hitTokens(&hits, "/token-notebooks")), "stdout=%s stderr=%s hits=%#v", stdout, stderr, hitTokens(&hits, "/token-notebooks"))

	resetHits(&hits)
	stdout, stderr, err = runProtoJSONCLI(t, bin, "--json", "token-notebooks", "--all")
	require.NoError(t, err, "stdout=%s stderr=%s", stdout, stderr)
	requireEmptyListOutput(t, stdout)
	require.Equal(t, 1, len(hitTokens(&hits, "/token-notebooks")), "token page must not paginate: %#v", hitTokens(&hits, "/token-notebooks"))

	stdout, stderr, err = runProtoJSONCLI(t, bin, "--json", "bad-notebooks")
	require.Error(t, err, "stdout=%s stderr=%s", stdout, stderr)
	require.Contains(t, stderr+"\n"+stdout, `response_path "notebooks" not found in response`)

	stdout, stderr, err = runProtoJSONCLI(t, bin, "--json", "object-notebooks")
	require.Error(t, err, "stdout=%s stderr=%s", stdout, stderr)
	require.Contains(t, stderr+"\n"+stdout, `response_path "notebooks" must resolve to an array`)

	stdout, stderr, err = runProtoJSONCLI(t, bin, "--json", "scalar-notebooks")
	require.Error(t, err, "stdout=%s stderr=%s", stdout, stderr)
	require.NotContains(t, stdout, "[]")

	stdout, stderr, err = runProtoJSONCLI(t, bin, "--json", "dotted-pages")
	require.Error(t, err, "stdout=%s stderr=%s", stdout, stderr)
	require.Contains(t, stderr+"\n"+stdout, `response_path "payload.pages" not found in response`)

	stdout, stderr, err = runProtoJSONCLI(t, bin, "--json", "notebook", "n1")
	require.NoError(t, err, "stdout=%s stderr=%s", stdout, stderr)
	requireSingleObjectPassthrough(t, stdout)

	resetHits(&hits)
	db := filepath.Join(t.TempDir(), "empty.db")
	stdout, stderr, err = runProtoJSONCLI(t, bin, "--json", "sync", "--resources", "notebooks", "--db", db, "--max-pages", "5")
	require.NoError(t, err, "stdout=%s stderr=%s", stdout, stderr)
	require.Contains(t, stderr, `"event":"sync_complete","resource":"notebooks","total":0`)
	require.NotContains(t, stderr, `"event":"sync_error"`)
	require.Equal(t, []string{""}, hitTokens(&hits, "/notebooks"))

	resetHits(&hits)
	tokenPages.Store(0)
	db = filepath.Join(t.TempDir(), "token.db")
	stdout, stderr, err = runProtoJSONCLI(t, bin, "--json", "sync", "--resources", "token_notebooks", "--db", db, "--max-pages", "5")
	require.NoError(t, err, "stdout=%s stderr=%s", stdout, stderr)
	require.Contains(t, stderr, `"event":"sync_complete","resource":"token_notebooks","total":0`)
	require.NotContains(t, stderr, `"event":"sync_error"`)
	require.Equal(t, 1, len(hitTokens(&hits, "/token-notebooks")), "sync followed an empty token page: %#v", hitTokens(&hits, "/token-notebooks"))

	db = filepath.Join(t.TempDir(), "bad.db")
	stdout, stderr, err = runProtoJSONCLI(t, bin, "--json", "sync", "--strict", "--resources", "bad_notebooks", "--db", db, "--max-pages", "1")
	require.Error(t, err, "stdout=%s stderr=%s", stdout, stderr)
	require.Contains(t, stderr, `"event":"sync_error"`)
	require.Contains(t, stderr, "missing id")

	walk.Store(0)
	resetHits(&hits)
	db = filepath.Join(t.TempDir(), "walk.db")
	stdout, stderr, err = runProtoJSONCLI(t, bin, "--json", "sync", "--resources", "walk_notebooks", "--db", db, "--max-pages", "5")
	require.NoError(t, err, "stdout=%s stderr=%s", stdout, stderr)
	require.Contains(t, stderr, `"event":"sync_complete","resource":"walk_notebooks","total":1`)
	require.Equal(t, []string{"", "tok-2"}, hitTokens(&hits, "/walk-notebooks"))
}

func protoJSONSpec(baseURL string) *spec.APISpec {
	list := func(path, responsePath, nextCursor string) spec.Endpoint {
		return spec.Endpoint{
			Method:       "GET",
			Path:         path,
			Description:  "List records",
			Response:     spec.ResponseDef{Type: "array", Item: "Item"},
			ResponsePath: responsePath,
			Pagination: &spec.Pagination{
				Type:           "page_token",
				CursorParam:    "pageToken",
				LimitParam:     "pageSize",
				NextCursorPath: nextCursor,
			},
		}
	}
	return &spec.APISpec{
		Name:    "protojsonempty",
		Version: "0.1.0",
		BaseURL: baseURL,
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/protojsonempty-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"notebooks":        {Description: "Notebooks", Endpoints: map[string]spec.Endpoint{"list": list("/notebooks", "notebooks", "nextPageToken")}},
			"token_notebooks":  {Description: "Token notebooks", Endpoints: map[string]spec.Endpoint{"list": list("/token-notebooks", "notebooks", "nextPageToken")}},
			"bad_notebooks":    {Description: "Bad notebooks", Endpoints: map[string]spec.Endpoint{"list": list("/bad-notebooks", "notebooks", "nextPageToken")}},
			"object_notebooks": {Description: "Object notebooks", Endpoints: map[string]spec.Endpoint{"list": list("/object-notebooks", "notebooks", "nextPageToken")}},
			"scalar_notebooks": {Description: "Scalar notebooks", Endpoints: map[string]spec.Endpoint{"list": list("/scalar-notebooks", "notebooks", "nextPageToken")}},
			"dotted_pages":     {Description: "Dotted pages", Endpoints: map[string]spec.Endpoint{"list": list("/dotted-pages", "payload.pages", "nextPageToken")}},
			"walk_notebooks":   {Description: "Walk notebooks", Endpoints: map[string]spec.Endpoint{"list": list("/walk-notebooks", "notebooks", "nextPageToken")}},
			"notebook": {Description: "One notebook", Endpoints: map[string]spec.Endpoint{
				"get": {
					Method:       "GET",
					Path:         "/notebook/{notebookId}",
					Description:  "Get one notebook",
					Response:     spec.ResponseDef{Type: "object", Item: "Item"},
					ResponsePath: "notebook",
				},
			}},
		},
		Types: map[string]spec.TypeDef{
			"Item": {Fields: []spec.TypeField{{Name: "id", Type: "string"}, {Name: "name", Type: "string"}}},
		},
	}
}

func recordHit(hits *sync.Map, path, token string) {
	value, _ := hits.LoadOrStore(path, &hitList{})
	list := value.(*hitList)
	list.mu.Lock()
	list.tokens = append(list.tokens, token)
	list.mu.Unlock()
}

type hitList struct {
	mu     sync.Mutex
	tokens []string
}

func hitTokens(hits *sync.Map, path string) []string {
	value, ok := hits.Load(path)
	if !ok {
		return nil
	}
	list := value.(*hitList)
	list.mu.Lock()
	defer list.mu.Unlock()
	out := make([]string, len(list.tokens))
	copy(out, list.tokens)
	return out
}

func resetHits(hits *sync.Map) {
	hits.Range(func(key, _ any) bool {
		hits.Delete(key)
		return true
	})
}

func protoJSONCLIEnv(t *testing.T) []string {
	t.Helper()
	home := t.TempDir()
	configHome := filepath.Join(home, ".config")
	dataHome := filepath.Join(home, ".local", "share")
	stateHome := filepath.Join(home, ".local", "state")
	cacheHome := filepath.Join(home, ".cache")
	for _, dir := range []string{configHome, dataHome, stateHome, cacheHome} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
	}
	prefix := naming.EnvPrefix("protojsonempty")
	return harnessFreeEnv(
		"HOME="+home,
		"USERPROFILE="+home,
		"XDG_CONFIG_HOME="+configHome,
		"XDG_DATA_HOME="+dataHome,
		"XDG_STATE_HOME="+stateHome,
		"XDG_CACHE_HOME="+cacheHome,
		prefix+"_CONFIG=",
		prefix+"_CONFIG_DIR=",
		prefix+"_DATA_DIR=",
		prefix+"_STATE_DIR=",
		prefix+"_CACHE_DIR=",
		prefix+"_HOME=",
	)
}

func runProtoJSONCLI(t *testing.T, bin string, args ...string) (string, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, append([]string{"--no-cache"}, args...)...)
	cmd.Env = protoJSONCLIEnv(t)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func requireSingleObjectPassthrough(t *testing.T, stdout string) {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &body), "stdout=%s", stdout)
	results, ok := body["results"]
	require.Truef(t, ok, "stdout=%s", stdout)
	_, isArray := results.([]any)
	require.Falsef(t, isArray, "single-object read must not become an empty list: %s", stdout)
	obj, isObj := results.(map[string]any)
	require.Truef(t, isObj, "stdout=%s", stdout)
	require.Empty(t, obj)
}

func requireEmptyListOutput(t *testing.T, stdout string) {
	t.Helper()
	var probe any
	require.NoError(t, json.Unmarshal([]byte(stdout), &probe), "stdout=%s", stdout)
	switch body := probe.(type) {
	case []any:
		require.Empty(t, body, "stdout=%s", stdout)
	case map[string]any:
		if meta, ok := body["meta"].(map[string]any); ok {
			if more, ok := meta["has_more"].(bool); ok {
				require.False(t, more, "stdout=%s", stdout)
			}
		}
		found := false
		for key, value := range body {
			if key == "meta" {
				continue
			}
			items, ok := value.([]any)
			require.Truef(t, ok, "field %s = %#v in %s", key, value, stdout)
			require.Emptyf(t, items, "field %s in %s", key, stdout)
			found = true
		}
		require.Truef(t, found, "stdout=%s", stdout)
	default:
		t.Fatalf("stdout = %s", stdout)
	}
}

const protoJSONOmittedListBehaviorTest = `package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

type protoJSONPageClient struct {
	responses []json.RawMessage
	calls     int
	params    []map[string]string
}

func (c *protoJSONPageClient) GetWithHeaders(_ context.Context, _ string, params map[string]string, _ map[string]string) (json.RawMessage, error) {
	copied := map[string]string{}
	for key, value := range params {
		copied[key] = value
	}
	c.params = append(c.params, copied)
	c.calls++
	if len(c.responses) == 0 {
		return nil, fmt.Errorf("unexpected request %d", c.calls)
	}
	response := c.responses[0]
	c.responses = c.responses[1:]
	return response, nil
}

func TestProtoJSONOmittedResponsePathList(t *testing.T) {
	tests := []struct {
		name         string
		pages        []string
		fetchAll     bool
		path         string
		cursorPath   string
		wantItems    int
		wantCalls    int
		wantErr      string
		secondCursor string
	}{
		{name: "empty object", pages: []string{"{}"}, wantCalls: 1},
		{name: "token page", pages: []string{"{\"nextPageToken\":\"tok-2\"}"}, wantCalls: 1},
		{name: "token page fetch all", pages: []string{"{\"nextPageToken\":\"tok-2\"}"}, fetchAll: true, wantCalls: 1},
		{name: "total size sibling", pages: []string{"{\"nextPageToken\":\"tok-2\",\"totalSize\":0}"}, wantCalls: 1},
		{
			name:         "items then terminal token",
			pages:        []string{"{\"notebooks\":[{\"id\":\"n1\"}],\"nextPageToken\":\"tok-2\"}", "{\"nextPageToken\":\"tok-3\"}"},
			fetchAll:     true,
			wantItems:    1,
			wantCalls:    2,
			secondCursor: "tok-2",
		},
		{
			name:         "explicit empty array still advances",
			pages:        []string{"{\"notebooks\":[],\"nextPageToken\":\"tok-2\"}", "{\"notebooks\":[{\"id\":\"n2\"}]}"},
			fetchAll:     true,
			wantItems:    1,
			wantCalls:    2,
			secondCursor: "tok-2",
		},
		{name: "unexpected sibling", pages: []string{"{\"unexpected\":true}"}, wantErr: "response_path \"notebooks\" not found in response"},
		{name: "token plus unexpected", pages: []string{"{\"nextPageToken\":\"tok-2\",\"unexpected\":true}"}, wantErr: "not found in response"},
		{name: "present non-array", pages: []string{"{\"notebooks\":{\"id\":\"n1\"}}"}, wantErr: "must resolve to an array"},
		{name: "non-object string", pages: []string{"\"nope\""}, wantErr: "not found in response"},
		{name: "non-object null", pages: []string{"null"}, wantErr: "not found in response"},
		{name: "non-object array", pages: []string{"[1]"}, wantErr: "not found in response"},
		{name: "dotted path", pages: []string{"{}"}, path: "payload.pages", wantErr: "response_path \"payload.pages\" not found in response"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pages := make([]json.RawMessage, len(test.pages))
			for i, page := range test.pages {
				pages[i] = json.RawMessage(page)
			}
			client := &protoJSONPageClient{responses: pages}
			path := test.path
			if path == "" {
				path = "notebooks"
			}
			cursorPath := test.cursorPath
			if cursorPath == "" {
				cursorPath = "nextPageToken"
			}
			data, err := paginatedGetWithResponsePath(context.Background(), client, "/notebooks", nil, nil, test.fetchAll, "pageToken", "page_token", "pageSize", 100, cursorPath, "", path)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("error = %v, want substring %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("paginatedGetWithResponsePath: %v", err)
			}
			var items []map[string]any
			if err := json.Unmarshal(data, &items); err != nil {
				t.Fatalf("decode items: %v data=%s", err, data)
			}
			if len(items) != test.wantItems {
				t.Fatalf("items = %#v, want %d", items, test.wantItems)
			}
			if client.calls != test.wantCalls {
				t.Fatalf("calls = %d, want %d; params=%#v", client.calls, test.wantCalls, client.params)
			}
			if test.secondCursor != "" {
				if len(client.params) < 2 || client.params[1]["pageToken"] != test.secondCursor {
					t.Fatalf("params = %#v, want pageToken %q on page two", client.params, test.secondCursor)
				}
			}
		})
	}
}

func TestProtoJSONOmittedSyncExtraction(t *testing.T) {
	items, cursor, more := extractPageItemsWithPagination(json.RawMessage("{\"nextPageToken\":\"tok-2\"}"), "pageToken", "nextPageToken", "notebooks")
	if len(items) != 0 || cursor != "tok-2" || more {
		t.Fatalf("token page items=%d cursor=%q more=%v", len(items), cursor, more)
	}
	items, cursor, more = extractPageItemsWithPagination(json.RawMessage("{}"), "pageToken", "nextPageToken", "notebooks")
	if len(items) != 0 || cursor != "" || more {
		t.Fatalf("empty object items=%d cursor=%q more=%v", len(items), cursor, more)
	}
	items, cursor, more = extractPageItemsWithPagination(json.RawMessage("{\"continuation\":\"abc\"}"), "pageToken", "continuation", "notebooks")
	if len(items) != 0 || cursor != "abc" || more {
		t.Fatalf("declared cursor items=%d cursor=%q more=%v", len(items), cursor, more)
	}
	if !isEmptyPageResponse(json.RawMessage("{}"), "notebooks") {
		t.Fatal("empty object with a response path should be an empty page")
	}
	if !isEmptyPageResponseForCursor(json.RawMessage("{\"nextPageToken\":\"tok-2\"}"), "nextPageToken", "notebooks") {
		t.Fatal("token page should be an empty page")
	}
	if !isEmptyPageResponseForCursor(json.RawMessage("{\"continuation\":\"abc\"}"), "continuation", "notebooks") {
		t.Fatal("declared cursor field should count as pagination metadata")
	}
	if isEmptyPageResponse(json.RawMessage("{}")) {
		t.Fatal("empty object without a response path must not be an empty page")
	}
	if isEmptyPageResponse(json.RawMessage("{\"unexpected\":true}"), "notebooks") {
		t.Fatal("unexpected sibling must not be an empty page")
	}
	if isEmptyPageResponse(json.RawMessage("{\"notebooks\":{\"id\":\"n1\"}}"), "notebooks") {
		t.Fatal("present non-array must not be an empty page")
	}
	if isEmptyPageResponse(json.RawMessage("null"), "notebooks") {
		t.Fatal("null must not be an empty page")
	}
	if isEmptyPageResponse(json.RawMessage("{}"), "payload.pages") {
		t.Fatal("dotted response path must not be an empty page")
	}
	if isEmptyPageResponseForCursor(json.RawMessage("{\"continuation\":\"abc\"}"), "", "notebooks") {
		t.Fatal("undeclared cursor field must not be pagination metadata")
	}
	if got := string(bytesTrim(applyResponsePath(json.RawMessage("{}"), "notebook"))); got != "{}" {
		t.Fatalf("single-object applyResponsePath = %s, want {}", got)
	}
}

func TestProtoJSONWrapperPreservesPageToken(t *testing.T) {
	client := &protoJSONPageClient{responses: []json.RawMessage{json.RawMessage("{\"nextPageToken\":\"tok-2\"}")}}
	wrapped := responsePathPaginatedClient{client: client, responsePath: "notebooks", nextCursorPath: "nextPageToken"}
	data, err := wrapped.GetWithHeaders(context.Background(), "/notebooks", nil, nil)
	if err != nil {
		t.Fatalf("GetWithHeaders: %v", err)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		t.Fatalf("decode envelope: %v data=%s", err, data)
	}
	var token string
	if err := json.Unmarshal(obj["nextPageToken"], &token); err != nil || token != "tok-2" {
		t.Fatalf("nextPageToken = %s, want tok-2", obj["nextPageToken"])
	}
	var items []json.RawMessage
	if err := json.Unmarshal(obj["notebooks"], &items); err != nil || len(items) != 0 {
		t.Fatalf("notebooks = %s, want []", obj["notebooks"])
	}
	fields, _, ok := pageFieldsFrom(data, "nextPageToken", "", "page_token", "pageToken", "pageSize", nil, "/notebooks")
	if !ok || fields.HasMore || fields.NextCursor != "" {
		t.Fatalf("omitted page fields = %+v ok=%v, want a terminal page", fields, ok)
	}
	rawFields, _, rawOK := pageFieldsFrom(json.RawMessage("{\"nextPageToken\":\"tok-2\"}"), "nextPageToken", "", "page_token", "pageToken", "pageSize", nil, "/notebooks")
	if !rawOK || !rawFields.HasMore || rawFields.NextCursor != "tok-2" {
		t.Fatalf("raw token page fields = %+v ok=%v, want the sibling token", rawFields, rawOK)
	}
}

func bytesTrim(raw json.RawMessage) json.RawMessage {
	return json.RawMessage(strings.TrimSpace(string(raw)))
}
`

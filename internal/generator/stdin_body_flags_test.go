package generator

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/require"
)

func TestGeneratedStdinBodyFlagsMergeAndRefuse(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("stdinmerge")
	apiSpec.Auth = spec.AuthConfig{Type: "none"}
	apiSpec.Resources = map[string]spec.Resource{
		"records": {
			Description: "Records",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:      "GET",
					Path:        "/records",
					Description: "List records",
				},
				"create": {
					Method:      "POST",
					Path:        "/records",
					Description: "Create a record",
					Body:        recordBodyFields(),
				},
				"update": {
					Method:      "PATCH",
					Path:        "/records/{id}",
					Description: "Update a record",
					Params: []spec.Param{{
						Name:        "id",
						Type:        "string",
						Required:    true,
						Positional:  true,
						Description: "Record id",
					}, {
						Name:        "trace",
						Type:        "string",
						Description: "Trace token",
					}},
					Body: recordBodyFields(),
				},
				"delete": {
					Method:      "DELETE",
					Path:        "/records/{id}",
					Description: "Delete a record",
					Params: []spec.Param{{
						Name:        "id",
						Type:        "string",
						Required:    true,
						Positional:  true,
						Description: "Record id",
					}},
					Body: []spec.Param{{
						Name:        "comment",
						Type:        "string",
						Description: "Audit comment",
					}},
				},
			},
		},
		"issues": {
			Description: "Issues",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:      "GET",
					Path:        "/issues",
					Description: "List issues",
				},
				"update": {
					Method:      "PUT",
					Path:        "/issues/{id}",
					Description: "Update an issue",
					Params: []spec.Param{{
						Name:        "id",
						Type:        "string",
						Required:    true,
						Positional:  true,
						Description: "Issue id",
					}},
					Body: []spec.Param{{
						Name: "issue",
						Type: "object",
						Fields: []spec.Param{{
							Name:        "notes",
							Type:        "string",
							Description: "Issue notes",
						}, {
							Name:        "title",
							Type:        "string",
							Description: "Issue title",
							Default:     "untitled",
						}},
					}},
				},
			},
		},
		"batches": {
			Description: "Batches",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:      "GET",
					Path:        "/batches",
					Description: "List batches",
				},
				"create": {
					Method:             "POST",
					Path:               "/batches",
					Description:        "Create a batch",
					RequestContentType: "application/json",
					BodyJSONFallback:   true,
					BodyIsArray:        true,
				},
			},
		},
		"shapes": {
			Description: "Shapes",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:      "GET",
					Path:        "/shapes",
					Description: "List shapes",
				},
				"create": {
					Method:             "POST",
					Path:               "/shapes",
					Description:        "Create a shape",
					RequestContentType: "application/json",
					BodyJSONFallback:   true,
				},
			},
		},
		"events": {
			Description: "Events",
			Endpoints: map[string]spec.Endpoint{
				"create": {
					Method:             "POST",
					Path:               "/events",
					Description:        "Create an event",
					RequestContentType: "application/json",
					BodyJSONFallback:   true,
				},
			},
		},
		"blobs": {
			Description: "Blobs",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:      "GET",
					Path:        "/blobs",
					Description: "List blobs",
				},
				"upload": {
					Method:             "POST",
					Path:               "/blobs",
					Description:        "Upload a blob",
					RequestContentType: "application/octet-stream",
					Body: []spec.Param{{
						Name:        "note",
						Type:        "string",
						Description: "Upload note",
					}},
				},
			},
		},
		"files": {
			Description: "Files",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:      "GET",
					Path:        "/files",
					Description: "List files",
				},
				"upload": {
					Method:             "POST",
					Path:               "/files",
					Description:        "Upload a file",
					RequestContentType: "application/octet-stream",
				},
			},
		},
		"manifests": {
			Description: "Manifests",
			Endpoints: map[string]spec.Endpoint{
				"upload": {
					Method:             "POST",
					Path:               "/manifests",
					Description:        "Upload a manifest",
					RequestContentType: "application/octet-stream",
					Body: []spec.Param{{
						Name:        "note",
						Type:        "string",
						Description: "Manifest note",
					}},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	behaviorTest := `package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func stdinHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("PRINTING_PRESS_VERIFY", "")
	t.Setenv("PRINTING_PRESS_VERIFY_LIVE_HTTP", "")
	t.Setenv("PRINTING_PRESS_DOGFOOD", "")
}

func stdinReplace(t *testing.T, data string) func() {
	t.Helper()
	old := os.Stdin
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe stdin: %v", err)
	}
	if _, err := w.WriteString(data); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close stdin: %v", err)
	}
	os.Stdin = r
	return func() {
		os.Stdin = old
		_ = r.Close()
	}
}

type stdinCall struct {
	body   []byte
	path   string
	rawQuery string
	calls  int
	stderr string
	err    error
}

func runStdin(t *testing.T, stdin string, args ...string) stdinCall {
	t.Helper()
	stdinHome(t)
	var got stdinCall
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.calls++
		got.path = r.URL.Path
		got.rawQuery = r.URL.RawQuery
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		got.body = body
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(` + "`" + `{"ok":true}` + "`" + `))
	}))
	defer server.Close()
	t.Setenv("STDINMERGE_BASE_URL", server.URL)

	restore := stdinReplace(t, stdin)
	defer restore()

	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe stderr: %v", err)
	}
	oldStderr := os.Stderr
	os.Stderr = stderrW
	stderrBuf := &bytes.Buffer{}
	copied := make(chan struct{})
	go func() {
		_, _ = io.Copy(stderrBuf, stderrR)
		close(copied)
	}()

	cmd := newRootCmd(&rootFlags{asJSON: true})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs(args)
	got.err = cmd.Execute()

	_ = stderrW.Close()
	os.Stderr = oldStderr
	<-copied
	_ = stderrR.Close()
	got.stderr = stderrBuf.String()
	return got
}

func decodeObject(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode object body %q: %v", raw, err)
	}
	return got
}

func requireUsage(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected a usage error")
	}
	if code := ExitCode(err); code != 2 {
		t.Fatalf("ExitCode = %d, want 2; err = %v", code, err)
	}
}

func TestStdinMergePatchIncludesSetFlags(t *testing.T) {
	got := runStdin(t, ` + "`" + `{"properties":{"keep":true},"label":"custom"}` + "`" + `,
		"records", "update", "rec-1", "--stdin", "--comment", "why", "--trace", "abc", "--active=false", "--count", "0", "--properties-slot", "x")
	if got.err != nil {
		t.Fatalf("execute: %v", got.err)
	}
	if got.calls != 1 {
		t.Fatalf("calls = %d, want 1", got.calls)
	}
	if got.path != "/records/rec-1" {
		t.Fatalf("path = %q", got.path)
	}
	if got.rawQuery != "trace=abc" {
		t.Fatalf("query = %q", got.rawQuery)
	}
	body := decodeObject(t, got.body)
	if body["comment"] != "why" || body["active"] != false || body["count"] != float64(0) {
		t.Fatalf("merged body = %#v", body)
	}
	if body["label"] != "custom" {
		t.Fatalf("stdin label = %#v, want custom", body["label"])
	}
	props, _ := body["properties"].(map[string]any)
	if props["slot"] != "x" || props["keep"] != true {
		t.Fatalf("properties = %#v", props)
	}
	if _, ok := props["hint"]; ok {
		t.Fatalf("unset nested default leaked: %#v", props)
	}
}

func TestStdinDryRunShowsMergedBodyWithoutSending(t *testing.T) {
	got := runStdin(t, ` + "`" + `{"properties":{"a":"b"}}` + "`" + `,
		"records", "update", "rec-1", "--stdin", "--comment", "why", "--dry-run")
	if got.err != nil {
		t.Fatalf("execute: %v", got.err)
	}
	if got.calls != 0 {
		t.Fatalf("dry-run calls = %d, want 0", got.calls)
	}
	if !strings.Contains(got.stderr, ` + "`" + `"comment": "why"` + "`" + `) || !strings.Contains(got.stderr, ` + "`" + `"a": "b"` + "`" + `) {
		t.Fatalf("dry-run stderr = %s", got.stderr)
	}
}

func TestStdinPostMergeAndDeleteMerge(t *testing.T) {
	created := runStdin(t, ` + "`" + `{"label":"stay"}` + "`" + `, "records", "create", "--stdin", "--comment", "made")
	if created.err != nil {
		t.Fatalf("create: %v", created.err)
	}
	body := decodeObject(t, created.body)
	if body["comment"] != "made" || body["label"] != "stay" {
		t.Fatalf("create body = %#v", body)
	}
	if _, ok := body["count"]; ok {
		t.Fatalf("unset count default leaked: %#v", body)
	}

	deleted := runStdin(t, ` + "`" + `{"extra":true}` + "`" + `, "records", "delete", "rec-9", "--stdin", "--comment", "gone")
	if deleted.err != nil {
		t.Fatalf("delete: %v", deleted.err)
	}
	if deleted.path != "/records/rec-9" {
		t.Fatalf("delete path = %q", deleted.path)
	}
	body = decodeObject(t, deleted.body)
	if body["comment"] != "gone" || body["extra"] != true {
		t.Fatalf("delete body = %#v", body)
	}
}

func TestStdinNoFlagsLeavesBodyUnchanged(t *testing.T) {
	raw := ` + "`" + `{"properties":{"a":"b"},"count":3,"label":"custom"}` + "`" + `
	got := runStdin(t, raw, "records", "update", "rec-1", "--stdin", "--trace", "abc")
	if got.err != nil {
		t.Fatalf("execute: %v", got.err)
	}
	if got.calls != 1 || got.rawQuery != "trace=abc" {
		t.Fatalf("calls=%d query=%q", got.calls, got.rawQuery)
	}
	body := decodeObject(t, got.body)
	if body["label"] != "custom" || body["count"] != float64(3) {
		t.Fatalf("body = %#v", body)
	}
	if _, ok := body["comment"]; ok {
		t.Fatalf("unset comment added: %#v", body)
	}
	if _, ok := body["active"]; ok {
		t.Fatalf("unset active default added: %#v", body)
	}
	props, _ := body["properties"].(map[string]any)
	if props["a"] != "b" {
		t.Fatalf("properties = %#v", props)
	}
	if _, ok := props["hint"]; ok {
		t.Fatalf("unset nested default added: %#v", props)
	}
}

func TestStdinSameValueIsNotAConflict(t *testing.T) {
	got := runStdin(t, ` + "`" + `{"comment":"why","count":0,"active":false}` + "`" + `,
		"records", "update", "rec-1", "--stdin", "--comment", "why", "--count", "0", "--active=false")
	if got.err != nil {
		t.Fatalf("execute: %v", got.err)
	}
	body := decodeObject(t, got.body)
	if body["comment"] != "why" || body["count"] != float64(0) || body["active"] != false {
		t.Fatalf("body = %#v", body)
	}
}

func TestStdinConflictIsUsageErrorBeforeRequest(t *testing.T) {
	got := runStdin(t, ` + "`" + `{"comment":"other","properties":{"slot":"old"}}` + "`" + `,
		"records", "update", "rec-1", "--stdin", "--comment", "why")
	requireUsage(t, got.err)
	if got.calls != 0 {
		t.Fatalf("calls = %d, want 0", got.calls)
	}
	if !strings.Contains(got.err.Error(), "--comment") || !strings.Contains(got.err.Error(), "comment") {
		t.Fatalf("error = %v", got.err)
	}

	nested := runStdin(t, ` + "`" + `{"properties":{"slot":"old"}}` + "`" + `,
		"records", "update", "rec-1", "--stdin", "--properties-slot", "new")
	requireUsage(t, nested.err)
	if nested.calls != 0 {
		t.Fatalf("nested calls = %d, want 0", nested.calls)
	}
	if !strings.Contains(nested.err.Error(), "--properties-slot") || !strings.Contains(nested.err.Error(), "properties.slot") {
		t.Fatalf("nested error = %v", nested.err)
	}
}

func TestStdinNullAndNonObjectRejectFlagMerge(t *testing.T) {
	nullBody := runStdin(t, "null", "records", "update", "rec-1", "--stdin", "--comment", "why")
	requireUsage(t, nullBody.err)
	if nullBody.calls != 0 || !strings.Contains(nullBody.err.Error(), "null") {
		t.Fatalf("null err=%v calls=%d", nullBody.err, nullBody.calls)
	}

	bare := runStdin(t, "null", "records", "update", "rec-1", "--stdin")
	if bare.err != nil || bare.calls != 1 {
		t.Fatalf("null without flags err=%v calls=%d body=%q", bare.err, bare.calls, bare.body)
	}

	scalar := runStdin(t, ` + "`" + `{"properties":"nope"}` + "`" + `,
		"records", "update", "rec-1", "--stdin", "--properties-slot", "x")
	requireUsage(t, scalar.err)
	if scalar.calls != 0 || !strings.Contains(scalar.err.Error(), "properties") {
		t.Fatalf("scalar err=%v calls=%d", scalar.err, scalar.calls)
	}
}

func TestStdinWrappedPutMergesInnerFlags(t *testing.T) {
	got := runStdin(t, ` + "`" + `{"issue":{"subject":"s"},"extra":1}` + "`" + `,
		"issues", "update", "42", "--stdin", "--issue-notes", "hello")
	if got.err != nil {
		t.Fatalf("execute: %v", got.err)
	}
	body := decodeObject(t, got.body)
	issue, _ := body["issue"].(map[string]any)
	if issue["notes"] != "hello" || issue["subject"] != "s" {
		t.Fatalf("issue = %#v", issue)
	}
	if _, ok := issue["title"]; ok {
		t.Fatalf("unset title default leaked: %#v", issue)
	}
	if body["extra"] != float64(1) {
		t.Fatalf("body = %#v", body)
	}

	conflict := runStdin(t, ` + "`" + `{"issue":{"notes":"old"}}` + "`" + `,
		"issues", "update", "42", "--stdin", "--issue-notes", "new")
	requireUsage(t, conflict.err)
	if conflict.calls != 0 || !strings.Contains(conflict.err.Error(), "--issue-notes") || !strings.Contains(conflict.err.Error(), "issue.notes") {
		t.Fatalf("conflict err=%v calls=%d", conflict.err, conflict.calls)
	}

	missing := runStdin(t, ` + "`" + `{"other":true}` + "`" + `,
		"issues", "update", "42", "--stdin", "--issue-notes", "hello")
	if missing.err != nil {
		t.Fatalf("missing wrapper: %v", missing.err)
	}
	body = decodeObject(t, missing.body)
	issue, _ = body["issue"].(map[string]any)
	if issue["notes"] != "hello" || body["other"] != true {
		t.Fatalf("created wrapper body = %#v", body)
	}
}

func TestBodyJSONPreservesLargeIntegers(t *testing.T) {
	for _, tc := range []struct {
		args []string
		body string
	}{
		{[]string{"batches", "create"}, "[9007199254740993]"},
		{[]string{"shapes", "create"}, "{\"id\":9007199254740993}"},
		{[]string{"events"}, "{\"id\":9007199254740993}"},
	} {
		got := runStdin(t, "", append(tc.args, "--body-json", tc.body)...)
		if got.err != nil || strings.TrimSpace(string(got.body)) != tc.body {
			t.Errorf("%v: got body %s, want %s, err = %v", tc.args, got.body, tc.body, got.err)
		}
	}
}

func TestStdinBodyJSONFlagMergesAndConflicts(t *testing.T) {
	got := runStdin(t, ` + "`" + `{"a":1}` + "`" + `, "shapes", "create", "--stdin", "--body-json", ` + "`" + `{"b":2,"a":1}` + "`" + `)
	if got.err != nil {
		t.Fatalf("execute: %v", got.err)
	}
	body := decodeObject(t, got.body)
	if body["a"] != float64(1) || body["b"] != float64(2) {
		t.Fatalf("body = %#v", body)
	}

	conflict := runStdin(t, ` + "`" + `{"a":1}` + "`" + `, "shapes", "create", "--stdin", "--body-json", ` + "`" + `{"a":2}` + "`" + `)
	requireUsage(t, conflict.err)
	if conflict.calls != 0 || !strings.Contains(conflict.err.Error(), "--body-json") {
		t.Fatalf("conflict err=%v calls=%d", conflict.err, conflict.calls)
	}

	same := runStdin(t, ` + "`" + `{"x":[1.0]}` + "`" + `, "shapes", "create", "--stdin", "--body-json", ` + "`" + `{"x":[1]}` + "`" + `)
	if same.err != nil || same.calls != 1 {
		t.Fatalf("equivalent array err=%v calls=%d", same.err, same.calls)
	}

	nested := runStdin(t, ` + "`" + `{"x":[1]}` + "`" + `, "shapes", "create", "--stdin", "--body-json", ` + "`" + `{"x":[2]}` + "`" + `)
	requireUsage(t, nested.err)
	if nested.calls != 0 {
		t.Fatalf("nested conflict calls = %d", nested.calls)
	}
}

func TestStdinRejectsTrailingJSON(t *testing.T) {
	got := runStdin(t, ` + "`" + `{"comment":"x"}}` + "`" + `, "records", "update", "rec-1", "--stdin")
	if got.err == nil || got.calls != 0 {
		t.Fatalf("trailing brace err=%v calls=%d", got.err, got.calls)
	}
	extra := runStdin(t, ` + "`" + `{"comment":"x"}{"a":1}` + "`" + `, "records", "update", "rec-1", "--stdin")
	if extra.err == nil || extra.calls != 0 {
		t.Fatalf("extra value err=%v calls=%d", extra.err, extra.calls)
	}
	bracket := runStdin(t, ` + "`" + `{"comment":"x"}]` + "`" + `, "records", "update", "rec-1", "--stdin")
	if bracket.err == nil || bracket.calls != 0 {
		t.Fatalf("trailing bracket err=%v calls=%d", bracket.err, bracket.calls)
	}
}

func TestStdinArrayRefusesBodyFlags(t *testing.T) {
	refused := runStdin(t, "[1,2]", "batches", "create", "--stdin", "--body-json", "[3]")
	requireUsage(t, refused.err)
	if refused.calls != 0 {
		t.Fatalf("calls = %d, want 0", refused.calls)
	}
	if !strings.Contains(refused.err.Error(), "--body-json") || !strings.Contains(refused.err.Error(), "JSON array") {
		t.Fatalf("error = %v", refused.err)
	}

	plain := runStdin(t, ` + "`" + `[{"n":1}]` + "`" + `, "batches", "create", "--stdin")
	if plain.err != nil {
		t.Fatalf("execute: %v", plain.err)
	}
	var arr []any
	if err := json.Unmarshal(plain.body, &arr); err != nil {
		t.Fatalf("decode array %q: %v", plain.body, err)
	}
	if len(arr) != 1 {
		t.Fatalf("array = %#v", arr)
	}
}

func TestStdinRawRefusesBodyFlags(t *testing.T) {
	refused := runStdin(t, "raw-bytes", "blobs", "upload", "--stdin", "--note", "why")
	requireUsage(t, refused.err)
	if refused.calls != 0 {
		t.Fatalf("blob calls = %d, want 0", refused.calls)
	}
	if !strings.Contains(refused.err.Error(), "--note") || !strings.Contains(refused.err.Error(), "raw request body") {
		t.Fatalf("blob error = %v", refused.err)
	}

	plain := runStdin(t, "raw-bytes", "blobs", "upload", "--stdin")
	if plain.err != nil || plain.calls != 1 || string(plain.body) != "raw-bytes" {
		t.Fatalf("plain err=%v calls=%d body=%q", plain.err, plain.calls, plain.body)
	}

	promoted := runStdin(t, "manifest", "manifests", "--stdin", "--note", "why")
	requireUsage(t, promoted.err)
	if promoted.calls != 0 || !strings.Contains(promoted.err.Error(), "--note") {
		t.Fatalf("promoted err=%v calls=%d", promoted.err, promoted.calls)
	}

	fileDash := runStdin(t, "raw-bytes", "blobs", "upload", "--file", "-", "--note", "why")
	requireUsage(t, fileDash.err)
	if fileDash.calls != 0 || !strings.Contains(fileDash.err.Error(), "--note") || !strings.Contains(fileDash.err.Error(), "raw request body") {
		t.Fatalf("file dash err=%v calls=%d", fileDash.err, fileDash.calls)
	}

	promotedFile := runStdin(t, "manifest", "manifests", "--file", "-", "--note", "why")
	requireUsage(t, promotedFile.err)
	if promotedFile.calls != 0 || !strings.Contains(promotedFile.err.Error(), "--note") {
		t.Fatalf("promoted file dash err=%v calls=%d", promotedFile.err, promotedFile.calls)
	}
}

func TestStdinLargeIntegerMatchesFlag(t *testing.T) {
	const digits = "9007199254740993"
	got := runStdin(t, ` + "`" + `{"count":9007199254740993}` + "`" + `,
		"records", "update", "rec-1", "--stdin", "--count", digits)
	if got.err != nil {
		t.Fatalf("execute: %v", got.err)
	}
	if !strings.Contains(string(got.body), digits) {
		t.Fatalf("body = %s", got.body)
	}

	one := runStdin(t, ` + "`" + `{"count":1.0}` + "`" + `, "records", "update", "rec-1", "--stdin", "--count", "1")
	if one.err != nil {
		t.Fatalf("1.0: %v", one.err)
	}

	conflict := runStdin(t, ` + "`" + `{"count":9007199254740993}` + "`" + `,
		"records", "update", "rec-1", "--stdin", "--count", "1")
	requireUsage(t, conflict.err)
	if conflict.calls != 0 {
		t.Fatalf("conflict calls = %d", conflict.calls)
	}
}

func TestStdinHelpDescribesMergeAndRefusal(t *testing.T) {
	stdinHome(t)
	help := func(args ...string) string {
		t.Helper()
		buf := &bytes.Buffer{}
		cmd := newRootCmd(&rootFlags{})
		cmd.SetOut(buf)
		cmd.SetErr(buf)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return buf.String()
	}
	if text := help("records", "update", "--help"); !strings.Contains(text, "Explicitly set body flags are merged into that JSON") {
		t.Fatalf("update help = %s", text)
	}
	if text := help("batches", "create", "--help"); !strings.Contains(text, "Body flags cannot be combined with --stdin") {
		t.Fatalf("array help = %s", text)
	}
	if text := help("blobs", "upload", "--help"); !strings.Contains(text, "Body flags cannot be combined with --stdin") {
		t.Fatalf("raw help = %s", text)
	}
	if text := help("files", "upload", "--help"); strings.Contains(text, "cannot be combined") || !strings.Contains(text, "Read the raw request body from stdin") {
		t.Fatalf("flagless raw help = %s", text)
	}
	if text := help("manifests", "--help"); !strings.Contains(text, "Body flags cannot be combined with --stdin") {
		t.Fatalf("promoted raw help = %s", text)
	}
}

func TestStdinBodyHelpers(t *testing.T) {
	if !stdinBodyValuesEqual(3, float64(3)) || stdinBodyValuesEqual("3", float64(3)) {
		t.Fatal("numeric equality")
	}
	large := int64(9007199254740993)
	if !stdinBodyValuesEqual(json.Number("9007199254740993"), large) || !stdinBodyValuesEqual(json.Number("1.0"), 1) || !stdinBodyValuesEqual(json.Number("1e2"), 100) || !stdinBodyValuesEqual(json.Number("0.1"), 0.1) {
		t.Fatal("exact JSON numbers")
	}
	if stdinBodyValuesEqual(json.Number("9007199254740993"), 1) {
		t.Fatal("different integers compared equal")
	}
	if !stdinBodyValuesEqual([]any{json.Number("1.0")}, []any{json.Number("1")}) || !stdinBodyValuesEqual(map[string]any{"x": []any{json.Number("1.0")}}, map[string]any{"x": []any{float64(1)}}) {
		t.Fatal("nested number text")
	}
	if stdinBodyValuesEqual([]any{json.Number("1")}, []any{json.Number("2")}) || stdinBodyValuesEqual(map[string]any(nil), map[string]any{}) {
		t.Fatal("different structures compared equal")
	}
	var decoded any
	if err := decodeStdinJSON([]byte("{\"name\":\"x\"}}"), &decoded); err == nil {
		t.Fatal("trailing brace accepted")
	}
	if err := decodeStdinJSON([]byte("{\"name\":\"x\"}]"), &decoded); err == nil {
		t.Fatal("trailing bracket accepted")
	}
	if err := decodeStdinJSON([]byte("{\"name\":\"x\"}"), &decoded); err != nil {
		t.Fatal(err)
	}
	parent := map[string]any{"comment": "why"}
	if err := stdinBodySet(parent, "comment", "comment", "comment", "why"); err != nil {
		t.Fatal(err)
	}
	if err := stdinBodySet(parent, "extra", "extra", "extra", true); err != nil {
		t.Fatal(err)
	}
	if parent["extra"] != true {
		t.Fatalf("parent = %#v", parent)
	}
	err := stdinBodySet(parent, "comment", "comment", "comment", "other")
	requireUsage(t, err)

	child, err := stdinBodyChild(parent, "properties", "properties")
	if err != nil || child == nil {
		t.Fatalf("child err=%v %#v", err, child)
	}
	parent["properties"] = "nope"
	if _, err := stdinBodyChild(parent, "properties", "properties"); err == nil || ExitCode(err) != 2 {
		t.Fatalf("non-object child err=%v", err)
	}
	parent["box"] = nil
	if _, err := stdinBodyChild(parent, "box", "box"); err == nil {
		t.Fatal("null child was accepted")
	}

	if err := refuseChangedStdinBodyFlags("JSON array", nil); err != nil {
		t.Fatal(err)
	}
	err = refuseChangedStdinBodyFlags("JSON array", []string{"--body-json", "--comment"})
	requireUsage(t, err)
	if !strings.Contains(err.Error(), "--body-json") || !strings.Contains(err.Error(), "--comment") {
		t.Fatalf("refusal = %v", err)
	}

	dst := map[string]any{"a": float64(1)}
	if err := mergeStdinJSONObjectFlag(dst, map[string]any{"a": float64(1), "b": float64(2)}, "body-json"); err != nil {
		t.Fatal(err)
	}
	if dst["b"] != float64(2) {
		t.Fatalf("dst = %#v", dst)
	}
	if err := mergeStdinJSONObjectFlag(nil, map[string]any{"a": 1}, "body-json"); err == nil || ExitCode(err) != 2 {
		t.Fatalf("nil merge err=%v", err)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "stdin_body_flags_test.go"), []byte(behaviorTest), 0o644))
	runGoCommandWithEnv(t, outputDir, clearedHarnessEnv(), "test", "./internal/cli", "-run", "TestStdin|TestBodyJSONPreservesLargeIntegers", "-count=1")
	requireGeneratedCompiles(t, outputDir)
}

func recordBodyFields() []spec.Param {
	return []spec.Param{
		{Name: "comment", Type: "string", Description: "Audit comment"},
		{Name: "label", Type: "string", Description: "Record label", Default: "from-default"},
		{Name: "active", Type: "bool", Description: "Active flag", Default: true},
		{Name: "count", Type: "int", Description: "Item count", Default: 7},
		{
			Name:        "properties",
			Type:        "object",
			Description: "Properties",
			Fields: []spec.Param{
				{Name: "slot", Type: "string", Description: "Slot"},
				{Name: "hint", Type: "string", Description: "Hint", Required: true, Default: "nope"},
			},
		},
	}
}

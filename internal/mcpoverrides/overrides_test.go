package mcpoverrides

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
)

func TestLoad_FileAbsentReturnsEmpty(t *testing.T) {
	dir := t.TempDir()
	o, err := Load(dir)
	if err != nil {
		t.Fatalf("expected nil error when file absent, got %v", err)
	}
	if len(o.Descriptions) != 0 {
		t.Fatalf("expected empty Descriptions, got %v", o.Descriptions)
	}
}

func TestLoad_MalformedJSONReturnsError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, Filename), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		t.Fatal("expected error for malformed JSON")
	}
}

func TestLoad_RoundtripsDescriptions(t *testing.T) {
	dir := t.TempDir()
	want := `{"descriptions":{"tags_create":"Create a new tag","tags_update":"Update existing tag"}}`
	if err := os.WriteFile(filepath.Join(dir, Filename), []byte(want), 0o644); err != nil {
		t.Fatal(err)
	}
	o, err := Load(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := o.Descriptions["tags_create"]; got != "Create a new tag" {
		t.Errorf("tags_create = %q, want %q", got, "Create a new tag")
	}
	if got := o.Descriptions["tags_update"]; got != "Update existing tag" {
		t.Errorf("tags_update = %q, want %q", got, "Update existing tag")
	}
}

func TestApply_TopLevelEndpoint(t *testing.T) {
	parsed := &spec.APISpec{
		Resources: map[string]spec.Resource{
			"tags": {
				Endpoints: map[string]spec.Endpoint{
					"create": {Description: "Create a tag"},
				},
			},
		},
	}
	o := Overrides{Descriptions: map[string]string{
		"tags_create": "Create a new tag with required name and optional color.",
	}}
	unmatched := o.Apply(parsed)
	if len(unmatched) != 0 {
		t.Errorf("expected zero unmatched, got %v", unmatched)
	}
	got := parsed.Resources["tags"].Endpoints["create"].Description
	want := "Create a new tag with required name and optional color."
	if got != want {
		t.Errorf("description = %q, want %q", got, want)
	}
}

func TestApply_SubResourceEndpoint(t *testing.T) {
	parsed := &spec.APISpec{
		Resources: map[string]spec.Resource{
			"bookings": {
				SubResources: map[string]spec.Resource{
					"attendees": {
						Endpoints: map[string]spec.Endpoint{
							"add": {Description: "Add an attendee"},
						},
					},
				},
			},
		},
	}
	o := Overrides{Descriptions: map[string]string{
		"bookings_attendees_add": "Add an attendee to a booking by email or userId.",
	}}
	unmatched := o.Apply(parsed)
	if len(unmatched) != 0 {
		t.Errorf("expected zero unmatched, got %v", unmatched)
	}
	got := parsed.Resources["bookings"].SubResources["attendees"].Endpoints["add"].Description
	want := "Add an attendee to a booking by email or userId."
	if got != want {
		t.Errorf("description = %q, want %q", got, want)
	}
}

func TestApply_UnmatchedKeysReturned(t *testing.T) {
	parsed := &spec.APISpec{
		Resources: map[string]spec.Resource{
			"tags": {
				Endpoints: map[string]spec.Endpoint{
					"create": {Description: "Create a tag"},
				},
			},
		},
	}
	o := Overrides{Descriptions: map[string]string{
		"tags_create":  "OK",
		"tags_destroy": "TYPO — does not exist",
		"links_lint":   "STALE — endpoint removed",
	}}
	unmatched := o.Apply(parsed)
	sort.Strings(unmatched)
	want := []string{"links_lint", "tags_destroy"}
	if len(unmatched) != len(want) {
		t.Fatalf("unmatched len = %d (%v), want %v", len(unmatched), unmatched, want)
	}
	for i := range want {
		if unmatched[i] != want[i] {
			t.Errorf("unmatched[%d] = %q, want %q", i, unmatched[i], want[i])
		}
	}
}

func TestApply_EmptyOverridesIsNoOp(t *testing.T) {
	parsed := &spec.APISpec{
		Resources: map[string]spec.Resource{
			"tags": {
				Endpoints: map[string]spec.Endpoint{
					"create": {Description: "Create a tag"},
				},
			},
		},
	}
	o := Overrides{}
	unmatched := o.Apply(parsed)
	if unmatched != nil {
		t.Errorf("expected nil unmatched for empty overrides, got %v", unmatched)
	}
	if got := parsed.Resources["tags"].Endpoints["create"].Description; got != "Create a tag" {
		t.Errorf("description mutated unexpectedly to %q", got)
	}
}

func TestApply_NilParsedIsNoOp(t *testing.T) {
	o := Overrides{Descriptions: map[string]string{"x": "y"}}
	if got := o.Apply(nil); got != nil {
		t.Errorf("expected nil unmatched for nil parsed, got %v", got)
	}
}

func TestToolName(t *testing.T) {
	tests := []struct {
		resource, sub, endpoint, want string
	}{
		{"tags", "", "create", "tags_create"},
		{"bookings", "attendees", "add", "bookings_attendees_add"},
		{"event-types", "", "list", "event-types_list"},
	}
	for _, tt := range tests {
		got := ToolName(tt.resource, tt.sub, tt.endpoint)
		if got != tt.want {
			t.Errorf("ToolName(%q, %q, %q) = %q, want %q", tt.resource, tt.sub, tt.endpoint, got, tt.want)
		}
	}
}

func TestLoadFromDirs_PrecedenceAndFallback(t *testing.T) {
	first := t.TempDir()
	second := t.TempDir()

	if err := os.WriteFile(filepath.Join(second, Filename), []byte(`{"descriptions":{"tags_create":"from second"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Empty dirs are skipped; absent file in first falls through to second.
	o, err := LoadFromDirs("", first, second)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := o.Descriptions["tags_create"]; got != "from second" {
		t.Fatalf("tags_create = %q, want %q", got, "from second")
	}

	// First dir with an existing file wins even if its map is empty.
	if err := os.WriteFile(filepath.Join(first, Filename), []byte(`{"descriptions":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	o, err = LoadFromDirs(first, second)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(o.Descriptions) != 0 {
		t.Fatalf("expected empty overrides from first dir, got %v", o.Descriptions)
	}

	// Malformed JSON in first dir fails immediately without falling through.
	if err := os.WriteFile(filepath.Join(first, Filename), []byte(`{bad`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFromDirs(first, second); err == nil {
		t.Fatal("expected error for malformed JSON in first dir")
	}
}

func TestLoadFromDirs_PreservesSpaceInDirName(t *testing.T) {
	cases := []struct {
		name      string
		spacedRel string
		skipWin   bool
	}{
		{name: "leading space", spacedRel: " client"},
		{name: "trailing space", spacedRel: "client ", skipWin: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skipWin && runtime.GOOS == "windows" {
				t.Skip("Windows strips trailing spaces from directory names")
			}
			parent := t.TempDir()
			trimmedDir := filepath.Join(parent, "client")
			spacedDir := filepath.Join(parent, tc.spacedRel)
			if err := os.MkdirAll(trimmedDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(spacedDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(trimmedDir, Filename), []byte(`{"descriptions":{"tags_create":"from trimmed dir"}}`), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(spacedDir, Filename), []byte(`{"descriptions":{"tags_create":"from spaced dir"}}`), 0o644); err != nil {
				t.Fatal(err)
			}

			o, err := LoadFromDirs(spacedDir)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := o.Descriptions["tags_create"]; got != "from spaced dir" {
				t.Fatalf("tags_create = %q, want %q", got, "from spaced dir")
			}
		})
	}
}

func TestApplyCopy_DoesNotMutateOriginalAndClearsSynthesized(t *testing.T) {
	parsed := &spec.APISpec{
		Resources: map[string]spec.Resource{
			"tags": {
				Endpoints: map[string]spec.Endpoint{
					"create": {Description: "Create", DescriptionSynthesized: true},
					"list":   {Description: "List", DescriptionSynthesized: true},
				},
				SubResources: map[string]spec.Resource{
					"members": {
						Endpoints: map[string]spec.Endpoint{
							"add": {Description: "Add member", DescriptionSynthesized: true},
						},
					},
				},
			},
		},
	}

	// Empty overrides return the original pointer unchanged.
	same, unmatched := (Overrides{}).ApplyCopy(parsed)
	if same != parsed || unmatched != nil {
		t.Fatalf("empty ApplyCopy should return original pointer and nil unmatched")
	}

	o := Overrides{Descriptions: map[string]string{
		"tags_create":      "Create a workspace tag.",
		"tags_members_add": "Add a member to a tag.",
		"z_unknown":        "stale",
		"a_unknown":        "typo",
	}}
	patched, unmatched := o.ApplyCopy(parsed)
	if patched == parsed {
		t.Fatal("expected a cloned APISpec when overrides are present")
	}
	if got := parsed.Resources["tags"].Endpoints["create"].Description; got != "Create" {
		t.Errorf("original top-level endpoint mutated to %q", got)
	}
	if !parsed.Resources["tags"].Endpoints["create"].DescriptionSynthesized {
		t.Errorf("original DescriptionSynthesized was mutated")
	}
	if got := parsed.Resources["tags"].SubResources["members"].Endpoints["add"].Description; got != "Add member" {
		t.Errorf("original sub-resource endpoint mutated to %q", got)
	}

	gotTop := patched.Resources["tags"].Endpoints["create"]
	if gotTop.Description != "Create a workspace tag." || gotTop.DescriptionSynthesized {
		t.Errorf("patched top-level endpoint = %+v", gotTop)
	}
	gotUntouched := patched.Resources["tags"].Endpoints["list"]
	if gotUntouched.Description != "List" || !gotUntouched.DescriptionSynthesized {
		t.Errorf("unmatched endpoint altered unexpectedly = %+v", gotUntouched)
	}
	gotSub := patched.Resources["tags"].SubResources["members"].Endpoints["add"]
	if gotSub.Description != "Add a member to a tag." || gotSub.DescriptionSynthesized {
		t.Errorf("patched sub-resource endpoint = %+v", gotSub)
	}

	wantUnmatched := []string{"a_unknown", "z_unknown"}
	if len(unmatched) != len(wantUnmatched) || unmatched[0] != wantUnmatched[0] || unmatched[1] != wantUnmatched[1] {
		t.Errorf("unmatched = %v, want sorted %v", unmatched, wantUnmatched)
	}
}

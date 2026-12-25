package generator

import (
	"strconv"
	"strings"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/require"
)

// TestBodyMap pins the rendered Go code for each of the three body-param
// shapes (object/array, JSON-string, scalar). The generator's golden
// harness only exercises the scalar branch, so this test guards the
// other two against silent drift after the bash → helper extraction.
func TestBodyMap(t *testing.T) {
	t.Parallel()

	encodedSettingsPresence := bodyLeafPresenceExpr(spec.Param{
		Name:        "settings",
		Type:        "string",
		Description: "JSON-encoded string of widget settings",
	}, "Settings", "settings")
	encodedPayloadPresence := bodyLeafPresenceExpr(spec.Param{
		Name:   "payload",
		Type:   "string",
		Format: "json-string",
	}, "Payload", "payload")

	cases := []struct {
		name   string
		body   []spec.Param
		indent string
		want   string
	}{
		{
			name:   "scalar string",
			body:   []spec.Param{{Name: "name", Type: "string"}},
			indent: "\t\t\t\t",
			want: "\t\t\t\tif (cmd.Flags().Changed(\"name\") || bodyName != \"\") {\n" +
				"\t\t\t\t\tbody[\"name\"] = bodyName\n" +
				"\t\t\t\t}\n",
		},
		{
			name:   "scalar int",
			body:   []spec.Param{{Name: "count", Type: "int"}},
			indent: "\t\t\t",
			want: "\t\t\tif (cmd.Flags().Changed(\"count\") || bodyCount != 0) {\n" +
				"\t\t\t\tbody[\"count\"] = bodyCount\n" +
				"\t\t\t}\n",
		},
		{
			// Booleans gate on cmd.Flags().Changed instead of the
			// scalar zero-guard so user-set false reaches the wire
			// AND untouched flags don't overwrite server state on
			// PATCH endpoints. See issue #1298.
			name:   "scalar boolean (internal spec form) gates on Changed, not zero-guard",
			body:   []spec.Param{{Name: "private", Type: "boolean"}},
			indent: "\t\t\t",
			want: "\t\t\tif cmd.Flags().Changed(\"private\") {\n" +
				"\t\t\t\tbody[\"private\"] = bodyPrivate\n" +
				"\t\t\t}\n",
		},
		{
			// The OpenAPI parser normalizes "boolean" -> "bool", so the
			// renderer must match both forms or fail open on OpenAPI specs.
			name:   "scalar bool (OpenAPI-normalized form) gates on Changed",
			body:   []spec.Param{{Name: "enabled", Type: "bool"}},
			indent: "\t\t\t",
			want: "\t\t\tif cmd.Flags().Changed(\"enabled\") {\n" +
				"\t\t\t\tbody[\"enabled\"] = bodyEnabled\n" +
				"\t\t\t}\n",
		},
		{
			name:   "object branch parses JSON and stores parsed value",
			body:   []spec.Param{{Name: "metadata", Type: "object"}},
			indent: "\t\t\t",
			want: "\t\t\tif (cmd.Flags().Changed(\"metadata\") || bodyMetadata != \"\") {\n" +
				"\t\t\t\tvar parsedMetadata any\n" +
				"\t\t\t\tif err := json.Unmarshal([]byte(bodyMetadata), &parsedMetadata); err != nil {\n" +
				"\t\t\t\t\treturn fmt.Errorf(\"parsing --metadata JSON: %w\", err)\n" +
				"\t\t\t\t}\n" +
				"\t\t\t\tasMap, ok := parsedMetadata.(map[string]any)\n" +
				"\t\t\t\tif !ok {\n" +
				"\t\t\t\t\treturn fmt.Errorf(\"--metadata must be a JSON object, got JSON %T\", parsedMetadata)\n" +
				"\t\t\t\t}\n" +
				"\t\t\t\tbody[\"metadata\"] = asMap\n" +
				"\t\t\t}\n",
		},
		{
			name:   "array branch matches object branch shape",
			body:   []spec.Param{{Name: "tags", Type: "array"}},
			indent: "\t\t\t",
			want: "\t\t\tif (cmd.Flags().Changed(\"tags\") || bodyTags != \"\") {\n" +
				"\t\t\t\tvar parsedTags any\n" +
				"\t\t\t\tif err := json.Unmarshal([]byte(bodyTags), &parsedTags); err != nil {\n" +
				"\t\t\t\t\treturn fmt.Errorf(\"parsing --tags JSON: %w\", err)\n" +
				"\t\t\t\t}\n" +
				"\t\t\t\tasArray, ok := parsedTags.([]any)\n" +
				"\t\t\t\tif !ok {\n" +
				"\t\t\t\t\treturn fmt.Errorf(\"--tags must be a JSON array, got JSON %T\", parsedTags)\n" +
				"\t\t\t\t}\n" +
				"\t\t\t\tbody[\"tags\"] = asArray\n" +
				"\t\t\t}\n",
		},
		{
			// JSON-string params: type is "string" but the format/description
			// signal JSON content — spec authors write these when describing
			// the *flag input* format. JSON-body APIs expect the decoded
			// object/array on the wire; storing the raw flag bytes double-
			// encodes the field (live-hit: Bird CRM 422 on contact create,
			// Title Toolbox farm create).
			name:   "jsonString branch validates and stores the decoded value",
			body:   []spec.Param{{Name: "config", Type: "string", Format: "json"}},
			indent: "\t\t\t",
			want: "\t\t\tif (cmd.Flags().Changed(\"config\") || bodyConfig != \"\") {\n" +
				"\t\t\t\tvar parsedConfig any\n" +
				"\t\t\t\tif err := json.Unmarshal([]byte(bodyConfig), &parsedConfig); err != nil {\n" +
				"\t\t\t\t\treturn fmt.Errorf(\"parsing --config JSON: %w\", err)\n" +
				"\t\t\t\t}\n" +
				"\t\t\t\tbody[\"config\"] = parsedConfig\n" +
				"\t\t\t}\n",
		},
		{
			// Params that explicitly declare an encoded-string wire type
			// keep the user's exact bytes: the API field genuinely carries
			// a JSON-encoded string, so decoding it would change the wire
			// value.
			name: "explicitly JSON-encoded string param keeps raw bytes",
			body: []spec.Param{{
				Name:        "settings",
				Type:        "string",
				Description: "JSON-encoded string of widget settings",
			}},
			indent: "\t\t\t",
			want: "\t\t\tif " + encodedSettingsPresence + " {\n" +
				"\t\t\t\tvar parsedSettings any\n" +
				"\t\t\t\tif err := json.Unmarshal([]byte(bodySettings), &parsedSettings); err != nil {\n" +
				"\t\t\t\t\treturn fmt.Errorf(\"parsing --settings JSON: %w\", err)\n" +
				"\t\t\t\t}\n" +
				"\t\t\t\tbody[\"settings\"] = bodySettings\n" +
				"\t\t\t}\n",
		},
		{
			// Same exception via an explicit format value.
			name:   "format json-string keeps raw bytes",
			body:   []spec.Param{{Name: "payload", Type: "string", Format: "json-string"}},
			indent: "\t\t\t",
			want: "\t\t\tif " + encodedPayloadPresence + " {\n" +
				"\t\t\t\tvar parsedPayload any\n" +
				"\t\t\t\tif err := json.Unmarshal([]byte(bodyPayload), &parsedPayload); err != nil {\n" +
				"\t\t\t\t\treturn fmt.Errorf(\"parsing --payload JSON: %w\", err)\n" +
				"\t\t\t\t}\n" +
				"\t\t\t\tbody[\"payload\"] = bodyPayload\n" +
				"\t\t\t}\n",
		},
		{
			// Polymorphic body fields (for example oneOf scalar-or-object)
			// accept either a scalar string or a JSON object/array. JSON-looking
			// values must be parsed before entering the body map so the API sees
			// an object/array, not a quoted JSON string.
			name:   "json-or-scalar branch parses composite values and keeps scalar fallback",
			body:   []spec.Param{{Name: "response_engine", Type: "string", Format: "json_or_scalar"}},
			indent: "\t\t\t",
			want: "\t\t\tif (cmd.Flags().Changed(\"response-engine\") || bodyResponseEngine != \"\") {\n" +
				"\t\t\t\tif looksLikeJSONComposite(bodyResponseEngine) {\n" +
				"\t\t\t\t\tvar parsedResponseEngine any\n" +
				"\t\t\t\t\tif err := json.Unmarshal([]byte(bodyResponseEngine), &parsedResponseEngine); err != nil {\n" +
				"\t\t\t\t\t\treturn fmt.Errorf(\"parsing --response-engine JSON: %w\", err)\n" +
				"\t\t\t\t\t}\n" +
				"\t\t\t\t\tbody[\"response_engine\"] = parsedResponseEngine\n" +
				"\t\t\t\t} else {\n" +
				"\t\t\t\t\tbody[\"response_engine\"] = bodyResponseEngine\n" +
				"\t\t\t\t}\n" +
				"\t\t\t}\n",
		},
		{
			name: "multiple params concatenate in order",
			body: []spec.Param{
				{Name: "name", Type: "string"},
				{Name: "tags", Type: "array"},
			},
			indent: "\t",
			want: "\tif (cmd.Flags().Changed(\"name\") || bodyName != \"\") {\n" +
				"\t\tbody[\"name\"] = bodyName\n" +
				"\t}\n" +
				"\tif (cmd.Flags().Changed(\"tags\") || bodyTags != \"\") {\n" +
				"\t\tvar parsedTags any\n" +
				"\t\tif err := json.Unmarshal([]byte(bodyTags), &parsedTags); err != nil {\n" +
				"\t\t\treturn fmt.Errorf(\"parsing --tags JSON: %w\", err)\n" +
				"\t\t}\n" +
				"\t\tasArray, ok := parsedTags.([]any)\n" +
				"\t\tif !ok {\n" +
				"\t\t\treturn fmt.Errorf(\"--tags must be a JSON array, got JSON %T\", parsedTags)\n" +
				"\t\t}\n" +
				"\t\tbody[\"tags\"] = asArray\n" +
				"\t}\n",
		},
		{
			// Required bools without a default are string-backed so the
			// CLI can distinguish omitted from explicit false. The body-map
			// block must parse the string back to bool before storing so
			// json.Marshal emits {"all_day":false}, not {"all_day":"false"}.
			name:   "required bool without default parses string-backed flag",
			body:   []spec.Param{{Name: "all_day", Type: "boolean", Required: true}},
			indent: "\t\t\t",
			want: "\t\t\tif (cmd.Flags().Changed(\"all-day\") || bodyAllDay != \"\") {\n" +
				"\t\t\t\tparsedAllDay, err := strconv.ParseBool(bodyAllDay)\n" +
				"\t\t\t\tif err != nil {\n" +
				"\t\t\t\t\treturn fmt.Errorf(\"parsing --all-day as bool: %w\", err)\n" +
				"\t\t\t\t}\n" +
				"\t\t\t\tbody[\"all_day\"] = parsedAllDay\n" +
				"\t\t\t}\n",
		},
		{
			name:   "empty body produces empty string",
			body:   nil,
			indent: "\t\t\t",
			want:   "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := bodyMap(tc.body, tc.indent)
			if got != tc.want {
				t.Errorf("bodyMap mismatch.\n got:\n%s\nwant:\n%s\nraw got: %q\nraw want: %q",
					got, tc.want, got, tc.want)
			}
		})
	}
}

// TestBodyMap_DashIdentifier verifies hyphenated param names route through
// paramIdent + camelCase the same way the templates do — `user-id` becomes
// `bodyUserId` (for the variable) but stays `user-id` in the JSON key.
func TestBodyMap_DashIdentifier(t *testing.T) {
	t.Parallel()
	got := bodyMap([]spec.Param{{Name: "user-id", Type: "string"}}, "\t")
	if !strings.Contains(got, "bodyUserId") {
		t.Errorf("expected camelCased identifier, got: %s", got)
	}
	if !strings.Contains(got, `body["user-id"]`) {
		t.Errorf("expected JSON key with dash preserved, got: %s", got)
	}
}

// TestBodyMap_IdentName verifies the dedup pass's output: when IdentName
// is set (because two params would otherwise collide on the same Go
// identifier), the variable name uses IdentName but body[key] keeps the
// wire Name. Without this, the generated CLI would either fail to compile
// or send the wrong field name to the server.
func TestBodyMap_IdentName(t *testing.T) {
	t.Parallel()
	got := bodyMap([]spec.Param{{Name: "start", IdentName: "StartGT", Type: "string"}}, "\t")
	if !strings.Contains(got, "bodyStartGT") {
		t.Errorf("expected variable to use IdentName, got: %s", got)
	}
	if !strings.Contains(got, `body["start"]`) {
		t.Errorf("expected wire key to use Name (not IdentName), got: %s", got)
	}
}

func TestBodyMap_BodyNameOverridesJSONKey(t *testing.T) {
	t.Parallel()
	got := bodyMap([]spec.Param{{Name: "startAfter", BodyName: "searchAfter", Type: "array"}}, "\t")
	if !strings.Contains(got, "bodyStartAfter") {
		t.Errorf("expected public name to drive variable identity, got: %s", got)
	}
	if !strings.Contains(got, `body["searchAfter"] = asArray`) {
		t.Errorf("expected body_name to drive JSON key, got: %s", got)
	}
	if strings.Contains(got, `body["startAfter"]`) {
		t.Errorf("public name must not leak as JSON key when body_name is set, got: %s", got)
	}
}

// TestBodyMap_NestedObject verifies that body params declaring
// type=object with non-empty Fields render a nested-map block in
// place of the JSON-string parse path. The wire key is the parent's
// Name; field keys are each leaf's Name. Field-flag variables are
// parent-prefixed (bodyStartDateTime, not bodyDateTime) so two
// parents that share a field name do not collide.
func TestBodyMap_NestedObject(t *testing.T) {
	t.Parallel()
	got := bodyMap([]spec.Param{{
		Name: "start",
		Type: "object",
		Fields: []spec.Param{
			{Name: "dateTime", Type: "string"},
			{Name: "timeZone", Type: "string"},
		},
	}}, "\t")
	want := "\t{\n" +
		"\t\tnestedStart := map[string]any{}\n" +
		"\t\tif (cmd.Flags().Changed(\"start-date-time\") || bodyStartDateTime != \"\") {\n" +
		"\t\t\tnestedStart[\"dateTime\"] = bodyStartDateTime\n" +
		"\t\t}\n" +
		"\t\tif (cmd.Flags().Changed(\"start-time-zone\") || bodyStartTimeZone != \"\") {\n" +
		"\t\t\tnestedStart[\"timeZone\"] = bodyStartTimeZone\n" +
		"\t\t}\n" +
		"\t\tif len(nestedStart) > 0 {\n" +
		"\t\t\tbody[\"start\"] = nestedStart\n" +
		"\t\t}\n" +
		"\t}\n"
	if got != want {
		t.Errorf("bodyMap nested mismatch.\n got:\n%s\nwant:\n%s", got, want)
	}
}

// TestBodyMap_NestedObject_BooleanLeaf verifies the boolean Changed
// gate threads through the nested-object recursion: an untouched
// boolean leaf adds nothing to the inner map, so len(nestedMap) > 0
// stays false and the parent object key is not emitted. Without this,
// every PATCH whose body declares a nested object with a boolean leaf
// would silently send the parent with field=false on every call.
func TestBodyMap_NestedObject_BooleanLeaf(t *testing.T) {
	t.Parallel()
	got := bodyMap([]spec.Param{{
		Name: "settings",
		Type: "object",
		Fields: []spec.Param{
			{Name: "private", Type: "boolean"},
		},
	}}, "\t")
	want := "\t{\n" +
		"\t\tnestedSettings := map[string]any{}\n" +
		"\t\tif cmd.Flags().Changed(\"settings-private\") {\n" +
		"\t\t\tnestedSettings[\"private\"] = bodySettingsPrivate\n" +
		"\t\t}\n" +
		"\t\tif len(nestedSettings) > 0 {\n" +
		"\t\t\tbody[\"settings\"] = nestedSettings\n" +
		"\t\t}\n" +
		"\t}\n"
	if got != want {
		t.Errorf("bodyMap nested boolean leaf mismatch.\n got:\n%s\nwant:\n%s", got, want)
	}
}

func TestBodyMap_NestedObject_DefaultTrueBooleanRequiresChangedFlag(t *testing.T) {
	t.Parallel()
	got := bodyMap([]spec.Param{{
		Name: "settings",
		Type: "object",
		Fields: []spec.Param{
			{Name: "enabled", Type: "boolean", Default: true},
		},
	}}, "\t")

	require.Contains(t, got, `if cmd.Flags().Changed("settings-enabled") {`)
	require.NotContains(t, got, `bodySettingsEnabled != false`)
}

// TestBodyMap_NestedObject_PreservesScalarSiblings verifies that
// nested and flat body params can coexist: nested produces a block,
// scalars keep their existing if-then-set form.
func TestBodyMap_NestedObject_PreservesScalarSiblings(t *testing.T) {
	t.Parallel()
	got := bodyMap([]spec.Param{
		{Name: "subject", Type: "string"},
		{Name: "start", Type: "object", Fields: []spec.Param{{Name: "dateTime", Type: "string"}}},
	}, "\t")
	if !strings.Contains(got, `if (cmd.Flags().Changed("subject") || bodySubject != "") {`) {
		t.Errorf("scalar branch missing, got:\n%s", got)
	}
	if !strings.Contains(got, `body["subject"] = bodySubject`) {
		t.Errorf("scalar wire-set missing, got:\n%s", got)
	}
	if !strings.Contains(got, `nestedStart := map[string]any{}`) {
		t.Errorf("nested-map declaration missing, got:\n%s", got)
	}
	if !strings.Contains(got, `nestedStart["dateTime"] = bodyStartDateTime`) {
		t.Errorf("nested-field set missing, got:\n%s", got)
	}
}

// TestBodyMap_NestedObject_EmptyFieldsKeepsJSONStringPath verifies the
// non-recursive case: an object body param with no Fields keeps the
// existing JSON-string parse-and-store path so OpenAPI specs that lack
// nested-property metadata are unaffected.
func TestBodyMap_NestedObject_EmptyFieldsKeepsJSONStringPath(t *testing.T) {
	t.Parallel()
	got := bodyMap([]spec.Param{{Name: "metadata", Type: "object"}}, "\t")
	if !strings.Contains(got, "json.Unmarshal([]byte(bodyMetadata)") {
		t.Errorf("expected JSON-parse path for object without Fields, got:\n%s", got)
	}
	if strings.Contains(got, "nestedMetadata") {
		t.Errorf("object without Fields must not emit a nested-map block, got:\n%s", got)
	}
}

// TestBodyMap_NestedJSONStringLeafUsesParentPrefixedFlag verifies that
// when a leaf inside a parent's Fields is itself routed through the
// JSON-string parse path (an array, or an object without Fields), the
// emitted error message uses the parent-prefixed flag name. Without
// flagPrefix threading, the error would name only the leaf — misleading
// users who set `--metadata-tags` and saw "parsing --tags JSON" on
// failure.
func TestBodyMap_NestedJSONStringLeafUsesParentPrefixedFlag(t *testing.T) {
	t.Parallel()
	got := bodyMap([]spec.Param{{
		Name: "metadata",
		Type: "object",
		Fields: []spec.Param{
			{Name: "tags", Type: "array"},
		},
	}}, "\t")
	if !strings.Contains(got, `"parsing --metadata-tags JSON: %w"`) {
		t.Errorf("expected parent-prefixed flag in error message, got:\n%s", got)
	}
	if strings.Contains(got, `"parsing --tags JSON: %w"`) {
		t.Errorf("error must not name leaf-only flag (the registered flag is parent-prefixed), got:\n%s", got)
	}
}

// TestBodyMap_DeepNesting verifies that nesting recurses past one
// level. A spec where a parent.child both declare Fields should produce
// nested blocks two levels deep, with parent-prefixed identifiers
// flowing through unchanged.
func TestBodyMap_DeepNesting(t *testing.T) {
	t.Parallel()
	got := bodyMap([]spec.Param{{
		Name: "filter",
		Type: "object",
		Fields: []spec.Param{{
			Name: "range",
			Type: "object",
			Fields: []spec.Param{
				{Name: "min", Type: "int"},
				{Name: "max", Type: "int"},
			},
		}},
	}}, "\t")
	if !strings.Contains(got, "nestedFilter") || !strings.Contains(got, "nestedFilterRange") {
		t.Errorf("expected two-level nested-map declarations, got:\n%s", got)
	}
	if !strings.Contains(got, `nestedFilterRange["min"] = bodyFilterRangeMin`) {
		t.Errorf("expected parent-prefixed leaf set, got:\n%s", got)
	}
	if !strings.Contains(got, `nestedFilter["range"] = nestedFilterRange`) {
		t.Errorf("expected child map assigned to parent map, got:\n%s", got)
	}
}

// TestBodyVarDecls_Flat pins the flat-case output so existing CLIs
// (no nested fields) do not see any generator-output diff after the
// helper takes over from the inline `{{- range .Endpoint.Body}}` loop.
func TestBodyVarDecls_Flat(t *testing.T) {
	t.Parallel()
	got := bodyVarDecls(spec.Endpoint{
		Body: []spec.Param{
			{Name: "name", Type: "string"},
			{Name: "count", Type: "int"},
		},
	})
	want := "\n\tvar bodyName string\n\tvar bodyCount int"
	if got != want {
		t.Errorf("bodyVarDecls flat mismatch.\n got:%q\nwant:%q", got, want)
	}
}

func TestBodyParamTypesHonorDeclaredScalarTypes(t *testing.T) {
	t.Parallel()

	endpoint := spec.Endpoint{Body: []spec.Param{
		{Name: "offset", Type: "int"},
		{Name: "page", Type: "integer"},
		{Name: "id", Type: "int", Required: true},
		{Name: "enabled", Type: "bool", Required: true},
	}}

	decls := bodyVarDecls(endpoint)
	for _, want := range []string{
		"var bodyOffset int",
		"var bodyPage int",
		"var bodyId int",
		"var bodyEnabled string",
	} {
		require.Contains(t, decls, want)
	}

	flags := bodyFlagRegs(endpoint)
	for _, want := range []string{
		`cmd.Flags().IntVar(&bodyOffset, "offset"`,
		`cmd.Flags().IntVar(&bodyPage, "page"`,
		`cmd.Flags().IntVar(&bodyId, "id"`,
		`cmd.Flags().StringVar(&bodyEnabled, "enabled"`,
	} {
		require.Contains(t, flags, want)
	}
}

// TestBodyVarDecls_Nested expands a single nested-object body param
// into one var per leaf field with parent-prefixed identifiers, and
// emits no var for the parent itself.
func TestBodyVarDecls_Nested(t *testing.T) {
	t.Parallel()
	got := bodyVarDecls(spec.Endpoint{
		Body: []spec.Param{{
			Name: "start",
			Type: "object",
			Fields: []spec.Param{
				{Name: "dateTime", Type: "string"},
				{Name: "timeZone", Type: "string"},
			},
		}},
	})
	want := "\n\tvar bodyStartDateTime string\n\tvar bodyStartTimeZone string"
	if got != want {
		t.Errorf("bodyVarDecls nested mismatch.\n got:%q\nwant:%q", got, want)
	}
	if strings.Contains(got, "bodyStart string") {
		t.Errorf("parent var must not be declared when Fields populated, got:%q", got)
	}
}

// TestBodyVarDecls_NonJSONStaysFlat verifies that multipart and
// form-encoded endpoints preserve the flat var-declaration shape so
// multipartBodyMaps and formBodyMaps (which serialize object-typed
// parents as JSON-string fields) still have the parent variable to read
// from.
func TestBodyVarDecls_NonJSONStaysFlat(t *testing.T) {
	t.Parallel()
	for _, contentType := range []string{"multipart/form-data", "application/x-www-form-urlencoded"} {
		got := bodyVarDecls(spec.Endpoint{
			RequestContentType: contentType,
			Body: []spec.Param{{
				Name:   "start",
				Type:   "object",
				Fields: []spec.Param{{Name: "dateTime", Type: "string"}},
			}},
		})
		want := "\n\tvar bodyStart string"
		if got != want {
			t.Errorf("[%s] bodyVarDecls must stay flat. got:%q want:%q", contentType, got, want)
		}
	}
}

// TestBodyFlagRegs_Flat pins the flat-case output for cobra flag
// registration. Aliases follow the primary registration with
// MarkHidden, mirroring the original template.
func TestBodyFlagRegs_Flat(t *testing.T) {
	t.Parallel()
	got := bodyFlagRegs(spec.Endpoint{
		Body: []spec.Param{
			{Name: "name", Type: "string", Description: "Display name", Aliases: []string{"n"}},
		},
	})
	want := "\n\tcmd.Flags().StringVar(&bodyName, \"name\", \"\", \"Display name\")" +
		"\n\tcmd.Flags().StringVar(&bodyName, \"n\", \"\", \"Display name\")" +
		"\n\t_ = cmd.Flags().MarkHidden(\"n\")"
	if got != want {
		t.Errorf("bodyFlagRegs flat mismatch.\n got:%q\nwant:%q", got, want)
	}
}

// TestBodyFlagRegs_Nested registers one flag per leaf field with
// parent-prefixed flag names so two parents that share a field name
// (e.g. start.dateTime + end.dateTime) do not collide. Aliases are not
// propagated to nested fields.
func TestBodyFlagRegs_Nested(t *testing.T) {
	t.Parallel()
	got := bodyFlagRegs(spec.Endpoint{
		Body: []spec.Param{{
			Name:        "start",
			Type:        "object",
			Description: "Start of window",
			Aliases:     []string{"s"},
			Fields: []spec.Param{
				{Name: "dateTime", Type: "string", Description: "RFC3339 timestamp"},
				{Name: "timeZone", Type: "string", Description: "IANA zone"},
			},
		}},
	})
	if !strings.Contains(got, "cmd.Flags().StringVar(&bodyStartDateTime, \"start-date-time\", \"\", \"RFC3339 timestamp\")") {
		t.Errorf("expected parent-prefixed flag for nested dateTime, got:\n%s", got)
	}
	if !strings.Contains(got, "cmd.Flags().StringVar(&bodyStartTimeZone, \"start-time-zone\", \"\", \"IANA zone\")") {
		t.Errorf("expected parent-prefixed flag for nested timeZone, got:\n%s", got)
	}
	if strings.Contains(got, "cmd.Flags().StringVar(&bodyStart, \"start\"") {
		t.Errorf("parent flag must not be registered when Fields populated, got:\n%s", got)
	}
	if strings.Contains(got, "MarkHidden") {
		t.Errorf("parent aliases must not propagate to nested fields, got:\n%s", got)
	}
}

// TestBodyFlagRegs_NonJSONStaysFlat verifies multipart and form-encoded
// endpoints keep the parent JSON-string flag because their body-map
// helpers serialize object-typed parents as a single JSON string.
func TestBodyFlagRegs_NonJSONStaysFlat(t *testing.T) {
	t.Parallel()
	for _, contentType := range []string{"multipart/form-data", "application/x-www-form-urlencoded"} {
		got := bodyFlagRegs(spec.Endpoint{
			RequestContentType: contentType,
			Body: []spec.Param{{
				Name:   "start",
				Type:   "object",
				Fields: []spec.Param{{Name: "dateTime", Type: "string"}},
			}},
		})
		if !strings.Contains(got, "cmd.Flags().StringVar(&bodyStart, \"start\"") {
			t.Errorf("[%s] must keep parent flag, got:\n%s", contentType, got)
		}
		if strings.Contains(got, "bodyStartDateTime") {
			t.Errorf("[%s] must not emit nested flag, got:\n%s", contentType, got)
		}
	}
}

// TestBodyRequiredChecks_OptionalNestedObject gates required child fields on
// the optional parent being populated. JSON Schema's child `required` list
// applies only when the parent object is present.
func TestBodyRequiredChecks_OptionalNestedObject(t *testing.T) {
	t.Parallel()
	got := bodyRequiredChecks(spec.Endpoint{
		Body: []spec.Param{{
			Name: "start",
			Type: "object",
			Fields: []spec.Param{
				{Name: "dateTime", Type: "string", Required: true},
				{Name: "timeZone", Type: "string"},
			},
		}},
	}, "\t\t\t")
	require.Contains(t, got, `if (cmd.Flags().Changed("start-date-time") || bodyStartDateTime != "") || (cmd.Flags().Changed("start-time-zone") || bodyStartTimeZone != "") {`)
	require.Contains(t, got, `if !cmd.Flags().Changed("start-date-time") && bodyStartDateTime == "" && !requiredInputWaived() {`)
	require.Contains(t, got, `"required flag \"%s\" not set", "start-date-time"`)
}

func TestBodyRequiredChecks_OptionalNestedObjectDefaultActivatesParent(t *testing.T) {
	t.Parallel()
	got := bodyRequiredChecks(spec.Endpoint{
		Body: []spec.Param{{
			Name: "start",
			Type: "object",
			Fields: []spec.Param{
				{Name: "dateTime", Type: "string", Required: true},
				{Name: "timeZone", Type: "string", Default: "UTC"},
			},
		}},
	}, "\t\t\t")
	require.Contains(t, got, `if (cmd.Flags().Changed("start-date-time") || bodyStartDateTime != "") || (cmd.Flags().Changed("start-time-zone") || bodyStartTimeZone != "") {`)
	require.Contains(t, got, `if !cmd.Flags().Changed("start-date-time") && bodyStartDateTime == "" && !requiredInputWaived() {`)
}

func TestBodyRequiredChecks_RecursiveOptionalObjects(t *testing.T) {
	t.Parallel()
	got := bodyRequiredChecks(spec.Endpoint{
		Body: []spec.Param{{
			Name: "outer",
			Type: "object",
			Fields: []spec.Param{
				{Name: "label", Type: "string"},
				{
					Name: "config",
					Type: "object",
					Fields: []spec.Param{
						{Name: "mode", Type: "string", Required: true},
						{Name: "note", Type: "string"},
					},
				},
			},
		}},
	}, "\t\t\t")
	require.Contains(t, got, `if (cmd.Flags().Changed("outer-label") || bodyOuterLabel != "") || (cmd.Flags().Changed("outer-config-mode") || bodyOuterConfigMode != "") || (cmd.Flags().Changed("outer-config-note") || bodyOuterConfigNote != "") {`)
	require.Contains(t, got, `if (cmd.Flags().Changed("outer-config-mode") || bodyOuterConfigMode != "") || (cmd.Flags().Changed("outer-config-note") || bodyOuterConfigNote != "") {`)
	require.Contains(t, got, `if !cmd.Flags().Changed("outer-config-mode") && bodyOuterConfigMode == "" && !requiredInputWaived() {`)
}

func TestBodyRequiredChecks_RequiredNestedObjectRemainsUnconditional(t *testing.T) {
	t.Parallel()
	got := bodyRequiredChecks(spec.Endpoint{
		Body: []spec.Param{{
			Name:     "start",
			Type:     "object",
			Required: true,
			Fields: []spec.Param{
				{Name: "dateTime", Type: "string", Required: true},
				{Name: "timeZone", Type: "string"},
			},
		}},
	}, "\t\t\t")
	require.NotContains(t, got, `cmd.Flags().Changed("start-time-zone")`)
	require.Contains(t, got, `if !cmd.Flags().Changed("start-date-time") && bodyStartDateTime == "" && !requiredInputWaived() {`)
}

func TestMCPBodyInputParams_NestedRequiredFollowsParent(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		parentRequired bool
		wantRequired   bool
	}{
		{name: "optional parent", parentRequired: false, wantRequired: false},
		{name: "required parent", parentRequired: true, wantRequired: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := mcpBodyInputParams(spec.Endpoint{Body: []spec.Param{{
				Name:     "start",
				Type:     "object",
				Required: tt.parentRequired,
				Fields: []spec.Param{{
					Name: "dateTime", Type: "string", Required: true,
				}},
			}}})
			require.Len(t, got, 1)
			require.Equal(t, tt.wantRequired, got[0].Required)
			require.Equal(t, "start-date-time", got[0].FlagName)
		})
	}
}

// TestBodyRequiredChecks_TopLevelKeepsAliasOR verifies that top-level
// required-flag checks still use flagChangedExpr (which ORs aliases).
// Without this, a user passing `--n value` would fail the required
// check even though `name` was effectively set.
func TestBodyRequiredChecks_TopLevelKeepsAliasOR(t *testing.T) {
	t.Parallel()
	got := bodyRequiredChecks(spec.Endpoint{
		Body: []spec.Param{
			{Name: "name", Type: "string", Required: true, Aliases: []string{"n"}},
		},
	}, "\t\t\t")
	if !strings.Contains(got, `!(cmd.Flags().Changed("name") || cmd.Flags().Changed("n")) && bodyName == "" && !requiredInputWaived() {`) {
		t.Errorf("expected alias-OR plus resolved-value check, got:\n%s", got)
	}
}

// TestBodyJSONFallback_VarDecls emits a single flagBodyJSON string and
// suppresses per-field var declarations when the endpoint opts into the
// oneOf/anyOf fallback.
func TestBodyJSONFallback_VarDecls(t *testing.T) {
	t.Parallel()
	got := bodyVarDecls(spec.Endpoint{BodyJSONFallback: true})
	want := "\n\tvar flagBodyJSON string"
	if got != want {
		t.Errorf("bodyVarDecls fallback mismatch.\n got:%q\nwant:%q", got, want)
	}
}

// TestBodyJSONFallback_FlagRegs registers a single --body-json flag with
// user-facing help that also names oneOf/anyOf for spec-aware readers.
func TestBodyJSONFallback_FlagRegs(t *testing.T) {
	t.Parallel()
	got := bodyFlagRegs(spec.Endpoint{BodyJSONFallback: true})
	if !strings.Contains(got, `cmd.Flags().StringVar(&flagBodyJSON, "body-json"`) {
		t.Errorf("expected --body-json flag registration, got:\n%s", got)
	}
	if !strings.Contains(got, "polymorphic schema") {
		t.Errorf("expected user-facing help text, got:\n%s", got)
	}
	if !strings.Contains(got, "oneOf/anyOf") {
		t.Errorf("expected spec-aware hint mentioning oneOf/anyOf, got:\n%s", got)
	}
}

func TestBodyJSONFallback_FlagRegs_ArrayBody(t *testing.T) {
	t.Parallel()
	got := bodyFlagRegs(spec.Endpoint{BodyJSONFallback: true, BodyIsArray: true})
	if !strings.Contains(got, "JSON array string") {
		t.Errorf("expected array-shaped body-json help text, got:\n%s", got)
	}
	if strings.Contains(got, "JSON object string") {
		t.Errorf("array body-json help must not describe an object, got:\n%s", got)
	}
}

// TestBodyJSONFallback_RequiredChecks emits no required-flag check
// because the parser cannot tell whether the request body is mandatory
// for an opaque schema. An empty body either succeeds or surfaces a
// clear 400 from the API.
func TestBodyJSONFallback_RequiredChecks(t *testing.T) {
	t.Parallel()
	got := bodyRequiredChecks(spec.Endpoint{BodyJSONFallback: true}, "\t\t\t")
	if got != "" {
		t.Errorf("bodyRequiredChecks should emit nothing for BodyJSONFallback, got:%q", got)
	}
}

// TestBodyJSONFallback_BodyMap dispatches bodyMapForEndpoint to the
// JSON-fallback renderer when the endpoint has BodyJSONFallback set.
// The block must parse the flag, reject non-object payloads, and
// overwrite the empty body map prepared by the caller.
func TestBodyJSONFallback_BodyMap(t *testing.T) {
	t.Parallel()
	got := bodyMapForEndpoint(spec.Endpoint{BodyJSONFallback: true}, "\t")
	wantSubstrings := []string{
		`if flagBodyJSON != ""`,
		`var parsedBodyJSON any`,
		`decodeStdinJSON([]byte(flagBodyJSON), &parsedBodyJSON)`,
		`asMap, ok := parsedBodyJSON.(map[string]any)`,
		`body = asMap`,
		`--body-json must be a JSON object, got JSON %T`,
	}
	for _, s := range wantSubstrings {
		if !strings.Contains(got, s) {
			t.Errorf("body-json fallback output missing %q, got:\n%s", s, got)
		}
	}
}

func TestBodyJSONFallback_BodyMap_ArrayBody(t *testing.T) {
	t.Parallel()
	got := bodyMapForEndpointVars(spec.Endpoint{BodyJSONFallback: true, BodyIsArray: true}, "\t", "bodyMap", "body")
	wantSubstrings := []string{
		`if flagBodyJSON != ""`,
		`var parsedBodyJSON any`,
		`decodeStdinJSON([]byte(flagBodyJSON), &parsedBodyJSON)`,
		`asArray, ok := parsedBodyJSON.([]any)`,
		`body = asArray`,
		`--body-json must be a JSON array, got JSON %T`,
	}
	for _, s := range wantSubstrings {
		if !strings.Contains(got, s) {
			t.Errorf("array body-json fallback output missing %q, got:\n%s", s, got)
		}
	}
	if strings.Contains(got, `asMap, ok := parsedBodyJSON.(map[string]any)`) {
		t.Errorf("array body-json fallback must not force an object map, got:\n%s", got)
	}
}

// TestBodyJSONFallback_BodyMap_TypedPath confirms bodyMapForEndpoint
// falls through to the typed renderer when BodyJSONFallback is false,
// preserving existing CLIs' generated output.
func TestBodyJSONFallback_BodyMap_TypedPath(t *testing.T) {
	t.Parallel()
	endpoint := spec.Endpoint{Body: []spec.Param{{Name: "name", Type: "string"}}}
	got := bodyMapForEndpoint(endpoint, "\t")
	if strings.Contains(got, "flagBodyJSON") {
		t.Errorf("typed-body path must not emit flagBodyJSON branch, got:\n%s", got)
	}
	if !strings.Contains(got, `body["name"] = bodyName`) {
		t.Errorf("expected typed body-map output for name field, got:\n%s", got)
	}
}

func TestBodyResourceWrapKey(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		endpoint spec.Endpoint
		want     string
	}{
		{
			name: "single object property wraps",
			endpoint: spec.Endpoint{Body: []spec.Param{{
				Name: "issue",
				Type: "object",
				Fields: []spec.Param{
					{Name: "notes", Type: "string"},
				},
			}}},
			want: "issue",
		},
		{
			name: "body_name is the wrap key",
			endpoint: spec.Endpoint{Body: []spec.Param{{
				Name:     "Issue",
				BodyName: "issue",
				Type:     "object",
				Fields:   []spec.Param{{Name: "notes", Type: "string"}},
			}}},
			want: "issue",
		},
		{
			name:     "flat scalar stays unwrapped",
			endpoint: spec.Endpoint{Body: []spec.Param{{Name: "user_id", Type: "int"}}},
		},
		{
			name: "flat object-without-fields stays unwrapped",
			endpoint: spec.Endpoint{Body: []spec.Param{{
				Name: "metadata",
				Type: "object",
			}}},
		},
		{
			name: "multi-key body stays unwrapped",
			endpoint: spec.Endpoint{Body: []spec.Param{
				{Name: "notes", Type: "string"},
				{Name: "notify", Type: "bool"},
			}},
		},
		{
			name: "object plus sibling stays unwrapped",
			endpoint: spec.Endpoint{Body: []spec.Param{
				{
					Name:   "issue",
					Type:   "object",
					Fields: []spec.Param{{Name: "notes", Type: "string"}},
				},
				{Name: "notify", Type: "bool"},
			}},
		},
		{
			name: "body-json fallback stays unwrapped",
			endpoint: spec.Endpoint{
				BodyJSONFallback: true,
				Body: []spec.Param{{
					Name:   "issue",
					Type:   "object",
					Fields: []spec.Param{{Name: "notes", Type: "string"}},
				}},
			},
		},
		{
			name: "multipart stays unwrapped",
			endpoint: spec.Endpoint{
				RequestContentType: "multipart/form-data",
				Body: []spec.Param{{
					Name:   "issue",
					Type:   "object",
					Fields: []spec.Param{{Name: "notes", Type: "string"}},
				}},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, bodyResourceWrapKey(tc.endpoint))
		})
	}
}

func TestAssignJSONBodyMap(t *testing.T) {
	t.Parallel()

	wrapped := spec.Endpoint{Body: []spec.Param{{
		Name:   "issue",
		Type:   "object",
		Fields: []spec.Param{{Name: "notes", Type: "string"}},
	}}}
	require.Equal(t, `body = map[string]any{"issue": bodyMap}`, assignJSONBodyMap(wrapped, "bodyMap", "body"))
	require.Equal(t, `var body any = map[string]any{"issue": bodyMap}`, declareJSONBodyMap(wrapped, "bodyMap", "body"))

	flat := spec.Endpoint{Body: []spec.Param{{Name: "user_id", Type: "int"}}}
	require.Equal(t, "body = bodyMap", assignJSONBodyMap(flat, "bodyMap", "body"))
	require.Equal(t, "var body any = bodyMap", declareJSONBodyMap(flat, "bodyMap", "body"))
}

func TestBodyMapForEndpointVars_ResourceWrapFillsInnerFields(t *testing.T) {
	t.Parallel()

	wrapped := spec.Endpoint{Body: []spec.Param{{
		Name: "issue",
		Type: "object",
		Fields: []spec.Param{
			{Name: "notes", Type: "string"},
			{Name: "subject", Type: "string"},
		},
	}}}
	got := bodyMapForEndpointVars(wrapped, "\t", "bodyMap", "body")
	require.Contains(t, got, `bodyMap["notes"] = bodyIssueNotes`)
	require.Contains(t, got, `bodyMap["subject"] = bodyIssueSubject`)
	require.NotContains(t, got, `bodyMap["issue"]`)
	require.NotContains(t, got, "nestedIssue")

	flat := spec.Endpoint{Body: []spec.Param{{Name: "user_id", Type: "int"}}}
	got = bodyMapForEndpointVars(flat, "\t", "bodyMap", "body")
	require.Contains(t, got, `bodyMap["user_id"] = bodyUserId`)
	require.NotContains(t, got, `map[string]any{"`)
}

func TestBodyHasStringBackedBool(t *testing.T) {
	t.Parallel()
	endpoint := spec.Endpoint{Body: []spec.Param{{
		Name: "settings",
		Type: "object",
		Fields: []spec.Param{
			{Name: "all_day", Type: "bool", Required: true},
		},
	}}}
	if !bodyHasStringBackedBool(endpoint) {
		t.Fatal("expected nested required bool without default to require strconv import")
	}
	endpoint.BodyJSONFallback = true
	if bodyHasStringBackedBool(endpoint) {
		t.Fatal("body-json fallback bypasses typed bool parsing and must not require strconv")
	}
}

func TestNonJSONBodyMaps_RequiredBoolNoDefaultUsesStringZero(t *testing.T) {
	t.Parallel()
	body := []spec.Param{{Name: "all_day", Type: "boolean", Required: true}}
	multipart := multipartBodyMaps(body, "\t")
	if !strings.Contains(multipart, `if (cmd.Flags().Changed("all-day") || bodyAllDay != "") {`) {
		t.Errorf("multipart required bool must compare against string zero value, got:\n%s", multipart)
	}
	if strings.Contains(multipart, `bodyAllDay != false`) {
		t.Errorf("multipart required bool must not compare string var to bool false, got:\n%s", multipart)
	}
	form := formBodyMaps(body, "\t")
	if !strings.Contains(form, `if (cmd.Flags().Changed("all-day") || bodyAllDay != "") {`) {
		t.Errorf("form required bool must compare against string zero value, got:\n%s", form)
	}
	if strings.Contains(form, `bodyAllDay != false`) {
		t.Errorf("form required bool must not compare string var to bool false, got:\n%s", form)
	}
}

// TestMCPParamBindings_BodyJSONFallback inserts a single body_json
// binding with Location="body_json", mirroring the CLI surface. Parser
// invariant: Body is empty when BodyJSONFallback is set.
func TestMCPParamBindings_BodyJSONFallback(t *testing.T) {
	t.Parallel()
	endpoint := spec.Endpoint{
		BodyJSONFallback: true,
		Params:           []spec.Param{{Name: "zoneId", Type: "string"}},
	}
	bindings := mcpParamBindings(endpoint, "/zones/{zoneId}/records")

	var foundBodyJSON, foundTypedBody bool
	for _, b := range bindings {
		if b.Location == "body_json" && b.PublicName == "body_json" {
			foundBodyJSON = true
		}
		if b.Location == "body" {
			foundTypedBody = true
		}
	}
	if !foundBodyJSON {
		t.Errorf("expected a body_json binding, got: %+v", bindings)
	}
	if foundTypedBody {
		t.Errorf("BodyJSONFallback should suppress per-field body bindings, got: %+v", bindings)
	}
}

// TestBodyJSONFallback_RequiredChecks_RequiredBody emits a Changed check
// on --body-json when the OpenAPI requestBody.required flag was true.
func TestBodyJSONFallback_RequiredChecks_RequiredBody(t *testing.T) {
	t.Parallel()
	got := bodyRequiredChecks(spec.Endpoint{BodyJSONFallback: true, BodyRequired: true}, "\t\t\t")
	if !strings.Contains(got, `!cmd.Flags().Changed("body-json") && flagBodyJSON == "" && !requiredInputWaived() {`) {
		t.Errorf("expected value-aware body-json required check, got:%q", got)
	}
	if !strings.Contains(got, `"required flag \"%s\" not set", "body-json"`) {
		t.Errorf("expected body-json in error message, got:%q", got)
	}
}

// deepBodyFixture builds a body with one root object whose Fields chain
// `levels` deep, ending in a string leaf. Each interior object has a
// scalar sibling so the depth-boundary tests can verify which levels
// expand and where the generator switches to one JSON-object flag.
//
//	body[level0Obj] (depth 0) ->
//	  level0Obj.sibling0 (string, depth 1 leaf)
//	  level0Obj.level1Obj (depth 1 object) ->
//	    level1Obj.sibling1 (string, depth 2 leaf)
//	    level1Obj.level2Obj (depth 2 object) ->
//	      level2Obj.sibling2 (inside the depth-boundary JSON object)
//	      level2Obj.level3Obj (inside the depth-boundary JSON object) -> ...
func deepBodyFixture(levels int) []spec.Param {
	if levels < 1 {
		return nil
	}
	// Build from the innermost leaf outward.
	current := []spec.Param{{Name: "leaf", Type: "string"}}
	for i := levels - 1; i >= 0; i-- {
		fields := append([]spec.Param{}, current...)
		fields = append([]spec.Param{{
			Name: "sibling" + strconv.Itoa(i),
			Type: "string",
		}}, fields...)
		current = []spec.Param{{
			Name:   "level" + strconv.Itoa(i) + "Obj",
			Type:   "object",
			Fields: fields,
		}}
	}
	return current
}

// TestBodyMap_DepthCap_EmitsBoundaryObject verifies that body-map emission
// stops expanding nested objects at maxBodyFlagDepth without dropping the
// remaining subtree. The boundary object is accepted as validated JSON.
func TestBodyMap_DepthCap_EmitsBoundaryObject(t *testing.T) {
	t.Parallel()
	got := bodyMap(deepBodyFixture(6), "\t")

	// The depth-2 sibling and the depth-2 nested map block should both
	// appear (the cap allows three levels: 0, 1, 2).
	if !strings.Contains(got, "bodyLevel0ObjLevel1ObjSibling1") {
		t.Errorf("expected depth-2 sibling leaf to emit, got:\n%s", got)
	}
	if !strings.Contains(got, "nestedLevel0ObjLevel1Obj") {
		t.Errorf("expected depth-2 nested map block, got:\n%s", got)
	}
	// The depth-3 object is one JSON flag. Its children must not expand.
	if !strings.Contains(got, "bodyLevel0ObjLevel1ObjLevel2Obj") {
		t.Errorf("depth-boundary object flag must emit, got:\n%s", got)
	}
	if !strings.Contains(got, `nestedLevel0ObjLevel1Obj["level2Obj"] = asMap`) {
		t.Errorf("depth-boundary object must be assigned as parsed JSON, got:\n%s", got)
	}
	if strings.Contains(got, "Sibling2") {
		t.Errorf("children of the depth-boundary object must not expand, got:\n%s", got)
	}
	if strings.Contains(got, "nestedLevel0ObjLevel1ObjLevel2Obj") {
		t.Errorf("depth-boundary object must not create another nested map, got:\n%s", got)
	}
	if strings.Contains(got, "Level3Obj") || strings.Contains(got, "Leaf") {
		t.Errorf("anything below depth-2 must be omitted, got:\n%s", got)
	}
}

func TestBodyMap_DepthCap_ValidatesRequiredBoundaryFields(t *testing.T) {
	t.Parallel()
	body := deepBodyFixture(5)
	boundary := &body[0].Fields[1].Fields[1]
	boundary.Fields[0].Required = true
	boundary.Fields[1].Fields[0].Required = true

	got := bodyMap(body, "\t")
	for _, want := range []string{
		`missing required field \"sibling2\"`,
		`asMap["level3Obj"]`,
		`missing required field \"level3Obj.sibling3\"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("required boundary JSON validation must contain %q, got:\n%s", want, got)
		}
	}
}

// TestBodyVarDecls_DepthCap pins the var-declaration set for a deep body.
// Expanded leaves and the depth-boundary object each get a variable.
func TestBodyVarDecls_DepthCap(t *testing.T) {
	t.Parallel()
	got := bodyVarDecls(spec.Endpoint{Body: deepBodyFixture(6)})
	for _, want := range []string{
		"\n\tvar bodyLevel0ObjSibling0 string",
		"\n\tvar bodyLevel0ObjLevel1ObjSibling1 string",
		"\n\tvar bodyLevel0ObjLevel1ObjLevel2Obj string",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("expected within-cap var decl %q, got:\n%s", want, got)
		}
	}
	for _, banned := range []string{
		"bodyLevel0ObjLevel1ObjLevel2ObjSibling2",
		"bodyLevel0ObjLevel1ObjLevel2ObjLevel3Obj",
	} {
		if strings.Contains(got, banned) {
			t.Errorf("depth-capped identifier %q must not emit, got:\n%s", banned, got)
		}
	}
}

// TestBodyFlagRegs_DepthCap pins the JSON-object registration at the cap.
func TestBodyFlagRegs_DepthCap(t *testing.T) {
	t.Parallel()
	got := bodyFlagRegs(spec.Endpoint{Body: deepBodyFixture(6)})
	if !strings.Contains(got, `"level0-obj-level1-obj-sibling1"`) {
		t.Errorf("expected depth-2 flag registration, got:\n%s", got)
	}
	if !strings.Contains(got, `"level0-obj-level1-obj-level2-obj"`) {
		t.Errorf("expected depth-boundary object flag registration, got:\n%s", got)
	}
	if strings.Contains(got, "sibling2") {
		t.Errorf("depth-3 flag must be truncated, got:\n%s", got)
	}
}

// TestBodyMap_DepthCap_ShallowUnchanged ensures specs that fit inside
// the cap (2 levels of nesting) emit identical output to today: no
// truncation, every leaf reachable.
func TestBodyMap_DepthCap_ShallowUnchanged(t *testing.T) {
	t.Parallel()
	got := bodyMap(deepBodyFixture(2), "\t")
	for _, want := range []string{
		"bodyLevel0ObjSibling0",
		"bodyLevel0ObjLevel1ObjSibling1",
		"bodyLevel0ObjLevel1ObjLeaf",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("2-level fixture must emit %q with no truncation, got:\n%s", want, got)
		}
	}
}

// TestBodyMap_DepthCap_Boundary pins the exact depth at which the cap
// fires. The depth-2 object must be emitted as JSON, while its children
// remain unexpanded. A regression that toggled `>` vs `>=` flips this.
func TestBodyMap_DepthCap_Boundary(t *testing.T) {
	t.Parallel()
	got := bodyMap(deepBodyFixture(maxBodyFlagDepth), "\t")
	if !strings.Contains(got, "bodyLevel0ObjSibling0") {
		t.Errorf("depth-1 sibling must emit at the boundary fixture, got:\n%s", got)
	}
	if !strings.Contains(got, "bodyLevel0ObjLevel1ObjSibling1") {
		t.Errorf("depth-2 sibling must emit at the boundary fixture, got:\n%s", got)
	}
	if !strings.Contains(got, "bodyLevel0ObjLevel1ObjLevel2Obj") {
		t.Errorf("depth-boundary object must emit, got:\n%s", got)
	}
	if strings.Contains(got, "Sibling2") || strings.Contains(got, "Leaf") {
		t.Errorf("boundary fixture must not emit depth-3 leaves, got:\n%s", got)
	}
}

func TestBodyRequiredChecks_UnsatisfiableEnumIsNotRequiredInput(t *testing.T) {
	t.Parallel()

	ep := spec.Endpoint{
		Method: "POST",
		Body: []spec.Param{
			{Name: "note", Type: "string"},
			{Name: "disjoint", Type: "string", EnumUnsatisfiable: true},
			{
				Name: "options",
				Type: "object",
				Fields: []spec.Param{
					{Name: "tone", Type: "string", EnumUnsatisfiable: true},
				},
			},
		},
	}
	got := bodyRequiredChecks(ep, "\t")
	require.Contains(t, got, `cmd.Flags().Changed("disjoint")`)
	require.Contains(t, got, `cmd.Flags().Changed("options-tone")`)
	require.Contains(t, got, "schema permits no value")
	require.NotContains(t, got, "required flag")
	require.Empty(t, strings.TrimSpace(bodyRequiredPresenceChecks(ep, "\t")))
	require.False(t, endpointHasRequiredInput(ep))
}

// TestBodyRequiredChecks_DepthCap requires an object at the depth boundary
// as one unit instead of losing requirements inside an omitted subtree.
func TestBodyRequiredChecks_DepthCap(t *testing.T) {
	t.Parallel()
	body := deepBodyFixture(6)
	boundary := &body[0].Fields[1].Fields[1]
	boundary.Required = true

	got := bodyRequiredChecks(spec.Endpoint{Body: body}, "\t\t\t")
	if !strings.Contains(got, `cmd.Flags().Changed("level0-obj-level1-obj-level2-obj")`) {
		t.Errorf("required boundary object check must emit, got:\n%s", got)
	}
	if strings.Contains(got, "sibling2") {
		t.Errorf("children inside the boundary JSON object must not emit checks, got:\n%s", got)
	}
}

func TestBodyMap_SuppliedOptionalObjectDecodesJSONStringDefault(t *testing.T) {
	t.Parallel()
	got := bodyMap([]spec.Param{{
		Name: "settings",
		Type: "object",
		Fields: []spec.Param{
			{Name: "mode", Type: "string"},
			{Name: "layout", Type: "string", Format: "json", Required: true, Default: `{"kind":"box"}`},
		},
	}}, "\t")
	require.Contains(t, got, "var parsedSettingsLayout any\n")
	require.Contains(t, got, `json.Unmarshal([]byte(bodySettingsLayout), &parsedSettingsLayout)`)
	require.Contains(t, got, `nestedSettings["layout"] = parsedSettingsLayout`)
	require.NotContains(t, got, `nestedSettings["layout"] = bodySettingsLayout`)
	require.Contains(t, got, `cmd.Flags().Changed("settings-layout")`)
	require.NotContains(t, got, `bodySettingsLayout != ""`)
}

func TestBodyMap_SuppliedOptionalObjectDecodesJSONOrScalarDefault(t *testing.T) {
	t.Parallel()
	got := bodyMap([]spec.Param{{
		Name: "settings",
		Type: "object",
		Fields: []spec.Param{
			{Name: "mode", Type: "string"},
			{Name: "layout", Type: "string", Format: "json_or_scalar", Required: true, Default: `{"kind":"box"}`},
		},
	}}, "\t")
	require.Contains(t, got, "if looksLikeJSONComposite(bodySettingsLayout) {")
	require.Contains(t, got, `nestedSettings["layout"] = parsedSettingsLayout`)
	require.Contains(t, got, `nestedSettings["layout"] = bodySettingsLayout`)
	require.NotRegexp(t, `(?m)^[ \t]*if \(cmd\.Flags\(\)\.Changed\("settings-layout"\) \|\| bodySettingsLayout != ""\) \{`, got)
}

func TestBodyMap_SuppliedOptionalObjectKeepsEncodedJSONString(t *testing.T) {
	t.Parallel()
	got := bodyMap([]spec.Param{{
		Name: "settings",
		Type: "object",
		Fields: []spec.Param{
			{Name: "mode", Type: "string"},
			{Name: "payload", Type: "string", Format: "json-string", Required: true, Default: `{"kind":"box"}`},
		},
	}}, "\t")
	require.Contains(t, got, `nestedSettings["payload"] = bodySettingsPayload`)
	require.NotContains(t, got, "parsedSettingsPayload")
}

func TestBodyMap_OptionalObjectOmitsRequiredChildDefaultUntilSupplied(t *testing.T) {
	t.Parallel()
	got := bodyMap([]spec.Param{{
		Name: "settings",
		Type: "object",
		Fields: []spec.Param{
			{Name: "mode", Type: "string", Default: "compact", ServerDefault: true},
			{Name: "kind", Type: "string", Required: true, Default: "box"},
		},
	}}, "\t")
	want := "\t{\n" +
		"\t\tif (cmd.Flags().Changed(\"settings-mode\") || bodySettingsMode != \"\") || cmd.Flags().Changed(\"settings-kind\") {\n" +
		"\t\t\tnestedSettings := map[string]any{}\n" +
		"\t\t\tif (cmd.Flags().Changed(\"settings-mode\") || bodySettingsMode != \"\") {\n" +
		"\t\t\t\tnestedSettings[\"mode\"] = bodySettingsMode\n" +
		"\t\t\t}\n" +
		"\t\t\tnestedSettings[\"kind\"] = bodySettingsKind\n" +
		"\t\t\tbody[\"settings\"] = nestedSettings\n" +
		"\t\t}\n" +
		"\t}\n"
	require.Equal(t, want, got)
}

func TestBodyMap_RequiredObjectStillSendsRequiredChildDefault(t *testing.T) {
	t.Parallel()
	got := bodyMap([]spec.Param{{
		Name:     "settings",
		Type:     "object",
		Required: true,
		Fields: []spec.Param{
			{Name: "kind", Type: "string", Required: true, Default: "box"},
		},
	}}, "\t")
	require.Contains(t, got, `bodySettingsKind != ""`)
	require.Contains(t, got, `if len(nestedSettings) > 0 {`)
	require.NotContains(t, got, `cmd.Flags().Changed("settings-kind") {`)
}

func TestBodyMap_RequiredNestedObjectDefaultFollowsOptionalAncestor(t *testing.T) {
	t.Parallel()
	got := bodyMap([]spec.Param{{
		Name: "settings",
		Type: "object",
		Fields: []spec.Param{
			{Name: "mode", Type: "string"},
			{
				Name:     "config",
				Type:     "object",
				Required: true,
				Fields: []spec.Param{
					{Name: "kind", Type: "string", Required: true, Default: "box"},
				},
			},
		},
	}}, "\t")
	require.Contains(t, got, `cmd.Flags().Changed("settings-config-kind")`)
	require.NotContains(t, got, `bodySettingsConfigKind != ""`)
	require.Contains(t, got, `nestedSettingsConfig["kind"] = bodySettingsConfigKind`)
	require.Contains(t, got, `nestedSettings["config"] = nestedSettingsConfig`)
}

func TestBodyMap_TwoEmptyContainerDefaultsUseSeparateBlocks(t *testing.T) {
	t.Parallel()
	got := bodyMap([]spec.Param{{
		Name: "settings",
		Type: "object",
		Fields: []spec.Param{
			{Name: "name", Type: "string", Required: true},
			{Name: "tags", Type: "array", Default: []any{}},
			{Name: "labels", Type: "array", Default: []any{}},
			{Name: "meta", Type: "object", Default: map[string]any{}},
			{Name: "extra", Type: "object", Default: map[string]any{}},
		},
	}}, "\t")
	require.Equal(t, 2, strings.Count(got, "asArray, ok :="))
	require.Equal(t, 2, strings.Count(got, "asMap, ok :="))
	require.Contains(t, got, "{\n\t\t\t\tvar parsedSettingsTags any\n")
	require.Contains(t, got, "{\n\t\t\t\tvar parsedSettingsLabels any\n")
	require.Contains(t, got, "{\n\t\t\t\tvar parsedSettingsMeta any\n")
	require.Contains(t, got, "{\n\t\t\t\tvar parsedSettingsExtra any\n")
}

func TestBodyMap_OptionalObjectEmptyContainerDoesNotForceParent(t *testing.T) {
	t.Parallel()
	got := bodyMap([]spec.Param{{
		Name: "settings",
		Type: "object",
		Fields: []spec.Param{
			{Name: "name", Type: "string", Required: true},
			{Name: "tags", Type: "array", Default: []any{}},
		},
	}}, "\t")
	require.Contains(t, got, `if (cmd.Flags().Changed("settings-name") || bodySettingsName != "") || cmd.Flags().Changed("settings-tags") {`)
	require.NotContains(t, got, `bodySettingsTags != ""`)
	require.Contains(t, got, `nestedSettings["tags"] = asArray`)
	require.Contains(t, got, `body["settings"] = nestedSettings`)
}

func TestBodyMap_RequiredObjectStillSendsEmptyContainerDefault(t *testing.T) {
	t.Parallel()
	got := bodyMap([]spec.Param{{
		Name:     "filters",
		Type:     "object",
		Required: true,
		Fields: []spec.Param{
			{Name: "tags", Type: "array", Default: []any{}},
		},
	}}, "\t")
	require.Contains(t, got, `bodyFiltersTags != ""`)
	require.Contains(t, got, `nestedFilters["tags"] = asArray`)
	require.Contains(t, got, `body["filters"] = nestedFilters`)
	require.Contains(t, got, `if len(nestedFilters) > 0 {`)
}

func TestBodyRequiredChecks_EmptyContainerDefaultDoesNotForceOptionalObject(t *testing.T) {
	t.Parallel()
	got := bodyRequiredChecks(spec.Endpoint{Body: []spec.Param{{
		Name: "settings",
		Type: "object",
		Fields: []spec.Param{
			{Name: "name", Type: "string", Required: true},
			{Name: "tags", Type: "array", Default: []any{}},
		},
	}}}, "\t\t\t")
	require.Contains(t, got, `if (cmd.Flags().Changed("settings-name") || bodySettingsName != "") || cmd.Flags().Changed("settings-tags") {`)
	require.NotContains(t, got, `bodySettingsTags != ""`)
	require.Contains(t, got, `bodySettingsName == ""`)
}

func TestBodyRequiredChecks_RequiredDefaultDoesNotForceOptionalObject(t *testing.T) {
	t.Parallel()
	got := bodyRequiredChecks(spec.Endpoint{Body: []spec.Param{{
		Name: "settings",
		Type: "object",
		Fields: []spec.Param{
			{Name: "name", Type: "string", Required: true},
			{Name: "kind", Type: "string", Required: true, Default: "box"},
		},
	}}}, "\t\t\t")
	require.Contains(t, got, `if (cmd.Flags().Changed("settings-name") || bodySettingsName != "") || cmd.Flags().Changed("settings-kind") {`)
	require.NotContains(t, got, `bodySettingsKind != ""`)
	require.Contains(t, got, `bodySettingsName == ""`)
}

func TestMCPBodyBindings_JSONStringDefaultStaysDecodedObject(t *testing.T) {
	t.Parallel()
	bindings := mcpParamBindings(spec.Endpoint{Body: []spec.Param{{
		Name: "settings",
		Type: "object",
		Fields: []spec.Param{
			{Name: "mode", Type: "string"},
			{Name: "layout", Type: "string", Format: "json", Required: true, Default: `{"kind":"box"}`},
			{Name: "engine", Type: "string", Format: "json_or_scalar", Required: true, Default: `{"kind":"box"}`},
			{Name: "label", Type: "string", Format: "json_or_scalar", Required: true, Default: "box"},
			{Name: "payload", Type: "string", Format: "json-string", Required: true, Default: `{"kind":"box"}`},
		},
	}}}, "/items")
	byName := map[string]mcpParamBinding{}
	for _, binding := range bindings {
		byName[binding.PublicName] = binding
	}
	require.Equal(t, `{"kind":"box"}`, byName["settings-layout"].Default)
	require.Equal(t, `{"kind":"box"}`, byName["settings-engine"].Default)
	require.Equal(t, `"box"`, byName["settings-label"].Default)
	require.Equal(t, `"{\"kind\":\"box\"}"`, byName["settings-payload"].Default)
}

func TestMCPBodyBindings_RequiredChildDefaultFollowsOptionalParent(t *testing.T) {
	t.Parallel()
	bindings := mcpParamBindings(spec.Endpoint{Body: []spec.Param{{
		Name: "settings",
		Type: "object",
		Fields: []spec.Param{
			{Name: "mode", Type: "string", Default: "compact", ServerDefault: true},
			{Name: "kind", Type: "string", Required: true, Default: "box"},
			{Name: "count", Type: "integer", Required: true, Default: 0},
		},
	}}}, "/items")
	byName := map[string]mcpParamBinding{}
	for _, binding := range bindings {
		byName[binding.PublicName] = binding
	}
	require.Empty(t, byName["settings-mode"].Default)
	require.Empty(t, byName["settings-mode"].DefaultScope)
	require.Equal(t, `"box"`, byName["settings-kind"].Default)
	require.Equal(t, []string{"settings"}, byName["settings-kind"].DefaultScope)
	require.Equal(t, []string{"settings", "kind"}, byName["settings-kind"].BodyPath)
	require.Equal(t, "0", byName["settings-count"].Default)
	require.Equal(t, []string{"settings"}, byName["settings-count"].DefaultScope)
}

func TestMCPBodyBindings_RequiredGrandchildUsesNearestOptionalAncestor(t *testing.T) {
	t.Parallel()
	bindings := mcpParamBindings(spec.Endpoint{Body: []spec.Param{{
		Name: "settings",
		Type: "object",
		Fields: []spec.Param{
			{
				Name:     "config",
				Type:     "object",
				Required: true,
				Fields: []spec.Param{
					{Name: "kind", Type: "string", Required: true, Default: "box"},
				},
			},
			{
				Name: "meta",
				Type: "object",
				Fields: []spec.Param{
					{Name: "tag", Type: "string", Required: true, Default: "t"},
				},
			},
		},
	}}}, "/items")
	byName := map[string]mcpParamBinding{}
	for _, binding := range bindings {
		byName[binding.PublicName] = binding
	}
	require.Equal(t, []string{"settings"}, byName["settings-config-kind"].DefaultScope)
	require.Equal(t, []string{"settings", "config", "kind"}, byName["settings-config-kind"].BodyPath)
	require.Equal(t, []string{"settings", "meta"}, byName["settings-meta-tag"].DefaultScope)
	require.Equal(t, []string{"settings", "meta", "tag"}, byName["settings-meta-tag"].BodyPath)
}

func TestMCPBodyBindings_RequiredParentDoesNotScopeChildDefault(t *testing.T) {
	t.Parallel()
	bindings := mcpParamBindings(spec.Endpoint{Body: []spec.Param{{
		Name:     "settings",
		Type:     "object",
		Required: true,
		Fields: []spec.Param{
			{Name: "kind", Type: "string", Required: true, Default: "box"},
		},
	}}}, "/items")
	require.Len(t, bindings, 1)
	require.Empty(t, bindings[0].Default)
	require.Empty(t, bindings[0].DefaultScope)
}

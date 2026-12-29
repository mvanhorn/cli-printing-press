package generator

import (
	"sort"
	"strings"

	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/mvanhorn/cli-printing-press/v4/internal/profiler"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
)

type TableDef struct {
	// Name is the snake_cased SQL/Go identifier (table DDL, Pascal-derived
	// method names). Resource is the original spec key used by callers that
	// dispatch on the runtime resource string, which preserves spec casing.
	Name         string
	Resource     string
	Columns      []ColumnDef
	Indexes      []IndexDef
	FTS5         bool
	FTS5Fields   []string
	FTS5Triggers bool

	// ParentKeyColumn is set for dependent resource tables whose rows carry
	// parent context. Store upserts use it to keep one row per child-parent
	// pair instead of collapsing many-to-many relations onto the child id.
	ParentKeyColumn string

	JSONOnlyFallback    bool
	OriginalColumnCount int

	// Fingerprint storage is only for typed responses with no identity
	// field. Unflagged resources still fail ExtractResourceID as today.
	ParameterKeyed bool
}

type ColumnDef struct {
	Name       string
	Type       string
	PrimaryKey bool
	NotNull    bool
	// Generated marks a SQLite generated column. Writers must omit it from
	// INSERT/UPDATE; the engine computes it from other columns on read.
	Generated bool
}

const (
	storeBareIDColumn = "bare_id"
	// VIRTUAL so existing databases can ADD COLUMN on open. SQLite rejects
	// ALTER TABLE ADD of a STORED generated column; the matching index
	// materializes the value for lookups.
	storeBareIDType = `TEXT GENERATED ALWAYS AS (substr(id, 1, coalesce(nullif(instr(id, char(0)), 0) - 1, length(id)))) VIRTUAL`
)

type IndexDef struct {
	Name      string
	TableName string
	Columns   string
	Unique    bool
}

// baseTableColumns are the three columns every domain table starts with.
// Used both as the initial column set and as the "already emitted" guard
// when extending the table with response-derived columns.
var baseTableColumns = []ColumnDef{
	{Name: "id", Type: "TEXT", PrimaryKey: true},
	{Name: "data", Type: "JSON", NotNull: true},
	{Name: "synced_at", Type: "DATETIME DEFAULT CURRENT_TIMESTAMP"},
}

// SQLite defaults to SQLITE_MAX_COLUMN=2000. Keep typed domain tables below
// that hard limit with room for generator-added columns and future schema drift.
const maxStoreDomainTableColumns = 1500

// frameworkStoreObjectNames owns SQLite schema names that domain projections
// must not reuse. A collision is routed through the generic resources table so
// the API resource remains syncable without colliding with framework tables or
// indexes.
var frameworkStoreObjectNames = map[string]struct{}{
	"resources":             {},
	"resources_fts":         {},
	"resources_fts_data":    {},
	"resources_fts_idx":     {},
	"resources_fts_content": {},
	"resources_fts_docsize": {},
	"resources_fts_config":  {},
	"resources_v2":          {},
	"sync_state":            {},
	"idx_resources_type":    {},
	"idx_resources_synced":  {},
}

var learnStoreObjectNames = map[string]struct{}{
	"search_learnings":               {},
	"entity_lookups":                 {},
	"search_patterns":                {},
	"learning_playbooks":             {},
	"learn_candidates":               {},
	"learn_events":                   {},
	"learn_derive_offset":            {},
	"learn_recall_misses":            {},
	"idx_learn_query":                {},
	"idx_learn_unique":               {},
	"idx_entity_lookup_canonical":    {},
	"idx_entity_lookup_kind":         {},
	"idx_patterns_query_template":    {},
	"idx_patterns_unique":            {},
	"idx_playbooks_source":           {},
	"idx_playbooks_last_observed_at": {},
	"idx_learn_candidates_status":    {},
	"idx_learn_candidates_family":    {},
	"idx_learn_events_event_ts":      {},
}

// BuildSchema generates domain-specific table definitions from the API spec.
// High-gravity entities (many endpoints, text fields, temporal fields) get
// full column extraction. Low-gravity entities get simple id+data tables.
func BuildSchema(s *spec.APISpec) []TableDef {
	var tables []TableDef

	// Iterate resources in sorted order so generated output is deterministic
	// across runs and platforms — Go map iteration is randomized, and the
	// emitted switch statements in sync.go would otherwise drift between
	// generations and break golden verification.
	resourceNames := make([]string, 0, len(s.Resources))
	for name := range s.Resources {
		resourceNames = append(resourceNames, name)
	}
	sort.Strings(resourceNames)

	// Sharded names must agree with the profiler; both call SubResourceShardedNames.
	subResourceShards := spec.SubResourceShardedNames(s)

	for _, name := range resourceNames {
		resource := s.Resources[name]
		fields := collectResponseFields(s, resource)
		gravity := computeDataGravity(resource, fields)
		tableName := toSnakeCase(name)

		table := TableDef{
			Name:           tableName,
			Resource:       name,
			Columns:        append([]ColumnDef(nil), baseTableColumns...),
			ParameterKeyed: resourceIsParameterKeyed(name, resource, fields),
		}

		if gravity >= 2 {
			seenColumns := map[string]bool{}
			for _, c := range baseTableColumns {
				seenColumns[c.Name] = true
			}
			seenIndexes := map[string]bool{}
			for _, f := range fields {
				colName := toSnakeCase(f.Name)
				if isScalarTypeField(f) && !seenColumns[colName] {
					seenColumns[colName] = true
					table.Columns = append(table.Columns, ColumnDef{
						Name: colName,
						Type: sqliteType(f.Type, f.Format),
					})
				}
				if strings.HasSuffix(strings.ToLower(f.Name), "_id") {
					idxName := "idx_" + tableName + "_" + colName
					if !seenIndexes[idxName] {
						seenIndexes[idxName] = true
						table.Indexes = append(table.Indexes, IndexDef{
							Name:      idxName,
							TableName: tableName,
							Columns:   colName,
						})
					}
				}
			}
			for _, temporal := range []string{"created_at", "updated_at"} {
				if hasTypeField(fields, temporal) {
					table.Indexes = append(table.Indexes, IndexDef{
						Name:      "idx_" + tableName + "_" + temporal,
						TableName: tableName,
						Columns:   temporal,
					})
				}
			}
			if len(table.Columns) > maxStoreDomainTableColumns {
				table.JSONOnlyFallback = true
				table.OriginalColumnCount = len(table.Columns)
				table.Columns = append([]ColumnDef(nil), baseTableColumns...)
				table.Indexes = nil
				table.FTS5 = false
				table.FTS5Fields = nil
				table.FTS5Triggers = false
			}
		}

		textFields := collectTextFieldNamesFromFields(fields)
		if len(textFields) >= 2 && gravity >= 2 && !table.JSONOnlyFallback {
			table.FTS5 = true
			table.FTS5Fields = textFields
			// Only use content-sync triggers when ALL FTS fields are
			// actual extracted columns on the table. Otherwise the
			// triggers reference non-existent columns and fail.
			table.FTS5Triggers = true
		}

		tables = append(tables, table)

		// Same determinism concern as the outer loop: sub-resources from the
		// same parent need a stable ordering in generated output.
		subNames := make([]string, 0, len(resource.SubResources))
		for sn := range resource.SubResources {
			subNames = append(subNames, sn)
		}
		sort.Strings(subNames)
		for _, subName := range subNames {
			subResource := resource.SubResources[subName]
			// effectiveName is sharded only when the leaf collides; bare
			// otherwise keeps existing CLIs byte-identical.
			effectiveName := subName
			if subResourceShards.IsSharded(subName) {
				effectiveName = spec.ShardedSubResourceTableName(name, subName)
			}
			subTable := buildSubResourceTable(effectiveName, subResource, tableName)
			subTable.ParameterKeyed = resourceIsParameterKeyed(effectiveName, subResource, collectResponseFields(s, subResource))
			tables = append(tables, subTable)
		}
	}

	// Defensive dedup. Sharding handles the common collisions, but a spec
	// author naming a top-level resource the same thing the shard synthesizes
	// (e.g. top-level "gists_commits" plus a multi-parent "commits" under
	// "gists") would otherwise emit two CREATE TABLE statements and two
	// duplicate Upsert<X>Tx methods, breaking the build on regen. Top-level
	// tables are appended before sub-resource tables, so on a Name collision
	// the kept entry carries the top-level Resource (raw spec key) rather
	// than the sub-resource's snake-cased form.
	seen := make(map[string]bool)
	deduped := make([]TableDef, 0, len(tables))
	for _, t := range tables {
		if !seen[t.Name] {
			seen[t.Name] = true
			deduped = append(deduped, t)
		}
	}
	tables = deduped
	routeReservedStoreTablesToGenericOnly(tables, reservedStoreObjectNames(s))

	tables = append(tables, TableDef{
		Name:     "sync_state",
		Resource: "sync_state",
		Columns: []ColumnDef{
			{Name: "resource_type", Type: "TEXT", PrimaryKey: true},
			{Name: "last_cursor", Type: "TEXT"},
			{Name: "last_synced_at", Type: "DATETIME"},
			{Name: "total_count", Type: "INTEGER DEFAULT 0"},
		},
	})

	return tables
}

func resourceIsParameterKeyed(name string, resource spec.Resource, fields []spec.TypeField) bool {
	if strings.TrimSpace(resource.IDField) != "" {
		return false
	}
	for _, endpoint := range resource.Endpoints {
		if spec.EffectiveIDField(resource, endpoint) != "" {
			return false
		}
	}
	if len(fields) == 0 {
		return false
	}
	return !responseFieldsHaveStoreIdentity(name, fields)
}

func responseFieldsHaveStoreIdentity(resourceName string, fields []spec.TypeField) bool {
	names := make(map[string]struct{}, len(fields)*2)
	for _, field := range fields {
		names[strings.ToLower(strings.TrimSpace(field.Name))] = struct{}{}
		names[strings.ToLower(toSnakeCase(field.Name))] = struct{}{}
	}
	for _, key := range []string{"id", "gid", "sid", "uid", "uuid", "guid", "api_id", "name", "slug", "key", "code"} {
		if _, ok := names[key]; ok {
			return true
		}
	}
	base := strings.ToLower(toSnakeCase(strings.TrimSpace(resourceName)))
	bases := []string{base}
	if strings.HasSuffix(base, "ies") && len(base) > 3 {
		bases = append(bases, base[:len(base)-3]+"y")
	} else if strings.HasSuffix(base, "s") && len(base) > 1 {
		bases = append(bases, strings.TrimSuffix(base, "s"))
	}
	for _, stem := range bases {
		for _, suffix := range []string{"_id", "_code", "_key", "_slug"} {
			if _, ok := names[stem+suffix]; ok {
				return true
			}
		}
	}
	return false
}

func reservedStoreObjectNames(s *spec.APISpec) map[string]struct{} {
	names := make(map[string]struct{}, len(frameworkStoreObjectNames)+len(learnStoreObjectNames)+5)
	for name := range frameworkStoreObjectNames {
		names[name] = struct{}{}
	}
	for name := range learnStoreObjectNames {
		names[name] = struct{}{}
	}
	prefix := naming.Snake(s.Name)
	for _, suffix := range []string{
		"_stream_frames",
		"_stream_metadata",
		"_rebase_log",
		"_stream_metadata_status",
		"_rebase_log_created",
	} {
		names[prefix+suffix] = struct{}{}
	}
	return names
}

func routeReservedStoreTablesToGenericOnly(tables []TableDef, reserved map[string]struct{}) {
	for i := range tables {
		if _, collision := reserved[tables[i].Name]; !collision {
			continue
		}
		tables[i].Columns = append([]ColumnDef(nil), baseTableColumns...)
		tables[i].Indexes = nil
		tables[i].FTS5 = false
		tables[i].FTS5Fields = nil
		tables[i].FTS5Triggers = false
		tables[i].JSONOnlyFallback = false
		tables[i].OriginalColumnCount = 0
	}
}

// computeDataGravity scores 0-12 based on endpoint count, response field
// count, text fields, temporal fields, and FK references. Caller passes
// the resolved response fields (collectResponseFields) so the function
// doesn't re-walk the spec; gravity scoring uses the same response shape
// the rest of BuildSchema relies on.
func computeDataGravity(r spec.Resource, fields []spec.TypeField) int {
	score := 0

	epCount := len(r.Endpoints)
	if epCount >= 4 {
		score += 4
	} else {
		score += epCount
	}

	if len(fields) >= 10 {
		score += 2
	} else if len(fields) >= 5 {
		score += 1
	}

	textFields := collectTextFieldNamesFromFields(fields)
	if len(textFields) >= 3 {
		score += 2
	} else if len(textFields) >= 1 {
		score += 1
	}

	temporalCount := 0
	fkCount := 0
	for _, f := range fields {
		lower := strings.ToLower(f.Name)
		if strings.HasSuffix(lower, "_at") || strings.Contains(lower, "date") || f.Format == "date-time" {
			temporalCount++
		}
		if strings.HasSuffix(lower, "_id") {
			fkCount++
		}
	}
	if temporalCount >= 2 {
		score += 2
	} else if temporalCount >= 1 {
		score += 1
	}
	if fkCount >= 2 {
		score += 2
	} else if fkCount >= 1 {
		score += 1
	}

	if score > 12 {
		score = 12
	}
	return score
}

// collectResponseFields gathers per-item response fields for a resource's
// endpoints, resolved via s.Types[endpoint.Response.Item]. Fields are
// returned in the order they appear in the response type, deduplicated
// across endpoints (list and detail share an item shape).
//
// Why response Types and not request Params/Body: query/path/body fields
// are inputs sent to the API; sync stores what the API returns. Sourcing
// columns from request-side fields means sync can never populate them.
// When the response type is not registered in s.Types the resource yields
// no fields and the caller leaves the table at id/data/synced_at —
// falling back to request fields would re-emit columns sync can't fill.
//
// GET endpoints are walked first; non-GET (POST/PUT/PATCH) endpoints are
// walked only if no GET endpoint contributed any fields. This handles
// write-only resources (event-emit, webhook ingestion) whose POST/PUT
// response is the canonical record shape, without letting wrapper-shaped
// create-responses pollute typed columns when a GET endpoint exists.
//
// On dedup, an entry without a Format hint is upgraded if a later
// endpoint declares the same field with a non-empty Format. Otherwise
// list-vs-detail Format drift could downgrade a DATETIME column to TEXT
// based on alphabetic endpoint-key order.
func collectResponseFields(s *spec.APISpec, r spec.Resource) []spec.TypeField {
	endpointKeys := make([]string, 0, len(r.Endpoints))
	for k := range r.Endpoints {
		endpointKeys = append(endpointKeys, k)
	}
	sort.Strings(endpointKeys)

	collect := func(predicate func(method string) bool) []spec.TypeField {
		seenIdx := make(map[string]int)
		var fields []spec.TypeField
		for _, key := range endpointKeys {
			ep := r.Endpoints[key]
			if !predicate(ep.Method) {
				continue
			}
			typeName := ep.Response.Item
			if typeName == "" {
				continue
			}
			typeDef, ok := s.Types[typeName]
			if !ok {
				continue
			}
			for _, f := range typeDef.Fields {
				if existing, ok := seenIdx[f.Name]; ok {
					if fields[existing].Format == "" && f.Format != "" {
						fields[existing].Format = f.Format
					}
					continue
				}
				seenIdx[f.Name] = len(fields)
				fields = append(fields, f)
			}
		}
		return fields
	}

	if got := collect(func(m string) bool { return m == "GET" }); len(got) > 0 {
		return got
	}
	return collect(func(m string) bool { return m != "GET" })
}

// isScalarTypeField returns true for string/int/bool/number TypeFields
// (not objects/arrays).
func isScalarTypeField(f spec.TypeField) bool {
	switch strings.ToLower(f.Type) {
	case "string", "integer", "int", "boolean", "bool", "number", "float":
		return true
	default:
		return false
	}
}

// sqliteType maps spec types to SQLite column types.
func sqliteType(goType, format string) string {
	switch strings.ToLower(goType) {
	case "integer", "int":
		return "INTEGER"
	case "number", "float":
		return "REAL"
	case "boolean", "bool":
		return "INTEGER"
	case "string":
		if format == "date-time" || format == "date" {
			return "DATETIME"
		}
		return "TEXT"
	default:
		return "TEXT"
	}
}

// textFieldKeywords flags response field names that should feed the FTS5
// index. Defined at package scope so callers don't reallocate per call.
var textFieldKeywords = map[string]bool{
	"title": true, "name": true, "description": true,
	"body": true, "content": true, "summary": true, "subject": true,
	"text": true, "message": true, "comment": true, "note": true,
	"notes": true, "tag": true, "tags": true, "label": true, "labels": true,
	"category": true, "categories": true, "metadata": true,
}

// collectTextFieldNamesFromFields picks searchable scalar string fields
// out of an already-resolved response field list. Keeps the FTS index
// pinned to fields sync actually stores — request-side filter knobs like
// `tags` or `labels` never appear here because they aren't in the
// response schema.
func collectTextFieldNamesFromFields(fields []spec.TypeField) []string {
	seen := make(map[string]bool)
	var result []string
	for _, f := range fields {
		lower := strings.ToLower(f.Name)
		if !textFieldKeywords[lower] || seen[lower] || !isScalarTypeField(f) {
			continue
		}
		seen[lower] = true
		result = append(result, toSnakeCase(f.Name))
	}
	return result
}

// hasTypeField reports whether fields contains an entry whose name matches
// the given snake_cased-or-lowered key.
func hasTypeField(fields []spec.TypeField, name string) bool {
	for _, f := range fields {
		if toSnakeCase(f.Name) == name || strings.ToLower(f.Name) == name {
			return true
		}
	}
	return false
}

// buildSubResourceTable creates a table definition for a sub-resource with
// a foreign key column referencing the parent table. Sub-resources share
// the base id/data/synced_at shape with top-level tables and add a
// parent_id column between id and data.
func buildSubResourceTable(name string, r spec.Resource, parentTable string) TableDef {
	tableName := toSnakeCase(name)
	parentCol := parentFKColumnName(parentTable)

	columns := make([]ColumnDef, 0, len(baseTableColumns)+1)
	columns = append(columns, baseTableColumns[0]) // id
	columns = append(columns, ColumnDef{Name: parentCol, Type: "TEXT", NotNull: true})
	columns = append(columns, baseTableColumns[1:]...) // data, synced_at

	return TableDef{
		Name:            tableName,
		Resource:        tableName,
		Columns:         columns,
		ParentKeyColumn: parentCol,
		Indexes: []IndexDef{
			{
				Name:      "idx_" + tableName + "_" + parentCol,
				TableName: tableName,
				Columns:   parentCol,
			},
		},
	}
}

// safeSQLName returns an identifier that is safe to use in SQLite DDL.
// Always double-quotes the name, escaping any embedded quote. Quoting is
// harmless for non-keyword identifiers and is the only way to safely emit
// SQLite strict-reserved keywords like "add", "to", and "from" in CREATE
// TABLE / CREATE INDEX context, where they otherwise fail at parse time.
// Maintaining a hand-rolled keyword allowlist diverges from SQLite over
// time; quoting unconditionally is the durable contract.
func safeSQLName(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func sqlStringLiteral(s string) string {
	return `'` + strings.ReplaceAll(s, `'`, `''`) + `'`
}

// toSnakeCase aliases spec.ToSnakeCase; shared so profiler/schema agree.
func toSnakeCase(s string) string {
	return spec.ToSnakeCase(s)
}

// Hyphenated parent resource names must produce the same typed FK column
// that dependent sync injects and the store write-through backfill keys on;
// all three derive it from profiler.ParentFKColumnName.
func parentFKColumnName(parentTable string) string {
	return profiler.ParentFKColumnName(parentTable)
}

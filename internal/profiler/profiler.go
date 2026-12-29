package profiler

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/mvanhorn/cli-printing-press/v4/internal/vision"
)

// Tests redirect diagnostics here instead of swapping process-wide stderr,
// which races with other packages under `go test ./...`.
var (
	warnMu     sync.Mutex
	warnWriter io.Writer = os.Stderr
)

func writeProfilerWarning(format string, args ...any) {
	warnMu.Lock()
	w := warnWriter
	warnMu.Unlock()
	fmt.Fprintf(w, format, args...)
}

type DomainArchetype string

const (
	ArchetypeCommunication     DomainArchetype = "communication"
	ArchetypeProjectMgmt       DomainArchetype = "project-management"
	ArchetypePayments          DomainArchetype = "payments"
	ArchetypeInfrastructure    DomainArchetype = "infrastructure"
	ArchetypeContent           DomainArchetype = "content"
	ArchetypeCRM               DomainArchetype = "crm"
	ArchetypeDeveloperPlatform DomainArchetype = "developer-platform"
	ArchetypeGeneric           DomainArchetype = "generic"
)

const (
	ReconcileModeNone       = "none"
	ReconcileModeFlat       = "flat"
	ReconcileModeFlatGlobal = "flat_global"
	ReconcileModePerParent  = "per_parent"
)

const (
	generatorSyncPageSize           = 100
	warningPaginationUndeterminable = "pagination_undeterminable"
)

type DomainSignals struct {
	Archetype        DomainArchetype
	HasAssignees     bool
	HasDueDates      bool
	HasPriority      bool
	HasThreading     bool
	HasTransactions  bool
	HasSubscriptions bool
	HasMedia         bool
	HasTeams         bool
	HasLabels        bool
	HasEstimates     bool
}

// PaginationProfile describes the detected pagination patterns across the API.
type PaginationProfile struct {
	CursorParam     string `json:"cursor_param"`         // most common cursor param name (after, cursor, page_token, offset)
	CursorType      string `json:"cursor_type"`          // most common paginator class (cursor, page_token, offset, page, id_walk); drives runtime iteration strategy
	PageSizeParam   string `json:"page_size_param"`      // most common page size param (limit, per_page, page_size, first)
	SinceParam      string `json:"since_param"`          // temporal filter param (since, updated_after, modified_since)
	SortParam       string `json:"sort_param,omitempty"` // sort parameter used to request ascending last-modified order
	SortValue       string `json:"sort_value,omitempty"` // value that requests ascending last-modified order
	DateRangeParam  string `json:"date_range_param"`     // date-range filter param (dates, date_range, dateRange)
	ItemsKey        string `json:"items_key"`            // response array key (data, results, items, or "" for root array)
	DefaultPageSize int    `json:"default_page_size"`    // detected or default 100
}

// SearchBodyField describes an additional body field needed for POST search endpoints.
type SearchBodyField struct {
	Name     string `json:"name"`
	Type     string `json:"type"`    // string, integer, boolean, array
	Default  any    `json:"default"` // default value from spec, or synthesized from enum
	Required bool   `json:"required"`
}

// SyncBodyField describes a request-body field on a syncable POST list endpoint.
type SyncBodyField struct {
	Name       string
	WireName   string
	Type       string
	Default    any
	HasDefault bool
}

func (f SyncBodyField) BodyWireName() string {
	if f.WireName != "" {
		return f.WireName
	}
	return f.Name
}

// SyncQueryParamDefault pairs a spec-declared query-parameter default with the
// wire key sync must send it under. Endpoint commands bind the same `default:`
// to their cobra flag, so a printed CLI's list command puts it on the wire;
// carrying the pair onto the sync path keeps both surfaces addressing the same
// slice of the API instead of letting the server pick an implicit default.
type SyncQueryParamDefault struct {
	Name  string
	Value string
}

// FieldSelector describes a query param that asks sparse-response APIs to
// include a richer set of response fields during sync.
type FieldSelector struct {
	Name    string
	Default string
}

// DiscriminatorMapping routes one discriminator value to the concrete resource
// whose typed table should receive the item.
type DiscriminatorMapping struct {
	Value    string
	Resource string
}

// DiscriminatorDispatch describes a mixed response payload whose items carry a
// discriminator field such as type/kind/__typename/objectType.
type DiscriminatorDispatch struct {
	Field    string
	Mappings []DiscriminatorMapping
}

// SyncableResource describes a resource that supports list sync (paginated or single-page).
type SyncableResource struct {
	Name   string
	Path   string
	Method string
	Tier   string
	// SkipDefaultSync keeps resources callable via --resources while excluding
	// them from generated "sync all" defaults (auth-flow, untyped IDs, and
	// html/binary/text responses that cannot populate the JSON store).
	SkipDefaultSync bool
	// Heuristic default-sync exclusions still belong in the freshness map.
	// Only a resource-level syncable false opts out of both sync and auto-refresh.
	SkipAutoRefresh bool
	// IDField is the resolved primary-key field name for items returned by the
	// list endpoint, populated from the chosen endpoint's resolved value (in
	// turn populated by the OpenAPI parser's `x-resource-id` extension or the
	// response-schema fallback chain). Empty when no key could be resolved;
	// templates fall back to runtime list scanning.
	IDField string
	// Critical flags this resource as essential — its failure during sync
	// should fail the whole run even under the new (non-strict) exit-code
	// policy. Defaults to false.
	Critical bool

	// SinceParam is the query param sync advances. Empty when the endpoint
	// has no usable incremental lower bound; the sync template then warns
	// and paginates the whole collection.
	SinceParam string
	// SinceParamFormat is the wire shape for SinceParam: OpenAPI date or
	// date-time when the schema says so, otherwise an operator prefix or a
	// zone-named clock time taken from the description.
	SinceParamFormat string

	// SupportsPagination is true when the chosen list endpoint declares a
	// cursor or page-size parameter. The sync template uses this to avoid
	// sending synthetic limit/offset params to strict non-paginated list
	// endpoints.
	SupportsPagination bool
	// Pagination* fields preserve the chosen list endpoint's concrete paging
	// contract so generated sync does not reuse a different resource's default.
	PaginationCursorParam    string
	PaginationCursorType     string
	PaginationNextCursorPath string
	PaginationLimitParam     string
	PaginationPageSize       int
	// PaginationInitialCursor is the offset or page sent on request one when
	// that parameter is required or declares a default. Empty for token
	// cursors and for numeric params the API does not require.
	PaginationInitialCursor string
	// PaginationSort* describe an explicit ascending last-modified ordering
	// that is safe to send alongside an incremental temporal filter.
	PaginationSortParam string
	PaginationSortValue string
	// PaginationSortField is the temporal response field named by
	// PaginationSortValue. It is the only field the generated sync may use for
	// a capped watermark; another recognized timestamp is not an equivalent.
	PaginationSortField string

	// html, binary, and text cannot populate the JSON store, so they are
	// excluded from default sync.
	ResponseFormat string
	// UsesHTMLResponse and HTMLExtract mirror the chosen list endpoint's
	// response_format/html_extract contract so sync can normalize HTML into
	// JSON before passing the body into the JSON page extractor.
	UsesHTMLResponse bool
	HTMLExtract      *spec.HTMLExtract

	// BodyFields names request-body fields on POST list endpoints. Sync uses
	// this to send pagination and user-supplied params in the body for
	// RPC-style list calls.
	BodyFields []SyncBodyField

	// QueryParamDefaults carries the list endpoint's spec-declared query-param
	// defaults so sync seeds the same values the endpoint command's flags
	// bind, with one exception: a status/state filter whose default is `open`
	// is replaced by the spec's all-history enum value (`all`, else `any`)
	// when one exists, or by Endpoint.SyncParams. Without that, a naive sync
	// stores a default-filtered slice and reports success as if the resource
	// were complete.
	QueryParamDefaults []SyncQueryParamDefault

	// Empty after defaults and --param overlays used to 400 and still report
	// refreshed; generated sync and auto-refresh skip instead.
	RequiredQueryParams []string

	// HiddenHistoryDefaults names status/state=open filters that still reach
	// the wire as `open` because the spec has no all-history enum value and
	// no SyncParams overlay. Generated sync warns when such a resource stores
	// 0 rows instead of treating the empty slice as the whole corpus.
	HiddenHistoryDefaults []SyncQueryParamDefault

	// IDWalkFilterParam names the array body field that accepts filter
	// predicates for id-walk POST query pagination.
	IDWalkFilterParam string
	IDWalkLimitParam  string
	IDWalkPageSize    int

	FieldSelector FieldSelector

	// Discriminator routes heterogeneous response items to concrete typed
	// resources before storage. Empty when the endpoint returns a homogeneous
	// resource.
	Discriminator DiscriminatorDispatch

	// QueryEntity is the SQL-query entity name (e.g. "Customer") this resource
	// reads through the shared query endpoint, set only when the API declares a
	// query_sync hint (APISpec.QuerySync) and this resource's list endpoint
	// matches it. Empty for every normal REST resource; the sync template emits
	// the query injection / envelope unwrap / offset paging only for resources
	// that carry it.
	QueryEntity string

	// ReconcileMode classifies how sync can prune this flat resource:
	// "flat" (tenant-scoped partition), "flat_global" (whole table is the
	// partition), or "none".
	ReconcileMode string

	// TenantScopeColumn is the resource's own tenant discriminator column
	// (from x-pp-tenant-scope-column). Drives flat tenant reconcile and, for
	// parent tables, tenant-scoped fan-out. Empty when unannotated.
	TenantScopeColumn string

	// HydratePath is set when this list endpoint returns scalar IDs that must
	// be fetched through an item endpoint before store upsert.
	HydratePath    string
	HydrateIDParam string

	// MembershipField is the boolean membership flag in this resource's own row
	// payload (from x-pp-membership-field, e.g. "is_member"). For parent tables
	// it drives membership-aware dependent fan-out (skip non-member parents).
	// Empty when unannotated.
	MembershipField string
}

// DependentResource describes a child resource that requires iterating a parent
// to sync (e.g., /channels/{channelId}/messages depends on channels).
type DependentResource struct {
	Name           string // child resource name, e.g. "messages"
	ParentResource string // parent resource name, e.g. "channels"
	ParentIDParam  string // path or query param name, e.g. "channel_id" or "roomId"
	Path           string // full path template, e.g. "/channels/{channel_id}/messages"
	Method         string
	Tier           string
	PathParams     []DependentPathParam
	parentPath     string
	parentPathLock bool

	// IDField is the primary-key field name resolved from the spec
	// (x-resource-id extension or the four-tier fallback chain). Empty when
	// no override applies; templates fall back to a generic runtime list.
	// Mirrors SyncableResource.IDField — annotations on a child path-item
	// flow into this field so the override map covers dependent resources
	// too, not just flat resources.
	IDField string

	// Critical signals that a failure of this dependent resource should
	// fail the whole sync run regardless of --strict. Mirrors
	// SyncableResource.Critical so spec authors can mark child paths as
	// load-bearing.
	Critical bool

	// SinceParam mirrors SyncableResource.SinceParam for child paths so
	// the same per-resource temporal-filter gating applies to dependent
	// syncs.
	SinceParam       string
	SinceParamFormat string

	// SupportsPagination mirrors SyncableResource.SupportsPagination for child
	// paths so dependent syncs skip synthetic limit/offset params on endpoints
	// that do not declare page-size pagination.
	SupportsPagination bool
	// Pagination* mirrors SyncableResource for child sync paths.
	PaginationCursorParam    string
	PaginationCursorType     string
	PaginationNextCursorPath string
	PaginationLimitParam     string
	PaginationPageSize       int
	// PaginationInitialCursor mirrors SyncableResource for child sync paths.
	PaginationInitialCursor string

	// ResponseFormat mirrors SyncableResource so dependent fan-out can skip
	// html/binary/text children.
	ResponseFormat string
	// UsesHTMLResponse and HTMLExtract mirror SyncableResource for child sync
	// paths.
	UsesHTMLResponse bool
	HTMLExtract      *spec.HTMLExtract

	// BodyFields mirrors SyncableResource.BodyFields for child sync paths.
	BodyFields []SyncBodyField

	// QueryParamDefaults mirrors SyncableResource.QueryParamDefaults for child
	// sync paths.
	QueryParamDefaults []SyncQueryParamDefault

	// Same skip-when-unfilled contract as the parent list.
	RequiredQueryParams []string

	// HiddenHistoryDefaults mirrors SyncableResource.HiddenHistoryDefaults.
	HiddenHistoryDefaults []SyncQueryParamDefault

	// IDWalkFilterParam mirrors SyncableResource.IDWalkFilterParam.
	IDWalkFilterParam string
	IDWalkLimitParam  string
	IDWalkPageSize    int

	FieldSelector FieldSelector

	// Discriminator routes heterogeneous dependent-resource response items to
	// concrete typed resources before storage.
	Discriminator DiscriminatorDispatch

	// KeyField, when non-empty, names the field to extract from each parent
	// record for substitution into the child path — overriding the default of
	// using the parent's primary key (IDField on the parent's SyncableResource
	// entry). Populated from a spec-declared walker (Endpoint.Walker.KeyField
	// in internal YAML, or the `key_field` key under `x-pp-sync-walker` in
	// OpenAPI). When empty, the existing parent-primary-key flow runs.
	KeyField string

	// Reconciliation metadata (deletion mark-and-sweep). See sync.go.tmpl.
	ReconcileMode        string                // "per_parent" | "none"
	ParentScopeColumn    string                // e.g. "projects_id" (= ParentFKColumnName(ParentResource))
	GenericScopeJSONPath string                // e.g. "$.project" (json path to the parent UUID in the body)
	CascadeJunctions     []CascadeJunctionSpec // filled by the novel-junction seam, not the profiler
}

// CascadeJunctionSpec describes a junction table that must be pruned as part
// of a per-parent reconciliation cascade. Populated by the novel-junction
// registration seam (Task 4), not by the profiler itself.
type CascadeJunctionSpec struct {
	Table    string
	FKColumn string
}

type DependentPathParam struct {
	Param string
	Field string
}

// APIProfile describes the shape of an API and what power-user features it warrants.
type APIProfile struct {
	HighVolume       bool
	NeedsSearch      bool
	HasRealtime      bool
	OfflineValuable  bool
	ComplexResources bool
	HasLifecycles    bool
	HasDependencies  bool
	HasChronological bool
	HasFileOps       bool
	CRUDResources    int
	ListEndpoints    int
	TotalEndpoints   int
	ReadRatio        float64

	SyncableResources      []SyncableResource
	DependentSyncResources []DependentResource
	SearchableFields       map[string][]string

	// SearchEndpointPath is the API path for live search (e.g., "/search", "/users/search").
	// Empty when no search endpoint can be called without an unbound {param}
	// or an invented query parameter.
	SearchEndpointPath string
	// SearchQueryParam is the wire name of the search input (e.g., "q", "query", "filter[query]").
	// Parameterless endpoints keep "q". Empty when SearchEndpointPath is empty.
	SearchQueryParam string
	// SearchEndpointMethod is the HTTP method for the search endpoint (GET or POST).
	SearchEndpointMethod string
	// SearchBodyFields holds additional body fields (beyond the query param) needed for POST
	// search endpoints. Each entry has name, default value, and type. The search template
	// uses these to construct the full POST body at generation time.
	SearchBodyFields []SearchBodyField

	Domain     DomainSignals
	Pagination PaginationProfile
}

func Profile(s *spec.APISpec) *APIProfile {
	if s == nil {
		return &APIProfile{
			SearchableFields: make(map[string][]string),
		}
	}

	p := &APIProfile{
		SearchableFields: make(map[string][]string),
	}

	resourceNames, resourceNameIndex := collectResourceNameMetadata(s.Resources)
	syncable := make(map[string]syncableMeta) // resource name -> chosen list endpoint metadata
	syncCandidates := make(map[string][]syncableCandidate)
	pathDerivedIDFields := make(map[string]string)
	addSyncCandidate := func(resourceName string, endpointName string, meta syncableMeta) {
		for _, candidate := range syncCandidates[resourceName] {
			if candidate.meta.Path == meta.Path {
				return
			}
		}
		syncCandidates[resourceName] = append(syncCandidates[resourceName], syncableCandidate{
			endpointName: endpointName,
			meta:         meta,
		})
	}
	// Keyed by "<parent>/<leaf>" so the same leaf under multiple parents
	// survives instead of first-seen-wins.
	parameterized := make(map[string]parameterizedEntry)
	// Mirrors the schema builder's table-naming so DependentResource.Name
	// lines up byte-for-byte.
	shardedSubResources := spec.SubResourceShardedNames(s)
	searchable := make(map[string]map[string]struct{})
	listResources := make(map[string]struct{})

	var getEndpoints int
	var listCapableEndpoints int
	var hasSearchEndpoint bool
	var genericSearchCandidate spec.Endpoint
	var hasGenericSearchCandidate bool

	cursorParams := make(map[string]int)
	cursorTypes := make(map[string]int)
	pageSizeParams := make(map[string]int)
	sinceParams := make(map[string]int)
	sortSpecs := make(map[string]int)
	dateRangeParams := make(map[string]int)
	responsePaths := make(map[string]int)

	var walk func(name string, r spec.Resource, inheritedTier string, parentName string)
	walk = func(name string, r spec.Resource, inheritedTier string, parentName string) {
		if r.Tier == "" {
			r.Tier = inheritedTier
		}
		resourceName := strings.ToLower(name)
		resourceHasGet := false
		resourceHasPost := false
		resourceHasMutating := false

		if containsAny(resourceName, []string{"webhook", "event", "callback", "notification"}) {
			p.HasRealtime = true
		}
		if containsAny(resourceName, []string{"audit", "log", "event", "history", "activity"}) {
			p.HasChronological = true
		}

		for endpointName, endpoint := range r.Endpoints {
			p.TotalEndpoints++
			if id := spec.EffectiveIDField(r, endpoint); id != "" {
				endpoint.IDField = id
			}
			if optIn, _ := spec.EffectiveSyncMembership(r, endpoint); optIn {
				endpoint.Syncable = true
			}
			// The store schema is built from the original spec, not this
			// profiled copy. Persist an inherited resource id so classification
			// does not treat the resource as parameter-keyed.
			if id := strings.TrimSpace(endpoint.IDField); id != "" && strings.TrimSpace(r.Endpoints[endpointName].IDField) == "" {
				stored := r.Endpoints[endpointName]
				stored.IDField = id
				r.Endpoints[endpointName] = stored
			}

			method := strings.ToUpper(endpoint.Method)
			switch method {
			case "GET":
				getEndpoints++
				resourceHasGet = true
			case "POST":
				resourceHasPost = true
			case "PUT", "PATCH", "DELETE":
				resourceHasMutating = true
			}

			endpointNameLower := strings.ToLower(endpointName)
			pathLower := strings.ToLower(endpoint.Path)
			if endpoint.IDFieldFromPathParam && endpoint.IDField != "" {
				key := normalizeName(resourceName)
				// Prefer the lexicographically first path-derived field so the
				// result stays stable regardless of map iteration order.
				if existing := pathDerivedIDFields[key]; existing == "" || endpoint.IDField < existing {
					pathDerivedIDFields[key] = endpoint.IDField
				}
			}

			if containsAny(endpointNameLower, []string{"search"}) || containsAny(pathLower, []string{"search"}) {
				hasSearchEndpoint = true
				// Prefer the shortest bindable path (/search over /users/search).
				// Unbound {param} segments are not candidates: the generic command
				// would send them literally, and that 404 does not fall back to FTS.
				if genericSearchPathBindable(endpoint.Path, s) && (!hasGenericSearchCandidate || len(endpoint.Path) < len(genericSearchCandidate.Path)) {
					genericSearchCandidate = endpoint
					hasGenericSearchCandidate = true
				}
			}
			if containsAny(pathLower, []string{"webhook", "event", "callback", "notification"}) {
				p.HasRealtime = true
			}
			if containsAny(pathLower, []string{"audit", "log", "event", "history", "activity"}) || hasChronologicalParams(endpoint.Params) {
				p.HasChronological = true
			}

			if isListEndpoint(endpointName, endpoint, s.Types) || hasScalarIDHydrationTarget(s, resourceName, endpoint, s.Types) {
				listCapableEndpoints++
				listResources[resourceName] = struct{}{}

				// pathParamsAllTemplateVars treats paths whose only
				// {placeholder}s are spec-declared EndpointTemplateVars
				// (e.g. /tenant/{tenant}/<resource> when "tenant" is the
				// tenant-scoping path-positional template) as standalone.
				// buildURL substitutes those from env-backed
				// Config.TemplateVars at request time, so they don't need
				// parent-context iteration like /channels/{channelId}/messages
				// does.
				resolvable := pathParamsAllTemplateVars(endpoint.Path, s)
				pathCallable := !strings.Contains(endpoint.Path, "{") || resolvable || endpoint.Syncable
				requiredScope := hasRequiredScopeParams(endpoint)
				standaloneList := pathCallable && (!requiredScope || endpoint.Syncable)
				queryKeyParams := requiredQueryParentKeyCandidates(endpoint)
				queryDependentCandidate := len(queryKeyParams) == 1 && !endpoint.Syncable && (!strings.Contains(endpoint.Path, "{") || resolvable) && !hasUnsatisfiedDependentScopeParams(endpoint, queryKeyParams[0])
				// A search index still counts as list-capable above so
				// volume and search signals stay, but it is not a bulk
				// collection the store can walk.
				skipLiveSearch := liveSearchIndexExcludedFromSync(endpoint)
				addStandaloneCandidate := func() {
					if skipLiveSearch {
						return
					}
					meta := metaFromEndpoint(s, resourceName, r, endpoint, s.Types, resourceNameIndex)
					if requiredScope && !endpoint.Syncable {
						meta.SkipDefaultSync = true
					}
					addSyncCandidate(resourceName, endpointName, meta)
				}
				trackParameterized := func(queryKeys []string) {
					if skipLiveSearch {
						return
					}
					key := strings.ToUpper(endpoint.Method) + " " + endpoint.Path
					if _, ok := parameterized[key]; ok {
						return
					}
					parameterized[key] = parameterizedEntry{
						name:           name,
						parentName:     parentName,
						meta:           metaFromEndpoint(s, resourceName, r, endpoint, s.Types, resourceNameIndex),
						queryKeyParams: queryKeys,
					}
				}

				if endpoint.Pagination != nil {
					p.ListEndpoints++

					// Check for enum-parameterized list endpoints: when a required
					// query param has enum values, each value represents a distinct
					// entity type that should sync independently. Example:
					// GET /v1/api/networkentity?entityType=collection|workspace|api|flow
					// → sync resources: collection, workspace, api, flow
					if enumParam := findEntityTypeEnum(endpoint); standaloneList && enumParam != nil && len(enumParam.Enum) >= 2 && !skipLiveSearch {
						addStandaloneCandidate()
						for _, val := range enumParam.Enum {
							expandedName := strings.ToLower(val)
							expandedPath := endpoint.Path + "?" + enumParam.Name + "=" + val
							// Enum-expanded paths are more specific than generic resource
							// paths, so they always win on name collision. This ensures
							// deterministic output regardless of Go map iteration order.
							meta := metaFromEndpoint(s, resourceName, r, endpoint, s.Types, resourceNameIndex)
							meta.Path = expandedPath
							syncable[expandedName] = meta
						}
					} else if strings.Contains(endpoint.Path, "{") && !resolvable && !endpoint.Syncable && !hasRequiredDependentScopeParams(endpoint) && isPathTemplateCollection(endpoint.Path) {
						// Parameterized paginated paths can't sync standalone — track
						// them for dependent-resource detection below. Carry the
						// endpoint's metadata so x-resource-id and x-critical
						// annotations on a child path-item flow into the override
						// and critical-resource maps. Store raw names so
						// detectDependentResources can snake-case downstream.
						trackParameterized(nil)
					} else if queryDependentCandidate {
						// Child collection keyed by a required query param
						// (GET /files?organization_id=) — same parent-child
						// inference as a path {placeholder}.
						trackParameterized(queryKeyParams)
					} else if standaloneList {
						addStandaloneCandidate()
					} else if pathCallable && requiredScope {
						addStandaloneCandidate()
					}
				} else if queryDependentCandidate {
					trackParameterized(queryKeyParams)
				} else if standaloneList {
					addStandaloneCandidate()
				} else if pathCallable && requiredScope {
					addStandaloneCandidate()
				}
			} else if method == "GET" && (!strings.Contains(endpoint.Path, "{") || pathParamsAllTemplateVars(endpoint.Path, s) || endpoint.Syncable) && looksLikeCollectionEndpoint(endpointNameLower) && (endpoint.Syncable || !isActionGetEndpoint(endpoint.Path)) && !isSamplerEndpoint(endpoint) && !isScalarItemArray(endpoint.Response) && !liveSearchIndexExcludedFromSync(endpoint) {
				// Catch-all for simple GET collection endpoints that isListEndpoint
				// didn't recognise (e.g., response is an untyped object with no
				// wrapper field defined in the spec's types map).
				// Only include endpoints whose name suggests a collection (list, all,
				// index, etc.) — exclude singular getters like "get" or "show".
				// Re-apply the sampler and scalar-array guards here: this branch runs
				// when isListEndpoint returned false, so without them a collection-named
				// sampler/scalar-array endpoint would be re-admitted past those gates.
				meta := metaFromEndpoint(s, resourceName, r, endpoint, s.Types, resourceNameIndex)
				if hasRequiredScopeParams(endpoint) && !endpoint.Syncable {
					meta.SkipDefaultSync = true
				}
				addSyncCandidate(resourceName, endpointName, meta)
			}

			if endpoint.Pagination != nil {
				if isRuntimePagination(endpoint.Pagination) && endpoint.Pagination.CursorParam != "" {
					cursorParams[endpoint.Pagination.CursorParam]++
				}
				if isRuntimePagination(endpoint.Pagination) {
					_, cursorType, _, _ := syncPaginationDefaultsFromEndpoint(endpoint)
					if cursorType != "" {
						cursorTypes[cursorType]++
					}
				}
				if isRuntimePagination(endpoint.Pagination) && endpoint.Pagination.LimitParam != "" {
					pageSizeParams[endpoint.Pagination.LimitParam]++
				}
			} else {
				// Fallback for specs that expose pagination via plain params
				// instead of a structured pagination: block.
				for _, param := range endpoint.Params {
					if !isSyncQueryParam(param) {
						continue
					}
					nameKey := paginationParamKey(param.Name)
					wireKey := paginationParamKey(param.WireName())
					if (cursorParamCandidates[nameKey] || cursorParamCandidates[wireKey]) && !param.HasDateFormat() {
						cursorParams[param.WireName()]++
					}
					if isSyncPageSizeParam(param) {
						pageSizeParams[param.WireName()]++
					}
				}
			}
			if endpoint.ResponsePath != "" {
				responsePaths[endpoint.ResponsePath]++
			}
			if sinceParam, _ := detectEndpointSinceParamAndFormat(endpoint, s.Types); sinceParam != "" {
				sinceParams[sinceParam]++
			}
			if sortParam, sortValue := detectEndpointSyncSort(endpoint); sortParam != "" && sortValue != "" {
				sortSpecs[sortParam+"\x00"+sortValue]++
			}
			for _, param := range endpoint.Params {
				name := strings.ToLower(param.Name)
				if name == "dates" || name == "date_range" || name == "daterange" {
					dateRangeParams[param.Name]++
				}
			}

			if len(endpoint.Body) > 10 {
				p.ComplexResources = true
			}
			if hasLifecycleField(endpoint.Body) || hasLifecycleField(endpoint.Params) {
				p.HasLifecycles = true
			}
			if hasFileBody(endpoint.Body) {
				p.HasFileOps = true
			}
			if !p.HasDependencies && hasDependency(endpoint.Body, resourceNames) {
				p.HasDependencies = true
			}

			// Collect searchable string fields from both request body and query
			// params. GET endpoints don't have bodies, but their query params
			// often name the same fields that responses contain (e.g., "name",
			// "query", "search"). This enables FTS5 indexing for those entities.
			allFields := collectStringFields(endpoint.Body)
			if endpoint.Method == "GET" || endpoint.Method == "" {
				allFields = append(allFields, collectStringFields(endpoint.Params)...)
			}
			for _, field := range allFields {
				if searchable[resourceName] == nil {
					searchable[resourceName] = make(map[string]struct{})
				}
				searchable[resourceName][field] = struct{}{}
			}
		}

		if resourceHasGet && resourceHasPost && resourceHasMutating {
			p.CRUDResources++
		}

		subNames := sortedKeys(r.SubResources)
		for _, subName := range subNames {
			sub := r.SubResources[subName]
			walk(subName, sub, r.Tier, name)
		}
	}

	for name, resource := range s.Resources {
		walk(name, resource, "", "")
	}
	if hasGenericSearchCandidate {
		// Do not retarget a longer endpoint when the shortest bindable path
		// has no recognized search parameter, and do not invent "q" for it.
		if param, fields, ok := resolveGenericSearchQuery(genericSearchCandidate); ok {
			p.SearchEndpointPath = genericSearchCandidate.Path
			p.SearchEndpointMethod = strings.ToUpper(genericSearchCandidate.Method)
			p.SearchQueryParam = param
			p.SearchBodyFields = fields
		}
	}
	applySyncCandidates(syncable, syncCandidates)
	applyPathDerivedIDFields(syncable, pathDerivedIDFields, s.Types)
	applyPathDerivedIDFieldsToParameterized(parameterized, pathDerivedIDFields, s.Types)

	if p.TotalEndpoints > 0 {
		p.ReadRatio = float64(getEndpoints) / float64(p.TotalEndpoints)
		p.OfflineValuable = p.ReadRatio > 0.6
	}
	if listCapableEndpoints > 0 {
		paginationRatio := float64(p.ListEndpoints) / float64(listCapableEndpoints)
		// HighVolume: either >50% of list endpoints are paginated, or 5+ paginated endpoints exist
		p.HighVolume = paginationRatio > 0.5 || p.ListEndpoints >= 5
	}
	// NeedsSearch: 3+ list resources exist and fewer than half have dedicated search endpoints
	searchEndpointCount := 0
	if hasSearchEndpoint {
		searchEndpointCount = 1 // conservative: count as 1 even if multiple search endpoints exist
	}
	p.NeedsSearch = len(listResources) >= 3 && float64(searchEndpointCount)/float64(len(listResources)) < 0.5

	p.DependentSyncResources = detectDependentResources(parameterized, syncable, shardedSubResources)
	p.DependentSyncResources = applySpecWalkers(s, p.DependentSyncResources, syncable, s.Types, resourceNameIndex)
	// Unresolved collections are syncable names too. Reserving them first
	// forces a colliding dependent onto a suffix instead of aborting later.
	addUnresolvedPathTemplateCollections(syncable, parameterized, p.DependentSyncResources)
	uniquifyDependentResourceNames(p.DependentSyncResources, syncable)
	sortDependentResources(p.DependentSyncResources, nil)
	// Two placeholders that resolve to the same parent field would send that
	// value twice. Drop those children; explicit walkers stay.
	p.DependentSyncResources = dropUnbindableMultiPlaceholderDependents(s, p.DependentSyncResources)
	p.SyncableResources = sortedSyncableResources(syncable)
	warnUndeterminablePagination(p.SyncableResources, p.DependentSyncResources)
	classifyFlatReconcileModes(p.SyncableResources, specHasTenantScopeColumn(s))
	// Populate reconcile metadata for each dependent resource.
	// per_parent is safe only for a single-path-param dependent with a PK.
	for i := range p.DependentSyncResources {
		dep := &p.DependentSyncResources[i]
		if len(dep.PathParams) == 1 && dep.IDField != "" {
			dep.ReconcileMode = ReconcileModePerParent
			dep.ParentScopeColumn = ParentFKColumnName(dep.ParentResource)
			dep.GenericScopeJSONPath = genericScopeJSONPath(s, *dep)
		} else {
			dep.ReconcileMode = ReconcileModeNone
		}
	}
	for resource, fields := range searchable {
		p.SearchableFields[resource] = sortedKeys(fields)
	}

	p.Domain = detectDomainSignals(s)

	sortParam, sortValue := mostCommonSort(sortSpecs)
	p.Pagination = PaginationProfile{
		CursorParam:     mostCommon(cursorParams, "after"),
		CursorType:      mostCommon(cursorTypes, ""),
		PageSizeParam:   mostCommon(pageSizeParams, "limit"),
		SinceParam:      mostCommon(sinceParams, ""),
		SortParam:       sortParam,
		SortValue:       sortValue,
		DateRangeParam:  mostCommon(dateRangeParams, ""),
		ItemsKey:        mostCommon(responsePaths, ""),
		DefaultPageSize: generatorSyncPageSize,
	}

	return p
}

func flatResourceReconcilable(sr SyncableResource) bool {
	return sr.IDField != "" && sr.Discriminator.Field == ""
}

func specHasTenantScopeColumn(s *spec.APISpec) bool {
	if s == nil {
		return false
	}
	return resourceTreeHasTenantScopeColumn(s.Resources)
}

func resourceTreeHasTenantScopeColumn(resources map[string]spec.Resource) bool {
	for _, resource := range resources {
		for _, endpoint := range resource.Endpoints {
			if endpoint.TenantScopeColumn != "" {
				return true
			}
		}
		if resourceTreeHasTenantScopeColumn(resource.SubResources) {
			return true
		}
	}
	return false
}

// classifyFlatReconcileModes assigns ReconcileMode for each flat resource.
// Tenant-discriminated resources with a stable PK and no discriminator are
// "flat". flat_global (whole table is the partition) is emitted only when
// the print has zero TenantScopeColumn annotations anywhere — a mixed print
// that carries any tenant column (flat or parameterized/dependent) keeps
// unscoped siblings at "none", even if no tenant-scoped flat resource
// itself qualifies as reconcilable. Everything else stays "none".
func classifyFlatReconcileModes(resources []SyncableResource, hasTenantScope bool) {
	for i := range resources {
		sr := &resources[i]
		switch {
		case sr.TenantScopeColumn != "" && flatResourceReconcilable(*sr):
			sr.ReconcileMode = ReconcileModeFlat
		case !hasTenantScope && flatResourceReconcilable(*sr):
			sr.ReconcileMode = ReconcileModeFlatGlobal
		default:
			sr.ReconcileMode = ReconcileModeNone
		}
	}
}

func (p *APIProfile) ToVisionaryPlan(apiName string) *vision.VisionaryPlan {
	if p == nil {
		p = &APIProfile{}
	}

	plan := &vision.VisionaryPlan{
		APIName: apiName,
		Identity: vision.APIIdentity{
			CoreEntities: syncableResourceNames(p.SyncableResources),
			DataProfile: vision.DataProfile{
				Volume:     lowHigh(p.HighVolume),
				SearchNeed: lowHigh(p.NeedsSearch),
				Realtime:   p.HasRealtime,
			},
		},
	}

	plan.Domain = vision.DomainInfo{
		Archetype:    string(p.Domain.Archetype),
		HasAssignees: p.Domain.HasAssignees,
		HasDueDates:  p.Domain.HasDueDates,
		HasPriority:  p.Domain.HasPriority,
		HasTeams:     p.Domain.HasTeams,
		HasLabels:    p.Domain.HasLabels,
		HasEstimates: p.Domain.HasEstimates,
	}

	plan.Architecture = append(plan.Architecture,
		vision.ArchitectureDecision{
			Area:               "persistence",
			NeedLevel:          lowHigh(p.HighVolume || p.OfflineValuable || p.hasSyncableStoreResources()),
			Decision:           "local store",
			Rationale:          "Read-heavy, high-volume, or profiler-confirmed syncable APIs benefit from local persistence for repeat access and offline workflows.",
			ImplementationHint: "Use SQLite-backed storage and cache frequently accessed resources.",
		},
		vision.ArchitectureDecision{
			Area:               "search",
			NeedLevel:          lowHigh(p.NeedsSearch || p.hasSyncableStoreResources()),
			Decision:           "full-text indexing",
			Rationale:          "Multi-resource list-heavy APIs need a fast local search surface when no dedicated endpoint exists.",
			ImplementationHint: "Index string fields in FTS5 tables keyed by resource type.",
		},
		vision.ArchitectureDecision{
			Area:               "realtime",
			NeedLevel:          lowHigh(p.HasRealtime),
			Decision:           "streaming event tail",
			Rationale:          "Webhook and event-heavy APIs warrant live inspection workflows.",
			ImplementationHint: "Offer tail-style commands that poll or stream event resources.",
		},
	)

	for _, featureName := range p.RecommendedFeatures() {
		feature := featureIdeaFor(featureName, p)
		feature.TotalScore = feature.ComputeScore()
		plan.Features = append(plan.Features, feature)
	}

	return plan
}

func (p *APIProfile) RecommendedFeatures() []string {
	if p == nil {
		return []string{"export", "import"}
	}

	var features []string
	hasSyncableStoreResources := p.hasSyncableStoreResources()
	if p.HighVolume || hasSyncableStoreResources {
		features = append(features, "sync")
	}
	if p.NeedsSearch || hasSyncableStoreResources {
		features = append(features, "search")
	}
	if p.HighVolume || p.NeedsSearch || p.HasDependencies || hasSyncableStoreResources {
		features = append(features, "store")
	}

	features = append(features, "export", "import")

	if p.HasRealtime || p.HasChronological {
		features = append(features, "tail")
	}
	if p.HighVolume || p.HasChronological {
		features = append(features, "analytics")
	}

	return features
}

func (p *APIProfile) hasSyncableStoreResources() bool {
	if p == nil {
		return false
	}
	return len(p.SyncableResources) > 0 || len(p.DependentSyncResources) > 0
}

// SyncableResourceNames returns the names of the syncable resources.
func (p *APIProfile) SyncableResourceNames() []string {
	return syncableResourceNames(p.SyncableResources)
}

// TenantScopedParent names a parent table and its tenant discriminator column.
type TenantScopedParent struct {
	Parent string
	Column string
}

// TenantScopedParents lists dependent-parent tables that carry a tenant column,
// for the generated parentTenantScopeColumns map. Sorted by parent for
// deterministic output.
func (p *APIProfile) TenantScopedParents() []TenantScopedParent {
	seen := map[string]string{}
	for _, sr := range p.SyncableResources {
		if sr.TenantScopeColumn == "" {
			continue
		}
		for _, dep := range p.DependentSyncResources {
			if dep.ParentResource == sr.Name {
				seen[sr.Name] = sr.TenantScopeColumn
			}
		}
	}
	out := make([]TenantScopedParent, 0, len(seen))
	for parent, col := range seen {
		out = append(out, TenantScopedParent{Parent: parent, Column: col})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Parent < out[j].Parent })
	return out
}

// MembershipScopedParent names a parent table and its boolean membership field.
type MembershipScopedParent struct {
	Parent string
	Field  string
}

// MembershipScopedParents lists dependent-parent tables that declare a
// membership field (x-pp-membership-field), for the generated
// membershipScopedParents map. Only parents that actually have dependents are
// included. Sorted by parent for deterministic output.
func (p *APIProfile) MembershipScopedParents() []MembershipScopedParent {
	seen := map[string]string{}
	for _, sr := range p.SyncableResources {
		if sr.MembershipField == "" {
			continue
		}
		for _, dep := range p.DependentSyncResources {
			if dep.ParentResource == sr.Name {
				seen[sr.Name] = sr.MembershipField
			}
		}
	}
	out := make([]MembershipScopedParent, 0, len(seen))
	for parent, field := range seen {
		out = append(out, MembershipScopedParent{Parent: parent, Field: field})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Parent < out[j].Parent })
	return out
}

// ParentFKColumnName is the typed child-table FK column for a parent
// resource. The schema builder, dependent sync, and the store write-through
// backfill all key on it, so a hyphenated parent ("agent-runners") must map to
// the same "agent_runners_id" column everywhere.
func ParentFKColumnName(parentResource string) string {
	return strings.ReplaceAll(parentResource, "-", "_") + "_id"
}

// ChildScopeSource maps a typed child scope column to the body field it is
// derived from (the singular parent reference). Drives deriveScopeColumns.
type ChildScopeSource struct {
	Column string // e.g. "projects_id"
	Source string // e.g. "project"
}

// ChildScopeColumnSources lists (scopeColumn -> sourceField) for every dependent
// whose parent injects a scope column, deduped and sorted. Built from the same
// metadata that yields ParentScopeColumn and GenericScopeJSONPath.
func (p *APIProfile) ChildScopeColumnSources() []ChildScopeSource {
	seen := map[string]string{}
	for _, dep := range p.DependentSyncResources {
		col := dep.ParentScopeColumn
		if col == "" {
			col = ParentFKColumnName(dep.ParentResource)
		}
		src := singularParentField(dep.ParentResource)
		if src == "" {
			continue
		}
		// col is non-empty here: either an explicit ParentScopeColumn or the
		// "<parent>_id" default. If two dependents resolve to the same scope
		// column with DIFFERENT source fields, keep the first deterministically
		// and skip the conflicting one rather than letting slice order silently
		// pick a winner (which could wire the wrong source into deriveScopeColumns).
		if existing, ok := seen[col]; ok && existing != src {
			continue
		}
		seen[col] = src
	}
	out := make([]ChildScopeSource, 0, len(seen))
	for col, src := range seen {
		out = append(out, ChildScopeSource{Column: col, Source: src})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Column < out[j].Column })
	return out
}

func featureIdeaFor(name string, p *APIProfile) vision.FeatureIdea {
	switch name {
	case "sync":
		return scoredFeature(
			"sync",
			"Continuously mirror paginated resources into a local cache for fast bulk access.",
			[]string{"sync.go.tmpl"},
			2, 3, 2, 1, 2, 3, 2, 1,
		)
	case "search":
		return scoredFeature(
			"search",
			"Search across locally indexed records when the upstream API lacks a dedicated search endpoint.",
			[]string{"search.go.tmpl"},
			2, 3, 2, 1, 2, 3, 2, 1,
		)
	case "store":
		return scoredFeature(
			"store",
			"Persist fetched records locally to support repeat access, joins, and offline work.",
			[]string{"store.go.tmpl"},
			2, 2, 3, 1, 2, 2, 2, 1,
		)
	case "export":
		return scoredFeature(
			"export",
			"Export API records into shell-friendly formats for scripting and archival.",
			[]string{"export.go.tmpl"},
			1, 2, 3, 1, 2, 1, 3, 1,
		)
	case "import":
		return scoredFeature(
			"import",
			"Import records from files or stdin to support bootstrap and migration workflows.",
			[]string{"import.go.tmpl"},
			1, 2, 3, 1, 2, 1, 3, 1,
		)
	case "tail":
		return scoredFeature(
			"tail",
			"Tail event-like resources to inspect API activity as it happens.",
			[]string{"tail.go.tmpl"},
			2, 3, 2, 1, 1, dataFit(p.HasRealtime || p.HasChronological), 2, 1,
		)
	case "analytics":
		return scoredFeature(
			"analytics",
			"Run local analytics over synced records to summarize high-volume or historical activity.",
			[]string{"analytics.go.tmpl"},
			2, 2, 2, 1, 2, dataFit(p.HighVolume || p.HasChronological), 2, 1,
		)
	default:
		return vision.FeatureIdea{Name: name}
	}
}

func scoredFeature(name, description string, templates []string, evidence, impact, feasibility, uniqueness, composability, fit, maintainability, moat int) vision.FeatureIdea {
	return vision.FeatureIdea{
		Name:                      name,
		Description:               description,
		EvidenceStrength:          evidence,
		UserImpact:                impact,
		ImplementationFeasibility: feasibility,
		Uniqueness:                uniqueness,
		Composability:             composability,
		DataProfileFit:            fit,
		Maintainability:           maintainability,
		CompetitiveMoat:           moat,
		TemplateNames:             templates,
	}
}

func lowHigh(v bool) string {
	if v {
		return "high"
	}
	return "low"
}

func dataFit(v bool) int {
	if v {
		return 3
	}
	return 1
}

// Lowercase-keyed candidate sets shared by the profiler's pagination
// inference path and hasRequiredScopeParams.
var (
	pageSizeParamCandidates = map[string]bool{
		"limit": true, "per_page": true, "page_size": true, "pagesize": true,
		"perpage": true, "first": true, "count": true, "take": true, "max_results": true,
		"maxrecords": true, "max_records": true, "page[size]": true, "top": true,
	}
	cursorParamCandidates = map[string]bool{
		"after": true, "cursor": true, "page_token": true, "page_key": true, "offset": true, "skip": true,
		"page": true, "before": true, "starting_after": true, "page[cursor]": true,
	}
)

// paginationParamKey compares flag names and OData wire names ($top) against
// the same candidate set.
func paginationParamKey(name string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(name)), "$")
}

func countTypeIsPageSize(typ string) bool {
	typ = strings.TrimSpace(typ)
	if typ == "" || strings.EqualFold(typ, "long") {
		return true
	}
	return isNumericParamType(typ)
}

// isSyncPageSizeParam reports whether param is a page-size query. OData
// $count is a boolean include-count switch, not a page length; an integer
// count still is.
func isSyncPageSizeParam(param spec.Param) bool {
	nameKey := paginationParamKey(param.Name)
	wireKey := paginationParamKey(param.WireName())
	if !pageSizeParamCandidates[nameKey] && !pageSizeParamCandidates[wireKey] {
		return false
	}
	if nameKey == "count" || wireKey == "count" {
		return countTypeIsPageSize(param.Type)
	}
	return true
}

// pathTemplatePlaceholderRE matches {placeholder} tokens in a path. Identifier
// shape mirrors templateVarPattern in the emitted url.go.tmpl so client-side
// resolution sees the same set of names this helper accepts.
var pathTemplatePlaceholderRE = regexp.MustCompile(`\{([a-zA-Z_][a-zA-Z0-9_]*)\}`)

// pathParamsAllTemplateVars reports whether every {placeholder} in path is
// declared in s.EndpointTemplateVars — i.e. fully resolvable via the printed
// CLI's runtime buildURL substitution without parent-context iteration. Paths
// with no {placeholder}s return false; the standaloneList gate handles those
// separately.
func pathParamsAllTemplateVars(path string, s *spec.APISpec) bool {
	if s == nil || len(s.EndpointTemplateVars) == 0 || !strings.Contains(path, "{") {
		return false
	}
	matches := pathTemplatePlaceholderRE.FindAllStringSubmatch(path, -1)
	if len(matches) == 0 {
		return false
	}
	for _, m := range matches {
		if !s.IsEndpointTemplateVar(m[1]) {
			return false
		}
	}
	return true
}

// hasRequiredScopeParams flags "scoped list" endpoints (e.g., GetFriendList
// requires steamid) that can't be synced without runtime context.
func hasRequiredScopeParams(endpoint spec.Endpoint) bool {
	return hasRequiredScopeParamsForSync(endpoint, true)
}

// hasRequiredDependentScopeParams flags parameterized child endpoints that
// require a caller-supplied query filter that dependent sync cannot satisfy.
// Unlike hasRequiredScopeParams, enum params are not exempt here because
// dependent sync has no per-parent enum-expansion path.
func hasRequiredDependentScopeParams(endpoint spec.Endpoint) bool {
	return hasRequiredScopeParamsForSync(endpoint, false)
}

func hasRequiredScopeParamsForSync(endpoint spec.Endpoint, allowEnumExpansion bool) bool {
	return hasRequiredScopeParamsForSyncExcluding(endpoint, allowEnumExpansion, "")
}

func hasUnsatisfiedDependentScopeParams(endpoint spec.Endpoint, satisfiedParam string) bool {
	return hasRequiredScopeParamsForSyncExcluding(endpoint, false, satisfiedParam)
}

func hasRequiredScopeParamsForSyncExcluding(endpoint spec.Endpoint, allowEnumExpansion bool, satisfiedParam string) bool {
	temporalOrFormatParams := map[string]bool{
		"since": true, "updated_after": true, "modified_since": true, "since_id": true,
		"from": true, "to": true, "start_date": true, "end_date": true,
		"start_datetime": true, "end_datetime": true, "start_time": true, "end_time": true,
		"from_date": true, "to_date": true, "from_datetime": true, "to_datetime": true,
		"key": true, "format": true,
	}
	for _, param := range endpoint.Params {
		// Headers are transport inputs, not caller-supplied resource scope.
		// They were historically absent from parsed endpoint params; preserve
		// that sync classification now that OpenAPI header params are retained.
		if loc := strings.TrimSpace(param.In); loc != "" && !strings.EqualFold(loc, "query") {
			continue
		}
		if satisfiedParam != "" && strings.EqualFold(param.Name, satisfiedParam) {
			continue
		}
		if param.Required && !param.Positional && !param.PathParam {
			if param.GlobalScope && strings.EqualFold(param.Type, "string") {
				continue
			}
			nameKey := paginationParamKey(param.Name)
			wireKey := paginationParamKey(param.WireName())
			if isSyncPageSizeParam(param) || cursorParamCandidates[nameKey] || cursorParamCandidates[wireKey] || temporalOrFormatParams[nameKey] {
				continue
			}
			// Only the entity-type enum findEntityTypeEnum would expand is
			// satisfied by fan-out. Other required enums stay unscoped so
			// default sync does not 400.
			if allowEnumExpansion {
				if enumParam := findEntityTypeEnum(endpoint); enumParam != nil && strings.EqualFold(param.Name, enumParam.Name) {
					continue
				}
			}
			return true
		}
	}
	return false
}

func requiredQueryParentKeyCandidates(endpoint spec.Endpoint) []string {
	var out []string
	for _, param := range endpoint.Params {
		if loc := strings.TrimSpace(param.In); loc != "" && !strings.EqualFold(loc, "query") {
			continue
		}
		if !param.Required || param.Positional || param.PathParam || param.GlobalScope {
			continue
		}
		nameKey := paginationParamKey(param.Name)
		wireKey := paginationParamKey(param.WireName())
		if isSyncPageSizeParam(param) || cursorParamCandidates[nameKey] || cursorParamCandidates[wireKey] {
			continue
		}
		if !looksLikeParentKeyParam(param.Name) {
			continue
		}
		out = append(out, param.Name)
	}
	return out
}

func looksLikeParentKeyParam(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	if strings.HasSuffix(name, "_id") || strings.HasSuffix(name, "Id") || strings.HasSuffix(name, "ID") {
		return true
	}
	switch strings.ToLower(name) {
	case "tenant", "workspace", "organization", "organisation", "org", "account", "region":
		return true
	default:
		return false
	}
}

// samplerPathSegments mark endpoints that return a non-deterministic sample
// rather than a stable, ordered collection. Each call yields a fresh full set,
// so page-based pagination never reaches a natural end and a sync loop runs
// forever. They are excluded from syncable list selection.
var samplerPathSegments = []string{"random", "shuffle", "sample"}

// isSamplerEndpoint reports whether the endpoint path marks a non-deterministic
// sampler (e.g. /assets/random) that must not be treated as a paginated list.
func isSamplerEndpoint(endpoint spec.Endpoint) bool {
	for _, segment := range staticPathSegments(endpoint.Path) {
		if slices.Contains(samplerPathSegments, strings.ToLower(segment)) {
			return true
		}
	}
	return false
}

func isListEndpoint(name string, endpoint spec.Endpoint, types map[string]spec.TypeDef) bool {
	method := strings.ToUpper(endpoint.Method)

	// A sampler endpoint returns a fresh random page every call; paginating it
	// never terminates. Exclude it regardless of response shape or pagination.
	if isSamplerEndpoint(endpoint) {
		return false
	}

	// An array of scalars has no extractable primary key, so it can never
	// populate the store. Exclude it even when paginated, since the
	// Pagination short-circuit below would otherwise admit it.
	if isScalarItemArray(endpoint.Response) {
		return false
	}

	if method == "POST" {
		return endpoint.Pagination != nil &&
			looksLikeCollectionEndpoint(strings.ToLower(name)) &&
			hasListShapedResponse(name, endpoint, types)
	}

	if method != "GET" {
		return false
	}
	if !endpoint.Syncable && isActionGetEndpoint(endpoint.Path) {
		return false
	}
	if endpoint.Pagination != nil {
		return true
	}
	if hasListShapedResponse(name, endpoint, types) {
		return true
	}

	return looksLikeBasicGetListEndpoint(strings.ToLower(name))
}

var nonListActionSegments = map[string]bool{
	"events": true,
	"find":   true,
	"lookup": true,
	"search": true,
}

func isActionGetEndpoint(path string) bool {
	segments := staticPathSegments(path)
	segments = trimVersionPathSegments(segments)
	if len(segments) < 2 {
		return false
	}
	last := actionSegmentBase(segments[len(segments)-1])
	return nonListActionSegments[last]
}

// An unscoped search index has no corpus boundary, and a required param
// on that index is a lookup key rather than a parent scope. /query stays
// because it is the shared SQL collection read. POST searches stay.
// syncable: true is the opt-in. Matching is a whole segment, so
// findByStatus is not find.
func liveSearchIndexExcludedFromSync(endpoint spec.Endpoint) bool {
	if endpoint.Syncable {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(endpoint.Method), "GET") {
		return false
	}
	for _, segment := range staticPathSegments(endpoint.Path) {
		switch actionSegmentBase(segment) {
		case "search", "find", "lookup":
			return true
		}
	}
	return false
}

func trimVersionPathSegments(segments []string) []string {
	for len(segments) > 0 && isVersionPathSegment(segments[0]) {
		segments = segments[1:]
	}
	return segments
}

func isVersionPathSegment(segment string) bool {
	if len(segment) < 2 || segment[0] != 'v' {
		return false
	}
	for _, r := range segment[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func actionSegmentBase(segment string) string {
	for _, suffix := range []string{"-json", "_json", ".json"} {
		segment = strings.TrimSuffix(segment, suffix)
	}
	return segment
}

// scalarItemTypes are the response-array element type names the parser emits
// for primitive (non-object) items via schemaTypeName. An array of these has no
// extractable primary key, so syncing it stores zero rows
// (all_items_failed_id_extraction). The empty string is excluded: an unset Item
// means an object array whose type was not registered, which still syncs.
var scalarItemTypes = map[string]bool{
	"string": true,
	"int":    true,
	"bool":   true,
	"float":  true,
}

// isScalarItemArray reports whether the response is an array whose declared
// element type is a primitive. Such arrays carry no object IDs and must not be
// selected as syncable list resources.
func isScalarItemArray(response spec.ResponseDef) bool {
	return response.Type == "array" && scalarItemTypes[response.Item]
}

func hasListShapedResponse(name string, endpoint spec.Endpoint, types map[string]spec.TypeDef) bool {
	if endpoint.Response.Type == "array" {
		// Scalar-element arrays are rejected upstream in isListEndpoint; a
		// bare object array is list-shaped.
		return true
	}

	// Check for wrapper-object responses: the endpoint returns type "object"
	// and the referenced type has a field that clearly carries the list items.
	return endpoint.Response.Type == "object" &&
		endpoint.Response.Item != "" &&
		hasWrapperArrayField(endpoint.Response.Item, types, name, endpoint.Path)
}

// Multi-array envelopes need a curated tie-breaker; single-array envelopes are
// already unambiguous and can use any resource-shaped key.
var wrapperArrayKeys = map[string]bool{
	"data":     true,
	"results":  true,
	"items":    true,
	"events":   true,
	"entries":  true,
	"features": true,
	"records":  true,
	"nodes":    true,
}

var ancillaryArrayKeys = map[string]bool{
	"errors":            true,
	"warnings":          true,
	"validations":       true,
	"validation_errors": true,
}

// Field metadata is stronger than type-name guesses: once a type is present,
// its fields decide whether the response is extractable.
func hasWrapperArrayField(typeName string, types map[string]spec.TypeDef, endpointName string, path string) bool {
	if typeDef, ok := types[typeName]; ok {
		arrayFields := 0
		var arrayField string
		for _, field := range typeDef.Fields {
			if !strings.EqualFold(field.Type, "array") {
				continue
			}
			fieldKey := normalizedFieldKey(field.Name)
			if wrapperArrayKeys[fieldKey] {
				return true
			}
			if ancillaryArrayKeys[fieldKey] {
				continue
			}
			arrayFields++
			arrayField = field.Name
		}
		if arrayFields == 1 && singleArrayFieldMatchesCollection(arrayField, endpointName, path) {
			return true
		}
		return false
	}

	// Fallback: if the type name itself suggests a list wrapper, treat it
	// as a wrapper only when the types map lacks that type definition.
	nameUpper := strings.ToUpper(typeName)
	return strings.Contains(nameUpper, "RESPONSE") ||
		strings.Contains(nameUpper, "LIST") ||
		strings.Contains(nameUpper, "RESULT") ||
		strings.Contains(nameUpper, "COLLECTION")
}

func singleArrayFieldMatchesCollection(fieldName string, endpointName string, path string) bool {
	if namesOverlap(fieldName, endpointName) {
		return true
	}
	for _, segment := range staticPathSegments(path) {
		if namesOverlap(fieldName, segment) {
			return true
		}
	}
	return false
}

func namesOverlap(a, b string) bool {
	aVariants := nameVariants(a)
	bVariants := nameVariants(b)
	for _, av := range aVariants {
		if slices.Contains(bVariants, av) {
			return true
		}
	}
	bTokens := nameTokens(b)
	for _, av := range aVariants {
		if slices.Contains(bTokens, av) {
			return true
		}
	}
	aTokens := nameTokens(a)
	for _, bv := range bVariants {
		if slices.Contains(aTokens, bv) {
			return true
		}
	}
	return false
}

func normalizedFieldKey(name string) string {
	return normalizeName(spec.ToSnakeCase(name))
}

func nameTokens(name string) []string {
	normalized := normalizeName(spec.ToSnakeCase(name))
	if normalized == "" {
		return nil
	}
	var tokens []string
	for token := range strings.SplitSeq(normalized, "_") {
		if token != "" {
			tokens = append(tokens, nameVariants(token)...)
		}
	}
	return tokens
}

// findEntityTypeEnum returns the first required enum query param on a list endpoint
// that looks like an entity type selector. Heuristics:
// 1. Param is required with 2+ enum values
// 2. Param name contains "type", "kind", "entity", "resource", or "category"
// Returns nil if no qualifying param is found. Does NOT fall back to arbitrary
// enum params — filters like status=open|closed should not trigger expansion.
func findEntityTypeEnum(endpoint spec.Endpoint) *spec.Param {
	for i := range endpoint.Params {
		p := &endpoint.Params[i]
		if len(p.Enum) < 2 || p.PathParam || !p.Required {
			continue
		}
		nameLower := strings.ToLower(p.Name)
		if containsAny(nameLower, []string{"type", "kind", "entity", "resource", "category"}) {
			return p
		}
	}
	return nil
}

// looksLikeCollectionEndpoint returns true when the endpoint name suggests it
// returns a list of items rather than a single resource. Used as a guard for
// the catch-all syncable-resource heuristic so that singleton getters like
// "get" or "show" are excluded.
func looksLikeCollectionEndpoint(nameLower string) bool {
	return nameHasAnyToken(nameLower, collectionEndpointTerms)
}

var collectionEndpointTerms = []string{"list", "all", "index", "search", "query", "browse", "find"}

func looksLikeBasicGetListEndpoint(nameLower string) bool {
	return nameHasAnyToken(nameLower, basicGetListEndpointTerms)
}

var basicGetListEndpointTerms = []string{"list", "all"}

func hasLifecycleField(params []spec.Param) bool {
	for _, param := range params {
		if isLifecycleParam(param) {
			return true
		}
		if hasLifecycleField(param.Fields) {
			return true
		}
	}
	return false
}

func isLifecycleParam(param spec.Param) bool {
	name := strings.ToLower(param.Name)
	return (name == "status" || name == "state") && len(param.Enum) >= 3
}

func hasFileBody(params []spec.Param) bool {
	for _, param := range params {
		if strings.EqualFold(param.Type, "file") || strings.EqualFold(param.Format, "binary") {
			return true
		}
		if hasFileBody(param.Fields) {
			return true
		}
	}
	return false
}

func hasDependency(params []spec.Param, resourceNames map[string]struct{}) bool {
	for _, param := range params {
		name := strings.ToLower(param.Name)
		if strings.HasSuffix(name, "_id") && strings.EqualFold(param.Type, "string") {
			prefix := strings.TrimSuffix(name, "_id")
			if matchesResource(prefix, resourceNames) {
				return true
			}
		}
		if hasDependency(param.Fields, resourceNames) {
			return true
		}
	}
	return false
}

func matchesResource(name string, resourceNames map[string]struct{}) bool {
	for _, variant := range nameVariants(name) {
		if _, ok := resourceNames[variant]; ok {
			return true
		}
	}
	return false
}

func collectResourceNameMetadata(resources map[string]spec.Resource) (map[string]struct{}, map[string]string) {
	names := make(map[string]struct{})
	index := make(map[string]string)

	walkResources(resources, func(name string, _ spec.Resource) {
		resourceName := strings.ToLower(name)
		for _, variant := range nameVariants(name) {
			names[variant] = struct{}{}
			if _, ok := index[variant]; !ok {
				index[variant] = resourceName
			}
		}
	})

	return names, index
}

func walkResources(resources map[string]spec.Resource, visit func(name string, resource spec.Resource)) {
	for _, name := range sortedKeys(resources) {
		resource := resources[name]
		visit(name, resource)
		walkResources(resource.SubResources, visit)
	}
}

func nameVariants(name string) []string {
	normalized := normalizeName(name)
	if normalized == "" {
		return nil
	}

	seen := map[string]struct{}{normalized: {}}
	var variants []string
	variants = append(variants, normalized)

	if strings.HasSuffix(normalized, "ies") {
		addVariant(normalized[:len(normalized)-3]+"y", seen, &variants)
	}
	if before, ok := strings.CutSuffix(normalized, "es"); ok {
		addVariant(before, seen, &variants)
	}
	if before, ok := strings.CutSuffix(normalized, "s"); ok {
		addVariant(before, seen, &variants)
	}

	return variants
}

func addVariant(variant string, seen map[string]struct{}, variants *[]string) {
	if variant == "" {
		return
	}
	if _, ok := seen[variant]; ok {
		return
	}
	seen[variant] = struct{}{}
	*variants = append(*variants, variant)
}

func normalizeName(name string) string {
	replacer := strings.NewReplacer("-", "_", " ", "_")
	return strings.Trim(replacer.Replace(strings.ToLower(name)), "_")
}

func collectStringFields(params []spec.Param) []string {
	fields := make(map[string]struct{})
	var walk func(items []spec.Param)
	walk = func(items []spec.Param) {
		for _, param := range items {
			if strings.EqualFold(param.Type, "string") {
				fields[param.Name] = struct{}{}
			}
			if len(param.Fields) > 0 {
				walk(param.Fields)
			}
		}
	}
	walk(params)
	return sortedKeys(fields)
}

func hasChronologicalParams(params []spec.Param) bool {
	for _, param := range params {
		name := strings.ToLower(param.Name)
		desc := strings.ToLower(param.Description)

		if name == "since" || name == "until" || name == "before" || name == "after" {
			return true
		}
		if strings.Contains(name, "timestamp") || strings.Contains(name, "created_at") || strings.Contains(name, "updated_at") {
			return true
		}
		if (strings.Contains(name, "sort") || strings.Contains(name, "order")) &&
			(strings.Contains(desc, "time") || strings.Contains(desc, "date") || strings.Contains(desc, "timestamp") || strings.Contains(desc, "created")) {
			return true
		}
		if hasChronologicalParams(param.Fields) {
			return true
		}
	}
	return false
}

func containsAny(s string, needles []string) bool {
	for _, needle := range needles {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

func nameHasAnyToken(name string, needles []string) bool {
	tokens := collectionNameTokens(name)
	for _, needle := range needles {
		needle = normalizeName(needle)
		for _, token := range tokens {
			if token == needle || strings.HasPrefix(token, needle) || hasListVerbSuffix(token, needle) {
				return true
			}
		}
	}
	return false
}

func hasListVerbSuffix(token string, needle string) bool {
	if !strings.HasSuffix(token, needle) || len(token) == len(needle) {
		return false
	}
	prefix := strings.TrimSuffix(token, needle)
	switch prefix {
	case "get", "fetch", "find", "list", "search", "query", "browse":
		return true
	default:
		return false
	}
}

func collectionNameTokens(name string) []string {
	var tokens []string
	seen := map[string]bool{}
	add := func(token string) {
		token = normalizeName(token)
		if token == "" || seen[token] {
			return
		}
		seen[token] = true
		tokens = append(tokens, token)
	}
	for _, part := range splitNameParts(name) {
		add(part)
		for _, token := range splitCamelNamePart(part) {
			add(token)
		}
	}
	return tokens
}

func splitNameParts(name string) []string {
	return strings.FieldsFunc(name, func(r rune) bool {
		return r == '-' || r == '_' || r == ' ' || r == '/' || r == '.'
	})
}

func splitCamelNamePart(part string) []string {
	if part == "" {
		return nil
	}
	var tokens []string
	start := 0
	runes := []rune(part)
	for i := 1; i < len(runes); i++ {
		prev := runes[i-1]
		cur := runes[i]
		var next rune
		if i+1 < len(runes) {
			next = runes[i+1]
		}
		if isNameUpper(cur) && (isNameLower(prev) || isNameDigit(prev) || (isNameUpper(prev) && next != 0 && isNameLower(next))) {
			tokens = append(tokens, string(runes[start:i]))
			start = i
		}
	}
	tokens = append(tokens, string(runes[start:]))
	return tokens
}

func isNameUpper(r rune) bool {
	return r >= 'A' && r <= 'Z'
}

func isNameLower(r rune) bool {
	return r >= 'a' && r <= 'z'
}

func isNameDigit(r rune) bool {
	return r >= '0' && r <= '9'
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// detectDependentResources examines parameterized paths and identifies
// parent-child relationships. For example, /channels/{channel_id}/messages
// becomes a dependent resource of "channels", and deeper children can depend
// on already-detected dependent resources. When the same leaf appears under
// multiple parents (or collides with a top-level resource), each parent emits
// a sharded Name so its shard syncs to its own table.
func detectDependentResources(parameterized map[string]parameterizedEntry, syncable map[string]syncableMeta, shardedSubResources spec.SubResourceShards) []DependentResource {
	var deps []DependentResource
	knownParents := make(map[string]bool, len(syncable)+len(parameterized))
	for resource := range syncable {
		knownParents[resource] = true
	}
	depthByResource := map[string]int{}

	keys := sortedKeys(parameterized)
	for len(keys) > 0 {
		var next []string
		progressed := false
		for _, key := range keys {
			entry := parameterized[key]
			dep, ok := dependentResourceFromEntry(entry, knownParents, syncable, shardedSubResources)
			if !ok {
				next = append(next, key)
				continue
			}
			deps = append(deps, dep)
			knownParents[dep.Name] = true
			depthByResource[dep.Name] = depthByResource[dep.ParentResource] + 1
			if dep.Name == spec.ToSnakeCase(entry.name) {
				knownParents[spec.ToSnakeCase(entry.name)] = true
			}
			progressed = true
		}
		if !progressed {
			break
		}
		keys = next
	}
	sortDependentResources(deps, depthByResource)
	return deps
}

func uniquifyDependentResourceNames(deps []DependentResource, syncable map[string]syncableMeta) {
	originalNames := make([]string, len(deps))
	counts := make(map[string]int, len(deps))
	for i, dep := range deps {
		originalNames[i] = dep.Name
		counts[dep.Name]++
	}

	used := make(map[string]bool, len(syncable)+len(deps))
	for name := range syncable {
		used[name] = true
	}
	// flatSyncResources drops flat entries whose names match a dependent, so a
	// singleton that reuses a top-level name has to be renamed like a duplicate.
	for name, count := range counts {
		if _, collides := syncable[name]; count == 1 && !collides {
			used[name] = true
		}
	}

	for _, name := range sortedKeys(counts) {
		_, collides := syncable[name]
		if counts[name] < 2 && !collides {
			continue
		}
		indices := make([]int, 0, counts[name])
		for i := range deps {
			if deps[i].Name == name {
				indices = append(indices, i)
			}
		}
		sort.Slice(indices, func(i, j int) bool {
			left, right := deps[indices[i]], deps[indices[j]]
			if left.Path != right.Path {
				return left.Path < right.Path
			}
			return left.Method < right.Method
		})

		for _, index := range indices {
			candidate := dependentPathResourceName(deps[index])
			if candidate == "" {
				candidate = name
			}
			if used[candidate] {
				base := candidate
				if method := strings.ToLower(strings.TrimSpace(deps[index].Method)); method != "" {
					candidate = base + "_" + spec.ToSnakeCase(method)
				}
				for suffix := 2; used[candidate]; suffix++ {
					candidate = fmt.Sprintf("%s_%d", base, suffix)
				}
			}
			deps[index].Name = candidate
			used[candidate] = true
		}
	}
	updateDependentParentNames(deps, originalNames)
}

func updateDependentParentNames(deps []DependentResource, originalNames []string) {
	for i := range deps {
		if deps[i].parentPathLock || deps[i].parentPath == "" {
			continue
		}
		for j := range deps {
			if originalNames[j] != deps[i].ParentResource || deps[j].Path != deps[i].parentPath {
				continue
			}
			deps[i].ParentResource = deps[j].Name
			break
		}
	}
}

func dependentPathResourceName(dep DependentResource) string {
	segments := staticPathSegments(dep.Path)
	if len(segments) == 0 {
		return ""
	}
	return spec.ToSnakeCase(strings.Join(segments, "_"))
}

func metaSkipDependentSyncFanout(meta syncableMeta) bool {
	format := strings.ToLower(strings.TrimSpace(meta.ResponseFormat))
	return format == spec.ResponseFormatBinary || format == spec.ResponseFormatText
}

func addUnresolvedPathTemplateCollections(syncable map[string]syncableMeta, parameterized map[string]parameterizedEntry, deps []DependentResource) {
	dependentPaths := make(map[string]struct{}, len(deps))
	for _, dep := range deps {
		dependentPaths[dep.Path] = struct{}{}
	}
	for _, key := range sortedKeys(parameterized) {
		entry := parameterized[key]
		if _, ok := dependentPaths[entry.meta.Path]; ok {
			continue
		}
		if !isPathTemplateCollection(entry.meta.Path) && len(entry.queryKeyParams) == 0 {
			continue
		}
		meta := entry.meta
		meta.SkipDefaultSync = true
		addSyncableIfUnique(syncable, strings.ToLower(entry.name), meta)
	}
}

func sortDependentResources(deps []DependentResource, knownDepths map[string]int) {
	depthByResource := make(map[string]int, len(knownDepths)+len(deps))
	maps.Copy(depthByResource, knownDepths)
	byName := make(map[string]DependentResource, len(deps))
	for _, dep := range deps {
		byName[dep.Name] = dep
	}
	var depthOf func(string, map[string]bool) int
	depthOf = func(name string, visiting map[string]bool) int {
		if depth, ok := depthByResource[name]; ok {
			return depth
		}
		if visiting[name] {
			return 1
		}
		dep, ok := byName[name]
		if !ok {
			return 0
		}
		visiting[name] = true
		depth := depthOf(dep.ParentResource, visiting) + 1
		delete(visiting, name)
		depthByResource[name] = depth
		return depth
	}
	for _, dep := range deps {
		depthOf(dep.Name, map[string]bool{})
	}
	sort.Slice(deps, func(i, j int) bool {
		if depthByResource[deps[i].Name] != depthByResource[deps[j].Name] {
			return depthByResource[deps[i].Name] < depthByResource[deps[j].Name]
		}
		return deps[i].Name < deps[j].Name
	})
}

func dependentResourceFromEntry(entry parameterizedEntry, knownParents map[string]bool, syncable map[string]syncableMeta, shardedSubResources spec.SubResourceShards) (DependentResource, bool) {
	if metaSkipDependentSyncFanout(entry.meta) {
		return DependentResource{}, false
	}
	ctx, ok := dependentPathContext(entry, knownParents, shardedSubResources)
	if !ok {
		return DependentResource{}, false
	}
	keyField := parentIDFieldForDependent(ctx.parentResource, syncable)

	return DependentResource{
		Name:                     ctx.name,
		ParentResource:           ctx.parentResource,
		ParentIDParam:            dependentParentIDParam(entry.meta.Path, ctx.parentPathSegment, ctx.firstParam),
		Path:                     entry.meta.Path,
		Method:                   entry.meta.Method,
		Tier:                     entry.meta.Tier,
		PathParams:               dependentPathParams(entry.meta.Path, ctx.parentPathSegment, ctx.firstParam, keyField),
		parentPath:               dependentParentPath(entry.meta.Path, ctx.parentPathSegment),
		IDField:                  entry.meta.IDField,
		Critical:                 entry.meta.Critical,
		SinceParam:               entry.meta.SinceParam,
		SinceParamFormat:         entry.meta.SinceParamFormat,
		SupportsPagination:       entry.meta.SupportsPagination,
		PaginationCursorParam:    entry.meta.PaginationCursorParam,
		PaginationCursorType:     entry.meta.PaginationCursorType,
		PaginationNextCursorPath: entry.meta.PaginationNextCursorPath,
		PaginationLimitParam:     entry.meta.PaginationLimitParam,
		PaginationPageSize:       entry.meta.PaginationPageSize,
		PaginationInitialCursor:  entry.meta.PaginationInitialCursor,
		ResponseFormat:           entry.meta.ResponseFormat,
		UsesHTMLResponse:         entry.meta.UsesHTMLResponse,
		HTMLExtract:              entry.meta.HTMLExtract,
		BodyFields:               entry.meta.BodyFields,
		QueryParamDefaults:       entry.meta.QueryParamDefaults,
		RequiredQueryParams:      dropPathSatisfiedRequiredParams(entry.meta.Path, entry.meta.RequiredQueryParams),
		HiddenHistoryDefaults:    entry.meta.HiddenHistoryDefaults,
		IDWalkFilterParam:        entry.meta.IDWalkFilterParam,
		IDWalkLimitParam:         entry.meta.IDWalkLimitParam,
		IDWalkPageSize:           entry.meta.IDWalkPageSize,
		FieldSelector:            entry.meta.FieldSelector,
		Discriminator:            entry.meta.Discriminator,
	}, true
}

func parentIDFieldForDependent(parentResource string, syncable map[string]syncableMeta) string {
	if syncable == nil {
		return ""
	}
	if meta, ok := syncable[parentResource]; ok {
		return strings.TrimSpace(meta.IDField)
	}
	return ""
}

type dependentContext struct {
	name              string
	parentResource    string
	parentPathSegment string
	firstParam        string
}

func dependentPathContext(entry parameterizedEntry, knownParents map[string]bool, shardedSubResources spec.SubResourceShards) (dependentContext, bool) {
	firstParam, ok := firstPathParam(entry.meta.Path)
	if !ok {
		return queryParamDependentContext(entry, knownParents)
	}

	segments := pathSegments(entry.meta.Path)
	placeholderCount := len(orderedPathPlaceholders(entry.meta.Path))
	parentSegment := spec.ToSnakeCase(entry.parentName)
	childName := spec.ToSnakeCase(entry.name)
	forceShard := false
	if placeholderCount >= 2 {
		if childSegment, parent, ok := pathCollectionContext(segments); ok {
			childName = childSegment
			parentSegment = parent
			forceShard = true
		}
	}
	if parentSegment == "" {
		parentSegment = spec.ToSnakeCase(entry.parentName)
	}

	parentResource := resolvePathParentResource(parentSegment, segments, knownParents, shardedSubResources)
	if parentResource == "" {
		parentResource = resolveParentResourceName(entry.parentName, firstParam, knownParents)
	}
	if parentResource == "" {
		return dependentContext{}, false
	}

	name := childName
	if forceShard {
		name = spec.ShardedSubResourceTableName(parentResource, childName)
	} else if shardedSubResources.IsSharded(childName) {
		shardParent := parentResource
		if entry.parentName != "" {
			shardParent = entry.parentName
		}
		name = spec.ShardedSubResourceTableName(shardParent, childName)
	}
	if parentSegment == "" {
		parentSegment = parentResource
	}

	return dependentContext{
		name:              name,
		parentResource:    parentResource,
		parentPathSegment: parentSegment,
		firstParam:        firstParam,
	}, true
}

func queryParamDependentContext(entry parameterizedEntry, knownParents map[string]bool) (dependentContext, bool) {
	if len(entry.queryKeyParams) != 1 {
		return dependentContext{}, false
	}
	paramName := entry.queryKeyParams[0]
	parentResource := resolveParentResourceName(entry.parentName, paramName, knownParents)
	if parentResource == "" {
		return dependentContext{}, false
	}
	parentSegment := parentResource
	if entry.parentName != "" {
		if candidate := spec.ToSnakeCase(entry.parentName); knownParents[candidate] {
			parentSegment = candidate
		}
	}
	return dependentContext{
		name:              spec.ToSnakeCase(entry.name),
		parentResource:    parentResource,
		parentPathSegment: parentSegment,
		firstParam:        paramName,
	}, true
}

func pathCollectionContext(segments []string) (child, parent string, ok bool) {
	lastPlaceholder := -1
	for i, segment := range segments {
		if isPathPlaceholder(segment) {
			lastPlaceholder = i
		}
	}
	if lastPlaceholder < 0 {
		return "", "", false
	}
	childIndex := nextStaticSegmentIndex(segments, lastPlaceholder+1)
	parentIndex := previousStaticSegmentIndex(segments, lastPlaceholder-1)
	if childIndex < 0 || parentIndex < 0 {
		return "", "", false
	}
	return spec.ToSnakeCase(segments[childIndex]), spec.ToSnakeCase(segments[parentIndex]), true
}

func resolvePathParentResource(parentSegment string, segments []string, knownParents map[string]bool, shardedSubResources spec.SubResourceShards) string {
	if parentSegment == "" {
		return ""
	}
	if knownParents[parentSegment] {
		return parentSegment
	}
	parentIndex := lastStaticSegmentIndex(segments, parentSegment)
	if parentIndex < 0 {
		return ""
	}
	ancestorIndex := previousStaticSegmentIndex(segments, parentIndex-1)
	if ancestorIndex >= 0 {
		candidate := spec.ShardedSubResourceTableName(segments[ancestorIndex], parentSegment)
		if knownParents[candidate] {
			return candidate
		}
	}
	if shardedSubResources.IsSharded(parentSegment) && ancestorIndex >= 0 {
		candidate := spec.ShardedSubResourceTableName(segments[ancestorIndex], parentSegment)
		if knownParents[candidate] {
			return candidate
		}
	}
	return ""
}

// applySpecWalkers merges spec-declared walker configs (Endpoint.Walker,
// populated from the `walker:` internal-YAML field or the `x-pp-sync-walker`
// OpenAPI operation extension) into the dependent-sync set. For each endpoint
// with a non-nil walker, the function either augments the matching
// auto-detected DependentResource (carrying ParentResource, ParentIDParam,
// and KeyField overrides through) or synthesizes a new entry when
// auto-detection missed the link — covering paths where the placeholder name
// does not match a parent resource, or paths with the placeholder in a
// matrix or query parameter that resolveParentResource cannot map.
//
// Walker configs that fail validation are dropped with a stderr warning
// rather than silently. Three checks fail:
//
//   - parent is not a syncable resource: typo or stale spec; without a flat-
//     list parent endpoint there is nothing to iterate.
//   - the child path has 2+ {placeholders} and key_param is not declared
//     explicitly: firstPathParam returns the first placeholder, which on a
//     2-deep path is the parent slot, almost always wrong.
//   - the child path has 0 placeholders and key_param is not declared (the
//     walker would bind via matrix/query but has no slot named).
//
// Existing dependent entries are matched by ("GET "+path) tuple — walker is
// sync-only and GET-only, and a path-only key would collide if two endpoints
// share a path across resources or methods.
//
// Synthesized entries derive Name from spec.ToSnakeCase(resourceName), not
// from the endpoint-map key, so a walker that re-declares an already-auto-
// detected path doesn't create a parallel entry under a different Name.
// All other per-endpoint fields (Tier, IDField, Critical, SinceParam,
// Discriminator) flow through metaFromEndpoint so the synthesized entry
// matches what detectDependentResources would have produced — incremental
// sync, tier routing, and discriminator dispatch all work the same.
//
// Entries without a walker pass through unchanged.
func applySpecWalkers(s *spec.APISpec, deps []DependentResource, syncable map[string]syncableMeta, types map[string]spec.TypeDef, resourceNameIndex map[string]string) []DependentResource {
	if s == nil {
		return deps
	}
	byPath := make(map[string]int, len(deps))
	for i, d := range deps {
		byPath["GET "+d.Path] = i
	}
	var walk func(name string, r spec.Resource)
	walk = func(resourceName string, r spec.Resource) {
		for endpointName, e := range r.Endpoints {
			if e.Walker == nil {
				continue
			}
			if optIn, _ := spec.EffectiveSyncMembership(r, e); optIn {
				e.Syncable = true
			}
			// A walker names the parent to iterate. It does not turn a
			// search index into a bulk collection.
			if liveSearchIndexExcludedFromSync(e) {
				continue
			}
			parent := strings.ToLower(strings.TrimSpace(e.Walker.Parent))
			if _, ok := syncable[parent]; !ok {
				writeProfilerWarning(
					"warning: walker on %s.%s: parent %q is not a syncable resource; ignoring\n",
					resourceName, endpointName, e.Walker.Parent)
				continue
			}
			keyParam := strings.TrimSpace(e.Walker.KeyParam)
			if keyParam == "" {
				placeholders := countPathPlaceholders(e.Path)
				switch placeholders {
				case 1:
					if p, ok := firstPathParam(e.Path); ok {
						keyParam = p
					}
				case 0:
					writeProfilerWarning(
						"warning: walker on %s.%s: path %q has no {placeholder}; declare key_param explicitly\n",
						resourceName, endpointName, e.Path)
					continue
				default:
					writeProfilerWarning(
						"warning: walker on %s.%s: path %q has %d placeholders; declare key_param explicitly\n",
						resourceName, endpointName, e.Path, placeholders)
					continue
				}
			}
			keyField := strings.TrimSpace(e.Walker.KeyField)
			if keyField == "" {
				keyField = parentIDFieldForDependent(parent, syncable)
			}
			lookupKey := "GET " + e.Path
			if idx, ok := byPath[lookupKey]; ok {
				deps[idx].ParentResource = parent
				deps[idx].parentPath = ""
				deps[idx].parentPathLock = true
				if keyParam != "" {
					deps[idx].ParentIDParam = keyParam
				}
				deps[idx].KeyField = keyField
				deps[idx].PathParams = dependentPathParams(e.Path, parent, deps[idx].ParentIDParam, keyField)
				continue
			}
			meta := metaFromEndpoint(s, resourceName, r, e, types, resourceNameIndex)
			if metaSkipDependentSyncFanout(meta) {
				continue
			}
			deps = append(deps, DependentResource{
				Name:                     spec.ToSnakeCase(resourceName),
				ParentResource:           parent,
				ParentIDParam:            keyParam,
				Path:                     e.Path,
				parentPathLock:           true,
				Method:                   meta.Method,
				Tier:                     meta.Tier,
				PathParams:               dependentPathParams(e.Path, parent, keyParam, keyField),
				IDField:                  meta.IDField,
				Critical:                 meta.Critical,
				SinceParam:               meta.SinceParam,
				SinceParamFormat:         meta.SinceParamFormat,
				SupportsPagination:       meta.SupportsPagination,
				PaginationCursorParam:    meta.PaginationCursorParam,
				PaginationCursorType:     meta.PaginationCursorType,
				PaginationNextCursorPath: meta.PaginationNextCursorPath,
				PaginationLimitParam:     meta.PaginationLimitParam,
				PaginationPageSize:       meta.PaginationPageSize,
				PaginationInitialCursor:  meta.PaginationInitialCursor,
				ResponseFormat:           meta.ResponseFormat,
				UsesHTMLResponse:         meta.UsesHTMLResponse,
				HTMLExtract:              meta.HTMLExtract,
				BodyFields:               meta.BodyFields,
				QueryParamDefaults:       meta.QueryParamDefaults,
				RequiredQueryParams:      dropPathSatisfiedRequiredParams(e.Path, meta.RequiredQueryParams),
				HiddenHistoryDefaults:    meta.HiddenHistoryDefaults,
				IDWalkFilterParam:        meta.IDWalkFilterParam,
				IDWalkLimitParam:         meta.IDWalkLimitParam,
				IDWalkPageSize:           meta.IDWalkPageSize,
				FieldSelector:            meta.FieldSelector,
				Discriminator:            meta.Discriminator,
				KeyField:                 keyField,
			})
			byPath[lookupKey] = len(deps) - 1
		}
		for subName, sub := range r.SubResources {
			walk(subName, sub)
		}
	}
	for name, r := range s.Resources {
		walk(name, r)
	}
	sortDependentResources(deps, nil)
	return deps
}

func dependentPathParams(path, parentResource, keyParam, keyField string) []DependentPathParam {
	placeholders := orderedPathPlaceholders(path)
	fields := dependentPathParamFields(path, parentResource)
	params := make([]DependentPathParam, 0, len(placeholders)+1)
	seen := make(map[string]bool, len(placeholders)+1)
	for _, placeholder := range placeholders {
		field := fields[placeholder]
		if placeholder == keyParam && keyField != "" {
			field = spec.ToSnakeCase(keyField)
		}
		if field == "" {
			field = spec.ToSnakeCase(placeholder)
		}
		params = append(params, DependentPathParam{
			Param: placeholder,
			Field: field,
		})
		seen[placeholder] = true
	}
	// key_param that is not a {placeholder} is a query (or matrix) parent
	// key. Keep it on the dependent so generated sync can put the value
	// into the request params map instead of dropping it.
	if keyParam != "" && !seen[keyParam] {
		field := "id"
		if keyField != "" {
			field = spec.ToSnakeCase(keyField)
		}
		params = append(params, DependentPathParam{
			Param: keyParam,
			Field: field,
		})
	}
	return params
}

func dependentParentIDParam(path, parentResource, fallback string) string {
	for _, pathParam := range dependentPathParams(path, parentResource, fallback, "") {
		if pathParam.Field == "id" {
			return pathParam.Param
		}
	}
	return fallback
}

func dependentParentPath(path, parentSegment string) string {
	segments := pathSegments(path)
	index := lastStaticSegmentIndex(segments, spec.ToSnakeCase(parentSegment))
	if index < 0 {
		return ""
	}
	return "/" + strings.Join(segments[:index+1], "/")
}

// parentFieldIrregulars maps plural parent resource names whose singular form a
// naive TrimSuffix("s") would mangle to the correct singular field. The "-ies →
// -y" class is handled by rule below; this table is for the residual irregulars.
var parentFieldIrregulars = map[string]string{
	"statuses":  "status",
	"addresses": "address",
	"buses":     "bus",
	"classes":   "class",
	"indexes":   "index",
	"indices":   "index",
	"matrices":  "matrix",
	"people":    "person",
}

// singularParentField maps a plural parent resource name to the singular field
// the API body carries for that parent (e.g. "projects" → "project"). Mirrors
// the childScopeColumnSources convention used by deriveScopeColumns in the store.
// A bare TrimSuffix("s") mangles irregular plurals ("categories" → "categorie"),
// which would silently break reconciliation (json_extract on a wrong path returns
// NULL for every row, so ReconcilePartition sweeps nothing). Guard the common
// English classes: an explicit irregulars table, then the "-ies → -y" rule, then
// the regular "-s" trim. Genuinely irregular forms outside the table still fall
// through to TrimSuffix, so a future spec with an exotic plural should add it here.
func singularParentField(parentResource string) string {
	if s, ok := parentFieldIrregulars[parentResource]; ok {
		return s
	}
	// "categories" → "category", "activities" → "activity". Guard length so a
	// 3-letter "-ies" word (none in practice) can't underflow to "".
	if strings.HasSuffix(parentResource, "ies") && len(parentResource) > 4 {
		return strings.TrimSuffix(parentResource, "ies") + "y"
	}
	return strings.TrimSuffix(parentResource, "s")
}

// genericScopeJSONPath is the child JSON path per-parent reconcile filters on.
// Sync always stamps parent_id. The singular parent name is only a real column
// when the child item schema declares that field as a scalar.
func genericScopeJSONPath(s *spec.APISpec, dep DependentResource) string {
	if name := declaredScalarScopeField(s, dep); name != "" {
		return "$." + name
	}
	return "$.parent_id"
}

func declaredScalarScopeField(s *spec.APISpec, dep DependentResource) string {
	singular := singularParentField(dep.ParentResource)
	if s == nil || singular == "" {
		return ""
	}
	item := responseItemForPath(s, dep.Path, dep.Method)
	typ, ok := s.Types[item]
	if !ok {
		return ""
	}
	for _, field := range typ.Fields {
		if strings.EqualFold(field.Name, singular) && scalarSchemaType(field.Type) {
			return field.Name
		}
	}
	return ""
}

func scalarSchemaType(typ string) bool {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "", "string", "int", "integer", "number", "float", "float32", "float64", "double", "bool", "boolean", "int32", "int64", "long":
		return true
	default:
		return false
	}
}

func responseItemForPath(s *spec.APISpec, path, method string) string {
	ep, ok := endpointByPathMethod(s, path, method)
	if !ok {
		return ""
	}
	return ep.Response.Item
}

func endpointByPathMethod(s *spec.APISpec, path, method string) (spec.Endpoint, bool) {
	if s == nil || path == "" {
		return spec.Endpoint{}, false
	}
	method = strings.ToUpper(strings.TrimSpace(method))
	var found spec.Endpoint
	var ok bool
	var walk func(spec.Resource)
	walk = func(r spec.Resource) {
		names := make([]string, 0, len(r.Endpoints))
		for name := range r.Endpoints {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			ep := r.Endpoints[name]
			if ep.Path != path {
				continue
			}
			if method != "" && ep.Method != "" && strings.ToUpper(ep.Method) != method {
				continue
			}
			if !ok {
				found = ep
				ok = true
			}
		}
		subNames := make([]string, 0, len(r.SubResources))
		for name := range r.SubResources {
			subNames = append(subNames, name)
		}
		sort.Strings(subNames)
		for _, name := range subNames {
			walk(r.SubResources[name])
		}
	}
	resourceNames := make([]string, 0, len(s.Resources))
	for name := range s.Resources {
		resourceNames = append(resourceNames, name)
	}
	sort.Strings(resourceNames)
	for _, name := range resourceNames {
		walk(s.Resources[name])
	}
	return found, ok
}

// dropUnbindableMultiPlaceholderDependents removes auto-detected children
// whose path placeholders collapse onto one parent field. Distinct fields
// stay, including fields the parent response does not declare. Explicit
// walkers stay.
func dropUnbindableMultiPlaceholderDependents(s *spec.APISpec, deps []DependentResource) []DependentResource {
	kept := make([]DependentResource, 0, len(deps))
	for _, dep := range deps {
		placeholders := pathPlaceholdersForBinding(s, dep.Path)
		bound := distinctPathFields(dep, placeholders)
		if dep.parentPathLock || len(placeholders) < 2 || bound >= len(placeholders) {
			kept = append(kept, dep)
			continue
		}
		writeProfilerWarning(
			"warning: dependent sync on %s: path %q has %d placeholders and %d can be bound from parent %q; declare x-pp-sync-walker with key_param\n",
			dep.Name, dep.Path, len(placeholders), bound, dep.ParentResource)
	}
	return kept
}

func pathPlaceholdersForBinding(s *spec.APISpec, path string) []string {
	names := orderedPathPlaceholders(path)
	if s == nil || len(s.EndpointTemplateVars) == 0 {
		return names
	}
	out := make([]string, 0, len(names))
	for _, name := range names {
		if s.IsEndpointTemplateVar(name) {
			continue
		}
		out = append(out, name)
	}
	return out
}

func distinctPathFields(dep DependentResource, placeholders []string) int {
	fieldByParam := make(map[string]string, len(dep.PathParams))
	for _, pathParam := range dep.PathParams {
		fieldByParam[pathParam.Param] = pathParam.Field
	}
	seen := map[string]struct{}{}
	for _, name := range placeholders {
		field := fieldByParam[name]
		if field == "" {
			continue
		}
		seen[field] = struct{}{}
	}
	return len(seen)
}

func dependentPathParamFields(path, parentResource string) map[string]string {
	fields := map[string]string{}
	segments := pathSegments(path)
	parentSegmentIndex := -1
	childSegmentIndex := -1
	normalizedParent := spec.ToSnakeCase(parentResource)
	for i, segment := range segments {
		if isPathPlaceholder(segment) {
			continue
		}
		if spec.ToSnakeCase(segment) == normalizedParent {
			parentSegmentIndex = i
			childSegmentIndex = nextStaticSegmentIndex(segments, i+1)
		}
	}

	parentIdentityParams := map[string]bool{}
	if parentSegmentIndex >= 0 {
		for i := parentSegmentIndex + 1; i < len(segments); i++ {
			if i == childSegmentIndex {
				break
			}
			if isPathPlaceholder(segments[i]) {
				parentIdentityParams[strings.TrimSuffix(strings.TrimPrefix(segments[i], "{"), "}")] = true
			}
		}
	}
	parentUsesCompositeIdentity := len(parentIdentityParams) > 1

	lastStatic := ""
	for _, segment := range segments {
		if isPathPlaceholder(segment) {
			param := strings.TrimSuffix(strings.TrimPrefix(segment, "{"), "}")
			switch {
			case parentIdentityParams[param] && !parentUsesCompositeIdentity:
				fields[param] = dependentIdentityField(param)
			case parentIdentityParams[param] && parentUsesCompositeIdentity:
				fields[param] = spec.ToSnakeCase(param)
			case lastStatic != "":
				fields[param] = spec.ToSnakeCase(lastStatic) + "_id"
			default:
				fields[param] = spec.ToSnakeCase(param)
			}
			continue
		}
		lastStatic = segment
	}
	return fields
}

func dependentIdentityField(param string) string {
	field := spec.ToSnakeCase(param)
	switch {
	case field == "id" || strings.HasSuffix(field, "_id") || strings.HasSuffix(param, "Id") || strings.HasSuffix(param, "ID"):
		return "id"
	case strings.HasSuffix(field, "_slug"):
		return "slug"
	case strings.HasSuffix(field, "_name"):
		return "name"
	case strings.HasSuffix(field, "_key"):
		return "key"
	default:
		return field
	}
}

func orderedPathPlaceholders(path string) []string {
	var params []string
	seen := map[string]bool{}
	for i := 0; i < len(path); i++ {
		if path[i] != '{' {
			continue
		}
		j := strings.IndexByte(path[i:], '}')
		if j < 0 {
			break
		}
		param := path[i+1 : i+j]
		if param != "" && !seen[param] {
			params = append(params, param)
			seen[param] = true
		}
		i += j
	}
	return params
}

func isPathPlaceholder(segment string) bool {
	return strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") && len(segment) > 2
}

func pathSegments(path string) []string {
	if strings.Trim(path, "/") == "" {
		return nil
	}
	return strings.Split(strings.Trim(path, "/"), "/")
}

func isPathTemplateCollection(path string) bool {
	segments := pathSegments(path)
	if len(segments) == 0 || !strings.Contains(path, "{") {
		return false
	}
	return !isPathPlaceholder(segments[len(segments)-1])
}

func nextStaticSegmentIndex(segments []string, start int) int {
	for i := start; i < len(segments); i++ {
		if !isPathPlaceholder(segments[i]) {
			return i
		}
	}
	return -1
}

func previousStaticSegmentIndex(segments []string, start int) int {
	for i := min(start, len(segments)-1); i >= 0; i-- {
		if !isPathPlaceholder(segments[i]) {
			return i
		}
	}
	return -1
}

func lastStaticSegmentIndex(segments []string, normalized string) int {
	for i, segment := range slices.Backward(segments) {
		if isPathPlaceholder(segment) {
			continue
		}
		if spec.ToSnakeCase(segment) == normalized {
			return i
		}
	}
	return -1
}

// countPathPlaceholders counts the number of `{name}` substitution slots in
// a path template. Used by applySpecWalkers to decide whether
// firstPathParam's default is safe (single-placeholder path) or ambiguous
// (zero or 2+).
func countPathPlaceholders(path string) int {
	n := 0
	for i := 0; i < len(path); i++ {
		if path[i] != '{' {
			continue
		}
		j := strings.IndexByte(path[i:], '}')
		if j < 0 {
			break
		}
		n++
		i += j
	}
	return n
}

// firstPathParam returns the name of the first {param} in a path template.
func firstPathParam(path string) (string, bool) {
	start := strings.Index(path, "{")
	end := strings.Index(path, "}")
	if start < 0 || end < 0 || end <= start {
		return "", false
	}
	return path[start+1 : end], true
}

// resolveParentResourceName picks a parent name that matches a known flat or
// already-detected dependent resource.
// Prefers the spec-walk parent (correct for multi-param paths like
// /repos/{owner}/{repo}/commits) and falls back to stripping Id/_id from the
// path param. Returns "" when no candidate matches.
func resolveParentResourceName(walkParent, paramName string, knownParents map[string]bool) string {
	if walkParent != "" {
		candidate := strings.ToLower(walkParent)
		if knownParents[candidate] {
			return candidate
		}
	}
	stem := paramName
	stem = strings.TrimSuffix(stem, "_id")
	stem = strings.TrimSuffix(stem, "Id")
	stem = strings.TrimSuffix(stem, "ID")
	stem = strings.ToLower(stem)
	for _, candidate := range []string{stem, stem + "s", stem + "es"} {
		if knownParents[candidate] {
			return candidate
		}
	}
	return ""
}

// syncableMeta carries the chosen list endpoint's metadata while the profiler
// is still selecting between candidates (e.g., flat vs. paginated). It is
// converted into a SyncableResource at the end of Profile().
type syncableMeta struct {
	Path                     string
	Method                   string
	Tier                     string
	SkipDefaultSync          bool
	SkipAutoRefresh          bool
	IDField                  string
	Critical                 bool
	SinceParam               string
	SinceParamFormat         string
	SupportsPagination       bool
	PaginationCursorParam    string
	PaginationCursorType     string
	PaginationNextCursorPath string
	PaginationLimitParam     string
	PaginationPageSize       int
	PaginationInitialCursor  string
	PaginationSortParam      string
	PaginationSortValue      string
	PaginationSortField      string
	ResponseFormat           string
	UsesHTMLResponse         bool
	HTMLExtract              *spec.HTMLExtract
	BodyFields               []SyncBodyField
	QueryParamDefaults       []SyncQueryParamDefault
	RequiredQueryParams      []string
	HiddenHistoryDefaults    []SyncQueryParamDefault
	IDWalkFilterParam        string
	IDWalkLimitParam         string
	IDWalkPageSize           int
	FieldSelector            FieldSelector
	Discriminator            DiscriminatorDispatch
	ResponseItem             string
	QueryEntity              string
	TenantScopeColumn        string
	HydratePath              string
	HydrateIDParam           string
	MembershipField          string
}

type syncableCandidate struct {
	endpointName string
	meta         syncableMeta
}

// parameterizedEntry pairs a parameterized list endpoint with the parent
// resource it was discovered under during the spec walk. parentName is
// empty for top-level resources whose paths happen to be parameterized;
// detectDependentResources then falls back to the path-param heuristic.
type parameterizedEntry struct {
	name           string
	parentName     string
	meta           syncableMeta
	queryKeyParams []string
}

// metaFromEndpoint extracts the IDField and Critical fields a parser populated
// from path-item-level extensions (or, for IDField, from response-schema
// inference). Keeps the per-endpoint plumbing in one place so future profiler
// fields propagate uniformly.
func metaFromEndpoint(s *spec.APISpec, resourceName string, resource spec.Resource, e spec.Endpoint, types map[string]spec.TypeDef, resourceNameIndex map[string]string) syncableMeta {
	idWalkFilterParam, idWalkLimitParam, idWalkPageSize := detectIDWalkParams(e)
	sinceParam, sinceParamFormat := detectEndpointSinceParamAndFormat(e, types)
	paginationCursorParam, paginationCursorType, paginationLimitParam, paginationPageSize := syncPaginationDefaultsFromEndpoint(e)
	paginationSortParam, paginationSortValue := detectEndpointSyncSort(e)
	paginationSortField := temporalSortField(paginationSortValue)
	nextCursorPath := ""
	if e.Pagination != nil {
		nextCursorPath = strings.TrimSpace(e.Pagination.NextCursorPath)
	}
	hydratePath, hydrateIDParam := scalarIDHydrationTarget(s, resourceName, e, types)
	syncOwned := syncOwnedParams{
		cursor:     paginationCursorParam,
		cursorType: paginationCursorType,
		limit:      paginationLimitParam,
		idWalk:     idWalkLimitParam,
		since:      sinceParam,
		sort:       paginationSortParam,
		dateRange:  syncDateRangeParamNames,
	}
	queryParamSeed := syncQueryParamSeedFromEndpoint(e, syncOwned)
	_, optOut := spec.EffectiveSyncMembership(resource, e)
	skipDefault := isAuthTaggedEndpoint(e) || hasTypedResponseWithoutRuntimeID(resourceName, e, types) || e.LacksJSONSyncEnumeration()
	if optOut {
		skipDefault = true
	}
	return syncableMeta{
		Path:                     e.Path,
		Method:                   strings.ToUpper(e.Method),
		Tier:                     s.EffectiveTier(resource, e),
		SkipDefaultSync:          skipDefault,
		SkipAutoRefresh:          optOut,
		IDField:                  e.IDField,
		Critical:                 e.Critical,
		SinceParam:               sinceParam,
		SinceParamFormat:         sinceParamFormat,
		SupportsPagination:       endpointSupportsPagination(e),
		PaginationCursorParam:    paginationCursorParam,
		PaginationCursorType:     paginationCursorType,
		PaginationNextCursorPath: nextCursorPath,
		PaginationLimitParam:     paginationLimitParam,
		PaginationPageSize:       paginationPageSize,
		PaginationInitialCursor:  syncPaginationInitialCursorFromEndpoint(e, paginationCursorParam, paginationCursorType),
		PaginationSortParam:      paginationSortParam,
		PaginationSortValue:      paginationSortValue,
		PaginationSortField:      paginationSortField,
		ResponseFormat:           e.EffectiveResponseFormat(),
		UsesHTMLResponse:         e.UsesHTMLResponse(),
		HTMLExtract:              e.HTMLExtract,
		BodyFields:               syncBodyFieldsFromEndpoint(e),
		QueryParamDefaults:       queryParamSeed.Defaults,
		RequiredQueryParams:      requiredSyncQueryParamsFromEndpoint(e, syncOwned, e.Path),
		HiddenHistoryDefaults:    queryParamSeed.HiddenHistory,
		IDWalkFilterParam:        idWalkFilterParam,
		IDWalkLimitParam:         idWalkLimitParam,
		IDWalkPageSize:           idWalkPageSize,
		FieldSelector:            detectEndpointFieldSelector(e),
		Discriminator:            discriminatorDispatchForEndpoint(e, types, resourceNameIndex),
		ResponseItem:             e.Response.Item,
		QueryEntity:              queryEntityForEndpoint(s, e),
		TenantScopeColumn:        e.TenantScopeColumn,
		HydratePath:              hydratePath,
		HydrateIDParam:           hydrateIDParam,
		MembershipField:          e.MembershipField,
	}
}

func hasScalarIDHydrationTarget(s *spec.APISpec, resourceName string, endpoint spec.Endpoint, types map[string]spec.TypeDef) bool {
	path, _ := scalarIDHydrationTarget(s, resourceName, endpoint, types)
	return path != ""
}

func scalarIDHydrationTarget(s *spec.APISpec, resourceName string, endpoint spec.Endpoint, types map[string]spec.TypeDef) (string, string) {
	if s == nil || !isScalarIDListShape(endpoint, types) {
		return "", ""
	}
	type candidate struct {
		path  string
		param string
		score int
	}
	var candidates []candidate
	walkResources(s.Resources, func(name string, resource spec.Resource) {
		for _, epName := range sortedKeys(resource.Endpoints) {
			ep := resource.Endpoints[epName]
			if strings.EqualFold(ep.Path, endpoint.Path) || !strings.EqualFold(ep.Method, "GET") {
				continue
			}
			placeholders := orderedPathPlaceholders(ep.Path)
			if len(placeholders) != 1 || ep.Response.Type != "object" {
				continue
			}
			score := hydrationTargetScore(resourceName, name, epName, ep)
			if score == 0 {
				continue
			}
			candidates = append(candidates, candidate{
				path:  ep.Path,
				param: placeholders[0],
				score: score,
			})
		}
	})
	if len(candidates) == 0 {
		return "", ""
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		return candidates[i].path < candidates[j].path
	})
	return candidates[0].path, candidates[0].param
}

func isScalarIDListShape(endpoint spec.Endpoint, types map[string]spec.TypeDef) bool {
	if !strings.EqualFold(endpoint.Method, "GET") {
		return false
	}
	if isScalarItemArray(endpoint.Response) {
		return true
	}
	if endpoint.Response.Type != "object" || endpoint.Response.Item == "" || endpoint.IDField != "" {
		return false
	}
	typeDef, ok := lookupTypeDef(endpoint.Response.Item, types)
	if !ok {
		return false
	}
	for _, field := range typeDef.Fields {
		if strings.EqualFold(field.Name, "items") && strings.EqualFold(field.Type, "array") {
			return true
		}
	}
	return false
}

func hydrationTargetScore(listResourceName, targetResourceName, endpointName string, endpoint spec.Endpoint) int {
	score := 0
	targetNames := append(hydrationNameVariants(listResourceName), "item")
	for _, segment := range staticPathSegments(endpoint.Path) {
		pathMatched := false
		for _, variant := range hydrationNameVariants(segment) {
			if slices.Contains(targetNames, variant) || variant == "item" {
				pathMatched = true
				break
			}
		}
		if pathMatched {
			score += 4
			break
		}
	}
	for _, value := range []string{targetResourceName, endpointName} {
		for _, variant := range hydrationNameVariants(value) {
			if slices.Contains(targetNames, variant) || variant == "item" {
				score += 2
				break
			}
		}
	}
	if score > 0 && endpoint.IDField != "" {
		score++
	}
	return score
}

func hydrationNameVariants(name string) []string {
	seen := map[string]struct{}{}
	var variants []string
	for _, variant := range nameVariants(name) {
		addHydrationVariant(variant, seen, &variants)
		if stem := stripHydrationVerbPrefix(variant); stem != variant {
			for _, stemVariant := range nameVariants(stem) {
				addHydrationVariant(stemVariant, seen, &variants)
			}
		}
	}
	return variants
}

func addHydrationVariant(variant string, seen map[string]struct{}, variants *[]string) {
	normalized := normalizeSyncResourceSegment(variant)
	if normalized == "" {
		return
	}
	if _, ok := seen[normalized]; ok {
		return
	}
	seen[normalized] = struct{}{}
	*variants = append(*variants, normalized)
}

func stripHydrationVerbPrefix(name string) string {
	normalized := normalizeSyncResourceSegment(name)
	for _, verb := range []string{"list", "get", "fetch", "find", "search", "query", "browse"} {
		if after, ok := strings.CutPrefix(normalized, verb+"-"); ok && after != "" {
			return after
		}
	}
	return normalized
}

// queryEntityForEndpoint returns the SQL-query entity name for a list endpoint
// when the API declares a query_sync hint and this endpoint reads through the
// shared query path with an entity-named envelope. The entity is the
// Response.Item type (e.g. "Customer"), falling back to the ResponsePath leaf
// (e.g. "QueryResponse.Customer" -> "Customer"). Returns "" for non-query
// endpoints and for raw passthrough resources on the same path that declare no
// ResponsePath, so they never get a bogus query injection.
func queryEntityForEndpoint(s *spec.APISpec, e spec.Endpoint) string {
	if s == nil || s.QuerySync == nil || e.Path != s.QuerySync.Path || e.ResponsePath == "" {
		return ""
	}
	if e.Response.Item != "" {
		return e.Response.Item
	}
	if i := strings.LastIndex(e.ResponsePath, "."); i >= 0 {
		return e.ResponsePath[i+1:]
	}
	return ""
}

func hasTypedResponseWithoutRuntimeID(resourceName string, endpoint spec.Endpoint, types map[string]spec.TypeDef) bool {
	if endpoint.IDField != "" || endpoint.Response.Item == "" {
		return false
	}
	typeDef, ok := lookupTypeDef(endpoint.Response.Item, types)
	if !ok {
		return false
	}
	return !typeDefHasRuntimeIDField(resourceName, typeDef)
}

func typeDefHasRuntimeIDField(resourceName string, typeDef spec.TypeDef) bool {
	fieldNames := make(map[string]struct{}, len(typeDef.Fields))
	for _, field := range typeDef.Fields {
		fieldNames[normalizeName(spec.ToSnakeCase(field.Name))] = struct{}{}
	}
	for _, key := range []string{"id", "gid", "sid", "uid", "uuid", "guid", "slug", "key", "code"} {
		if _, ok := fieldNames[key]; ok {
			return true
		}
	}
	for _, base := range resourceIDBaseNames(resourceName) {
		for _, suffix := range []string{"_id", "_code", "_key", "_slug"} {
			if _, ok := fieldNames[base+suffix]; ok {
				return true
			}
		}
	}
	return false
}

func resourceIDBaseNames(resourceName string) []string {
	normalized := normalizeName(spec.ToSnakeCase(resourceName))
	if normalized == "" {
		return nil
	}
	bases := []string{normalized}
	if stripped, ok := strings.CutPrefix(normalized, "get_"); ok && stripped != "" {
		bases = append(bases, stripped)
	}

	out := make([]string, 0, len(bases)*2)
	seen := map[string]struct{}{}
	add := func(base string) {
		if base == "" {
			return
		}
		if _, ok := seen[base]; ok {
			return
		}
		seen[base] = struct{}{}
		out = append(out, base)
	}
	for _, base := range bases {
		add(base)
		add(singularizeResourceIDBase(base))
	}
	return out
}

func singularizeResourceIDBase(base string) string {
	if base == "" {
		return ""
	}
	idx := strings.LastIndex(base, "_")
	prefix, last := "", base
	if idx >= 0 {
		prefix, last = base[:idx+1], base[idx+1:]
	}
	irregulars := map[string]string{
		"properties": "property",
		"companies":  "company",
		"categories": "category",
		"entries":    "entry",
		"statuses":   "status",
		"addresses":  "address",
		"analyses":   "analysis",
		"movies":     "movie",
		"series":     "series",
		"matrices":   "matrix",
		"indices":    "index",
		"vertices":   "vertex",
	}
	if singular, ok := irregulars[last]; ok {
		return prefix + singular
	}
	switch {
	case strings.HasSuffix(last, "ies") && len(last) > 3:
		return prefix + last[:len(last)-3] + "y"
	case strings.HasSuffix(last, "ses"), strings.HasSuffix(last, "xes"), strings.HasSuffix(last, "zes"):
		return prefix + last[:len(last)-2]
	case strings.HasSuffix(last, "s") && !strings.HasSuffix(last, "ss") && len(last) > 1:
		return prefix + last[:len(last)-1]
	default:
		return base
	}
}

func isAuthTaggedEndpoint(endpoint spec.Endpoint) bool {
	for _, tag := range endpoint.Tags {
		switch strings.ToLower(strings.TrimSpace(tag)) {
		case "auth", "authentication", "authorization", "oauth", "oauth2":
			return true
		}
	}
	return false
}

func syncBodyFieldsFromEndpoint(endpoint spec.Endpoint) []SyncBodyField {
	if !strings.EqualFold(endpoint.Method, "POST") || len(endpoint.Body) == 0 {
		return nil
	}
	fields := make([]SyncBodyField, 0, len(endpoint.Body))
	for _, param := range endpoint.Body {
		field := SyncBodyField{Name: param.Name, WireName: param.BodyWireName(), Type: param.Type}
		if defaultValue, ok := syncBodyDefault(param); ok {
			field.Default = defaultValue
			field.HasDefault = true
		}
		fields = append(fields, field)
	}
	return fields
}

// syncOwnedParams names the query keys the generated syncer assigns itself.
// Sync decides per run whether to send each one, and several are assigned only
// inside a conditional: the since filter and its companion sort go on the wire
// only when an incremental watermark applies, the date range only when the
// operator passed one, and a token cursor only after page one. A spec default
// seeded into one of those keys would survive the branch where sync withheld
// it. Offset and page cursors are the exception: when the parameter is
// required or declares a default, page one must send that position, so the
// default stays seedable and the page loop advances from the same value.
type syncOwnedParams struct {
	cursor     string
	cursorType string
	limit      string
	idWalk     string
	since      string
	sort       string
	dateRange  []string
}

// keys flattens the reserved names to the lowercased form the seeding filter
// compares against.
func (o syncOwnedParams) keys() map[string]struct{} {
	names := []string{o.limit, o.idWalk, o.since, o.sort}
	if !o.seedsFirstPageCursor() {
		names = append(names, o.cursor)
	}
	names = append(names, o.dateRange...)
	return lowerSyncParamNames(names)
}

// alwaysAssignedKeys are the paging keys the page loop puts on every request.
// Offset and page cursors stay off this set: page one sends them only when
// the parameter is required or has a default, so a required one must remain
// in the missing-param guard. Token cursors stay included so a required
// opaque cursor does not skip the resource; page one still omits the token.
// since, sort, and date-range stay off this set because sync only sends them
// inside a conditional.
func (o syncOwnedParams) alwaysAssignedKeys() map[string]struct{} {
	names := []string{o.limit, o.idWalk}
	if !o.seedsFirstPageCursor() {
		names = append(names, o.cursor)
	}
	return lowerSyncParamNames(names)
}

func (o syncOwnedParams) seedsFirstPageCursor() bool {
	return o.cursorType == "offset" || o.cursorType == "page"
}

func (o syncOwnedParams) isFirstPageCursorParam(param spec.Param) bool {
	if !o.seedsFirstPageCursor() {
		return false
	}
	cursor := strings.TrimSpace(o.cursor)
	if cursor == "" {
		return false
	}
	return strings.EqualFold(param.Name, cursor) || strings.EqualFold(param.WireName(), cursor)
}

func lowerSyncParamNames(names []string) map[string]struct{} {
	out := make(map[string]struct{}, len(names))
	for _, name := range names {
		if key := strings.ToLower(strings.TrimSpace(name)); key != "" {
			out[key] = struct{}{}
		}
	}
	return out
}

// syncDateRangeParamNames lists the spellings the profiler recognizes as the
// date-range filter, kept beside the detection that populates DateRangeParam so
// the two cannot drift.
var syncDateRangeParamNames = []string{"dates", "date_range", "daterange"}

type syncQueryParamSeed struct {
	Defaults      []SyncQueryParamDefault
	HiddenHistory []SyncQueryParamDefault
}

// syncQueryParamDefaultsFromEndpoint collects the query params this list
// endpoint declares a `default:` for, rendered as the strings sync must put on
// the wire. Header, path, and positional params are excluded because they are
// not query keys. Sync-owned keys are excluded, except an offset or page
// cursor whose default is the first request position. History-hiding
// status/state=open defaults are replaced by the spec's all-history enum
// value when one exists; Endpoint.SyncParams overlay last so a spec can opt
// into (or keep) a slice.
func syncQueryParamDefaultsFromEndpoint(endpoint spec.Endpoint, syncOwned syncOwnedParams) []SyncQueryParamDefault {
	return syncQueryParamSeedFromEndpoint(endpoint, syncOwned).Defaults
}

func requiredSyncQueryParamsFromEndpoint(endpoint spec.Endpoint, syncOwned syncOwnedParams, path string) []string {
	// Drop paging keys the page loop always assigns. Offset and page cursors
	// are not in that set: a required one is still missing until the
	// first-page seed fills it. since, sort, and date-range are conditional
	// and stay in this guard.
	reserved := syncOwned.alwaysAssignedKeys()
	satisfied := queryNamesInPath(path)
	var out []string
	seen := map[string]struct{}{}
	for _, param := range endpoint.Params {
		if loc := strings.TrimSpace(param.In); loc != "" && !strings.EqualFold(loc, "query") {
			continue
		}
		if !param.Required || param.Positional || param.PathParam {
			continue
		}
		if param.GlobalScope {
			continue
		}
		wireName := param.WireName()
		if wireName == "" {
			continue
		}
		key := paginationParamKey(wireName)
		lowerWire := strings.ToLower(wireName)
		nameKey := paginationParamKey(param.Name)
		if _, owned := reserved[key]; owned {
			continue
		}
		if _, owned := reserved[lowerWire]; owned {
			continue
		}
		if _, owned := reserved[nameKey]; owned {
			continue
		}
		if _, owned := reserved[strings.ToLower(param.Name)]; owned {
			continue
		}
		if isSyncPageSizeParam(param) || cursorParamCandidates[key] || cursorParamCandidates[nameKey] {
			if !syncOwned.isFirstPageCursorParam(param) {
				continue
			}
		}
		if _, ok := satisfied[key]; ok {
			continue
		}
		if _, ok := satisfied[lowerWire]; ok {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, wireName)
	}
	sort.Strings(out)
	return out
}

func queryNamesInPath(path string) map[string]struct{} {
	_, query, ok := strings.Cut(path, "?")
	if !ok || query == "" {
		return nil
	}
	out := map[string]struct{}{}
	for part := range strings.SplitSeq(query, "&") {
		name, _, _ := strings.Cut(part, "=")
		if key := strings.ToLower(strings.TrimSpace(name)); key != "" {
			out[key] = struct{}{}
		}
	}
	return out
}

func dropPathSatisfiedRequiredParams(path string, params []string) []string {
	satisfied := queryNamesInPath(path)
	if len(satisfied) == 0 {
		return params
	}
	out := make([]string, 0, len(params))
	for _, name := range params {
		if _, ok := satisfied[strings.ToLower(name)]; ok {
			continue
		}
		out = append(out, name)
	}
	return out
}

func syncQueryParamSeedFromEndpoint(endpoint spec.Endpoint, syncOwned syncOwnedParams) syncQueryParamSeed {
	reserved := syncOwned.keys()
	paramsByKey := map[string]spec.Param{}
	var out []SyncQueryParamDefault
	seen := map[string]struct{}{}
	for _, param := range endpoint.Params {
		if param.Positional || param.PathParam {
			continue
		}
		if location := strings.TrimSpace(param.In); location != "" && !strings.EqualFold(location, "query") {
			continue
		}
		wireName := param.WireName()
		if wireName == "" {
			continue
		}
		key := strings.ToLower(wireName)
		if _, owned := reserved[key]; owned {
			continue
		}
		if _, owned := reserved[strings.ToLower(param.Name)]; owned {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		paramsByKey[key] = param
		value, ok := syncQueryParamDefaultValue(param)
		if !ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, SyncQueryParamDefault{Name: wireName, Value: value})
	}

	explicit := map[string]struct{}{}
	for name := range endpoint.SyncParams {
		if key := strings.ToLower(strings.TrimSpace(name)); key != "" {
			explicit[key] = struct{}{}
		}
	}

	var hidden []SyncQueryParamDefault
	for i := range out {
		key := strings.ToLower(out[i].Name)
		if _, ok := explicit[key]; ok {
			continue
		}
		param := paramsByKey[key]
		if !syncHistoryHidingFilter(param, out[i].Value) {
			continue
		}
		if widened, ok := syncHistoryWidenValue(param.Enum); ok {
			out[i].Value = widened
			continue
		}
		hidden = append(hidden, out[i])
	}

	out = overlaySyncParams(out, endpoint.SyncParams, reserved)
	return syncQueryParamSeed{Defaults: out, HiddenHistory: hidden}
}

func overlaySyncParams(defaults []SyncQueryParamDefault, syncParams map[string]string, reserved map[string]struct{}) []SyncQueryParamDefault {
	if len(syncParams) == 0 {
		return defaults
	}
	index := map[string]int{}
	for i, item := range defaults {
		index[strings.ToLower(item.Name)] = i
	}
	names := make([]string, 0, len(syncParams))
	for name := range syncParams {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		wireName := strings.TrimSpace(name)
		value := strings.TrimSpace(syncParams[name])
		if wireName == "" || value == "" {
			continue
		}
		key := strings.ToLower(wireName)
		if _, owned := reserved[key]; owned {
			continue
		}
		if i, ok := index[key]; ok {
			defaults[i].Value = value
			continue
		}
		index[key] = len(defaults)
		defaults = append(defaults, SyncQueryParamDefault{Name: wireName, Value: value})
	}
	return defaults
}

func syncHistoryHidingFilter(param spec.Param, defaultValue string) bool {
	if !syncHistoryHidingParamName(param.WireName()) && !syncHistoryHidingParamName(param.Name) {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(defaultValue), "open")
}

func syncHistoryHidingParamName(name string) bool {
	normalized := spec.ToSnakeCase(strings.TrimSpace(name))
	return normalized == "status" || normalized == "state" ||
		strings.HasSuffix(normalized, "_status") || strings.HasSuffix(normalized, "_state")
}

func syncHistoryWidenValue(enum []string) (string, bool) {
	var anyValue string
	for _, raw := range enum {
		value := strings.TrimSpace(raw)
		switch strings.ToLower(value) {
		case "all":
			return value, true
		case "any":
			if anyValue == "" {
				anyValue = value
			}
		}
	}
	if anyValue != "" {
		return anyValue, true
	}
	return "", false
}

// syncQueryParamDefaultValue renders a param default as the query-string value
// a request should carry. Formatting mirrors the generated formatCLIParamValue
// so the sync path and the endpoint command put identical bytes on the wire.
func syncQueryParamDefaultValue(param spec.Param) (string, bool) {
	switch value := param.Default.(type) {
	case nil:
		return "", false
	case string:
		if value == "" {
			return "", false
		}
		return value, true
	case bool:
		return strconv.FormatBool(value), true
	case float64:
		return strconv.FormatFloat(value, 'f', -1, 64), true
	case float32:
		return strconv.FormatFloat(float64(value), 'f', -1, 64), true
	case int:
		return strconv.Itoa(value), true
	case int64:
		return strconv.FormatInt(value, 10), true
	case map[string]any, []any:
		encoded, err := json.Marshal(value)
		if err != nil {
			return "", false
		}
		return string(encoded), true
	default:
		rendered := fmt.Sprintf("%v", value)
		if rendered == "" {
			return "", false
		}
		return rendered, true
	}
}

func syncBodyDefault(param spec.Param) (any, bool) {
	if param.Default != nil {
		return param.Default, true
	}
	if len(param.Enum) == 1 {
		return param.Enum[0], true
	}
	return nil, false
}

func detectIDWalkParams(endpoint spec.Endpoint) (string, string, int) {
	if endpoint.Pagination == nil || endpoint.Pagination.Type != spec.PaginationTypeIDWalk || strings.TrimSpace(endpoint.IDField) == "" {
		return "", "", 0
	}
	limitParam := strings.ToLower(strings.TrimSpace(endpoint.Pagination.LimitParam))
	if limitParam == "" {
		return "", "", 0
	}
	var hasLimit bool
	var filterParam string
	var resolvedLimitParam string
	for _, param := range endpoint.Body {
		switch strings.ToLower(strings.TrimSpace(param.Name)) {
		case limitParam:
			hasLimit = true
			resolvedLimitParam = param.Name
		case "filter", "filters":
			if param.Type == "array" {
				filterParam = param.Name
			}
		}
	}
	if !hasLimit || filterParam == "" {
		return "", "", 0
	}
	pageSize := generatorSyncPageSize
	if defaultSize, ok := paginationLimitDefault(endpoint, resolvedLimitParam); ok {
		pageSize = defaultSize
	}
	// Clamp to the body limit param's declared maximum, same as the cursor/page
	// sync path — an ID-walk POST search endpoint that caps its limit below 100
	// would otherwise be rejected with a validation error on every page.
	if maxSize, ok := paginationLimitMaximum(endpoint, resolvedLimitParam); ok && pageSize > maxSize {
		pageSize = maxSize
	}
	return filterParam, resolvedLimitParam, pageSize
}

func paginationParamMatches(param spec.Param, want string) bool {
	key := paginationParamKey(want)
	if key == "" {
		return false
	}
	return paginationParamKey(param.Name) == key || paginationParamKey(param.WireName()) == key
}

func paginationLimitDefault(endpoint spec.Endpoint, limitParam string) (int, bool) {
	if strings.TrimSpace(limitParam) == "" {
		return 0, false
	}
	params := append(append([]spec.Param{}, endpoint.Params...), endpoint.Body...)
	for _, param := range params {
		if !paginationParamMatches(param, limitParam) {
			continue
		}
		value, ok := syncBodyDefault(param)
		if !ok {
			return 0, false
		}
		switch v := value.(type) {
		case int:
			if v > 0 {
				return v, true
			}
		case int64:
			if v > 0 {
				return int(v), true
			}
		case float64:
			if v > 0 {
				return int(v), true
			}
		}
	}
	return 0, false
}

// paginationLimitMaximum returns the largest page size the pagination limit
// param permits, if it declares an upper bound. Sync uses it to clamp the
// requested page size below an API-enforced ceiling. An inclusive `maximum: N`
// yields floor(N); an exclusive bound (OpenAPI 3.1 `exclusiveMaximum: N`, or
// 3.0 `maximum: N` + `exclusiveMaximum: true`) yields ceil(N)-1 so the returned
// value is always the largest legal integer strictly below the bound.
func paginationLimitMaximum(endpoint spec.Endpoint, limitParam string) (int, bool) {
	if strings.TrimSpace(limitParam) == "" {
		return 0, false
	}
	params := append(append([]spec.Param{}, endpoint.Params...), endpoint.Body...)
	for _, param := range params {
		if !paginationParamMatches(param, limitParam) {
			continue
		}
		// A param may declare both an inclusive `maximum` and an exclusive bound
		// (independent assertions in OpenAPI 3.1). Take the most restrictive.
		effMax, have := 0, false
		if param.Maximum != nil {
			if m := int(math.Floor(*param.Maximum)); m > 0 {
				effMax, have = m, true
			}
		}
		if param.ExclusiveMaximum != nil {
			if m := int(math.Ceil(*param.ExclusiveMaximum)) - 1; m > 0 && (!have || m < effMax) {
				effMax, have = m, true
			}
		}
		if have {
			return effMax, true
		}
	}
	return 0, false
}

func syncPaginationDefaultsFromEndpoint(endpoint spec.Endpoint) (string, string, string, int) {
	cursorParam := ""
	cursorType := ""
	limitParam := ""
	if paginationDisabled(endpoint.Pagination) {
		return "", "", "", 0
	}
	if isRuntimePagination(endpoint.Pagination) {
		cursorParam = strings.TrimSpace(endpoint.Pagination.CursorParam)
		cursorType = strings.TrimSpace(endpoint.Pagination.Type)
		limitParam = strings.TrimSpace(endpoint.Pagination.LimitParam)
	}
	if cursorParam == "" || limitParam == "" {
		inferredCursor, inferredLimit := inferPaginationParamsFromEndpoint(endpoint)
		if cursorParam == "" {
			cursorParam = inferredCursor
		}
		if limitParam == "" {
			limitParam = inferredLimit
		}
	}
	if cursorType == "" {
		// The request uses the wire name. A custom wire name (start, pageIndex)
		// is not itself an offset or page token, so the class comes from the
		// flag name that matched the candidate list.
		cursorType = inferPaginationTypeForCursor(endpoint, cursorParam)
	}
	// Canonical page and offset parameter names are stronger evidence than an
	// inconsistent explicit type. Letting a page-named cursor reach offset
	// arithmetic silently repeats page one or skips pages, and the inverse
	// mismatch makes offset APIs advance with the wrong strategy.
	inferredType := inferPaginationType(cursorParam)
	if (inferredType == "page" || inferredType == "offset") &&
		(cursorType == "page" || cursorType == "offset") {
		cursorType = inferredType
	}
	// Known token names are stronger than the offset type applied when a
	// limit was seen before the cursor parameter was known. Otherwise the
	// first request sends that token as a number (starting_after=0). A
	// custom cursor name with an explicit offset type stays offset.
	if cursorParamCandidates[paginationParamKey(cursorParam)] &&
		inferredType != "page" && inferredType != "offset" &&
		(cursorType == "page" || cursorType == "offset") {
		cursorType = inferredType
	}
	return cursorParam, cursorType, limitParam, syncPageSizeFromEndpoint(endpoint, cursorParam, limitParam)
}

// syncPaginationInitialCursorFromEndpoint is the position page one must send
// for offset and page pagination. Token cursors return empty so the first
// request stays token-free. A 1-based offset uses its minimum (or an
// exclusive bound normalized to that minimum) instead of the zero fallback.
func syncPaginationInitialCursorFromEndpoint(endpoint spec.Endpoint, cursorParam, cursorType string) string {
	if cursorType != "offset" && cursorType != "page" {
		return ""
	}
	param, ok := syncPaginationCursorParam(endpoint, cursorParam)
	if !ok {
		return ""
	}
	value, hasDefault := syncQueryParamDefaultValue(param)
	if !param.Required && !hasDefault {
		return ""
	}
	if hasDefault {
		return value
	}
	if param.Minimum != nil {
		if seeded, ok := firstSyncPageInteger(*param.Minimum); ok {
			return seeded
		}
	}
	if cursorType == "offset" {
		return "0"
	}
	return "1"
}

func syncPaginationCursorParam(endpoint spec.Endpoint, cursorParam string) (spec.Param, bool) {
	cursorKey := strings.ToLower(strings.TrimSpace(cursorParam))
	if cursorKey == "" {
		return spec.Param{}, false
	}
	params := append(append([]spec.Param{}, endpoint.Params...), endpoint.Body...)
	for _, param := range params {
		if param.Positional || param.PathParam {
			continue
		}
		if location := strings.TrimSpace(param.In); location != "" && !strings.EqualFold(location, "query") && !strings.EqualFold(location, "body") {
			continue
		}
		if strings.EqualFold(param.Name, cursorKey) || strings.EqualFold(param.WireName(), cursorKey) {
			return param, true
		}
	}
	return spec.Param{}, false
}

func firstSyncPageInteger(value float64) (string, bool) {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return "", false
	}
	return strconv.Itoa(int(math.Ceil(value))), true
}

// A spec-declared page-size default is the server's no-param fallback, not a
// client request size. Copying it onto a cursorless resource caps the first
// (and only) page at that conservative number.
func syncPageSizeFromEndpoint(endpoint spec.Endpoint, cursorParam, limitParam string) int {
	maxSize, hasMax := paginationLimitMaximum(endpoint, limitParam)
	defaultSize, hasDefault := paginationLimitDefault(endpoint, limitParam)

	if strings.TrimSpace(cursorParam) == "" {
		if hasMax {
			return maxSize
		}
		if hasDefault && defaultSize > generatorSyncPageSize {
			return defaultSize
		}
		return generatorSyncPageSize
	}

	pageSize := generatorSyncPageSize
	if hasDefault {
		pageSize = defaultSize
	}
	// Clamp to the limit param's declared maximum so sync never requests a
	// page size the API rejects with a validation error. An API-declared cap
	// always wins over the default (e.g. Granola's public API caps page_size
	// at 30, and a spec may declare a maximum without any default).
	if hasMax && pageSize > maxSize {
		pageSize = maxSize
	}
	return pageSize
}

func isLimitWithoutCursor(cursorParam, limitParam string) bool {
	return strings.TrimSpace(limitParam) != "" && strings.TrimSpace(cursorParam) == ""
}

func warnUndeterminablePagination(resources []SyncableResource, deps []DependentResource) {
	for _, resource := range resources {
		warnLimitWithoutCursor(resource.Name, resource.PaginationCursorParam, resource.PaginationLimitParam)
	}
	for _, dep := range deps {
		name := dep.Name
		if dep.ParentResource != "" {
			name = dep.ParentResource + "/" + dep.Name
		}
		warnLimitWithoutCursor(name, dep.PaginationCursorParam, dep.PaginationLimitParam)
	}
}

func warnLimitWithoutCursor(resourceName, cursorParam, limitParam string) {
	if !isLimitWithoutCursor(cursorParam, limitParam) {
		return
	}
	writeProfilerWarning(
		"warning: %s: resource %q declares page-size parameter %q without a cursor, page, or offset parameter; sync cannot page beyond the first request\n",
		warningPaginationUndeterminable, resourceName, limitParam)
}

func inferPaginationParamsFromEndpoint(endpoint spec.Endpoint) (string, string) {
	var cursorParam string
	var limitParam string
	var countLimit string
	for _, param := range endpoint.Params {
		if !isSyncQueryParam(param) {
			continue
		}
		nameKey := paginationParamKey(param.Name)
		wireKey := paginationParamKey(param.WireName())
		// A calendar value cannot carry a page token.
		if cursorParam == "" && (cursorParamCandidates[nameKey] || cursorParamCandidates[wireKey]) && !param.HasDateFormat() {
			cursorParam = param.WireName()
		}
		if !isSyncPageSizeParam(param) {
			continue
		}
		wire := param.WireName()
		if nameKey == "count" || wireKey == "count" {
			if countLimit == "" {
				countLimit = wire
			}
			continue
		}
		if limitParam == "" {
			limitParam = wire
		}
	}
	if limitParam == "" {
		limitParam = countLimit
	}
	return cursorParam, limitParam
}

func inferPaginationType(cursorParam string) string {
	switch paginationParamKey(cursorParam) {
	case "":
		return ""
	case "page", "page_number", "pagenumber", "page[number]":
		return "page"
	case "offset", "skip":
		return "offset"
	case "page_token", "pagetoken":
		return "page_token"
	default:
		return "cursor"
	}
}

func inferPaginationTypeForCursor(endpoint spec.Endpoint, cursorParam string) string {
	param, ok := syncPaginationCursorParam(endpoint, cursorParam)
	if !ok {
		return inferPaginationType(cursorParam)
	}
	wireType := inferPaginationType(param.WireName())
	if paginationTypeIsClass(wireType) {
		return wireType
	}
	// A recognized token on the wire (after, cursor) stays a cursor. An
	// unrecognized wire name takes the class of the flag (offset → start).
	if cursorParamCandidates[paginationParamKey(param.WireName())] {
		return wireType
	}
	nameType := inferPaginationType(param.Name)
	if paginationTypeIsClass(nameType) {
		return nameType
	}
	if nameType != "" {
		return nameType
	}
	return wireType
}

func paginationTypeIsClass(typ string) bool {
	return typ == "page" || typ == "offset" || typ == "page_token"
}

// detectEndpointSyncSort finds a spec-declared ordering that makes an
// incremental page walk safe to checkpoint at the newest stored record. It
// intentionally requires both temporal and ascending-order evidence; a plain
// sort parameter is not enough to prove that a capped sync has a monotonic
// watermark.
func detectEndpointSyncSort(endpoint spec.Endpoint) (string, string) {
	sinceParam, _ := detectEndpointSinceParamAndFormat(endpoint, nil)
	if sinceParam == "" {
		return "", ""
	}
	sinceField := temporalSinceField(sinceParam)
	for _, param := range endpoint.Params {
		if param.PathParam || param.Positional || !isSyncSortParamName(param.Name) {
			continue
		}
		defaultValue, hasDefault := stringParamDefault(param.Default)
		values := make([]string, 0, len(param.Enum)+1)
		if hasDefault {
			values = append(values, defaultValue)
		}
		values = append(values, param.Enum...)
		for _, value := range values {
			value = strings.TrimSpace(value)
			if value == "" {
				continue
			}
			// The wire value must name the temporal field itself. Prose on the
			// endpoint or sort parameter cannot prove that a generic value such
			// as name:asc orders by the field used by the since filter.
			sortField := temporalSortField(value)
			if sortField == "" || !describesLastModifiedSort(sortField) || !isAscendingSortValue(value) {
				continue
			}
			if !temporalFieldsMatch(sortField, sinceField) {
				continue
			}
			return param.WireName(), value
		}
	}
	return "", ""
}

func temporalSinceField(name string) string {
	normalized := normalizeTemporalFieldName(name)
	for _, suffix := range []string{"after", "since", "gte", "gt", "lte", "lt"} {
		if prefix, ok := strings.CutSuffix(normalized, suffix); ok {
			return prefix
		}
	}
	if normalized == "since" {
		return ""
	}
	return normalized
}

func temporalSortField(value string) string {
	parts := strings.FieldsFunc(strings.ToLower(strings.TrimSpace(value)), func(r rune) bool {
		return r == ':' || r == ',' || r == ' ' || r == '\t'
	})
	if len(parts) == 0 {
		return ""
	}
	return strings.TrimLeft(parts[0], "+-")
}

func temporalFieldsMatch(a, b string) bool {
	a = normalizeTemporalFieldName(a)
	b = normalizeTemporalFieldName(b)
	if a == b {
		return true
	}
	for _, suffix := range []string{"at", "date", "time"} {
		if strings.TrimSuffix(a, suffix) == b || strings.TrimSuffix(b, suffix) == a {
			return true
		}
	}
	return false
}

func isSyncSortParamName(name string) bool {
	switch normalizeTemporalFieldName(name) {
	case "sort", "sortby", "order", "orderby", "ordering":
		return true
	default:
		return false
	}
}

func stringParamDefault(value any) (string, bool) {
	if value == nil {
		return "", false
	}
	text, ok := value.(string)
	return text, ok && strings.TrimSpace(text) != ""
}

func describesLastModifiedSort(text string) bool {
	return containsAny(text, []string{
		"updated", "modified", "last changed", "lastchanged", "last_modified", "lastmodified",
	})
}

func isAscendingSortValue(value string) bool {
	lower := strings.ToLower(strings.TrimSpace(value))
	return lower == "asc" || strings.Contains(lower, "ascending") ||
		strings.Contains(lower, ":asc") || strings.HasSuffix(lower, "_asc") ||
		strings.HasPrefix(lower, "+") || strings.Contains(lower, "oldest")
}

func detectODataConditionsTimestampField(endpoint spec.Endpoint, types map[string]spec.TypeDef) string {
	typeName := strings.TrimSpace(endpoint.Response.Item)
	if typeName == "" || types == nil {
		return ""
	}
	typeDef, ok := types[typeName]
	if !ok {
		return ""
	}
	for _, field := range typeDef.Fields {
		if field.Name == "_info/lastUpdated" {
			return field.Name
		}
	}
	for _, candidate := range []string{
		"lastUpdated",
		"updated_at",
		"updatedAt",
		"modified_at",
		"modifiedAt",
		"last_modified",
		"lastModified",
		"date_updated",
		"dateUpdated",
		"updated_date",
		"modified_date",
	} {
		if field := responseTypeFieldByNormalizedName(typeDef, candidate); field != "" {
			return field
		}
	}
	for _, field := range typeDef.Fields {
		if strings.TrimSpace(field.Name) == "_info" && strings.EqualFold(strings.TrimSpace(field.Type), "object") {
			return "_info/lastUpdated"
		}
	}
	for _, field := range typeDef.Fields {
		name := strings.ToLower(field.Name)
		format := strings.ToLower(strings.TrimSpace(field.Format))
		if (format == "date" || format == "date-time") && (strings.Contains(name, "updated") || strings.Contains(name, "modified")) {
			return field.Name
		}
	}
	return ""
}

func responseTypeFieldByNormalizedName(typeDef spec.TypeDef, candidate string) string {
	normalizedCandidate := normalizeTemporalFieldName(candidate)
	for _, field := range typeDef.Fields {
		if normalizeTemporalFieldName(field.Name) == normalizedCandidate {
			return field.Name
		}
	}
	return ""
}

func normalizeTemporalFieldName(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isEndpointSinceParamName(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	normalized := normalizeTemporalFieldName(name)
	if strings.Contains(normalized, "since") ||
		strings.Contains(normalized, "updatedafter") ||
		strings.Contains(normalized, "modifiedafter") ||
		strings.Contains(normalized, "createdafter") ||
		strings.Contains(name, "updated_at") ||
		name == "start_date" ||
		name == "start_datetime" ||
		name == "start_time" ||
		name == "from_date" ||
		name == "from_datetime" {
		return true
	}
	base, op, ok := strings.Cut(name, "__")
	if !ok {
		return false
	}
	switch op {
	case "gt", "gte", "lt", "lte":
		return isTemporalComparisonBase(base)
	default:
		return false
	}
}

func isTemporalComparisonBase(base string) bool {
	normalized := normalizeTemporalFieldName(base)
	switch normalized {
	case "updated", "modified", "created", "updatedat", "modifiedat", "createdat", "updateddate", "modifieddate", "createddate":
		return true
	default:
		base = strings.ToLower(strings.TrimSpace(base))
		return strings.HasSuffix(base, "_at") || strings.HasSuffix(base, "_date")
	}
}

func detectEndpointFieldSelector(endpoint spec.Endpoint) FieldSelector {
	for _, param := range endpoint.Params {
		if param.Purpose != spec.ParamPurposeFieldSelector || strings.TrimSpace(param.FieldSelectorDefault) == "" {
			continue
		}
		// Sync applies one field-selector param per endpoint; the spec order
		// chooses which one wins when an API exposes several.
		return FieldSelector{
			Name:    param.WireName(),
			Default: strings.TrimSpace(param.FieldSelectorDefault),
		}
	}
	return FieldSelector{}
}

func endpointSupportsPagination(endpoint spec.Endpoint) bool {
	if paginationDisabled(endpoint.Pagination) {
		return false
	}
	if endpoint.Pagination != nil &&
		(strings.TrimSpace(endpoint.Pagination.LimitParam) != "" ||
			strings.TrimSpace(endpoint.Pagination.CursorParam) != "") {
		return true
	}
	for _, param := range endpoint.Params {
		if param.PathParam || param.Positional {
			continue
		}
		if isSyncPageSizeParam(param) {
			return true
		}
	}
	return false
}

func paginationDisabled(p *spec.Pagination) bool {
	return p != nil && p.Type == spec.PaginationTypeNone
}

func isRuntimePagination(p *spec.Pagination) bool {
	return p != nil && p.Type != spec.PaginationTypeIDWalk && p.Type != spec.PaginationTypeNone
}

func applySyncCandidates(syncable map[string]syncableMeta, candidates map[string][]syncableCandidate) {
	resourceNames := sortedKeys(candidates)
	for _, resourceName := range resourceNames {
		entries := candidates[resourceName]
		sort.SliceStable(entries, func(i, j int) bool {
			iRank := syncCandidateRank(entries[i])
			jRank := syncCandidateRank(entries[j])
			if iRank != jRank {
				return iRank < jRank
			}
			if entries[i].endpointName != entries[j].endpointName {
				return entries[i].endpointName < entries[j].endpointName
			}
			if entries[i].meta.Path != entries[j].meta.Path {
				return entries[i].meta.Path < entries[j].meta.Path
			}
			return entries[i].meta.Method < entries[j].meta.Method
		})
		if len(entries) == 0 {
			continue
		}

		if _, ok := syncable[resourceName]; !ok {
			syncable[resourceName] = entries[0].meta
		}
		canonicalPath := syncable[resourceName].Path
		for _, entry := range entries {
			if entry.meta.Path == canonicalPath {
				continue
			}
			name := siblingSyncResourceName(resourceName, entry)
			if name == "" || name == resourceName {
				continue
			}
			addSyncableIfUnique(syncable, name, entry.meta)
		}
	}
}

func syncCandidateRank(candidate syncableCandidate) int {
	if strings.EqualFold(strings.TrimSpace(candidate.endpointName), "list") {
		return 0
	}
	if candidate.meta.SkipDefaultSync {
		return 2
	}
	return 1
}

func applyPathDerivedIDFields(syncable map[string]syncableMeta, pathDerivedIDFields map[string]string, types map[string]spec.TypeDef) {
	for _, resourceName := range sortedKeys(syncable) {
		idField := pathDerivedIDFieldForResource(resourceName, pathDerivedIDFields)
		if idField == "" {
			continue
		}
		meta := syncable[resourceName]
		if !shouldUsePathDerivedIDField(meta.IDField) || !responseTypeHasField(meta.ResponseItem, types, idField) {
			continue
		}
		meta.IDField = idField
		syncable[resourceName] = meta
	}
}

func applyPathDerivedIDFieldsToParameterized(parameterized map[string]parameterizedEntry, pathDerivedIDFields map[string]string, types map[string]spec.TypeDef) {
	for _, key := range sortedKeys(parameterized) {
		entry := parameterized[key]
		idField := pathDerivedIDFieldForResource(entry.name, pathDerivedIDFields)
		if idField == "" || !shouldUsePathDerivedIDField(entry.meta.IDField) || !responseTypeHasField(entry.meta.ResponseItem, types, idField) {
			continue
		}
		entry.meta.IDField = idField
		parameterized[key] = entry
	}
}

func shouldUsePathDerivedIDField(existing string) bool {
	existing = strings.TrimSpace(existing)
	return existing == "" || strings.EqualFold(existing, "name")
}

func pathDerivedIDFieldForResource(resourceName string, pathDerivedIDFields map[string]string) string {
	for _, variant := range nameVariants(resourceName) {
		if idField := pathDerivedIDFields[variant]; idField != "" {
			return idField
		}
	}
	return ""
}

func responseTypeHasField(typeName string, types map[string]spec.TypeDef, fieldName string) bool {
	typeDef, ok := lookupTypeDef(typeName, types)
	if !ok {
		return false
	}
	fieldSnake := spec.ToSnakeCase(fieldName)
	for _, field := range typeDef.Fields {
		if field.Name == fieldName || spec.ToSnakeCase(field.Name) == fieldSnake {
			return true
		}
	}
	return false
}

func siblingSyncResourceName(resourceName string, candidate syncableCandidate) string {
	suffix := siblingSyncResourceSuffix(resourceName, candidate.meta.Path)
	if len(suffix) == 0 || isGenericCollectionSegment(suffix[len(suffix)-1]) {
		return resourceName
	}
	return resourceName + "-" + strings.Join(suffix, "-")
}

func isGenericCollectionSegment(segment string) bool {
	return slices.Contains(collectionEndpointTerms, segment)
}

func siblingSyncResourceSuffix(resourceName, path string) []string {
	segments := staticPathSegments(path)
	for i, segment := range segments {
		if segment == resourceName {
			return segments[i+1:]
		}
	}
	if len(segments) == 0 {
		return nil
	}
	return segments[len(segments)-1:]
}

func staticPathSegments(path string) []string {
	segments := strings.Split(strings.Trim(path, "/"), "/")
	out := make([]string, 0, len(segments))
	for _, segment := range segments {
		segment := strings.TrimSpace(segment)
		if segment == "" || strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
			continue
		}
		if normalized := normalizeSyncResourceSegment(segment); normalized != "" {
			out = append(out, normalized)
		}
	}
	return out
}

func normalizeSyncResourceSegment(value string) string {
	segment := strings.ReplaceAll(spec.ToSnakeCase(value), "_", "-")
	return strings.Trim(segment, "-")
}

func addSyncableIfUnique(syncable map[string]syncableMeta, name string, meta syncableMeta) {
	if existing, ok := syncable[name]; !ok || existing.Path == meta.Path {
		syncable[name] = meta
	}
}

func discriminatorDispatchForEndpoint(endpoint spec.Endpoint, types map[string]spec.TypeDef, resourceNameIndex map[string]string) DiscriminatorDispatch {
	if endpoint.Response.Discriminator != nil {
		dispatch := buildDiscriminatorDispatch(endpoint.Response.Discriminator.Field, endpoint.Response.Discriminator.Mapping, resourceNameIndex)
		if len(dispatch.Mappings) >= 2 {
			return dispatch
		}
	}

	typeDef, ok := lookupTypeDef(endpoint.Response.Item, types)
	if !ok {
		return DiscriminatorDispatch{}
	}
	for _, field := range typeDef.Fields {
		if !isDiscriminatorField(field.Name) || len(field.Enum) < 2 {
			continue
		}
		mapping := make(map[string]string, len(field.Enum))
		for _, value := range field.Enum {
			mapping[value] = value
		}
		dispatch := buildDiscriminatorDispatch(field.Name, mapping, resourceNameIndex)
		if len(dispatch.Mappings) >= 2 {
			return dispatch
		}
	}
	return DiscriminatorDispatch{}
}

func lookupTypeDef(name string, types map[string]spec.TypeDef) (spec.TypeDef, bool) {
	if name == "" || len(types) == 0 {
		return spec.TypeDef{}, false
	}
	if typeDef, ok := types[name]; ok {
		return typeDef, true
	}
	normalized := normalizeName(name)
	for typeName, typeDef := range types {
		if normalizeName(typeName) == normalized {
			return typeDef, true
		}
	}
	return spec.TypeDef{}, false
}

func isDiscriminatorField(name string) bool {
	switch strings.ToLower(strings.ReplaceAll(name, "_", "")) {
	case "type", "kind", "typename", "objecttype":
		return true
	default:
		return false
	}
}

func buildDiscriminatorDispatch(field string, rawMapping map[string]string, resourceNameIndex map[string]string) DiscriminatorDispatch {
	if strings.TrimSpace(field) == "" || len(rawMapping) == 0 || len(resourceNameIndex) == 0 {
		return DiscriminatorDispatch{}
	}
	values := make([]string, 0, len(rawMapping))
	for value := range rawMapping {
		values = append(values, value)
	}
	sort.Strings(values)

	seenResources := make(map[string]struct{})
	dispatch := DiscriminatorDispatch{Field: field}
	for _, value := range values {
		target := rawMapping[value]
		resource, ok := resourceNameForDiscriminatorTarget(target, resourceNameIndex)
		if !ok {
			resource, ok = resourceNameForDiscriminatorTarget(value, resourceNameIndex)
		}
		if !ok {
			continue
		}
		dispatch.Mappings = append(dispatch.Mappings, DiscriminatorMapping{
			Value:    value,
			Resource: resource,
		})
		seenResources[resource] = struct{}{}
	}
	if len(seenResources) < 2 {
		return DiscriminatorDispatch{}
	}
	return dispatch
}

func resourceNameForDiscriminatorTarget(target string, resourceNameIndex map[string]string) (string, bool) {
	for _, variant := range nameVariants(target) {
		if resource, ok := resourceNameIndex[variant]; ok {
			return resource, true
		}
	}
	return "", false
}

// sortedSyncableResources converts the per-resource metadata map into a sorted
// slice of SyncableResource so generated output is deterministic.
func sortedSyncableResources(m map[string]syncableMeta) []SyncableResource {
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)
	resources := make([]SyncableResource, len(names))
	for i, name := range names {
		meta := m[name]
		resources[i] = SyncableResource{
			Name:                     name,
			Path:                     meta.Path,
			Method:                   meta.Method,
			Tier:                     meta.Tier,
			SkipDefaultSync:          meta.SkipDefaultSync,
			SkipAutoRefresh:          meta.SkipAutoRefresh,
			IDField:                  meta.IDField,
			Critical:                 meta.Critical,
			SinceParam:               meta.SinceParam,
			SinceParamFormat:         meta.SinceParamFormat,
			SupportsPagination:       meta.SupportsPagination,
			PaginationCursorParam:    meta.PaginationCursorParam,
			PaginationCursorType:     meta.PaginationCursorType,
			PaginationNextCursorPath: meta.PaginationNextCursorPath,
			PaginationLimitParam:     meta.PaginationLimitParam,
			PaginationPageSize:       meta.PaginationPageSize,
			PaginationInitialCursor:  meta.PaginationInitialCursor,
			PaginationSortParam:      meta.PaginationSortParam,
			PaginationSortValue:      meta.PaginationSortValue,
			PaginationSortField:      meta.PaginationSortField,
			ResponseFormat:           meta.ResponseFormat,
			UsesHTMLResponse:         meta.UsesHTMLResponse,
			HTMLExtract:              meta.HTMLExtract,
			BodyFields:               meta.BodyFields,
			QueryParamDefaults:       meta.QueryParamDefaults,
			RequiredQueryParams:      dropPathSatisfiedRequiredParams(meta.Path, meta.RequiredQueryParams),
			HiddenHistoryDefaults:    meta.HiddenHistoryDefaults,
			IDWalkFilterParam:        meta.IDWalkFilterParam,
			IDWalkLimitParam:         meta.IDWalkLimitParam,
			IDWalkPageSize:           meta.IDWalkPageSize,
			FieldSelector:            meta.FieldSelector,
			Discriminator:            meta.Discriminator,
			QueryEntity:              meta.QueryEntity,
			TenantScopeColumn:        meta.TenantScopeColumn,
			HydratePath:              meta.HydratePath,
			HydrateIDParam:           meta.HydrateIDParam,
			MembershipField:          meta.MembershipField,
		}
	}
	return resources
}

// syncableResourceNames extracts just the names from a slice of SyncableResource.
func syncableResourceNames(resources []SyncableResource) []string {
	names := make([]string, len(resources))
	for i, r := range resources {
		names[i] = r.Name
	}
	return names
}

func detectDomainSignals(s *spec.APISpec) DomainSignals {
	if s == nil {
		return DomainSignals{Archetype: ArchetypeGeneric}
	}

	scores := map[DomainArchetype]int{
		ArchetypeCommunication:     0,
		ArchetypeProjectMgmt:       0,
		ArchetypePayments:          0,
		ArchetypeInfrastructure:    0,
		ArchetypeContent:           0,
		ArchetypeCRM:               0,
		ArchetypeDeveloperPlatform: 0,
	}

	resourceKeywords := map[DomainArchetype][]string{
		ArchetypeCommunication:     {"message", "channel", "chat", "thread", "conversation", "dm", "reaction"},
		ArchetypeProjectMgmt:       {"issue", "task", "ticket", "project", "sprint", "milestone", "board", "epic", "backlog"},
		ArchetypePayments:          {"charge", "payment", "invoice", "subscription", "refund", "payout", "transaction", "balance", "transfer"},
		ArchetypeInfrastructure:    {"server", "instance", "cluster", "deployment", "container", "node", "pod", "volume", "network"},
		ArchetypeContent:           {"article", "post", "page", "blog", "content", "document", "media", "asset", "collection"},
		ArchetypeCRM:               {"contact", "deal", "lead", "opportunity", "account", "pipeline", "company", "person"},
		ArchetypeDeveloperPlatform: {"repository", "commit", "branch", "pull_request", "merge_request", "pipeline", "build", "release", "package"},
	}

	ds := DomainSignals{}

	var walkResources func(name string, r spec.Resource)
	walkResources = func(name string, r spec.Resource) {
		nameLower := strings.ToLower(name)
		for archetype, keywords := range resourceKeywords {
			for _, kw := range keywords {
				if strings.Contains(nameLower, kw) {
					scores[archetype] += 2
				}
			}
		}

		for _, endpoint := range r.Endpoints {
			scanFieldSignals(endpoint.Params, &ds)
			scanFieldSignals(endpoint.Body, &ds)
		}

		for subName, sub := range r.SubResources {
			walkResources(subName, sub)
		}
	}

	for name, resource := range s.Resources {
		walkResources(name, resource)
	}

	// Pick the archetype with the highest score
	bestArchetype := ArchetypeGeneric
	bestScore := 0
	for archetype, score := range scores {
		if score > bestScore {
			bestScore = score
			bestArchetype = archetype
		}
	}
	ds.Archetype = bestArchetype

	return ds
}

func scanFieldSignals(params []spec.Param, ds *DomainSignals) {
	for _, param := range params {
		name := strings.ToLower(param.Name)

		if strings.Contains(name, "assignee") || name == "assignee_id" || name == "assigned_to" {
			ds.HasAssignees = true
		}
		if strings.Contains(name, "priority") {
			ds.HasPriority = true
		}
		if strings.Contains(name, "due_date") || strings.Contains(name, "due_at") || strings.Contains(name, "deadline") {
			ds.HasDueDates = true
		}
		if strings.Contains(name, "team") || name == "team_id" {
			ds.HasTeams = true
		}
		if strings.Contains(name, "label") || strings.Contains(name, "tag") {
			ds.HasLabels = true
		}
		if strings.Contains(name, "estimate") || strings.Contains(name, "story_points") || strings.Contains(name, "points") {
			ds.HasEstimates = true
		}
		if strings.Contains(name, "thread") || strings.Contains(name, "reply_to") || strings.Contains(name, "parent_id") {
			ds.HasThreading = true
		}
		if strings.Contains(name, "amount") || strings.Contains(name, "currency") || strings.Contains(name, "price") {
			ds.HasTransactions = true
		}
		if strings.Contains(name, "subscription") || strings.Contains(name, "recurring") || strings.Contains(name, "interval") {
			ds.HasSubscriptions = true
		}
		if strings.Contains(name, "media") || strings.Contains(name, "attachment") || strings.Contains(name, "image") || strings.Contains(name, "file") {
			ds.HasMedia = true
		}

		if len(param.Fields) > 0 {
			scanFieldSignals(param.Fields, ds)
		}
	}
}

func mostCommon(counts map[string]int, fallback string) string {
	if len(counts) == 0 {
		return fallback
	}
	best := fallback
	bestCount := 0
	for k, v := range counts {
		// Equal counts resolve to the smallest key so the result does not
		// depend on map iteration order.
		if v > bestCount || (v == bestCount && v > 0 && k < best) {
			best = k
			bestCount = v
		}
	}
	return best
}

func mostCommonSort(counts map[string]int) (string, string) {
	best := ""
	bestCount := 0
	for key, count := range counts {
		if count > bestCount || (count == bestCount && count > 0 && (best == "" || key < best)) {
			best = key
			bestCount = count
		}
	}
	if best == "" {
		return "", ""
	}
	param, value, ok := strings.Cut(best, "\x00")
	if !ok {
		return "", ""
	}
	return param, value
}

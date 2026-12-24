package generator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestEndpointIsWriteCommand covers the four classification signals: HTTP
// verb, operationId prefix, body shape, and the mcp:read-only annotation.
// POST endpoints used as queries (search, GraphQL, RPC-style) must classify
// as reads; genuine mutations must classify as writes regardless of body
// shape coincidence.
func TestEndpointIsWriteCommand(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		opName   string
		endpoint spec.Endpoint
		want     bool
	}{
		{
			name:     "GET endpoint is read",
			opName:   "listUsers",
			endpoint: spec.Endpoint{Method: "GET", Path: "/users"},
			want:     false,
		},
		{
			name:   "GET action explicitly marked mutation is write",
			opName: "restartApplication",
			endpoint: spec.Endpoint{
				Method:   "GET",
				Path:     "/applications/{id}/restart",
				Mutation: new(true),
			},
			want: true,
		},
		{
			name:     "GET action with leading mutation token is write",
			opName:   "deployApplication",
			endpoint: spec.Endpoint{Method: "GET", Path: "/applications/{id}/deploy"},
			want:     true,
		},
		{
			name:     "GET action with kebab-case leading mutation token is write",
			opName:   "restart-job",
			endpoint: spec.Endpoint{Method: "GET", Path: "/applications/{id}/restart"},
			want:     true,
		},
		{
			name:   "GET RPC login without mutation token is write",
			opName: "login",
			endpoint: spec.Endpoint{
				Method: "GET",
				Path:   "/webapi/entry.cgi?api=SYNO.API.Auth&method=login&version=7",
			},
			want: true,
		},
		{
			name:   "GET RPC rename without mutation token is write",
			opName: "rename",
			endpoint: spec.Endpoint{
				Method: "GET",
				Path:   "/webapi/entry.cgi?api=SYNO.FileStation.Rename&method=rename&version=2",
			},
			want: true,
		},
		{
			name:   "GET RPC delete is write",
			opName: "delete",
			endpoint: spec.Endpoint{
				Method: "GET",
				Path:   "/webapi/entry.cgi?api=SYNO.FileStation.Delete&method=delete&version=2",
			},
			want: true,
		},
		{
			name:   "GET RPC list keeps read signal",
			opName: "list",
			endpoint: spec.Endpoint{
				Method: "GET",
				Path:   "/webapi/entry.cgi?api=SYNO.FileStation.List&method=list&version=2",
			},
			want: false,
		},
		{
			name:   "GET RPC getInfo keeps read signal",
			opName: "getInfo",
			endpoint: spec.Endpoint{
				Method: "GET",
				Path:   "/webapi/entry.cgi?api=SYNO.FileStation.Info&method=get&version=2",
			},
			want: false,
		},
		{
			name:   "GET RPC login via query param name is write",
			opName: "login",
			endpoint: spec.Endpoint{
				Method: "GET",
				Path:   "/webapi/entry.cgi",
				Params: []spec.Param{
					{Name: "api", In: "query", Type: "string"},
					{Name: "method", In: "query", Type: "string", Default: "login"},
				},
			},
			want: true,
		},
		{
			name:     "unique REST GET without read prefix stays read",
			opName:   "check",
			endpoint: spec.Endpoint{Method: "GET", Path: "/health"},
			want:     false,
		},
		{
			name:     "unique REST GET report-year stays read",
			opName:   "report-year",
			endpoint: spec.Endpoint{Method: "GET", Path: "/reports/{year}/export"},
			want:     false,
		},
		{
			name:     "GET PascalCase action path with generic list op is write",
			opName:   "list",
			endpoint: spec.Endpoint{Method: "GET", Path: "/RemoveStandard"},
			want:     true,
		},
		{
			name:     "GET Exec-prefixed action path is write",
			opName:   "list",
			endpoint: spec.Endpoint{Method: "GET", Path: "/ExecSendOrgMessage"},
			want:     true,
		},
		{
			name:     "GET PascalCase List path stays read",
			opName:   "list",
			endpoint: spec.Endpoint{Method: "GET", Path: "/ListUsers"},
			want:     false,
		},
		{
			name:     "GET bare action segment after a path param is write",
			opName:   "get",
			endpoint: spec.Endpoint{Method: "GET", Path: "/devices/{id}/reboot"},
			want:     true,
		},
		{
			name:     "GET multi-word kebab resource segment stays read",
			opName:   "list",
			endpoint: spec.Endpoint{Method: "GET", Path: "/scan-results"},
			want:     false,
		},
		{
			name:     "GET lowerCamel resource segment stays read",
			opName:   "list",
			endpoint: spec.Endpoint{Method: "GET", Path: "/gmail/v1/users/{userId}/settings/sendAs"},
			want:     false,
		},
		{
			name:     "GET lowerCamel collection starting with a verb token stays read",
			opName:   "list",
			endpoint: spec.Endpoint{Method: "GET", Path: "/api/v1/restorePoints"},
			want:     false,
		},
		{
			name:     "GET verb-named resource followed by an id stays read",
			opName:   "get",
			endpoint: spec.Endpoint{Method: "GET", Path: "/scan/{id}"},
			want:     false,
		},
		{
			name:     "GET with an explicit read operation keeps it over a verb-named path",
			opName:   "listArchive",
			endpoint: spec.Endpoint{Method: "GET", Path: "/records/archive"},
			want:     false,
		},
		{
			name:     "GET collection named archive is read",
			opName:   "archive",
			endpoint: spec.Endpoint{Method: "GET", Path: "/api/v1/archive"},
			want:     false,
		},
		{
			name:     "GET archive on a host-templated collection path is read",
			opName:   "archive",
			endpoint: spec.Endpoint{Method: "GET", Path: "https://{publication}.example.com/api/v1/archive"},
			want:     false,
		},
		{
			name:     "GET archive action after an id is write",
			opName:   "archive",
			endpoint: spec.Endpoint{Method: "GET", Path: "/posts/{id}/archive"},
			want:     true,
		},
		{
			name:     "GET one-word delete on an item path stays write",
			opName:   "delete",
			endpoint: spec.Endpoint{Method: "GET", Path: "/users/{id}"},
			want:     true,
		},
		{
			name:     "GET list-bulk-update-history noun phrase is read",
			opName:   "list-bulk-update-history",
			endpoint: spec.Endpoint{Method: "GET", Path: "/link-genius/bulk-update/history"},
			want:     false,
		},
		{
			name:     "GET get-bulk-update-changes noun phrase is read",
			opName:   "get-bulk-update-changes",
			endpoint: spec.Endpoint{Method: "GET", Path: "/link-genius/bulk-update/changes/{batch_id}"},
			want:     false,
		},
		{
			name:     "GET list-update-history without a conjunction is read",
			opName:   "list-update-history",
			endpoint: spec.Endpoint{Method: "GET", Path: "/history"},
			want:     false,
		},
		{
			name:     "GET getOrCreate stays write",
			opName:   "getOrCreate",
			endpoint: spec.Endpoint{Method: "GET", Path: "/users"},
			want:     true,
		},
		{
			name:     "GET getAndBulkDelete stays write",
			opName:   "getAndBulkDelete",
			endpoint: spec.Endpoint{Method: "GET", Path: "/records"},
			want:     true,
		},
		{
			name:     "GET listThenBulkRemove stays write",
			opName:   "listThenBulkRemove",
			endpoint: spec.Endpoint{Method: "GET", Path: "/records"},
			want:     true,
		},
		{
			name:     "GET list-bulk-delete-history without a conjunction is read",
			opName:   "list-bulk-delete-history",
			endpoint: spec.Endpoint{Method: "GET", Path: "/history"},
			want:     false,
		},
		{
			name:   "GET operations-progress with an operation filter is read",
			opName: "operations-progress",
			endpoint: spec.Endpoint{
				Method: "GET",
				Path:   "/link-genius/operations/progress",
				Params: []spec.Param{{Name: "operation", In: "query", Type: "string"}},
			},
			want: false,
		},
		{
			name:     "GET progress with operation selector in the path is write",
			opName:   "progress",
			endpoint: spec.Endpoint{Method: "GET", Path: "/gateway?operation=delete"},
			want:     true,
		},
		{
			name:     "GET categories on a shared REST path is read",
			opName:   "categories",
			endpoint: spec.Endpoint{Method: "GET", Path: "/keyword-explorer", ResponsePath: "data.topCategories"},
			want:     false,
		},
		{
			name:     "HEAD endpoint is read",
			opName:   "headStatus",
			endpoint: spec.Endpoint{Method: "HEAD", Path: "/status"},
			want:     false,
		},
		{
			name:     "HEAD action token stays read without explicit signal",
			opName:   "restartApplication",
			endpoint: spec.Endpoint{Method: "HEAD", Path: "/applications/{id}/restart"},
			want:     false,
		},
		{
			name:   "POST search endpoint is read (operationId prefix searchAll)",
			opName: "searchAll",
			endpoint: spec.Endpoint{
				Method: "POST",
				Path:   "/search-all",
				Body: []spec.Param{
					{Name: "queryText", Type: "string"},
					{Name: "size", Type: "integer"},
					{Name: "from", Type: "integer"},
				},
			},
			want: false,
		},
		{
			name:   "POST GraphQL is read (operationId prefix query)",
			opName: "query",
			endpoint: spec.Endpoint{
				Method: "POST",
				Path:   "/graphql",
				Body: []spec.Param{
					{Name: "query", Type: "string"},
					{Name: "variables", Type: "object"},
				},
			},
			want: false,
		},
		{
			name:   "POST list-style is read (operationId prefix list)",
			opName: "listFilteredItems",
			endpoint: spec.Endpoint{
				Method: "POST",
				Path:   "/items/list",
				Body: []spec.Param{
					{Name: "filter", Type: "object"},
				},
			},
			want: false,
		},
		{
			name:     "POST find-style is read",
			opName:   "findCustomers",
			endpoint: spec.Endpoint{Method: "POST", Path: "/customers/find"},
			want:     false,
		},
		{
			name:     "POST count-style is read",
			opName:   "countOrders",
			endpoint: spec.Endpoint{Method: "POST", Path: "/orders/count"},
			want:     false,
		},
		{
			name:     "POST fetch-style is read",
			opName:   "fetchEvents",
			endpoint: spec.Endpoint{Method: "POST", Path: "/events/fetch"},
			want:     false,
		},
		{
			name:     "POST describe-style is read",
			opName:   "describeWorkspace",
			endpoint: spec.Endpoint{Method: "POST", Path: "/workspaces/describe"},
			want:     false,
		},
		{
			name:   "POST create endpoint stays write",
			opName: "createUser",
			endpoint: spec.Endpoint{
				Method: "POST",
				Path:   "/users",
				Body: []spec.Param{
					{Name: "name", Type: "string"},
					{Name: "email", Type: "string"},
					{Name: "role", Type: "string"},
				},
			},
			want: true,
		},
		{
			name:     "POST add endpoint stays write",
			opName:   "addItemToCart",
			endpoint: spec.Endpoint{Method: "POST", Path: "/cart/items"},
			want:     true,
		},
		{
			name:     "PUT update endpoint stays write",
			opName:   "updateUser",
			endpoint: spec.Endpoint{Method: "PUT", Path: "/users/{id}"},
			want:     true,
		},
		{
			name:     "PATCH partial-update endpoint stays write",
			opName:   "patchOrder",
			endpoint: spec.Endpoint{Method: "PATCH", Path: "/orders/{id}"},
			want:     true,
		},
		{
			name:     "DELETE endpoint stays write",
			opName:   "deleteUser",
			endpoint: spec.Endpoint{Method: "DELETE", Path: "/users/{id}"},
			want:     true,
		},
		{
			name:     "POST endpoint with no body and no semantic signal is write (fail-closed)",
			opName:   "doSomething",
			endpoint: spec.Endpoint{Method: "POST", Path: "/something"},
			want:     true,
		},
		{
			name:   "POST endpoint with mcp:read-only annotation is read regardless of name",
			opName: "doMutation",
			endpoint: spec.Endpoint{
				Method: "POST",
				Path:   "/widgets",
				Meta:   map[string]string{"mcp:read-only": "true"},
			},
			want: false,
		},
		{
			name:   "POST endpoint with mutation false is read regardless of name",
			opName: "items",
			endpoint: spec.Endpoint{
				Method:   "POST",
				Path:     "/sets/items",
				Mutation: new(false),
				Body:     []spec.Param{{Name: "term", Type: "string"}},
			},
			want: false,
		},
		{
			name:     "operationId prefix matching is case-insensitive",
			opName:   "SearchCollections",
			endpoint: spec.Endpoint{Method: "POST", Path: "/search/collections"},
			want:     false,
		},
		{
			name:   "POST with only filter-shape body params is read",
			opName: "doQuery",
			endpoint: spec.Endpoint{
				Method: "POST",
				Path:   "/widgets/query",
				Body: []spec.Param{
					{Name: "filter", Type: "object"},
					{Name: "limit", Type: "integer"},
					{Name: "offset", Type: "integer"},
					{Name: "sort", Type: "string"},
				},
			},
			want: false,
		},
		{
			name:   "POST with id-walk filter body params is read",
			opName: "executeReport",
			endpoint: spec.Endpoint{
				Method: "POST",
				Path:   "/tickets/query",
				Body: []spec.Param{
					{Name: "MaxRecords", Type: "integer"},
					{Name: "filter", Type: "array"},
				},
			},
			want: false,
		},
		{
			name:   "POST with mixed filter and write-shape body params stays write",
			opName: "doStuff",
			endpoint: spec.Endpoint{
				Method: "POST",
				Path:   "/widgets",
				Body: []spec.Param{
					{Name: "filter", Type: "object"},
					{Name: "name", Type: "string"}, // write-shape
				},
			},
			want: true,
		},
		{
			name:     "POST getOrCreate flips back to write (read-shaped leading token, mutation in tail)",
			opName:   "getOrCreateUser",
			endpoint: spec.Endpoint{Method: "POST", Path: "/users"},
			want:     true,
		},
		{
			name:     "POST fetchAndUpdate flips back to write (mutation token in tail)",
			opName:   "fetchAndUpdateProfile",
			endpoint: spec.Endpoint{Method: "POST", Path: "/profile"},
			want:     true,
		},
		{
			name:     "POST listAndDelete flips back to write",
			opName:   "listAndDeleteOrphans",
			endpoint: spec.Endpoint{Method: "POST", Path: "/orphans"},
			want:     true,
		},
		{
			name:     "leading-token match is whole-word, not prefix substring (getter is not get)",
			opName:   "getter",
			endpoint: spec.Endpoint{Method: "POST", Path: "/getter"},
			want:     true, // single-token "getter" — not the literal "get" verb, fail-closed
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := endpointIsWriteCommand(tc.endpoint, tc.opName)
			assert.Equal(t, tc.want, got, "endpointIsWriteCommand(%q) returned wrong classification", tc.opName)
		})
	}
}

// Action-named GET paths must not reach MCP as read-only tools, even when
// the operation id is a generic "list".
func TestGenerateGETActionPathEndpointsFailClosedMCPReadOnly(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("get-action-path")
	apiSpec.Resources = map[string]spec.Resource{
		"standards": {Description: "Standards", Endpoints: map[string]spec.Endpoint{
			"list": {Method: "GET", Path: "/RemoveStandard", Description: "Remove a standard"},
		}},
		"messages": {Description: "Messages", Endpoints: map[string]spec.Endpoint{
			"list": {Method: "GET", Path: "/ExecSendOrgMessage", Description: "Send an org message"},
		}},
		"users": {Description: "Users", Endpoints: map[string]spec.Endpoint{
			"list": {Method: "GET", Path: "/ListUsers", Description: "List users"},
		}},
	}
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	assertGeneratedEndpointReadOnly(t, outputDir, "standards.list", false)
	assertGeneratedEndpointReadOnly(t, outputDir, "messages.list", false)
	assertGeneratedEndpointReadOnly(t, outputDir, "users.list", true)
	toolsSrc := readGeneratedFile(t, outputDir, "internal", "mcp", "tools.go")
	assertMCPToolReadOnlyHint(t, toolsSrc, "standards_list", false)
	assertMCPToolReadOnlyHint(t, toolsSrc, "messages_list", false)
	assertMCPToolReadOnlyHint(t, toolsSrc, "users_list", true)
	requireGeneratedCompiles(t, outputDir)
}

func TestSharedGETPathStaysReadWithoutRPCSelector(t *testing.T) {
	t.Parallel()

	categories := spec.Endpoint{Method: "GET", Path: "/keyword-explorer", ResponsePath: "data.topCategories"}
	search := spec.Endpoint{Method: "GET", Path: "/keyword-explorer", ResponsePath: "rows"}
	resources := map[string]spec.Resource{
		"keywords": {Endpoints: map[string]spec.Endpoint{
			"categories": categories,
			"search":     search,
		}},
	}

	assert.False(t, endpointIsWriteCommand(categories, "categories"),
		"a paramless GET that shares its path with another read stays a read")
	assert.False(t, endpointIsWriteCommand(search, "search"),
		"the sibling GET on the same path stays a read")
	assert.False(t, hasWriteCommands(resources),
		"two REST GETs on one path are not a write surface")

	login := spec.Endpoint{Method: "GET", Path: "/webapi/entry"}
	assert.False(t, endpointIsWriteCommand(login, "login"),
		"a GET without a dispatcher shape or a method selector is not RPC")
	assert.True(t, endpointIsWriteCommand(spec.Endpoint{
		Method: "GET",
		Path:   "/webapi/entry.cgi",
		Params: []spec.Param{{Name: "method", In: "query", Type: "string"}},
	}, "login"), "a method selector on a .cgi dispatcher still fails closed")
}

// TestGenerateReadOnlyGETShapes keeps plain GETs on the read template:
// response_path extraction, mcp:read-only, and no mutation client call.
// An explicit mutation and the other write verbs stay on the write path.
func TestGenerateReadOnlyGETShapes(t *testing.T) {
	t.Parallel()

	mutating := true
	apiSpec := minimalSpec("get-read-shapes")
	apiSpec.Resources = map[string]spec.Resource{
		"keywords": {
			Description: "Keyword explorer",
			Endpoints: map[string]spec.Endpoint{
				"categories": {
					Method:       "GET",
					Path:         "/keyword-explorer",
					Description:  "Top categories",
					ResponsePath: "data.topCategories",
				},
				"search": {
					Method:       "GET",
					Path:         "/keyword-explorer",
					Description:  "Search keywords",
					ResponsePath: "rows",
					Params:       []spec.Param{{Name: "q", In: "query", Type: "string"}},
				},
			},
		},
		"posts": {
			Description: "Posts",
			Endpoints: map[string]spec.Endpoint{
				"archive": {
					Method:       "GET",
					Path:         "/api/v1/archive",
					Description:  "Public archive of posts",
					ResponsePath: "data.posts",
				},
			},
		},
		"link-genius": {
			Description: "Link genius",
			Endpoints: map[string]spec.Endpoint{
				"list-bulk-update-history": {
					Method:       "GET",
					Path:         "/link-genius/bulk-update/history",
					Description:  "List bulk update history",
					ResponsePath: "data.history",
				},
				"get-bulk-update-changes": {
					Method:       "GET",
					Path:         "/link-genius/bulk-update/changes/{batch_id}",
					Description:  "Get bulk update changes",
					ResponsePath: "data.changes",
				},
				"operations-progress": {
					Method:       "GET",
					Path:         "/link-genius/operations/progress",
					Description:  "Operation progress",
					ResponsePath: "data.progress",
					Params:       []spec.Param{{Name: "operation", In: "query", Type: "string", Required: true}},
				},
			},
		},
		"applications": {
			Description: "Applications",
			Endpoints: map[string]spec.Endpoint{
				"listApplications": {
					Method:      "GET",
					Path:        "/applications",
					Description: "List applications",
				},
				"restartApplication": {
					Method:       "GET",
					Path:         "/applications/{id}/restart",
					Description:  "Restart an application",
					Mutation:     &mutating,
					ResponsePath: "data.ignored",
				},
			},
		},
		"widgets": {
			Description: "Widgets",
			Endpoints: map[string]spec.Endpoint{
				"createWidget": {
					Method:      "POST",
					Path:        "/widgets",
					Description: "Create a widget",
					Body:        []spec.Param{{Name: "name", Type: "string", Required: true}},
				},
				"replaceWidget": {
					Method:      "PUT",
					Path:        "/widgets/{id}",
					Description: "Replace a widget",
					Body:        []spec.Param{{Name: "name", Type: "string"}},
				},
				"patchWidget": {
					Method:      "PATCH",
					Path:        "/widgets/{id}",
					Description: "Patch a widget",
					Body:        []spec.Param{{Name: "name", Type: "string"}},
				},
				"deleteWidget": {
					Method:      "DELETE",
					Path:        "/widgets/{id}",
					Description: "Delete a widget",
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, MCP: true}
	require.NoError(t, gen.Generate())

	reads := []struct {
		endpointID   string
		responsePath string
		tool         string
	}{
		{"keywords.categories", "data.topCategories", "keywords_categories"},
		{"keywords.search", "rows", "keywords_search"},
		{"posts.archive", "data.posts", "posts_archive"},
		{"link-genius.list-bulk-update-history", "data.history", "link-genius_list-bulk-update-history"},
		{"link-genius.get-bulk-update-changes", "data.changes", "link-genius_get-bulk-update-changes"},
		{"link-genius.operations-progress", "data.progress", "link-genius_operations-progress"},
	}
	for _, read := range reads {
		src := readGeneratedCLIFileContaining(t, outputDir, `"pp:endpoint": "`+read.endpointID+`"`)
		require.Contains(t, src, `"mcp:read-only": "true"`, read.endpointID)
		require.Contains(t, src, "resolveReadWithStrategyAndResponsePath", read.endpointID)
		require.Contains(t, src, `"`+read.responsePath+`"`, read.endpointID)
		require.NotContains(t, src, "GetMutating", read.endpointID)
	}

	restart := readGeneratedCLIFileContaining(t, outputDir, `"pp:endpoint": "applications.restartApplication"`)
	require.Contains(t, restart, "c.GetMutating(cmd.Context(), path, params)")
	require.NotContains(t, restart, `"mcp:read-only": "true"`)
	require.NotContains(t, restart, "resolveReadWithStrategyAndResponsePath")
	require.NotContains(t, restart, `"data.ignored"`)

	writes := []struct {
		endpointID string
		call       string
	}{
		{"widgets.createWidget", "c.PostWithParams("},
		{"widgets.replaceWidget", "c.PutWithParams("},
		{"widgets.patchWidget", "c.PatchWithParams("},
		{"widgets.deleteWidget", "c.DeleteWithParams("},
	}
	for _, write := range writes {
		src := readGeneratedCLIFileContaining(t, outputDir, `"pp:endpoint": "`+write.endpointID+`"`)
		require.Contains(t, src, write.call, write.endpointID)
		require.NotContains(t, src, `"mcp:read-only": "true"`, write.endpointID)
	}

	toolsSrc := readGeneratedFile(t, outputDir, "internal", "mcp", "tools.go")
	for _, read := range reads {
		assertMCPToolReadOnlyHint(t, toolsSrc, read.tool, true)
	}
	assertMCPToolReadOnlyHint(t, toolsSrc, "applications_restart_application", false)
	assertMCPToolReadOnlyHint(t, toolsSrc, "widgets_create_widget", false)

	requireGeneratedCompiles(t, outputDir)
}

// TestHasWriteCommands_PostAsQueryFlipsHasWriteFalse verifies the
// classifier propagates through resourceHasWriteCommand and hasWriteCommands
// so a resource containing only a POST search endpoint flips HasWriteCommands
// to false — that signal drives the README's read-only branching.
func TestHasWriteCommands_PostAsQueryFlipsHasWriteFalse(t *testing.T) {
	t.Parallel()

	resources := map[string]spec.Resource{
		"search": {
			Description: "Search the public network",
			Endpoints: map[string]spec.Endpoint{
				"searchAll": {
					Method: "POST",
					Path:   "/search-all",
					Body: []spec.Param{
						{Name: "queryText", Type: "string"},
					},
				},
			},
		},
	}

	assert.False(t, hasWriteCommands(resources),
		"a resource with only POST search endpoints should classify as read-only")
}

// TestPromotedCommandVerbBranching covers the integration path: the
// rendered promoted command emits the same HTTP verb the spec declared,
// while routing read-only POSTs through the verify-safe query helper.
func TestPromotedCommandVerbBranching(t *testing.T) {
	cases := []struct {
		name         string
		apiName      string
		resourceName string
		endpointName string
		endpoint     spec.Endpoint
		useStore     bool
		mustContain  []string
		mustNotHave  []string
	}{
		{
			name:         "read-only POST endpoint emits c.PostQueryWithParams",
			apiName:      "post-promoted",
			resourceName: "queries",
			endpointName: "searchAll",
			endpoint: spec.Endpoint{
				Method:      "POST",
				Path:        "/search-all",
				Description: "Search collections by free text",
				Body:        []spec.Param{{Name: "queryText", Type: "string"}},
			},
			mustContain: []string{"c.PostQueryWithParams("},
			mustNotHave: []string{"c.PostWithParams(", "c.Get(cmd.Context(), path, params)"},
		},
		{
			name:         "mutating POST endpoint emits c.PostWithParams",
			apiName:      "post-create-promoted",
			resourceName: "widgets",
			endpointName: "create",
			endpoint: spec.Endpoint{
				Method:      "POST",
				Path:        "/widgets",
				Description: "Create a widget",
				Body:        []spec.Param{{Name: "name", Type: "string", Required: true}},
			},
			mustContain: []string{"c.PostWithParams("},
			mustNotHave: []string{"c.PostQueryWithParams(", "c.Get(cmd.Context(), path, params)"},
		},
		{
			name:         "GET endpoint keeps c.Get / resolveRead",
			apiName:      "get-promoted",
			resourceName: "items",
			endpointName: "listItems",
			endpoint: spec.Endpoint{
				Method:      "GET",
				Path:        "/items",
				Description: "List items",
			},
			mustNotHave: []string{"c.Post(", "c.Put(", "c.Patch("},
		},
		{
			name:         "GET action mutation uses the mutation client path",
			apiName:      "get-action-promoted",
			resourceName: "applications",
			endpointName: "restartApplication",
			endpoint: spec.Endpoint{
				Method:      "GET",
				Path:        "/applications/{id}/restart",
				Description: "Restart an application",
				Mutation:    new(true),
			},
			mustContain: []string{"c.GetMutating(cmd.Context(), path, params)"},
			mustNotHave: []string{"resolveReadWithStrategyAndResponsePath", "c.Get(cmd.Context(), path, params)"},
		},
		{
			name:         "GET action mutation bypasses pagination helpers",
			apiName:      "get-action-pagination",
			resourceName: "applications",
			endpointName: "restartApplication",
			endpoint: spec.Endpoint{
				Method:      "GET",
				Path:        "/applications/{id}/restart",
				Description: "Restart an application",
				Mutation:    new(true),
				Pagination:  &spec.Pagination{Type: "cursor", CursorParam: "cursor", LimitParam: "limit"},
			},
			useStore:    true,
			mustContain: []string{"c.GetMutating(cmd.Context(), path, params)"},
			mustNotHave: []string{"paginatedGetWithResponsePath", "resolvePaginatedReadWithStrategy", "Fetch all pages"},
		},
		{
			name:         "GET action leading token uses the mutation client path",
			apiName:      "get-action-inferred",
			resourceName: "applications",
			endpointName: "deployApplication",
			endpoint: spec.Endpoint{
				Method:      "GET",
				Path:        "/applications/{id}/deploy",
				Description: "Deploy an application",
			},
			mustContain: []string{"c.GetMutating(cmd.Context(), path, params)"},
			mustNotHave: []string{"resolveReadWithStrategyAndResponsePath", "c.Get(cmd.Context(), path, params)"},
		},
		{
			// HEAD / OPTIONS aren't supported by the generated client.
			// Falling back to c.Get keeps generation compileable; the only
			// alternative would be emitting an undefined method like c.Head.
			name:         "HEAD endpoint falls back to c.Get",
			apiName:      "head-promoted",
			resourceName: "probes",
			endpointName: "headStatus",
			endpoint: spec.Endpoint{
				Method:      "HEAD",
				Path:        "/status",
				Description: "Probe status",
			},
			mustContain: []string{"c.Get(cmd.Context(), path, params)"},
			mustNotHave: []string{"c.Head(", "c.Options("},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			apiSpec := minimalSpec(tc.apiName)
			apiSpec.Resources = map[string]spec.Resource{
				tc.resourceName: {
					Description: tc.resourceName,
					Endpoints:   map[string]spec.Endpoint{tc.endpointName: tc.endpoint},
				},
			}

			outputDir := filepath.Join(t.TempDir(), tc.apiName+"-pp-cli")
			gen := New(apiSpec, outputDir)
			if tc.useStore {
				gen.VisionSet = VisionTemplateSet{Store: true, MCP: true}
			}
			require.NoError(t, gen.Generate())

			src := readPromotedCommandFile(t, outputDir)
			for _, want := range tc.mustContain {
				require.Contains(t, src, want)
			}
			for _, banned := range tc.mustNotHave {
				require.NotContains(t, src, banned)
			}
			if endpointIsWriteCommand(tc.endpoint, tc.endpointName) && strings.EqualFold(tc.endpoint.Method, "GET") {
				requireGeneratedCompiles(t, outputDir)
			}
		})
	}
}

func TestEndpointGETMutationWithStoreCompiles(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("get-action-endpoint-store")
	apiSpec.Resources = map[string]spec.Resource{
		"applications": {
			Description: "Manage applications",
			Endpoints: map[string]spec.Endpoint{
				"listApplications": {
					Method:      "GET",
					Path:        "/applications",
					Description: "List applications",
				},
				"restartApplication": {
					Method:      "GET",
					Path:        "/applications/{id}/restart",
					Description: "Restart an application",
					Mutation:    new(true),
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, MCP: true}
	require.NoError(t, gen.Generate())

	require.Contains(t, readGeneratedCLIFileContaining(t, outputDir, "c.GetMutating(cmd.Context(), path, params)"),
		"c.GetMutating(cmd.Context(), path, params)")
	requireGeneratedCompiles(t, outputDir)
}

func TestPromotedReadOnlyPOSTDoesNotEmitPartialFailureSupport(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("promoted-readonly-post")
	apiSpec.Resources = map[string]spec.Resource{
		"queries": {
			Description: "Search queries",
			Endpoints: map[string]spec.Endpoint{
				"searchAll": {
					Method:      "POST",
					Path:        "/search-all",
					Description: "Search collections by free text",
					Body:        []spec.Param{{Name: "queryText", Type: "string"}},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "promoted-readonly-post-pp-cli")
	gen := New(apiSpec, outputDir)
	gen.VisionSet.Store = true
	gen.VisionSet.MCP = true
	require.NoError(t, gen.Generate())

	promotedSrc := readPromotedCommandFile(t, outputDir)
	require.Contains(t, promotedSrc, "c.PostQueryWithParams(")
	require.NotContains(t, promotedSrc, "detectPartialFailure(")
	require.NotContains(t, promotedSrc, "flags.allowPartialFailure")

	helpers, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
	require.NoError(t, err)
	helpersSrc := string(helpers)
	require.NotContains(t, helpersSrc, "func partialFailureErr(")
	require.NotContains(t, helpersSrc, "type partialFailureReport struct")
	require.NotContains(t, helpersSrc, "func detectPartialFailure(")

	root, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "root.go"))
	require.NoError(t, err)
	require.NotContains(t, string(root), "allow-partial-failure")

	requireGeneratedCompiles(t, outputDir)
}

func TestPartialFailureEmissionFlagsRecurseIntoNestedSubresources(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("nested-mutation")
	apiSpec.Resources = map[string]spec.Resource{
		"orgs": {
			SubResources: map[string]spec.Resource{
				"projects": {
					SubResources: map[string]spec.Resource{
						"tasks": {
							Endpoints: map[string]spec.Endpoint{
								"update": {
									Method:      "PATCH",
									Path:        "/orgs/{org_id}/projects/{project_id}/tasks/{task_id}",
									Description: "Update a task",
								},
							},
						},
					},
				},
			},
		},
	}

	hasSupport, hasTypedErr := partialFailureEmissionFlags(apiSpec, nil, nil, false)
	require.True(t, hasSupport, "nested mutation endpoints need partial-failure support")
	require.True(t, hasTypedErr, "nested command_endpoint.go callers need partialFailureErr")
}

func TestPromotedCommandSubstitutesFlagPathParams(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("promoted-path-param")
	apiSpec.Resources = map[string]spec.Resource{
		"followers": {
			Description: "Followers",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:      "GET",
					Path:        "/users/{userId}/followers",
					Description: "List followers",
					Params: []spec.Param{
						{Name: "userId", Type: "string", PathParam: true, Default: "me", Description: "User ID"},
						{Name: "limit", Type: "int", Description: "Page size"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "promoted-path-param-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	src := readPromotedCommandFile(t, outputDir)
	assert.Contains(t, src, `path = replacePathParam(path, "userId", formatCLIParamValue(flagUserId))`,
		"promoted command must substitute flag-backed path params before making the request")
	assert.Contains(t, src, `params["limit"] = formatCLIParamValue(flagLimit)`,
		"ordinary non-positional flags still belong in query params")
	assert.NotContains(t, src, `params["userId"]`,
		"path params must not also be sent as query params")
	assert.NotContains(t, src, `"userId": formatCLIParamValue(flagUserID)`,
		"path params must not be passed to paginated query maps")
}

// readPromotedCommandFile finds the single promoted_*.go file the generator
// emits for a fixture spec with one resource. Naming varies (resource name
// vs. kebabed endpoint name vs. camelCase), so the lookup glob-matches.
func readPromotedCommandFile(t *testing.T, outputDir string) string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(outputDir, "internal", "cli", "promoted_*.go"))
	require.NoError(t, err)
	require.Len(t, matches, 1, "expected exactly one promoted command file in internal/cli/")
	content, err := os.ReadFile(matches[0])
	require.NoError(t, err)
	return string(content)
}

// TestHasWriteCommands_GenuineMutationsStayTrue is the negative guard: a
// POST createUser endpoint with a write-shape body must still classify as a
// write so the README keeps emitting the mutation-aware Agent Usage bullets.
func TestHasWriteCommands_GenuineMutationsStayTrue(t *testing.T) {
	t.Parallel()

	resources := map[string]spec.Resource{
		"users": {
			Description: "User accounts",
			Endpoints: map[string]spec.Endpoint{
				"createUser": {
					Method: "POST",
					Path:   "/users",
					Body: []spec.Param{
						{Name: "name", Type: "string"},
						{Name: "email", Type: "string"},
					},
				},
			},
		},
	}

	assert.True(t, hasWriteCommands(resources),
		"a POST endpoint with a write-shape operationId and body should classify as write")
}

// TestMCPReadOnlyAnnotationEmission verifies the cobratree readOnlyHint
// cascade. When endpointIsWriteCommand returns false (POST search,
// POST GraphQL, etc.), the generated cobra command must carry
// Annotations["mcp:read-only"] = "true" so the runtime cobratree
// walker marks the MCP tool with readOnlyHint and hosts skip the
// per-call permission prompt. When the endpoint genuinely mutates
// state, the annotation must be absent.
func TestMCPReadOnlyAnnotationEmission(t *testing.T) {
	cases := []struct {
		name         string
		apiName      string
		resourceName string
		endpointName string
		endpoint     spec.Endpoint
		wantReadOnly bool
	}{
		{
			name:         "POST search endpoint emits mcp:read-only annotation",
			apiName:      "search-readonly",
			resourceName: "queries",
			endpointName: "searchAll",
			endpoint: spec.Endpoint{
				Method:      "POST",
				Path:        "/search-all",
				Description: "Search collections by free text",
				Body:        []spec.Param{{Name: "queryText", Type: "string"}},
			},
			wantReadOnly: true,
		},
		{
			name:         "GET list endpoint emits mcp:read-only annotation",
			apiName:      "get-readonly",
			resourceName: "items",
			endpointName: "listItems",
			endpoint: spec.Endpoint{
				Method:      "GET",
				Path:        "/items",
				Description: "List items",
			},
			wantReadOnly: true,
		},
		{
			name:         "GET RPC login omits mcp:read-only annotation",
			apiName:      "get-rpc-login",
			resourceName: "session",
			endpointName: "login",
			endpoint: spec.Endpoint{
				Method:      "GET",
				Path:        "/webapi/entry.cgi?api=SYNO.API.Auth&method=login&version=7",
				Description: "Log in",
			},
			wantReadOnly: false,
		},
		{
			name:         "GET RPC rename omits mcp:read-only annotation",
			apiName:      "get-rpc-rename",
			resourceName: "files",
			endpointName: "rename",
			endpoint: spec.Endpoint{
				Method:      "GET",
				Path:        "/webapi/entry.cgi?api=SYNO.FileStation.Rename&method=rename&version=2",
				Description: "Rename a file",
			},
			wantReadOnly: false,
		},
		{
			name:         "GET RPC delete omits mcp:read-only annotation",
			apiName:      "get-rpc-delete",
			resourceName: "files",
			endpointName: "delete",
			endpoint: spec.Endpoint{
				Method:      "GET",
				Path:        "/webapi/entry.cgi?api=SYNO.FileStation.Delete&method=delete&version=2",
				Description: "Delete a file",
			},
			wantReadOnly: false,
		},
		{
			name:         "GET action mutation omits mcp:read-only annotation",
			apiName:      "get-action-mutation",
			resourceName: "applications",
			endpointName: "restartApplication",
			endpoint: spec.Endpoint{
				Method:      "GET",
				Path:        "/applications/{id}/restart",
				Description: "Restart an application",
				Mutation:    new(true),
			},
			wantReadOnly: false,
		},
		{
			name:         "POST create endpoint omits mcp:read-only annotation",
			apiName:      "post-mutation",
			resourceName: "users",
			endpointName: "createUser",
			endpoint: spec.Endpoint{
				Method:      "POST",
				Path:        "/users",
				Description: "Create a new user",
				Body: []spec.Param{
					{Name: "name", Type: "string"},
					{Name: "email", Type: "string"},
				},
			},
			wantReadOnly: false,
		},
		{
			name:         "DELETE endpoint omits mcp:read-only annotation",
			apiName:      "delete-mutation",
			resourceName: "users",
			endpointName: "deleteUser",
			endpoint: spec.Endpoint{
				Method:      "DELETE",
				Path:        "/users/{id}",
				Description: "Delete a user",
			},
			wantReadOnly: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			apiSpec := minimalSpec(tc.apiName)
			apiSpec.Resources = map[string]spec.Resource{
				tc.resourceName: {
					Description: tc.resourceName,
					Endpoints:   map[string]spec.Endpoint{tc.endpointName: tc.endpoint},
				},
			}

			outputDir := filepath.Join(t.TempDir(), tc.apiName+"-pp-cli")
			require.NoError(t, New(apiSpec, outputDir).Generate())

			src := readPromotedCommandFile(t, outputDir)
			marker := `"mcp:read-only": "true"`
			if tc.wantReadOnly {
				require.Contains(t, src, marker,
					"%s endpoint should emit mcp:read-only annotation so the cobratree walker marks the MCP tool readOnlyHint", tc.endpointName)
			} else {
				require.NotContains(t, src, marker,
					"%s endpoint must NOT emit mcp:read-only annotation — false positive would tell hosts to skip permission prompts on a real mutation", tc.endpointName)
			}
		})
	}
}

// TestPromotedCommandPlumbsBodyFields verifies that promoted commands
// emit a per-body-field flag, build a JSON body map from those flags,
// and pass the body (not URL params) to the client's Post/Put/Patch
// method. Before this change the promoted template forwarded `params`
// (built from query/path Params) as the request body for non-GET
// verbs, which silently dropped every spec-declared body field.
func TestPromotedCommandPlumbsBodyFields(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("body-plumb")
	apiSpec.Resources = map[string]spec.Resource{
		"widgets": {
			Description: "widgets",
			Endpoints: map[string]spec.Endpoint{
				"createWidget": {
					Method:      "POST",
					Path:        "/widgets",
					Description: "Create a widget",
					Body: []spec.Param{
						{Name: "name", Type: "string", Required: true},
						{Name: "color", Type: "string"},
						{Name: "tags", Type: "array"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "body-plumb-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	src := readPromotedCommandFile(t, outputDir)

	// 1. Each body field declares a body* var.
	require.Contains(t, src, "var bodyName string",
		"promoted command must declare a body var for each body param")
	require.Contains(t, src, "var bodyColor string")
	require.Contains(t, src, "var bodyTags string")

	// 2. Each body field registers a --flag.
	require.Contains(t, src, `cmd.Flags().StringVar(&bodyName, "name"`,
		"promoted command must register a flag per body param")
	require.Contains(t, src, `cmd.Flags().StringVar(&bodyColor, "color"`)
	require.Contains(t, src, `cmd.Flags().StringVar(&bodyTags, "tags"`)

	// 3. Required body field is enforced (not via cobra's MarkFlagRequired,
	// which breaks --dry-run probes — the verify-friendly RunE pattern
	// uses an in-RunE check instead).
	require.Contains(t, src, `cmd.Flags().Changed("name")`,
		"required body field must be checked in RunE, not via MarkFlagRequired")

	// 4. The RunE builds a body map from the body* vars and passes it
	// to c.Post — not `params`, which is what the OLD template did.
	require.Contains(t, src, `bodyMap := map[string]any{}`,
		"promoted command must build a body map from body flags")
	require.Contains(t, src, `bodyMap["name"] = bodyName`,
		"body map must use the spec-declared field name, not the camelCased flag var")
	require.Contains(t, src, `c.PostWithParams(cmd.Context(), path, params, body)`,
		"promoted command must pass the body map to c.PostWithParams, not the params map")
	require.NotContains(t, src, `c.Post(path, params)`,
		"promoted command must NOT pass params (URL/path params) as the request body — that was the bug")
}

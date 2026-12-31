package generator

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/browsersniff"
	"github.com/mvanhorn/cli-printing-press/v4/internal/graphql"
	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/mvanhorn/cli-printing-press/v4/internal/openapi"
	"github.com/mvanhorn/cli-printing-press/v4/internal/profiler"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/encoding/japanese"
)

func TestGenerateProjectsCompile(t *testing.T) {
	t.Parallel()

	// expectedFiles is the total file count per fixture; mustInclude is
	// the set of paths that every generated CLI must ship regardless of
	// spec shape. Two assertions instead of one: count guards against
	// templates silently disappearing, mustInclude guards against
	// renames/moves that preserve the count but break consumers. When a
	// new always-emitted template is added, bump expectedFiles for each
	// fixture and add the path to mustInclude. When a template is
	// renamed, only mustInclude needs updating.
	// mustInclude lists files emitted by gen.Generate() directly. Files
	// produced by downstream steps (tools-manifest.json from
	// manifest-gen, workflow_verify.yaml from the publish pipeline,
	// dogfood-results.json from dogfood) aren't in scope for this test
	// — it only exercises the generator.
	mustInclude := []string{
		"go.mod",
		"Makefile",
		".gitignore",
		".goreleaser.yaml",
		"AGENTS.md",
		"CLAUDE.md",
		"README.md",
		"SKILL.md",
		"internal/cli/root.go",
		"internal/cli/version.go",
		"internal/cli/which.go",
		"internal/cli/profile.go",
		"internal/cli/platform_client.go",
		"internal/cli/platform_cli_test.go",
		"internal/cli/platform_window.go",
		"internal/cli/platform_window_test.go",
		"internal/cli/feedback.go",
		"internal/cli/deliver_download_test.go",
		"internal/cli/deliver_spacefast.go",
		"internal/cli/deliver_spacefast_test.go",
		"internal/cli/agent_context.go",
		"internal/cli/pagecursor.go",
		"internal/cli/root_test.go",
		"internal/cli/sync_hint.go",
		"internal/cli/sync_hint_test.go",
		"internal/cliutil/fanout.go",
		"internal/cliutil/text.go",
		"internal/cliutil/probe.go",
		"internal/cliutil/ratelimit.go",
		"internal/cliutil/verifyenv.go",
		"internal/cliutil/paths.go",
		"internal/cliutil/paths_test.go",
		"internal/cliutil/extractnumber.go",
		"internal/cliutil/extractnumber_test.go",
		"internal/cliutil/jwtshape.go",
		"internal/cliutil/jwtshape_test.go",
		"internal/cliutil/duration.go",
		"internal/cliutil/duration_test.go",
		"internal/cliutil/odata_date.go",
		"internal/cliutil/odata_date_test.go",
		"internal/cliutil/query.go",
		"internal/cliutil/query_test.go",
		"internal/cliutil/envassign.go",
		"internal/cliutil/envassign_test.go",
		"internal/cliutil/cliutil_test.go",
		"internal/client/client.go",
		"internal/client/client_test.go",
		"internal/client/platform_rate_limit_test.go",
		"internal/client/client_verify_short_circuit_test.go",
		"internal/config/config.go",
		"internal/cli/resource_paths.go",
		"internal/store/extras.go",
		"internal/platform/profile.go",
		"internal/platform/perms_unix.go",
		"internal/platform/perms_windows.go",
		"internal/platform/gate.go",
		"internal/platform/metadata.go",
		"internal/platform/migration.go",
		"internal/platform/ratelimit.go",
		"internal/platform/receipt.go",
		"internal/platform/testdata/receipt-status-golden.json",
		"internal/platform/doctor.go",
		"internal/platform/conformance_test.go",
		"internal/client/platform_budget_test.go",
		"internal/mcp/bound/bound.go",
		"internal/mcp/bound/bound_test.go",
		"internal/mcp/platform_gate.go",
		"internal/mcp/platform_gate_test.go",
		"internal/mcp/cobratree/walker.go",
		"internal/mcp/cobratree/classify.go",
		"internal/mcp/cobratree/typemap.go",
		"internal/mcp/cobratree/shellout.go",
		"internal/mcp/cobratree/shellout_test.go",
		"internal/mcp/cobratree/cli_path.go",
		"internal/mcp/cobratree/names.go",
		"internal/mcp/mirror_property_names_test.go",
		"internal/cliutil/testenv/testenv.go",
		"internal/cliutil/testenv/sandbox_unix.go",
		"internal/cliutil/testenv/sandbox_windows.go",
		"internal/cliutil/filelock.go",
		"internal/cliutil/filelock_unix.go",
		"internal/cliutil/filelock_windows.go",
		"internal/cliutil/windows_account.go",
		"internal/cliutil/filelock_test.go",
		"internal/cliutil/creds_perms_eval.go",
		"internal/cliutil/darwin_acl.go",
		"internal/cliutil/darwin_acl_darwin.go",
		"internal/cliutil/darwin_acl_test.go",
		"internal/cliutil/darwin_acl_live_test.go",
	}

	tests := []struct {
		name          string
		specPath      string
		expectedFiles int
	}{
		// expectedFiles is total file count under the generated tree.
		// Bump it AND add to mustInclude above when adding always-emitted
		// templates. Per-spec dynamic files (per-resource command files,
		// generated tests) account for the difference between fixtures.
		// Counts include the default-on learn loop tree + forced store.
		// +4 vs prior baseline: the read-time creds-perms guard emits 4 auth-gated
		// files (creds_perms_eval.go, _eval_test.go, _unix.go, _windows.go) for every
		// token-bearing spec. All three of these fixtures persist a token.
		// +1 more (A3): config_perms_test.go, the behavioral test proving the
		// read-time guard is wired into config.Load — also auth-gated, so it lands
		// for every token-bearing spec.
		// +1 more (A4): credentials_perms_test.go, the behavioral test proving the
		// read-time guard is wired into cliutil.LoadCredentials — also auth-gated,
		// so it lands for every token-bearing spec.
		// +12: shared platform multitenancy runtime, CLI integration, migration,
		// receipt goldens, and
		// black-box/conformance coverage emitted for every printed CLI.
		// +2: MCP tenant-gate middleware and its single-gate conformance tests.
		// +1: fail-closed endpoint-budget lookup conformance coverage.
		// +2: command and MCP platform-window adoption plus conformance tests.
		// +1: internal/cliutil/testenv, the sandbox helper every emitted test
		// routes its HOME/USERPROFILE isolation through.
		// +2: platform-specific private-file permission helpers.
		// +1: cmd/<cli>-pp-mcp/http_auth_test.go for the HTTP caller-auth contract.
		// +4: cliutil.WithFileLock (filelock.go + unix/windows + test) so
		// learn-loop audit/teach.log rotation is cross-process safe.
		// +1: root .gitignore so local binaries are ignored without hiding cmd/<name>/.
		// +1: internal/cli/deliver_download_test.go, private download-path coverage.
		// +1: internal/cli/export_perms_test.go when export is emitted.
		// +1: internal/mcp/mirror_property_names_test.go, the root-command
		// property-name grammar check for cobratree mirrors.
		// +4: store_adopt_{linux,darwin,windows,other}.go. Not always-emitted:
		// only a local store plus credential auth. All three fixtures qualify.
		// +2: cliutil.EncodeQuery and its test.
		// +1: creds_perms_windows_test.go, the Windows SDDL alias resolver
		// test. Auth-gated, so it lands for every token-bearing spec.
		// +4: darwin ACL judgment (darwin_acl.go, darwin_acl_darwin.go,
		// darwin_acl_test.go, darwin_acl_live_test.go). Always emitted:
		// profile checks exist when auth is none.
		// +1: cliutil/windows_account.go, the shared Windows SID helpers.
		// +1: internal/cli/local_data.go, the always-emitted local-data purge.
		// +2: cliutil.EnvAssignHint and its GOOS test.
		// +2: internal/cli/deliver_spacefast.go and its test, the always-emitted
		// spacefast:<name> deliver sink.
		// +1: internal/cli/pagecursor.go, the single-page cursor helper mcp-sync rewrites.
		// +1: references/automatic-learning.md, the learn protocol SKILL.md points to.
		{name: "stytch", specPath: filepath.Join("..", "..", "testdata", "stytch.yaml"), expectedFiles: 200},
		{name: "clerk", specPath: filepath.Join("..", "..", "testdata", "clerk.yaml"), expectedFiles: 204},
		{name: "loops", specPath: filepath.Join("..", "..", "testdata", "loops.yaml"), expectedFiles: 201},
	}

	for _, tt := range tests {
		tt := tt //nolint:modernize // keep the parallel subtest capture explicit
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			apiSpec, err := spec.Parse(tt.specPath)
			require.NoError(t, err)

			outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
			gen := New(apiSpec, outputDir)
			require.NoError(t, gen.Generate())

			require.Equal(t, tt.expectedFiles, countFiles(t, outputDir))

			// Beyond the count, every fixture must contain these
			// always-emitted files. Catches the rename / move case
			// that preserves the count but breaks consumers.
			for _, rel := range mustInclude {
				path := filepath.Join(outputDir, rel)
				_, err := os.Stat(path)
				require.NoError(t, err, "must-include path missing: %s", rel)
			}

			runGoCommand(t, outputDir, "mod", "tidy")
			runGoCommand(t, outputDir, "build", "./...")
			runGoCommand(t, outputDir, "test", "./internal/platform", "./internal/cli", "./internal/client")
		})
	}
}

func TestGenerateReservedResourceRenamesEmitNonCollidingCLI(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name              string
		specYAML          string
		wantResourceFiles []string
	}{
		{
			name: "parent prefix",
			specYAML: `openapi: "3.0.3"
info:
  title: Reserved Search Parent
  version: "1.0"
servers:
  - url: https://api.example.com/notes
paths:
  /notes/search:
    post:
      operationId: run
      responses:
        "200":
          description: ok
`,
			wantResourceFiles: []string{"promoted_notes-search.go"},
		},
		{
			name: "x-pp-resource override",
			specYAML: `openapi: "3.0.3"
info:
  title: Reserved Search Override
  version: "1.0"
servers:
  - url: https://api.example.com
paths:
  /search:
    post:
      operationId: run
      x-pp-resource: global_search
      responses:
        "200":
          description: ok
`,
			wantResourceFiles: []string{"promoted_global-search.go"},
		},
	}

	for _, tt := range tests {
		tt := tt //nolint:modernize // keep parallel subtest capture explicit
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			apiSpec, err := openapi.Parse([]byte(tt.specYAML))
			require.NoError(t, err)
			outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
			require.NoError(t, New(apiSpec, outputDir).Generate())

			for _, name := range tt.wantResourceFiles {
				_, err := os.Stat(filepath.Join(outputDir, "internal", "cli", name))
				require.NoError(t, err, "expected generated resource file %s", name)
			}
			_, err = os.Stat(filepath.Join(outputDir, "internal", "cli", "search_run.go"))
			require.True(t, os.IsNotExist(err), "reserved search resource endpoint file must not be emitted")
			_, err = os.Stat(filepath.Join(outputDir, "internal", "cli", "promoted_search.go"))
			require.True(t, os.IsNotExist(err), "reserved search promoted command file must not be emitted")
			runGoCommand(t, outputDir, "build", "./...")
		})
	}
}

func TestGenerateStoreExtrasHook(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("storeextras")
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, gen.Generate())

	extrasSrc := readGeneratedFile(t, outputDir, "internal", "store", "extras.go")
	assert.NotContains(t, extrasSrc, "DO NOT EDIT")
	assert.Contains(t, extrasSrc, "func (s *Store) migrateExtras(ctx context.Context, conn *sql.Conn) error")
	assert.Contains(t, extrasSrc, "Add CREATE TABLE IF NOT EXISTS statements here")

	storeSrc := readGeneratedFile(t, outputDir, "internal", "store", "store.go")
	migrationIndex := strings.Index(storeSrc, "for _, m := range migrations")
	extrasIndex := strings.Index(storeSrc, "s.migrateExtras(ctx, conn)")
	stampIndex := strings.Index(storeSrc, "PRAGMA user_version = %d")
	require.NotEqual(t, -1, migrationIndex, "store.go must still run generated migrations")
	require.NotEqual(t, -1, extrasIndex, "store.go must call migrateExtras")
	require.NotEqual(t, -1, stampIndex, "store.go must still stamp user_version")
	assert.Less(t, migrationIndex, extrasIndex, "extras must run after generated migrations")
	assert.Less(t, extrasIndex, stampIndex, "extras must run before the schema version stamp")

	runGoCommand(t, outputDir, "test", "./internal/store")
}

func TestGenerateStreamingWebSocketSurface(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("streaming-api")
	apiSpec.Auth = spec.AuthConfig{Type: "none"}
	apiSpec.Streaming = spec.StreamingConfig{
		Transport:      spec.StreamingTransportWebSocket,
		URL:            "wss://api.example.com/v1/ws",
		SubscribeShape: `{"type":"subscribe","channels":["events"]}`,
		Framing:        spec.StreamingFramingNDJSON,
		Metadata: spec.StreamingMetadataConfig{
			Endpoint:       "/v1/events",
			RefreshCadence: "45s",
			Statuses:       []string{"live", "pending"},
			PrimaryKey:     "event_id",
		},
	}
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	rootSrc := readGeneratedFile(t, outputDir, "internal", "cli", "root.go")
	assert.Contains(t, rootSrc, "rootCmd.AddCommand(newLiveCmd(flags))")

	liveSrc := readGeneratedFile(t, outputDir, "internal", "cli", "live_ws.go")
	assert.Contains(t, liveSrc, `Use:   "live"`)
	assert.Contains(t, liveSrc, `Use:   "ws"`)
	assert.Contains(t, liveSrc, `Use:   "rest"`)
	assert.Contains(t, liveSrc, `Framing:          "newline_delimited_json"`)
	assert.Contains(t, liveSrc, `params["status"] = status`)
	assert.Contains(t, liveSrc, `extractPageItems(data, "")`)
	assert.Contains(t, liveSrc, `return fmt.Errorf("--metadata-cadence must be positive")`)
	assert.Contains(t, liveSrc, `warning: rebase event record failed`)

	wsSrc := readGeneratedFile(t, outputDir, "internal", "wsclient", "client.go")
	assert.Contains(t, wsSrc, "func SplitFrame")
	assert.Contains(t, wsSrc, "bytes.Split(data, []byte{'\\n'})")
	assert.Contains(t, wsSrc, "websocket.DefaultDialer.DialContext")
	assert.Contains(t, wsSrc, `return fmt.Errorf("handling websocket frame: %w", err)`)

	storeSrc := readGeneratedFile(t, outputDir, "internal", "store", "store.go")
	assert.Contains(t, storeSrc, "streaming-api_rebase_log")
	assert.Contains(t, storeSrc, "func (s *Store) UpsertStreamMetadata")
	assert.Contains(t, storeSrc, "func (s *Store) RecordRebaseEvent")

	goMod := readGeneratedFile(t, outputDir, "go.mod")
	assertFixedWebsocketRequire(t, goMod)

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "test", "./internal/wsclient", "./internal/store", "./internal/cli")
}

// TestGenerateCliutilPackage verifies that every generated CLI ships with
// the shared internal/cliutil package (fanout + CleanText) and that its
// tests pass. This is the structural backstop for the Wave A plan's R1
// (fan-out helper) and R2 (text normalization) requirements — the package
// exists for agent-authored novel code to import as cliutil.FanoutRun /
// cliutil.CleanText without colliding with symbols in package cli.
func TestGenerateCliutilPackage(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("cliutil")

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	// All cliutil files must be emitted.
	cliutilDir := filepath.Join(outputDir, "internal", "cliutil")
	for _, name := range []string{"fanout.go", "text.go", "extractnumber.go", "extractnumber_test.go", "cliutil_test.go", "query.go", "query_test.go", "filelock.go", "filelock_unix.go", "filelock_windows.go", "windows_account.go", "filelock_test.go", "darwin_acl.go", "darwin_acl_darwin.go", "darwin_acl_test.go", "darwin_acl_live_test.go"} {
		_, err := os.Stat(filepath.Join(cliutilDir, name))
		require.NoError(t, err, "expected %s to be emitted", name)
	}

	// Rendered source must contain the key exported symbols so agent-authored
	// callers can rely on them being present.
	for _, probe := range []struct {
		file    string
		snippet string
	}{
		{"fanout.go", "func FanoutRun["},
		{"fanout.go", "func FanoutReportErrors("},
		{"fanout.go", "func WithConcurrency("},
		{"fanout.go", "type FanoutError struct"},
		{"fanout.go", "type FanoutResult["},
		{"text.go", "func CleanText("},
		{"text.go", "func LooksLikeAuthError("},
		{"text.go", "func SanitizeErrorBody("},
		{"extractnumber.go", "func ExtractNumber("},
		{"extractnumber.go", "func ExtractInt("},
		{"jwtshape.go", "func LooksLikeJWT("},
		{"jwtshape.go", "func FindJWTInCookieJar("},
		{"query.go", "func EncodeQuery("},
		{"filelock.go", "func WithFileLock("},
		{"filelock.go", "func TryWithFileLock("},
		{"filelock_unix.go", "syscall.LOCK_NB"},
		{"filelock_windows.go", "golang.org/x/sys/windows"},
		{"filelock_windows.go", "windows.LockFileEx("},
		{"filelock_windows.go", "windows.LOCKFILE_FAIL_IMMEDIATELY"},
		{"filelock_windows.go", "currentUserSID()"},
		{"windows_account.go", "func currentUserSID("},
		{"windows_account.go", "func resolveSDDLAlias("},
		{"darwin_acl.go", "func CheckDarwinPrivateFileACL("},
		{"darwin_acl.go", "chmod -N"},
		{"darwin_acl_darwin.go", "unix.SYS_FGETATTRLIST"},
		{"darwin_acl_darwin.go", "/usr/bin/dsmemberutil"},
		{"darwin_acl_live_test.go", "func TestDarwinACLLive("},
	} {
		data, err := os.ReadFile(filepath.Join(cliutilDir, probe.file))
		require.NoError(t, err)
		assert.Contains(t, string(data), probe.snippet, "%s missing %q", probe.file, probe.snippet)
	}

	winLock, err := os.ReadFile(filepath.Join(cliutilDir, "filelock_windows.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(winLock), "syscall.LockFileEx",
		"Windows file lock must use golang.org/x/sys/windows, not syscall.LockFileEx")
	assert.NotContains(t, string(winLock), "func trustCurrentUserSID")
	assert.NotContains(t, string(winLock), "func trustResolveSDDLAlias")

	textSrc, err := os.ReadFile(filepath.Join(cliutilDir, "text.go"))
	require.NoError(t, err)
	assert.Contains(t, string(textSrc), `(?:key|token)=`,
		"SanitizeErrorBody must redact token=<value> credential assignments without redacting bare prose token")

	cliutilTestSrc, err := os.ReadFile(filepath.Join(cliutilDir, "cliutil_test.go"))
	require.NoError(t, err)
	assert.Contains(t, string(cliutilTestSrc), "token=your-token-here",
		"emitted cliutil tests must cover token=<value> credential redaction")

	// The generated cliutil package must compile and its tests must pass.
	requireGeneratedCompiles(t, outputDir)
	runGoCommand(t, outputDir, "test", "./internal/cliutil/...")
}

// TestGenerateNoUnscopedStoreOpen guards every non-test code path in
// generated CLIs against silently re-introducing context-less store
// opens. After PR #441 (store.OpenWithContext) and PR #445 (wrapper-
// function ctx threading), every emitted call to the store should
// route through OpenWithContext so caller cancellation propagates
// through the migration retry loop. A future template addition that
// regresses to store.Open(...) would defeat the entire ctx story.
//
// Excludes test files (cliutil tests, share_test.go) since those
// don't have a Cobra context and Open(dbPath) → OpenWithContext(
// context.Background(), dbPath) is the correct fallback there.
func TestGenerateNoUnscopedStoreOpen(t *testing.T) {
	t.Parallel()

	// Use the share fixture: it exercises the broadest set of templates
	// (store, sync, cache, share, doctor, MCP, auto-refresh, workflows)
	// so the walk covers every emission point that historically called
	// store.Open.
	apiSpec := minimalSpec("storeopenguard")
	apiSpec.Cache.Enabled = true
	apiSpec.Share.Enabled = true
	apiSpec.Share.SnapshotTables = []string{"items"}
	// Post-flip: opt out so this guard keeps covering the non-learn emission
	// points; the learn path's lazy store.Open opener in root.go is a
	// deliberate ctx-less telemetry opener, not a regression of this guard.
	apiSpec.Learn.Disabled = true

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true, MCP: true}
	require.NoError(t, gen.Generate())

	// Walk every .go file under internal/, skipping test files.
	// strings.Contains("store.Open(") matches the no-ctx form but not
	// "store.OpenWithContext(" because the literal "Open(" never appears
	// in the longer name.
	internalDir := filepath.Join(outputDir, "internal")
	err := filepath.Walk(internalDir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if strings.Contains(string(data), "store.Open(") {
			rel := filepath.ToSlash(strings.TrimPrefix(path, outputDir+"/"))
			t.Errorf("%s contains store.Open( without ctx — use store.OpenWithContext(ctx, ...) instead", rel)
		}
		return nil
	})
	require.NoError(t, err, "walking generated CLI tree")
}

func TestGenerateDedupesResourceRegistryMapEntries(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("resource-registry-dedupe")
	apiSpec.Auth = spec.AuthConfig{Type: "none"}
	apiSpec.Resources = map[string]spec.Resource{
		"locations": {
			Description: "Manage locations",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:     "GET",
					Path:       "/locations",
					Response:   spec.ResponseDef{Type: "array"},
					Pagination: &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					IDField:    "id",
				},
			},
		},
		"contacts": {
			Description: "Manage contacts",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:     "GET",
					Path:       "/contacts",
					Response:   spec.ResponseDef{Type: "array"},
					Pagination: &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					IDField:    "id",
					Critical:   true,
				},
				"list_by_location": {
					Method:     "GET",
					Path:       "/locations/{locationId}/contacts",
					Response:   spec.ResponseDef{Type: "array"},
					Pagination: &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					IDField:    "id",
					Critical:   true,
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, gen.Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	syncSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)

	contactsIDRE := regexp.MustCompile(`"contacts":\s+"id",`)
	contactsCriticalRE := regexp.MustCompile(`"contacts":\s+true,`)
	assert.Len(t, contactsIDRE.FindAllStringIndex(string(storeSrc), -1), 1, "store.go should emit one ID override per resource")
	assert.Len(t, contactsIDRE.FindAllStringIndex(string(syncSrc), -1), 1, "sync.go should emit one ID override per resource")
	assert.Len(t, contactsCriticalRE.FindAllStringIndex(string(syncSrc), -1), 1, "sync.go should emit one critical flag per resource")
	runGoCommand(t, outputDir, "test", "./internal/cli", "./internal/store")
}

// TestGenerate_EmitsReconcile verifies that, for a spec with a single-path-param
// dependent resource, the generator emits ReconcilePartition and ReconcileAll
// wiring in store.go and sync.go, and that the generated code compiles.
func TestGenerate_EmitsReconcile(t *testing.T) {
	t.Parallel()
	apiSpec := minimalSpec("emits-reconcile")
	apiSpec.Auth = spec.AuthConfig{Type: "none"}
	apiSpec.Resources = map[string]spec.Resource{
		"projects": {
			Endpoints: map[string]spec.Endpoint{
				"list": {Method: "GET", Path: "/projects", Response: spec.ResponseDef{Type: "array"},
					Pagination: &spec.Pagination{CursorParam: "after", LimitParam: "limit"}, IDField: "id"},
			},
		},
		"modules": {
			Endpoints: map[string]spec.Endpoint{
				"list": {Method: "GET", Path: "/projects/{projectId}/modules", Response: spec.ResponseDef{Type: "array"},
					Pagination: &spec.Pagination{CursorParam: "after", LimitParam: "limit"}, IDField: "id"},
			},
		},
	}
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, gen.Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	syncSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)

	assert.Contains(t, string(storeSrc), "func (s *Store) ReconcilePartition")
	assert.Contains(t, string(storeSrc), "func (s *Store) ReconcileAll")
	assert.Contains(t, string(syncSrc), "ReconcilePartition(")
	assert.Contains(t, string(syncSrc), "ReconcileAll(")
	assert.Contains(t, string(syncSrc), `"flat_global"`,
		"no-tenant-scope print must emit a reconcilable whole-table mode")
	assert.Contains(t, string(syncSrc), "partitionOutcome")
	assert.Contains(t, string(syncSrc), "reconcile_skipped")

	// Generated reconcile code must COMPILE (string asserts alone can't catch a
	// template-expansion Go error). Build the generated CLI's cli+store packages.
	// Deliberately NOT ./internal/cliutil — that package has env-sensitive
	// credential/path tests that fail on this Windows host (pre-existing baseline,
	// unrelated to reconcile); a build of ./internal/cli + ./internal/store is the
	// targeted proof the reconcile wiring is valid Go.
	runGoCommand(t, outputDir, "build", "./internal/cli", "./internal/store")
}

// TestGenerate_EmitsTenantSeam verifies that the generated sync.go contains
// the no-arg resolveTenantID seam and a parentTenantScopeColumns entry for a
// tenant-annotated parent (projects:workspace). The spec mirrors
// TestGenerate_EmitsReconcile but adds TenantScopeColumn="workspace" on the
// projects list endpoint so TenantScopedParents() yields projects->workspace.
func TestGenerate_EmitsTenantSeam(t *testing.T) {
	t.Parallel()
	apiSpec := minimalSpec("emits-tenant-seam")
	apiSpec.Auth = spec.AuthConfig{Type: "none"}
	apiSpec.Resources = map[string]spec.Resource{
		"projects": {
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:            "GET",
					Path:              "/projects",
					Response:          spec.ResponseDef{Type: "array"},
					Pagination:        &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					IDField:           "id",
					TenantScopeColumn: "workspace",
				},
			},
		},
		"modules": {
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:     "GET",
					Path:       "/projects/{projectId}/modules",
					Response:   spec.ResponseDef{Type: "array"},
					Pagination: &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					IDField:    "id",
				},
			},
		},
	}
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, gen.Generate())

	syncSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	src := string(syncSrc)

	assert.Contains(t, src, `var resolveTenantID = func() string { return "" }`,
		"sync.go must contain the no-arg resolveTenantID seam")
	assert.Contains(t, src, `"projects": "workspace"`,
		"sync.go must contain the parentTenantScopeColumns entry for projects->workspace")

	// Generated sync.go must COMPILE. Deliberately NOT ./internal/cliutil —
	// that package has env-sensitive credential/path tests that fail on this
	// Windows host (pre-existing baseline, unrelated to tenant seam).
	runGoCommand(t, outputDir, "build", "./internal/cli", "./internal/store")
}

// TestGenerateFreshnessHelperEmitted verifies that the cliutil freshness
// helper and auto-refresh wrapper are emitted when the spec opts into
// cache, and that the resulting CLI compiles end-to-end and its cliutil
// tests pass.
func TestGenerateFreshnessHelperEmitted(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("freshness")
	apiSpec.Cache = spec.CacheConfig{
		Enabled:    true,
		StaleAfter: "6h",
		Commands: []spec.CacheCommand{
			{Name: "dashboard", Resources: []string{"items"}},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	cliutilDir := filepath.Join(outputDir, "internal", "cliutil")
	for _, name := range []string{"freshness.go", "freshness_test.go"} {
		_, err := os.Stat(filepath.Join(cliutilDir, name))
		require.NoError(t, err, "expected %s to be emitted when cache is enabled", name)
	}

	// auto_refresh.go wires EnsureFresh into the root command.
	autoRefreshPath := filepath.Join(outputDir, "internal", "cli", "auto_refresh.go")
	data, err := os.ReadFile(autoRefreshPath)
	require.NoError(t, err, "auto_refresh.go must be emitted when cache is enabled")
	src := string(data)
	for _, snippet := range []string{
		"var readCommandResources = map[string][]string{",
		"func cachePolicy() cliutil.Policy",
		"func autoRefreshIfStale(",
		"func ensureFreshForResources(",
		"func ensureFreshForCommand(",
		"func runAutoRefresh(",
		// Refresh failure must emit a structured JSON event to stderr so
		// agents reading novel-command output that bypasses
		// wrapWithProvenance still see a parseable degraded-state signal
		// (issue #1263). The prose warning remains for humans.
		"func emitCacheRefreshFailedEvent(",
		`emitCacheRefreshFailedEvent(resources, err)`,
		`"cache_warning"`,
		`"refresh_failed"`,
		`"freshness-pp-cli dashboard": {`,
		`"items",`,
		`envOptOut := "FRESHNESS_NO_AUTO_REFRESH"`,
	} {
		assert.Contains(t, src, snippet, "auto_refresh.go missing %q", snippet)
	}
	optOutIndex := strings.Index(src, "env_opt_out")
	openROIndex := strings.Index(src, "store.OpenReadOnlyContext(ctx, dbPath)")
	openStoreIndex := strings.Index(src, "store.OpenWithContext(ctx, dbPath)")
	require.NotEqual(t, -1, optOutIndex, "auto_refresh.go must report env opt-out")
	require.NotEqual(t, -1, openROIndex, "auto_refresh.go must probe the store read-only before migrating")
	require.NotEqual(t, -1, openStoreIndex, "auto_refresh.go must open the store after opt-out checks")
	assert.Less(t, optOutIndex, openROIndex, "env opt-out must be checked before opening/migrating the store")
	assert.Less(t, openROIndex, openStoreIndex, "freshness check must use OpenReadOnly before a write-open for refresh")

	// auto_refresh_test.go covers the structured cache_warning emitter so a
	// Go syntax error in auto_refresh_test.go.tmpl is caught at generation
	// time rather than propagating silently to every customer CLI (the
	// golden suite has no cache-enabled case, so the template is otherwise
	// never compiled by scripts/golden.sh verify).
	autoRefreshTestPath := filepath.Join(outputDir, "internal", "cli", "auto_refresh_test.go")
	testData, err := os.ReadFile(autoRefreshTestPath)
	require.NoError(t, err, "auto_refresh_test.go must be emitted when cache is enabled")
	testSrc := string(testData)
	for _, snippet := range []string{
		"func captureStderr(t *testing.T, fn func()) []byte",
		"func TestEmitCacheRefreshFailedEvent(t *testing.T)",
		"func TestEmitCacheRefreshFailedEvent_NilResources(t *testing.T)",
		`emitCacheRefreshFailedEvent([]string{"items"}`,
		`"cache_warning"`,
		`"refresh_failed"`,
	} {
		assert.Contains(t, testSrc, snippet, "auto_refresh_test.go missing %q", snippet)
	}

	dataSource, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "data_source.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(dataSource), "freshness_checked",
		"auto mode must stay API-first because local reads do not apply filters/scopes")

	// Root command must wire the hook.
	rootSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "root.go"))
	require.NoError(t, err)
	assert.Contains(t, string(rootSrc), "flags.freshnessMeta = autoRefreshIfStale(cmd.Context(), flags, resources)",
		"root.go must invoke autoRefreshIfStale from PersistentPreRunE")

	readme, err := os.ReadFile(filepath.Join(outputDir, "README.md"))
	require.NoError(t, err)
	assert.Contains(t, string(readme), "## Freshness")
	assert.Contains(t, string(readme), "meta.freshness")
	assert.Contains(t, string(readme), "`freshness-pp-cli dashboard`")

	skill, err := os.ReadFile(filepath.Join(outputDir, "SKILL.md"))
	require.NoError(t, err)
	assert.Contains(t, string(skill), "## Freshness Contract")
	assert.Contains(t, string(skill), "Covered paths:")

	// Generated helper and hook packages must compile, and cliutil tests
	// exercise the sync_state contract against a real SQLite DB.
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "test", "./internal/cli/...", "./internal/cliutil/...")
}

func TestGenerateFreshnessOptOutUsesASCIIPrefix(t *testing.T) {
	t.Parallel()

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "stytch.yaml"))
	require.NoError(t, err)
	apiSpec.Name = "pokéapi"
	apiSpec.Cache = spec.CacheConfig{Enabled: true}
	apiSpec.Config.Path = "~/.config/pokeapi-pp-cli/config.toml"

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	autoRefresh, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "auto_refresh.go"))
	require.NoError(t, err)
	readme, err := os.ReadFile(filepath.Join(outputDir, "README.md"))
	require.NoError(t, err)
	skill, err := os.ReadFile(filepath.Join(outputDir, "SKILL.md"))
	require.NoError(t, err)

	for _, content := range []string{string(autoRefresh), string(readme), string(skill)} {
		assert.Contains(t, content, "POKEAPI_NO_AUTO_REFRESH")
		assert.NotContains(t, content, "POKÉAPI_NO_AUTO_REFRESH")
	}
}

func TestGenerateFreshnessRejectsGeneratedCommandCollision(t *testing.T) {
	t.Parallel()

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "stytch.yaml"))
	require.NoError(t, err)
	apiSpec.Cache = spec.CacheConfig{
		Enabled: true,
		Commands: []spec.CacheCommand{
			{Name: "users list", Resources: []string{"users"}},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	err = gen.Generate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already covered by generated resource freshness")
}

// TestGenerateShareEmittedWhenEnabled verifies the end-to-end share
// surface: share package, share commands, and the share subcommand
// registered on the root command. Exercises the generated share_test.go
// to confirm the round-trip export → import contract holds.
func TestGenerateShareEmittedWhenEnabled(t *testing.T) {
	t.Parallel()

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "stytch.yaml"))
	require.NoError(t, err)
	apiSpec.Cache = spec.CacheConfig{Enabled: true, StaleAfter: "6h"}
	apiSpec.Share = spec.ShareConfig{
		Enabled:        true,
		SnapshotTables: []string{"users", "sync_state"},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	// share package is emitted under internal/share.
	for _, name := range []string{"share.go", "share_test.go"} {
		_, err := os.Stat(filepath.Join(outputDir, "internal", "share", name))
		require.NoError(t, err, "expected internal/share/%s to be emitted when share is enabled", name)
	}

	// share cobra commands are emitted under internal/cli.
	shareCmdsPath := filepath.Join(outputDir, "internal", "cli", "share_commands.go")
	data, err := os.ReadFile(shareCmdsPath)
	require.NoError(t, err)
	for _, snippet := range []string{
		"func newShareCmd",
		"func newShareExportCmd",
		"func newShareImportCmd",
		"func newSharePublishCmd",
		"func newShareSubscribeCmd",
	} {
		assert.Contains(t, string(data), snippet, "share_commands.go missing %q", snippet)
	}

	// root.go registers the share parent command.
	rootSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "root.go"))
	require.NoError(t, err)
	assert.Contains(t, string(rootSrc), "rootCmd.AddCommand(newShareCmd(flags))",
		"root.go must register newShareCmd when share is enabled")

	// Security hardening: the share command tree and every subcommand are
	// hidden from the MCP surface so an MCP client cannot drive git export or
	// subscribe to an attacker-chosen remote.
	shareCmdsStr := string(data)
	assert.GreaterOrEqual(t, strings.Count(shareCmdsStr, `"mcp:hidden": "true"`), 5,
		"share parent and all four subcommands must carry mcp:hidden")

	// Security hardening: the share git/path layer must validate option-like
	// values, pass end-of-options separators to git, and confine manifest
	// table files and names.
	shareSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "share", "share.go"))
	require.NoError(t, err)
	for _, snippet := range []string{
		"func (o Options) validate() error",
		`"clone", "--", opts.Remote, opts.RepoPath`,
		"filepath.IsLocal(relPath)",
		"isSnapshotTable(table.Name)",
	} {
		assert.Contains(t, string(shareSrc), snippet, "share.go missing hardening %q", snippet)
	}

	// The generated share package tests must compile and pass; this is
	// the round-trip safety net for the Unit 5 contract.
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
	runGoCommand(t, outputDir, "test", "./internal/share/...")

	// With no share.default_repo there is no remote: subscribe refuses and
	// the caller cannot supply one.
	binaryPath := filepath.Join(outputDir, naming.CLI(apiSpec.Name))
	runGoCommand(t, outputDir, "build", "-o", binaryPath, "./cmd/"+naming.CLI(apiSpec.Name))
	env := shareDecoyEnv(t)
	out, err := runGeneratedCLI(t, binaryPath, env, "share", "subscribe", "--repo", filepath.Join(t.TempDir(), "sub"))
	require.Error(t, err, out)
	assert.Contains(t, out, "generated without share.default_repo")
	out, err = runGeneratedCLI(t, binaryPath, env, "share", "subscribe", "--remote", "https://example.invalid/x.git")
	require.Error(t, err, out)
	assert.Contains(t, out, "unknown flag: --remote")
}

// TestGenerateSharePinsRemoteToDefaultRepo drives a share-enabled binary whose
// spec names a default repo (a local bare repo here): publish and subscribe take
// no --remote, publish pushes to the default repo, subscribe hydrates from it,
// and a --repo checkout whose origin is any other remote is refused before git
// fetches or pushes.
func TestGenerateSharePinsRemoteToDefaultRepo(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}

	work := t.TempDir()
	pinned := filepath.Join(work, "pinned.git")
	gitInWork := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = work
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	gitInWork("init", "--bare", pinned)

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "stytch.yaml"))
	require.NoError(t, err)
	apiSpec.Cache = spec.CacheConfig{Enabled: true, StaleAfter: "6h"}
	apiSpec.Share = spec.ShareConfig{
		Enabled:        true,
		SnapshotTables: []string{"users", "sync_state"},
		DefaultRepo:    pinned,
	}

	outputDir, binaryPath := buildGeneratedBinary(t, apiSpec)
	shareSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "share", "share.go"))
	require.NoError(t, err)
	assert.Contains(t, string(shareSrc), fmt.Sprintf("const DefaultRemote = %q", pinned))
	cmdSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "share_commands.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(cmdSrc), `"remote", `, "share commands must not register a --remote flag")

	env := shareDecoyEnv(t)
	for _, sub := range []string{"publish", "subscribe"} {
		out, err := runGeneratedCLI(t, binaryPath, env, "share", sub, "--remote", filepath.Join(work, "other.git"))
		require.Error(t, err, out)
		assert.Contains(t, out, "unknown flag: --remote", "share %s must not accept a caller-supplied remote", sub)
	}

	// A --repo checkout whose origin is some other remote is refused.
	other := filepath.Join(work, "other.git")
	gitInWork("init", "--bare", other)
	foreign := filepath.Join(work, "foreign")
	gitInWork("clone", "--", other, foreign)
	out, err := runGeneratedCLI(t, binaryPath, env, "share", "publish", "--repo", foreign)
	require.Error(t, err, out)
	assert.Contains(t, out, "not the pinned remote")
	refs := exec.Command("git", "--git-dir", other, "for-each-ref")
	refsOut, err := refs.CombinedOutput()
	require.NoError(t, err, string(refsOut))
	assert.Empty(t, strings.TrimSpace(string(refsOut)), "nothing may be pushed to a remote other than the pinned one")

	// publish clones the pinned default repo and pushes the snapshot to it.
	out, err = runGeneratedCLI(t, binaryPath, env, "share", "publish", "--repo", filepath.Join(work, "pub"))
	require.NoError(t, err, out)
	assert.Contains(t, out, pinned)
	manifest := exec.Command("git", "--git-dir", pinned, "show", "main:manifest.json")
	manifestOut, err := manifest.CombinedOutput()
	require.NoError(t, err, string(manifestOut))
	assert.Contains(t, string(manifestOut), naming.CLI(apiSpec.Name))

	// subscribe hydrates from the same pinned remote.
	out, err = runGeneratedCLI(t, binaryPath, env, "share", "subscribe", "--repo", filepath.Join(work, "sub"))
	require.NoError(t, err, out)
	assert.Contains(t, out, pinned)
}

// shareDecoyEnv returns an environment whose home and XDG dirs point at a
// fresh temp dir and whose git identity is fixed, so share commands run by a
// generated binary never touch the real profile.
func shareDecoyEnv(t *testing.T) []string {
	t.Helper()
	home := t.TempDir()
	return append(os.Environ(),
		"HOME="+home,
		"USERPROFILE="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME="+filepath.Join(home, ".local", "state"),
		"XDG_CACHE_HOME="+filepath.Join(home, ".cache"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=test",
		"GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=test",
		"GIT_COMMITTER_EMAIL=test@example.invalid",
	)
}

// TestGenerateShareSkippedWhenDisabled confirms share is not emitted for
// CLIs that don't opt in. Matters because share.go imports git via
// os/exec and pulls in a new emission path; absent specs should carry
// none of that overhead.
func TestGenerateShareSkippedWhenDisabled(t *testing.T) {
	t.Parallel()

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "stytch.yaml"))
	require.NoError(t, err)
	require.False(t, apiSpec.Share.Enabled)

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	for _, name := range []string{
		filepath.Join("internal", "share", "share.go"),
		filepath.Join("internal", "cli", "share_commands.go"),
	} {
		_, err := os.Stat(filepath.Join(outputDir, name))
		assert.True(t, os.IsNotExist(err), "%s must not be emitted when share is disabled", name)
	}
}

// TestGenerateFreshnessHelperSkippedWhenCacheOff verifies that a spec
// without cache or share does not receive the freshness helper.
// CLIs without a cache story should not carry dead code.
func TestGenerateFreshnessHelperSkippedWhenCacheOff(t *testing.T) {
	t.Parallel()

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "stytch.yaml"))
	require.NoError(t, err)
	require.False(t, apiSpec.Cache.Enabled, "baseline stytch spec should not enable cache")
	require.False(t, apiSpec.Share.Enabled, "baseline stytch spec should not enable share")

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	freshnessPath := filepath.Join(outputDir, "internal", "cliutil", "freshness.go")
	_, err = os.Stat(freshnessPath)
	assert.True(t, os.IsNotExist(err), "freshness.go must not be emitted when cache and share are both off")
}

// TestGenerateAgentContextCommand verifies that every generated CLI ships
// with the agent-context subcommand and that it emits valid JSON matching
// the documented schema. Inspired by Cloudflare's /cdn-cgi/explorer/api
// endpoint (2026-04-13 Wrangler post) — agents introspect at runtime.
func TestGenerateAgentContextCommand(t *testing.T) {
	t.Parallel()

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "stytch.yaml"))
	require.NoError(t, err)
	apiSpec.Description = "# Introduction\nAPI reference prose that should stay out of compact agent copy."
	apiSpec.CLIDescription = "Manage Stytch users and sessions from the terminal."

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	// The agent_context.go file must exist in internal/cli/.
	agentContextPath := filepath.Join(outputDir, "internal", "cli", "agent_context.go")
	data, err := os.ReadFile(agentContextPath)
	require.NoError(t, err, "agent_context.go must be generated")

	src := string(data)
	// Key symbols callers (root.go, tests, agents) rely on.
	for _, snippet := range []string{
		"func newAgentContextCmd",
		"agentContextSchemaVersion",
		`"schema_version"`,
		"collectAgentCommands",
		"Runnable: sub.Runnable()",
		`"pretty"`,
	} {
		assert.Contains(t, src, snippet, "agent_context.go missing %q", snippet)
	}
	// Field/value pair matched as a regex so column alignment from gofmt
	// (which shifts when the longest field name in the literal grows)
	// doesn't break the assertion.
	assert.Regexp(t, `Use:\s+"agent-context"`, src, `agent_context.go missing Use: "agent-context"`)
	assert.Contains(t, src, `Description: "Manage Stytch users and sessions from the terminal."`)
	assert.NotContains(t, src, "# Introduction")
	// agent-context only reads CLI tree state and emits JSON to stdout.
	// The runtime walker uses this annotation to set readOnlyHint on
	// the resulting MCP tool so hosts skip the per-call permission prompt.
	assert.Regexp(t, `Annotations:\s+map\[string\]string\{[^}]*"mcp:read-only":\s*"true"[^}]*\}`, src,
		"agent_context.go must carry mcp:read-only annotation")

	// The subcommand must be registered in root.go so the CLI picks it up.
	rootSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "root.go"))
	require.NoError(t, err)
	assert.Contains(t, string(rootSrc), "newAgentContextCmd(rootCmd)",
		"agent-context command must be registered in root.go")

	// The CLI must build with the new subcommand.
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")

	// Build the binary and run agent-context; output must be valid JSON
	// carrying the schema_version field at the top level.
	binaryPath := filepath.Join(outputDir, naming.CLI(apiSpec.Name))
	runGoCommand(t, outputDir, "build", "-o", binaryPath, "./cmd/"+naming.CLI(apiSpec.Name))

	out, err := exec.Command(binaryPath, "agent-context").Output()
	require.NoError(t, err, "running agent-context must succeed")

	var payload map[string]any
	require.NoError(t, json.Unmarshal(out, &payload), "agent-context must emit valid JSON")
	assert.Equal(t, "4", payload["schema_version"], "schema_version must be present")
	assert.Contains(t, payload, "cli")
	assert.Contains(t, payload, "auth")
	paths, ok := payload["paths"].(map[string]any)
	require.True(t, ok, "agent-context must expose resolved paths")
	for _, key := range []string{"config_dir", "data_dir", "state_dir", "cache_dir"} {
		value, ok := paths[key].(string)
		require.Truef(t, ok && value != "", "agent-context paths.%s must be populated", key)
	}
	assert.Contains(t, payload, "commands")

	annotatedEndpoint := findAgentContextCommand(payload["commands"], func(command map[string]any) bool {
		annotations, ok := command["annotations"].(map[string]any)
		if !ok {
			return false
		}
		return annotations["pp:endpoint"] != "" && annotations["mcp:read-only"] == "true"
	})
	require.NotNil(t, annotatedEndpoint, "agent-context must surface endpoint and read-only annotations")

	unannotatedParent := findAgentContextCommand(payload["commands"], func(command map[string]any) bool {
		_, hasAnnotations := command["annotations"]
		subcommands, hasSubcommands := command["subcommands"].([]any)
		return !hasAnnotations && hasSubcommands && len(subcommands) > 0
	})
	require.NotNil(t, unannotatedParent, "agent-context must keep annotations omitted when absent")
}

func findAgentContextCommand(root any, match func(map[string]any) bool) map[string]any {
	commands, ok := root.([]any)
	if !ok {
		return nil
	}
	for _, raw := range commands {
		command, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if match(command) {
			return command
		}
		if found := findAgentContextCommand(command["subcommands"], match); found != nil {
			return found
		}
	}
	return nil
}

func TestGenerateOAuth2AuthTemplateConditionally(t *testing.T) {
	t.Parallel()

	t.Run("oauth2 spec includes auth command", func(t *testing.T) {
		data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "openapi", "gmail.yaml"))
		require.NoError(t, err)

		apiSpec, err := openapi.Parse(data)
		require.NoError(t, err)

		outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
		gen := New(apiSpec, outputDir)
		require.NoError(t, gen.Generate())

		_, err = os.Stat(filepath.Join(outputDir, "internal", "cli", "auth.go"))
		require.NoError(t, err)
	})

	t.Run("non-oauth2 spec generates simple auth command", func(t *testing.T) {
		apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "stytch.yaml"))
		require.NoError(t, err)

		outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
		gen := New(apiSpec, outputDir)
		require.NoError(t, gen.Generate())

		// auth.go is always generated (simple token management for non-OAuth specs)
		_, err = os.Stat(filepath.Join(outputDir, "internal", "cli", "auth.go"))
		require.NoError(t, err)
	})

	t.Run("OpenAPI prose-inferred bearer spec generates simple auth command", func(t *testing.T) {
		data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "openapi", "prose-bearer-auth.yaml"))
		require.NoError(t, err)

		apiSpec, err := openapi.Parse(data)
		require.NoError(t, err)
		require.Equal(t, "bearer_token", apiSpec.Auth.Type)

		// Existing golden fixtures pin simple-auth template output; this test
		// covers the new OpenAPI inference path into that generated surface.
		outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
		require.NoError(t, New(apiSpec, outputDir).Generate())

		_, err = os.Stat(filepath.Join(outputDir, "internal", "cli", "auth.go"))
		require.NoError(t, err)
		configGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "config", "config.go"))
		require.NoError(t, err)
		assert.Contains(t, string(configGo), "GITHUB_TOKEN")

		binaryPath := filepath.Join(outputDir, naming.CLI(apiSpec.Name))
		runGoCommand(t, outputDir, "build", "-o", binaryPath, "./cmd/"+naming.CLI(apiSpec.Name))
		helpOut, err := exec.Command(binaryPath, "auth", "--help").CombinedOutput()
		require.NoError(t, err, string(helpOut))
		assert.Contains(t, string(helpOut), "status")
		assert.Contains(t, string(helpOut), "set-token")
		assert.Contains(t, string(helpOut), "logout")
	})
}

func TestGenerateOAuth2RefreshTokenMechanism(t *testing.T) {
	t.Parallel()

	baseSpec := func() *spec.APISpec {
		return &spec.APISpec{
			Name:    "oauthapi",
			Version: "0.1.0",
			BaseURL: "https://api.example.com",
			Auth: spec.AuthConfig{
				Type:             "bearer_token",
				Header:           "Authorization",
				Format:           "Bearer {token}",
				EnvVars:          []string{"OAUTHAPI_TOKEN"},
				AuthorizationURL: "https://api.example.com/oauth/authorize",
				TokenURL:         "https://api.example.com/oauth/token",
				Scopes:           []string{"read"},
				OAuth2Grant:      spec.OAuth2GrantAuthorizationCode,
			},
			Config: spec.ConfigSpec{
				Format: "toml",
				Path:   "~/.config/oauthapi-pp-cli/config.toml",
			},
			Resources: map[string]spec.Resource{
				"items": {
					Description: "Manage items",
					Endpoints: map[string]spec.Endpoint{
						"list": {Method: "GET", Path: "/items", Description: "List items"},
					},
				},
			},
		}
	}

	tests := []struct {
		name         string
		mechanism    string
		wantContains []string
		wantAbsent   []string
	}{
		{
			name:      "default omits Google-specific params",
			mechanism: "",
			wantAbsent: []string{
				`"access_type":`,
				`"prompt":`,
				`params.Set("access_type"`,
				`params.Set("prompt"`,
			},
		},
		{
			name:      "scope mechanism appends to scopes",
			mechanism: "scope:offline",
			wantContains: []string{
				`scopes = append(scopes, "offline")`,
			},
			wantAbsent: []string{
				`params.Set("access_type"`,
				`"access_type":`,
			},
		},
		{
			name:      "query mechanism emits exact param",
			mechanism: "query:access_type=offline",
			wantContains: []string{
				`params.Set("access_type", "offline")`,
			},
			wantAbsent: []string{
				`"access_type":   {"offline"}`,
				`scopes = append(scopes,`,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			apiSpec := baseSpec()
			apiSpec.Auth.RefreshTokenMechanism = tt.mechanism

			outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
			require.NoError(t, New(apiSpec, outputDir).Generate())

			authGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "auth.go"))
			require.NoError(t, err)
			content := string(authGo)
			for _, want := range tt.wantContains {
				assert.Contains(t, content, want, "missing expected emission")
			}
			for _, absent := range tt.wantAbsent {
				assert.NotContains(t, content, absent, "should not emit")
			}
		})
	}

	t.Run("client_credentials grant ignores mechanism", func(t *testing.T) {
		t.Parallel()
		apiSpec := baseSpec()
		apiSpec.Auth.OAuth2Grant = spec.OAuth2GrantClientCredentials
		apiSpec.Auth.AuthorizationURL = ""
		apiSpec.Auth.RefreshTokenMechanism = "scope:offline"

		outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
		require.NoError(t, New(apiSpec, outputDir).Generate())

		authGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "auth.go"))
		require.NoError(t, err)
		content := string(authGo)
		assert.NotContains(t, content, `scopes = append(scopes, "offline")`,
			"client_credentials grant must not emit authorization_code refresh-token mechanism")
		assert.NotContains(t, content, `params.Set(`,
			"client_credentials grant uses a token-endpoint POST, not an authorization URL")
	})
}

// TestGeneratedOutput_READMEBearerTokenClaudeDesktop covers the
// bearer_token rendering inside the `## Use with Claude Desktop`
// section (the canonicalEnvVar-present branch). Restored after the
// earlier `## Use with Claude Code` section — and its dedicated test —
// were removed; the bearer_token MCP-config branches still need a
// regression test since neither the api_key nor the rich-auth golden
// fixtures exercise the bearer_token paths.
func TestGeneratedOutput_READMEBearerTokenClaudeDesktop(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "bearer",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "bearer_token",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"BEARER_TOKEN"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/bearer-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/items",
						Description: "List items",
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	readme, err := os.ReadFile(filepath.Join(outputDir, "README.md"))
	require.NoError(t, err)
	content := string(readme)

	// canonicalEnvVar-present branch: step 3 of the install list asks
	// the user to fill in the env var name when Claude Desktop prompts.
	assert.Contains(t, content, "Fill in `BEARER_TOKEN` when Claude Desktop prompts you.",
		"bearer_token + canonical env var must render the step-3 prompt naming the env var")

	// Manual JSON config <details> emits the env var in the mcpServers block.
	assert.Contains(t, content, `"BEARER_TOKEN": "<your-key>"`,
		"bearer_token + canonical env var must render the env var in the Manual JSON config block")

	// Negative: the canonicalEnvVar-absent preamble must NOT appear when a
	// canonical env var is set (that branch is mutually exclusive).
	assert.NotContains(t, content, "Store your token first if you haven't:",
		"bearer_token + canonical env var must not emit the auth-set-token preamble")
}

func TestGenerateBearerRefreshDoctorCommand(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "refreshbearer",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		BearerRefresh: spec.BearerRefreshConfig{
			BundleURL: "https://cdn.example.com/main.js",
			Pattern:   `"(AAAAAAAA[^"]+)"`,
		},
		Auth: spec.AuthConfig{
			Type:    "bearer_token",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"REFRESHBEARER_PUBLIC_BEARER"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/refreshbearer-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/items",
						Description: "List items",
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	doctorGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "doctor.go"))
	require.NoError(t, err)
	doctor := string(doctorGo)
	assert.Contains(t, doctor, `"refresh-bearer"`)
	assert.Contains(t, doctor, `"https://cdn.example.com/main.js"`)
	assert.Contains(t, doctor, "func newRefreshBearerCmd(")
	assert.Contains(t, doctor, "func runBearerRefresh(")
	assert.Contains(t, doctor, "func extractBearerToken(")

	rootGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "root.go"))
	require.NoError(t, err)
	assert.Contains(t, string(rootGo), "rootCmd.AddCommand(newRefreshBearerCmd(flags))",
		"bearer refresh must be a non-framework command so the Cobra-tree MCP mirror exposes it")

	configGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "config", "config.go"))
	require.NoError(t, err)
	configContent := string(configGo)
	assert.Regexp(t, `\bBearerTokenRefreshedAt\s+time\.Time\b`, configContent)
	assert.Contains(t, configContent, "func (c *Config) SaveBearerToken(")
	assert.Contains(t, configContent, `c.stampAuthSourceExact("bearer_refresh")`)
	assert.Contains(t, configContent, "c.RefreshbearerPublicBearer = \"\"")

	readme, err := os.ReadFile(filepath.Join(outputDir, "README.md"))
	require.NoError(t, err)
	assert.Contains(t, string(readme), "refreshbearer-pp-cli doctor --refresh-bearer")
	assert.Contains(t, string(readme), "refreshbearer-pp-cli refresh-bearer")

	configTest := `package config

import (
	"path/filepath"
	"testing"
	"time"
)

func TestBearerRefreshSavedTokenWinsOverEnvBackedField(t *testing.T) {
	cfg := &Config{AccessToken: "fresh-token", RefreshbearerPublicBearer: "stale-token"}
	if got := cfg.AuthHeader(); got != "Bearer fresh-token" {
		t.Fatalf("AuthHeader() = %q, want refreshed token", got)
	}
	if cfg.AuthSource != "bearer_refresh" {
		t.Fatalf("AuthSource = %q, want bearer_refresh", cfg.AuthSource)
	}
}

func TestBearerRefreshSavedTokenCorrectsStaleEnvSource(t *testing.T) {
	cfg := &Config{AccessToken: "fresh-token", RefreshbearerPublicBearer: "stale-token", AuthSource: "env:REFRESHBEARER_PUBLIC_BEARER"}
	if got := cfg.AuthHeader(); got != "Bearer fresh-token" {
		t.Fatalf("AuthHeader() = %q, want refreshed token", got)
	}
	if cfg.AuthSource != "bearer_refresh" {
		t.Fatalf("AuthSource = %q, want bearer_refresh", cfg.AuthSource)
	}
}

func TestSaveBearerTokenClearsEnvBackedField(t *testing.T) {
	cfg := &Config{
		Path:                filepath.Join(t.TempDir(), "config.toml"),
		RefreshbearerPublicBearer: "stale-token",
	}
	if err := cfg.SaveBearerToken("fresh-token", time.Unix(123, 0)); err != nil {
		t.Fatal(err)
	}
	if cfg.RefreshbearerPublicBearer != "" {
		t.Fatalf("RefreshbearerPublicBearer = %q, want cleared", cfg.RefreshbearerPublicBearer)
	}
	if got := cfg.AuthHeader(); got != "Bearer fresh-token" {
		t.Fatalf("AuthHeader() = %q, want refreshed token", got)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "config", "bearer_refresh_test.go"), []byte(configTest), 0o644))

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "test", "./internal/config", "-run", "TestBearerRefresh")
	runGoCommand(t, outputDir, "build", "./...")
}

// Composed apiKey + OAuth2 cc (ServiceTitan shape): the primary auth is the
// OAuth bearer, but the API also requires a per-call ST-App-Key header carried
// by a sibling apiKey scheme. AdditionalHeaders on AuthConfig drives three
// generator emissions: a Config struct field, an os.Getenv loader in Load(),
// and a req.Header.Set in the client request hot-path. Without all three, the
// composed-auth API returns 401 even with a valid bearer.
func TestGenerateComposedApiKeyPlusBearerEmitsAdditionalHeader(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "stcompose",
		Version: "0.1.0",
		BaseURL: "https://api.servicetitan.io",
		Auth: spec.AuthConfig{
			Type:        "bearer_token",
			Header:      "Authorization",
			Format:      "Bearer {token}",
			OAuth2Grant: spec.OAuth2GrantClientCredentials,
			TokenURL:    "https://auth.servicetitan.io/connect/token",
			EnvVars:     []string{"ST_CLIENT_ID", "ST_CLIENT_SECRET"},
			EnvVarSpecs: []spec.AuthEnvVar{
				{Name: "ST_CLIENT_ID", Kind: spec.AuthEnvVarKindAuthFlowInput, Required: true},
				{Name: "ST_CLIENT_SECRET", Kind: spec.AuthEnvVarKindAuthFlowInput, Required: true, Sensitive: true},
			},
			AdditionalHeaders: []spec.AdditionalAuthHeader{
				{
					Header: "ST-App-Key",
					In:     "header",
					Scheme: "apiKeyHeader",
					EnvVar: spec.AuthEnvVar{
						Name:      "ST_APP_KEY",
						Kind:      spec.AuthEnvVarKindPerCall,
						Required:  true,
						Sensitive: true,
					},
				},
			},
		},
		Config: spec.ConfigSpec{Format: "toml", Path: "~/.config/stcompose-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"customers": {
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/customers"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	configBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "config", "config.go"))
	require.NoError(t, err)
	configSrc := string(configBytes)
	assert.Regexp(t, `StAppKey\s+string`, configSrc,
		"Config struct must carry a field for the sibling apiKey env var")
	assert.Contains(t, configSrc, `cliutil.EnvOverride("ST_APP_KEY")`,
		"Load() must read ST_APP_KEY from env")
	assert.Contains(t, configSrc, `cfg.StAppKey = v`,
		"Load() must assign ST_APP_KEY into the Config field")

	clientBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "client", "client.go"))
	require.NoError(t, err)
	clientSrc := string(clientBytes)
	assert.Contains(t, clientSrc, `req.Header.Set("ST-App-Key", v)`,
		"client must set ST-App-Key on every outbound request when configured")

	doctorBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "doctor.go"))
	require.NoError(t, err)
	doctorSrc := string(doctorBytes)
	assert.Contains(t, doctorSrc, `recordAdditionalAuthEnv("ST_APP_KEY", configuredValue, true)`,
		"doctor must check the sibling apiKey env var")
	assert.Contains(t, doctorSrc, `configuredValue = cfg.StAppKey`,
		"doctor must accept sibling apiKey credentials from config files")
	assert.Contains(t, doctorSrc, `if os.Getenv(name) != "" || configuredValue != "" {`,
		"doctor must treat a missing additional required auth var as missing even when the primary token is configured")
	assert.NotContains(t, doctorSrc, `} else if authConfigured {
					authSource, _ := report["auth_source"].(string)
					if authSource == "" {
						authSource = "config"
					}
					authEnvInfo = append(authEnvInfo, "credentials available from "+authSource)
				} else {
					authEnvRequiredMissing = append(authEnvRequiredMissing, name)
				}`,
		"primary-token coverage must not excuse a missing additional required auth variable")
	assert.Contains(t, doctorSrc, `OK %d/%d available", len(authEnvSet), 3`,
		"doctor must include sibling apiKey credentials in the env-var count")

	agentContextBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "agent_context.go"))
	require.NoError(t, err)
	agentContextSrc := string(agentContextBytes)
	assert.Contains(t, agentContextSrc, `"ST_APP_KEY"`,
		"agent-context must expose sibling apiKey credentials to agents")

	mcpBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "tools.go"))
	require.NoError(t, err)
	mcpSrc := string(mcpBytes)
	assert.Contains(t, mcpSrc, `"ST_APP_KEY"`,
		"MCP context must expose sibling apiKey credentials to agents")
	requireGeneratedCompiles(t, outputDir)
}

func TestGenerateComposedHeaderApiKeyDerivesMissingSiblingEnvVar(t *testing.T) {
	t.Parallel()

	apiSpec, err := openapi.Parse([]byte(`openapi: "3.0.3"
info:
  title: Dispatch
  version: "1.0.0"
servers:
  - url: https://api.servicetitan.io
security:
  - oauth: []
    appKey: []
components:
  securitySchemes:
    oauth:
      type: oauth2
      flows:
        clientCredentials:
          tokenUrl: https://auth.servicetitan.io/connect/token
          scopes: {}
      x-auth-env-vars:
        - ST_CLIENT_ID
        - ST_CLIENT_SECRET
    appKey:
      type: apiKey
      in: header
      name: ST-App-Key
paths:
  /customers:
    get:
      operationId: listCustomers
      responses:
        "200":
          description: OK
`))
	require.NoError(t, err)
	apiSpec.Name = "dispatch"
	apiSpec.Config = spec.ConfigSpec{Format: "toml", Path: "~/.config/dispatch-pp-cli/config.toml"}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	configBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "config", "config.go"))
	require.NoError(t, err)
	configSrc := string(configBytes)
	assert.Regexp(t, `DispatchStAppKey\s+string`, configSrc)
	assert.Contains(t, configSrc, `cliutil.EnvOverride("DISPATCH_ST_APP_KEY")`)
	assert.Contains(t, configSrc, `cfg.DispatchStAppKey = v`)

	clientBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "client", "client.go"))
	require.NoError(t, err)
	assert.Contains(t, string(clientBytes), `req.Header.Set("ST-App-Key", v)`)
}

// Trello-shaped OpenAPI specs require two apiKey query credentials in the
// same security requirement. The first key follows the primary auth path; the
// sibling token must be loaded into config, counted by doctor, and attached to
// the request URL as its own query parameter.
func TestGenerateComposedQueryApiKeysEmitAdditionalQueryParam(t *testing.T) {
	t.Parallel()

	apiSpec, err := openapi.Parse([]byte(`openapi: "3.0.3"
info:
  title: Trello Auth
  version: "1.0.0"
servers:
  - url: https://api.trello.com/1
security:
  - APIKey: []
    APIToken: []
components:
  securitySchemes:
    APIKey:
      type: apiKey
      in: query
      name: key
      x-auth-env-vars:
        - TRELLO_API_KEY
    APIToken:
      type: apiKey
      in: query
      name: token
      x-auth-env-vars:
        - TRELLO_TOKEN
paths:
  /members/me:
    get:
      operationId: getMe
      responses:
        "200":
          description: OK
`))
	require.NoError(t, err)
	apiSpec.Name = "trelloauth"
	apiSpec.Config = spec.ConfigSpec{Format: "toml", Path: "~/.config/trelloauth-pp-cli/config.toml"}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	configBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "config", "config.go"))
	require.NoError(t, err)
	configSrc := string(configBytes)
	assert.Regexp(t, `TrelloToken\s+string`, configSrc,
		"Config struct must carry a field for the sibling query apiKey env var")
	assert.Contains(t, configSrc, `cliutil.EnvOverride("TRELLO_TOKEN")`,
		"Load() must read TRELLO_TOKEN from env")
	assert.Contains(t, configSrc, `cfg.TrelloToken = v`,
		"Load() must assign TRELLO_TOKEN into the Config field")

	clientBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "client", "client.go"))
	require.NoError(t, err)
	clientSrc := string(clientBytes)
	assert.Contains(t, clientSrc, `q.Set("key", authHeader)`,
		"client must keep setting the primary API key query parameter")
	assert.Contains(t, clientSrc, `q.Set("token", v)`,
		"client must set the sibling token query parameter on every outbound request")
	assert.NotContains(t, clientSrc, `req.Header.Set("token", v)`,
		"sibling query credentials must not be emitted as headers")

	doctorBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "doctor.go"))
	require.NoError(t, err)
	doctorSrc := string(doctorBytes)
	assert.Contains(t, doctorSrc, `recordAdditionalAuthEnv("TRELLO_TOKEN", configuredValue, true)`,
		"doctor must check the sibling query apiKey env var")
	assert.Contains(t, doctorSrc, `OK %d/%d available", len(authEnvSet), 2`,
		"doctor must include sibling query apiKey credentials in the env-var count")

	clientTest := `package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"trelloauth-pp-cli/internal/config"
)

func TestGeneratedClientSendsBothQueryCredentials(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if got := query.Get("key"); got != "key-value" {
			t.Fatalf("key query param = %q, want key-value", got)
		}
		if got := query.Get("token"); got != "token-value" {
			t.Fatalf("token query param = %q, want token-value", got)
		}
		w.Write([]byte(` + "`" + `{"ok":true}` + "`" + `))
	}))
	defer server.Close()

	cfg := &config.Config{
		BaseURL:      server.URL,
		TrelloApiKey: "key-value",
		TrelloToken:  "token-value",
	}
	c := New(cfg, 5*time.Second, 0)
	if _, err := c.Get(context.Background(), "/members/me", nil); err != nil {
		t.Fatal(err)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "client", "additional_query_auth_test.go"), []byte(clientTest), 0o644))
	runGoCommand(t, outputDir, "test", "./internal/client", "-run", "TestGeneratedClientSendsBothQueryCredentials")
}

// OAuth2 client_credentials specs without a sibling apiKey scheme must not
// emit the additional-header block. Guards against the previous emission
// regressing into "every OAuth CLI now ships a useless extra Config field".
func TestGenerateOAuth2WithoutAdditionalHeadersIsClean(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "ccclean",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:        "bearer_token",
			Header:      "Authorization",
			Format:      "Bearer {token}",
			OAuth2Grant: spec.OAuth2GrantClientCredentials,
			TokenURL:    "https://api.example.com/oauth/token",
			EnvVars:     []string{"CCCLEAN_CLIENT_ID", "CCCLEAN_CLIENT_SECRET"},
		},
		Config: spec.ConfigSpec{Format: "toml", Path: "~/.config/ccclean-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"items": {
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/items"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	clientBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "client", "client.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(clientBytes), "Composed-scheme per-call headers",
		"specs without sibling per_call schemes must not emit the additional-header block")
}

func TestGenerateOAuth2ClientCredentialsAuthTemplate(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "ccgrant",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:        "bearer_token",
			Header:      "Authorization",
			Format:      "Bearer {token}",
			OAuth2Grant: spec.OAuth2GrantClientCredentials,
			TokenURL:    "https://api.example.com/oauth/token",
			EnvVars:     []string{"CCGRANT_API_KEY", "CCGRANT_SECRET_KEY"},
		},
		Config: spec.ConfigSpec{Format: "toml", Path: "~/.config/ccgrant-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"items": {
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/items"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	authBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "auth.go"))
	require.NoError(t, err)
	body := string(authBytes)
	mintBlock := generatedSourceBlock(t, body, "func mintClientCredentialsToken", "func newAuthStatusCmd")

	// New login command with the right token URL hardcoded.
	assert.Contains(t, body, `newAuthLoginCmd(flags)`,
		"client_credentials template emits a login command")
	assert.Contains(t, body, `"https://api.example.com/oauth/token"`,
		"login command POSTs to the spec's TokenURL")
	assert.Contains(t, mintBlock, `"grant_type": {"client_credentials"}`,
		"login command uses client_credentials grant")
	assert.NotContains(t, mintBlock, `"client_id":`,
		"login command must not send client_id in the form body")
	assert.NotContains(t, mintBlock, `"client_secret":`,
		"login command must not send client_secret in the form body")
	assert.Contains(t, mintBlock, "req.SetBasicAuth(clientID, clientSecret)",
		"login command authenticates the token request via HTTP Basic")
	assert.Contains(t, mintBlock, "req.Header.Set(\"User-Agent\", resolveClientCredentialsUserAgent())",
		"login command sets a descriptive user agent")
	assert.Contains(t, body, `os.Getenv("CCGRANT_API_KEY")`,
		"client-id defaults to first env var")
	assert.Contains(t, body, `os.Getenv("CCGRANT_SECRET_KEY")`,
		"client-secret defaults to second env var")
	assert.Contains(t, body, `clientIDFromFlag := clientID != ""`,
		"auth login captures flag provenance before env fallback")
	assert.Contains(t, body, `clientSecretFromFlag := clientSecret != ""`,
		"auth login captures secret flag provenance before env fallback")
	assert.Less(t, strings.Index(body, `clientIDFromFlag := clientID != ""`), strings.Index(body, `os.Getenv("CCGRANT_API_KEY")`),
		"flag provenance must be captured before the env fallback overwrites clientID")
	assert.Contains(t, body, `cfg.MarkCredentialsExplicit(clientIDFromFlag, clientSecretFromFlag)`,
		"auth login declares explicit credentials before SaveTokens")
	// Verify-env short-circuit is present so the side-effect classifier
	// doesn't false-positive during shipcheck.
	assert.Contains(t, body, `cliutil.IsVerifyEnv()`,
		"login command short-circuits under PRINTING_PRESS_VERIFY=1")
	assert.Contains(t, body, `Annotations: map[string]string{"mcp:hidden": "true"}`,
		"auth login is hidden from MCP")
}

func TestGenerateOAuth2AuthorizationCodeRegression(t *testing.T) {
	t.Parallel()

	// Spec with OAuth2 authorization_code (the existing 3-legged flow):
	// AuthorizationURL non-empty, OAuth2Grant unset (defaults to
	// authorization_code). Must continue to select auth.go.tmpl, NOT
	// auth_client_credentials.go.tmpl.
	apiSpec := &spec.APISpec{
		Name:    "ac3legged",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:             "bearer_token",
			Header:           "Authorization",
			Format:           "Bearer {token}",
			AuthorizationURL: "https://api.example.com/oauth/authorize",
			TokenURL:         "https://api.example.com/oauth/token",
			EnvVars:          []string{"AC3LEGGED_TOKEN"},
		},
		Config: spec.ConfigSpec{Format: "toml", Path: "~/.config/ac3legged-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"items": {
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/items"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	authBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "auth.go"))
	require.NoError(t, err)
	body := string(authBytes)

	// auth.go.tmpl emits the authorization_code grant body — should be
	// present, NOT the client_credentials body.
	assert.Contains(t, body, `"grant_type":   {"authorization_code"}`,
		"authorization_code spec keeps the existing 3-legged template")
	assert.NotContains(t, body, `"grant_type":    {"client_credentials"}`,
		"authorization_code spec must NOT pick the client_credentials template")
}

func TestGenerateOAuth2LoginVerifyEnvShortCircuitBeforeBrowserLaunch(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "oauth2-verifyenv-login",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:             "oauth2",
			Header:           "Authorization",
			Format:           "Bearer {token}",
			OAuth2Grant:      spec.OAuth2GrantAuthorizationCode,
			AuthorizationURL: "https://api.example.com/oauth/authorize",
			TokenURL:         "https://api.example.com/oauth/token",
		},
		Config: spec.ConfigSpec{Format: "toml", Path: "~/.config/oauth2-verifyenv-login-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"items": {
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/items"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	authBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "auth.go"))
	require.NoError(t, err)
	body := string(authBytes)

	verifyIdx := strings.Index(body, "dryRunOK(flags) || requiredInputWaived()")
	wouldLaunchIdx := strings.Index(body, `fmt.Fprintf(w, "would launch: %s\n",`)
	openBrowserIdx := strings.Index(body, "openBrowser(fullURL)")
	listenIdx := strings.Index(body, `net.Listen("tcp"`)
	require.NotEqual(t, -1, verifyIdx, "oauth2 login must short-circuit in verify mode and on --dry-run")
	require.NotEqual(t, -1, wouldLaunchIdx, "oauth2 login verify short-circuit must print launch URL")
	require.NotEqual(t, -1, openBrowserIdx, "oauth2 login should still launch browser outside verify mode")
	require.NotEqual(t, -1, listenIdx, "oauth2 login binds a callback listener outside verify mode")
	assert.Less(t, verifyIdx, openBrowserIdx, "verify short-circuit must run before browser launch")
	assert.Less(t, wouldLaunchIdx, openBrowserIdx, "verify short-circuit output must run before browser launch")
	assert.Less(t, verifyIdx, listenIdx, "verify short-circuit must run before binding the callback port (no port bind in verify mode)")
	assert.Contains(t, body, `exec.Command("rundll32", "url.dll,FileProtocolHandler", url)`,
		"Windows browser opener must hand the full OAuth URL to the default handler")
	assert.NotContains(t, body, `exec.Command("cmd", "/c", "start", url)`,
		"bare cmd /c start truncates OAuth query strings at ampersands on Windows")

	// Text assertions alone pass even when the generated auth.go has a compile
	// error (e.g. redirectURI referenced but never declared). Compile the
	// generated module so such regressions fail this suite directly.
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

func TestGeneratedClientRetriesFailFastInVerifyAndDogfood(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("retry-env")
	apiSpec.Resources = map[string]spec.Resource{
		"items": {
			Endpoints: map[string]spec.Endpoint{
				"list": {Method: "GET", Path: "/items"},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "retry-env-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	const runtimeTest = `package client

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"retry-env-pp-cli/internal/config"
)

func TestClientMaxRetriesRespectsVerifyAndDogfood(t *testing.T) {
	if got := clientMaxRetries(); got != 3 {
		t.Fatalf("clientMaxRetries() = %d, want 3", got)
	}
	t.Setenv("PRINTING_PRESS_VERIFY", "1")
	if got := clientMaxRetries(); got != 0 {
		t.Fatalf("clientMaxRetries() under verify = %d, want 0", got)
	}
	t.Setenv("PRINTING_PRESS_VERIFY", "")
	t.Setenv("PRINTING_PRESS_DOGFOOD", "1")
	if got := clientMaxRetries(); got != 0 {
		t.Fatalf("clientMaxRetries() under dogfood = %d, want 0", got)
	}
}

func TestClientDoesNotRetry429InVerifyEnv(t *testing.T) {
	t.Setenv("PRINTING_PRESS_VERIFY", "1")
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, "slow down")
	}))
	defer server.Close()

	c := New(&config.Config{BaseURL: server.URL, Path: filepath.Join(t.TempDir(), "config.toml")}, time.Second, 0)
	_, err := c.Get(context.Background(), "/items", nil)
	if err == nil {
		t.Fatal("Get() error = nil, want 429 error")
	}
	if calls != 1 {
		t.Fatalf("server calls = %d, want 1", calls)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "client", "retry_env_test.go"), []byte(runtimeTest), 0o644))
	runGoCommand(t, outputDir, "test", "./internal/client", "-run", "TestClient")
}

func TestGenerateOAuth2DeviceCodeAuth(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "deviceauth",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:                   "bearer_token",
			Header:                 "Authorization",
			Format:                 "Bearer {token}",
			OAuth2Grant:            spec.OAuth2GrantDeviceCode,
			DeviceAuthorizationURL: "https://login.example.com/device",
			TokenURL:               "https://login.example.com/token",
			Scopes:                 []string{"mail.read", "calendars.read"},
			DefaultClientID:        "public-client-id",
			EnvVars:                []string{"DEVICEAUTH_CLIENT_ID"},
			EnvVarSpecs: []spec.AuthEnvVar{{
				Name:      "DEVICEAUTH_CLIENT_ID",
				Kind:      spec.AuthEnvVarKindAuthFlowInput,
				Required:  false,
				Sensitive: false,
			}},
		},
		Config: spec.ConfigSpec{Format: "toml", Path: "~/.config/deviceauth-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"items": {
				Endpoints: map[string]spec.Endpoint{"list": {Method: "GET", Path: "/items"}},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	authGo := string(readGeneratedFile(t, outputDir, "internal", "cli", "auth.go"))
	oauthGo := string(readGeneratedFile(t, outputDir, "internal", "oauth", "device.go"))
	configGo := string(readGeneratedFile(t, outputDir, "internal", "config", "config.go"))
	clientGo := string(readGeneratedFile(t, outputDir, "internal", "client", "client.go"))

	assert.Contains(t, authGo, `newAuthRefreshCmd(flags)`, "device-code template exposes auth refresh")
	assert.Contains(t, authGo, `newAuthPollCmd(flags)`, "device-code template exposes non-interactive follow-up polling")
	assert.Contains(t, authGo, `cmd.Flags().BoolVar(&deviceCode, "device-code", true`, "auth login accepts --device-code")
	assert.Contains(t, authGo, `cmd.Flags().BoolVar(&poll, "poll", outputIsTerminal()`, "headless login should print and return instead of blocking")
	assert.Contains(t, authGo, `savePendingDeviceCode(cfg, state)`, "headless login stores pending device_code locally")
	assert.Contains(t, authGo, `os.WriteFile(path, data, 0o600)`, "pending device_code state must be user-only readable")
	assert.Contains(t, authGo, `_ = clearPendingDeviceCode(cfg)`, "logout and completed poll must remove pending device_code state")
	assert.Contains(t, authGo, `fmt.Fprintln(w, "  deviceauth-pp-cli auth poll")`, "headless login resumes without exposing the raw device_code")
	assert.NotContains(t, authGo, `auth poll --device-code`, "raw device_code must not be printed into shell commands")
	assert.Contains(t, authGo, `cfg.AuthHeaderVal = ""`, "OAuth token saves must clear stale manual auth headers")
	assert.Contains(t, authGo, `w = cmd.ErrOrStderr()`, "machine-mode device login progress must not corrupt the JSON failure envelope")
	assert.Contains(t, authGo, `deviceAuthorizationURL := cfg.DeviceAuthorizationURL`, "login honors device endpoint overrides")
	assert.Contains(t, authGo, `"https://login.example.com/device"`, "login falls back to the configured device endpoint")
	assert.Contains(t, authGo, `"public-client-id"`, "login uses the spec default client id")
	assert.Contains(t, authGo, `os.Getenv("DEVICEAUTH_CLIENT_ID")`, "client id can be overridden by env var")
	assert.Contains(t, authGo, `clientIDFromFlag := clientID != ""`, "auth login captures flag provenance before env fallback")
	assert.Less(t, strings.Index(authGo, `clientIDFromFlag := clientID != ""`), strings.Index(authGo, `os.Getenv("DEVICEAUTH_CLIENT_ID")`),
		"flag provenance must be captured before the env fallback overwrites clientID")
	assert.Contains(t, authGo, `cfg.MarkCredentialsExplicit(clientIDFromFlag, false)`,
		"auth login declares explicit client ID before SaveTokens")
	assert.Contains(t, authGo, `ClientIDFromFlag: clientIDFromFlag,`,
		"deferred device-code state keeps flag provenance for auth poll")
	assert.Contains(t, authGo, `cfg.MarkCredentialsExplicit(state.ClientIDFromFlag, false)`,
		"auth poll reapplies login flag provenance before SaveTokens")
	assert.Contains(t, authGo, `cliutil.IsVerifyEnv()`, "login and refresh short-circuit in verify mode")
	assert.Equal(t, 3, strings.Count(authGo, "return authTransportErr(err)"),
		"device poll and refresh must classify a plaintext credential refusal as a config error")
	assert.Equal(t, 3, strings.Count(authGo, "flags.oauthHTTPClient(cfg)"),
		"device login, poll, and refresh must build the trust-aware token client")
	assert.NotContains(t, oauthGo, "http.DefaultClient")
	assert.Contains(t, oauthGo, "oauth http client is required")
	assert.Contains(t, authGo, `Annotations: map[string]string{"mcp:hidden": "true"}`, "interactive auth commands stay out of MCP")
	assert.Contains(t, oauthGo, `const DeviceCodeGrant = "urn:ietf:params:oauth:grant-type:device_code"`)
	assert.Contains(t, oauthGo, "cliutil.OAuthTokenHTTPClient(httpClient).Do(req)",
		"device-code token POSTs must use the same-origin token client")
	assert.Contains(t, oauthGo, `case "slow_down":`, "poller handles slow_down backoff")
	assert.Contains(t, configGo, `if c.AccessToken != ""`, "config auth uses stored OAuth access token")
	assert.Contains(t, configGo, `DeviceAuthorizationURL string`, "config supports device endpoint overrides")
	assert.Contains(t, configGo, `DEVICEAUTH_DEVICE_AUTHORIZATION_URL`, "device endpoint can be overridden by env var")
	assert.NotContains(t, configGo, `return "Bearer " + c.DeviceauthClientId`, "client id must not be sent as bearer token")
	assert.Contains(t, clientGo, `"grant_type":    {"refresh_token"}`, "client auto-refresh uses refresh_token grant")
	assert.Contains(t, clientGo, `resp.StatusCode == http.StatusUnauthorized`, "client retries once after refreshing on 401")
	assert.Contains(t, clientGo, `!(cliutil.IsVerifyEnv() && !cliutil.IsVerifyLiveHTTPEnv())`, "verify mode must not refresh against a live token endpoint")

	oauthTest := `package oauth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDeviceCodeHelpers(t *testing.T) {
	var tokenPolls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Fatalf("parse form: %v", err)
		}
		switch r.URL.Path {
		case "/device":
			if got := r.Form.Get("client_id"); got != "public-client" {
				t.Fatalf("client_id = %q", got)
			}
			if got := r.Form.Get("scope"); got != "mail.read calendars.read" {
				t.Fatalf("scope = %q", got)
			}
			fmt.Fprint(w, ` + "`" + `{"device_code":"device-123","user_code":"USER-123","verification_uri":"https://login.example.com/device","interval":1}` + "`" + `)
		case "/token":
			switch r.Form.Get("grant_type") {
			case DeviceCodeGrant:
				tokenPolls++
				if got := r.Form.Get("device_code"); got != "device-123" {
					t.Fatalf("device_code = %q", got)
				}
				if tokenPolls == 1 {
					http.Error(w, ` + "`" + `{"error":"authorization_pending"}` + "`" + `, http.StatusBadRequest)
					return
				}
				fmt.Fprint(w, ` + "`" + `{"access_token":"access-123","refresh_token":"refresh-123","expires_in":3600}` + "`" + `)
			case "refresh_token":
				if got := r.Form.Get("refresh_token"); got != "refresh-123" {
					t.Fatalf("refresh_token = %q", got)
				}
				fmt.Fprint(w, ` + "`" + `{"access_token":"access-456","refresh_token":"refresh-456","expires_in":1800}` + "`" + `)
			default:
				t.Fatalf("unexpected grant_type %q", r.Form.Get("grant_type"))
			}
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	device, err := RequestDeviceCode(context.Background(), srv.Client(), srv.URL+"/device", "public-client", []string{"mail.read", "calendars.read"})
	if err != nil {
		t.Fatalf("RequestDeviceCode: %v", err)
	}
	if device.DeviceCode != "device-123" || device.UserCode != "USER-123" {
		t.Fatalf("device response = %+v", device)
	}

	if _, retry, err := pollDeviceTokenOnce(context.Background(), srv.Client(), srv.URL+"/token", "public-client", device.DeviceCode); err == nil || retry != "authorization_pending" {
		t.Fatalf("first poll err = %v retry = %q", err, retry)
	}
	tok, retry, err := pollDeviceTokenOnce(context.Background(), srv.Client(), srv.URL+"/token", "public-client", device.DeviceCode)
	if err != nil || retry != "" || tok.AccessToken != "access-123" || tok.RefreshToken != "refresh-123" {
		t.Fatalf("second poll token = %+v retry = %q err = %v", tok, retry, err)
	}
	refreshed, err := RefreshToken(context.Background(), srv.Client(), srv.URL+"/token", "public-client", "", tok.RefreshToken)
	if err != nil {
		t.Fatalf("RefreshToken: %v", err)
	}
	if refreshed.AccessToken != "access-456" || refreshed.RefreshToken != "refresh-456" {
		t.Fatalf("refreshed token = %+v", refreshed)
	}
}

func TestDeviceCodeHTTPErrorBodiesAreSanitized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Fatalf("parse form: %v", err)
		}
		if r.Form.Get("grant_type") == DeviceCodeGrant {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, ` + "`" + `{"error":"invalid_grant","error_description":"device %s for client %s was rejected"}` + "`" + `, r.Form.Get("device_code"), r.Form.Get("client_id"))
			return
		}
		http.Error(w, ` + "`" + `{"error":"invalid_client","detail":"Bearer SECRET1234"}` + "`" + `, http.StatusBadRequest)
	}))
	defer srv.Close()

	_, err := RequestDeviceCode(context.Background(), srv.Client(), srv.URL, "public-client", nil)
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "Bearer SECRET1234") {
		t.Fatalf("error leaked credential: %v", err)
	}
	if !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("error was not sanitized: %v", err)
	}

	_, _, err = pollDeviceTokenOnce(context.Background(), srv.Client(), srv.URL, "public-client", "device-secret")
	if err == nil {
		t.Fatal("expected poll error")
	}
	if strings.Contains(err.Error(), "device-secret") || strings.Contains(err.Error(), "public-client") {
		t.Fatalf("structured OAuth error leaked request values: %v", err)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "oauth", "device_test.go"), []byte(oauthTest), 0o644))

	runGoCommandRequired(t, outputDir, "test", "./...")
}

func TestGenerateOAuth2ClientCredentialsClientRefresh(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "ccclient",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:        "bearer_token",
			Header:      "Authorization",
			Format:      "Bearer {token}",
			OAuth2Grant: spec.OAuth2GrantClientCredentials,
			TokenURL:    "https://api.example.com/oauth/token",
			EnvVars:     []string{"CCCLIENT_API_KEY", "CCCLIENT_SECRET_KEY"},
		},
		Config: spec.ConfigSpec{Format: "toml", Path: "~/.config/ccclient-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"items": {
				Endpoints: map[string]spec.Endpoint{"list": {Method: "GET", Path: "/items"}},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	clientBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "client", "client.go"))
	require.NoError(t, err)
	body := string(clientBytes)
	mintBlock := generatedSourceBlock(t, body, "func (c *Client) mintClientCredentials", "func (c *Client) refreshAccessToken")

	assert.Contains(t, body, "func (c *Client) needsClientCredentialsMint",
		"client_credentials spec emits the safety-window helper")
	assert.Contains(t, body, "func resolveClientCredentials",
		"client_credentials spec emits the env-var-fallback resolver")
	assert.Contains(t, body, "func (c *Client) mintClientCredentials",
		"client_credentials spec emits the proactive-mint helper")
	assert.Contains(t, mintBlock, `"grant_type": {"client_credentials"}`,
		"refresh path uses client_credentials grant, not refresh_token")
	assert.NotContains(t, mintBlock, `"client_id":`,
		"refresh path must not send client_id in the form body")
	assert.NotContains(t, mintBlock, `"client_secret":`,
		"refresh path must not send client_secret in the form body")
	assert.Contains(t, mintBlock, "req.SetBasicAuth(clientID, clientSecret)",
		"refresh path authenticates the token request via HTTP Basic")
	assert.Contains(t, mintBlock, "cliutil.OAuthTokenHTTPClient(c.HTTPClient).Do(req)",
		"token mint must use the same-origin token client, not the shared API client")
	assert.NotContains(t, mintBlock, "c.HTTPClient.Do(req)",
		"token mint must not follow the shared API CheckRedirect policy")
	assert.Contains(t, mintBlock, "req.Header.Set(\"User-Agent\", resolveClientCredentialsUserAgent())",
		"refresh path sets a descriptive user agent")
	assert.Contains(t, body, `"https://api.example.com/oauth/token"`,
		"mint POSTs to the spec's TokenURL")
	assert.Contains(t, body, "const tokenRefreshSkew = 60 * time.Second",
		"60-second proactive refresh window")
	assert.Contains(t, body, "return accessTokenNearExpiry(cfg.TokenExpiry)",
		"client_credentials mint shares the auth-code refresh window")
	assert.Contains(t, body, `os.Getenv("CCCLIENT_API_KEY")`,
		"client-id resolver falls back to first env var")
	assert.Contains(t, body, `os.Getenv("CCCLIENT_SECRET_KEY")`,
		"client-secret resolver falls back to second env var")
	assert.Contains(t, body, "ccMu *sync.Mutex",
		"client_credentials spec emits a shared mutex to serialize concurrent mints")
	assert.Contains(t, body, "ccMu:                  &sync.Mutex{}",
		"client_credentials spec initializes the shared mint mutex")
	assert.Contains(t, body, "ccMintedUnknownExpiry: &atomic.Bool{}",
		"client_credentials spec initializes the shared unknown-expiry cap")
	assert.Contains(t, body, "c.ccMu.Lock()",
		"client_credentials mint and header read share ccMu")
	assert.Contains(t, body, "!c.DryRun && c.needsClientCredentialsMint()",
		"--dry-run must not mint a client-credentials token")
}

func TestGenerateOAuth2AuthorizationCodeClientRefreshUnchanged(t *testing.T) {
	t.Parallel()

	// Spec with the existing 3-legged flow (AuthorizationURL non-empty,
	// no OAuth2Grant). The client.go template's refresh path must keep
	// using the refresh_token grant — no regression.
	apiSpec := &spec.APISpec{
		Name:    "acclient",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:             "bearer_token",
			Header:           "Authorization",
			Format:           "Bearer {token}",
			AuthorizationURL: "https://api.example.com/oauth/authorize",
			TokenURL:         "https://api.example.com/oauth/token",
			EnvVars:          []string{"ACCLIENT_TOKEN"},
		},
		Config: spec.ConfigSpec{Format: "toml", Path: "~/.config/acclient-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"items": {
				Endpoints: map[string]spec.Endpoint{"list": {Method: "GET", Path: "/items"}},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	clientBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "client", "client.go"))
	require.NoError(t, err)
	body := string(clientBytes)

	assert.Contains(t, body, `"grant_type":    {"refresh_token"}`,
		"authorization_code spec keeps refresh_token grant in refresh path")
	assert.Contains(t, body, "cliutil.OAuthTokenHTTPClient(c.HTTPClient).Do(req)",
		"token refresh must use the same-origin token client, not the shared API client")
	assert.NotContains(t, body, "func mintClientCredentials",
		"authorization_code spec must NOT emit client_credentials helpers")
	assert.NotContains(t, body, "func needsClientCredentialsMint",
		"authorization_code spec must NOT emit safety-window helper")
	assert.NotContains(t, body, "ccMu *sync.Mutex",
		"authorization_code spec must NOT emit the client_credentials mint mutex")
}

func TestGenerateAPIKeyAuthFormatSupportsTokenPlaceholder(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "prefix",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			In:      "header",
			Header:  "Authorization",
			Format:  "Klaviyo-API-Key {token}",
			EnvVars: []string{"PREFIX_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/prefix-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/items",
						Description: "List items",
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	const inlineTest = `package config

import "testing"

func TestAPIKeyFormatTokenPlaceholder(t *testing.T) {
	cfg := &Config{PrefixApiKey: "secret"}
	if got := cfg.AuthHeader(); got != "Klaviyo-API-Key secret" {
		t.Fatalf("AuthHeader() = %q, want %q", got, "Klaviyo-API-Key secret")
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "config", "auth_format_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(inlineTest), 0o644))

	runGoCommandRequired(t, outputDir, "test", "./internal/config")
}

func TestGenerateHTTPBasicAuthHeaderEncodesUsernamePassword(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "twilio",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			In:      "header",
			Header:  "Authorization",
			Format:  "Basic {username}:{password}",
			EnvVars: []string{"TWILIO_ACCOUNT_SID", "TWILIO_AUTH_TOKEN"},
			EnvVarSpecs: []spec.AuthEnvVar{
				{Name: "TWILIO_ACCOUNT_SID", Kind: spec.AuthEnvVarKindPerCall, Required: true, Sensitive: false},
				{Name: "TWILIO_AUTH_TOKEN", Kind: spec.AuthEnvVarKindPerCall, Required: true, Sensitive: true},
			},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/twilio-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"accounts": {
				Description: "Manage accounts",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/Accounts",
						Description: "List accounts",
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	const inlineTest = `package config

import "testing"

func TestBasicAuthHeader(t *testing.T) {
	cfg := &Config{TwilioAccountSid: "AC123", TwilioAuthToken: "secret"}
	if got := cfg.AuthHeader(); got != "Basic QUMxMjM6c2VjcmV0" {
		t.Fatalf("AuthHeader() = %q", got)
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "config", "basic_auth_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(inlineTest), 0o644))

	runGoCommandRequired(t, outputDir, "test", "./internal/config")
}

func TestGenerateHTTPBasicAuthHeaderEncodesSingleCredential(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "basic-single",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			In:      "header",
			Header:  "Authorization",
			Format:  "Basic {token}:",
			EnvVars: []string{"BASIC_TOKEN"},
			EnvVarSpecs: []spec.AuthEnvVar{
				{Name: "BASIC_TOKEN", Kind: spec.AuthEnvVarKindPerCall, Required: true, Sensitive: true},
			},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/basic-single/config.toml",
		},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/items",
						Description: "List items",
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	const inlineTest = `package config

import "testing"

func TestSingleCredentialBasicAuthHeader(t *testing.T) {
	cfg := &Config{BasicToken: "secret"}
	if got := cfg.AuthHeader(); got != "Basic c2VjcmV0Og==" {
		t.Fatalf("AuthHeader() = %q", got)
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "config", "basic_auth_single_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(inlineTest), 0o644))

	runGoCommandRequired(t, outputDir, "test", "./internal/config")
}

func TestGenerateHTTPBasicAuthHeaderPreservesSingleTokenColonFallback(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "basic-token",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			In:      "header",
			Header:  "Authorization",
			Format:  "Basic {token}",
			EnvVars: []string{"BASIC_TOKEN"},
			EnvVarSpecs: []spec.AuthEnvVar{
				{Name: "BASIC_TOKEN", Kind: spec.AuthEnvVarKindPerCall, Required: true, Sensitive: true},
			},
		},
		Config: spec.ConfigSpec{Format: "toml", Path: "~/.config/basic-token/config.toml"},
		Resources: map[string]spec.Resource{
			"items": {Endpoints: map[string]spec.Endpoint{"list": {Method: "GET", Path: "/items"}}},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	authGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "auth.go"))
	require.NoError(t, err)
	authSrc := string(authGo)
	require.Contains(t, authSrc, "cmd.AddCommand(newAuthSetTokenCmd(flags))")
	require.NotContains(t, authSrc, "newAuthSetCredentialsCmd")

	const inlineTest = `package config

import "testing"

func TestSingleTokenBasicAuthHeader(t *testing.T) {
	cfg := &Config{BasicToken: "secret"}
	if got := cfg.AuthHeader(); got != "Basic c2VjcmV0Og==" {
		t.Fatalf("AuthHeader() = %q, want Basic c2VjcmV0Og==", got)
	}

	cfg = &Config{BasicToken: "user:secret"}
	if got := cfg.AuthHeader(); got != "Basic dXNlcjpzZWNyZXQ=" {
		t.Fatalf("AuthHeader() with credential pair = %q, want Basic dXNlcjpzZWNyZXQ=", got)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "config", "basic_auth_token_test.go"), []byte(inlineTest), 0o644))
	runGoCommandRequired(t, outputDir, "test", "./internal/config", "-run", "TestSingleTokenBasicAuthHeader")
}

func TestGenerateHTTPBasicAuthHeaderEncodesNamedCredentialPair(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "basic-named-pair",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			In:      "header",
			Header:  "Authorization",
			Format:  "Basic {user}:{token}",
			EnvVars: []string{"PAIR_USER", "PAIR_TOKEN"},
			EnvVarSpecs: []spec.AuthEnvVar{
				{Name: "PAIR_USER", Kind: spec.AuthEnvVarKindPerCall, Required: true, Sensitive: false},
				{Name: "PAIR_TOKEN", Kind: spec.AuthEnvVarKindPerCall, Required: true, Sensitive: true},
			},
		},
		Config: spec.ConfigSpec{Format: "toml", Path: "~/.config/basic-named-pair/config.toml"},
		Resources: map[string]spec.Resource{
			"items": {Endpoints: map[string]spec.Endpoint{"list": {Method: "GET", Path: "/items"}}},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	const inlineTest = `package config

import "testing"

func TestNamedPairBasicAuthHeader(t *testing.T) {
	cfg := &Config{PairUser: "user", PairToken: "secret"}
	if got := cfg.AuthHeader(); got != "Basic dXNlcjpzZWNyZXQ=" {
		t.Fatalf("AuthHeader() = %q, want Basic dXNlcjpzZWNyZXQ=", got)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "config", "basic_auth_named_pair_test.go"), []byte(inlineTest), 0o644))
	runGoCommandRequired(t, outputDir, "test", "./internal/config", "-run", "TestNamedPairBasicAuthHeader")
}

func TestGenerateHTTPBasicAuthHeaderDoesNotShadowTokenUsername(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "basic-token-username",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			In:      "header",
			Header:  "Authorization",
			Format:  "Basic {token}:{password}",
			EnvVars: []string{"TOKEN", "PASSWORD"},
			EnvVarSpecs: []spec.AuthEnvVar{
				{Name: "TOKEN", Kind: spec.AuthEnvVarKindPerCall, Required: true, Sensitive: false},
				{Name: "PASSWORD", Kind: spec.AuthEnvVarKindPerCall, Required: true, Sensitive: true},
			},
		},
		Config: spec.ConfigSpec{Format: "toml", Path: "~/.config/basic-token-username/config.toml"},
		Resources: map[string]spec.Resource{
			"items": {Endpoints: map[string]spec.Endpoint{"list": {Method: "GET", Path: "/items"}}},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	const inlineTest = `package config

import "testing"

func TestTokenUsernameBasicAuthHeader(t *testing.T) {
	cfg := &Config{Token: "user", Password: "secret"}
	if got := cfg.AuthHeader(); got != "Basic dXNlcjpzZWNyZXQ=" {
		t.Fatalf("AuthHeader() = %q, want Basic dXNlcjpzZWNyZXQ=", got)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "config", "basic_auth_token_username_test.go"), []byte(inlineTest), 0o644))
	runGoCommandRequired(t, outputDir, "test", "./internal/config", "-run", "TestTokenUsernameBasicAuthHeader")
}

func TestGenerateHTTPBasicAuthAllowsOptionalBlankPasswordAndSetCredentials(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "basic-blank-password",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			In:      "header",
			Header:  "Authorization",
			Format:  "Basic {username}:{password}",
			EnvVars: []string{"BLANK_USERNAME", "BLANK_PASSWORD"},
			EnvVarSpecs: []spec.AuthEnvVar{
				{Name: "BLANK_USERNAME", Kind: spec.AuthEnvVarKindPerCall, Required: true, Sensitive: false},
				{Name: "BLANK_PASSWORD", Kind: spec.AuthEnvVarKindPerCall, Required: false, Sensitive: true},
			},
		},
		Config: spec.ConfigSpec{Format: "toml", Path: "~/.config/basic-blank-password/config.toml"},
		Resources: map[string]spec.Resource{
			"items": {Endpoints: map[string]spec.Endpoint{"list": {Method: "GET", Path: "/items"}}},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	authGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "auth.go"))
	require.NoError(t, err)
	authSrc := string(authGo)
	require.Contains(t, authSrc, "newAuthSetCredentialsCmd")
	require.Contains(t, authSrc, `"set-credentials <username> [password]"`)
	require.Contains(t, authSrc, `requires 1 or 2 args: <username> [password]`)
	require.NotContains(t, authSrc, "cmd.AddCommand(newAuthSetTokenCmd(flags))")
	require.NotContains(t, authSrc, "func newAuthSetTokenCmd")

	const inlineTest = `package config

import (
	"path/filepath"
	"testing"
)

func TestBlankPasswordBasicAuthHeaderAndSaveCredentials(t *testing.T) {
	cfg := &Config{BlankUsername: "token"}
	if got := cfg.AuthHeader(); got != "Basic dG9rZW46" {
		t.Fatalf("AuthHeader() = %q, want Basic dG9rZW46", got)
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	cfg, err := Load(filepath.Join(home, "config.toml"))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if err := cfg.SaveCredentials("token", ""); err != nil {
		t.Fatalf("SaveCredentials() error = %v", err)
	}
	if got := cfg.AuthHeader(); got != "Basic dG9rZW46" {
		t.Fatalf("AuthHeader() after SaveCredentials = %q, want Basic dG9rZW46", got)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "config", "basic_blank_password_test.go"), []byte(inlineTest), 0o644))
	runGoCommandRequired(t, outputDir, "test", "./internal/config", "-run", "TestBlankPasswordBasicAuthHeaderAndSaveCredentials")
}

func countFiles(t *testing.T, root string) int {
	t.Helper()

	total := 0
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		require.NoError(t, err)
		if !d.IsDir() {
			total++
		}
		return nil
	})
	require.NoError(t, err)
	return total
}

func runGoCommand(t *testing.T, dir string, args ...string) {
	t.Helper()
	runGoCommandWithEnv(t, dir, nil, args...)
}

func runGoCommandWithEnv(t *testing.T, dir string, extraEnv []string, args ...string) {
	t.Helper()
	if testing.Short() && len(args) > 0 && (args[0] == "build" || args[0] == "test") {
		t.Skip("generated CLI compile tests run in the full generated-test CI lane")
	}
	output, err := runGoCommandOutputWithEnv(t, dir, extraEnv, args...)
	require.NoError(t, err, output)
}

func requireGeneratedCompiles(t *testing.T, dir string) {
	t.Helper()
	requireGeneratedCompilesWithEnv(t, dir, nil)
}

func requireGeneratedCompilesWithEnv(t *testing.T, dir string, extraEnv []string) {
	t.Helper()
	// No-op in this test harness; module resolution is exercised via -mod=mod.
	runGoCommandWithEnv(t, dir, extraEnv, "mod", "tidy")
	runGoCommandWithEnv(t, dir, extraEnv, "build", "./...")
}

const go127Toolchain = "go1.27.0"

var (
	go127Once   sync.Once
	go127Avail  bool
	go127Reason string
)

func go127ToolchainAvailable(t *testing.T) bool {
	t.Helper()
	go127Once.Do(func() {
		cmd := exec.Command("go", "version")
		cmd.Env = append(os.Environ(), "GOTOOLCHAIN="+go127Toolchain)
		out, err := cmd.CombinedOutput()
		if err != nil {
			go127Reason = strings.TrimSpace(string(out) + " " + err.Error())
			return
		}
		go127Avail = strings.Contains(string(out), "go1.27")
		if !go127Avail {
			go127Reason = strings.TrimSpace(string(out))
		}
	})
	if !go127Avail && go127Reason != "" {
		t.Logf("Go 1.27 toolchain unavailable: %s", go127Reason)
	}
	return go127Avail
}

func requireGeneratedCompilesGo127(t *testing.T, dir string) {
	t.Helper()
	if !go127ToolchainAvailable(t) {
		t.Skip("Go 1.27 toolchain not available to typecheck enetx/http2's go1.27-tagged source")
	}
	requireGeneratedCompilesWithEnv(t, dir, []string{"GOTOOLCHAIN=" + go127Toolchain})
}

func runGoCommandRequired(t *testing.T, dir string, args ...string) {
	t.Helper()
	output, err := runGoCommandOutput(t, dir, args...)
	require.NoError(t, err, output)
}

// runGoCommandOutput runs a go command in a generated module and hands
// back its combined output and exit status. Callers that expect the
// command to fail use this directly; runGoCommandRequired wraps it for
// the usual must-succeed case.
func runGoCommandOutput(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	return runGoCommandOutputWithEnv(t, dir, nil, args...)
}

func runGoCommandOutputWithEnv(t *testing.T, dir string, extraEnv []string, args ...string) (string, error) {
	t.Helper()

	// Generated-project compile tests exercise module resolution via -mod=mod;
	// production Validate still owns the go mod tidy quality gate.
	if len(args) >= 2 && args[0] == "mod" && args[1] == "tidy" {
		return "", nil
	}
	if len(args) > 0 && (args[0] == "build" || args[0] == "test") {
		args = append([]string{args[0], "-mod=mod"}, args[1:]...)
	}

	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	var output []byte
	err := withGoBuildCache(dir, func(cacheDir string) error {
		cmd.Env = append(os.Environ(), "GOCACHE="+cacheDir)
		cmd.Env = append(cmd.Env, sandboxHomeEnv(t)...)
		cmd.Env = append(cmd.Env, extraEnv...)
		var runErr error
		output, runErr = cmd.CombinedOutput()
		return runErr
	})
	return string(output), err
}

// sandboxHomeEnv points a generated module's test run at a throwaway
// home. Emitted tests resolve user directories from HOME on Unix and
// USERPROFILE on Windows, so a run that inherits the real values reads
// and writes the operator's own config, state, and data dirs. GOPATH
// and GOMODCACHE stay on their real values: relocating them would
// re-download the module cache on every case.
func sandboxHomeEnv(t *testing.T) []string {
	t.Helper()
	home := t.TempDir()
	env := []string{"HOME=" + home, "USERPROFILE=" + home}
	for _, name := range []string{"GOPATH", "GOMODCACHE"} {
		if value := goEnvValue(t, name); value != "" {
			env = append(env, name+"="+value)
		}
	}
	return env
}

func goEnvValue(t *testing.T, name string) string {
	t.Helper()
	out, err := exec.Command("go", "env", name).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func runGeneratedBinary(t *testing.T, binaryPath string, args ...string) (string, string) {
	t.Helper()

	cmd := exec.Command(binaryPath, args...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	require.NoError(t, err, "stdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	return stdout.String(), stderr.String()
}

// --- Unit 1: Template Regression Tests ---

func TestGenerateWithNoAuth(t *testing.T) {
	// Validate runs the generated module's quality gates. Live govulncheck is
	// skipped unless PP_LIVE_GOVULNCHECK=1, but go test, vet, and build still
	// spawn real toolchain processes. Keep this test serial so those processes
	// do not race the other generated-module tests.

	apiSpec := &spec.APISpec{
		Name:    "noauth",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "none",
			EnvVars: nil,
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/noauth-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/items",
						Description: "List all items",
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "noauth-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())
	require.NoError(t, gen.Validate())
	assert.NoFileExists(t, filepath.Join(outputDir, naming.ValidationBinary("noauth")))
}

func TestGenerate403HintsFollowAuthMode(t *testing.T) {
	t.Parallel()

	type snippetCheck struct {
		want   []string
		reject []string
	}
	assertSnippets := func(t *testing.T, body string, check snippetCheck) {
		t.Helper()
		for _, want := range check.want {
			assert.Contains(t, body, want)
		}
		for _, reject := range check.reject {
			assert.NotContains(t, body, reject)
		}
	}

	tests := []struct {
		name    string
		auth    spec.AuthConfig
		helpers snippetCheck
		mcp     snippetCheck
	}{
		{
			name: "no auth",
			auth: spec.AuthConfig{Type: "none"},
			helpers: snippetCheck{
				want: []string{"This API is configured without credentials", "rate limit, geography, bot protection, or endpoint policy"},
				reject: []string{
					"Your credentials are valid but lack access",
					"Check that your API key has the required permissions",
				},
			},
			mcp: snippetCheck{
				want:   []string{"this API is configured without credentials", "rate limit, geography, bot protection, or endpoint policy"},
				reject: []string{"your credentials are valid but lack access"},
			},
		},
		{
			name: "api key",
			auth: spec.AuthConfig{
				Type:    "api_key",
				Header:  "Authorization",
				Format:  "Bearer {token}",
				EnvVars: []string{"MYAPI_TOKEN"},
			},
			helpers: snippetCheck{
				want: []string{
					"Your credentials are valid but lack access",
					"Check that your credentials have the required permissions and match the API's expected auth scheme.",
					`"Set your API key with: "+cliutil.EnvAssignHint(true, "MYAPI_TOKEN", "your-token-here")`,
				},
				reject: []string{"This API is configured without credentials"},
			},
			mcp: snippetCheck{
				want: []string{
					"your credentials are valid but lack access",
					"match the API's expected auth scheme",
					`"Set your API key with: " + cliutil.EnvAssignHint(true, "MYAPI_TOKEN", "your-token-here")`,
				},
				reject: []string{"this API is configured without credentials"},
			},
		},
		{
			name: "oauth2",
			auth: spec.AuthConfig{
				Type:    "oauth2",
				EnvVars: []string{"MYAPI_TOKEN"},
			},
			helpers: snippetCheck{
				want: []string{"Your token may lack required scopes", "auth setup"},
				reject: []string{
					"This API is configured without credentials",
					"Check that your API key has the required permissions",
					"auth login",
				},
			},
			mcp: snippetCheck{
				want: []string{"your token may lack required scopes", "auth setup"},
				reject: []string{
					"this API is configured without credentials",
					"your credentials are valid but lack access",
					"auth login",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			apiSpec := minimalSpec("auth403" + strings.ReplaceAll(tt.name, " ", ""))
			apiSpec.Auth = tt.auth

			outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
			require.NoError(t, New(apiSpec, outputDir).Generate())

			helpers := readGeneratedFile(t, outputDir, "internal", "cli", "helpers.go")
			assertSnippets(t, helpers, tt.helpers)

			tools := readGeneratedFile(t, outputDir, "internal", "mcp", "tools.go")
			assertSnippets(t, tools, tt.mcp)
		})
	}
}

func TestGenerateBrowserChromeTransport(t *testing.T) {
	apiSpec := &spec.APISpec{
		Name:       "websurface",
		Version:    "0.1.0",
		BaseURL:    "https://www.example.com",
		SpecSource: "sniffed",
		Auth:       spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/websurface-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"posts": {
				Description: "Browse posts",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/",
						Description: "List posts",
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "websurface-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	gomod, err := os.ReadFile(filepath.Join(outputDir, "go.mod"))
	require.NoError(t, err)
	assert.Contains(t, string(gomod), "go "+currentGoDirectiveVersion()+"\n")
	assert.Contains(t, string(gomod), "toolchain "+currentGoToolchainVersion())
	assert.Contains(t, string(gomod), "github.com/refraction-networking/utls "+chromeUTLSVersion)
	assert.NotContains(t, string(gomod), "github.com/enetx/")
	assert.NotContains(t, string(gomod), "github.com/quic-go/quic-go")

	clientGo := readGeneratedFile(t, outputDir, "internal", "client", "client.go")
	assert.NotContains(t, clientGo, "github.com/enetx/")
	assert.Contains(t, clientGo, "return chromeClient(timeout, jar, resolved)")

	chromeGo := readGeneratedFile(t, outputDir, "internal", "client", "chrome.go")
	assert.Contains(t, chromeGo, `chromeALPN = []string{"h2", "http/1.1"}`)
	assert.Contains(t, chromeGo, "chromeHeaderTripper{")
	assert.Contains(t, chromeGo, "context.AfterFunc")
	assert.Contains(t, chromeGo, "httpproxy.FromEnvironment()")
	assert.Contains(t, chromeGo, `case "http", "https":`)
	assert.NoFileExists(t, filepath.Join(outputDir, "internal", "client", "chrome_h3.go"))

	profileGo := readGeneratedFile(t, outputDir, "internal", "client", "chrome_profile.go")
	assert.Contains(t, profileGo, "utls.HelloChrome_Auto")
	assert.Contains(t, profileGo, `chromeMajor = "145"`)
	assert.Contains(t, profileGo, `Chrome/" + chromeMajor + ".0.0.0`)
	assert.Contains(t, profileGo, `{name: "Accept", value: chromeAccept}`)

	readme, err := os.ReadFile(filepath.Join(outputDir, "README.md"))
	require.NoError(t, err)
	assert.Contains(t, string(readme), "Chrome-compatible HTTP transport")
	assert.NotContains(t, string(readme), "Surf")

	requireGeneratedCompiles(t, outputDir)
	requireGeneratedCompilesGo127(t, outputDir)
}

const chromeUTLSVersion = "v1.8.2"

func TestPrintedChromeModulesBanEnetx(t *testing.T) {
	t.Parallel()

	banned := []string{"github.com/enetx/surf", "github.com/enetx/g", "github.com/enetx/http", "github.com/enetx/http2", "github.com/enetx/http3"}
	for _, tc := range []struct {
		name      string
		transport string
		wantQUIC  bool
	}{
		{name: "h2", transport: spec.HTTPTransportBrowserChromeH2},
		{name: "h3", transport: spec.HTTPTransportBrowserChromeH3, wantQUIC: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			apiSpec := minimalSpec("banenetx" + tc.name)
			apiSpec.BaseURL = "https://www.example.com"
			apiSpec.Auth = spec.AuthConfig{Type: "none"}
			apiSpec.HTTPTransport = tc.transport
			outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
			require.NoError(t, New(apiSpec, outputDir).Generate())

			require.NoError(t, filepath.WalkDir(outputDir, func(path string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				if filepath.Ext(path) != ".go" && filepath.Base(path) != "go.mod" {
					return nil
				}
				content, readErr := os.ReadFile(path)
				if readErr != nil {
					return readErr
				}
				for _, mod := range banned {
					assert.NotContains(t, string(content), mod, path)
				}
				return nil
			}))

			gomod := readGeneratedFile(t, outputDir, "go.mod")
			assert.Equal(t, tc.wantQUIC, strings.Contains(gomod, "github.com/quic-go/quic-go v0.60.0\n"), gomod)

			if testing.Short() {
				t.Skip("dependency graph resolution runs in the full generated-test CI lane")
			}
			deps, err := runGoCommandOutput(t, outputDir, "list", "-mod=mod", "-deps", "./...")
			require.NoError(t, err, deps)
			for _, mod := range banned {
				assert.NotContains(t, deps, mod)
			}
			assert.Equal(t, tc.wantQUIC, strings.Contains(deps, "github.com/quic-go/quic-go"))
			assert.Contains(t, deps, "github.com/refraction-networking/utls")
		})
	}
}

func TestGenerateBrowserChromeH3Transport(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:          "websurfaceh3",
		Version:       "0.1.0",
		BaseURL:       "https://www.example.com",
		HTTPTransport: spec.HTTPTransportBrowserChromeH3,
		Auth:          spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/websurfaceh3-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"posts": {
				Description: "Browse posts",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/",
						Description: "List posts",
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "websurfaceh3-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	clientGo := readGeneratedFile(t, outputDir, "internal", "client", "client.go")
	assert.NotContains(t, clientGo, "github.com/enetx/")
	assert.Contains(t, clientGo, "return chromeClient(timeout, jar, resolved)")
	assert.NotContains(t, clientGo, `req.Header.Set("Accept",`,
		"chrome header overlay owns Accept on the H3 path")

	chromeH3 := readGeneratedFile(t, outputDir, "internal", "client", "chrome_h3.go")
	assert.Contains(t, chromeH3, "http3.Transport{")

	gomod := readGeneratedFile(t, outputDir, "go.mod")
	assert.Contains(t, gomod, "github.com/quic-go/quic-go v0.60.0\n")
	assert.NotContains(t, gomod, "github.com/enetx/")

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "test", "./internal/client")
}

func TestGenerateBrowserChromeH2Transport(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:          "websurfaceh2",
		Version:       "0.1.0",
		BaseURL:       "https://www.example.com",
		HTTPTransport: spec.HTTPTransportBrowserChromeH2,
		Auth:          spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/websurfaceh2-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"posts": {
				Description: "Browse posts",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/", Description: "List posts"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "websurfaceh2-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	chromeGo := readGeneratedFile(t, outputDir, "internal", "client", "chrome.go")
	assert.Contains(t, chromeGo, `chromeALPN = []string{"h2"}`)
	assert.NotContains(t, chromeGo, `"http/1.1"`)
	assert.NoFileExists(t, filepath.Join(outputDir, "internal", "client", "chrome_h3.go"))
	assert.NotContains(t, readGeneratedFile(t, outputDir, "go.mod"), "github.com/quic-go/quic-go")

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "test", "./internal/client")
}

func TestGenerateBrowserChromeNoVersionForce(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:          "websurfacenoforce",
		Version:       "0.1.0",
		BaseURL:       "https://www.example.com",
		HTTPTransport: spec.HTTPTransportBrowserChrome,
		Auth:          spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/websurfacenoforce-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"posts": {
				Description: "Browse posts",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/", Description: "List posts"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "websurfacenoforce-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	chromeGo := readGeneratedFile(t, outputDir, "internal", "client", "chrome.go")
	assert.Contains(t, chromeGo, `chromeALPN = []string{"h2", "http/1.1"}`)
	assert.NoFileExists(t, filepath.Join(outputDir, "internal", "client", "chrome_h3.go"))
	assert.NotContains(t, readGeneratedFile(t, outputDir, "go.mod"), "github.com/quic-go/quic-go")
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "test", "./internal/client")
}

func TestChromeOverlayOwnsUserAgent(t *testing.T) {
	t.Parallel()

	chrome := &spec.APISpec{HTTPTransport: spec.HTTPTransportBrowserChrome}
	assert.True(t, (&clientTemplateData{APISpec: chrome, UseChromeImpersonation: true}).ChromeOverlayOwnsUserAgent())
	assert.False(t, (&clientTemplateData{APISpec: chrome, UseChromeImpersonation: false}).ChromeOverlayOwnsUserAgent())
	assert.False(t, (&clientTemplateData{APISpec: &spec.APISpec{}, UseChromeImpersonation: true}).ChromeOverlayOwnsUserAgent())
}

func TestGenerateBrowserHTTPTransportDisablesHTTP2(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:          "websurfacehttp",
		Version:       "0.1.0",
		BaseURL:       "https://www.example.com",
		HTTPTransport: spec.HTTPTransportBrowserHTTP,
		Auth:          spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/websurfacehttp-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"posts": {
				Description: "Browse posts",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/",
						Description: "List posts",
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "websurfacehttp-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	clientGo := readGeneratedFile(t, outputDir, "internal", "client", "client.go")
	assert.Contains(t, clientGo, `"crypto/tls"`)
	assert.Contains(t, clientGo, `cloneDefaultHTTPTransport()`)
	assert.Contains(t, clientGo, `transport.TLSClientConfig.NextProtos = []string{"http/1.1"}`)
	assert.Contains(t, clientGo, `transport.TLSNextProto = make(map[string]func(authority string, c *tls.Conn) http.RoundTripper)`)
	assert.NotContains(t, clientGo, "github.com/enetx/")
	assert.NotContains(t, clientGo, "chromeClient(")
	assert.NoFileExists(t, filepath.Join(outputDir, "internal", "client", "chrome.go"))

	gomod := readGeneratedFile(t, outputDir, "go.mod")
	assert.NotContains(t, gomod, "github.com/enetx/")
	assert.NotContains(t, gomod, "github.com/refraction-networking/utls")
	requireGeneratedCompiles(t, outputDir)

	runtimeTest := `package client

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestBrowserHTTPTransportRejectsH2ALPN(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()

	defaultTransport := http.DefaultTransport.(*http.Transport)
	originalTLSConfig := defaultTransport.TLSClientConfig
	defaultTransport.TLSClientConfig = &tls.Config{
		InsecureSkipVerify: true,
		NextProtos:         []string{"h2", "http/1.1"},
	}
	t.Cleanup(func() { defaultTransport.TLSClientConfig = originalTLSConfig })

	client, err := newHTTPClient(time.Second, nil, tlsSettings{})
	if err != nil {
		t.Fatalf("newHTTPClient: %v", err)
	}
	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("browser-http request failed after inherited h2 ALPN: %v", err)
	}
	defer resp.Body.Close()
	if resp.ProtoMajor != 1 {
		t.Fatalf("browser-http negotiated HTTP/%d, want HTTP/1.x", resp.ProtoMajor)
	}
}
`
	require.NoError(t, os.WriteFile(
		filepath.Join(outputDir, "internal", "client", "browser_http_runtime_test.go"),
		[]byte(runtimeTest), 0o600))
	runGoCommand(t, outputDir, "test", "./internal/client", "-run", "TestBrowserHTTPTransportRejectsH2ALPN", "-count=1")
}

// TestGenerateCookieAuthEmitsSetTokenSubcommand verifies that the
// auth_browser template emits the `set-token` subcommand for cookie-auth
// CLIs. The subcommand is the escape hatch for Auth0-SPA-in-memory sites
// (retro #1598 WU-3) where `auth login --chrome` can't reach the JWT, so
// users (or agents) paste the bearer from DevTools instead of hand-editing
// config.toml. Validation runs through cliutil.LooksLikeJWT (retro #1598
// WU-2) so short Cloudflare-shaped tracking cookies don't silently land
// as access tokens.
func TestGenerateCookieAuthEmitsSetTokenSubcommand(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("settokencookie")
	apiSpec.BaseURL = "https://www.example.com"
	apiSpec.Auth = spec.AuthConfig{
		Type:         "cookie",
		Header:       "Cookie",
		In:           "cookie",
		CookieDomain: ".example.com",
		EnvVars:      []string{"SETTOKENCOOKIE_COOKIES"},
	}

	outputDir := filepath.Join(t.TempDir(), "settokencookie-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	authGo := readGeneratedFile(t, outputDir, "internal", "cli", "auth.go")
	assert.Contains(t, authGo, "func newAuthSetTokenCmd(",
		"cookie-auth CLI should emit newAuthSetTokenCmd")
	assert.Contains(t, authGo, "cmd.AddCommand(newAuthSetTokenCmd(flags))",
		"newAuthCmd should register the set-token subcommand")
	assert.Contains(t, authGo, "cliutil.LooksLikeJWT(",
		"set-token should validate via the shared cliutil JWT-shape helper")
	assert.Contains(t, authGo, "settokencookie-pp-cli/internal/cliutil",
		"auth.go should import cliutil to call LooksLikeJWT")

	// Help wiring sanity: build the CLI and confirm `auth set-token --help`
	// exits 0 with the subcommand listed under `auth`.
	runGoCommand(t, outputDir, "mod", "tidy")
	binPath := filepath.Join(outputDir, "settokencookie-pp-cli")
	runGoCommand(t, outputDir, "build", "-o", binPath, "./cmd/settokencookie-pp-cli")
	out, err := exec.Command(binPath, "auth", "--help").CombinedOutput()
	require.NoError(t, err, "auth --help failed: %s", string(out))
	assert.Contains(t, string(out), "set-token",
		"set-token should appear in `auth --help` listing")
}

// TestGenerateCookieAuthAttachesRealRequestHeader verifies that a cookie-typed
// auth whose credential is carried in a real request header (e.g. Authorization:
// Bearer) attaches that header on the live wire, while genuine cookie auth
// (header "Cookie", jar-sourced) does not — so the jar isn't double-shipped.
func TestGenerateCookieAuthAttachesRealRequestHeader(t *testing.T) {
	t.Parallel()

	// Header-bearer credential mis-typed as cookie (the factor75 shape):
	// header "Authorization", format "Bearer {token}", no cookie list.
	bearerSpec := minimalSpec("cookiebearer")
	bearerSpec.BaseURL = "https://www.example.com"
	bearerSpec.Auth = spec.AuthConfig{
		Type:    "cookie",
		Header:  "Authorization",
		Format:  "Bearer {token}",
		In:      "header",
		EnvVars: []string{"COOKIEBEARER_TOKEN"},
	}
	bearerDir := filepath.Join(t.TempDir(), "cookiebearer-pp-cli")
	require.NoError(t, New(bearerSpec, bearerDir).Generate())
	bearerClient := readGeneratedFile(t, bearerDir, "internal", "client", "client.go")
	assert.Contains(t, bearerClient, `req.Header.Set("Authorization", authHeader)`,
		"cookie-typed auth with a real Authorization header must attach it on the live wire")
	requireGeneratedCompiles(t, bearerDir)

	// Genuine cookie auth (header "Cookie", cookie list): the jar is the sole
	// source of outbound cookies; the live wire must NOT set a header here.
	cookieSpec := minimalSpec("genuinecookie")
	cookieSpec.BaseURL = "https://www.example.com"
	cookieSpec.Auth = spec.AuthConfig{
		Type:         "cookie",
		Header:       "Cookie",
		In:           "cookie",
		CookieDomain: ".example.com",
		Cookies:      []string{"session_id"},
		EnvVars:      []string{"GENUINECOOKIE_COOKIES"},
	}
	cookieDir := filepath.Join(t.TempDir(), "genuinecookie-pp-cli")
	require.NoError(t, New(cookieSpec, cookieDir).Generate())
	cookieClient := readGeneratedFile(t, cookieDir, "internal", "client", "client.go")
	assert.NotContains(t, cookieClient, `req.Header.Set("Cookie", authHeader)`,
		"genuine cookie auth must rely on the jar, not set a Cookie header on the wire")
	assert.NotContains(t, cookieClient, `req.AddCookie(&http.Cookie{Name: "Cookie"`,
		"genuine cookie auth with in:cookie/header Cookie must not treat Cookie as a cookie name")
	assert.NotContains(t, cookieClient, `"  Cookie: %s=%s\n", "Cookie"`,
		"genuine cookie auth dry-run must not preview the Cookie header name as a cookie name")
	assert.Contains(t, cookieClient, "the cookie jar is the sole source of outbound",
		"genuine cookie auth should keep the jar-only comment block")
	requireGeneratedCompiles(t, cookieDir)
}

// TestGenerateCookieAuthDerivesCookieDomainFromBaseURL verifies that a
// cookie-auth spec that omits cookie_domain still emits a concrete cookie
// domain derived from base_url, rather than the empty string that left
// `auth login --chrome` reading cookies for "" (so the extraction backend
// returned none). NormalizeCookieDomain runs in Validate, which Generate
// invokes, so the derived ".example.com" reaches the auth_browser template.
func TestGenerateCookieAuthDerivesCookieDomainFromBaseURL(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("cookiedomainderive")
	apiSpec.BaseURL = "https://www.example.com"
	apiSpec.Auth = spec.AuthConfig{
		Type:    "cookie",
		Header:  "Cookie",
		In:      "cookie",
		Cookies: []string{"session"},
		EnvVars: []string{"COOKIEDOMAINDERIVE_COOKIES"},
		// CookieDomain intentionally left empty — the generator must derive it.
	}

	// The generation pipeline validates before generating (see root.go); that
	// is where NormalizeCookieDomain derives the domain. Mirror that order.
	require.NoError(t, apiSpec.Validate())
	require.Equal(t, ".example.com", apiSpec.Auth.CookieDomain,
		"Validate should derive the cookie domain from base_url")

	outputDir := filepath.Join(t.TempDir(), "cookiedomainderive-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	authGo := readGeneratedFile(t, outputDir, "internal", "cli", "auth.go")
	// The auth_browser template's cookie-capture path binds the target domain
	// from {{.Auth.CookieDomain}}; before the fix this rendered `domain := ""`.
	assert.Contains(t, authGo, `domain := ".example.com"`,
		"cookie-auth CLI without explicit cookie_domain should derive it from base_url")

	requireGeneratedCompiles(t, outputDir)
}

// TestGenerateNoAuthPersistedQueryOmitsSetToken verifies that the
// auth_browser template does NOT emit set-token when
// Auth.Type == "none" + a graphql_persisted_query hint routes the spec
// through auth_browser purely for the query-refresh flow. Saving a token
// has no meaning when there are no credentials to save.
func TestGenerateNoAuthPersistedQueryOmitsSetToken(t *testing.T) {
	t.Parallel()

	// auth.Type "none" alone wouldn't route to auth_browser, so the
	// generator's persisted-query traffic-analysis hint pulls it into the
	// browser-aware template purely for the query-refresh flow.
	apiSpec := minimalSpec("noauthpq")
	apiSpec.BaseURL = "https://api.example.com"
	apiSpec.Auth = spec.AuthConfig{Type: "none"}

	outputDir := filepath.Join(t.TempDir(), "noauthpq-pp-cli")
	gen := New(apiSpec, outputDir)
	gen.TrafficAnalysis = &browsersniff.TrafficAnalysis{GenerationHints: []string{"graphql_persisted_query"}}
	require.NoError(t, gen.Generate())

	authGo := readGeneratedFile(t, outputDir, "internal", "cli", "auth.go")
	helpersGo := readGeneratedFile(t, outputDir, "internal", "cli", "helpers.go")
	assert.NotContains(t, helpersGo, "func readSecretFromStdin(",
		"auth.type=none persisted-query refresh does not read a stdin secret")
	assert.NotContains(t, authGo, "newAuthSetTokenCmd",
		"auth.type=none should not emit a set-token subcommand")
	assert.NotContains(t, authGo, "cliutil.LooksLikeJWT",
		"auth.type=none should not reference the JWT-shape helper")
	assert.Contains(t, authGo, "cliutil.StateDir",
		"auth.type=none persisted-query refresh still uses cliutil for the state-dir registry path")
}

func TestGenerateCookieHTMLDefaultsBrowserChromeTransport(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("cookiehtml")
	apiSpec.BaseURL = "https://www.example.com"
	apiSpec.Auth = spec.AuthConfig{
		Type:         "cookie",
		Header:       "Cookie",
		In:           "cookie",
		CookieDomain: ".example.com",
		EnvVars:      []string{"COOKIEHTML_COOKIES"},
	}
	apiSpec.Resources = map[string]spec.Resource{
		"diary": {
			Description: "Read diary pages",
			Endpoints: map[string]spec.Endpoint{
				"get_day": {
					Method:         "GET",
					Path:           "/food/diary",
					Description:    "Read a diary page",
					ResponseFormat: spec.ResponseFormatHTML,
					HTMLExtract: &spec.HTMLExtract{
						Mode: spec.HTMLExtractModePage,
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "cookiehtml-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	gomod := readGeneratedFile(t, outputDir, "go.mod")
	assert.Contains(t, gomod, "github.com/refraction-networking/utls")
	assert.NotContains(t, gomod, "github.com/enetx/")

	chromeGo := readGeneratedFile(t, outputDir, "internal", "client", "chrome.go")
	assert.Contains(t, chromeGo, "chromeHeaderTripper{")
	clientGo := readGeneratedFile(t, outputDir, "internal", "client", "client.go")
	assert.NotContains(t, clientGo, `req.Header.Set("User-Agent", "cookiehtml-pp-cli/0.1.0")`)

	requireGeneratedCompiles(t, outputDir)
}

func TestGenerateHTMLExtractionEndpoint(t *testing.T) {
	shiftJISHTML, err := japanese.ShiftJIS.NewEncoder().String(`<html><body><a href="/products/tokyo">東京</a></body></html>`)
	require.NoError(t, err)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/docs/page":
			_, _ = w.Write([]byte(`<html><head><title>Docs</title></head><body><a href="child">Child page</a></body></html>`))
		case "/makers":
			// Lazy-load fixture: anchor's <img> has a placeholder src + real
			// data-src (Pinterest/NYT Cooking pattern). firstImageSrc must
			// prefer data-src over src.
			_, _ = w.Write([]byte(`<html><head><title>Makers</title></head><body><a href="/@alice"><img src="data:image/gif;base64,placeholder" data-src="/img/alice-real.jpg" alt="Alice">Alice</a><a href="/@bob"><img srcset="/img/bob-1x.jpg 1x, /img/bob-2x.jpg 2x" alt="Bob">Bob</a></body></html>`))
		case "/latin1":
			w.Header().Set("Content-Type", "text/html; charset=ISO-8859-1")
			_, _ = w.Write([]byte("<html><body><a href=\"/products/cafe\">Caf\xe9</a></body></html>"))
		case "/shift-jis":
			w.Header().Set("Content-Type", "text/html; charset=Shift_JIS")
			_, _ = w.Write([]byte(shiftJISHTML))
		default:
			// Anchor 1 wraps its image in <noscript> (Dotdash/Meredith pattern).
			// nodeTextSuppressing must skip the noscript subtree so "<img src=...>"
			// markup does not leak into the link's name field. firstImageSrc must
			// also skip the noscript image and look for a rendered <img> instead --
			// here SpeakON has both: a noscript fallback AND a rendered img after.
			// Anchor 2 has only a rendered <img> (no noscript fallback).
			_, _ = w.Write([]byte(`<html>
			<head><title>Product Hunt</title><meta name="description" content="New products"></head>
			<body>
				<a href="/products/speakon"><noscript><img src="/img/speakon-fallback.jpg" alt="SpeakON"></noscript><img src="/img/speakon.jpg" alt="SpeakON">1. SpeakON</a>
				<a href="/products/instant-db"><img src="/img/instant-db.jpg" alt="InstantDB">2. InstantDB</a>
				<a href="/about">About</a>
			</body>
		</html>`))
		}
	}))
	t.Cleanup(server.Close)

	apiSpec := &spec.APISpec{
		Name:    "webhtml",
		Version: "0.1.0",
		BaseURL: server.URL,
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/webhtml-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"posts": {
				Description: "Browse posts",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:         "GET",
						Path:           "/",
						Description:    "List posts from HTML",
						ResponseFormat: spec.ResponseFormatHTML,
						HTMLExtract: &spec.HTMLExtract{
							Mode:         spec.HTMLExtractModeLinks,
							LinkPrefixes: []string{"/products"},
							Limit:        10,
						},
						Response: spec.ResponseDef{Type: "array", Item: "html_link"},
					},
				},
			},
			"docs": {
				Description: "Browse docs",
				Endpoints: map[string]spec.Endpoint{
					"page": {
						Method:         "GET",
						Path:           "/docs/page",
						Description:    "Fetch docs page links",
						ResponseFormat: spec.ResponseFormatHTML,
						HTMLExtract: &spec.HTMLExtract{
							Mode:         spec.HTMLExtractModeLinks,
							LinkPrefixes: []string{"/docs"},
							Limit:        10,
						},
						Response: spec.ResponseDef{Type: "array", Item: "html_link"},
					},
				},
			},
			"makers": {
				Description: "Browse makers",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:         "GET",
						Path:           "/makers",
						Description:    "Fetch maker links",
						ResponseFormat: spec.ResponseFormatHTML,
						HTMLExtract: &spec.HTMLExtract{
							Mode:         spec.HTMLExtractModeLinks,
							LinkPrefixes: []string{"/@"},
							Limit:        10,
						},
						Response: spec.ResponseDef{Type: "array", Item: "html_link"},
					},
				},
			},
			"latin": {
				Description: "Browse Latin-1 pages",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:         "GET",
						Path:           "/latin1",
						Description:    "Fetch Latin-1 links",
						ResponseFormat: spec.ResponseFormatHTML,
						HTMLExtract: &spec.HTMLExtract{
							Mode:         spec.HTMLExtractModeLinks,
							LinkPrefixes: []string{"/products"},
							Limit:        10,
						},
						Response: spec.ResponseDef{Type: "array", Item: "html_link"},
					},
				},
			},
			"shiftjis": {
				Description: "Browse Shift-JIS pages",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:         "GET",
						Path:           "/shift-jis",
						Description:    "Fetch Shift-JIS links",
						ResponseFormat: spec.ResponseFormatHTML,
						HTMLExtract: &spec.HTMLExtract{
							Mode:         spec.HTMLExtractModeLinks,
							LinkPrefixes: []string{"/products"},
							Limit:        10,
						},
						Response: spec.ResponseDef{Type: "array", Item: "html_link"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "webhtml-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	require.FileExists(t, filepath.Join(outputDir, "internal", "cli", "html_extract.go"))
	gomod, err := os.ReadFile(filepath.Join(outputDir, "go.mod"))
	require.NoError(t, err)
	assert.Contains(t, string(gomod), "golang.org/x/net "+safeXNetVersion)

	runGoCommand(t, outputDir, "mod", "tidy")
	binaryPath := filepath.Join(outputDir, "webhtml-pp-cli")
	runGoCommand(t, outputDir, "build", "-o", binaryPath, "./cmd/webhtml-pp-cli")

	cmd := exec.Command(binaryPath, "posts", "--json")
	cmd.Env = append(os.Environ(), "WEBHTML_BASE_URL="+server.URL)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))

	var envelope struct {
		Results []map[string]any `json:"results"`
	}
	require.NoError(t, json.Unmarshal(out, &envelope), string(out))
	links := envelope.Results
	require.Len(t, links, 2)
	assert.Equal(t, "SpeakON", links[0]["name"])
	assert.Equal(t, "speakon", links[0]["slug"])
	assert.Equal(t, float64(1), links[0]["rank"])
	// noscript suppression: the anchor wrapped its fallback <img> in <noscript>,
	// which the HTML5 spec parses as raw text. nodeTextSuppressing must skip
	// the noscript subtree so the link name does not leak "<img src=..." markup.
	assert.NotContains(t, links[0]["name"], "<img", "noscript-wrapped <img> markup must not leak into the link name")
	assert.NotContains(t, links[0]["text"], "<img", "noscript-wrapped <img> markup must not leak into the link text")
	// Image extraction: firstImageSrc walks the same suppression-aware tree
	// and surfaces the first non-suppressed <img src>. The rendered image
	// should win over the noscript fallback when both are present.
	assert.Contains(t, links[0]["image"], "speakon.jpg", "expected rendered img URL, got %v", links[0]["image"])
	assert.NotContains(t, links[0]["image"], "speakon-fallback.jpg", "noscript fallback must not be selected when a rendered image exists")
	// Anchor without noscript still produces a clean image URL.
	assert.Contains(t, links[1]["image"], "instant-db.jpg")

	cmd = exec.Command(binaryPath, "posts", "--dry-run", "--json")
	cmd.Env = append(os.Environ(), "WEBHTML_BASE_URL="+server.URL)
	out, err = cmd.Output()
	require.NoError(t, err, string(out))
	var dryRun map[string]any
	require.NoError(t, json.Unmarshal(out, &dryRun), string(out))
	if dryRun["dry_run"] != true {
		results, _ := dryRun["results"].(map[string]any)
		assert.Equal(t, true, results["dry_run"])
	}

	cmd = exec.Command(binaryPath, "docs", "--json")
	cmd.Env = append(os.Environ(), "WEBHTML_BASE_URL="+server.URL)
	out, err = cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	require.NoError(t, json.Unmarshal(out, &envelope), string(out))
	require.Len(t, envelope.Results, 1)
	assert.Equal(t, server.URL+"/docs/child", envelope.Results[0]["url"])

	cmd = exec.Command(binaryPath, "makers", "--json")
	cmd.Env = append(os.Environ(), "WEBHTML_BASE_URL="+server.URL)
	out, err = cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	require.NoError(t, json.Unmarshal(out, &envelope), string(out))
	require.Len(t, envelope.Results, 2)
	assert.Equal(t, server.URL+"/@alice", envelope.Results[0]["url"])
	assert.Equal(t, "alice", envelope.Results[0]["slug"])
	// Lazy-load priority: data-src wins over a placeholder src. The fixture
	// embeds a base64 1x1 gif in src and the real URL in data-src. The result
	// must be the data-src URL, NOT the placeholder.
	assert.Contains(t, envelope.Results[0]["image"], "alice-real.jpg",
		"data-src should win over a placeholder src; got %v", envelope.Results[0]["image"])
	assert.NotContains(t, envelope.Results[0]["image"], "data:image/gif",
		"placeholder src should not be selected when data-src is present")
	// srcset fallback: when src and data-src are absent, the first srcset URL
	// is taken. The fixture has only `srcset="/img/bob-1x.jpg 1x, ..."`, so
	// firstSrcsetURL should extract the 1x URL.
	assert.Equal(t, server.URL+"/@bob", envelope.Results[1]["url"])
	assert.Contains(t, envelope.Results[1]["image"], "bob-1x.jpg",
		"first srcset URL should be selected when src is absent; got %v", envelope.Results[1]["image"])

	cmd = exec.Command(binaryPath, "latin", "--json")
	cmd.Env = append(os.Environ(), "WEBHTML_BASE_URL="+server.URL)
	out, err = cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	require.NoError(t, json.Unmarshal(out, &envelope), string(out))
	require.Len(t, envelope.Results, 1)
	assert.Equal(t, "Caf\u00e9", envelope.Results[0]["name"])

	shiftJISEnv := append(os.Environ(), "WEBHTML_BASE_URL="+server.URL, "HOME="+t.TempDir())
	cmd = exec.Command(binaryPath, "shiftjis", "--json")
	cmd.Env = shiftJISEnv
	out, err = cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	require.NoError(t, json.Unmarshal(out, &envelope), string(out))
	require.Len(t, envelope.Results, 1)
	assert.Equal(t, "東京", envelope.Results[0]["name"])

	server.Close()
	cmd = exec.Command(binaryPath, "shiftjis", "--json")
	cmd.Env = shiftJISEnv
	out, err = cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	require.NoError(t, json.Unmarshal(out, &envelope), string(out))
	require.Len(t, envelope.Results, 1)
	assert.Equal(t, "東京", envelope.Results[0]["name"], "cached HTML responses must preserve the HTTP charset hint")
}

func TestGeneratedSyncHonorsHTMLExtraction(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "htmlsync",
		Version: "0.1.0",
		BaseURL: "https://example.test",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/htmlsync-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"pages": {
				Description: "HTML pages",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:         "GET",
						Path:           "/pages",
						Description:    "List pages from HTML",
						ResponseFormat: spec.ResponseFormatHTML,
						HTMLExtract: &spec.HTMLExtract{
							Mode:         spec.HTMLExtractModeLinks,
							LinkPrefixes: []string{"/pages"},
							Limit:        10,
						},
						Response: spec.ResponseDef{Type: "array", Item: "html_link"},
					},
				},
			},
			"json_pages": {
				Description: "JSON pages",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/json-pages",
						Description: "List pages from JSON",
						Response:    spec.ResponseDef{Type: "array", Item: "object"},
					},
				},
			},
			"channels": {
				Description: "Channel records",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/channels",
						Description: "List channels",
						Response:    spec.ResponseDef{Type: "array", Item: "object"},
						Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					},
				},
			},
			"messages": {
				Description: "HTML messages",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:         "GET",
						Path:           "/channels/{channelId}/messages",
						Description:    "List messages from HTML",
						ResponseFormat: spec.ResponseFormatHTML,
						Params:         []spec.Param{{Name: "channelId", Type: "string", Required: true, PathParam: true}},
						Pagination:     &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
						HTMLExtract: &spec.HTMLExtract{
							Mode:           spec.HTMLExtractModeEmbeddedJSON,
							ScriptSelector: "script#MESSAGES_DATA",
							JSONPath:       "items",
						},
						Response: spec.ResponseDef{Type: "array", Item: "object"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, gen.Generate())

	syncSrc := readGeneratedFile(t, outputDir, "internal", "cli", "sync.go")
	assert.Contains(t, syncSrc, "syncHTMLExtractionOptions",
		"sync.go must route HTML sync responses through extractHTMLResponse before extractPageItems")
	assert.Contains(t, syncSrc, `case "pages":`,
		"HTML extraction options must be emitted for the HTML sync resource")
	assert.Contains(t, syncSrc, `case "channels.messages":`,
		"dependent HTML extraction options must be keyed by parent and child resource")
	assert.NotContains(t, syncSrc, `case "json_pages":`,
		"JSON sync resources must not get HTML extraction options")

	inlineTest := `package cli

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"` + naming.CLI(apiSpec.Name) + `/internal/store"
)

type htmlSyncClient struct{}

func (htmlSyncClient) Get(ctx context.Context, path string, params map[string]string) (json.RawMessage, error) {
	return json.RawMessage(` + "`" + `<html><body><a href="/pages/alpha">Alpha</a><a href="/pages/beta">Beta</a><a href="/other">Other</a></body></html>` + "`" + `), nil
}

func (htmlSyncClient) RequestBaseURL() string {
	return "https://example.test"
}

func (htmlSyncClient) LastContentType() string {
	return "text/html; charset=utf-8"
}

func (htmlSyncClient) RateLimit() float64 {
	return 0
}

type dependentHTMLSyncClient struct{}

func (dependentHTMLSyncClient) Get(ctx context.Context, path string, params map[string]string) (json.RawMessage, error) {
	if strings.Contains(path, "/bad/messages") {
		return json.RawMessage(` + "`" + `<html><body>missing embedded JSON</body></html>` + "`" + `), nil
	}
	return json.RawMessage(` + "`" + `<html><body><script id="MESSAGES_DATA" type="application/json">{"items":[{"id":"msg-good","text":"ok"}]}</script></body></html>` + "`" + `), nil
}

func (dependentHTMLSyncClient) RequestBaseURL() string {
	return "https://example.test"
}

func (dependentHTMLSyncClient) LastContentType() string {
	return "text/html; charset=utf-8"
}

func (dependentHTMLSyncClient) RateLimit() float64 {
	return 0
}

func TestSyncResourceExtractsHTMLLinks(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()

	res := syncResource(context.Background(), htmlSyncClient{}, db, "pages", "", false, 1, false, false, nil, nil)
	if res.Err != nil {
		t.Fatalf("syncResource error: %v", res.Err)
	}
	if res.Count != 2 {
		t.Fatalf("synced count = %d, want 2", res.Count)
	}

	rows, err := db.List("pages", 10)
	if err != nil {
		t.Fatalf("list pages: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("stored rows = %d, want 2", len(rows))
	}
	body := string(rows[0]) + "\n" + string(rows[1])
	if !strings.Contains(body, "\"slug\":\"alpha\"") || !strings.Contains(body, "\"slug\":\"beta\"") {
		t.Fatalf("stored rows did not include extracted HTML links: %s", body)
	}
}

func TestSyncDependentResourceContinuesAfterHTMLExtractionError(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()

	if err := db.Upsert("channels", "bad", []byte(` + "`" + `{"id":"bad"}` + "`" + `)); err != nil {
		t.Fatalf("insert bad parent: %v", err)
	}
	if err := db.Upsert("channels", "good", []byte(` + "`" + `{"id":"good"}` + "`" + `)); err != nil {
		t.Fatalf("insert good parent: %v", err)
	}

	res := syncDependentResource(
		context.Background(),
		dependentHTMLSyncClient{},
		db,
		dependentResourceDef{Name: "messages", ParentTable: "channels", ParentIDParam: "channelId", PathTemplate: "/channels/{channelId}/messages"},
		"", false, 1, false, false, nil, nil, 1,
	)
	if res.Err != nil {
		t.Fatalf("syncDependentResource error: %v", res.Err)
	}
	if res.Count != 1 {
		t.Fatalf("synced count = %d, want 1", res.Count)
	}

	rows, err := db.List("messages", 10)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("stored rows = %d, want 1", len(rows))
	}
	body := string(rows[0])
	if !strings.Contains(body, "\"id\":\"msg-good\"") || !strings.Contains(body, "\"channels_id\":\"good\"") {
		t.Fatalf("stored rows did not include the successful parent message with its parent FK: %s", body)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "sync_html_extract_test.go"), []byte(inlineTest), 0o644))

	runGoCommandRequired(t, outputDir, "mod", "tidy")
	runGoCommandRequired(t, outputDir, "test", "-run", "TestSync(ResourceExtractsHTMLLinks|DependentResourceContinuesAfterHTMLExtractionError)", "./internal/cli")
}

// TestGenerateHTMLExtractionEmbeddedJSONMode exercises the embedded-json mode
// against an SSR-React-style page where serialized state is embedded in a
// known script tag. This matches the Food52 retro motivation: extracting
// `__NEXT_DATA__` JSON and walking a dot-notation path into props.pageProps.
func TestGenerateHTMLExtractionEmbeddedJSONMode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/recipes":
			// Canonical Next.js __NEXT_DATA__ shape: serialized page state
			// embedded in a script tag with id="__NEXT_DATA__".
			_, _ = w.Write([]byte(`<html><head><title>Recipes</title></head><body>
				<div id="__next">rendered</div>
				<script id="__NEXT_DATA__" type="application/json">{"props":{"pageProps":{"recipes":[{"id":1,"name":"Pasta"},{"id":2,"name":"Soup"}]}},"page":"/recipes"}</script>
			</body></html>`))
		case "/articles":
			// Custom selector + empty json_path returns the entire parsed JSON.
			_, _ = w.Write([]byte(`<html><body>
				<script id="ARTICLE_DATA" type="application/json">{"items":[{"slug":"a"},{"slug":"b"}]}</script>
			</body></html>`))
		case "/jsonld":
			// JSON-LD structured data uses an attribute selector emitted by
			// browser sniffing for schema.org SSR pages.
			_, _ = w.Write([]byte(`<html><body>
				<script type="application/ld+json">{"@type":"Restaurant","name":"El Farolito","servesCuisine":["Tacos","Mexicana"]}</script>
			</body></html>`))
		case "/state-view":
			// Some SSR pages expose state in a classed script tag.
			_, _ = w.Write([]byte(`<html><body>
				<script class="state-view" type="application/json">{"items":[{"slug":"state-a"}]}</script>
			</body></html>`))
		case "/missing":
			// No matching script tag — should produce an extractor error.
			_, _ = w.Write([]byte(`<html><body><p>nothing here</p></body></html>`))
		}
	}))
	t.Cleanup(server.Close)

	apiSpec := &spec.APISpec{
		Name:    "embeddedjson",
		Version: "0.1.0",
		BaseURL: server.URL,
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/embeddedjson-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"recipes": {
				Description: "Browse recipes",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:         "GET",
						Path:           "/recipes",
						Description:    "List recipes",
						ResponseFormat: spec.ResponseFormatHTML,
						HTMLExtract: &spec.HTMLExtract{
							Mode:     spec.HTMLExtractModeEmbeddedJSON,
							JSONPath: "props.pageProps.recipes",
						},
						Response: spec.ResponseDef{Type: "array", Item: "object"},
					},
				},
			},
			"articles": {
				Description: "Browse articles",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:         "GET",
						Path:           "/articles",
						Description:    "List articles via custom selector",
						ResponseFormat: spec.ResponseFormatHTML,
						HTMLExtract: &spec.HTMLExtract{
							Mode:           spec.HTMLExtractModeEmbeddedJSON,
							ScriptSelector: "script#ARTICLE_DATA",
						},
						Response: spec.ResponseDef{Type: "object"},
					},
				},
			},
			"jsonld": {
				Description: "Read schema.org JSON-LD",
				Endpoints: map[string]spec.Endpoint{
					"show": {
						Method:         "GET",
						Path:           "/jsonld",
						Description:    "Read structured data",
						ResponseFormat: spec.ResponseFormatHTML,
						HTMLExtract: &spec.HTMLExtract{
							Mode:           spec.HTMLExtractModeEmbeddedJSON,
							ScriptSelector: `script[type="application/ld+json"]`,
						},
						Response: spec.ResponseDef{Type: "object"},
					},
				},
			},
			"stateview": {
				Description: "Read classed state view JSON",
				Endpoints: map[string]spec.Endpoint{
					"show": {
						Method:         "GET",
						Path:           "/state-view",
						Description:    "Read state view data",
						ResponseFormat: spec.ResponseFormatHTML,
						HTMLExtract: &spec.HTMLExtract{
							Mode:           spec.HTMLExtractModeEmbeddedJSON,
							ScriptSelector: "script.state-view",
						},
						Response: spec.ResponseDef{Type: "object"},
					},
				},
			},
			"badattr": {
				Description: "Reject unsupported attribute selectors",
				Endpoints: map[string]spec.Endpoint{
					"show": {
						Method:         "GET",
						Path:           "/jsonld",
						Description:    "Read structured data with an invalid selector",
						ResponseFormat: spec.ResponseFormatHTML,
						HTMLExtract: &spec.HTMLExtract{
							Mode:           spec.HTMLExtractModeEmbeddedJSON,
							ScriptSelector: "script[async]",
						},
						Response: spec.ResponseDef{Type: "object"},
					},
				},
			},
			"missing": {
				Description: "Missing script tag",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:         "GET",
						Path:           "/missing",
						Description:    "Page with no embedded JSON",
						ResponseFormat: spec.ResponseFormatHTML,
						HTMLExtract: &spec.HTMLExtract{
							Mode:     spec.HTMLExtractModeEmbeddedJSON,
							JSONPath: "anything",
						},
						Response: spec.ResponseDef{Type: "object"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "embeddedjson-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())
	require.FileExists(t, filepath.Join(outputDir, "internal", "cli", "html_extract.go"))

	runGoCommand(t, outputDir, "mod", "tidy")
	binaryPath := filepath.Join(outputDir, "embeddedjson-pp-cli")
	runGoCommand(t, outputDir, "build", "-o", binaryPath, "./cmd/embeddedjson-pp-cli")

	// Default selector + dot-notation path: returns the recipes array.
	cmd := exec.Command(binaryPath, "recipes", "--json")
	cmd.Env = append(os.Environ(), "EMBEDDEDJSON_BASE_URL="+server.URL)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	var recipesEnv struct {
		Results []map[string]any `json:"results"`
	}
	require.NoError(t, json.Unmarshal(out, &recipesEnv), string(out))
	require.Len(t, recipesEnv.Results, 2)
	assert.Equal(t, "Pasta", recipesEnv.Results[0]["name"])
	assert.Equal(t, "Soup", recipesEnv.Results[1]["name"])

	// Custom selector + empty json_path: returns the whole parsed JSON.
	// The extracted shape `{"items":[...]}` is a single-key wrapper that
	// wrapWithProvenance unwraps, so the envelope's `results` is the
	// inner array — consistent .results[] shape across APIs.
	cmd = exec.Command(binaryPath, "articles", "--json")
	cmd.Env = append(os.Environ(), "EMBEDDEDJSON_BASE_URL="+server.URL)
	out, err = cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	var articleEnv struct {
		Results []map[string]any `json:"results"`
	}
	require.NoError(t, json.Unmarshal(out, &articleEnv), string(out))
	require.Len(t, articleEnv.Results, 2)
	assert.Equal(t, "a", articleEnv.Results[0]["slug"])
	assert.Equal(t, "b", articleEnv.Results[1]["slug"])

	// Attribute selector: returns schema.org JSON-LD blocks such as restaurants,
	// products, and recipes.
	cmd = exec.Command(binaryPath, "jsonld", "--json")
	cmd.Env = append(os.Environ(), "EMBEDDEDJSON_BASE_URL="+server.URL)
	out, err = cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	var jsonLDEnv struct {
		Results map[string]any `json:"results"`
	}
	require.NoError(t, json.Unmarshal(out, &jsonLDEnv), string(out))
	assert.Equal(t, "Restaurant", jsonLDEnv.Results["@type"])
	assert.Equal(t, "El Farolito", jsonLDEnv.Results["name"])

	// Class selector: returns state blobs emitted as classed script tags.
	cmd = exec.Command(binaryPath, "stateview", "--json")
	cmd.Env = append(os.Environ(), "EMBEDDEDJSON_BASE_URL="+server.URL)
	out, err = cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	var stateViewEnv struct {
		Results []map[string]any `json:"results"`
	}
	require.NoError(t, json.Unmarshal(out, &stateViewEnv), string(out))
	require.Len(t, stateViewEnv.Results, 1)
	assert.Equal(t, "state-a", stateViewEnv.Results[0]["slug"])

	// Unsupported attribute-existence selectors should fail explicitly instead
	// of silently degrading to a broad tag-only match.
	cmd = exec.Command(binaryPath, "badattr", "--json")
	cmd.Env = append(os.Environ(), "EMBEDDEDJSON_BASE_URL="+server.URL)
	out, err = cmd.CombinedOutput()
	require.Error(t, err, string(out))
	assert.Contains(t, string(out), "embedded-json: invalid selector")
	assert.Contains(t, string(out), `tag[attr="value"]`)

	// Missing script tag: extractor reports an actionable error rather
	// than silently returning empty data.
	cmd = exec.Command(binaryPath, "missing", "--json")
	cmd.Env = append(os.Environ(), "EMBEDDEDJSON_BASE_URL="+server.URL)
	out, err = cmd.CombinedOutput()
	require.Error(t, err, string(out))
	assert.Contains(t, string(out), "embedded-json")
}

// TestGenerateHTMLExtractionPerModeGating asserts that html_extract.go is
// emitted with only the helpers that match the mode(s) the spec actually
// uses. A spec that declares only mode: embedded-json must NOT emit the
// page-mode DOM walkers (htmlExtractedPage, applyMeta, htmlLink, etc.);
// a spec that declares only mode: page must NOT emit the embedded-json
// walker (extractEmbeddedJSON, walkJSONDotPath); a mixed spec emits both.
// This is the core U6 retro contract: per-mode gating eliminates the
// dead-helper count in the printed CLI.
func TestGenerateHTMLExtractionPerModeGating(t *testing.T) {
	t.Parallel()

	specWithMode := func(name, mode string) *spec.APISpec {
		s := &spec.APISpec{
			Name:    name,
			Version: "0.1.0",
			BaseURL: "https://example.com",
			Auth:    spec.AuthConfig{Type: "none"},
			Config: spec.ConfigSpec{
				Format: "toml",
				Path:   "~/.config/" + name + "-pp-cli/config.toml",
			},
			Resources: map[string]spec.Resource{
				"posts": {
					Description: "Browse posts",
					Endpoints: map[string]spec.Endpoint{
						"list": {
							Method:         "GET",
							Path:           "/",
							Description:    "List posts",
							ResponseFormat: spec.ResponseFormatHTML,
							HTMLExtract: &spec.HTMLExtract{
								Mode:     mode,
								JSONPath: "props.pageProps.posts",
							},
							Response: spec.ResponseDef{Type: "array", Item: "object"},
						},
					},
				},
			},
		}
		return s
	}

	read := func(t *testing.T, dir string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, "internal", "cli", "html_extract.go"))
		require.NoError(t, err)
		return string(data)
	}

	// Helpers are matched by their declaration line ("func name(" or
	// "type name") so a substring mention inside a comment doesn't
	// cause a false positive — the dispatcher's comment legitimately
	// names the page-mode walker even when the page-mode branch is
	// gated out.
	hasFunc := func(body, name string) bool {
		return strings.Contains(body, "func "+name+"(")
	}
	hasType := func(body, name string) bool {
		return strings.Contains(body, "type "+name+" ")
	}

	t.Run("embedded-json-only omits page+links helpers", func(t *testing.T) {
		t.Parallel()

		dir := filepath.Join(t.TempDir(), "ejonly-pp-cli")
		require.NoError(t, New(specWithMode("ejonly", spec.HTMLExtractModeEmbeddedJSON), dir).Generate())
		body := read(t, dir)
		// embedded-json branch present
		assert.True(t, hasFunc(body, "extractEmbeddedJSON"))
		assert.True(t, hasFunc(body, "walkJSONDotPath"))
		// page+links branch absent
		assert.False(t, hasFunc(body, "extractHTMLPageOrLinks"))
		assert.False(t, hasType(body, "htmlExtractedPage"))
		assert.False(t, hasFunc(body, "applyMeta"))
		assert.False(t, hasFunc(body, "extractHTMLLink"))
		assert.False(t, hasFunc(body, "looksLikeHTMLChallenge"))
		assert.False(t, hasFunc(body, "nodeTextSuppressing"))
		assert.False(t, hasFunc(body, "firstImageSrc"))
		assert.False(t, hasFunc(body, "cleanHTMLText"))
		// Imports that only the page+links branch needs are not emitted
		assert.NotContains(t, body, `"regexp"`)
		assert.NotContains(t, body, `"strconv"`)
		assert.NotContains(t, body, `stdhtml "html"`)
		// Must still build cleanly even with helpers gated out
		runGoCommand(t, dir, "mod", "tidy")
		runGoCommand(t, dir, "build", "./...")
	})

	t.Run("page-only omits embedded-json helpers", func(t *testing.T) {
		t.Parallel()

		dir := filepath.Join(t.TempDir(), "pageonly-pp-cli")
		require.NoError(t, New(specWithMode("pageonly", spec.HTMLExtractModePage), dir).Generate())
		body := read(t, dir)
		// page branch present
		assert.True(t, hasFunc(body, "extractHTMLPageOrLinks"))
		assert.True(t, hasType(body, "htmlExtractedPage"))
		assert.True(t, hasFunc(body, "applyMeta"))
		// embedded-json branch absent
		assert.False(t, hasFunc(body, "extractEmbeddedJSON"))
		assert.False(t, hasFunc(body, "walkJSONDotPath"))
		assert.False(t, hasFunc(body, "parseSimpleSelector"))
		assert.False(t, hasFunc(body, "findScriptByTagAndID"))
		// Must still build cleanly
		runGoCommand(t, dir, "mod", "tidy")
		runGoCommand(t, dir, "build", "./...")
	})

	t.Run("mixed modes emit both branches", func(t *testing.T) {
		t.Parallel()

		// One endpoint per mode in the same spec.
		mixedSpec := &spec.APISpec{
			Name:    "mixed",
			Version: "0.1.0",
			BaseURL: "https://example.com",
			Auth:    spec.AuthConfig{Type: "none"},
			Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/mixed-pp-cli/config.toml"},
			Resources: map[string]spec.Resource{
				"posts": {
					Description: "Posts",
					Endpoints: map[string]spec.Endpoint{
						"list": {
							Method: "GET", Path: "/", Description: "List",
							ResponseFormat: spec.ResponseFormatHTML,
							HTMLExtract:    &spec.HTMLExtract{Mode: spec.HTMLExtractModePage},
							Response:       spec.ResponseDef{Type: "object"},
						},
					},
				},
				"data": {
					Description: "Embedded",
					Endpoints: map[string]spec.Endpoint{
						"list": {
							Method: "GET", Path: "/data", Description: "List from embedded JSON",
							ResponseFormat: spec.ResponseFormatHTML,
							HTMLExtract: &spec.HTMLExtract{
								Mode:     spec.HTMLExtractModeEmbeddedJSON,
								JSONPath: "props.pageProps.data",
							},
							Response: spec.ResponseDef{Type: "object"},
						},
					},
				},
			},
		}
		dir := filepath.Join(t.TempDir(), "mixed-pp-cli")
		require.NoError(t, New(mixedSpec, dir).Generate())
		body := read(t, dir)
		assert.Contains(t, body, "extractHTMLPageOrLinks")
		assert.Contains(t, body, "extractEmbeddedJSON")
		runGoCommand(t, dir, "mod", "tidy")
		runGoCommand(t, dir, "build", "./...")
	})

	t.Run("table-only emits span-aware helpers and omits embedded-json", func(t *testing.T) {
		t.Parallel()

		dir := filepath.Join(t.TempDir(), "tableonly-pp-cli")
		require.NoError(t, New(specWithMode("tableonly", spec.HTMLExtractModeTable), dir).Generate())
		body := read(t, dir)
		assert.True(t, hasFunc(body, "extractHTMLTable"))
		assert.True(t, hasFunc(body, "expandHTMLTableHeaderKeys"))
		assert.True(t, hasFunc(body, "htmlSpanAttr"))
		assert.Contains(t, body, "colspan")
		assert.Contains(t, body, "rowspan")
		assert.False(t, hasFunc(body, "extractEmbeddedJSON"))
		assert.False(t, hasFunc(body, "extractHTMLPageOrLinks"))
		runGoCommand(t, dir, "mod", "tidy")
		runGoCommand(t, dir, "build", "./...")
	})
}

func TestGenerateStandardTransportForOfficialAPI(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:       "officialapi",
		Version:    "0.1.0",
		BaseURL:    "https://api.example.com",
		SpecSource: "official",
		Auth:       spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/officialapi-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/items",
						Description: "List items",
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "officialapi-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	gomod, err := os.ReadFile(filepath.Join(outputDir, "go.mod"))
	require.NoError(t, err)
	assert.Contains(t, string(gomod), "go "+currentGoDirectiveVersion()+"\n")
	assert.Contains(t, string(gomod), "toolchain "+currentGoToolchainVersion())
	assert.NotContains(t, string(gomod), "github.com/enetx/")
	assert.NotContains(t, string(gomod), "github.com/refraction-networking/utls")

	clientGo := readGeneratedFile(t, outputDir, "internal", "client", "client.go")
	assert.NotContains(t, clientGo, "github.com/enetx/")
	assert.NotContains(t, clientGo, "chromeClient(")
	assert.NoFileExists(t, filepath.Join(outputDir, "internal", "client", "chrome.go"))
}

func TestGenerateWithOwnerField(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "owned",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Owner:   "testowner",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"OWNED_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/owned-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"things": {
				Description: "Manage things",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/things",
						Description: "List things",
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "owned-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	gomod, err := os.ReadFile(filepath.Join(outputDir, "go.mod"))
	require.NoError(t, err)
	// Module path uses bare CLI name (no github.com/owner prefix)
	assert.Contains(t, string(gomod), "module owned-pp-cli")
	// Owner is still used for copyright
	mainGo, err := os.ReadFile(filepath.Join(outputDir, "cmd", "owned-pp-cli", "main.go"))
	require.NoError(t, err)
	assert.Contains(t, string(mainGo), "testowner")
	readme, err := os.ReadFile(filepath.Join(outputDir, "README.md"))
	require.NoError(t, err)
	assert.Contains(t, string(readme), "npx -y @mvanhorn/printing-press-library install owned")
	assert.NotContains(t, string(readme), "library/other/owned")
}

func TestGenerateWithEmptyOwner(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "unowned",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Owner:   "",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"UNOWNED_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/unowned-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"widgets": {
				Description: "Manage widgets",
				Endpoints: map[string]spec.Endpoint{
					"get": {
						Method:      "GET",
						Path:        "/widgets/{id}",
						Description: "Get a widget",
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "unowned-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	gomod, err := os.ReadFile(filepath.Join(outputDir, "go.mod"))
	require.NoError(t, err)
	// Module path uses bare CLI name regardless of Owner
	assert.Contains(t, string(gomod), "module unowned-pp-cli")
	// Module line should not have a github.com prefix
	assert.NotContains(t, string(gomod), "module github.com/")
}

// TestGenerateStoreMigrateUsesBeginImmediate is a fast canary that the
// emitted store.go runs migrations inside a BEGIN IMMEDIATE transaction
// pinned to a single connection. Without it, parallel Open() against a
// fresh DB races per CREATE TABLE statement and trips SQLITE_BUSY despite
// the busy_timeout. The runtime concurrency check ships into every
// generated CLI's store package; this test fails the generator
// immediately on regression so the slower runtime check doesn't have
// to be the first signal.
func TestGenerateStoreMigrateUsesBeginImmediate(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "begin-immediate-canary",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/begin-immediate-canary-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"things": {
				Description: "Things",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/things",
						Description: "List things",
						Response:    spec.ResponseDef{Type: "array"},
						Params: []spec.Param{
							{Name: "id", Type: "string"},
							{Name: "name", Type: "string"},
						},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true}
	require.NoError(t, gen.Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	src := string(storeSrc)

	// Stripping comments first prevents false negatives from a refactor that
	// removes the call sites but leaves explanatory prose containing the same
	// keywords behind. The check would otherwise pass on comments alone.
	codeOnly := stripGoComments(src)

	assert.Contains(t, codeOnly, `func OpenWithContext(`,
		"store package must expose OpenWithContext so callers can interrupt slow migrations with their own ctx")
	assert.Contains(t, codeOnly, `func (s *Store) migrate(ctx context.Context) error`,
		"migrate must accept a context.Context so caller cancellation propagates into the retry loop")
	assert.Contains(t, codeOnly, `withMigrationLock(`,
		"migrate must dispatch the lock helper — without this call, the BEGIN/COMMIT wrapper is unreachable")
	assert.Contains(t, codeOnly, `s.db.Conn(ctx)`,
		"migrate must pin a connection — BEGIN/COMMIT pairs must run on the same connection")
	assert.Contains(t, codeOnly, `BEGIN IMMEDIATE`,
		"migrate must wrap migrations in BEGIN IMMEDIATE so concurrent fresh-DB Opens serialize on the RESERVED lock instead of racing per-statement")
	assert.Contains(t, codeOnly, `COMMIT`,
		"migrate must commit the transaction explicitly")
	// Fast-path: reading user_version on the pinned connection BEFORE the
	// migration lock is what lets an old binary refuse a newer-schema DB
	// without waiting out migrationLockTimeout.
	assert.Regexp(t, `(?s)func \(s \*Store\) migrate\(ctx context\.Context\) error \{.*PRAGMA user_version.*withMigrationLock`, codeOnly,
		"migrate must read PRAGMA user_version BEFORE entering withMigrationLock so newer-DB rejection happens before lock acquisition")
}

// TestGenerateStoreDSNOrdersBusyTimeoutBeforeJournalMode pins the read-write
// DSN pragma ordering. busy_timeout must be listed BEFORE journal_mode(WAL) so
// the delete→WAL conversion on a fresh DB runs with the busy handler active;
// listing it after lets concurrent first-run opens race the exclusive WAL
// switch and fail SQLITE_BUSY instead of waiting (#2926). The OpenReadOnly DSN
// already orders busy_timeout first (and carries no journal_mode), so this only
// needs to assert the read-write path. A regression that swaps the order back
// fails fast here instead of surfacing as a flaky concurrent-open failure in
// printed CLIs.
func TestGenerateStoreDSNOrdersBusyTimeoutBeforeJournalMode(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("dsn-order-canary")
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true}
	require.NoError(t, gen.Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	src := string(storeSrc)

	// Strip comments so the assertion runs against the live DSN literal,
	// not against a comment that happens to mention the pragmas.
	codeOnly := stripGoComments(src)

	// journal_mode(WAL) appears only in the read-write DSN, so it anchors
	// the search to that literal. busy_timeout(5000) appears in BOTH the
	// read-only DSN (OpenReadOnlyContext, defined earlier in the file) and
	// the read-write DSN, so a file-wide strings.Index for it always hits
	// the read-only DSN first and the ordering check passes regardless of
	// the read-write DSN's internal order. Scope the busy_timeout search to
	// the read-write DSN by starting at its "?_txlock=immediate" query prefix —
	// the read-only DSN begins with "?mode=ro", so this uniquely marks the
	// read-write query string.
	idxJournal := strings.Index(codeOnly, "_pragma=journal_mode(WAL)")
	require.GreaterOrEqual(t, idxJournal, 0, "read-write DSN must set journal_mode(WAL)")
	dsnStart := strings.LastIndex(codeOnly[:idxJournal], "?_txlock=immediate")
	require.GreaterOrEqual(t, dsnStart, 0,
		"read-write DSN must list busy_timeout(5000) before journal_mode(WAL): no ?_txlock=immediate query prefix precedes journal_mode(WAL) (see #2926)")
	idxBusy := strings.Index(codeOnly[dsnStart:idxJournal], "_pragma=busy_timeout(5000)")
	require.GreaterOrEqual(t, idxBusy, 0,
		"read-write DSN must list busy_timeout(5000) before journal_mode(WAL) so the WAL conversion runs with the busy handler active (see #2926)")
}

// Verify that generated stores choose the journal and transaction settings
// required by each profile. Cache-enabled profiles write local state during
// reads and must avoid WAL sidecars; the default profile retains WAL for
// concurrent analytical reads.
func TestGenerateStoreDSNUsesImmediateTransactionsAndProfileJournalMode(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		cache       bool
		journalMode string
		otherMode   string
	}{
		{name: "default WAL", journalMode: "WAL", otherMode: "TRUNCATE"},
		{name: "cache rollback journal", cache: true, journalMode: "TRUNCATE", otherMode: "WAL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			apiSpec := minimalSpec("dsn-concurrency-" + strings.ToLower(strings.ReplaceAll(tc.name, " ", "-")))
			apiSpec.Cache.Enabled = tc.cache
			outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
			gen := New(apiSpec, outputDir)
			gen.VisionSet = VisionTemplateSet{Store: true, MCP: true}
			require.NoError(t, gen.Generate())

			storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
			require.NoError(t, err)
			codeOnly := stripGoComments(string(storeSrc))

			assert.Contains(t, codeOnly, "?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=journal_mode("+tc.journalMode+")",
				"read-write DSN must acquire immediate transactions and select the profile journal mode")
			assert.NotContains(t, codeOnly, "_pragma=journal_mode("+tc.otherMode+")&_pragma=synchronous",
				"read-write DSN must not emit the other profile journal mode")
			if tc.cache {
				assert.Contains(t, codeOnly, `?mode=ro&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=temp_store(MEMORY)&_pragma=mmap_size(0)`,
					"rollback-journal read-only DSN must take SHARED locks (no immutable=1)")
				assert.NotContains(t, codeOnly, `immutable=1`,
					"rollback-journal read-only DSN must not fall back to immutable=1")
				assert.Contains(t, codeOnly, `?mode=ro&_pragma=busy_timeout(1000)&_pragma=mmap_size(0)`,
					"schema preflight probe must take SHARED locks on a rollback journal")
			} else {
				assert.Contains(t, codeOnly, `?mode=ro&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=temp_store(MEMORY)&_pragma=mmap_size(0)`,
					"WAL read-only DSN must follow the WAL (mode=ro, no immutable=1) and keep mmap_size(0)")
				assert.NotContains(t, codeOnly, `?mode=ro&immutable=1`,
					"primary WAL read-only DSN must not set immutable=1; that hides committed-but-uncheckpointed rows")
				assert.Contains(t, codeOnly, `dsn+"&immutable=1"`,
					"WAL read-only open must retry with immutable=1 when the directory cannot create -shm")
				assert.Contains(t, codeOnly, "readOnlyOpenNeedsImmutableFallback",
					"WAL read-only retry must be limited to open failures that immutable=1 can recover")
			}
			requireGeneratedCompiles(t, outputDir)
			runName := "^Test(OpenHardensSQLiteFilePermissions|HardenSQLiteFilesSkipsSymlinkSidecars|OpenAppliesPragmas|OpenReadOnly_SeesCommittedWALFrames|OpenReadOnly_ReadOnlyDirReadsCheckpointedDB|OpenReadOnly_BlockedWALReadsCheckpointedDB|OpenReadOnly_ConcurrentProcesses|OpenReadOnly_RollbackJournalNoTornRead|ListScanStopsEarly|TypedNewestFirstOrder)$"
			runGoCommandRequired(t, outputDir, "test", "./internal/store", "-run", runName, "-count=1")
		})
	}
}

// TestGenerateStoreReadOnlyDSNFollowsWAL pins the read-only DSN that sees
// committed WAL frames. immutable=1 would skip the WAL index and hide rows a
// writer has committed but not checkpointed. mmap_size(0) stays. The generated
// module must compile, and the emitted store tests must prove a reader sees
// an uncheckpointed commit and two reader processes can share one database.
func TestGenerateStoreReadOnlyDSNFollowsWAL(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("wal-index-ro")
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, MCP: true}
	require.NoError(t, gen.Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	codeOnly := stripGoComments(string(storeSrc))

	assert.Contains(t, codeOnly, `?mode=ro&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=temp_store(MEMORY)&_pragma=mmap_size(0)`,
		"read-only DSN must use mode=ro without immutable=1 so WAL commits stay visible")
	assert.NotContains(t, codeOnly, `?mode=ro&immutable=1`,
		"primary read-only DSN must not set immutable=1")
	assert.Contains(t, codeOnly, `dsn+"&immutable=1"`,
		"read-only open must retry with immutable=1 when the WAL index cannot be created")
	assert.Contains(t, codeOnly, `?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)&_pragma=temp_store(MEMORY)&_pragma=mmap_size(0)`,
		"read-write DSN must keep WAL, immediate transactions, and mmap_size(0)")
	assert.Contains(t, codeOnly, `?mode=ro&_pragma=busy_timeout(1000)&_pragma=mmap_size(0)`,
		"schema preflight probe must follow the WAL")
	assert.NotContains(t, codeOnly, "nolock=1",
		"read-only DSN must not use nolock; WAL databases refuse that URI flag")
	assert.NotContains(t, codeOnly, "vfs=unix-none",
		"read-only DSN must not use unix-none; WAL databases refuse that VFS")

	storeTestSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "schema_version_test.go"))
	require.NoError(t, err)
	assert.Contains(t, string(storeTestSrc), "func TestOpenReadOnly_BlockedWALReadsCheckpointedDB(",
		"checkpointed immutable fallback must be exercised without chmod")

	requireGeneratedCompiles(t, outputDir)
	runGoCommandRequired(t, outputDir, "test", "./internal/store", "-run", "^Test(OpenAppliesPragmas|OpenReadOnly_SeesCommittedWALFrames|OpenReadOnly_ReadOnlyDirReadsCheckpointedDB|OpenReadOnly_BlockedWALReadsCheckpointedDB|OpenReadOnly_ConcurrentProcesses|OpenReadOnly_DeleteModeDBDoesNotWrite)$", "-count=1")
}

// Callers gating on existence rely on errors.Is(err, sql.ErrNoRows); the
// emitted Store.Get must surface the sentinel rather than swallow it into
// a nil-shape that bypasses the caller's err check.
func TestGenerateStoreGetPropagatesErrNoRows(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("errnorows-canary")
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true}
	require.NoError(t, gen.Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	storeCode := stripGoComments(string(storeSrc))

	assert.NotRegexp(t, `(?s)func \(s \*Store\) Get\([^)]*\) \([^)]*\) \{[^}]*sql\.ErrNoRows[^}]*return nil, nil`, storeCode,
		"Store.Get must propagate sql.ErrNoRows; callers gating on existence rely on errors.Is(err, sql.ErrNoRows)")
	assert.Regexp(t, `(?s)func \(s \*Store\) Get\([^)]*\) \([^)]*\) \{[^}]*return nil, err`, storeCode,
		"Store.Get must surface the underlying error so sql.ErrNoRows reaches callers; a refactor that adds a nested block before the return would silently bypass the NotRegexp above")

	dataSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "data_source.go"))
	require.NoError(t, err)
	dataCode := stripGoComments(string(dataSrc))

	assert.Contains(t, dataCode, "errors.Is(err, sql.ErrNoRows)",
		"data_source.go must detect missing rows via errors.Is(err, sql.ErrNoRows)")
	assert.NotContains(t, dataCode, "if item == nil {",
		"data_source.go must not use (item == nil) to detect missing rows; Get returns sql.ErrNoRows instead")

	storeTestSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "schema_version_test.go"))
	require.NoError(t, err)
	assert.Contains(t, string(storeTestSrc), "func TestGet_MissingRowReturnsErrNoRows(",
		"template-level Get contract test must land in the emitted store package; dropping it would leave the runtime contract uncovered in printed CLIs")
}

// TestGenerateMCPSQLToolUsesReadOnlyStore guards the agent-native security
// model. The MCP sql and search tools advertise readOnlyHint=true to MCP
// hosts so the host auto-approves invocations; a false readOnlyHint on a
// mutating tool lets prompt-injected synced data exfiltrate the local
// database without a permission prompt. Two layers must both be present:
// (1) handleSQL gates the query through validateReadOnlyQuery — an
// allowlist of SELECT/WITH applied AFTER stripping leading SQL comments
// and semicolons that SQLite skips before parsing — and (2) the store
// handle is OpenReadOnly, whose mode=ro driver flag rejects direct and
// CTE-wrapped writes. Re-wiring these handlers to OpenWithContext, or
// reverting to a HasPrefix-on-blocklist gate that misses comment-prefixed
// bypasses, silently re-opens the exfiltration vector. Behavioral
// coverage (the stripper and allowlist functioning end-to-end on attack
// inputs) lives in the emitted tools_test.go; this test pins the
// machine-level emission shape so a regression fails fast.
func TestGenerateMCPSQLToolUsesReadOnlyStore(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("ro-canary")
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Search: true, MCP: true}
	require.NoError(t, gen.Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	storeCode := stripGoComments(string(storeSrc))
	assert.Contains(t, storeCode, `func OpenReadOnly(`,
		"store package must expose OpenReadOnly so MCP read tools open a write-rejecting connection")
	// modernc.org/sqlite only honors SQLite URI query parameters when
	// the DSN starts with "file:". Without the prefix, ?mode=ro is
	// silently dropped and writes succeed against the supposedly
	// read-only handle.
	assert.Contains(t, storeCode, `dsn := "file:" + dbPath`,
		"OpenReadOnly DSN must use the file: URI prefix with mode=ro")
	assert.Contains(t, storeCode, `?mode=ro`,
		"OpenReadOnly DSN must request SQLite read-only mode")
	assert.NotContains(t, storeCode, `?mode=ro&immutable=1`,
		"primary OpenReadOnly DSN must not set immutable=1; that hides committed WAL rows")
	assert.Contains(t, storeCode, `dsn+"&immutable=1"`,
		"OpenReadOnly must fall back to immutable=1 only after the WAL-following open fails")
	assert.Contains(t, storeCode, `_pragma=mmap_size(0)`,
		"OpenReadOnly DSN must keep mmap_size(0) so the main database file stays pread-based")

	mcpSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "tools.go"))
	require.NoError(t, err)
	mcpCode := stripGoComments(string(mcpSrc))

	assert.Contains(t, mcpCode, "resources(resource_type, id, data)",
		"SQL tool description must name the generated single-table resources schema")
	assert.Contains(t, mcpCode, "resource_type",
		"SQL tool description must tell agents to filter by resource_type")
	assert.Contains(t, mcpCode, "json_extract(data,'$.name')",
		"SQL tool description must show how to read fields from the JSON data column")
	assert.NotContains(t, mcpCode, "Tables match resource names",
		"SQL tool description must not imply per-resource tables")

	assert.NotRegexp(t, `(?s)func handleSQL\(.*store\.OpenWithContext\(`, mcpCode,
		"handleSQL must use store.OpenReadOnly, not OpenWithContext")
	assert.NotRegexp(t, `(?s)func handleSearch\(.*store\.OpenWithContext\(`, mcpCode,
		"handleSearch must use store.OpenReadOnly, not OpenWithContext")
	assert.Regexp(t, `(?s)func openMCPReadOnlyStore\(.*store\.OpenReadOnly\(`, mcpCode,
		"MCP store-backed helpers must open the store via OpenReadOnly")
	assert.Regexp(t, `(?s)func handleSQL\(.*openMCPReadOnlyStore\(`, mcpCode,
		"handleSQL must open the store through the read-only MCP helper")
	assert.Regexp(t, `(?s)func handleSearch\(.*openMCPReadOnlyStore\(`, mcpCode,
		"handleSearch must open the store through the read-only MCP helper")

	assert.Contains(t, mcpCode, `func validateReadOnlyQuery(`,
		"mcp package must expose validateReadOnlyQuery — the gate that handleSQL must call before opening the store")
	assert.Contains(t, mcpCode, `func stripLeadingSQLNoise(`,
		"mcp package must expose stripLeadingSQLNoise — without it the gate's HasPrefix check is bypassable by SQL comments and semicolons that SQLite skips before parsing")
	assert.Contains(t, mcpCode, `func hasTrailingSQLStatement(`,
		"mcp package must expose hasTrailingSQLStatement so SELECT-prefix multi-statement payloads cannot append mutating SQL after the read-only allowlist")
	// handleSQL must dispatch through validateReadOnlyQuery; a regression
	// to inline HasPrefix-on-blocklist would silently restore the
	// comment-prefix bypass.
	assert.Regexp(t, `(?s)func handleSQL\(.*validateReadOnlyQuery\(`, mcpCode,
		"handleSQL must call validateReadOnlyQuery before opening the store")
	// Allowlist: SELECT and WITH only. WITH supports SELECT-form CTEs;
	// CTE-wrapped writes are caught one layer down by mode=ro.
	assert.Contains(t, mcpCode, `"SELECT"`,
		"validateReadOnlyQuery allowlist must include SELECT")
	assert.Contains(t, mcpCode, `"WITH"`,
		"validateReadOnlyQuery allowlist must include WITH for SELECT-form CTEs")

	mcpTestSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "tools_test.go"))
	require.NoError(t, err)
	mcpTestCode := string(mcpTestSrc)
	assert.Contains(t, mcpTestCode, "TestValidateReadOnlyQuery_RejectsBypassVectors",
		"behavioral coverage of comment-prefix and statement-separator bypass vectors must ship into every printed CLI's mcp package")
	assert.Contains(t, mcpTestCode, "TestHasTrailingSQLStatement",
		"behavioral coverage of multi-statement parsing must ship into every printed CLI's mcp package")

	requireGeneratedCompiles(t, outputDir)
}

// TestGenerateMCPSQLToolExampleUsesFirstResourceType pins that the sql tool's
// worked example filters by a real resource_type derived from the spec, not the
// hardcoded literal 'items'. A CLI whose resources don't include "items" would
// otherwise ship an example query that returns zero rows for every agent that
// copies it.
func TestGenerateMCPSQLToolExampleUsesFirstResourceType(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("sql-example")
	apiSpec.Resources = map[string]spec.Resource{
		"widgets": {
			Description: "Manage widgets",
			Endpoints: map[string]spec.Endpoint{
				"list": {Method: "GET", Path: "/widgets", Description: "List widgets"},
			},
		},
	}
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Search: true, MCP: true}
	require.NoError(t, gen.Generate())

	mcpSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "tools.go"))
	require.NoError(t, err)
	mcpCode := string(mcpSrc)

	assert.Contains(t, mcpCode, `resource_type='widgets'`,
		"sql tool example must filter by a real resource_type derived from the spec's resources")
	assert.NotContains(t, mcpCode, `resource_type='items'`,
		"sql tool example must not hardcode the placeholder resource_type 'items' when the CLI has no items resource")
}

// TestGenerateMCPSQLToolSurfacesRowErrors pins the emitted handleSQL error
// handling so a regression to the silent-discard form (which returns a
// truncated result set as a successful tool call) fails fast. It also pins the
// shared toolResultJSON helper that surfaces a result-encoding failure instead
// of discarding the json.MarshalIndent error.
func TestGenerateMCPSQLToolSurfacesRowErrors(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("rowerr-canary")
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Search: true, MCP: true}
	require.NoError(t, gen.Generate())

	mcpSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "tools.go"))
	require.NoError(t, err)
	mcpCode := stripGoComments(string(mcpSrc))

	assert.NotContains(t, mcpCode, "cols, _ := rows.Columns()",
		"handleSQL must not discard the rows.Columns() error")
	assert.Contains(t, mcpCode, "cols, err := rows.Columns()",
		"handleSQL must capture and check the rows.Columns() error")
	assert.Regexp(t, `if err := rows\.Scan\(ptrs\.\.\.\); err != nil`, mcpCode,
		"handleSQL must check the rows.Scan error rather than ignore it")
	assert.Regexp(t, `if err := rows\.Err\(\); err != nil`, mcpCode,
		"handleSQL must check rows.Err() after the loop so a truncated result set is not returned as success")

	assert.Contains(t, mcpCode, "func toolResultJSON(",
		"mcp package must expose toolResultJSON so result encoding surfaces marshal errors")
	assert.NotContains(t, mcpCode, `json.MarshalIndent(results, "", "  ")`,
		"handleSQL/handleSearch must route result encoding through toolResultJSON, not discard the json.MarshalIndent error")
	assert.Regexp(t, `(?s)func toolResultJSON\(.*bound\.JSON\(v\).*if err != nil`, mcpCode,
		"toolResultJSON must check the shared MCP bound encoder error")

	// Compile-check the emission: the cols, err := redeclaration reusing the
	// err already bound by db.Query must still build.
	requireGeneratedCompiles(t, outputDir)
}

func TestGenerateMCPSQLToolBoundsExecutionAndMaterialisation(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("sql-scan-bound")
	apiSpec.Resources = map[string]spec.Resource{
		"widgets": {
			Description: "Manage widgets",
			Endpoints: map[string]spec.Endpoint{
				"list": {Method: "GET", Path: "/widgets", Description: "List widgets"},
			},
		},
	}
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Search: true, MCP: true}
	require.NoError(t, gen.Generate())

	mcpSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "tools.go"))
	require.NoError(t, err)
	mcpCode := stripGoComments(string(mcpSrc))

	assert.Regexp(t, `(?s)func handleSQL\(.*bound\.WithSQLQueryDeadline\(`, mcpCode,
		"handleSQL must apply the shared MCP SQL query deadline before QueryContext")
	assert.Regexp(t, `(?s)func handleSQL\(.*QueryContext\(queryCtx, query\)`, mcpCode,
		"handleSQL must execute SQL against the deadline-bounded context")
	assert.NotRegexp(t, `(?s)func handleSQL\(.*QueryContext\(ctx, query\)`, mcpCode,
		"handleSQL must not execute SQL against the unbounded caller context")
	assert.Contains(t, mcpCode, "scan := bound.NewSQLScanState(cols)",
		"handleSQL must accumulate rows through a scan budget that includes columns")
	assert.Contains(t, mcpCode, "scan.Add(row)",
		"handleSQL must stop materialising rows when the scan-time budget is exhausted")
	assert.NotContains(t, mcpCode, `results = append(results, row)`,
		"handleSQL must not append every scanned row before encoding")
	assert.Regexp(t, `(?s)func handleSQL\(.*queryCtx, cancel := bound\.WithSQLQueryDeadline\(ctx\).*QueryContext\(queryCtx, query\)`, mcpCode,
		"handleSQL must thread the deadline context into QueryContext")
	assert.Regexp(t, `(?s)func handleSQL\(.*db\.DB\(\)\.Conn\(queryCtx\).*sqlite\.Limit\(conn, sqlite3\.SQLITE_LIMIT_LENGTH, mcpSQLMaxValueBytes\).*QueryContext\(queryCtx, query\)`, mcpCode,
		"handleSQL must set SQLITE_LIMIT_LENGTH on the same connection used for QueryContext")
	assert.Contains(t, mcpCode, "const mcpSQLMaxValueBytes = 4 << 20",
		"handleSQL must cap SQL values at 4 MiB before the row/byte budgets apply")
	assert.Contains(t, mcpCode, "mcpSQLValueTooBig(err)",
		"handleSQL must map SQLITE_TOOBIG to a cap-named error")
	assert.NotRegexp(t, `(?s)func handleSQL\(.*query \+= .*LIMIT`, mcpCode,
		"handleSQL must not inject SQL LIMIT text; that would change aggregate semantics")
	assert.Regexp(t, `if err := rows\.Err\(\); err != nil`, mcpCode,
		"handleSQL must still check rows.Err() after a bounded scan")
	assert.Contains(t, mcpCode, `"truncated":    truncated`,
		"SQL envelope must report truncation so agents can distinguish a bounded sample")

	mcpTestSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "tools_test.go"))
	require.NoError(t, err)
	mcpTestCode := string(mcpTestSrc)
	assert.Contains(t, mcpTestCode, "TestMCPSQLHugeResultStopsMaterialisation")
	assert.Contains(t, mcpTestCode, "TestMCPSQLCompleteResultNotTruncated")
	assert.Contains(t, mcpTestCode, "TestMCPSQLAggregateKeepsOriginalSemantics")
	assert.Contains(t, mcpTestCode, "TestMCPSQLCallerDeadlineCancelsSlowQuery")
	assert.Contains(t, mcpTestCode, "TestMCPSQLLongColumnNamesStaySQLEnvelope")
	assert.Contains(t, mcpTestCode, "TestMCPSQLOversizedValueIsRefused")
	assert.Contains(t, mcpTestCode, "TestMCPSQLValueOneByteUnderCapReturns")
	assert.Contains(t, mcpTestCode, "TestMCPSQLLaterRowOversizedValueIsRefused")

	requireGeneratedCompiles(t, outputDir)
	runGoCommand(t, outputDir, "test", "./internal/mcp", "-run", "TestMCPSQL(HugeResult|CompleteResult|Aggregate|CallerDeadline|LongColumnNames|OversizedValue|ValueOneByteUnderCap|LaterRowOversized)")
	runGoCommand(t, outputDir, "test", "./internal/mcp/bound", "-run", "Test(WithSQLQueryDeadline|SQLScanState)")
}

func TestGenerateMCPStoreGuidanceTestsPass(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("mcp-store-guidance")
	apiSpec.Resources = map[string]spec.Resource{
		"widgets": {
			Description: "Manage widgets",
			Endpoints: map[string]spec.Endpoint{
				"list": {Method: "GET", Path: "/widgets", Description: "List widgets"},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Search: true, MCP: true}
	require.NoError(t, gen.Generate())

	runGoCommandRequired(t, outputDir, "test", "./internal/mcp", "-run", "TestMCP(Search|SQL)(MissingStore|EmptyStore|DomainTable)|TestMCPLocalStoreMetaIncludesOldestSyncedAt|TestMCPStoreStatusDistinguishesCompletedEmptyAndPartialSync|TestMCPUnmigratedCheckpointsCannotProveCompletion")
	requireGeneratedCompiles(t, outputDir)
}

func TestGenerateMCPToolResultTextBudgetTestsPass(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("mcp-result-budget")
	apiSpec.Resources = map[string]spec.Resource{
		"groups": {
			Description: "Groups",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:      "GET",
					Path:        "/groups",
					Description: "List groups",
					Response:    spec.ResponseDef{Type: "array", Item: "Group"},
				},
			},
		},
	}
	apiSpec.Types = map[string]spec.TypeDef{
		"Group": {
			Fields: []spec.TypeField{
				{Name: "id", Type: "string"},
				{Name: "name", Type: "string"},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{MCP: true}
	require.NoError(t, gen.Generate())

	runGoCommand(t, outputDir, "test", "./internal/mcp", "-run", "TestMCPToolResultText")
}

// stripGoComments removes // line comments and /* ... */ block comments from
// Go source. Crude but sufficient for canary assertions on emitted templates;
// it doesn't try to parse string literals (none of the asserted substrings
// appear in literals in the templates we check).
func stripGoComments(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	i := 0
	for i < len(src) {
		if i+1 < len(src) && src[i] == '/' && src[i+1] == '/' {
			for i < len(src) && src[i] != '\n' {
				i++
			}
			continue
		}
		if i+1 < len(src) && src[i] == '/' && src[i+1] == '*' {
			i += 2
			for i+1 < len(src) && (src[i] != '*' || src[i+1] != '/') {
				i++
			}
			if i+1 < len(src) {
				i += 2
			}
			continue
		}
		b.WriteByte(src[i])
		i++
	}
	return b.String()
}

func TestGenerateStoreWithBatchResourceDoesNotDuplicateUpsertBatch(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "batch",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/batch-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"batch": {
				Description: "Manage batch jobs",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/batch",
						Description: "List batch jobs",
						Params: []spec.Param{
							{Name: "id", Type: "string"},
							{Name: "name", Type: "string"},
							{Name: "status", Type: "string"},
							{Name: "created_at", Type: "string", Format: "date-time"},
						},
					},
					"create": {
						Method:      "POST",
						Path:        "/batch",
						Description: "Create a batch job",
						Body: []spec.Param{
							{Name: "name", Type: "string"},
							{Name: "description", Type: "string"},
						},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true}
	require.NoError(t, gen.Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(storeSrc), "func (s *Store) UpsertBatch("))

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "test", "./internal/store")
}

// TestGenerateStoreUpsertBatchDispatchesToTypedTable is the regression test
// for issue #268. UpsertBatch was writing only to the generic resources
// table, leaving typed tables empty after every paginated sync. The fix
// added a switch dispatch inside UpsertBatch's transaction. This test
// generates a spec with a typed table, then runs the generated store
// tests — the emitted TestUpsertBatch_Populates*Table tests fail if the
// dispatch ever regresses.
// TestSyncExtractPaginationNestedCursor verifies the emitted
// extractPaginationFromEnvelope finds cursors inside well-known wrapper
// objects (Slack response_metadata, etc.). Combines a generator-level
// emission canary with a behavioral test written into the generated
// tree, since either tier alone misses real regressions.
func TestSyncExtractPaginationNestedCursor(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "slacky",
		Version: "0.1.0",
		BaseURL: "https://slacky.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/slacky-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"messages": {
				Description: "Messages",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/messages",
						Description: "List messages",
						Response:    spec.ResponseDef{Type: "array"},
						Params: []spec.Param{
							{Name: "channel", Type: "string"},
							{Name: "cursor", Type: "string"},
						},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, gen.Generate())

	syncSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	src := string(syncSrc)

	// Tier 1: emission canary. The wrapper-key recursion must ship.
	assert.Contains(t, src, "paginationWrapperKeys",
		"sync.go must declare paginationWrapperKeys for nested-cursor support")
	assert.Contains(t, src, "nextCursorFromLinks",
		"sync.go must parse JSON:API links.next cursors")
	assert.Contains(t, src, `"response_metadata"`,
		"paginationWrapperKeys must include response_metadata (Slack's envelope)")
	assert.Contains(t, src, `"additional_data"`,
		"paginationWrapperKeys must include additional_data (Pipedrive V2's envelope)")
	assert.Contains(t, src, `"pagination"`,
		"paginationWrapperKeys must include pagination (MongoDB Atlas-style)")
	assert.Contains(t, src, `"features"`,
		"pageItemKeys must include features (GeoJSON support)")
	assert.Contains(t, src, `"Features"`,
		"pageItemKeys must include Features (PascalCase GeoJSON support)")

	// Tier 2: behavioral test, written into the generated tree as a
	// same-package _test.go so it can call the unexported helper.
	const inlineTest = `package cli

import (
	"encoding/json"
	"testing"
)

func TestExtractPageItemsGeoJSON(t *testing.T) {
	body := []byte(` + "`" + `{
		"type": "FeatureCollection",
		"bbox": [-180, -90, 180, 90],
		"features": [{"id":"1"},{"id":"2"}]
	}` + "`" + `)
	items, _, _ := extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 2 {
		t.Fatalf("GeoJSON: want 2 items, got %d", len(items))
	}
}

func TestExtractPageItemsBareArray(t *testing.T) {
	body := []byte(` + "`" + `[{"id":"one"},{"id":"two"}]` + "`" + `)
	items, cursor, hasMore := extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 2 {
		t.Fatalf("bare array: want 2 items, got %d", len(items))
	}
	if cursor != "" {
		t.Fatalf("bare array: want empty cursor, got %q", cursor)
	}
	if hasMore {
		t.Fatalf("bare array: want hasMore=false")
	}
}

func TestExtractPageItemsGeoJSONPascal(t *testing.T) {
	body := []byte(` + "`" + `{
		"Type": "FeatureCollection",
		"Bbox": [-180, -90, 180, 90],
		"Features": [{"Id":"1"},{"Id":"2"}]
	}` + "`" + `)
	items, _, _ := extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 2 {
		t.Fatalf("GeoJSON Pascal: want 2 items, got %d", len(items))
	}
}

func TestExtractPageItemsNonArrayFeaturesFallback(t *testing.T) {
	// features: true should fall through to ambiguity scan or return nil.
	// In this case, there are NO arrays, so it returns nil.
	body := []byte(` + "`" + `{
		"features": true,
		"other": "val"
	}` + "`" + `)
	items, _, _ := extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 0 {
		t.Fatalf("Non-array features: want 0 items, got %d", len(items))
	}
}

func TestExtractPageItemsFeaturesPrecedenceConflict(t *testing.T) {
	// Greptile feedback: when "features" is a valid array of non-objects
	// (e.g. strings) but another array (e.g. "markets") exists, the fast-path
	// for "features" will fail unmarshal (into []RawMessage) if the items
	// are not objects, and fall through to the ambiguity scan.
	//
	// However, if "features" IS an array of objects but they aren't the
	// resources we want, the fast-path WILL match. This test confirms
	// the behavior for non-object arrays.
	body := []byte(` + "`" + `{
		"markets": [{"id":"m1"}],
		"features": ["dark_mode", "beta"]
	}` + "`" + `)
	items, _, _ := extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 1 {
		t.Fatalf("Features conflict: want 1 item (from markets), got %d. Result should fall through 'features' because strings are not RawMessage objects.", len(items))
	}
}

func TestExtractPageItemsSlackEnvelope(t *testing.T) {
	body := []byte(` + "`" + `{
		"ok": true,
		"messages": [{"text":"hello"},{"text":"world"}],
		"response_metadata": {"next_cursor": "abc123"}
	}` + "`" + `)
	items, cursor, hasMore := extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 2 {
		t.Fatalf("want 2 items, got %d", len(items))
	}
	if cursor != "abc123" {
		t.Fatalf("want cursor abc123, got %q", cursor)
	}
	if !hasMore {
		t.Fatalf("want hasMore=true when cursor is present")
	}
}

func TestExtractPageItemsMongoPaginationEnvelope(t *testing.T) {
	body := []byte(` + "`" + `{
		"results": [{"_id":"a"},{"_id":"b"}],
		"pagination": {"next_page_token": "tok-2"}
	}` + "`" + `)
	items, cursor, hasMore := extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 2 {
		t.Fatalf("want 2 items, got %d", len(items))
	}
	if cursor != "tok-2" {
		t.Fatalf("want cursor tok-2, got %q", cursor)
	}
	if !hasMore {
		t.Fatalf("want hasMore=true when nested cursor is present")
	}
}

func TestExtractPageItemsHubSpotPagingNextAfter(t *testing.T) {
	body := []byte(` + "`" + `{
		"results": [{"id":"1"},{"id":"2"}],
		"paging": {"next": {"after": "102", "link": "https://api.hubapi.com/crm/v3/objects/deals?after=102"}}
	}` + "`" + `)
	items, cursor, hasMore := extractPageItems(json.RawMessage(body), "after")
	if len(items) != 2 {
		t.Fatalf("want 2 items, got %d", len(items))
	}
	if cursor != "102" {
		t.Fatalf("want cursor 102 from paging.next.after, got %q", cursor)
	}
	if !hasMore {
		t.Fatalf("want hasMore=true when paging.next.after is present")
	}
}

func TestExtractPageItemsPagingNextLinkOnly(t *testing.T) {
	body := []byte(` + "`" + `{
		"results": [{"id":"1"}],
		"paging": {"next": {"link": "https://api.example.com/things?after=abc&limit=1"}}
	}` + "`" + `)
	_, cursor, _ := extractPageItems(json.RawMessage(body), "after")
	if cursor != "abc" {
		t.Fatalf("want cursor abc from paging.next.link, got %q", cursor)
	}
}

func TestExtractPageItemsHubSpotLastPageHasNoCursor(t *testing.T) {
	body := []byte(` + "`" + `{"results": [{"id":"1"}]}` + "`" + `)
	_, cursor, _ := extractPageItems(json.RawMessage(body), "after")
	if cursor != "" {
		t.Fatalf("last page: want empty cursor, got %q", cursor)
	}
}

func TestExtractPageItemsPipedriveAdditionalDataEnvelope(t *testing.T) {
	body := []byte(` + "`" + `{
		"data": [{"id":"deal-1"},{"id":"deal-2"}],
		"additional_data": {"next_cursor": "pd-next"}
	}` + "`" + `)
	items, cursor, hasMore := extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 2 {
		t.Fatalf("want 2 items, got %d", len(items))
	}
	if cursor != "pd-next" {
		t.Fatalf("want cursor pd-next, got %q", cursor)
	}
	if !hasMore {
		t.Fatalf("want hasMore=true when additional_data.next_cursor is present")
	}
}

func TestExtractPageItemsHALEmbeddedEnvelope(t *testing.T) {
	body := []byte(` + "`" + `{
		"_embedded": {
			"events": [{"id":"evt-1"},{"id":"evt-2"}]
		},
		"_links": {
			"next": {
				"href": "https://api.example.com/events?page=2&cursor=hal-next"
			}
		}
	}` + "`" + `)
	items, cursor, hasMore := extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 2 {
		t.Fatalf("want 2 HAL _embedded items, got %d", len(items))
	}
	if cursor != "hal-next" {
		t.Fatalf("want cursor hal-next, got %q", cursor)
	}
	if !hasMore {
		t.Fatalf("want hasMore=true when _links.next cursor is present")
	}
}

func TestExtractPageItemsFallsBackFromLinksToHALLinks(t *testing.T) {
	body := []byte(` + "`" + `{
		"_embedded": {
			"events": [{"id":"evt-1"},{"id":"evt-2"}]
		},
		"links": {
			"next": "https://api.example.com/events?page=2"
		},
		"_links": {
			"next": {
				"href": "https://api.example.com/events?page=2&cursor=hal-next"
			}
		}
	}` + "`" + `)
	items, cursor, hasMore := extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 2 {
		t.Fatalf("want 2 HAL _embedded items, got %d", len(items))
	}
	if cursor != "hal-next" {
		t.Fatalf("want cursor hal-next, got %q", cursor)
	}
	if !hasMore {
		t.Fatalf("want hasMore=true when fallback _links.next cursor is present")
	}
}

func TestExtractPageItemsJSONAPILinksNext(t *testing.T) {
	body := []byte(` + "`" + `{
		"data": [{"id":"pet_1"},{"id":"pet_2"}],
		"links": {
			"next": "https://api.example.com/pets?page%5Bcursor%5D=opaque-cursor&page%5Bsize%5D=2"
		}
	}` + "`" + `)
	items, cursor, hasMore := extractPageItems(json.RawMessage(body), "page[cursor]")
	if len(items) != 2 {
		t.Fatalf("want 2 items, got %d", len(items))
	}
	if cursor != "opaque-cursor" {
		t.Fatalf("want cursor opaque-cursor, got %q", cursor)
	}
	if !hasMore {
		t.Fatalf("want hasMore=true when links.next cursor is present")
	}
}

func TestExtractPageItemsJSONAPILinksNextUnencodedBrackets(t *testing.T) {
	body := []byte(` + "`" + `{
		"data": [{"id":"pet_1"}],
		"links": {
			"next": "https://api.example.com/pets?page[cursor]=raw-brackets"
		}
	}` + "`" + `)
	_, cursor, hasMore := extractPageItems(json.RawMessage(body), "page[cursor]")
	if cursor != "raw-brackets" {
		t.Fatalf("want cursor raw-brackets, got %q", cursor)
	}
	if !hasMore {
		t.Fatalf("want hasMore=true when links.next cursor is present")
	}
}

// Fast path: top-level cursor with no wrapper present at all. Proves
// the common case (Stripe, GitHub, Linear, Notion) doesn't enter the
// wrapper recursion. Pairs with TopLevelCursorWinsOverWrapper which
// pairs both forms; this isolates the no-wrapper shape.
func TestExtractPageItemsTopLevelCursorOnly(t *testing.T) {
	body := []byte(` + "`" + `{
		"items": [{"id":1},{"id":2}],
		"next_cursor": "page-2"
	}` + "`" + `)
	items, cursor, hasMore := extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 2 {
		t.Fatalf("want 2 items, got %d", len(items))
	}
	if cursor != "page-2" {
		t.Fatalf("want top-level cursor page-2, got %q", cursor)
	}
	if !hasMore {
		t.Fatalf("want hasMore=true when cursor is present")
	}
}

// Negative case: top-level cursor should still win even when a
// non-cursor field happens to live in a wrapper-named key.
func TestExtractPageItemsTopLevelCursorWinsOverWrapper(t *testing.T) {
	body := []byte(` + "`" + `{
		"items": [{"id":1}],
		"next_cursor": "top-level-wins",
		"meta": {"next_cursor": "should-not-be-used"}
	}` + "`" + `)
	_, cursor, _ := extractPageItems(json.RawMessage(body), "cursor")
	if cursor != "top-level-wins" {
		t.Fatalf("want top-level cursor, got %q", cursor)
	}
}

// Negative case: no cursor anywhere returns empty without spurious
// nested matches on unrelated wrapper-named objects.
func TestExtractPageItemsNoCursor(t *testing.T) {
	body := []byte(` + "`" + `{
		"items": [{"id":1}],
		"meta": {"count": 1, "page": 1}
	}` + "`" + `)
	_, cursor, hasMore := extractPageItems(json.RawMessage(body), "cursor")
	if cursor != "" {
		t.Fatalf("want empty cursor, got %q", cursor)
	}
	if hasMore {
		t.Fatalf("want hasMore=false when no cursor present")
	}
}

func TestExtractPageItemsMetadataEnvelope(t *testing.T) {
	body := []byte(` + "`" + `{
		"items": [{"id":1},{"id":2}],
		"metadata": {"total": 42}
	}` + "`" + `)
	items, _, _ := extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 2 {
		t.Fatalf("metadata object envelope: want 2 items, got %d", len(items))
	}
}

func TestExtractPageItemsMetadataArrayStillData(t *testing.T) {
	body := []byte(` + "`" + `{
		"metadata": [{"id":1},{"id":2}]
	}` + "`" + `)
	items, _, _ := extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 2 {
		t.Fatalf("metadata array envelope: want 2 items, got %d", len(items))
	}
}

func TestPageAllowsPageIntFallback(t *testing.T) {
	withFalse := json.RawMessage(` + "`" + `{"results":[{"id":1}],"has_more":false}` + "`" + `)
	if pageAllowsPageIntFallback(withFalse) {
		t.Fatalf("want explicit has_more:false to block page-int fallback")
	}
	omitted := json.RawMessage(` + "`" + `{"results":[{"id":1}]}` + "`" + `)
	if !pageAllowsPageIntFallback(omitted) {
		t.Fatalf("want omitted has_more to allow page-int fallback")
	}
	withTrue := json.RawMessage(` + "`" + `{"results":[{"id":1}],"has_more":true}` + "`" + `)
	if !pageAllowsPageIntFallback(withTrue) {
		t.Fatalf("want explicit has_more:true to allow page-int fallback")
	}
	nestedFalse := json.RawMessage(` + "`" + `{"data":{"results":[{"id":1}],"has_more":false}}` + "`" + `)
	if pageAllowsPageIntFallback(nestedFalse) {
		t.Fatalf("want nested explicit has_more:false to block page-int fallback")
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "cli", "sync_pagination_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(inlineTest), 0o644))

	runGoCommandRequired(t, outputDir, "mod", "tidy")
	runGoCommandRequired(t, outputDir, "test", "-run", "Test(ExtractPageItems|PageAllowsPageIntFallback)", "./internal/cli")
}

// TestSyncPageIntPaginationAdvancesAfterFullPage guards #1296: APIs that
// paginate by integer ?page=N (Freshworks, HubSpot, Atlassian, …) emit
// no body cursor, so extractPageItems returns ("", false). The runtime
// must detect the paginator type (not the raw param name) and advance
// the integer counter when the page is full, otherwise sync stops after
// page 1. Parametrized over every canonical page-int spelling so all
// four variants share the same guard regardless of casing.
func TestSyncPageIntPaginationAdvancesAfterFullPage(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		paramName string
	}{
		{"plain page", "page"},
		{"snake_case page_number", "page_number"},
		{"camelCase pageNumber", "pageNumber"},
		{"json:api page[number]", "page[number]"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			apiSpec := &spec.APISpec{
				Name:    "freshy",
				Version: "0.1.0",
				BaseURL: "https://freshy.example.com",
				Auth:    spec.AuthConfig{Type: "none"},
				Config: spec.ConfigSpec{
					Format: "toml",
					Path:   "~/.config/freshy-pp-cli/config.toml",
				},
				Resources: map[string]spec.Resource{
					"tickets": {
						Description: "Tickets",
						Endpoints: map[string]spec.Endpoint{
							"list": {
								Method:      "GET",
								Path:        "/tickets",
								Description: "List tickets",
								Response:    spec.ResponseDef{Type: "array"},
								Params: []spec.Param{
									{Name: tc.paramName, Type: "integer"},
									{Name: "per_page", Type: "integer"},
								},
								Pagination: &spec.Pagination{
									Type:        "page",
									CursorParam: tc.paramName,
									LimitParam:  "per_page",
								},
							},
						},
					},
				},
			}

			outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
			gen := New(apiSpec, outputDir)
			gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
			require.NoError(t, gen.Generate())

			syncSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
			require.NoError(t, err)
			src := string(syncSrc)

			// The guard must compare on cursorType so every canonical
			// page-int spelling (page, page_number, pageNumber,
			// page[number]) fires the fallback.
			assert.Contains(t, src, `pageSize.cursorType == "page"`,
				"sync.go must guard the page-int fallback on cursorType, not the raw param name")
			assert.Contains(t, src, `&& pageAllowsPageIntFallback(data)`,
				"sync.go must not synthesize page+1 when the envelope explicitly parsed has_more")
			assert.Contains(t, src, `strconv.Itoa(currentPage + 1)`,
				"page-int fallback must increment the integer cursor")
			assert.Contains(t, src, `cursorType:     "page"`,
				"determinePaginationDefaults must emit cursorType \"page\" when the profile selects it")
			// CursorParam still carries the original-case param name so
			// the HTTP request key matches the spec.
			assert.Contains(t, src, `cursorParam:    "`+tc.paramName+`"`,
				"determinePaginationDefaults must preserve the original-case page-int param name")
		})
	}
}

func TestSyncIDWalkPostQueryAdvancesAfterFullPage(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "post-query",
		Version: "0.1.0",
		BaseURL: "https://post-query.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/post-query-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"tickets": {
				Description: "Tickets",
				Endpoints: map[string]spec.Endpoint{
					"query": {
						Method:      "POST",
						Path:        "/tickets/query",
						Description: "Query tickets",
						IDField:     "id",
						Body: []spec.Param{
							{Name: "MaxRecords", Type: "integer", Default: 500},
							{Name: "filter", Type: "array", Required: true},
						},
						Pagination: &spec.Pagination{
							Type:       spec.PaginationTypeIDWalk,
							LimitParam: "MaxRecords",
						},
						Response: spec.ResponseDef{Type: "object", Item: "TicketsResponse"},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"TicketsResponse": {
				Fields: []spec.TypeField{
					{Name: "items", Type: "array"},
					{Name: "pageDetails", Type: "object"},
				},
			},
			"Ticket": {
				Fields: []spec.TypeField{{Name: "id", Type: "integer"}},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, gen.Generate())

	queryCmd := generatedCLISourceContaining(t, outputDir, `"/tickets/query"`)
	assert.NotContains(t, queryCmd, `"all", false, "Fetch all pages"`)
	assert.NotContains(t, queryCmd, "paginatedGet(")
	assert.NotContains(t, queryCmd, "resolvePaginatedRead(")

	syncSrc := readGeneratedFile(t, outputDir, "internal", "cli", "sync.go")
	assert.Contains(t, syncSrc, "func seedIDWalkFilter(",
		"POST-query id-walk sync must emit a first-page filter seed")
	assert.Contains(t, syncSrc, `} else if err := seedIDWalkFilter(body, idWalk); err != nil {`,
		"page 1 must seed the id-walk filter when no cursor exists")
	assert.Contains(t, syncSrc, "int64(math.MinInt64)",
		"first-page seed must include signed numeric IDs")
	assert.NotContains(t, syncSrc, `coerceIDWalkValue("0")`,
		"gte 0 would drop negative IDs")
	assert.NotContains(t, syncSrc, `"filter": []any{}`,
		"an empty filter array is not a valid first-page seed")
	assert.NotContains(t, syncSrc, `"filter": []`,
		"an empty filter array is not a valid first-page seed")
	inlineTest := `package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"

	"` + naming.CLI(apiSpec.Name) + `/internal/store"
)

type postQuerySyncClient struct {
	bodies []map[string]any
}

func (c *postQuerySyncClient) Get(context.Context, string, map[string]string) (json.RawMessage, error) {
	return nil, fmt.Errorf("unexpected GET")
}

func (c *postQuerySyncClient) PostWithParams(_ context.Context, path string, params map[string]string, body any) (json.RawMessage, int, error) {
	return nil, 0, fmt.Errorf("unexpected mutating POST")
}

func (c *postQuerySyncClient) PostQueryWithParams(_ context.Context, path string, params map[string]string, body any) (json.RawMessage, int, error) {
	if path != "/tickets/query" {
		return nil, 0, fmt.Errorf("path = %s, want /tickets/query", path)
	}
	if len(params) != 0 {
		return nil, 0, fmt.Errorf("query params = %#v, want none", params)
	}
	bodyMap, ok := body.(map[string]any)
	if !ok {
		return nil, 0, fmt.Errorf("body type = %T, want map[string]any", body)
	}
	c.bodies = append(c.bodies, cloneBody(bodyMap))

	start := (len(c.bodies) - 1) * 500
	count := 500
	if len(c.bodies) == 3 {
		count = 200
	}
	items := make([]map[string]any, 0, count)
	for i := 1; i <= count; i++ {
		id := start + i
		if count == 500 && i == 499 {
			id = start + 500
		} else if count == 500 && i == 500 {
			id = start + 499
		}
		items = append(items, map[string]any{"id": id, "summary": fmt.Sprintf("ticket-%d", id)})
	}
	data, _ := json.Marshal(map[string]any{
		"items": items,
		"pageDetails": map[string]any{"nextPageUrl": "https://post-query.example.com/tickets/query?page=ignored"},
	})
	return data, 200, nil
}

func (c *postQuerySyncClient) RateLimit() float64 {
	return 0
}

func cloneBody(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func TestSyncResourceIDWalksPostQueryPages(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/data.db")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()

	client := &postQuerySyncClient{}
	res := syncResource(context.Background(), client, db, "tickets", "", true, 10, false, false, nil, nil)
	if res.Err != nil {
		t.Fatalf("syncResource error: %v", res.Err)
	}
	if res.Count != 1200 {
		t.Fatalf("synced count = %d, want 1200", res.Count)
	}
	if len(client.bodies) != 3 {
		t.Fatalf("POST calls = %d, want 3", len(client.bodies))
	}
	assertIDWalkBody(t, client.bodies[0], "gte", int64(math.MinInt64))
	assertIDWalkBody(t, client.bodies[1], "gt", int64(500))
	assertIDWalkBody(t, client.bodies[2], "gt", int64(1000))
}

func TestSyncFetchHonorsCallerIDWalkFilter(t *testing.T) {
	client := &postQuerySyncClient{}
	idWalk, ok := syncResourceIDWalkConfig("tickets")
	if !ok {
		t.Fatal("tickets must use id-walk")
	}
	callerFilter := ` + "`" + `[{"field":"status","op":"eq","value":"open"}]` + "`" + `
	if _, err := syncFetch(context.Background(), client, "tickets", "/tickets/query", map[string]string{
		"MaxRecords": "500",
		"filter":     callerFilter,
	}, idWalk, ""); err != nil {
		t.Fatalf("syncFetch error: %v", err)
	}
	if len(client.bodies) != 1 {
		t.Fatalf("POST calls = %d, want 1", len(client.bodies))
	}
	filters, ok := client.bodies[0]["filter"].([]any)
	if !ok {
		// Caller JSON may still be a string until a later page appends; either
		// shape is fine as long as the seed did not replace it.
		got, _ := client.bodies[0]["filter"].(string)
		if got != callerFilter {
			t.Fatalf("filter = %#v, want caller-supplied %s", client.bodies[0]["filter"], callerFilter)
		}
		return
	}
	if len(filters) != 1 {
		t.Fatalf("filter = %#v, want the caller-supplied predicate only", filters)
	}
	predicate, ok := filters[0].(map[string]any)
	if !ok {
		t.Fatalf("filter[0] = %#v, want object", filters[0])
	}
	if predicate["field"] != "status" || predicate["op"] != "eq" || predicate["value"] != "open" {
		t.Fatalf("filter[0] = %#v, want status eq open", predicate)
	}
}

func TestSyncFetchSeedsEmptyCallerFilter(t *testing.T) {
	client := &postQuerySyncClient{}
	idWalk, ok := syncResourceIDWalkConfig("tickets")
	if !ok {
		t.Fatal("tickets must use id-walk")
	}
	if _, err := syncFetch(context.Background(), client, "tickets", "/tickets/query", map[string]string{
		"MaxRecords": "500",
		"filter":     "[]",
	}, idWalk, ""); err != nil {
		t.Fatalf("syncFetch error: %v", err)
	}
	if len(client.bodies) != 1 {
		t.Fatalf("POST calls = %d, want 1", len(client.bodies))
	}
	assertIDWalkBody(t, client.bodies[0], "gte", int64(math.MinInt64))
}

func TestSyncFetchRejectsNonArrayIDWalkFilter(t *testing.T) {
	client := &postQuerySyncClient{}
	idWalk, ok := syncResourceIDWalkConfig("tickets")
	if !ok {
		t.Fatal("tickets must use id-walk")
	}
	_, err := syncFetch(context.Background(), client, "tickets", "/tickets/query", map[string]string{
		"MaxRecords": "500",
		"filter":     ` + "`" + `{"field":"status","op":"eq","value":"open"}` + "`" + `,
	}, idWalk, "")
	if err == nil {
		t.Fatal("syncFetch succeeded, want invalid id-walk filter error")
	}
	if !strings.Contains(err.Error(), "invalid id-walk filter \"filter\"") {
		t.Fatalf("error = %v, want invalid id-walk filter", err)
	}
	if len(client.bodies) != 0 {
		t.Fatalf("POST calls = %d, want 0 after a rejected filter", len(client.bodies))
	}
}

func TestNextIDWalkCursorPreservesLargeJSONNumber(t *testing.T) {
	got, ok := nextIDWalkCursor([]json.RawMessage{
		json.RawMessage(` + "`" + `{"id":9007199254740993}` + "`" + `),
	}, "id")
	if !ok {
		t.Fatal("nextIDWalkCursor did not find an id")
	}
	if got != "9007199254740993" {
		t.Fatalf("cursor = %s, want 9007199254740993", got)
	}
}

func assertIDWalkBody(t *testing.T, body map[string]any, wantOp string, wantAfter any) {
	t.Helper()
	if body["MaxRecords"] != int64(500) {
		t.Fatalf("MaxRecords = %#v, want int64(500)", body["MaxRecords"])
	}
	filters, ok := body["filter"].([]any)
	if !ok || len(filters) != 1 {
		t.Fatalf("filter = %#v, want one id-walk predicate", body["filter"])
	}
	predicate, ok := filters[0].(map[string]any)
	if !ok {
		t.Fatalf("filter[0] = %#v, want object", filters[0])
	}
	if predicate["field"] != "id" || predicate["op"] != wantOp || predicate["value"] != wantAfter {
		t.Fatalf("filter[0] = %#v, want id %s %v", predicate, wantOp, wantAfter)
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "cli", "sync_id_walk_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(inlineTest), 0o644))

	runGoCommandRequired(t, outputDir, "mod", "tidy")
	runGoCommandRequired(t, outputDir, "test", "-run", "TestSyncResourceIDWalksPostQueryPages|TestSyncFetchHonorsCallerIDWalkFilter|TestSyncFetchSeedsEmptyCallerFilter|TestSyncFetchRejectsNonArrayIDWalkFilter", "./internal/cli")
}

func generatedCLISourceContaining(t *testing.T, outputDir string, needle string) string {
	t.Helper()
	var found string
	require.NoError(t, filepath.WalkDir(filepath.Join(outputDir, "internal", "cli"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".go" || found != "" {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(data), needle) {
			found = string(data)
		}
		return nil
	}))
	require.NotEmpty(t, found, "generated CLI source containing %q", needle)
	return found
}

// TestGeneratedSyncHandlesPascalCaseDotNetShape verifies the generated sync +
// store paths recognize .NET-shape PascalCase envelopes ("Items"), PKs ("Id"),
// and field keys (LookupFieldValue PascalCase pass). Parser-side tier-5 PK
// selection is covered separately in internal/openapi/parser_test.go.
func TestGeneratedSyncHandlesPascalCaseDotNetShape(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "dotnet",
		Version: "0.1.0",
		BaseURL: "https://dotnet.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/dotnet-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"orders": {
				Description: "Orders",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/orders",
						Description: "List orders",
						Response:    spec.ResponseDef{Type: "array"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, gen.Generate())

	inlineTest := `package cli

import (
	"encoding/json"
	"testing"

	"` + naming.CLI(apiSpec.Name) + `/internal/store"
)

func TestExtractPageItemsPascalCaseItemsEnvelope(t *testing.T) {
	body := []byte(` + "`" + `{
		"Items": [{"Id": "ord-1"}, {"Id": "ord-2"}],
		"TotalItems": 2
	}` + "`" + `)
	items, _, _ := extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 2 {
		t.Fatalf("Items envelope: want 2 items, got %d", len(items))
	}
	var first map[string]any
	if err := json.Unmarshal(items[0], &first); err != nil {
		t.Fatalf("unmarshal item[0]: %v", err)
	}
	if first["Id"] != "ord-1" {
		t.Fatalf("want item[0].Id=ord-1, got %v", first["Id"])
	}
}

func TestExtractPageItemsPascalCaseDataEnvelope(t *testing.T) {
	body := []byte(` + "`" + `{
		"Data": [{"Id": "a"}, {"Id": "b"}, {"Id": "c"}]
	}` + "`" + `)
	items, _, _ := extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 3 {
		t.Fatalf("Data envelope: want 3 items, got %d", len(items))
	}
	var third map[string]any
	if err := json.Unmarshal(items[2], &third); err != nil {
		t.Fatalf("unmarshal item[2]: %v", err)
	}
	if third["Id"] != "c" {
		t.Fatalf("want item[2].Id=c, got %v", third["Id"])
	}
}

func TestExtractPageItemsPascalCaseResultsEnvelope(t *testing.T) {
	body := []byte(` + "`" + `{
		"Results": [{"Id": "x"}]
	}` + "`" + `)
	items, _, _ := extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 1 {
		t.Fatalf("Results envelope: want 1 item, got %d", len(items))
	}
	var only map[string]any
	if err := json.Unmarshal(items[0], &only); err != nil {
		t.Fatalf("unmarshal item[0]: %v", err)
	}
	if only["Id"] != "x" {
		t.Fatalf("want item[0].Id=x, got %v", only["Id"])
	}
}

// TestExtractPageItemsLowercaseTakesPriorityOverPascal pins the documented
// scan ordering: when both lowercase and PascalCase wrapper keys appear in
// the same response, the lowercase entry wins.
func TestExtractPageItemsLowercaseTakesPriorityOverPascal(t *testing.T) {
	body := []byte(` + "`" + `{
		"items": [{"id": "lower"}],
		"Items": [{"Id": "pascal"}]
	}` + "`" + `)
	items, _, _ := extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 1 {
		t.Fatalf("want 1 item from lowercase envelope, got %d", len(items))
	}
	var first map[string]any
	if err := json.Unmarshal(items[0], &first); err != nil {
		t.Fatalf("unmarshal item[0]: %v", err)
	}
	if first["id"] != "lower" {
		t.Fatalf("lowercase must win: want lower, got %v", first["id"])
	}
}

func TestExtractPageItemsJSendNestedDataEnvelope(t *testing.T) {
	body := []byte(` + "`" + `{
		"success": true,
		"warnings": [{"code": "slow-page"}],
		"next_cursor": "next-page",
		"has_more": true,
		"data": {
			"orders": [{"Id": "ord-1"}, {"Id": "ord-2"}]
		}
	}` + "`" + `)
	items, cursor, hasMore := extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 2 {
		t.Fatalf("nested data envelope: want 2 items, got %d", len(items))
	}
	if cursor != "next-page" || !hasMore {
		t.Fatalf("nested pagination = %q/%v, want next-page/true", cursor, hasMore)
	}

	body = []byte(` + "`" + `{
		"success": true,
		"data": {
			"orders": [{"Id": "ord-3"}],
			"has_more": true
		},
		"pagination": {"next_cursor": "outer-page"}
	}` + "`" + `)
	items, cursor, hasMore = extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 1 || cursor != "outer-page" || !hasMore {
		t.Fatalf("nested data with split pagination = %d/%q/%v, want 1/outer-page/true", len(items), cursor, hasMore)
	}
}

func TestExtractPageItemsDetailObjectWrappedInData(t *testing.T) {
	body := []byte(` + "`" + `{
		"data": {
			"CertNo": "91000",
			"line_items": [{"id": "li_1"}],
			"Grade": "MS64"
		}
	}` + "`" + `)
	items, cursor, hasMore := extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 0 || cursor != "" || hasMore {
		t.Fatalf("detail object with child array = %d/%q/%v, want empty cursorless page", len(items), cursor, hasMore)
	}

	nullSibling := json.RawMessage(` + "`" + `{
		"data": {
			"user": null,
			"recent_orders": [{"id": "o1"}]
		}
	}` + "`" + `)
	items, cursor, hasMore = extractPageItems(nullSibling, "cursor")
	if len(items) != 0 || cursor != "" || hasMore {
		t.Fatalf("detail object with null sibling and child array = %d/%q/%v, want empty cursorless page", len(items), cursor, hasMore)
	}
}

func TestExtractPageItemsJSendNullDataEnvelope(t *testing.T) {
	body := []byte(` + "`" + `{"success": false, "data": null}` + "`" + `)
	items, cursor, hasMore := extractPageItems(json.RawMessage(body), "cursor")
	if len(items) != 0 || cursor != "" || hasMore {
		t.Fatalf("null data envelope = %d/%q/%v, want empty cursorless page", len(items), cursor, hasMore)
	}
	if isEmptyPageResponse(json.RawMessage(body)) {
		t.Fatalf("failed JSend null data envelope should not be treated as an empty page")
	}
	if !responseDeclaresFailure(json.RawMessage(body)) {
		t.Fatalf("failed JSend null data envelope should be detected as a declared failure")
	}

	withErrors := json.RawMessage(` + "`" + `{"success": false, "errors": [{"code": "bad"}], "data": null}` + "`" + `)
	items, cursor, hasMore = extractPageItems(withErrors, "cursor")
	if len(items) != 0 || cursor != "" || hasMore {
		t.Fatalf("failed JSend errors envelope = %d/%q/%v, want empty cursorless page", len(items), cursor, hasMore)
	}

	statusFail := json.RawMessage(` + "`" + `{"status": "fail", "data": null}` + "`" + `)
	if isEmptyPageResponse(statusFail) {
		t.Fatalf("status=fail null data envelope should not be treated as an empty page")
	}
	if !responseDeclaresFailure(statusFail) {
		t.Fatalf("status=fail null data envelope should be detected as a declared failure")
	}

	emptyResultSibling := json.RawMessage(` + "`" + `{"data": null, "result": {"orders": []}}` + "`" + `)
	if !isEmptyPageResponse(emptyResultSibling) {
		t.Fatalf("null data plus empty result sibling should be treated as an empty page")
	}

	pascalSuccessFalse := json.RawMessage(` + "`" + `{"Success": false, "Data": null}` + "`" + `)
	items, cursor, hasMore = extractPageItems(pascalSuccessFalse, "cursor")
	if len(items) != 0 || cursor != "" || hasMore {
		t.Fatalf("PascalCase failed JSend null data envelope = %d/%q/%v, want empty cursorless page", len(items), cursor, hasMore)
	}
	if isEmptyPageResponse(pascalSuccessFalse) {
		t.Fatalf("PascalCase failed JSend null data envelope should not be treated as an empty page")
	}
	if !responseDeclaresFailure(pascalSuccessFalse) {
		t.Fatalf("PascalCase failed JSend null data envelope should be detected as a declared failure")
	}

	pascalStatusFail := json.RawMessage(` + "`" + `{"Status": "Failed", "Data": null}` + "`" + `)
	if isEmptyPageResponse(pascalStatusFail) {
		t.Fatalf("PascalCase status=Failed null data envelope should not be treated as an empty page")
	}
	if !responseDeclaresFailure(pascalStatusFail) {
		t.Fatalf("PascalCase status=Failed null data envelope should be detected as a declared failure")
	}

	statusSuccess := json.RawMessage(` + "`" + `{"status": "success", "data": null}` + "`" + `)
	if isEmptyPageResponse(statusSuccess) {
		t.Fatalf("status=success null data envelope should not be treated as an empty page")
	}

	okFalse := json.RawMessage(` + "`" + `{"ok": false, "error": "not_authed"}` + "`" + `)
	if isEmptyPageResponse(okFalse) {
		t.Fatalf("ok:false envelope should not be treated as an empty page")
	}
	if !responseDeclaresFailure(okFalse) {
		t.Fatalf("ok:false envelope should be detected as a declared failure")
	}

	okTrue := json.RawMessage(` + "`" + `{"ok": true, "data": [{"id": "ch1"}]}` + "`" + `)
	if responseDeclaresFailure(okTrue) {
		t.Fatalf("ok:true envelope should not be detected as a declared failure")
	}

	pascalOkFalse := json.RawMessage(` + "`" + `{"Ok": false, "error": "not_authed"}` + "`" + `)
	if !responseDeclaresFailure(pascalOkFalse) {
		t.Fatalf("PascalCase Ok:false envelope should be detected as a declared failure")
	}

	noEnvelope := json.RawMessage(` + "`" + `{"id": "plain-1", "name": "widget"}` + "`" + `)
	if responseDeclaresFailure(noEnvelope) {
		t.Fatalf("body without success/ok/status should not be a declared failure")
	}
}

func TestLookupFieldValuePascalCase(t *testing.T) {
	obj := map[string]any{"Id": "abc", "OrderTotal": float64(42)}

	if v := store.LookupFieldValue(obj, "id"); v != "abc" {
		t.Fatalf("LookupFieldValue id: want abc, got %v", v)
	}
	if v := store.LookupFieldValue(obj, "order_total"); v != float64(42) {
		t.Fatalf("LookupFieldValue order_total: want 42, got %v", v)
	}
}

func TestLookupFieldValueCamelCaseStillResolves(t *testing.T) {
	obj := map[string]any{"orderTotal": float64(7)}
	if v := store.LookupFieldValue(obj, "order_total"); v != float64(7) {
		t.Fatalf("camelCase: want 7, got %v", v)
	}
}

func TestLookupFieldValueSnakeCasePrecedence(t *testing.T) {
	obj := map[string]any{
		"order_total": float64(1),
		"orderTotal":  float64(2),
		"OrderTotal":  float64(3),
	}
	if v := store.LookupFieldValue(obj, "order_total"); v != float64(1) {
		t.Fatalf("snake_case must win: got %v", v)
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "cli", "sync_pascalcase_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(inlineTest), 0o644))

	const storeInlineTest = `package store

import "testing"

func TestExtractObjectIDPascalCaseId(t *testing.T) {
	if got := extractObjectID(map[string]any{"Id": "ord-1"}); got != "ord-1" {
		t.Fatalf("PascalCase Id: want ord-1, got %q", got)
	}
}

func TestExtractObjectIDLowercaseIdWinsOverPascal(t *testing.T) {
	if got := extractObjectID(map[string]any{"id": "lower", "Id": "pascal"}); got != "lower" {
		t.Fatalf("lowercase id must win over PascalCase Id: got %q", got)
	}
}

func TestExtractObjectIDPascalCaseIdWinsOverUppercaseID(t *testing.T) {
	if got := extractObjectID(map[string]any{"ID": "upper", "Id": "pascal"}); got != "pascal" {
		t.Fatalf("PascalCase Id must precede uppercase ID: got %q", got)
	}
}

func TestExtractObjectIDMongoID(t *testing.T) {
	if got := extractObjectID(map[string]any{"_id": "mongo-1", "name": "Jack's"}); got != "mongo-1" {
		t.Fatalf("MongoDB _id must precede display name: got %q", got)
	}
}
`
	storeTestPath := filepath.Join(outputDir, "internal", "store", "store_pascalcase_test.go")
	require.NoError(t, os.WriteFile(storeTestPath, []byte(storeInlineTest), 0o644))

	runGoCommandRequired(t, outputDir, "mod", "tidy")
	runGoCommandRequired(t, outputDir, "test", "-run", "TestExtractPageItems(PascalCase|JSend)|TestLookupFieldValue", "./internal/cli")
	runGoCommandRequired(t, outputDir, "test", "-run", "TestExtractObjectID", "./internal/store")
}

func adsCampaignSpec() *spec.APISpec {
	return &spec.APISpec{
		Name:    "ads",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/ads-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"campaigns": {
				Description: "Manage campaigns",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/campaigns",
						Description: "List campaigns",
						// Column derivation reads the response shape (Types
						// entry below), not request Params, so the fixture
						// must declare Response.Item.
						Response: spec.ResponseDef{Type: "array", Item: "Campaign"},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"Campaign": {
				Fields: []spec.TypeField{
					{Name: "id", Type: "string"},
					{Name: "name", Type: "string"},
					{Name: "status", Type: "string"},
					{Name: "account_id", Type: "string"},
				},
			},
		},
	}
}

func TestGenerateStoreUpsertBatchDispatchesToTypedTable(t *testing.T) {
	t.Parallel()

	apiSpec := adsCampaignSpec()
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true}
	require.NoError(t, gen.Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	src := string(storeSrc)

	// The generator must emit the typed-table helper plus a wrapping public
	// Upsert<Pascal> for the campaigns resource.
	assert.Contains(t, src, "func (s *Store) upsertCampaignsTx(", "typed Tx helper missing for campaigns")
	assert.Contains(t, src, "func (s *Store) UpsertCampaigns(", "public typed upsert missing for campaigns")

	// UpsertBatch must dispatch to the typed helper inside its switch.
	// The dispatch now captures the typed error so a savepoint can roll it
	// back without unwinding the outer transaction (issue #1392); the
	// shape went from `if err := s.upsertCampaignsTx(...)` to
	// `typedErr = s.upsertCampaignsTx(...)`.
	assert.Regexp(t, `(?s)func \(s \*Store\) UpsertBatch\(.*case "campaigns":\s+typedErr = s\.upsertCampaignsTx\(`, src,
		"UpsertBatch must dispatch to upsertCampaignsTx — without this, paginated syncs leave typed tables empty (issue #268)")

	// SAVEPOINT/RELEASE/ROLLBACK isolates typed-table failures so a NOT NULL
	// constraint in a generated typed table does not unwind the outer
	// transaction and strand the generic resources row (issue #1392).
	assert.Contains(t, src, `tx.Exec("SAVEPOINT " + savepoint)`,
		"UpsertBatch must open a SAVEPOINT before the typed dispatch (issue #1392)")
	assert.Contains(t, src, `tx.Exec("ROLLBACK TO SAVEPOINT " + savepoint)`,
		"UpsertBatch must ROLLBACK TO SAVEPOINT on typed-table failure so the generic row survives (issue #1392)")
	assert.Contains(t, src, `tx.Exec("RELEASE SAVEPOINT " + savepoint)`,
		"UpsertBatch must RELEASE the savepoint after either success or rollback so it is cleared from the stack (issue #1392)")

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "test", "./internal/store")
}

func TestGeneratedUpsertBatchReportsCommittedCountAfterRollback(t *testing.T) {
	t.Parallel()

	apiSpec := adsCampaignSpec()
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, MCP: true}
	require.NoError(t, gen.Generate())

	storeTest := `package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestUpsertBatchDetailed_RollbackReportsZeroStored(t *testing.T) {
	s, err := OpenWithContext(context.Background(), filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if _, err := s.DB().Exec(` + "`" + `CREATE TRIGGER abort_campaign_insert
		BEFORE INSERT ON campaigns
		WHEN NEW.id = 'fatal'
		BEGIN
			SELECT RAISE(ROLLBACK, 'forced transaction rollback');
		END` + "`" + `); err != nil {
		t.Fatal(err)
	}

	items := []json.RawMessage{
		json.RawMessage(` + "`" + `{"id":"ok","name":"first"}` + "`" + `),
		json.RawMessage(` + "`" + `{"id":"fatal","name":"second"}` + "`" + `),
	}
	stored, _, _, err := s.UpsertBatchDetailed("campaigns", items)
	if err == nil {
		t.Fatal("UpsertBatchDetailed returned nil error after forced rollback")
	}
	if stored != 0 {
		t.Fatalf("stored = %d, want 0 after transaction rollback", stored)
	}
	for _, table := range []string{"resources", "campaigns"} {
		var count int
		if err := s.DB().QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("%s count = %d, want 0 after transaction rollback", table, count)
		}
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "store", "rollback_count_test.go"), []byte(storeTest), 0o644))
	runGoCommandRequired(t, outputDir, "test", "./internal/store", "-run", "TestUpsertBatchDetailed_RollbackReportsZeroStored")
	requireGeneratedCompiles(t, outputDir)
}

// TestUpsertDispatchPreservesMultiWordResourceCasing is the regression test
// for issue #1064: dispatch case strings must use the spec resource key,
// not the snake-cased table name, or kebab multi-word resources silently
// skip the typed upsert and FTS search paths.
func TestUpsertDispatchPreservesMultiWordResourceCasing(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "media",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/media-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"audio-isolation": {
				Description: "Isolated audio tracks",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/v1/audio-isolation",
						Description: "List isolation jobs",
						Response:    spec.ResponseDef{Type: "array", Item: "AudioIsolation"},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"AudioIsolation": {
				Fields: []spec.TypeField{
					{Name: "id", Type: "string"},
					{Name: "name", Type: "string"},
					// Two FTS-eligible text fields force the schema builder
					// to emit FTS5, which in turn emits the search dispatch
					// switch that #1064 also affects.
					{Name: "description", Type: "string"},
					{Name: "status", Type: "string"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true, Search: true}
	require.NoError(t, gen.Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	store := string(storeSrc)

	syncSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	sync := string(syncSrc)

	searchSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "search.go"))
	require.NoError(t, err)
	search := string(searchSrc)

	// The typed helper name keeps its snake-derived PascalCase shape — the
	// fix only changes the case-string discriminant, not the Go identifier.
	assert.Contains(t, store, "func (s *Store) upsertAudioIsolationTx(",
		"typed Tx helper should still be PascalCase-named from snake schema name")
	assert.Contains(t, store, "func (s *Store) UpsertAudioIsolation(",
		"public typed upsert should still be PascalCase-named from snake schema name")
	assert.Contains(t, store, "func (s *Store) SearchAudioIsolation(",
		"FTS5 search helper should still be PascalCase-named from snake schema name")

	// UpsertBatch must dispatch on the runtime resource form (kebab) to
	// match defaultSyncResources/syncResourcePath/resourceIDFieldOverrides.
	// The dispatch captures the typed error into a local so a savepoint
	// can roll it back without unwinding the outer transaction (#1392).
	assert.Regexp(t,
		`(?s)func \(s \*Store\) UpsertBatch\(.*case "audio-isolation":\s+typedErr = s\.upsertAudioIsolationTx\(`,
		store,
		"UpsertBatch must dispatch on \"audio-isolation\" — the snake case string never matches the kebab runtime resource (issue #1064)")

	// upsertSingleObject must dispatch the same way.
	assert.Regexp(t,
		`(?s)func upsertSingleObject\(.*case "audio-isolation":\s+return db\.UpsertAudioIsolation\(data\)`,
		sync,
		"upsertSingleObject must dispatch on \"audio-isolation\" so single-object responses reach the typed table (issue #1064)")

	// search.go's --type filter has the same shape — the user passes the
	// kebab name (matching what `sync` advertises), so the case must too.
	assert.Regexp(t,
		`(?s)switch resourceType \{.*case "audio-isolation":\s+results, err = db\.SearchAudioIsolation\(query, limit\)`,
		search,
		"search dispatch must accept \"audio-isolation\" so --type <kebab-resource> reaches the FTS index (issue #1064)")

	// And the old snake-case discriminants must be absent — leaving them in
	// would mean the dispatch is fixed in one place but not the other.
	for _, src := range []string{store, sync, search} {
		assert.NotContains(t, src, `case "audio_isolation":`,
			"snake_case case string is the bug; only kebab-case should match the runtime resource")
	}

	// Compile and run the generated store package. The emitted
	// TestUpsertBatch_PopulatesAudioIsolationTable calls
	// UpsertBatch("audio-isolation", ...) against the kebab dispatch case;
	// a regression that re-broke either side would fail here at runtime.
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "test", "./internal/store")
}

// TestGenerateStoreSubResourceUpsertBindingOrder asserts that the typed
// upsert for a sub-resource table binds its argument values in the same
// order as the SQL column declarations. buildSubResourceTable puts the
// FK column between id and data, so the bindings have to match —
// otherwise JSON blobs land in the FK column, timestamps land in data,
// and FK values land in synced_at, silently corrupting every row.
func TestGenerateStoreSubResourceUpsertBindingOrder(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "subres",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"SUBRES_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/subres-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"domains": {
				Description: "Manage domains",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/domains", Description: "List domains"},
				},
				SubResources: map[string]spec.Resource{
					"verify": {
						Description: "Verify a domain",
						Endpoints: map[string]spec.Endpoint{
							"get": {
								Method:      "GET",
								Path:        "/domains/{domainId}/verify",
								Description: "Get verification status",
								Params:      []spec.Param{{Name: "domainId", Type: "string", Required: true, Positional: true}},
							},
						},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	src := string(storeSrc)

	// buildSubResourceTable inserts the FK column between id and data, so
	// the column declaration order is (id, domains_id, data, synced_at).
	// safeSQLName quote-wraps every identifier in emitted SQL.
	assert.Contains(t, src, `INSERT INTO "verify" ("id", "domains_id", "data", "synced_at")`,
		"sub-resource table should declare FK column between id and data")

	// The argument bindings must follow that same order.
	assert.Regexp(t,
		`(?s)id,\s+lookupFieldValue\(obj, "domains_id"\),\s+string\(data\),\s+time\.Now\(\)\.UTC\(\)\.Format\(time\.RFC3339\),`,
		src,
		"upsertVerifyTx binding order must match (id, domains_id, data, synced_at) column order")

	// And the swapped order must be absent.
	assert.NotRegexp(t,
		`(?s)id,\s+string\(data\),\s+time\.Now\(\)\.UTC\(\)\.Format\(time\.RFC3339\),\s+lookupFieldValue\(obj, "domains_id"\),`,
		src,
		"swapped (id, data, synced_at, fk) binding order must not be emitted")
}

// TestGenerateStoreSubResourceUpsertBatchTestSatisfiesNotNullFK pins the
// emitted TestUpsertBatch_Populates<Name>Table fixture against the NOT NULL
// parent FK column declared by buildSubResourceTable. Without an injected
// FK value, the typed insert fails the NOT NULL constraint on a freshly
// generated CLI.
func TestGenerateStoreSubResourceUpsertBatchTestSatisfiesNotNullFK(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "subres-fk",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/subres-fk-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"domains": {
				Description: "Manage domains",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/domains", Description: "List domains"},
				},
				SubResources: map[string]spec.Resource{
					"verify": {
						Description: "Verify a domain",
						Endpoints: map[string]spec.Endpoint{
							"get": {
								Method:      "GET",
								Path:        "/domains/{domainId}/verify",
								Description: "Get verification status",
								Params:      []spec.Param{{Name: "domainId", Type: "string", Required: true, Positional: true}},
							},
						},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, gen.Generate())

	testSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "upsert_batch_test.go"))
	require.NoError(t, err)
	// Anchor all three FK injections to the function body so go test -short
	// (which skips runGoCommand build/test) still gates a regression that
	// moved the FK into a comment or only one of the three rows.
	assert.Regexp(t,
		`(?s)func TestUpsertBatch_PopulatesVerifyTable\(.*?"domains_id":\s*"[^"]+".*?"domains_id":\s*"[^"]+".*?"domains_id":\s*"[^"]+"`,
		string(testSrc),
		"TestUpsertBatch_PopulatesVerifyTable fixture must populate the parent FK column declared NOT NULL by buildSubResourceTable in all three items")

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "test", "./internal/store")
}

func TestGenerateDependentSyncInjectsSubResourceParentFK(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "dependent-parent-fk",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/dependent-parent-fk-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"lists": {
				Description: "Manage lists",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/lists",
						Description: "List lists",
						Response:    spec.ResponseDef{Type: "array"},
					},
				},
				SubResources: map[string]spec.Resource{
					"contacts": {
						Description: "Manage contacts",
						Endpoints: map[string]spec.Endpoint{
							"list": {
								Method:      "GET",
								Path:        "/lists/{listId}/contacts",
								Description: "List contacts",
								Response:    spec.ResponseDef{Type: "array"},
								Params:      []spec.Param{{Name: "listId", Type: "string", Required: true, Positional: true}},
							},
						},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	gen.profile = &profiler.APIProfile{
		SyncableResources: []profiler.SyncableResource{
			{Name: "lists", Path: "/lists", Method: "GET"},
		},
		DependentSyncResources: []profiler.DependentResource{
			{Name: "contacts", ParentResource: "lists", ParentIDParam: "listId", Path: "/lists/{listId}/contacts", Method: "GET"},
		},
	}
	require.NoError(t, gen.Generate())

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	syncContent := string(syncGo)

	assert.Contains(t, syncContent, `Name: "contacts", ParentTable: "lists"`,
		"test fixture should exercise the dependent-resource sync path")
	assert.Contains(t, syncContent, `obj["parent_id"] = parentIDJSON`,
		"dependent sync should keep populating the generic parent_id context column")
	assert.Contains(t, syncContent, `parentFKKey := parentFKColumnName(dep.ParentTable)`,
		"dependent sync should derive the typed parent FK column from the parent table")
	assert.Contains(t, syncContent, `return strings.ReplaceAll(parentTable, "-", "_") + "_id"`,
		"typed parent FK derivation must share the schema builder hyphen-to-underscore helper")
	assert.Contains(t, syncContent, `if _, ok := obj[parentFKKey]; !ok {`,
		"dependent sync should not overwrite a response body value for the typed parent FK")
	assert.Contains(t, syncContent, `obj[parentFKKey] = parentIDJSON`,
		"dependent sync should fill the typed parent FK column when the response omits it")

	storeGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	assert.Contains(t, string(storeGo), `lookupFieldValue(obj, "lists_id")`,
		"contacts typed upsert must read the generated NOT NULL parent FK column")

	inlineTest := `package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"` + naming.CLI(apiSpec.Name) + `/internal/store"
)

type dependentParentFKClient struct{}

func (dependentParentFKClient) Get(ctx context.Context, path string, params map[string]string) (json.RawMessage, error) {
	return json.RawMessage(` + "`" + `[
		{"id":"contact-injected","email":"injected@example.test"},
		{"id":"contact-preserved","lists_id":"api-list","email":"preserved@example.test"}
	]` + "`" + `), nil
}

func (dependentParentFKClient) RateLimit() float64 {
	return 0
}

func TestSyncDependentResourcePopulatesTypedParentFK(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()

	if err := db.Upsert("lists", "list-A", []byte(` + "`" + `{"id":"list-A"}` + "`" + `)); err != nil {
		t.Fatalf("insert parent list: %v", err)
	}

	res := syncDependentResource(
		context.Background(),
		dependentParentFKClient{},
		db,
		dependentResourceDef{Name: "contacts", ParentTable: "lists", ParentIDParam: "listId", PathTemplate: "/lists/{listId}/contacts"},
		"", false, 1, false, false, nil, nil, 1,
	)
	if res.Err != nil {
		t.Fatalf("syncDependentResource error: %v", res.Err)
	}
	if res.Count != 2 {
		t.Fatalf("synced count = %d, want 2", res.Count)
	}

	rows, err := db.DB().Query(` + "`" + `SELECT id, lists_id FROM contacts ORDER BY id` + "`" + `)
	if err != nil {
		t.Fatalf("query contacts: %v", err)
	}
	defer rows.Close()

	got := map[string]string{}
	for rows.Next() {
		var id, listsID string
		if err := rows.Scan(&id, &listsID); err != nil {
			t.Fatalf("scan contact: %v", err)
		}
		got[id] = listsID
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate contacts: %v", err)
	}

	if got["contact-injected\x00list-A"] != "list-A" {
		t.Fatalf("injected contact lists_id = %q, want list-A", got["contact-injected\x00list-A"])
	}
	if got["contact-preserved\x00list-A"] != "api-list" {
		t.Fatalf("preserved contact lists_id = %q, want api-list", got["contact-preserved\x00list-A"])
	}
}

func TestStoreFallsBackToTypedParentKey(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()

	items := []json.RawMessage{
		json.RawMessage(` + "`" + `{"id":"contact-shared","lists_id":"list-A","email":"a@example.test"}` + "`" + `),
		json.RawMessage(` + "`" + `{"id":"contact-shared","lists_id":"list-B","email":"b@example.test"}` + "`" + `),
	}
	if _, _, err := db.UpsertBatch("contacts", items); err != nil {
		t.Fatalf("upsert raw contacts: %v", err)
	}

	rows, err := db.DB().Query(` + "`" + `SELECT id FROM resources WHERE resource_type = 'contacts' ORDER BY id` + "`" + `)
	if err != nil {
		t.Fatalf("query contact ids: %v", err)
	}
	defer rows.Close()

	var got []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan contact id: %v", err)
		}
		got = append(got, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate contact ids: %v", err)
	}
	want := []string{"contact-shared\x00list-A", "contact-shared\x00list-B"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("contact ids = %v, want %v", got, want)
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "cli", "dependent_parent_fk_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(inlineTest), 0o644))

	runGoCommandRequired(t, outputDir, "mod", "tidy")
	runGoCommandRequired(t, outputDir, "test", "-run", "Test(SyncDependentResourcePopulatesTypedParentFK|StoreFallsBackToTypedParentKey)", "./internal/cli")
}

func TestSyncDependentResourceSubstitutesChainedPathParams(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("dependent-chained-params")
	apiSpec.Resources = map[string]spec.Resource{
		"channels": {
			Description: "Channels",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:   "GET",
					Path:     "/channels",
					Response: spec.ResponseDef{Type: "array"},
				},
			},
		},
		"messages": {
			Description: "Messages",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:   "GET",
					Path:     "/channels/{channelId}/messages",
					Response: spec.ResponseDef{Type: "array"},
					Params:   []spec.Param{{Name: "channelId", Type: "string", Required: true, Positional: true}},
				},
			},
		},
		"reactions": {
			Description: "Reactions",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:   "GET",
					Path:     "/channels/{channelId}/messages/{messageId}/reactions",
					Response: spec.ResponseDef{Type: "array"},
					Params: []spec.Param{
						{Name: "channelId", Type: "string", Required: true, Positional: true},
						{Name: "messageId", Type: "string", Required: true, Positional: true},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	gen.profile = &profiler.APIProfile{
		SyncableResources: []profiler.SyncableResource{
			{Name: "channels", Path: "/channels", Method: "GET"},
		},
		DependentSyncResources: []profiler.DependentResource{
			{
				Name:           "messages",
				ParentResource: "channels",
				ParentIDParam:  "channelId",
				Path:           "/channels/{channelId}/messages",
				Method:         "GET",
				PathParams:     []profiler.DependentPathParam{{Param: "channelId", Field: "id"}},
			},
			{
				Name:           "messages_reactions",
				ParentResource: "messages",
				ParentIDParam:  "messageId",
				Path:           "/channels/{channelId}/messages/{messageId}/reactions",
				Method:         "GET",
				PathParams: []profiler.DependentPathParam{
					{Param: "channelId", Field: "channels_id"},
					{Param: "messageId", Field: "id"},
				},
			},
		},
	}
	require.NoError(t, gen.Generate())

	inlineTest := `package cli

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"` + naming.CLI(apiSpec.Name) + `/internal/store"
)

type dependentChainedParamClient struct {
	t *testing.T
}

func (c dependentChainedParamClient) Get(ctx context.Context, path string, params map[string]string) (json.RawMessage, error) {
	if path != "/channels/chan-1/messages/msg-1/reactions" {
		c.t.Fatalf("path = %q, want /channels/chan-1/messages/msg-1/reactions", path)
	}
	return json.RawMessage(` + "`" + `[{"id":"react-1","emoji":"thumbsup"}]` + "`" + `), nil
}

func (dependentChainedParamClient) RateLimit() float64 {
	return 0
}

func TestSyncDependentResourceSubstitutesChainedPathParams(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()

	if err := db.Upsert("messages", "msg-1", []byte(` + "`" + `{"id":"msg-1","channels_id":"chan-1","text":"hello"}` + "`" + `)); err != nil {
		t.Fatalf("insert message: %v", err)
	}

	res := syncDependentResource(
		context.Background(),
		dependentChainedParamClient{t: t},
		db,
		dependentResourceDef{
			Name: "messages_reactions",
			ParentTable: "messages",
			ParentIDParam: "messageId",
			PathTemplate: "/channels/{channelId}/messages/{messageId}/reactions",
			PathParams: []dependentPathParamDef{
				{Param: "channelId", Field: "channels_id"},
				{Param: "messageId", Field: "id"},
			},
		},
		"", false, 1, false, false, nil, nil, 1,
	)
	if res.Err != nil {
		t.Fatalf("syncDependentResource error: %v", res.Err)
	}
	if res.Count != 1 {
		t.Fatalf("synced count = %d, want 1", res.Count)
	}

	rows, err := db.DB().Query(` + "`" + `SELECT id, json_extract(data, '$.messages_id'), json_extract(data, '$.channels_id') FROM resources WHERE resource_type = 'messages_reactions'` + "`" + `)
	if err != nil {
		t.Fatalf("query reactions: %v", err)
	}
	defer rows.Close()

	if !rows.Next() {
		t.Fatalf("expected one reaction row")
	}
	var id, messagesID, channelsID string
	if err := rows.Scan(&id, &messagesID, &channelsID); err != nil {
		t.Fatalf("scan reaction: %v", err)
	}
	if id != "react-1\x00msg-1" || messagesID != "msg-1" || channelsID != "chan-1" {
		t.Fatalf("row = (%q, %q, %q), want (react-1\\x00msg-1, msg-1, chan-1)", id, messagesID, channelsID)
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "cli", "dependent_chained_params_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(inlineTest), 0o644))

	runGoCommandRequired(t, outputDir, "mod", "tidy")
	runGoCommandRequired(t, outputDir, "test", "-run", "TestSyncDependentResourceSubstitutesChainedPathParams", "./internal/cli")
}

func TestGenerateSimilarCommandUsesCompositeResourceKey(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("similar-composite")
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{
		Store:    true,
		Insights: []string{"insights/similar.go.tmpl"},
	}
	require.NoError(t, gen.Generate())

	inlineTest := `package cli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"` + naming.CLI(apiSpec.Name) + `/internal/store"
)

func TestSimilarDisambiguatesOverlappingIDs(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "data.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := db.Upsert("biz", "shared", []byte(` + "`" + `{"id":"shared","name":"Pinky restaurant"}` + "`" + `)); err != nil {
		t.Fatalf("upsert biz: %v", err)
	}
	if err := db.Upsert("bookmark", "shared", []byte(` + "`" + `{"id":"shared","name":"Anniversary bookmark"}` + "`" + `)); err != nil {
		t.Fatalf("upsert bookmark: %v", err)
	}
	if err := db.Upsert("biz", "other", []byte(` + "`" + `{"id":"other","name":"Pinky restaurant north"}` + "`" + `)); err != nil {
		t.Fatalf("upsert peer: %v", err)
	}
	db.Close()

	cmd := newSimilarCmd(&rootFlags{asJSON: true})
	cmd.SetArgs([]string{"shared", "--db", dbPath})
	err = cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "matches multiple resource types") {
		t.Fatalf("similar without --type err = %v, want overlap error", err)
	}

	cmd = newSimilarCmd(&rootFlags{asJSON: true})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"shared", "--db", dbPath, "--type", "biz"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("similar with --type: %v", err)
	}

	var got struct {
		SourceType string ` + "`" + `json:"source_type"` + "`" + `
		Similar []struct {
			ID           string ` + "`" + `json:"id"` + "`" + `
			ResourceType string ` + "`" + `json:"resource_type"` + "`" + `
		} ` + "`" + `json:"similar"` + "`" + `
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("parse JSON: %v\n%s", err, out.String())
	}
	if got.SourceType != "biz" {
		t.Fatalf("source_type = %q, want biz", got.SourceType)
	}
	for _, item := range got.Similar {
		if item.ID == "shared" && item.ResourceType == "biz" {
			t.Fatalf("source item was not excluded exactly: %+v", got.Similar)
		}
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "cli", "similar_composite_key_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(inlineTest), 0o644))

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "test", "./internal/cli", "-run", "TestSimilarDisambiguatesOverlappingIDs")
}

func TestLiveFetchWriteThroughCachePopulatesTypedTable(t *testing.T) {
	t.Parallel()

	apiSpec := adsCampaignSpec()
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true}
	require.NoError(t, gen.Generate())

	inlineTest := `package cli

import (
	"context"
	"encoding/json"
	"testing"

	"` + naming.CLI(apiSpec.Name) + `/internal/store"
)

func TestWriteThroughCachePopulatesTypedTable(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	writeThroughCache(context.Background(), "campaigns", json.RawMessage(` + "`" + `[
		{"id":"camp_1","name":"Launch","status":"active","account_id":"acct_1"}
	]` + "`" + `))

	db, err := store.Open(defaultDBPath("ads-pp-cli"))
	if err != nil {
		t.Fatalf("open cache store: %v", err)
	}
	defer db.Close()

	var typedCount int
	var accountID string
	if err := db.DB().QueryRow(` + "`" + `SELECT COUNT(*), COALESCE(MAX(account_id), '') FROM campaigns` + "`" + `).Scan(&typedCount, &accountID); err != nil {
		t.Fatalf("query campaigns: %v", err)
	}
	if typedCount != 1 || accountID != "acct_1" {
		t.Fatalf("typed campaigns = %d/%q, want 1/acct_1", typedCount, accountID)
	}

	writeThroughCache(context.Background(), "events", json.RawMessage(` + "`" + `[
		{"id":"evt_1","name":"Seen"}
	]` + "`" + `))

	var genericCount int
	if err := db.DB().QueryRow(` + "`" + `SELECT COUNT(*) FROM resources WHERE resource_type = 'events'` + "`" + `).Scan(&genericCount); err != nil {
		t.Fatalf("query generic resources: %v", err)
	}
	if genericCount != 1 {
		t.Fatalf("generic events count = %d, want 1", genericCount)
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "cli", "write_through_cache_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(inlineTest), 0o644))

	runGoCommandRequired(t, outputDir, "mod", "tidy")
	runGoCommandRequired(t, outputDir, "test", "-run", "TestWriteThroughCachePopulatesTypedTable", "./internal/cli")
}

// TestGeneratedTypedSingleObjectSkipsEmptyIDForMongoFallback guards the
// typed single-object path: an empty or null canonical id must not prevent a
// valid MongoDB _id from being normalized and used as the row key.
func TestGeneratedTypedSingleObjectSkipsEmptyIDForMongoFallback(t *testing.T) {
	t.Parallel()

	apiSpec := adsCampaignSpec()
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true, MCP: true}
	require.NoError(t, gen.Generate())

	inlineTest := `package cli

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"` + naming.CLI(apiSpec.Name) + `/internal/store"
)

func TestUpsertSingleObjectSkipsEmptyIDForMongoFallback(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatalf("open cache store: %v", err)
	}
	defer db.Close()

	cases := []struct {
		name string
		data string
		want string
	}{
		{
			name: "empty id",
			data: "{\"id\":\"\",\"_id\":{\"$oid\":\"mongo-empty\"},\"name\":\"Empty\"}",
			want: "mongo-empty",
		},
		{
			name: "null id",
			data: "{\"id\":null,\"_id\":\"mongo-null\",\"name\":\"Null\"}",
			want: "mongo-null",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := upsertSingleObject(db, "campaigns", json.RawMessage(tc.data)); err != nil {
				t.Fatalf("upsertSingleObject: %v", err)
			}

			var count int
			if err := db.DB().QueryRow("SELECT COUNT(*) FROM campaigns WHERE id = ?", tc.want).Scan(&count); err != nil {
				t.Fatalf("query typed campaigns: %v", err)
			}
			if count != 1 {
				t.Fatalf("typed campaigns for %q = %d, want 1", tc.want, count)
			}
		})
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "cli", "typed_single_object_id_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(inlineTest), 0o644))

	requireGeneratedCompiles(t, outputDir)
	runGoCommandRequired(t, outputDir, "test", "-run", "TestUpsertSingleObjectSkipsEmptyIDForMongoFallback", "./internal/cli")
}

// TestWriteThroughCacheNonIDPrimaryKeyResponse guards #1439: the previous
// `envelope["id"]` guard silently dropped single-object detail responses
// whose primary key field was named anything other than "id" (PCGS uses
// CertNo, Stripe uses object ids prefixed with their type, many ERP APIs
// use sku / invoiceId / etc.). After the fix the row reaches UpsertBatch
// and the existing resourceIDFieldOverrides path resolves the PK.
func TestLiveFetchWriteThroughCacheNonIDPrimaryKeyResponse(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "pcgs",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/pcgs-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"certs": {
				Description: "Look up coin certs by CertNo",
				Endpoints: map[string]spec.Endpoint{
					// list endpoint triggers typed-table emission (UpsertBatch
					// dispatches to it); lookup endpoint is the single-object
					// detail path the bug fires on at runtime.
					"list": {
						Method:      "GET",
						Path:        "/certs",
						Description: "List recent certs",
						IDField:     "CertNo",
						Response:    spec.ResponseDef{Type: "array", Item: "Cert"},
					},
					"lookup": {
						Method:      "GET",
						Path:        "/certs/{cert_no}",
						Description: "Fetch a single cert by CertNo",
						IDField:     "CertNo",
						Response:    spec.ResponseDef{Type: "object", Item: "Cert"},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"Cert": {
				Fields: []spec.TypeField{
					{Name: "CertNo", Type: "string"},
					{Name: "PCGSNo", Type: "string"},
					{Name: "Grade", Type: "string"},
				},
			},
		},
	}
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true}
	require.NoError(t, gen.Generate())

	inlineTest := `package cli

import (
	"context"
	"encoding/json"
	"testing"

	"` + naming.CLI(apiSpec.Name) + `/internal/store"
)

func TestWriteThroughCacheNonIDPrimaryKey(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	// Single-object detail response keyed by CertNo (not "id"). Before
	// #1439, the envelope["id"] guard caused writeThroughCache to drop
	// this on the floor. After the fix the row reaches UpsertBatch and
	// the resourceIDFieldOverrides mechanism resolves the PK.
	writeThroughCache(context.Background(), "certs", json.RawMessage(` + "`" + `{"CertNo":"12345678","PCGSNo":"7280","Grade":"MS65"}` + "`" + `))

	db, err := store.Open(defaultDBPath("pcgs-pp-cli"))
	if err != nil {
		t.Fatalf("open cache store: %v", err)
	}
	defer db.Close()

	var typedCount int
	if err := db.DB().QueryRow(` + "`" + `SELECT COUNT(*) FROM certs WHERE id = '12345678'` + "`" + `).Scan(&typedCount); err != nil {
		t.Fatalf("query certs: %v", err)
	}
	if typedCount != 1 {
		t.Fatalf("typed certs count = %d, want 1 (non-id primary key was dropped)", typedCount)
	}
}

// TestWriteThroughCacheSkipsEmptyListEnvelope guards the tighter
// single-object branch from misfiring on list responses whose array
// happened to be empty. {"items": []} must NOT write a row keyed by
// the entire envelope; the existing wrapper-key loop already handled
// this implicitly and the relaxed guard must preserve the invariant.
func TestWriteThroughCacheSkipsEmptyListEnvelope(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	writeThroughCache(context.Background(), "certs", json.RawMessage(` + "`" + `{"items": []}` + "`" + `))

	db, err := store.Open(defaultDBPath("pcgs-pp-cli"))
	if err != nil {
		t.Fatalf("open cache store: %v", err)
	}
	defer db.Close()

	var count int
	if err := db.DB().QueryRow(` + "`" + `SELECT COUNT(*) FROM certs` + "`" + `).Scan(&count); err != nil {
		t.Fatalf("query certs: %v", err)
	}
	if count != 0 {
		t.Fatalf("certs count after empty-list envelope = %d, want 0 (envelope must not be upserted as a single object)", count)
	}
}

// TestWriteThroughCacheCachesObjectWithListWrapperFieldName guards the
// list-envelope guard from a field-name collision: a detail object whose
// own field happens to be named "data" / "results" / "items" with a
// scalar value (not an array) is a regular response, not an empty list
// envelope, and must still be cached. Skipping it would be a regression
// from the prior envelope["id"] path.
func TestWriteThroughCacheCachesObjectWithListWrapperFieldName(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	// "data" key is present but holds a string. Old code would have written
	// this via the id guard; new guard must still write it because the
	// wrapper key isn't a list.
	writeThroughCache(context.Background(), "certs", json.RawMessage(` + "`" + `{"CertNo":"55555","data":"opaque-token","Grade":"AU58"}` + "`" + `))

	db, err := store.Open(defaultDBPath("pcgs-pp-cli"))
	if err != nil {
		t.Fatalf("open cache store: %v", err)
	}
	defer db.Close()

	var count int
	if err := db.DB().QueryRow(` + "`" + `SELECT COUNT(*) FROM certs WHERE id = '55555'` + "`" + `).Scan(&count); err != nil {
		t.Fatalf("query certs: %v", err)
	}
	if count != 1 {
		t.Fatalf("certs count after field-name-collision response = %d, want 1 (scalar-valued wrapper-named field must not trip the list-envelope skip)", count)
	}
}

// TestWriteThroughCacheCachesObjectWithNullWrapperFieldName guards the
// specific JSON-null case Greptile flagged: json.Unmarshal("null", &arr)
// succeeds with arr=nil, so without an explicit arr != nil check the
// guard would misclassify {"CertNo":"x","items":null} as an empty-list
// envelope and silently drop the row.
func TestWriteThroughCacheCachesObjectWithNullWrapperFieldName(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	writeThroughCache(context.Background(), "certs", json.RawMessage(` + "`" + `{"CertNo":"77777","items":null,"Grade":"PR70"}` + "`" + `))

	db, err := store.Open(defaultDBPath("pcgs-pp-cli"))
	if err != nil {
		t.Fatalf("open cache store: %v", err)
	}
	defer db.Close()

	var count int
	if err := db.DB().QueryRow(` + "`" + `SELECT COUNT(*) FROM certs WHERE id = '77777'` + "`" + `).Scan(&count); err != nil {
		t.Fatalf("query certs: %v", err)
	}
	if count != 1 {
		t.Fatalf("certs count after null-wrapper-field response = %d, want 1 (JSON null is not an empty array)", count)
	}
}

// TestWriteThroughCacheCachesObjectWithEmptyListWrapperAndOtherFields
// covers the multi-key case Greptile flagged in round 3: a detail object
// with real per-row fields PLUS a wrapper-named field that happens to be
// an empty array. The skip branch must only fire when EVERY top-level
// key is a list wrapper or known pagination metadata.
func TestWriteThroughCacheCachesObjectWithEmptyListWrapperAndOtherFields(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	writeThroughCache(context.Background(), "certs", json.RawMessage(` + "`" + `{"CertNo":"88888","items":[],"Grade":"PR69"}` + "`" + `))

	db, err := store.Open(defaultDBPath("pcgs-pp-cli"))
	if err != nil {
		t.Fatalf("open cache store: %v", err)
	}
	defer db.Close()

	var count int
	if err := db.DB().QueryRow(` + "`" + `SELECT COUNT(*) FROM certs WHERE id = '88888'` + "`" + `).Scan(&count); err != nil {
		t.Fatalf("query certs: %v", err)
	}
	if count != 1 {
		t.Fatalf("certs count after detail-with-empty-wrapper-field response = %d, want 1 (envelope has real per-row fields and must be cached)", count)
	}
}

func TestWriteThroughCacheNestedDataEnvelope(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	writeThroughCache(context.Background(), "certs", json.RawMessage(` + "`" + `{
		"success": true,
		"warnings": [{"code": "slow-page"}],
		"data": {
			"certs": [
				{"CertNo":"90001","Grade":"MS65"},
				{"CertNo":"90002","Grade":"MS66"}
			],
			"pagination": {"has_more": false}
		}
	}` + "`" + `))

	db, err := store.Open(defaultDBPath("pcgs-pp-cli"))
	if err != nil {
		t.Fatalf("open cache store: %v", err)
	}
	defer db.Close()

	var count int
	if err := db.DB().QueryRow(` + "`" + `SELECT COUNT(*) FROM certs WHERE id IN ('90001', '90002')` + "`" + `).Scan(&count); err != nil {
		t.Fatalf("query certs: %v", err)
	}
	if count != 2 {
		t.Fatalf("certs count after nested data envelope = %d, want 2", count)
	}
}

func TestWriteThroughCacheSkipsMetadataErrorArray(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	writeThroughCache(context.Background(), "certs", json.RawMessage(` + "`" + `{
		"success": true,
		"errors": [{"code": "deprecation"}],
		"warnings": [{"code": "slow-page"}],
		"data": null
	}` + "`" + `))

	db, err := store.Open(defaultDBPath("pcgs-pp-cli"))
	if err != nil {
		t.Fatalf("open cache store: %v", err)
	}
	defer db.Close()

	var count int
	if err := db.DB().QueryRow(` + "`" + `SELECT COUNT(*) FROM certs` + "`" + `).Scan(&count); err != nil {
		t.Fatalf("query certs: %v", err)
	}
	if count != 0 {
		t.Fatalf("certs count after metadata error array envelope = %d, want 0", count)
	}
}

func TestWriteThroughSingleArraySiblingSkipsPrimitiveArrays(t *testing.T) {
	envelope := map[string]json.RawMessage{
		"ids":    json.RawMessage(` + "`" + `[1, 2, 3]` + "`" + `),
		"cursor": json.RawMessage(` + "`" + `"next"` + "`" + `),
	}
	items, ok := extractWriteThroughSingleArraySibling(envelope, decodeWriteThroughNonEmptyArray)
	if ok || len(items) != 0 {
		t.Fatalf("primitive array sibling = %d/%v, want no extracted resource items", len(items), ok)
	}
}

func TestWriteThroughCacheCachesObjectWithChildArray(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	writeThroughCache(context.Background(), "certs", json.RawMessage(` + "`" + `{
		"CertNo":"91000",
		"line_items":[{"id":"li_1"}],
		"Grade":"MS64"
	}` + "`" + `))

	db, err := store.Open(defaultDBPath("pcgs-pp-cli"))
	if err != nil {
		t.Fatalf("open cache store: %v", err)
	}
	defer db.Close()

	var count int
	if err := db.DB().QueryRow(` + "`" + `SELECT COUNT(*) FROM certs WHERE id = '91000'` + "`" + `).Scan(&count); err != nil {
		t.Fatalf("query certs: %v", err)
	}
	if count != 1 {
		t.Fatalf("certs count after child-array detail object = %d, want 1", count)
	}
}

func TestWriteThroughCacheSkipsNestedEmptyListEnvelope(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	writeThroughCache(context.Background(), "certs", json.RawMessage(` + "`" + `{
		"success": true,
		"data": {
			"certs": [],
			"pagination": {"has_more": false}
		}
	}` + "`" + `))

	db, err := store.Open(defaultDBPath("pcgs-pp-cli"))
	if err != nil {
		t.Fatalf("open cache store: %v", err)
	}
	defer db.Close()

	var count int
	if err := db.DB().QueryRow(` + "`" + `SELECT COUNT(*) FROM certs` + "`" + `).Scan(&count); err != nil {
		t.Fatalf("query certs: %v", err)
	}
	if count != 0 {
		t.Fatalf("certs count after nested empty-list envelope = %d, want 0", count)
	}
}

// TestWriteThroughCacheSkipsListEnvelopeWithPaginationMetadata guards the
// flip side: a real list envelope with pagination metadata fields
// (next_cursor, has_more, etc.) plus an empty array must still skip
// the single-object upsert path. The metadata allowlist is what keeps
// these envelopes recognized as lists.
func TestWriteThroughCacheSkipsListEnvelopeWithPaginationMetadata(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	writeThroughCache(context.Background(), "certs", json.RawMessage(` + "`" + `{"items":[],"next_cursor":"","has_more":false}` + "`" + `))

	db, err := store.Open(defaultDBPath("pcgs-pp-cli"))
	if err != nil {
		t.Fatalf("open cache store: %v", err)
	}
	defer db.Close()

	var count int
	if err := db.DB().QueryRow(` + "`" + `SELECT COUNT(*) FROM certs` + "`" + `).Scan(&count); err != nil {
		t.Fatalf("query certs: %v", err)
	}
	if count != 0 {
		t.Fatalf("certs count after list-envelope-with-metadata response = %d, want 0 (no real per-row data, must skip)", count)
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "cli", "write_through_cache_non_id_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(inlineTest), 0o644))

	runGoCommandRequired(t, outputDir, "mod", "tidy")
	runGoCommandRequired(t, outputDir, "test", "-run", "TestWriteThroughCacheNonIDPrimaryKey|TestWriteThroughCacheSkipsEmptyListEnvelope|TestWriteThroughCacheCachesObjectWithListWrapperFieldName|TestWriteThroughCacheCachesObjectWithNullWrapperFieldName|TestWriteThroughCacheCachesObjectWithEmptyListWrapperAndOtherFields|TestWriteThroughCacheNestedDataEnvelope|TestWriteThroughCacheSkipsMetadataErrorArray|TestWriteThroughSingleArraySiblingSkipsPrimitiveArrays|TestWriteThroughCacheCachesObjectWithChildArray|TestWriteThroughCacheSkipsNestedEmptyListEnvelope|TestWriteThroughCacheSkipsListEnvelopeWithPaginationMetadata", "./internal/cli")
}

func TestSyncDiscriminatorDispatchRoutesMixedItemsToTypedTables(t *testing.T) {
	t.Parallel()

	typedListEndpoint := func(path string) spec.Endpoint {
		// Response.Item drives typed-column emission via the TypedEntity
		// Types entry below. Without it the discriminator-routed tables
		// would degrade to id/data/synced_at and the dispatch test would
		// have nowhere to write rows.
		return spec.Endpoint{
			Method:      "GET",
			Path:        path,
			Description: "List typed entities",
			Response:    spec.ResponseDef{Type: "array", Item: "TypedEntity"},
		}
	}

	apiSpec := &spec.APISpec{
		Name:    "mixednet",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/mixednet-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"network_entities": {
				Description: "Mixed network entities",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/network-entities",
						Description: "List mixed network entities",
						Response:    spec.ResponseDef{Type: "array", Item: "NetworkEntity"},
						Params: []spec.Param{
							{Name: "limit", Type: "integer"},
							{Name: "cursor", Type: "string"},
						},
						Pagination: &spec.Pagination{CursorParam: "cursor", LimitParam: "limit"},
					},
				},
			},
			"workspaces": {
				Description: "Workspaces",
				Endpoints:   map[string]spec.Endpoint{"list": typedListEndpoint("/workspaces")},
			},
			"collections": {
				Description: "Collections",
				Endpoints:   map[string]spec.Endpoint{"list": typedListEndpoint("/collections")},
			},
			"teams": {
				Description: "Teams",
				Endpoints:   map[string]spec.Endpoint{"list": typedListEndpoint("/teams")},
			},
		},
		Types: map[string]spec.TypeDef{
			"NetworkEntity": {
				Fields: []spec.TypeField{
					{Name: "type", Type: "string", Enum: []string{"workspace", "collection", "team"}},
					{Name: "id", Type: "string"},
				},
			},
			"TypedEntity": {
				Fields: []spec.TypeField{
					{Name: "id", Type: "string"},
					{Name: "type", Type: "string"},
					{Name: "name", Type: "string"},
					{Name: "created_at", Type: "string", Format: "date-time"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, gen.Generate())

	syncSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	src := string(syncSrc)
	assert.Regexp(t, `"workspace":\s+"workspaces"`, src)
	assert.Contains(t, src, `upsertResourceBatch(db, resource, items)`)

	inlineTest := fmt.Sprintf(`package cli

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"%s/internal/store"
)

func TestUpsertResourceBatchRoutesDiscriminatorItems(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatalf("open: %%v", err)
	}
	defer s.Close()

	items := []json.RawMessage{
		json.RawMessage(`+"`"+`{"type":"workspace","id":"w1","name":"Workspace","created_at":"2026-01-01T00:00:00Z"}`+"`"+`),
		json.RawMessage(`+"`"+`{"type":"collection","id":"c1","name":"Collection","created_at":"2026-01-01T00:00:00Z"}`+"`"+`),
		json.RawMessage(`+"`"+`{"type":"team","id":"t1","name":"Team","created_at":"2026-01-01T00:00:00Z"}`+"`"+`),
	}
	stored, extractFailures, typedFailures, err := upsertResourceBatch(s, "network_entities", items)
	if err != nil {
		t.Fatalf("upsertResourceBatch: %%v", err)
	}
	if stored != len(items) || extractFailures != 0 || typedFailures != 0 {
		t.Fatalf("stored/extractFailures/typedFailures = %%d/%%d/%%d, want %%d/0/0", stored, extractFailures, typedFailures, len(items))
	}

	for _, table := range []string{"workspaces", "collections", "teams"} {
		var count int
		if err := s.DB().QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil {
			t.Fatalf("count %%s: %%v", table, err)
		}
		if count != 1 {
			t.Fatalf("%%s count = %%d, want 1", table, count)
		}
	}
}
`, naming.CLI(apiSpec.Name))
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "sync_discriminator_test.go"), []byte(inlineTest), 0o644))

	runGoCommandRequired(t, outputDir, "mod", "tidy")
	runGoCommandRequired(t, outputDir, "test", "./internal/cli", "./internal/store")
}

func TestGenerateStoreBackfillsIndexedColumnsOnUpgrade(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "indexedupgrade",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/indexedupgrade-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"emails": {
				Description: "Manage emails",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/emails",
						Description: "List emails",
						Response:    spec.ResponseDef{Type: "array", Item: "Email"},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"Email": {
				Fields: []spec.TypeField{
					{Name: "id", Type: "string"},
					{Name: "email_id", Type: "string"},
					{Name: "name", Type: "string"},
					{Name: "description", Type: "string"},
					{Name: "created_at", Type: "string", Format: "date-time"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true}
	require.NoError(t, gen.Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	src := string(storeSrc)
	assert.Contains(t, src, `{table: "emails", column: "email_id", decl: "TEXT"}`)
	assert.Contains(t, src, `{table: "emails", column: "created_at", decl: "DATETIME"}`)

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "test", "./internal/store")
}

func TestGenerateStoreQuotesNumericTableAndDerivedIdentifiers(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "numericstore",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/numericstore-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"0": {
				Description: "Manage numeric resources",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/0",
						Description: "List numeric resources",
						Response:    spec.ResponseDef{Type: "array", Item: "Numeric"},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"Numeric": {
				Fields: []spec.TypeField{
					{Name: "id", Type: "string"},
					{Name: "replay_id", Type: "string"},
					{Name: "name", Type: "string"},
					{Name: "description", Type: "string"},
					{Name: "message", Type: "string"},
					{Name: "created_at", Type: "string", Format: "date-time"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true}
	require.NoError(t, gen.Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	src := string(storeSrc)
	assert.Contains(t, src, `CREATE TABLE IF NOT EXISTS "0"`)
	assert.Contains(t, src, `CREATE VIRTUAL TABLE IF NOT EXISTS "0_fts"`)
	assert.Contains(t, src, `CREATE TRIGGER IF NOT EXISTS "0_ai"`)
	assert.Contains(t, src, `content='0'`)
	assert.NotContains(t, src, "func (s *Store) upsert0Tx(")
	assert.Contains(t, src, "func (s *Store) upsertV0Tx(")

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "test", "./internal/store")
}

// --- Unit 7: Feature Verification Tests ---

func generatePetstore(t *testing.T) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "openapi", "petstore.yaml"))
	require.NoError(t, err)

	apiSpec, err := openapi.Parse(data)
	require.NoError(t, err)

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	return outputDir
}

func TestGeneratedOutput_HasSelectFlag(t *testing.T) {
	t.Parallel()

	outputDir := generatePetstore(t)
	rootGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "root.go"))
	require.NoError(t, err)
	assert.True(t, strings.Contains(string(rootGo), "select"), "root.go should contain the --select flag")
}

func TestGeneratedRootTimeoutDefaultIs60s(t *testing.T) {
	t.Parallel()

	outputDir := generatePetstore(t)
	rootGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "root.go"))
	require.NoError(t, err)
	assert.Contains(t, string(rootGo), `rootCmd.PersistentFlags().DurationVar(&flags.timeout, "timeout", 60*time.Second, "Request timeout")`)
}

func TestGeneratedOutput_HasErrorHints(t *testing.T) {
	t.Parallel()

	outputDir := generatePetstore(t)
	helpersGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
	require.NoError(t, err)
	assert.True(t, strings.Contains(string(helpersGo), "hint:"), "helpers.go should contain error hints")
}

func TestGeneratedOutput_HasGenerationComment(t *testing.T) {
	t.Parallel()

	outputDir := generatePetstore(t)
	// Find the actual cmd directory (name derived from spec title)
	entries, err := os.ReadDir(filepath.Join(outputDir, "cmd"))
	require.NoError(t, err)
	require.NotEmpty(t, entries, "cmd/ should have at least one subdirectory")
	mainGo, err := os.ReadFile(filepath.Join(outputDir, "cmd", entries[0].Name(), "main.go"))
	require.NoError(t, err)
	assert.True(t, strings.Contains(string(mainGo), "Generated by CLI Printing Press"), "main.go should contain generation comment")
}

func TestGeneratedOutput_READMEHasQuickStart(t *testing.T) {
	t.Parallel()

	outputDir := generatePetstore(t)
	readme, err := os.ReadFile(filepath.Join(outputDir, "README.md"))
	require.NoError(t, err)
	content := string(readme)
	assert.Contains(t, content, "Quick Start")
	assert.Contains(t, content, "Output Formats")
	assert.Contains(t, content, "Agent Usage")
}

func TestGeneratedOutput_READMESourcesSection(t *testing.T) {
	t.Parallel()

	minSpec := &spec.APISpec{
		Name:    "testapi",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "api_key", Header: "X-Api-Key", EnvVars: []string{"TESTAPI_API_KEY"}},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/testapi-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"items": {Description: "Items", Endpoints: map[string]spec.Endpoint{
				"list": {Method: "GET", Path: "/items", Description: "List items"},
			}},
		},
	}

	t.Run("sources section appears with 2+ sources", func(t *testing.T) {
		outputDir := filepath.Join(t.TempDir(), "testapi-pp-cli")
		gen := New(minSpec, outputDir)
		gen.Sources = []ReadmeSource{
			{Name: "big-tool", URL: "https://github.com/org/big-tool", Language: "python", Stars: 5000},
			{Name: "small-tool", URL: "https://github.com/org/small-tool", Language: "go", Stars: 100},
		}
		require.NoError(t, gen.Generate())

		readme, err := os.ReadFile(filepath.Join(outputDir, "README.md"))
		require.NoError(t, err)
		content := string(readme)
		assert.Contains(t, content, "## Sources & Inspiration")
		assert.Contains(t, content, "[**big-tool**](https://github.com/org/big-tool)")
		assert.Contains(t, content, "5000 stars")
		assert.Contains(t, content, "[**small-tool**](https://github.com/org/small-tool)")
	})

	t.Run("sources section omitted with 0-1 sources", func(t *testing.T) {
		outputDir := filepath.Join(t.TempDir(), "testapi-pp-cli")
		gen := New(minSpec, outputDir)
		gen.Sources = []ReadmeSource{
			{Name: "only-one", URL: "https://github.com/org/only-one", Language: "go", Stars: 50},
		}
		require.NoError(t, gen.Generate())

		readme, err := os.ReadFile(filepath.Join(outputDir, "README.md"))
		require.NoError(t, err)
		assert.NotContains(t, string(readme), "Sources & Inspiration")
	})

	t.Run("sources section omitted with no sources", func(t *testing.T) {
		outputDir := filepath.Join(t.TempDir(), "testapi-pp-cli")
		gen := New(minSpec, outputDir)
		require.NoError(t, gen.Generate())

		readme, err := os.ReadFile(filepath.Join(outputDir, "README.md"))
		require.NoError(t, err)
		assert.NotContains(t, string(readme), "Sources & Inspiration")
	})

	t.Run("discovery pages shown even with 0 sources", func(t *testing.T) {
		outputDir := filepath.Join(t.TempDir(), "testapi-pp-cli")
		gen := New(minSpec, outputDir)
		gen.DiscoveryPages = []string{"https://example.com/app", "https://example.com/dashboard"}
		require.NoError(t, gen.Generate())

		readme, err := os.ReadFile(filepath.Join(outputDir, "README.md"))
		require.NoError(t, err)
		content := string(readme)
		assert.Contains(t, content, "## Sources & Inspiration")
		assert.Contains(t, content, "https://example.com/app")
		assert.Contains(t, content, "https://example.com/dashboard")
		assert.Contains(t, content, "Discovery")
	})

	t.Run("source with missing language omits language", func(t *testing.T) {
		outputDir := filepath.Join(t.TempDir(), "testapi-pp-cli")
		gen := New(minSpec, outputDir)
		gen.Sources = []ReadmeSource{
			{Name: "tool-a", URL: "https://github.com/org/a", Stars: 100},
			{Name: "tool-b", URL: "https://github.com/org/b", Language: "go", Stars: 50},
		}
		require.NoError(t, gen.Generate())

		readme, err := os.ReadFile(filepath.Join(outputDir, "README.md"))
		require.NoError(t, err)
		content := string(readme)
		assert.Contains(t, content, "[**tool-a**](https://github.com/org/a)")
		assert.NotContains(t, content, "tool-a**](https://github.com/org/a) — ")
	})

	t.Run("section appears before Generated by footer", func(t *testing.T) {
		outputDir := filepath.Join(t.TempDir(), "testapi-pp-cli")
		gen := New(minSpec, outputDir)
		gen.Sources = []ReadmeSource{
			{Name: "a", URL: "https://github.com/org/a", Stars: 100},
			{Name: "b", URL: "https://github.com/org/b", Stars: 50},
		}
		require.NoError(t, gen.Generate())

		readme, err := os.ReadFile(filepath.Join(outputDir, "README.md"))
		require.NoError(t, err)
		content := string(readme)
		sourcesIdx := strings.Index(content, "Sources & Inspiration")
		footerIdx := strings.Index(content, "Generated by")
		assert.Greater(t, footerIdx, sourcesIdx, "Sources section should appear before Generated by footer")
	})
}

func TestGeneratedOutput_READMENovelFeaturesSection(t *testing.T) {
	t.Parallel()

	minSpec := &spec.APISpec{
		Name:    "testapi",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "api_key", Header: "X-Api-Key", EnvVars: []string{"TESTAPI_API_KEY"}},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/testapi-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"items": {Description: "Items", Endpoints: map[string]spec.Endpoint{
				"list": {Method: "GET", Path: "/items", Description: "List items"},
			}},
		},
	}

	t.Run("section appears with novel features", func(t *testing.T) {
		outputDir := filepath.Join(t.TempDir(), "testapi-pp-cli")
		gen := New(minSpec, outputDir)
		gen.NovelFeatures = []NovelFeature{
			{Name: "Health dashboard", Command: "health", Description: "See scheduling health metrics at a glance", Rationale: "Requires correlating bookings and schedules in the local store"},
			{Name: "Stale triage", Command: "triage", Description: "Find unconfirmed bookings older than N days", Rationale: "No existing tool offers batch triage"},
		}
		require.NoError(t, gen.Generate())

		readme, err := os.ReadFile(filepath.Join(outputDir, "README.md"))
		require.NoError(t, err)
		content := string(readme)
		assert.Contains(t, content, "## Unique Features")
		assert.Contains(t, content, "**`health`**")
		assert.Contains(t, content, "**`triage`**")
		assert.Contains(t, content, "See scheduling health metrics at a glance")
	})

	t.Run("section absent with no novel features", func(t *testing.T) {
		outputDir := filepath.Join(t.TempDir(), "testapi-pp-cli")
		gen := New(minSpec, outputDir)
		require.NoError(t, gen.Generate())

		readme, err := os.ReadFile(filepath.Join(outputDir, "README.md"))
		require.NoError(t, err)
		assert.NotContains(t, string(readme), "Unique Features")
	})

	t.Run("single novel feature still renders section", func(t *testing.T) {
		outputDir := filepath.Join(t.TempDir(), "testapi-pp-cli")
		gen := New(minSpec, outputDir)
		gen.NovelFeatures = []NovelFeature{
			{Name: "Health dashboard", Command: "health", Description: "Metrics at a glance", Rationale: "Local data only"},
		}
		require.NoError(t, gen.Generate())

		readme, err := os.ReadFile(filepath.Join(outputDir, "README.md"))
		require.NoError(t, err)
		assert.Contains(t, string(readme), "## Unique Features")
	})

	t.Run("novel features appear before usage", func(t *testing.T) {
		outputDir := filepath.Join(t.TempDir(), "testapi-pp-cli")
		gen := New(minSpec, outputDir)
		gen.NovelFeatures = []NovelFeature{
			{Name: "Health dashboard", Command: "health", Description: "Metrics", Rationale: "Local data"},
		}
		require.NoError(t, gen.Generate())

		readme, err := os.ReadFile(filepath.Join(outputDir, "README.md"))
		require.NoError(t, err)
		content := string(readme)
		novelIdx := strings.Index(content, "Unique Features")
		usageIdx := strings.Index(content, "## Usage")
		assert.Greater(t, usageIdx, novelIdx, "Unique Features should appear before Usage")
	})
}

func TestGeneratedOutput_MutatingCommandsHaveEnvelope(t *testing.T) {
	t.Parallel()

	outputDir := generatePetstore(t)

	// POST command should have confirmation envelope
	addGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "pet_add.go"))
	require.NoError(t, err)
	content := string(addGo)
	assert.Contains(t, content, `envelope := map[string]any{`)
	assert.Contains(t, content, `"action":`)
	assert.Contains(t, content, `"resource":`)
	assert.Contains(t, content, `"status":   statusCode`)
	// Mutate envelope's success depends on HTTP status AND the absence of a
	// body-level partial-failure (e.g. Google Ads partialFailureError), unless
	// the caller opted in via --allow-partial-failure (flags.allowPartialFailure)
	// in which case the envelope agrees with the exit-code 0.
	assert.Contains(t, content, `"success":  statusCode >= 200 && statusCode < 300 && (partialFailure == nil || flags.allowPartialFailure)`)
	// Detection runs before any output-mode branch so the exit code is
	// consistent across table, JSON envelope, and raw output paths.
	assert.Contains(t, content, `detectPartialFailure(data)`)
	// --allow-partial-failure downgrades the typed exit (code 6) to a warning.
	assert.Contains(t, content, `flags.allowPartialFailure`)
	assert.Contains(t, content, `partialFailureErr(`)

	// The generated helpers.go must carry the detection helper, the
	// typed-exit constructor, and the structured report shape. These are
	// what makes the partial-failure path machine-readable; if any goes
	// missing on regen the silent-swallow regression returns.
	helpersGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
	require.NoError(t, err)
	helpersContent := string(helpersGo)
	assert.Contains(t, helpersContent, `func detectPartialFailure(`)
	assert.Contains(t, helpersContent, `func partialFailureErr(`)
	assert.Contains(t, helpersContent, `type partialFailureReport struct`)
	assert.Contains(t, helpersContent, `&cliError{code: 6, err: err}`)

	// Root.go must expose the --allow-partial-failure persistent flag and
	// the matching rootFlags field.
	rootGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "root.go"))
	require.NoError(t, err)
	rootContent := string(rootGo)
	assert.Contains(t, rootContent, `allow-partial-failure`)
	assert.Regexp(t, regexp.MustCompile(`allowPartialFailure\s+bool`), rootContent)

	// Envelope fires on --json and on piped output, but explicit format flags
	// (--csv, --quiet, --plain) opt out of the auto-JSON path so piped agents
	// that asked for a non-JSON format actually get it.
	assert.Contains(t, content, `flags.asJSON || (!isTerminal(cmd.OutOrStdout()) && !flags.csv && !flags.quiet && !flags.plain)`)

	// --quiet is respected before envelope output
	assert.Contains(t, content, "if flags.quiet {")

	// --select and --compact are applied to inner data before wrapping in
	// envelope; collection envelopes are unwrapped first so rows nest once.
	assert.Contains(t, content, "filtered := unwrapSingleKeyArray(data)")
	assert.Contains(t, content, "compactFields(filtered,")
	assert.Contains(t, content, "filterFieldsChecked(filtered, flags.selectFields)")
	assert.Contains(t, content, "selectErrorForDryRun(selectErr, flags, data)")
	assert.Contains(t, content, `json.Unmarshal(filtered, &parsed)`)

	// Envelope bypasses printOutputWithFlags to avoid double-filtering, then
	// adopts the platform metadata wrapper before the final structured write.
	assert.Contains(t, content, `wrapPlatformStructuredOutput(json.RawMessage(envelopeJSON), flags, resultKey, true)`)
	assert.Contains(t, content, `printOutput(cmd.OutOrStdout(), structured, true)`)

	// After a successful print, disallowed partial failure (exit 6) must
	// beat --select all-miss (exit 2). Mutations that partially fail keep
	// exit 6 even when every --select path misses.
	printIdx := strings.Index(content, `if perr := printOutput(cmd.OutOrStdout(), structured, true); perr != nil`)
	require.GreaterOrEqual(t, printIdx, 0, "envelope path must print structured output")
	afterPrint := content[printIdx:]
	partialIdx := strings.Index(afterPrint, `return partialFailureErr(`)
	selectIdx := strings.Index(afterPrint, `return selectErr`)
	require.GreaterOrEqual(t, partialIdx, 0, "envelope path must return partialFailureErr")
	require.GreaterOrEqual(t, selectIdx, 0, "envelope path must return selectErr")
	assert.Less(t, partialIdx, selectIdx, "partialFailure (exit 6) must precede selectErr (exit 2)")

	fallthroughPrint := strings.Index(content, `printErr := printOutputWithFlagsMeta(`)
	require.GreaterOrEqual(t, fallthroughPrint, 0, "mutate fall-through must print via printOutputWithFlagsMeta")
	afterFallthrough := content[fallthroughPrint:]
	fallPartial := strings.Index(afterFallthrough, `return partialFailureErr(`)
	fallPrintErr := strings.Index(afterFallthrough, `return printErr`)
	require.GreaterOrEqual(t, fallPartial, 0, "mutate fall-through must return partialFailureErr")
	require.GreaterOrEqual(t, fallPrintErr, 0, "mutate fall-through must return printErr")
	assert.Less(t, fallPartial, fallPrintErr, "partialFailure (exit 6) must precede printErr/selectErr on fall-through")

	// A completed dry run reports success and does not invent an HTTP status.
	// verify_noop still forces success false; that assignment must not be the
	// dry-run override.
	assert.Contains(t, content, `flags.dryRun`)
	assert.Contains(t, content, `markCompletedDryRun(envelope)`)
	assert.NotContains(t, content, `envelope["status"] = 0`)
	assert.NotContains(t, content, "envelope[\"dry_run\"] = true\n\t\t\t\t\tenvelope[\"status\"] = 0\n\t\t\t\t\tenvelope[\"success\"] = false")

	requireGeneratedCompiles(t, outputDir)
}

// TestGeneratedOutput_PartialFailureDetectionRuntime drops a runtime
// test into the generated CLI module and executes go test against the
// emitted detectPartialFailure helper. This is the load-bearing
// safeguard: the per-string assertions above prove the strings are
// emitted, but only running the generated code proves the detector
// actually identifies a Google-Ads-style partialFailureError body,
// extracts results[].resourceName, and returns nil on a clean 2xx.
//
// The fixture mirrors the shape the Google Ads API returns for a
// `campaigns:mutate` call where partial_failure=true and at least one
// operation failed.
func TestGeneratedOutput_PartialFailureDetectionRuntime(t *testing.T) {
	t.Parallel()

	outputDir := generatePetstore(t)

	// Place the runtime test alongside helpers.go in the generated
	// internal/cli package so it can call the unexported detector.
	runtimeTest := `package cli

import (
	"encoding/json"
	"testing"
)

func TestDetectPartialFailure_GoogleAdsBatchShape(t *testing.T) {
	body := []byte(` + "`" + `{
		"results": [
			{"resourceName": "customers/123/campaigns/1"},
			{"resourceName": "customers/123/campaigns/2"}
		],
		"partialFailureError": {
			"code": 3,
			"message": "Some operations failed",
			"details": [
				{"errors": [{"errorCode": {"campaignError": "DUPLICATE_NAME"}}]}
			]
		}
	}` + "`" + `)
	got := detectPartialFailure(body)
	if got == nil {
		t.Fatalf("expected partialFailureReport, got nil")
	}
	if got.Field != "partialFailureError" {
		t.Errorf("Field = %q, want %q", got.Field, "partialFailureError")
	}
	if got.Code != 3 {
		t.Errorf("Code = %d, want 3", got.Code)
	}
	if got.Message != "Some operations failed" {
		t.Errorf("Message = %q, want %q", got.Message, "Some operations failed")
	}
	if len(got.ResourceNames) != 2 {
		t.Fatalf("ResourceNames length = %d, want 2", len(got.ResourceNames))
	}
	if got.ResourceNames[0] != "customers/123/campaigns/1" {
		t.Errorf("ResourceNames[0] = %q", got.ResourceNames[0])
	}
	// Report must round-trip to the envelope shape. Marshalling here
	// asserts the json tags match what mutate-envelope consumers expect.
	out, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("json.Marshal(report): %v", err)
	}
	var roundTrip map[string]any
	if err := json.Unmarshal(out, &roundTrip); err != nil {
		t.Fatalf("json.Unmarshal(report): %v", err)
	}
	if roundTrip["field"] != "partialFailureError" {
		t.Errorf("round-trip field = %v", roundTrip["field"])
	}
	if rn, _ := roundTrip["resource_names"].([]any); len(rn) != 2 {
		t.Errorf("round-trip resource_names = %v", roundTrip["resource_names"])
	}
}

func TestDetectPartialFailure_CleanResponseReturnsNil(t *testing.T) {
	body := []byte(` + "`" + `{"results": [{"resourceName": "customers/123/campaigns/1"}]}` + "`" + `)
	if got := detectPartialFailure(body); got != nil {
		t.Errorf("expected nil for clean response, got %+v", got)
	}
}

func TestDetectPartialFailure_EmptyErrorObjectIgnored(t *testing.T) {
	// Some servers return an empty partialFailureError{} when
	// partial_failure mode was not enabled. Empty code + empty message
	// must not flag a partial failure or callers exit non-zero on
	// every batch.
	body := []byte(` + "`" + `{"results": [], "partialFailureError": {}}` + "`" + `)
	if got := detectPartialFailure(body); got != nil {
		t.Errorf("expected nil for empty partialFailureError, got %+v", got)
	}
}

func TestDetectPartialFailure_PartialFailureErrTypedExitCode(t *testing.T) {
	// partialFailureErr must wrap with the typed exit code (6) so the
	// CLI's ExitCode() emits a distinguishable code; HTTP failures use
	// apiErr (5), so 6 stays reserved for partial-failure semantics.
	err := partialFailureErr(&jsonSyntaxStub{msg: "x"})
	if got := ExitCode(err); got != 6 {
		t.Errorf("ExitCode = %d, want 6", got)
	}
}

type jsonSyntaxStub struct{ msg string }

func (e *jsonSyntaxStub) Error() string { return e.msg }
`
	testPath := filepath.Join(outputDir, "internal", "cli", "partialfailure_runtime_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(runtimeTest), 0o644))

	runGoCommand(t, outputDir, "test", "-run", "TestDetectPartialFailure", "./internal/cli")
}

// TestCompactListFieldsPreservesUnknownShapes pins the contracts that keep
// `--agent` / `--compact` from silently emitting {} or partial-strip rows
// for records that don't match the canonical id/name/title allowlist:
//
//  1. The static allow-list covers canonical scalars (price/fare/locale/code/...).
//  2. A data-driven extension keeps any non-blocklisted key present in
//     80%+ of rows, so hand-written novel commands whose output keys
//     aren't on the allow-list (object_name, match_key, snippet, series,
//     metrics) survive projection.
//  3. Verbose fields (description, body, ...) are excluded from the
//     extension regardless of frequency.
//  4. A per-item fallback preserves the original item when no key matches.
//
// Pinned at the template level because the helper renders into every
// printed CLI's helpers.go and a per-fixture assertion would miss future
// copies that drift in.
func TestCompactListFieldsPreservesUnknownShapes(t *testing.T) {
	t.Parallel()

	path := filepath.Join("templates", "helpers.go.tmpl")
	data, err := os.ReadFile(path)
	require.NoError(t, err, "template must exist: %s", path)
	body := string(data)

	assert.Contains(t, body, "if len(compact) == 0 {",
		"compactListFields must preserve the original item when no keep keys match — otherwise records with domain-specific field names get reduced to {}")
	assert.Contains(t, body, "compact = item",
		"compactListFields must assign the original item as the per-item fallback")

	for _, key := range []string{
		`"price":`, `"fare":`, `"currency":`,
		`"rating":`,
		`"locale":`, `"language":`,
		`"code":`,
	} {
		assert.Contains(t, body, key,
			"compactListFields allowlist must include %s so canonical-schema records keep high-signal scalars across business/travel/commerce/locale APIs", key)
	}

	// Data-driven extension: pin the symbols that make the 80%-frequency
	// rule fire. Without these, partial-strip silently drops novel-command
	// fields whenever a row happens to also carry one allow-list key
	// (e.g. {"id":"x","object_name":"users","match_key":"uuid"} -> {"id":"x"}).
	assert.Contains(t, body, "keyCounts",
		"compactListFields must count per-key occurrence so frequent novel-command keys survive")
	assert.Contains(t, body, "compactVerboseListFields",
		"compactListFields must exclude description/body/content from the data-driven extension regardless of frequency")
	assert.Contains(t, body, "threshold",
		"compactListFields must compute a frequency threshold for the data-driven extension")
}

func TestGeneratedCompactListFieldsPreservesFrequentNestedPayloads(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("compact-nested")
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	runtimeTest := `package cli

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestCompactFieldsKeepsFrequentNestedPayloads(t *testing.T) {
	input := json.RawMessage(` + "`" + `[
		{"id":"lead","series":[1,2],"metrics":{"clicks":10},"rare":{"only":1},"body":"verbose"},
		{"id":"sale","series":[3,4],"metrics":{"clicks":20},"body":"verbose"},
		{"id":"trial","series":[5,6],"body":"verbose"}
	]` + "`" + `)

	got := compactFields(input)
	var rows []map[string]any
	if err := json.Unmarshal(got, &rows); err != nil {
		t.Fatalf("compactFields returned invalid JSON: %v\n%s", err, got)
	}
	if len(rows) != 3 {
		t.Fatalf("got %d rows, want 3: %s", len(rows), got)
	}
	for i, row := range rows {
		if _, ok := row["series"].([]any); !ok {
			t.Fatalf("row %d dropped frequent nested series: %#v", i, row)
		}
		if _, ok := row["body"]; ok {
			t.Fatalf("row %d kept blocklisted body field: %#v", i, row)
		}
		if _, ok := row["rare"]; ok {
			t.Fatalf("row %d kept sparse nested field: %#v", i, row)
		}
	}
	for i := 0; i < 2; i++ {
		if _, ok := rows[i]["metrics"].(map[string]any); !ok {
			t.Fatalf("row %d dropped majority nested metrics: %#v", i, rows[i])
		}
	}
	if _, ok := rows[2]["metrics"]; ok {
		t.Fatalf("row 2 invented missing metrics field: %#v", rows[2])
	}
}

func TestPrintJSONFilteredSelectOverridesCompact(t *testing.T) {
	payload := []map[string]any{
		{"id":"lead","series":[]any{1, 2},"rare":map[string]any{"only":1}},
		{"id":"sale","series":[]any{3, 4}},
	}
	flags := &rootFlags{asJSON: true, compact: true, selectFields: "rare"}
	var out bytes.Buffer
	if err := printJSONFiltered(&out, payload, flags); err != nil {
		t.Fatalf("printJSONFiltered failed: %v", err)
	}

	var rows []map[string]any
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatalf("printJSONFiltered returned invalid JSON: %v\n%s", err, out.String())
	}
	if _, ok := rows[0]["rare"].(map[string]any); !ok {
		t.Fatalf("--select did not keep explicitly requested rare field: %#v", rows[0])
	}
	if _, ok := rows[0]["series"]; ok {
		t.Fatalf("--compact ran before --select and kept series unexpectedly: %#v", rows[0])
	}
	if _, ok := rows[0]["id"]; ok {
		t.Fatalf("--select should drop unrequested id field: %#v", rows[0])
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "cli", "compact_list_fields_runtime_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(runtimeTest), 0o644))

	requireGeneratedCompiles(t, outputDir)
	runGoCommand(t, outputDir, "test", "./internal/cli", "-run", "TestCompactFieldsKeepsFrequentNestedPayloads|TestPrintJSONFilteredSelectOverridesCompact", "-count=1")
}

// TestGeneratedCompactListFieldsPreservesPresenceMarkers pins that --compact
// (and therefore --agent) keeps a key whose presence changes the row, on
// both the frequency path and the schema-aware path. Four local rows plus
// one inherited row must still show _inheritedFrom on that row, while
// verbose fields and ordinary sparse fields stay dropped. revenue is on
// every row and is not a gravity name: the frequency path keeps it and the
// schema-aware path drops it, so a passing schema-aware case cannot be the
// frequency path in disguise. A key stays only when every observed value is
// marker-sized: mixed small and bulky values in both row orders drop it on
// both paths, and objects of 8 and 9 keys pin the size limit.
func TestGeneratedCompactListFieldsPreservesPresenceMarkers(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("compact-markers")
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	runtimeTest := `package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCompactFieldsKeepsPresenceMarkers(t *testing.T) {
	rows := []map[string]any{
		{"id": "s1", "name": "Local A", "revenue": 1, "description": "verbose", "body": "verbose"},
		{"id": "s2", "name": "Local B", "revenue": 2, "description": "verbose", "body": "verbose", "deprecated": true},
		{
			"id": "s3", "name": "Local C", "revenue": 3, "description": "verbose", "body": "verbose",
			"note": "sparse text", "enabled": true, "isolated": true,
			"_links": map[string]any{"self": "/s3"},
			"_debug": strings.Repeat("x", compactMarkerMaxRunes+1),
			"_note":  "line1\nline2",
			"_blob":  map[string]any{"child": map[string]any{"id": "nested"}},
			"_tags":  []any{"a"},
		},
		{"id": "s4", "name": "Local D", "revenue": 4, "description": "verbose", "body": "verbose", "override": false, "read_only": true},
		{
			"id": "s5", "name": "Inherited", "revenue": 5, "description": "verbose", "body": "verbose",
			"_inheritedFrom": map[string]any{"id": "parent-1", "name": "Root"},
			"locked": true, "inherited": true,
		},
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	gravityOnly := map[string]bool{
		"id": true, "name": true, "revenue": true,
		"description": true, "body": true, "note": true, "enabled": true, "isolated": true,
		"_debug": true, "_note": true, "_blob": true, "_tags": true, "_links": true,
	}
	withMarkers := map[string]bool{
		"id": true, "name": true, "revenue": true,
		"description": true, "body": true, "note": true, "enabled": true, "isolated": true,
		"_debug": true, "_note": true, "_blob": true, "_tags": true, "_links": true,
		"_inheritedFrom": true, "locked": true, "inherited": true, "deprecated": true,
		"override": true, "read_only": true,
	}
	cases := []struct {
		name        string
		documented  []map[string]bool
		keepRevenue bool
	}{
		{name: "frequency", keepRevenue: true},
		{name: "schema-aware gravity-only documented map", documented: []map[string]bool{gravityOnly}},
		{name: "schema-aware documented markers", documented: []map[string]bool{withMarkers}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := compactFields(json.RawMessage(raw), tc.documented...)
			decoded := decodePresenceRows(t, got)
			if len(decoded) != 5 {
				t.Fatalf("got %d rows, want 5: %s", len(decoded), got)
			}
			byID := map[string]map[string]any{}
			for _, row := range decoded {
				id, _ := row["id"].(string)
				byID[id] = row
			}
			base := []string{"id", "name"}
			if tc.keepRevenue {
				base = append(base, "revenue")
			}
			assertPresenceKeys(t, byID["s1"], base...)
			assertPresenceKeys(t, byID["s3"], base...)
			assertPresenceKeys(t, byID["s2"], append(append([]string{}, base...), "deprecated")...)
			assertPresenceKeys(t, byID["s4"], append(append([]string{}, base...), "override", "read_only")...)
			assertPresenceKeys(t, byID["s5"], append(append([]string{}, base...), "_inheritedFrom", "locked", "inherited")...)
			if byID["s2"]["deprecated"] != true {
				t.Fatalf("deprecated = %#v", byID["s2"]["deprecated"])
			}
			if _, ok := byID["s4"]["override"]; !ok || byID["s4"]["override"] != false {
				t.Fatalf("override = %#v, want false", byID["s4"]["override"])
			}
			if byID["s4"]["read_only"] != true || byID["s5"]["locked"] != true || byID["s5"]["inherited"] != true {
				t.Fatalf("flag values drifted: s4=%#v s5=%#v", byID["s4"], byID["s5"])
			}
			parent, ok := byID["s5"]["_inheritedFrom"].(map[string]any)
			if !ok || parent["id"] != "parent-1" || parent["name"] != "Root" {
				t.Fatalf("_inheritedFrom = %#v", byID["s5"]["_inheritedFrom"])
			}
			if _, present := byID["s1"]["_inheritedFrom"]; present {
				t.Fatalf("s1 gained _inheritedFrom: %#v", byID["s1"])
			}
		})
	}
}

// One bulky value disqualifies the key. Filler rows keep it under the
// frequency threshold, which drops to 1 on a 2-row list and would keep it anyway.
func TestCompactFieldsRejectsBulkyPresenceMarkers(t *testing.T) {
	small := map[string]any{"id": "parent-1", "name": "Root"}
	eight := presenceMarkerObject(8)
	nine := presenceMarkerObject(9)
	bulky := strings.Repeat("x", compactMarkerMaxRunes+1)
	plain := func(id string, revenue int) map[string]any {
		return map[string]any{"id": id, "name": id, "revenue": revenue}
	}
	control := []map[string]any{
		{"id": "a", "name": "A", "revenue": 1, "_provenance": small, "deprecated": true},
		{"id": "b", "name": "B", "revenue": 2, "_provenance": small, "deprecated": false},
		{"id": "c", "name": "C", "revenue": 3, "_bound": eight},
		plain("d", 4),
		{"id": "e", "name": "E", "revenue": 5, "_toobig": nine},
	}
	smallThenBulky := []map[string]any{
		{"id": "a", "name": "A", "revenue": 1, "_provenance": eight, "deprecated": false},
		{"id": "b", "name": "B", "revenue": 2, "_provenance": nine, "deprecated": bulky},
		plain("c", 3),
		plain("d", 4),
		plain("e", 5),
	}
	bulkyThenSmall := []map[string]any{
		{"id": "a", "name": "A", "revenue": 1, "_provenance": nine, "deprecated": bulky},
		{"id": "b", "name": "B", "revenue": 2, "_provenance": eight, "deprecated": true},
		plain("c", 3),
		plain("d", 4),
		plain("e", 5),
	}
	documented := map[string]bool{
		"id": true, "name": true, "revenue": true,
		"_provenance": true, "deprecated": true, "_bound": true, "_toobig": true,
	}
	cases := []struct {
		name        string
		rows        []map[string]any
		documented  []map[string]bool
		keepRevenue bool
		keepMarkers bool
	}{
		{name: "frequency control", rows: control, keepRevenue: true, keepMarkers: true},
		{name: "schema-aware control", rows: control, documented: []map[string]bool{documented}, keepMarkers: true},
		{name: "frequency small then bulky", rows: smallThenBulky, keepRevenue: true},
		{name: "schema-aware small then bulky", rows: smallThenBulky, documented: []map[string]bool{documented}},
		{name: "frequency bulky then small", rows: bulkyThenSmall, keepRevenue: true},
		{name: "schema-aware bulky then small", rows: bulkyThenSmall, documented: []map[string]bool{documented}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.rows)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			got := compactFields(json.RawMessage(raw), tc.documented...)
			decoded := decodePresenceRows(t, got)
			if len(decoded) != len(tc.rows) {
				t.Fatalf("got %d rows, want %d: %s", len(decoded), len(tc.rows), got)
			}
			byID := map[string]map[string]any{}
			for _, row := range decoded {
				id, _ := row["id"].(string)
				byID[id] = row
			}
			base := []string{"id", "name"}
			if tc.keepRevenue {
				base = append(base, "revenue")
			}
			if !tc.keepMarkers {
				for _, id := range []string{"a", "b", "c", "d", "e"} {
					assertPresenceKeys(t, byID[id], base...)
				}
				return
			}
			assertPresenceKeys(t, byID["a"], append(append([]string{}, base...), "_provenance", "deprecated")...)
			assertPresenceKeys(t, byID["b"], append(append([]string{}, base...), "_provenance", "deprecated")...)
			assertPresenceKeys(t, byID["c"], append(append([]string{}, base...), "_bound")...)
			assertPresenceKeys(t, byID["d"], base...)
			assertPresenceKeys(t, byID["e"], base...)
			if byID["a"]["deprecated"] != true || byID["b"]["deprecated"] != false {
				t.Fatalf("deprecated values drifted: a=%#v b=%#v", byID["a"]["deprecated"], byID["b"]["deprecated"])
			}
			bound, ok := byID["c"]["_bound"].(map[string]any)
			if !ok || len(bound) != 8 {
				t.Fatalf("_bound = %#v, want 8 scalar keys", byID["c"]["_bound"])
			}
			if _, present := byID["e"]["_toobig"]; present {
				t.Fatalf("9-key object survived compaction: %#v", byID["e"])
			}
		})
	}
}

func presenceMarkerObject(n int) map[string]any {
	obj := make(map[string]any, n)
	const keys = "abcdefghi"
	for i := 0; i < n; i++ {
		obj[keys[i:i+1]] = "v"
	}
	return obj
}

func decodePresenceRows(t *testing.T, raw json.RawMessage) []map[string]any {
	t.Helper()
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("compactFields returned invalid JSON: %v\n%s", err, raw)
	}
	return rows
}

func assertPresenceKeys(t *testing.T, row map[string]any, want ...string) {
	t.Helper()
	if row == nil {
		t.Fatalf("missing row, want keys %v", want)
	}
	got := make(map[string]bool, len(row))
	for key := range row {
		got[key] = true
	}
	if len(got) != len(want) {
		t.Fatalf("keys = %#v, want %v", row, want)
	}
	for _, key := range want {
		if !got[key] {
			t.Fatalf("keys = %#v, want %v", row, want)
		}
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "cli", "compact_presence_markers_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(runtimeTest), 0o644))

	requireGeneratedCompiles(t, outputDir)
	runGoCommand(t, outputDir, "test", "./internal/cli", "-run", "TestCompactFieldsKeepsPresenceMarkers|TestCompactFieldsRejectsBulkyPresenceMarkers", "-count=1")
}

// matchClosingBrace walks s from start, finds the first `{`, then returns
// the index of the matching `}` by counting depth. Returns -1 if either no
// opening brace exists at/after start or the input is unbalanced.
func matchClosingBrace(s string, start int) int {
	depth := 0
	seenOpen := false
	for i := start; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
			seenOpen = true
		case '}':
			depth--
			if seenOpen && depth == 0 {
				return i
			}
		}
	}
	return -1
}

// TestCompactObjectFieldsPreservesPayloadFields pins the contract that
// single-object `get` responses retain their primary payload fields under
// `--agent`/`--compact`. The list-path blocklist correctly strips body/
// content/html/markdown from list items (verbose noise), but applying the
// same blocklist to single-object responses silently drops the field the
// caller asked for. Pinned at the template level so the two blocklists stay
// separate as the helper renders into every printed CLI.
func TestCompactObjectFieldsPreservesPayloadFields(t *testing.T) {
	t.Parallel()

	path := filepath.Join("templates", "helpers.go.tmpl")
	data, err := os.ReadFile(path)
	require.NoError(t, err, "template must exist: %s", path)
	body := string(data)

	require.Contains(t, body, "compactVerboseObjectFields",
		"compactObjectFields must read from a dedicated object-path blocklist, not the list-path one")
	require.Contains(t, body, "if !compactVerboseObjectFields[k] {",
		"compactObjectFields must consult the object-path blocklist when deciding which keys to keep")

	objStart := strings.Index(body, "compactVerboseObjectFields = map[string]bool{")
	require.GreaterOrEqual(t, objStart, 0, "compactVerboseObjectFields map literal must exist")
	objEnd := matchClosingBrace(body, objStart)
	require.GreaterOrEqual(t, objEnd, 0, "compactVerboseObjectFields map literal must close")
	objBody := body[objStart : objEnd+1]

	for _, payload := range []string{`"body"`, `"content"`, `"description"`, `"html"`, `"markdown"`} {
		assert.NotContains(t, objBody, payload,
			"compactVerboseObjectFields must not list %s — those fields are the primary payload on single-object get responses", payload)
	}
	for _, metadata := range []string{`"comments"`, `"attachments"`} {
		assert.Contains(t, objBody, metadata,
			"compactVerboseObjectFields must still strip %s — that field is metadata on single-object responses, not payload", metadata)
	}
}

// The cursor param's "0" must survive paginatedGet's zero-value strip:
// offset-paginated APIs require offset=0 on the first page request.
func TestPaginatedGetExemptsCursorParamFromZeroStripping(t *testing.T) {
	t.Parallel()

	path := filepath.Join("templates", "helpers.go.tmpl")
	data, err := os.ReadFile(path)
	require.NoError(t, err, "template must exist: %s", path)
	body := string(data)

	fnStart := strings.Index(body, "func paginatedGet(")
	require.GreaterOrEqual(t, fnStart, 0, "paginatedGet must exist")
	cleanRel := strings.Index(body[fnStart:], "clean := map[string]string{}")
	require.GreaterOrEqual(t, cleanRel, 0, "paginatedGet must declare a clean map")
	cleanStart := fnStart + cleanRel
	loopEnd := strings.Index(body[cleanStart:], "if !fetchAll")
	require.GreaterOrEqual(t, loopEnd, 0, "expected fetchAll branch after clean loop")
	cleanBlock := body[cleanStart : cleanStart+loopEnd]

	assert.Contains(t, cleanBlock, "cursorParam",
		"paginatedGet's clean loop must reference cursorParam so the cursor key is exempt from zero-stripping")
	assert.NotContains(t, cleanBlock, `if v != "" && v != "0" && v != "false"`,
		`the unconditional v != "" && v != "0" && v != "false" filter incorrectly drops cursor="0" for offset-paginated APIs`)
	assert.NotContains(t, cleanBlock, `v != "0" && v != "false"`,
		"paginatedGet must not drop operator-set false/0 by inspecting the stringified value alone")
}

// The exemption above must stay scoped to offset pagination. Under id-cursor
// pagination 0 is not a real record id, so sending cursor=0 (what an unset
// cursor flag produces) makes the API return an empty page — and every list
// command reports zero rows while the endpoint itself is healthy.
func TestPaginatedGetScopesCursorZeroExemptionToOffsetPagination(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("cursor-zero-scope")
	apiSpec.Resources = map[string]spec.Resource{
		"items": {
			Description: "Manage items",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:      "GET",
					Path:        "/items",
					Description: "List items",
					Pagination: &spec.Pagination{
						Type:        "cursor",
						CursorParam: "after",
						LimitParam:  "limit",
					},
				},
			},
		},
	}
	outputDir := filepath.Join(t.TempDir(), "cursor-zero-scope-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	path := filepath.Join(outputDir, "internal", "cli", "helpers.go")
	data, err := os.ReadFile(path)
	require.NoError(t, err, "generated helper must exist: %s", path)
	body := string(data)

	fnStart := strings.Index(body, "func paginatedGet(")
	require.GreaterOrEqual(t, fnStart, 0, "paginatedGet must exist")
	cleanRel := strings.Index(body[fnStart:], "clean := map[string]string{}")
	require.GreaterOrEqual(t, cleanRel, 0, "paginatedGet must declare a clean map")
	cleanStart := fnStart + cleanRel
	loopEnd := strings.Index(body[cleanStart:], "if !fetchAll")
	require.GreaterOrEqual(t, loopEnd, 0, "expected fetchAll branch after clean loop")
	cleanBlock := body[cleanStart : cleanStart+loopEnd]

	assert.Contains(t, cleanBlock, `k == cursorParam && paginationType == "offset"`,
		`the cursor zero-value exemption must be gated on offset pagination; an unconditional exemption sends cursor=0 for id-cursor APIs and silently empties every list command`)
	requireGeneratedCompiles(t, outputDir)
}

// TestPipedJsonGateRespectsExplicitFormatFlags pins the contract: the
// piped-output auto-JSON gate must defer to explicit --csv / --quiet /
// --plain flags so piped consumers that asked for a non-JSON format
// actually get it. Before the fix, the gate read
// `flags.asJSON || !isTerminal(...)` and emitted JSON whenever stdout was
// piped, which is the common case for agents and shell pipelines, so
// `--csv | head` produced JSON instead of CSV. The fix adds the
// `&& !flags.csv && !flags.quiet && !flags.plain` clause so an explicit
// format choice opts out of the auto-JSON path.
//
// Read the templates directly to pin every gate site at once: the
// command_endpoint and command_promoted templates emit into hundreds of
// generated files (pet_add.go, pet_list.go, every promoted command), and
// a per-file assertion would miss any new gate copies that drift in.
func TestPipedJsonGateRespectsExplicitFormatFlags(t *testing.T) {
	t.Parallel()

	expected := `flags.asJSON || (!isTerminal(cmd.OutOrStdout()) && !flags.csv && !flags.quiet && !flags.plain)`
	stale := `flags.asJSON || !isTerminal(cmd.OutOrStdout())`

	for _, path := range []string{
		filepath.Join("templates", "command_endpoint.go.tmpl"),
		filepath.Join("templates", "command_promoted.go.tmpl"),
	} {
		data, err := os.ReadFile(path)
		require.NoError(t, err, "template must exist: %s", path)
		body := string(data)

		assert.Contains(t, body, expected,
			"%s must gate auto-JSON behind format-flag escape hatch so piped --csv/--quiet/--plain reach the standard pipeline", path)
		assert.NotContains(t, body, stale,
			"%s still contains the bare piped-pipe gate; every site must include the format-flag escape hatch", path)
	}
}

// Required-body-flag commands should print help on truly empty invocations
// (no args, no flags) and only then proceed to required-flag validation.
// This keeps command UX consistent while preserving partial-invocation errors.
func TestRequiredFlagCommands_HelpFallbackOnEmptyInvocation(t *testing.T) {
	t.Parallel()

	guard := "if !hasChangedLocalFlags(cmd) && len(args) == 0 && !flags.dryRun {"

	for _, path := range []string{
		filepath.Join("templates", "command_endpoint.go.tmpl"),
		filepath.Join("templates", "command_promoted.go.tmpl"),
	} {
		data, err := os.ReadFile(path)
		require.NoError(t, err, "template must exist: %s", path)
		body := string(data)

		guardIdx := strings.Index(body, guard)
		require.GreaterOrEqual(t, guardIdx, 0,
			"%s must guard empty invocation by returning cmd.Help() before required-flag checks", path)

		requireIdx := strings.Index(body, `return dryRunValidationErr(cmd, flags, fmt.Errorf("required flag \"%s\" not set",`)
		require.GreaterOrEqual(t, requireIdx, 0,
			"%s must continue emitting required-flag validation", path)

		assert.Less(t, guardIdx, requireIdx,
			"%s must run the empty-invocation help fallback before required-flag errors", path)
	}
}

// The empty-invocation help fallback must be gated to commands with required
// input. A GET list whose only param is an optional filter must still execute
// on a bare call (no guard), while a required-body create must short-circuit
// to help. The template-string test above passes even for an ungated guard;
// this generated-output test fails if the guard leaks onto optional-only reads.
func TestRequiredFlagCommands_HelpFallbackGatedToRequiredInput(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "help-fallback-gating",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "api_key", Header: "X-Key", In: "header", EnvVars: []string{"HFG_API_KEY"}},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/help-fallback-gating-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"items": {
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method: "GET",
						Path:   "/items",
						Params: []spec.Param{{Name: "status", Type: "string"}},
					},
					"create": {
						Method: "POST",
						Path:   "/items",
						Body:   []spec.Param{{Name: "title", Type: "string", Required: true}},
					},
				},
			},
			// Single-endpoint resource → promoted top-level command; exercises
			// the promoted template's unconditional body-required path.
			"subscribe": {
				Endpoints: map[string]spec.Endpoint{
					"create": {
						Method: "POST",
						Path:   "/subscribe",
						Body:   []spec.Param{{Name: "email", Type: "string", Required: true}},
					},
				},
			},
			"notes": {
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/notes"},
					"create": {
						Method: "POST",
						Path:   "/notes",
						Body: []spec.Param{
							{Name: "tone", Type: "string", EnumUnsatisfiable: true},
							{Name: "note", Type: "string"},
						},
					},
				},
			},
			"ping": {
				Endpoints: map[string]spec.Endpoint{
					"send": {
						Method: "POST",
						Path:   "/ping",
						Body:   []spec.Param{{Name: "tone", Type: "string", EnumUnsatisfiable: true}},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	guard := "if !hasChangedLocalFlags(cmd) && len(args) == 0 && !flags.dryRun {"

	listBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "items_list.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(listBytes), guard,
		"optional-only GET list must execute on bare invocation, not short-circuit to help")

	createBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "items_create.go"))
	require.NoError(t, err)
	assert.Contains(t, string(createBytes), guard,
		"required-body create must short-circuit to help on bare invocation")

	// Promoted command with a required body must also short-circuit to help.
	promotedBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "promoted_subscribe.go"))
	require.NoError(t, err)
	assert.Contains(t, string(promotedBytes), guard,
		"required-body promoted command must short-circuit to help on bare invocation")

	notesBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "notes_create.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(notesBytes), guard,
		"optional body with an unsatisfiable enum must still execute on a bare call")
	assert.NotContains(t, string(notesBytes), `"pp:requires-input"`)
	assert.Contains(t, string(notesBytes), "schema permits no value")
	assert.Contains(t, string(notesBytes), `cmd.Flags().Changed("tone")`)

	pingBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "promoted_ping.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(pingBytes), guard,
		"promoted optional body with an unsatisfiable enum must still execute on a bare call")
	assert.NotContains(t, string(pingBytes), `"pp:requires-input"`)
	assert.Contains(t, string(pingBytes), "schema permits no value")
}

// A property that is required only inside an OPTIONAL nested body object is a
// conditional requirement: the flags stay optional on the command, the group is
// validated only when one of its flags is supplied, and a bare call executes
// instead of printing help. A required nested object keeps its required flags
// and the help fallback.
func TestOptionalNestedRequiredBodyFlags_AreConditional(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "nested-required",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "api_key", Header: "X-Key", In: "header", EnvVars: []string{"NR_API_KEY"}},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/nested-required-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"sessions": {
				Endpoints: map[string]spec.Endpoint{
					"logout": {
						Method: "POST",
						Path:   "/sessions/logout",
						Body: []spec.Param{{
							Name: "screenShare", Type: "object",
							Fields: []spec.Param{
								{Name: "code", Type: "string", Required: true},
								{Name: "note", Type: "string"},
							},
						}},
					},
					"create": {
						Method: "POST",
						Path:   "/sessions",
						Body: []spec.Param{{
							Name: "owner", Type: "object", Required: true,
							Fields: []spec.Param{
								{Name: "name", Type: "string", Required: true},
								{Name: "email", Type: "string"},
							},
						}},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	guard := "if !hasChangedLocalFlags(cmd) && len(args) == 0 && !flags.dryRun {"

	optional := readGeneratedFile(t, outputDir, "internal", "cli", "sessions_logout.go")
	assert.NotContains(t, optional, guard, "all-optional body (nested required is conditional) must run on a bare call")
	assert.NotContains(t, optional, `"pp:requires-input"`)
	assert.Contains(t, optional, `if (cmd.Flags().Changed("screen-share-code")`,
		"nested required flag must be validated only when a flag of the group is supplied")
	assert.Contains(t, optional, `"screen-share-code"`)

	control := readGeneratedFile(t, outputDir, "internal", "cli", "sessions_create.go")
	assert.Contains(t, control, guard, "required nested object must keep the help fallback")
	assert.Contains(t, control, `"pp:requires-input": "true"`)
	assert.Contains(t, control, `if !cmd.Flags().Changed("owner-name") && bodyOwnerName == "" && !requiredInputWaived() {`,
		"required object's required child must be unconditionally required")
	requireGeneratedCompiles(t, outputDir)
}

// Runs the generated CLI against a capture server and asserts the serialized
// request bodies: an optional wrapper object with required children is omitted
// when none of its flags is supplied, sent with its conditional required check
// enforced when one is, and a required wrapper keeps its wrapper shape.
func TestOptionalNestedRequiredBodyFlags_RequestBodyOnTheWire(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(server.Close)

	apiSpec := minimalSpec("nestedwire")
	apiSpec.Auth = spec.AuthConfig{Type: "none"}
	apiSpec.Learn.Disabled = true
	apiSpec.Resources = map[string]spec.Resource{
		"sessions": {
			Endpoints: map[string]spec.Endpoint{
				"logout": {
					Method: "POST", Path: "/sessions/logout",
					Body: []spec.Param{{
						Name: "screenShare", Type: "object",
						Fields: []spec.Param{
							{Name: "code", Type: "string", Required: true},
							{Name: "note", Type: "string"},
						},
					}},
				},
				"create": {
					Method: "POST", Path: "/sessions",
					Body: []spec.Param{{
						Name: "owner", Type: "object", Required: true,
						Fields: []spec.Param{
							{Name: "name", Type: "string", Required: true},
							{Name: "email", Type: "string"},
						},
					}},
				},
				"wrapopt": {
					Method: "POST", Path: "/sessions/wrapopt",
					Body: []spec.Param{{
						Name: "a", Type: "object", Required: true,
						Fields: []spec.Param{{
							Name: "b", Type: "object",
							Fields: []spec.Param{{Name: "c", Type: "string", Required: true}},
						}},
					}},
				},
				"enrolllabel": {
					Method: "POST", Path: "/sessions/enrolllabel",
					Body: []spec.Param{
						{
							Name: "a", Type: "object", Required: true,
							Fields: []spec.Param{
								{Name: "label", Type: "string"},
								{Name: "b", Type: "object", Fields: []spec.Param{{Name: "c", Type: "string", Required: true}}},
							},
						},
						{Name: "note", Type: "string"},
					},
				},
				"defobj": {
					Method: "POST", Path: "/sessions/defobj",
					Body: []spec.Param{{
						Name: "a", Type: "object", Required: true,
						Fields: []spec.Param{{
							Name: "m", Type: "object", Required: true,
							Default: map[string]any{"s": "d"},
							Fields:  []spec.Param{{Name: "s", Type: "string", Required: true}},
						}},
					}},
				},
				"enroll": {
					Method: "POST", Path: "/sessions/enroll",
					Body: []spec.Param{
						{
							Name: "owner", Type: "object", Required: true,
							Fields: []spec.Param{{
								Name: "profile", Type: "object",
								Fields: []spec.Param{{Name: "id", Type: "string", Required: true}},
							}},
						},
						{Name: "note", Type: "string"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())
	requireGeneratedCompiles(t, outputDir)
	binaryName := naming.CLI(apiSpec.Name)
	if runtime.GOOS == "windows" {
		binaryName += ".exe"
	}
	binaryPath := filepath.Join(outputDir, binaryName)
	runGoCommand(t, outputDir, "build", "-o", binaryName, "./cmd/"+naming.CLI(apiSpec.Name))

	home := t.TempDir()
	env := []string{
		naming.EnvPrefix(apiSpec.Name) + "_BASE_URL=" + server.URL,
		"HOME=" + home,
		"USERPROFILE=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		// Blank any inherited verify/dogfood mode so it cannot short-circuit the POST.
		"PRINTING_PRESS_VERIFY=",
		"PRINTING_PRESS_VERIFY_LIVE_HTTP=",
		"PRINTING_PRESS_DOGFOOD=",
	}
	run := func(args ...string) (int, string, int) {
		t.Helper()
		mu.Lock()
		bodies = nil
		mu.Unlock()
		code, stdout, stderr := runGeneratedBinaryExitEnv(t, binaryPath, env, append([]string{"--home", home, "--json"}, args...)...)
		mu.Lock()
		defer mu.Unlock()
		if len(bodies) == 0 {
			return code, "", 0
		}
		require.Len(t, bodies, 1, "stdout:\n%s\nstderr:\n%s", stdout, stderr)
		return code, bodies[0], 1
	}

	t.Run("optional wrapper, no flags: wrapper key omitted", func(t *testing.T) {
		code, body, n := run("sessions", "logout")
		require.Equal(t, 0, code)
		require.Equal(t, 1, n, "the bare call must send exactly one request")
		assert.NotContains(t, body, "screenShare")
		var decoded map[string]any
		if body != "" {
			require.NoError(t, json.Unmarshal([]byte(body), &decoded))
		}
		assert.Empty(t, decoded)
	})
	t.Run("optional wrapper, one flag: wrapper present", func(t *testing.T) {
		code, body, n := run("sessions", "logout", "--screen-share-code", "abc")
		require.Equal(t, 0, code)
		require.Equal(t, 1, n)
		var decoded map[string]map[string]any
		require.NoError(t, json.Unmarshal([]byte(body), &decoded))
		assert.Equal(t, map[string]any{"code": "abc"}, decoded["screenShare"])
	})
	t.Run("optional wrapper, sibling flag only: conditional required check enforced", func(t *testing.T) {
		code, body, n := run("sessions", "logout", "--screen-share-note", "x")
		assert.NotEqual(t, 0, code)
		assert.Zero(t, n, "no request may be sent when the group is incomplete")
		assert.Empty(t, body)
	})
	t.Run("multi-root required parent holding only an optional group still needs input", func(t *testing.T) {
		_, _, n := run("sessions", "enroll")
		assert.Zero(t, n, "a bare call must print help, not send a body missing the required parent")
		code, body, n := run("sessions", "enroll", "--owner-profile-id", "p1")
		require.Equal(t, 0, code)
		require.Equal(t, 1, n)
		var decoded map[string]map[string]map[string]any
		require.NoError(t, json.Unmarshal([]byte(body), &decoded))
		assert.Equal(t, map[string]any{"id": "p1"}, decoded["owner"]["profile"])
	})
	t.Run("multi-root required parent with optional scalar kept still needs input", func(t *testing.T) {
		_, _, n := run("sessions", "enrolllabel")
		assert.Zero(t, n, "a bare call must be refused, not send {} without the required parent")
		code, body, n := run("sessions", "enrolllabel", "--a-label", "x")
		require.Equal(t, 0, code)
		require.Equal(t, 1, n)
		assert.JSONEq(t, `{"a":{"label":"x"}}`, body)
	})
	t.Run("required object child with an object default still guards its required descendant", func(t *testing.T) {
		_, _, n := run("sessions", "defobj")
		assert.Zero(t, n, "a bare call must be refused by the m.s check")
		code, body, n := run("sessions", "defobj", "--a-m-s", "v")
		require.Equal(t, 0, code)
		require.Equal(t, 1, n)
		assert.JSONEq(t, `{"a":{"m":{"s":"v"}}}`, body)
	})
	t.Run("sole required root with optional object child: bare call sends {\"a\":{}}", func(t *testing.T) {
		code, body, n := run("sessions", "wrapopt")
		require.Equal(t, 0, code)
		require.Equal(t, 1, n)
		assert.JSONEq(t, `{"a":{}}`, body)
	})
	t.Run("required wrapper unchanged", func(t *testing.T) {
		code, body, n := run("sessions", "create", "--owner-name", "Ann")
		require.Equal(t, 0, code)
		require.Equal(t, 1, n)
		var decoded map[string]map[string]any
		require.NoError(t, json.Unmarshal([]byte(body), &decoded))
		assert.Equal(t, map[string]any{"name": "Ann"}, decoded["owner"])
		_, _, n = run("sessions", "create")
		assert.Zero(t, n, "required wrapper with no flags must not send a request")
	})
}

func TestEndpointFixturesEmittedFromSpec(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("endpoint-fixtures")
	apiSpec.Resources = map[string]spec.Resource{
		"lookup": {
			Description: "Lookup a page",
			Endpoints: map[string]spec.Endpoint{
				"get": {
					Method:                  "GET",
					Path:                    "/lookup",
					Description:             "Lookup a page",
					Params:                  []spec.Param{{Name: "q", Type: "string", Required: true}},
					Example:                 "  endpoint-fixtures-pp-cli lookup --q example-page",
					HappyArgs:               "--q=example-page",
					HappyStdin:              `{"query":"synthetic"}`,
					LiveDogfoodRequiresTier: "enterprise",
				},
			},
		},
		"items": {
			Description: "Manage items",
			Endpoints: map[string]spec.Endpoint{
				"search": {
					Method:                  "GET",
					Path:                    "/items/search",
					Description:             "Search items",
					Params:                  []spec.Param{{Name: "q", Type: "string", Required: true}},
					Example:                 "  endpoint-fixtures-pp-cli items search --q example-item",
					HappyArgs:               "--q=example-item",
					LiveDogfoodRequiresTier: "streaming",
				},
				"get": {
					Method:      "GET",
					Path:        "/items/{id}",
					Description: "Get item",
					Params:      []spec.Param{{Name: "id", Type: "string", Required: true, Positional: true, PathParam: true}},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	promoted := readGeneratedFile(t, outputDir, "internal", "cli", "promoted_lookup.go")
	assert.Contains(t, promoted, `Example:     "  endpoint-fixtures-pp-cli lookup --q example-page"`,
		"promoted command must prefer the spec-declared Cobra example")
	assert.Contains(t, promoted, `"pp:happy-args": "--q=example-page"`,
		"promoted command must carry spec-declared happy-path fixtures for live dogfood")
	assert.Contains(t, promoted, `"pp:happy-stdin": "{\"query\":\"synthetic\"}"`,
		"promoted command must carry spec-declared stdin fixtures for live dogfood")
	assert.Contains(t, promoted, `"pp:requires-tier": "enterprise"`,
		"promoted command must carry spec-declared live dogfood tier requirements")

	endpoint := readGeneratedFile(t, outputDir, "internal", "cli", "items_search.go")
	assert.Contains(t, endpoint, `Example:     "  endpoint-fixtures-pp-cli items search --q example-item"`,
		"non-promoted endpoint commands should also prefer their own spec-declared Cobra example")
	assert.Contains(t, endpoint, `"pp:happy-args": "--q=example-item"`,
		"non-promoted endpoint commands should also carry their own happy-path fixtures")
	assert.Contains(t, endpoint, `"pp:requires-tier": "streaming"`,
		"non-promoted endpoint commands should carry spec-declared live dogfood tier requirements")

	withoutHappyArgs := readGeneratedFile(t, outputDir, "internal", "cli", "items_get.go")
	assert.NotContains(t, withoutHappyArgs, "550e8400-e29b-41d4-a716-446655440000",
		"endpoints without a derivable id must not invent a synthetic UUID Example")
	assert.NotContains(t, withoutHappyArgs, "Example:",
		"endpoints without a derivable id must omit the synthesized Cobra Example")
	assert.NotContains(t, withoutHappyArgs, "pp:happy-args",
		"endpoints without happy_args must keep the existing annotation shape")
	assert.NotContains(t, withoutHappyArgs, "pp:requires-tier",
		"endpoints without a dogfood tier requirement must keep the existing annotation shape")
	requireGeneratedCompiles(t, outputDir)
}

// endpointHasRequiredInput must mirror the template's required-check gates
// exactly, including the `(not .Default)` truthiness on required flags: a
// required flag with no default OR a zero-value default counts as required
// input (template emits the error), while a required flag carrying a non-empty
// default does not (the default satisfies it). Positional params are handled
// by the separate positional guard, not this predicate.
func TestEndpointHasRequiredInputMirrorsTemplateGates(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		ep   spec.Endpoint
		want bool
	}{
		{"required flag, no default", spec.Endpoint{Method: "GET", Params: []spec.Param{{Name: "q", Required: true}}}, true},
		{"required flag, empty-string default", spec.Endpoint{Method: "GET", Params: []spec.Param{{Name: "q", Required: true, Default: ""}}}, true},
		{"required flag, non-empty default", spec.Endpoint{Method: "GET", Params: []spec.Param{{Name: "q", Required: true, Default: "active"}}}, false},
		{"optional flag only", spec.Endpoint{Method: "GET", Params: []spec.Param{{Name: "status"}}}, false},
		{"required positional only", spec.Endpoint{Method: "GET", Params: []spec.Param{{Name: "id", Required: true, Positional: true}}}, false},
		{"required body field", spec.Endpoint{Method: "POST", Body: []spec.Param{{Name: "title", Required: true}}}, true},
		{"optional body only", spec.Endpoint{Method: "POST", Body: []spec.Param{{Name: "note"}}}, false},
		{"optional body with unsatisfiable enum", spec.Endpoint{Method: "POST", Body: []spec.Param{{Name: "disjoint", Type: "string", EnumUnsatisfiable: true}}}, false},
		{"required body beside unsatisfiable enum", spec.Endpoint{Method: "POST", Body: []spec.Param{{Name: "title", Required: true}, {Name: "disjoint", Type: "string", EnumUnsatisfiable: true}}}, true},
		{"optional object with required child is conditional, not required input", spec.Endpoint{Method: "POST", Body: []spec.Param{{Name: "screenShare", Type: "object", Fields: []spec.Param{{Name: "code", Type: "string", Required: true}}}}}, false},
		{"required object with required child", spec.Endpoint{Method: "POST", Body: []spec.Param{{Name: "owner", Type: "object", Required: true, Fields: []spec.Param{{Name: "name", Type: "string", Required: true}}}}}, true},
		{"required object with only optional children", spec.Endpoint{Method: "POST", Body: []spec.Param{{Name: "owner", Type: "object", Required: true, Fields: []spec.Param{{Name: "name", Type: "string"}}}}}, false},
		{"sole required root, required object child with an object default and a required descendant", spec.Endpoint{Method: "POST", Body: []spec.Param{{Name: "a", Type: "object", Required: true, Fields: []spec.Param{{Name: "m", Type: "object", Required: true, Default: map[string]any{"s": "d"}, Fields: []spec.Param{{Name: "s", Type: "string", Required: true}}}}}}}, true},
		{"sole required root whose only child is an optional object with a required grandchild is not required input", spec.Endpoint{Method: "POST", Body: []spec.Param{{Name: "a", Type: "object", Required: true, Fields: []spec.Param{{Name: "b", Type: "object", Fields: []spec.Param{{Name: "c", Type: "string", Required: true}}}}}}}, false}, // sole root: bodyResourceWrap emits {"a":{}} unconditionally, a valid bare call
		{"required parent with optional-object child plus root sibling", spec.Endpoint{Method: "POST", Body: []spec.Param{{Name: "a", Type: "object", Required: true, Fields: []spec.Param{{Name: "b", Type: "object", Fields: []spec.Param{{Name: "c", Type: "string", Required: true}}}}}, {Name: "other", Type: "string"}}}, true},
		{"required parent with a required scalar and an optional object", spec.Endpoint{Method: "POST", Body: []spec.Param{{Name: "a", Type: "object", Required: true, Fields: []spec.Param{{Name: "s", Type: "string", Required: true}, {Name: "b", Type: "object", Fields: []spec.Param{{Name: "c", Type: "string", Required: true}}}}}}}, true},
		{"required parent whose only child is an optional object without required descendants", spec.Endpoint{Method: "POST", Body: []spec.Param{{Name: "a", Type: "object", Required: true, Fields: []spec.Param{{Name: "b", Type: "object", Fields: []spec.Param{{Name: "c", Type: "string"}}}}}}}, false},
		{"multi-root required parent, optional scalar kept, optional object with required grandchild dropped", spec.Endpoint{Method: "POST", Body: []spec.Param{{Name: "a", Type: "object", Required: true, Fields: []spec.Param{{Name: "label", Type: "string"}, {Name: "b", Type: "object", Fields: []spec.Param{{Name: "c", Type: "string", Required: true}}}}}, {Name: "other", Type: "string"}}}, true},
		{"multi-root required parent with a required scalar kept (guard on the child)", spec.Endpoint{Method: "POST", Body: []spec.Param{{Name: "a", Type: "object", Required: true, Fields: []spec.Param{{Name: "s", Type: "string", Required: true}, {Name: "b", Type: "object", Fields: []spec.Param{{Name: "c", Type: "string", Required: true}}}}}, {Name: "other", Type: "string"}}}, true},
		{"nested required parent under a sole required root with only optional kept children: the optional group sits at the flag-depth cap, so no check can be emitted", spec.Endpoint{Method: "POST", Body: []spec.Param{{Name: "a", Type: "object", Required: true, Fields: []spec.Param{{Name: "m", Type: "object", Required: true, Fields: []spec.Param{{Name: "x", Type: "string"}, {Name: "y", Type: "object", Fields: []spec.Param{{Name: "z", Type: "string", Required: true}}}}}}}}}, false},
		{"sole root with only optional scalar and optional-object children", spec.Endpoint{Method: "POST", Body: []spec.Param{{Name: "a", Type: "object", Required: true, Fields: []spec.Param{{Name: "label", Type: "string"}, {Name: "b", Type: "object", Fields: []spec.Param{{Name: "c", Type: "string", Required: true}}}}}}}, false},
		{"optional parent with required scalar, root sibling", spec.Endpoint{Method: "POST", Body: []spec.Param{{Name: "a", Type: "object", Fields: []spec.Param{{Name: "s", Type: "string", Required: true}}}, {Name: "other", Type: "string"}}}, false},
		{"optional object with required child beside required top-level field", spec.Endpoint{Method: "POST", Body: []spec.Param{{Name: "title", Type: "string", Required: true}, {Name: "screenShare", Type: "object", Fields: []spec.Param{{Name: "code", Type: "string", Required: true}}}}}, true},
		{"GET with required body ignored", spec.Endpoint{Method: "GET", Body: []spec.Param{{Name: "title", Required: true}}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, endpointHasRequiredInput(tc.ep))
		})
	}
}

func TestGeneratedOutput_GetCommandsLackMutationEnvelope(t *testing.T) {
	t.Parallel()

	outputDir := generatePetstore(t)

	// GET command should NOT have the mutation-style confirmation envelope
	// (action/resource/status/success fields). It MAY have provenance wrapping
	// via wrapWithProvenance when HasStore is true.
	getGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "pet_get-by-id.go"))
	require.NoError(t, err)
	content := string(getGo)
	assert.NotContains(t, content, `"action"`)
	assert.NotContains(t, content, "statusCode")
}

// --- Unit 4: Conditional Helper Emission Tests ---

func TestComputeHelperFlags(t *testing.T) {
	t.Parallel()

	t.Run("spec with DELETE endpoints sets HasDelete", func(t *testing.T) {
		s := &spec.APISpec{
			Name:    "test",
			Version: "0.1.0",
			BaseURL: "https://api.example.com",
			Resources: map[string]spec.Resource{
				"items": {
					Endpoints: map[string]spec.Endpoint{
						"list":   {Method: "GET", Path: "/items"},
						"delete": {Method: "DELETE", Path: "/items/{id}"},
					},
				},
			},
		}
		flags := computeHelperFlags(s)
		assert.True(t, flags.HasDelete)
	})

	t.Run("spec without DELETE endpoints clears HasDelete", func(t *testing.T) {
		s := &spec.APISpec{
			Name:    "test",
			Version: "0.1.0",
			BaseURL: "https://api.example.com",
			Resources: map[string]spec.Resource{
				"items": {
					Endpoints: map[string]spec.Endpoint{
						"list":   {Method: "GET", Path: "/items"},
						"create": {Method: "POST", Path: "/items"},
					},
				},
			},
		}
		flags := computeHelperFlags(s)
		assert.False(t, flags.HasDelete)
	})

	t.Run("DELETE in sub-resource sets HasDelete", func(t *testing.T) {
		s := &spec.APISpec{
			Name:    "test",
			Version: "0.1.0",
			BaseURL: "https://api.example.com",
			Resources: map[string]spec.Resource{
				"projects": {
					Endpoints: map[string]spec.Endpoint{
						"list": {Method: "GET", Path: "/projects"},
					},
					SubResources: map[string]spec.Resource{
						"tasks": {
							Endpoints: map[string]spec.Endpoint{
								"delete": {Method: "DELETE", Path: "/projects/{id}/tasks/{task_id}"},
							},
						},
					},
				},
			},
		}
		flags := computeHelperFlags(s)
		assert.True(t, flags.HasDelete)
	})
}

func TestGeneratedHelpers_ConditionalClassifyDeleteError(t *testing.T) {
	t.Parallel()

	baseSpec := func(endpoints map[string]spec.Endpoint) *spec.APISpec {
		return &spec.APISpec{
			Name:    "testhelpers",
			Version: "0.1.0",
			BaseURL: "https://api.example.com",
			Auth:    spec.AuthConfig{Type: "api_key", Header: "X-Api-Key", EnvVars: []string{"TEST_API_KEY"}},
			Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/testhelpers-pp-cli/config.toml"},
			Resources: map[string]spec.Resource{
				"items": {
					Description: "Manage items",
					Endpoints:   endpoints,
				},
			},
		}
	}

	t.Run("no DELETE endpoints omits classifyDeleteError", func(t *testing.T) {
		apiSpec := baseSpec(map[string]spec.Endpoint{
			"list": {Method: "GET", Path: "/items", Description: "List items"},
		})

		outputDir := filepath.Join(t.TempDir(), "testhelpers-pp-cli")
		gen := New(apiSpec, outputDir)
		require.NoError(t, gen.Generate())

		helpersGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
		require.NoError(t, err)
		content := string(helpersGo)
		assert.NotContains(t, content, "classifyDeleteError")
		assert.NotContains(t, content, "func successfulNoop(")
		assert.NotContains(t, content, "func writeNoop(")
		assert.NotContains(t, content, "type noopResult struct")
		assert.Contains(t, content, "func readSecretFromStdin(")
		// classifyAPIError should always be present
		assert.Contains(t, content, "classifyAPIError")
	})

	t.Run("with DELETE endpoints includes classifyDeleteError", func(t *testing.T) {
		apiSpec := baseSpec(map[string]spec.Endpoint{
			"list":   {Method: "GET", Path: "/items", Description: "List items"},
			"delete": {Method: "DELETE", Path: "/items/{id}", Description: "Delete item"},
		})

		outputDir := filepath.Join(t.TempDir(), "testhelpers-pp-cli")
		gen := New(apiSpec, outputDir)
		require.NoError(t, gen.Generate())

		helpersGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
		require.NoError(t, err)
		content := string(helpersGo)
		assert.Contains(t, content, "classifyDeleteError")
		assert.Contains(t, content, "func successfulNoop(")
		assert.Contains(t, content, "func writeNoop(")
		assert.Contains(t, content, "classifyAPIError")
	})
}

func TestGeneratedHelpers_IdempotentNoopsRequireOptIn(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "testidempotent",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"TESTIDEMPOTENT_TOKEN"},
		},
		Resources: map[string]spec.Resource{
			"teams": {
				Description: "Manage teams",
				Endpoints: map[string]spec.Endpoint{
					"create": {Method: "POST", Path: "/teams", Description: "Create team"},
					"delete": {Method: "DELETE", Path: "/teams/{id}", Description: "Delete team"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "testidempotent-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	testPath := filepath.Join(outputDir, "internal", "cli", "idempotent_helpers_test.go")
	inlineTest := `package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"testing"
)

func captureStdoutStderr(t *testing.T, fn func() error) (string, string, error) {
	t.Helper()
	oldOut := os.Stdout
	oldErr := os.Stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = outW
	os.Stderr = errW
	callErr := fn()
	_ = outW.Close()
	_ = errW.Close()
	os.Stdout = oldOut
	os.Stderr = oldErr
	out, err := io.ReadAll(outR)
	if err != nil {
		t.Fatal(err)
	}
	errOut, err := io.ReadAll(errR)
	if err != nil {
		t.Fatal(err)
	}
	return string(out), string(errOut), callErr
}

func requireNoopJSON(t *testing.T, body, reason string) {
	t.Helper()
	var got map[string]string
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("noop output must be JSON: %v; body=%q", err, body)
	}
	if got["status"] != "noop" || got["reason"] != reason {
		t.Fatalf("unexpected noop envelope: %#v", got)
	}
}

func TestClassifyAPIError409RequiresIdempotent(t *testing.T) {
	err := classifyAPIError(os.Stdout, errors.New("HTTP 409: conflict"), &rootFlags{})
	if err == nil {
		t.Fatal("409 without --idempotent must be an error")
	}
	if ExitCode(err) != 5 {
		t.Fatalf("409 should classify as API error, got exit %d", ExitCode(err))
	}

	stdout, stderr, err := captureStdoutStderr(t, func() error {
		return classifyAPIError(os.Stdout, errors.New("HTTP 409: conflict"), &rootFlags{idempotent: true, asJSON: true})
	})
	if err != nil {
		t.Fatalf("idempotent 409 should remain a successful no-op: %v", err)
	}
	if stderr != "" {
		t.Fatalf("json noop should not write stderr, got %q", stderr)
	}
	requireNoopJSON(t, stdout, "already_exists")
}

func TestClassifyAPIErrorUsesProvidedWriter(t *testing.T) {
	var out bytes.Buffer
	err := classifyAPIError(&out, errors.New("HTTP 409: conflict"), &rootFlags{idempotent: true, asJSON: true})
	if err != nil {
		t.Fatalf("idempotent 409 should remain a successful no-op: %v", err)
	}
	requireNoopJSON(t, out.String(), "already_exists")

	out.Reset()
	err = classifyAPIError(&out, errors.New("HTTP 500: server error"), &rootFlags{asJSON: true})
	if err == nil {
		t.Fatal("HTTP 500 must remain a non-nil error")
	}
	var envelope map[string]any
	if decodeErr := json.Unmarshal(out.Bytes(), &envelope); decodeErr != nil {
		t.Fatalf("error envelope must be JSON: %v; body=%q", decodeErr, out.String())
	}
	if envelope["code"] != float64(5) {
		t.Fatalf("error envelope code = %v, want 5", envelope["code"])
	}
}

func TestWriteNoopReturnsTypedError(t *testing.T) {
	var out bytes.Buffer
	err := writeNoop(&out, &rootFlags{asJSON: true}, "already_exists", "already exists (no-op)")
	if err == nil {
		t.Fatal("writeNoop must return a non-nil typed error")
	}
	if ExitCode(err) != 5 {
		t.Fatalf("writeNoop exit code = %d, want 5", ExitCode(err))
	}
	requireNoopJSON(t, out.String(), "already_exists")
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("output writer failed")
}

func TestClassifyAPIErrorPropagatesNoopWriteError(t *testing.T) {
	err := classifyAPIError(failingWriter{}, errors.New("HTTP 409: conflict"), &rootFlags{idempotent: true, asJSON: true})
	if err == nil {
		t.Fatal("failed noop output must return a non-nil error")
	}
	if ExitCode(err) != 5 {
		t.Fatalf("failed noop output exit code = %d, want 5", ExitCode(err))
	}
}

func TestClassifyAPIErrorOnlyDoesNotWrite(t *testing.T) {
	stdout, stderr, err := captureStdoutStderr(t, func() error {
		return classifyAPIErrorOnly(errors.New("HTTP 409: conflict"))
	})
	if err == nil {
		t.Fatal("classify-only helper must return a non-nil error")
	}
	if ExitCode(err) != 5 {
		t.Fatalf("classify-only HTTP error should use API exit code, got %d", ExitCode(err))
	}
	if stdout != "" || stderr != "" {
		t.Fatalf("classify-only helper wrote output: stdout=%q stderr=%q", stdout, stderr)
	}
}

func TestClassifyAPIErrorPreservesTypedCLIError(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		flags    *rootFlags
		wantCode int
	}{
		{"semantic envelope error", usageErr(errors.New("semantic API envelope rejected input")), &rootFlags{}, 2},
		{"HTTP-like usage error with idempotent flags", usageErr(errors.New("HTTP 409: conflict")), &rootFlags{idempotent: true, asJSON: true}, 2},
		{"HTTP-like auth error", authErr(errors.New("HTTP 401: unauthorized")), &rootFlags{}, 4},
		{"HTTP-like api error with idempotent flags", apiErr(errors.New("HTTP 409: conflict")), &rootFlags{idempotent: true, asJSON: true}, 5},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, classified := captureStdoutStderr(t, func() error {
				return classifyAPIError(os.Stdout, tc.err, tc.flags)
			})

			if classified != tc.err {
				t.Fatalf("classifyAPIError should preserve typed cliError unchanged, got %#v", classified)
			}
			if got := ExitCode(classified); got != tc.wantCode {
				t.Fatalf("ExitCode(classifyAPIError(%T)) = %d, want %d", tc.err, got, tc.wantCode)
			}
			if stdout != "" {
				t.Fatalf("typed cliError pass-through should not write stdout, got %q", stdout)
			}
			if stderr != "" {
				t.Fatalf("typed cliError pass-through should not write stderr, got %q", stderr)
			}
		})
	}
}

func TestClassifyDeleteError404RequiresIgnoreMissing(t *testing.T) {
	err := classifyDeleteError(os.Stdout, errors.New("HTTP 404: not found"), &rootFlags{})
	if err == nil {
		t.Fatal("404 delete without --ignore-missing must be an error")
	}
	if ExitCode(err) != 3 {
		t.Fatalf("404 should classify as not found, got exit %d", ExitCode(err))
	}

	stdout, stderr, err := captureStdoutStderr(t, func() error {
		return classifyDeleteError(os.Stdout, errors.New("HTTP 404: not found"), &rootFlags{ignoreMissing: true, asJSON: true})
	})
	if err != nil {
		t.Fatalf("ignore-missing 404 should remain a successful no-op: %v", err)
	}
	if stderr != "" {
		t.Fatalf("json noop should not write stderr, got %q", stderr)
	}
	requireNoopJSON(t, stdout, "already_deleted")
}
`
	require.NoError(t, os.WriteFile(testPath, []byte(inlineTest), 0o644))

	requireGeneratedCompiles(t, outputDir)
	runGoCommandRequired(t, outputDir, "test", "-run", "Test(Classify|WriteNoop)", "./internal/cli")
}

func TestGeneratedHelpers_ClassifiesTypedRateLimitError(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "testratelimitclass",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/items", Description: "List items"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "testratelimitclass-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	helpers := readGeneratedFile(t, outputDir, "internal", "cli", "helpers.go")
	typedMatch := "var rateLimited *platform.RateLimitedError"
	require.Equal(t, 2, strings.Count(helpers, typedMatch),
		"both emitted classifiers must errors.As *platform.RateLimitedError before the HTTP-status switch")

	modulePath := generatedModulePath(t, outputDir)
	testPath := filepath.Join(outputDir, "internal", "cli", "rate_limit_classify_test.go")
	inlineTest := fmt.Sprintf(`package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	%q
)

func TestClassifyTypedRateLimit(t *testing.T) {
	limited := &platform.RateLimitedError{EndpointClass: "read", Attempts: 3}
	wrapped := fmt.Errorf("get items: %%w", limited)

	only := classifyAPIErrorOnly(limited)
	if got := ExitCode(only); got != 7 {
		t.Fatalf("classifyAPIErrorOnly(RateLimitedError) exit = %%d, want 7", got)
	}
	if got := ExitCode(classifyAPIErrorOnly(wrapped)); got != 7 {
		t.Fatalf("classifyAPIErrorOnly(wrapped RateLimitedError) exit = %%d, want 7", got)
	}

	var out bytes.Buffer
	classified := classifyAPIError(&out, limited, &rootFlags{asJSON: true})
	if got := ExitCode(classified); got != 7 {
		t.Fatalf("classifyAPIError(RateLimitedError) exit = %%d, want 7", got)
	}
	var envelope map[string]any
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
		t.Fatalf("typed rate-limit JSON envelope: %%v; body=%%q", err, out.String())
	}
	if envelope["code"] != float64(7) {
		t.Fatalf("typed rate-limit envelope code = %%v, want 7", envelope["code"])
	}
	errText, _ := envelope["error"].(string)
	if !strings.Contains(errText, "rate limited") {
		t.Fatalf("typed rate-limit envelope error = %%q, want rate limited", errText)
	}

	out.Reset()
	wrappedClassified := classifyAPIError(&out, wrapped, &rootFlags{asJSON: true})
	if got := ExitCode(wrappedClassified); got != 7 {
		t.Fatalf("classifyAPIError(wrapped RateLimitedError) exit = %%d, want 7", got)
	}

	out.Reset()
	http429 := classifyAPIError(&out, errors.New("HTTP 429: slow down"), &rootFlags{asJSON: true})
	if got := ExitCode(http429); got != 7 {
		t.Fatalf("HTTP 429 exit = %%d, want 7", got)
	}
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
		t.Fatalf("HTTP 429 JSON envelope: %%v; body=%%q", err, out.String())
	}
	if envelope["code"] != float64(7) {
		t.Fatalf("HTTP 429 envelope code = %%v, want 7", envelope["code"])
	}

	if got := ExitCode(classifyAPIErrorOnly(errors.New("HTTP 500: boom"))); got != 5 {
		t.Fatalf("HTTP 500 exit = %%d, want 5", got)
	}

	typed := usageErr(errors.New("semantic API envelope rejected input"))
	if got := classifyAPIErrorOnly(typed); got != typed {
		t.Fatalf("typed cliError pass-through changed: %%#v", got)
	}
	if got := ExitCode(typed); got != 2 {
		t.Fatalf("typed cliError exit = %%d, want 2", got)
	}
}
`, modulePath+"/internal/platform")

	require.NoError(t, os.WriteFile(testPath, []byte(inlineTest), 0o644))
	requireGeneratedCompiles(t, outputDir)
	runGoCommandRequired(t, outputDir, "test", "-run", "TestClassifyTypedRateLimit", "./internal/cli")
}

func TestGeneratedExport_ValidatesResourceArgument(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "testexport",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/testexport-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"stories": {Endpoints: map[string]spec.Endpoint{"list": {Method: "GET", Path: "/stories"}}},
			"items":   {Endpoints: map[string]spec.Endpoint{"list": {Method: "GET", Path: "/items"}}},
			"users":   {Endpoints: map[string]spec.Endpoint{"list": {Method: "GET", Path: "/users"}}},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "testexport-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	rootGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "root.go"))
	require.NoError(t, err)
	assert.Contains(t, string(rootGo), "rootCmd.AddCommand(newExportCmd(flags))")

	exportGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "export.go"))
	require.NoError(t, err)
	exportContent := string(exportGo)
	assert.Regexp(t, `"items":\s+true`, exportContent)
	assert.Regexp(t, `"stories":\s+true`, exportContent)
	assert.Regexp(t, `"users":\s+true`, exportContent)
	assert.Contains(t, exportContent, `unknown resource %q; valid: %s`)

	runGoCommandRequired(t, outputDir, "build", "-o", "./testexport-pp-cli", "./cmd/testexport-pp-cli")
	cmd := exec.Command(filepath.Join(outputDir, "testexport-pp-cli"), "export", "storiez")
	out, err := cmd.CombinedOutput()
	require.Error(t, err)
	assert.Contains(t, string(out), `unknown resource "storiez"; valid: items, stories, users`)
	if exitErr, ok := err.(*exec.ExitError); ok {
		assert.Equal(t, 2, exitErr.ExitCode())
	} else {
		t.Fatalf("expected ExitError, got %T", err)
	}
}

func TestGeneratedExport_OmittedWithoutBareCollectionEndpoint(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "testnoexport",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/testnoexport-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"stories": {Endpoints: map[string]spec.Endpoint{"get": {Method: "GET", Path: "/api/v1/stories/{id}"}}},
			"items":   {Endpoints: map[string]spec.Endpoint{"get": {Method: "GET", Path: "/api/v1/items/{id}"}}},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "testnoexport-pp-cli")
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Export: true}
	require.NoError(t, gen.Generate())

	rootGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "root.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(rootGo), "newExportCmd")

	_, err = os.Stat(filepath.Join(outputDir, "internal", "cli", "export.go"))
	assert.True(t, errors.Is(err, os.ErrNotExist), "export.go should not be emitted for APIs without bare collection endpoints")

	runGoCommandRequired(t, outputDir, "build", "./cmd/testnoexport-pp-cli")
}

func TestGeneratedHelpers_ConditionalDataLayerFunctions(t *testing.T) {
	t.Parallel()

	// A simple spec with no data-layer features. The profiler will compute
	// VisionSet.Store = false, so HasDataLayer stays false and provenance
	// helpers should be omitted.
	apiSpec := &spec.APISpec{
		Name:    "testdatalayer",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "api_key", Header: "X-Api-Key", EnvVars: []string{"TEST_API_KEY"}},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/testdatalayer-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/items", Description: "List items"},
				},
			},
		},
	}

	// Post-flip: opt out so this test exercises the non-learn shape it asserts.
	apiSpec.Learn.Disabled = true

	outputDir := filepath.Join(t.TempDir(), "testdatalayer-pp-cli")
	gen := New(apiSpec, outputDir)
	// Force VisionSet with Store=false to bypass profiler (which marks
	// read-heavy specs as offline-valuable). We're testing the template
	// conditional, not the profiler's decision.
	gen.VisionSet = VisionTemplateSet{Store: false, Export: true}
	require.NoError(t, gen.Generate())

	helpersGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
	require.NoError(t, err)
	content := string(helpersGo)

	// Without data layer, provenance helpers should be omitted
	assert.NotContains(t, content, "DataProvenance")
	assert.NotContains(t, content, "printProvenance")
	assert.NotContains(t, content, "wrapWithProvenance")
	assert.NotContains(t, content, "defaultDBPath")

	// Core helpers should still be present
	assert.Contains(t, content, "classifyAPIError")
	assert.Contains(t, content, "printOutputWithFlags")
	assert.Contains(t, content, "unwrapSingleKeyArray")
}

// TestGeneratedHelpers_WrapWithProvenanceUnwrapsSingleKeyEnvelope guards
// the runtime contract of wrapWithProvenance for single-key API envelopes.
// Without the unwrap, --json output for APIs that wrap collections in
// {"results":[...]}, {"data":[...]}, etc. ends up double-nested
// ({"meta":..., "results":{"results":[...]}}), forcing agents into
// API-specific jq paths instead of a stable .results[]. The behavior test
// is injected into the generated CLI and run with `go test`, so a template
// regression on the unwrap shape fails this test before any printed CLI
// inherits the bad output shape.
func TestGeneratedHelpers_WrapWithProvenanceUnwrapsSingleKeyEnvelope(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "envelopeunwrap",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/envelopeunwrap-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Items",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/items",
						Description: "List items",
						Response:    spec.ResponseDef{Type: "array"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true}
	require.NoError(t, gen.Generate())

	helpersGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
	require.NoError(t, err)
	src := string(helpersGo)
	assert.Contains(t, src, "func unwrapSingleKeyArray(",
		"helpers.go must define the unwrap helper")
	assert.Contains(t, src, "unwrapSingleKeyArray(data)",
		"wrapWithProvenance must call the unwrap helper on valid JSON data")

	runGoCommand(t, outputDir, "mod", "tidy")
	behaviorTest := `package cli

import (
	"encoding/json"
	"testing"
)

func TestUnwrapSingleKeyArray_KnownWrapperKeysUnwrap(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"results", ` + "`{\"results\":[{\"id\":\"a\"}]}`" + `, ` + "`[{\"id\":\"a\"}]`" + `},
		{"data", ` + "`{\"data\":[{\"id\":\"a\"}]}`" + `, ` + "`[{\"id\":\"a\"}]`" + `},
		{"items", ` + "`{\"items\":[1,2,3]}`" + `, ` + "`[1,2,3]`" + `},
		{"nodes", ` + "`{\"nodes\":[]}`" + `, ` + "`[]`" + `},
		{"entries", ` + "`{\"entries\":[\"x\"]}`" + `, ` + "`[\"x\"]`" + `},
		{"records", ` + "`{\"records\":[null]}`" + `, ` + "`[null]`" + `},
		{"results with pagination metadata sibling", ` + "`{\"results\":[{\"id\":\"a\"}],\"paging\":{\"next\":{\"after\":\"1\"}}}`" + `, ` + "`[{\"id\":\"a\"}]`" + `},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got := unwrapSingleKeyArray(json.RawMessage(tc.in))
			if string(got) != tc.want {
				t.Fatalf("unwrapSingleKeyArray(%s) = %s, want %s", tc.in, got, tc.want)
			}
		})
	}
}

func TestUnwrapSingleKeyArray_PassThroughs(t *testing.T) {
	cases := []struct {
		name string
		in   string
	}{
		{"bare array", ` + "`[{\"id\":\"a\"}]`" + `},
		{"multi-key object preserves cursor", ` + "`{\"results\":[],\"next_page_token\":\"abc\"}`" + `},
		{"two collection siblings", ` + "`{\"results\":[],\"items\":[]}`" + `},
		{"empty key alongside collection", ` + "`{\"\":[],\"results\":[]}`" + `},
		{"unknown wrapper with pagination metadata", ` + "`{\"payload\":[],\"paging\":{\"next\":{}}}`" + `},
		{"metadata without collection", ` + "`{\"paging\":{\"next\":{}}}`" + `},
		{"unknown wrapper key", ` + "`{\"payload\":[1,2]}`" + `},
		{"single key but not array value", ` + "`{\"data\":{\"issues\":{\"nodes\":[]}}}`" + `},
		{"single key but value is null", ` + "`{\"results\":null}`" + `},
		{"single key but value is string", ` + "`{\"data\":\"hello\"}`" + `},
		{"empty object", ` + "`{}`" + `},
		{"non-object scalar", ` + "`42`" + `},
		{"invalid json", ` + "`<xml/>`" + `},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got := unwrapSingleKeyArray(json.RawMessage(tc.in))
			if string(got) != tc.in {
				t.Fatalf("unwrapSingleKeyArray(%s) = %s, want unchanged", tc.in, got)
			}
		})
	}
}

func TestWrapWithProvenance_FlattensSingleKeyEnvelope(t *testing.T) {
	prov := DataProvenance{Source: "live"}
	wrapped, err := wrapWithProvenance(json.RawMessage(` + "`{\"results\":[{\"id\":\"a\"}]}`" + `), prov)
	if err != nil {
		t.Fatalf("wrapWithProvenance: %v", err)
	}
	var out struct {
		Meta    map[string]any    ` + "`json:\"meta\"`" + `
		Results []json.RawMessage ` + "`json:\"results\"`" + `
	}
	if err := json.Unmarshal(wrapped, &out); err != nil {
		t.Fatalf("output is not flat .results[]: %v\noutput: %s", err, wrapped)
	}
	if len(out.Results) != 1 {
		t.Fatalf("want 1 result, got %d (output: %s)", len(out.Results), wrapped)
	}
}

func TestWrapWithProvenance_PreservesMultiKeyResponseForCursor(t *testing.T) {
	prov := DataProvenance{Source: "live"}
	wrapped, err := wrapWithProvenance(json.RawMessage(` + "`{\"results\":[{\"id\":\"a\"}],\"next_page_token\":\"xyz\"}`" + `), prov)
	if err != nil {
		t.Fatalf("wrapWithProvenance: %v", err)
	}
	var out struct {
		Results map[string]json.RawMessage ` + "`json:\"results\"`" + `
	}
	if err := json.Unmarshal(wrapped, &out); err != nil {
		t.Fatalf("results should still be the original object: %v\noutput: %s", err, wrapped)
	}
	if _, ok := out.Results["next_page_token"]; !ok {
		t.Fatalf("cursor must remain accessible; output: %s", wrapped)
	}
}

func TestWrapWithProvenance_BareArrayUnchanged(t *testing.T) {
	prov := DataProvenance{Source: "live"}
	wrapped, err := wrapWithProvenance(json.RawMessage(` + "`[{\"id\":\"a\"}]`" + `), prov)
	if err != nil {
		t.Fatalf("wrapWithProvenance: %v", err)
	}
	var out struct {
		Results []json.RawMessage ` + "`json:\"results\"`" + `
	}
	if err := json.Unmarshal(wrapped, &out); err != nil {
		t.Fatalf("bare array must round-trip into .results[]: %v\noutput: %s", err, wrapped)
	}
	if len(out.Results) != 1 {
		t.Fatalf("want 1 result, got %d (output: %s)", len(out.Results), wrapped)
	}
}

func TestWrapWithProvenance_NonJSONRejected(t *testing.T) {
	prov := DataProvenance{Source: "live"}
	if _, err := wrapWithProvenance(json.RawMessage(` + "`<rss><channel/></rss>`" + `), prov); err == nil {
		t.Fatalf("wrapWithProvenance accepted non-JSON payload")
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "cli", "wrap_provenance_unwrap_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(behaviorTest), 0o644))
	runGoCommand(t, outputDir, "test", "./internal/cli", "-run", "TestUnwrapSingleKeyArray|TestWrapWithProvenance_")
}

// findMatchingBrace returns the index of the `}` that closes the `{` at
// openIdx. Treats `{` and `}` as raw bytes — only safe for generated Go
// regions known to contain no string literals or comments holding braces.
// Returns -1 when no match is found.
func findMatchingBrace(src string, openIdx int) int {
	if openIdx >= len(src) || src[openIdx] != '{' {
		return -1
	}
	depth := 0
	for i := openIdx; i < len(src); i++ {
		switch src[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// TestGeneratedListCommand_ProvenanceGatedByHumanTable asserts that the
// `N results (live|cached ...)` diagnostic is gated by wantsHumanTable in
// every generated list command. Without the gate the line leaks into stdout
// of agent-piped consumers — every printed CLI ships the same list-handler
// shape, so a template regression here re-introduces the leak everywhere.
func TestGeneratedListCommand_ProvenanceGatedByHumanTable(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "provenancegate",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/provenancegate-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			// Multi-endpoint resource exercises command_endpoint.go.tmpl.
			"items": {
				Description: "Items",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/items",
						Description: "List items",
						Response:    spec.ResponseDef{Type: "array"},
					},
					"get": {
						Method:      "GET",
						Path:        "/items/{id}",
						Description: "Get one item",
						Params:      []spec.Param{{Name: "id", Type: "string", Required: true, Positional: true, PathParam: true}},
					},
				},
			},
			// Single-endpoint resource exercises command_promoted.go.tmpl.
			"things": {
				Description: "Things",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/things",
						Description: "List things",
						Response:    spec.ResponseDef{Type: "array"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true}
	require.NoError(t, gen.Generate())

	cases := []struct {
		name string
		file string
	}{
		{"endpoint template", "items_list.go"},
		{"promoted template", "promoted_things.go"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", tc.file))
			require.NoError(t, err, "generated list command file must exist")
			src := string(body)

			require.Equal(t, 1, strings.Count(src, "printProvenance(cmd,"),
				"exactly one printProvenance call should remain; a second ungated call would re-leak the diagnostic")

			gateIdx := strings.Index(src, "if wantsHumanTable(cmd.OutOrStdout(), flags) {")
			require.GreaterOrEqual(t, gateIdx, 0,
				"printProvenance call must be wrapped in a wantsHumanTable gate")
			require.Equal(t, -1, strings.Index(src[:gateIdx], "printProvenance(cmd,"),
				"no ungated printProvenance call may precede the wantsHumanTable gate")

			openBraceOffset := strings.Index(src[gateIdx:], "{")
			require.GreaterOrEqual(t, openBraceOffset, 0, "gate must have an opening brace")
			closeBraceIdx := findMatchingBrace(src, gateIdx+openBraceOffset)
			require.Greater(t, closeBraceIdx, gateIdx, "gate must have a matching closing brace")
			provIdx := strings.Index(src[gateIdx:], "printProvenance(cmd,")
			require.GreaterOrEqual(t, provIdx, 0, "printProvenance must appear after the gate opens")
			require.Less(t, gateIdx+provIdx, closeBraceIdx,
				"printProvenance must appear between the gate's open and close braces, not after the block")
		})
	}
}

// --- Unit 3: Top-Level Command Promotion Tests ---

func TestToKebab(t *testing.T) {
	t.Parallel()

	tests := []struct {
		input    string
		expected string
	}{
		{"ISteamUser", "steam-user"},
		{"SteamUser", "steam-user"},
		{"users", "users"},
		{"IPlayerService", "player-service"},
		{"camelCase", "camel-case"},
		{"PascalCase", "pascal-case"},
		{"APIKey", "api-key"},
		{"simpleresource", "simpleresource"},
		{"ABC", "abc"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, toKebab(tt.input))
		})
	}
}

func TestBuildPromotedCommands(t *testing.T) {
	t.Parallel()

	t.Run("resource with list endpoint IS promoted (shortcut for resource group)", func(t *testing.T) {
		t.Parallel()
		s := &spec.APISpec{
			Name:    "test",
			Version: "0.1.0",
			BaseURL: "https://api.example.com",
			Resources: map[string]spec.Resource{
				"users": {
					Endpoints: map[string]spec.Endpoint{
						"list": {Method: "GET", Path: "/users", Description: "List users"},
					},
				},
			},
		}
		promoted := buildPromotedCommands(s)
		require.Len(t, promoted, 1)
		assert.Equal(t, "users", promoted[0].PromotedName)
	})

	t.Run("ISteamUser resource IS promoted (shortcut for resource group)", func(t *testing.T) {
		t.Parallel()
		s := &spec.APISpec{
			Name:    "test",
			Version: "0.1.0",
			BaseURL: "https://api.example.com",
			Resources: map[string]spec.Resource{
				"ISteamUser": {
					Endpoints: map[string]spec.Endpoint{
						"get_player_summaries": {Method: "GET", Path: "/ISteamUser/GetPlayerSummaries/v2", Description: "Get player summaries"},
					},
				},
			},
		}
		promoted := buildPromotedCommands(s)
		require.Len(t, promoted, 1)
		assert.Equal(t, "steam-user", promoted[0].PromotedName)
	})

	t.Run("resource named version is skipped (collides with built-in)", func(t *testing.T) {
		t.Parallel()
		s := &spec.APISpec{
			Name:    "test",
			Version: "0.1.0",
			BaseURL: "https://api.example.com",
			Resources: map[string]spec.Resource{
				"version": {
					Endpoints: map[string]spec.Endpoint{
						"get": {Method: "GET", Path: "/version", Description: "Get version"},
					},
				},
			},
		}
		promoted := buildPromotedCommands(s)
		assert.Empty(t, promoted)
	})

	t.Run("resource with no GET endpoints is skipped", func(t *testing.T) {
		t.Parallel()
		s := &spec.APISpec{
			Name:    "test",
			Version: "0.1.0",
			BaseURL: "https://api.example.com",
			Resources: map[string]spec.Resource{
				"items": {
					Endpoints: map[string]spec.Endpoint{
						"create": {Method: "POST", Path: "/items", Description: "Create item"},
						"delete": {Method: "DELETE", Path: "/items/{id}", Description: "Delete item"},
					},
				},
			},
		}
		promoted := buildPromotedCommands(s)
		assert.Empty(t, promoted)
	})

	t.Run("REST multi-endpoint resources are not promoted even when they have a list endpoint", func(t *testing.T) {
		t.Parallel()
		s := &spec.APISpec{
			Name:    "test",
			Version: "0.1.0",
			BaseURL: "https://api.example.com",
			Resources: map[string]spec.Resource{
				"items": {
					Endpoints: map[string]spec.Endpoint{
						"get": {Method: "GET", Path: "/items/{id}", Description: "Get item",
							Params: []spec.Param{{Name: "id", Type: "string", Positional: true}}},
						"list": {Method: "GET", Path: "/items", Description: "List items"},
					},
				},
			},
		}
		promoted := buildPromotedCommands(s)
		assert.Empty(t, promoted, "multi-endpoint resources stay nested so unknown subcommands cannot run a promoted parent action")
	})

	t.Run("GraphQL get/list resources promote get while keeping siblings", func(t *testing.T) {
		t.Parallel()
		s := &spec.APISpec{
			Name:                "linear",
			Version:             "0.1.0",
			BaseURL:             "https://api.linear.app",
			GraphQLEndpointPath: "/graphql",
			Resources: map[string]spec.Resource{
				"custom-views": {
					Endpoints: map[string]spec.Endpoint{
						"get": {
							Method:      "GET",
							Path:        "/graphql",
							Description: "Get a single custom view",
							Params:      []spec.Param{{Name: "id", Type: "string", Required: true, Positional: true}},
						},
						"list": {
							Method:      "GET",
							Path:        "/graphql",
							Description: "List custom views",
							Pagination:  &spec.Pagination{Type: "cursor", LimitParam: "first", CursorParam: "after"},
						},
					},
				},
				"cycles": {
					Endpoints: map[string]spec.Endpoint{
						"get": {
							Method:      "GET",
							Path:        "/graphql",
							Description: "Get a single cycle",
							Params:      []spec.Param{{Name: "id", Type: "string", Required: true, Positional: true}},
						},
						"list": {
							Method:      "GET",
							Path:        "/graphql",
							Description: "List cycles",
							Pagination:  &spec.Pagination{Type: "cursor", LimitParam: "first", CursorParam: "after"},
						},
					},
				},
			},
		}

		promoted := buildPromotedCommands(s)
		require.Len(t, promoted, 2)
		assert.Equal(t, "custom-views", promoted[0].PromotedName)
		assert.Equal(t, "get", promoted[0].EndpointName)
		assert.Equal(t, "cycles", promoted[1].PromotedName)
		assert.Equal(t, "get", promoted[1].EndpointName)
	})

	t.Run("deterministically skips multi-endpoint resources", func(t *testing.T) {
		t.Parallel()
		s := &spec.APISpec{
			Name:    "test",
			Version: "0.1.0",
			BaseURL: "https://api.example.com",
			Resources: map[string]spec.Resource{
				"widgets": {
					Endpoints: map[string]spec.Endpoint{
						"search": {Method: "GET", Path: "/widgets/search", Description: "Search widgets"},
						"list":   {Method: "GET", Path: "/widgets", Description: "List widgets"},
					},
				},
			},
		}
		for range 20 {
			promoted := buildPromotedCommands(s)
			assert.Empty(t, promoted)
		}
	})

	t.Run("deterministically orders promoted resources", func(t *testing.T) {
		t.Parallel()
		s := &spec.APISpec{
			Name:    "test",
			Version: "0.1.0",
			BaseURL: "https://api.example.com",
			Resources: map[string]spec.Resource{
				"widgets": {
					Endpoints: map[string]spec.Endpoint{
						"list": {Method: "GET", Path: "/widgets", Description: "List widgets"},
					},
				},
				"accounts": {
					Endpoints: map[string]spec.Endpoint{
						"list": {Method: "GET", Path: "/accounts", Description: "List accounts"},
					},
				},
			},
		}
		for range 20 {
			promoted := buildPromotedCommands(s)
			require.Len(t, promoted, 2)
			assert.Equal(t, "accounts", promoted[0].ResourceName)
			assert.Equal(t, "widgets", promoted[1].ResourceName)
		}
	})

	t.Run("single-endpoint POST resource IS promoted (e.g. login, logout, register)", func(t *testing.T) {
		t.Parallel()
		s := &spec.APISpec{
			Name:    "test",
			Version: "0.1.0",
			BaseURL: "https://api.example.com",
			Resources: map[string]spec.Resource{
				"login": {
					Endpoints: map[string]spec.Endpoint{
						"login": {Method: "POST", Path: "/Login", Description: "Log in to account"},
					},
				},
				"password-forgot": {
					Endpoints: map[string]spec.Endpoint{
						"forgot-password": {Method: "POST", Path: "/PasswordForgot", Description: "Request password reset email"},
					},
				},
			},
		}
		promoted := buildPromotedCommands(s)
		require.Len(t, promoted, 2, "both single-endpoint POST resources should promote — without this, UX becomes `<cli> login login --email …`")
		names := map[string]bool{}
		for _, p := range promoted {
			names[p.PromotedName] = true
		}
		assert.True(t, names["login"], "POST-only login resource should promote")
		assert.True(t, names["password-forgot"], "POST-only password-forgot resource should promote")
	})

	t.Run("single-endpoint POST with a depth-boundary JSON object is promoted", func(t *testing.T) {
		t.Parallel()
		s := &spec.APISpec{
			Name:    "test",
			Version: "0.1.0",
			BaseURL: "https://api.example.com",
			Resources: map[string]spec.Resource{
				"orders": {
					Endpoints: map[string]spec.Endpoint{
						"create": {
							Method:      "POST",
							Path:        "/orders",
							Description: "Create order",
							Body: []spec.Param{
								{
									Name: "level0",
									Type: "object",
									Fields: []spec.Param{
										{
											Name: "level1",
											Type: "object",
											Fields: []spec.Param{
												{
													Name: "level2",
													Type: "object",
													Fields: []spec.Param{
														{
															Name: "tooDeep",
															Type: "string",
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
		}

		promoted := buildPromotedCommands(s)
		require.Len(t, promoted, 1, "the depth-boundary object flag keeps the complete body reachable in promoted commands")
		assert.Equal(t, "orders", promoted[0].PromotedName)
	})

	t.Run("multi-endpoint resource still requires GET for promotion (write-only resources stay nested)", func(t *testing.T) {
		t.Parallel()
		s := &spec.APISpec{
			Name:    "test",
			Version: "0.1.0",
			BaseURL: "https://api.example.com",
			Resources: map[string]spec.Resource{
				"mutations": {
					Endpoints: map[string]spec.Endpoint{
						"create": {Method: "POST", Path: "/m", Description: "create"},
						"delete": {Method: "DELETE", Path: "/m/{id}", Description: "delete"},
					},
				},
			},
		}
		promoted := buildPromotedCommands(s)
		assert.Empty(t, promoted, "multi-endpoint resources without a GET should not promote — picking one mutation as the 'default' is surprising")
	})

	t.Run("all built-in names are skipped", func(t *testing.T) {
		t.Parallel()
		resources := map[string]spec.Resource{}
		for name := range builtinCommands {
			resources[name] = spec.Resource{
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/" + name, Description: "List " + name},
				},
			}
		}
		s := &spec.APISpec{
			Name:      "test",
			Version:   "0.1.0",
			BaseURL:   "https://api.example.com",
			Resources: resources,
		}
		promoted := buildPromotedCommands(s)
		assert.Empty(t, promoted)
	})
}

func TestGeneratedOutput_PromotedCommandExists(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "promtest",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "api_key", Header: "X-Api-Key", EnvVars: []string{"PROM_API_KEY"}},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/promtest-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"users": {
				Description: "Manage users",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/users",
						Description: "List all users",
						Response:    spec.ResponseDef{Type: "object", Item: "UsersEnvelope"},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"UsersEnvelope": {
				Fields: []spec.TypeField{
					{Name: "status", Type: "string"},
					{Name: "data", Type: "array"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "promtest-pp-cli")
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, MCP: true}
	require.NoError(t, gen.Generate())

	// Promoted command file SHOULD exist — it provides a user-friendly shortcut.
	promotedFile := filepath.Join(outputDir, "internal", "cli", "promoted_users.go")
	assert.FileExists(t, promotedFile)

	helpersSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
	require.NoError(t, err)
	assert.Contains(t, string(helpersSrc), "func extractResponseData(",
		"helpers.go must emit extractResponseData when promoted commands can hit status/data envelopes")

	// The call site must be emitted alongside the helper: emission and call are
	// both gated on HasResponseUnwrap, so on the envelope path the helper is
	// emitted AND invoked. Asserting both present locks the gates together — a
	// helper emitted-but-uncalled (still-dead) or called-but-unemitted (build
	// break) would fail one of these two assertions.
	promotedSrc, err := os.ReadFile(promotedFile)
	require.NoError(t, err)
	assert.Contains(t, string(promotedSrc), "data = extractResponseData(data)",
		"promoted command must call extractResponseData on the envelope path")
	requireGeneratedCompiles(t, outputDir)

	// The resource parent command should NOT be generated — the promoted command replaces it.
	// Generating both would leave the parent as dead code (never wired to root).
	assert.NoFileExists(t, filepath.Join(outputDir, "internal", "cli", "users.go"))
}

func TestGeneratedOutput_GraphQLGetListResourcePromotesGet(t *testing.T) {
	t.Parallel()

	const sdl = `
type Query {
  cycle(
    id: String!
  ): Cycle!
  cycles(
    first: Int
    after: String
  ): CycleConnection!
}

type Cycle {
  id: ID!
  name: String!
}

type CycleConnection {
  nodes: [Cycle!]!
  pageInfo: PageInfo!
}

type PageInfo {
  hasNextPage: Boolean!
  endCursor: String
}
`

	apiSpec, err := graphql.ParseSDLBytes("linear-schema.graphql", []byte(sdl))
	require.NoError(t, err)

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	promotedPath := filepath.Join(outputDir, "internal", "cli", "promoted_cycles.go")
	promotedSrc, err := os.ReadFile(promotedPath)
	require.NoError(t, err)
	assert.Contains(t, string(promotedSrc), `Use:   "cycles <id>"`)
	assert.Contains(t, string(promotedSrc), "cmd.AddCommand(newCyclesListCmd(flags))")
	assert.FileExists(t, filepath.Join(outputDir, "internal", "cli", "cycles_list.go"))
	assert.NoFileExists(t, filepath.Join(outputDir, "internal", "cli", "cycles.go"))
	assert.NoFileExists(t, filepath.Join(outputDir, "internal", "cli", "cycles_get.go"))
}

func TestGeneratedOutput_ExtractResponseDataHelperSkippedForPromotedNonEnvelope(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "promnonenvelope",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "api_key", Header: "X-Api-Key", EnvVars: []string{"PROM_NON_ENVELOPE_API_KEY"}},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/promnonenvelope-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"users": {
				Description: "Manage users",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/users",
						Description: "List all users",
						Response:    spec.ResponseDef{Type: "object", Item: "UsersList"},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"UsersList": {
				Fields: []spec.TypeField{
					{Name: "results", Type: "array"},
					{Name: "total_count", Type: "integer"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "promnonenvelope-pp-cli")
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, MCP: true}
	require.NoError(t, gen.Generate())

	helpersSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(helpersSrc), "func extractResponseData(",
		"helpers.go must skip extractResponseData when promoted commands do not advertise status/success+data envelopes")
	requireGeneratedCompiles(t, outputDir)
}

func TestGeneratedOutput_ExtractResponseDataHelperOnlyForPromotedCommands(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "noprom",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "api_key", Header: "X-Api-Key", EnvVars: []string{"NO_PROM_API_KEY"}},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/noprom-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"users": {
				Description: "Manage users",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/users", Description: "List users"},
					"get": {
						Method:      "GET",
						Path:        "/users/{id}",
						Description: "Get user",
						Params:      []spec.Param{{Name: "id", Type: "string", Required: true, Positional: true}},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "noprom-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	helpersSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(helpersSrc), "func extractResponseData(",
		"helpers.go must not emit promoted-command-only helpers when no promoted command can call them")
	requireGeneratedCompiles(t, outputDir)
}

func TestGeneratedOutput_ExtractResponseDataHelperSkippedForPromotedNoStoreCLI(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "promnostore",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "api_key", Header: "X-Api-Key", EnvVars: []string{"PROM_NO_STORE_API_KEY"}},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/promnostore-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"users": {
				Description: "Manage users",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/users", Description: "List all users"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "promnostore-pp-cli")
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{MCP: true}
	require.NoError(t, gen.Generate())

	promotedSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "promoted_users.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(promotedSrc), "extractResponseData(",
		"promoted commands without a local store do not call the unwrap helper")

	helpersSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(helpersSrc), "func extractResponseData(",
		"helpers.go must not emit extractResponseData when promoted commands cannot call it")
	requireGeneratedCompiles(t, outputDir)
}

func TestGeneratedOutput_PromotedCommandKeepsSubresourceParents(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "promsub",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "api_key", Header: "X-Api-Key", EnvVars: []string{"PROM_SUB_API_KEY"}},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/promsub-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"account": {
				Description: "Manage accounts",
				Endpoints: map[string]spec.Endpoint{
					"get": {
						Method:      "GET",
						Path:        "/account/{accountId}",
						Description: "Get account",
						Params:      []spec.Param{{Name: "accountId", Type: "string", Required: true, Positional: true}},
					},
				},
				SubResources: map[string]spec.Resource{
					"cards": {
						Description: "Manage cards",
						Endpoints: map[string]spec.Endpoint{
							"get-account": {
								Method:      "GET",
								Path:        "/account/{accountId}/cards",
								Description: "Get account cards",
								Alias:       "get",
								Params:      []spec.Param{{Name: "accountId", Type: "string", Required: true, Positional: true}},
							},
						},
					},
					"statements": {
						Description: "Manage statements",
						Endpoints: map[string]spec.Endpoint{
							"get-account": {
								Method:      "GET",
								Path:        "/account/{accountId}/statements",
								Description: "Get account statements",
								Alias:       "get",
								Params:      []spec.Param{{Name: "accountId", Type: "string", Required: true, Positional: true}},
							},
						},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "promsub-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	promotedSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "promoted_account.go"))
	require.NoError(t, err)
	assert.Contains(t, string(promotedSrc), "newAccountCardsCmd(flags)")
	assert.Contains(t, string(promotedSrc), "newAccountStatementsCmd(flags)")
	assert.NotContains(t, string(promotedSrc), "newAccountCardsGetAccountCmd(flags)")
	assert.NotContains(t, string(promotedSrc), "newAccountStatementsGetAccountCmd(flags)")

	cardsSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "account_cards_get-account.go"))
	require.NoError(t, err)
	assert.Contains(t, string(cardsSrc), `"get-account <accountId>"`)
	assert.NotContains(t, string(cardsSrc), "550e8400-e29b-41d4-a716-446655440000")
	assert.NotRegexp(t, `Example:\s+"  promsub-pp-cli account get-account `, string(cardsSrc))
}

func TestExampleLineUsesRenderedCommandAndFlagNames(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("example-render")
	g := New(apiSpec, t.TempDir())

	endpoint := spec.Endpoint{
		Method: "POST",
		Path:   "/account/{accountId}/request-send-money",
		Params: []spec.Param{
			{Name: "accountId", Type: "string", Required: true, Positional: true, Example: "acct_123"},
		},
		Body: []spec.Param{
			{Name: "idempotencyKey", Type: "string", Required: true, Example: "idem-1"},
		},
	}

	got := g.exampleLine("account request-send-money", "request_send_money", endpoint)

	assert.Contains(t, got, "example-render-pp-cli account request-send-money request-send-money")
	assert.Contains(t, got, "acct_123")
	assert.Contains(t, got, "--idempotency-key idem-1")
	assert.NotContains(t, got, "request_send_money")
	assert.NotContains(t, got, "--idempotencyKey")
}

func TestExampleLineKebabCasesSnakeResourcePath(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("example-kebab")
	g := New(apiSpec, t.TempDir())

	got := g.exampleLine("time_entries", "list", spec.Endpoint{
		Method:      "GET",
		Path:        "/time_entries",
		Description: "List time entries",
	})
	assert.Equal(t, "  example-kebab-pp-cli time-entries list", got)

	got = g.exampleLine("items", "list", spec.Endpoint{
		Method: "GET",
		Path:   "/items",
	})
	assert.Equal(t, "  example-kebab-pp-cli items list", got)

	got = g.exampleLine("issue_categories", "list", spec.Endpoint{
		Method:  "GET",
		Path:    "/issue_categories",
		Example: "  example-kebab-pp-cli issue_categories list --from-spec",
	})
	assert.Equal(t, "  example-kebab-pp-cli issue_categories list --from-spec", got)
}

func TestGeneratedCommandExampleKebabCasesSnakeResource(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("snake-example")
	apiSpec.Resources = map[string]spec.Resource{
		"time_entries": {
			Description: "Time entries",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:      "GET",
					Path:        "/time_entries",
					Description: "List time entries",
				},
				"get": {
					Method:      "GET",
					Path:        "/time_entries/{id}",
					Description: "Get a time entry",
					Params:      []spec.Param{{Name: "id", Type: "string", Required: true, Positional: true}},
				},
			},
		},
		"items": {
			Description: "Items",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:      "GET",
					Path:        "/items",
					Description: "List items",
				},
				"get": {
					Method:      "GET",
					Path:        "/items/{id}",
					Description: "Get an item",
					Params:      []spec.Param{{Name: "id", Type: "string", Required: true, Positional: true}},
				},
			},
		},
		"issue_categories": {
			Description: "Issue categories",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:      "GET",
					Path:        "/issue_categories",
					Description: "List issue categories",
					Example:     "  snake-example-pp-cli issue_categories list --from-spec",
				},
				"get": {
					Method:      "GET",
					Path:        "/issue_categories/{id}",
					Description: "Get an issue category",
					Params:      []spec.Param{{Name: "id", Type: "string", Required: true, Positional: true}},
				},
			},
		},
		"my_account": {
			Description: "Current account",
			Endpoints: map[string]spec.Endpoint{
				"get": {
					Method:      "GET",
					Path:        "/my_account",
					Description: "Get current account",
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	timeEntries := readGeneratedFile(t, outputDir, "internal", "cli", "time_entries_list.go")
	assert.Contains(t, timeEntries, `Example:     "  snake-example-pp-cli time-entries list"`)
	assert.NotContains(t, timeEntries, "time_entries list")

	parent := readGeneratedFile(t, outputDir, "internal", "cli", "time_entries.go")
	assert.Regexp(t, `Use:\s+"time-entries"`, parent)

	items := readGeneratedFile(t, outputDir, "internal", "cli", "items_list.go")
	assert.Contains(t, items, `Example:     "  snake-example-pp-cli items list"`)

	overridden := readGeneratedFile(t, outputDir, "internal", "cli", "issue_categories_list.go")
	assert.Contains(t, overridden, `Example:     "  snake-example-pp-cli issue_categories list --from-spec"`)

	promoted := readGeneratedFile(t, outputDir, "internal", "cli", "promoted_my-account.go")
	assert.Contains(t, promoted, `Example:     "  snake-example-pp-cli my-account"`)
	assert.NotContains(t, promoted, "snake-example-pp-cli my_account")

	requireGeneratedCompiles(t, outputDir)
}

func TestGeneratedCommandExampleKeepsDispatchParamDefault(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("dispatch-default")
	apiSpec.Resources["domain"] = spec.Resource{
		Description: "Domain reports",
		Endpoints: map[string]spec.Endpoint{
			"rank": {
				Method:      "GET",
				Path:        "/",
				Description: "Fetch a domain rank report",
				Params: []spec.Param{
					{Name: "type", Type: "string", Required: true, Default: "domain_rank", Description: "Report type"},
					{Name: "domain", Type: "string", Required: true, Description: "Domain"},
				},
			},
			"list": {
				Method:      "GET",
				Path:        "/domains",
				Description: "List domains",
				Params: []spec.Param{
					{Name: "limit", Type: "integer", Required: true, Default: 100, Description: "Limit"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "dispatch-default-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	rankSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "domain_rank.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(rankSrc), "example-value")
	assert.NotContains(t, string(rankSrc), "TODO: replace placeholder example values")
	assert.NotContains(t, string(rankSrc), "Example:")
	assert.NotContains(t, string(rankSrc), "pp:happy-args")

	listSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "domain_list.go"))
	require.NoError(t, err)
	assert.Contains(t, string(listSrc), `dispatch-default-pp-cli domain list --limit 100`)
	assert.Contains(t, string(listSrc), `"pp:happy-args": "--limit=100"`)
}

func TestGeneratedCommandExampleUsesSchemaHintsForRequiredParams(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("schema-hints")
	apiSpec.Resources["reports"] = spec.Resource{
		Description: "Reports",
		Endpoints: map[string]spec.Endpoint{
			"create": {
				Method:      "POST",
				Path:        "/reports",
				Description: "Create report",
				Params: []spec.Param{
					{Name: "exampleParam", Type: "string", Required: true, Example: "from-example", Description: "Explicit example"},
					{Name: "enumParam", Type: "string", Required: true, Enum: []string{"snippet"}, Description: "Enum parameter"},
					{Name: "defaultParam", Type: "string", Required: true, Default: []any{"from-default"}, Description: "Default parameter"},
					{Name: "app", Type: "string", Required: true, Description: "App name, e.g. INSTANTLY, SMARTLEAD"},
					{Name: "fallback", Type: "string", Required: true, Description: "Fallback parameter"},
				},
				Body: []spec.Param{
					{Name: "kind", Type: "string", Required: true, Example: "summary", Description: "Report kind"},
				},
			},
			"list": {
				Method:      "GET",
				Path:        "/reports",
				Description: "List reports",
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	source := readGeneratedFile(t, outputDir, "internal", "cli", "reports_create.go")
	assert.NotContains(t, source, "example-value",
		"mixed derivable/underivable required params must not ship placeholder Example strings")
	assert.NotContains(t, source, `// TODO: replace placeholder example values before relying on this for live dogfood.`)
	assert.NotContains(t, source, "pp:happy-args",
		"happy-args must stay unset when any required input is underivable")
	assert.NotContains(t, source, "Example:")
	requireGeneratedCompiles(t, outputDir)
}

func TestGeneratedCommandExamplePrefersNarrativeQuickStart(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("narrative-examples")
	apiSpec.Resources["users"] = spec.Resource{
		Description: "Users",
		Endpoints: map[string]spec.Endpoint{
			"list": {
				Method:      "GET",
				Path:        "/users",
				Description: "List users",
				Params: []spec.Param{
					{Name: "pcgs_no", FlagName: "pcgs-no", Type: "string", Required: true, Description: "PCGS number"},
				},
			},
			"get": {
				Method:      "GET",
				Path:        "/users/{id}",
				Description: "Get a user",
				Params:      []spec.Param{{Name: "id", Type: "string", Required: true, Positional: true}},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.Narrative = &ReadmeNarrative{
		QuickStart: []QuickStartStep{
			{Command: "narrative-examples-pp-cli users list --pcgs-no 7356"},
		},
	}
	require.NoError(t, gen.Generate())

	source := readGeneratedFile(t, outputDir, "internal", "cli", "users_list.go")
	assert.Contains(t, source, `"  narrative-examples-pp-cli users list --pcgs-no 7356"`)
	assert.NotContains(t, source, "--pcgs-no example-value")
}

func TestGeneratedCommandExampleFallsBackWhenNarrativeDoesNotMatchCommand(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("narrative-fallback")
	apiSpec.Resources["users"] = spec.Resource{
		Description: "Users",
		Endpoints: map[string]spec.Endpoint{
			"list": {
				Method:      "GET",
				Path:        "/users",
				Description: "List users",
				Params: []spec.Param{
					{Name: "pcgs_no", FlagName: "pcgs-no", Type: "string", Required: true, Description: "PCGS number"},
				},
			},
			"get": {
				Method:      "GET",
				Path:        "/users/{id}",
				Description: "Get a user",
				Params:      []spec.Param{{Name: "id", Type: "string", Required: true, Positional: true}},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.Narrative = &ReadmeNarrative{
		QuickStart: []QuickStartStep{
			{Command: "narrative-fallback-pp-cli projects list --project-id p_12345"},
		},
	}
	require.NoError(t, gen.Generate())

	source := readGeneratedFile(t, outputDir, "internal", "cli", "users_list.go")
	assert.NotContains(t, source, "example-value")
	assert.NotContains(t, source, "p_12345")
	assert.NotContains(t, source, "Example:")
	assert.NotContains(t, source, "pp:happy-args")
}

func TestGeneratedCommandExampleUsesNarrativeRecipeWhenQuickStartDoesNotMatch(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("narrative-recipes")
	apiSpec.Resources["users"] = spec.Resource{
		Description: "Users",
		Endpoints: map[string]spec.Endpoint{
			"list": {
				Method:      "GET",
				Path:        "/users",
				Description: "List users",
				Params: []spec.Param{
					{Name: "pcgs_no", FlagName: "pcgs-no", Type: "string", Required: true, Description: "PCGS number"},
				},
			},
			"get": {
				Method:      "GET",
				Path:        "/users/{id}",
				Description: "Get a user",
				Params:      []spec.Param{{Name: "id", Type: "string", Required: true, Positional: true}},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.Narrative = &ReadmeNarrative{
		QuickStart: []QuickStartStep{
			{Command: "narrative-recipes-pp-cli projects list --project-id p_12345"},
		},
		Recipes: []Recipe{
			{Title: "List users", Command: "narrative-recipes-pp-cli users list --pcgs-no 1106065"},
		},
	}
	require.NoError(t, gen.Generate())

	source := readGeneratedFile(t, outputDir, "internal", "cli", "users_list.go")
	assert.Contains(t, source, `"  narrative-recipes-pp-cli users list --pcgs-no 1106065"`)
	assert.NotContains(t, source, "--pcgs-no example-value")
}

func TestGeneratedPromotedCommandExamplePrefersNarrativeQuickStart(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("narrative-promoted")
	apiSpec.Resources["lookup"] = spec.Resource{
		Description: "Lookup",
		Endpoints: map[string]spec.Endpoint{
			"create": {
				Method:      "POST",
				Path:        "/lookup",
				Description: "Lookup an item",
				Body: []spec.Param{
					{Name: "pcgs_no", FlagName: "pcgs-no", Type: "string", Required: true, Description: "PCGS number"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.Narrative = &ReadmeNarrative{
		QuickStart: []QuickStartStep{
			{Command: "narrative-promoted-pp-cli lookup --pcgs-no 7356"},
		},
	}
	require.NoError(t, gen.Generate())

	source := readGeneratedFile(t, outputDir, "internal", "cli", "promoted_lookup.go")
	assert.Contains(t, source, `"  narrative-promoted-pp-cli lookup --pcgs-no 7356"`)
	assert.NotContains(t, source, "--pcgs-no example-value")
}

func TestGeneratedCommandExampleEscapesQuotedNarrativeArgs(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("narrative-quotes")
	apiSpec.Resources["lookup"] = spec.Resource{
		Description: "Search",
		Endpoints: map[string]spec.Endpoint{
			"list": {
				Method:      "GET",
				Path:        "/search",
				Description: "Search items",
				Params: []spec.Param{
					{Name: "query", Type: "string", Required: true, Description: "Search query"},
				},
			},
			"get": {
				Method:      "GET",
				Path:        "/search/{id}",
				Description: "Get a search result",
				Params:      []spec.Param{{Name: "id", Type: "string", Required: true, Positional: true}},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.Narrative = &ReadmeNarrative{
		QuickStart: []QuickStartStep{
			{Command: `narrative-quotes-pp-cli lookup list --query "peace dollar"`},
		},
	}
	require.NoError(t, gen.Generate())

	source := readGeneratedFile(t, outputDir, "internal", "cli", "lookup_list.go")
	assert.Contains(t, source, `"  narrative-quotes-pp-cli lookup list --query \"peace dollar\""`)
	assert.NotContains(t, source, "--query example-value")
}

func TestGeneratedCommandExampleMatchesNarrativeWithLeadingGlobalFlag(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("narrative-global-flag")
	apiSpec.Resources["users"] = spec.Resource{
		Description: "Users",
		Endpoints: map[string]spec.Endpoint{
			"list": {
				Method:      "GET",
				Path:        "/users",
				Description: "List users",
				Params: []spec.Param{
					{Name: "pcgs_no", FlagName: "pcgs-no", Type: "string", Required: true, Description: "PCGS number"},
				},
			},
			"get": {
				Method:      "GET",
				Path:        "/users/{id}",
				Description: "Get a user",
				Params:      []spec.Param{{Name: "id", Type: "string", Required: true, Positional: true}},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.Narrative = &ReadmeNarrative{
		QuickStart: []QuickStartStep{
			{Command: "narrative-global-flag-pp-cli --json users list --pcgs-no 7356"},
		},
	}
	require.NoError(t, gen.Generate())

	source := readGeneratedFile(t, outputDir, "internal", "cli", "users_list.go")
	assert.Contains(t, source, `"  narrative-global-flag-pp-cli --json users list --pcgs-no 7356"`)
	assert.NotContains(t, source, "--pcgs-no example-value")
}

func TestGeneratedCommandExampleMatchesNarrativeAlias(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("narrative-alias")
	apiSpec.Resources["accounts"] = spec.Resource{
		Description: "Accounts",
		Endpoints: map[string]spec.Endpoint{
			"get-account": {
				Method:      "GET",
				Path:        "/accounts/{accountId}",
				Description: "Get account",
				Alias:       "get",
				Params:      []spec.Param{{Name: "accountId", Type: "string", Required: true, Positional: true}},
			},
			"list": {
				Method:      "GET",
				Path:        "/accounts",
				Description: "List accounts",
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.Narrative = &ReadmeNarrative{
		QuickStart: []QuickStartStep{
			{Command: "narrative-alias-pp-cli accounts get acct_123"},
		},
	}
	require.NoError(t, gen.Generate())

	source := readGeneratedFile(t, outputDir, "internal", "cli", "accounts_get-account.go")
	assert.Contains(t, source, `"  narrative-alias-pp-cli accounts get acct_123"`)
	assert.NotContains(t, source, "550e8400-e29b-41d4-a716-446655440000")
}

func TestGeneratedCommandExampleMatchesLocalFlagBeforePositional(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("narrative-local-flag")
	apiSpec.Resources["customers"] = spec.Resource{
		Description: "Customers",
		Endpoints: map[string]spec.Endpoint{
			"get": {
				Method:      "GET",
				Path:        "/customers/{id}",
				Description: "Get customer",
				Params: []spec.Param{
					{Name: "id", Type: "string", Required: true, Positional: true},
					{Name: "expand", Type: "string", Description: "Expansion"},
				},
			},
			"list": {
				Method:      "GET",
				Path:        "/customers",
				Description: "List customers",
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.Narrative = &ReadmeNarrative{
		QuickStart: []QuickStartStep{
			{Command: "narrative-local-flag-pp-cli customers get --expand subscriptions cus_123"},
		},
	}
	require.NoError(t, gen.Generate())

	source := readGeneratedFile(t, outputDir, "internal", "cli", "customers_get.go")
	assert.Contains(t, source, `"  narrative-local-flag-pp-cli customers get --expand subscriptions cus_123"`)
	assert.NotContains(t, source, "550e8400-e29b-41d4-a716-446655440000")
}

func TestGeneratedCommandExampleUsesMatchedNarrativeChainSegment(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("narrative-chain")
	apiSpec.Resources["users"] = spec.Resource{
		Description: "Users",
		Endpoints: map[string]spec.Endpoint{
			"list": {
				Method:      "GET",
				Path:        "/users",
				Description: "List users",
				Params: []spec.Param{
					{Name: "pcgs_no", FlagName: "pcgs-no", Type: "string", Required: true, Description: "PCGS number"},
				},
			},
			"get": {
				Method:      "GET",
				Path:        "/users/{id}",
				Description: "Get a user",
				Params:      []spec.Param{{Name: "id", Type: "string", Required: true, Positional: true}},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.Narrative = &ReadmeNarrative{
		QuickStart: []QuickStartStep{
			{Command: "narrative-chain-pp-cli users list --pcgs-no 7356 && narrative-chain-pp-cli users get 7356"},
		},
	}
	require.NoError(t, gen.Generate())

	source := readGeneratedFile(t, outputDir, "internal", "cli", "users_list.go")
	assert.Contains(t, source, `"  narrative-chain-pp-cli users list --pcgs-no 7356"`)
	assert.NotContains(t, source, "&& narrative-chain-pp-cli users get")
	assert.NotContains(t, source, "--pcgs-no example-value")
}

func TestGeneratedPromotedCommandExampleRejectsNarrativeChildCommand(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("narrative-promoted-child")
	apiSpec.Resources["account"] = spec.Resource{
		Description: "Account",
		Endpoints: map[string]spec.Endpoint{
			"get": {
				Method:      "GET",
				Path:        "/account/{accountId}",
				Description: "Get account",
				Params:      []spec.Param{{Name: "accountId", Type: "string", Required: true, Positional: true}},
			},
		},
		SubResources: map[string]spec.Resource{
			"cards": {
				Description: "Cards",
				Endpoints: map[string]spec.Endpoint{
					"get-account": {
						Method:      "GET",
						Path:        "/account/{accountId}/cards",
						Description: "Get cards",
						Params:      []spec.Param{{Name: "accountId", Type: "string", Required: true, Positional: true}},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.Narrative = &ReadmeNarrative{
		QuickStart: []QuickStartStep{
			{Command: "narrative-promoted-child-pp-cli account cards get-account 7356"},
		},
	}
	require.NoError(t, gen.Generate())

	source := readGeneratedFile(t, outputDir, "internal", "cli", "promoted_account.go")
	assert.NotContains(t, source, "550e8400-e29b-41d4-a716-446655440000")
	assert.NotContains(t, source, "account cards get-account")
	assert.NotContains(t, source, "Example:")
}

func TestGeneratedPromotedCommandExampleRejectsUnpromotedNarrativePath(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("narrative-unpromoted-path")
	apiSpec.Resources["lookup"] = spec.Resource{
		Description: "Lookup",
		Endpoints: map[string]spec.Endpoint{
			"create": {
				Method:      "POST",
				Path:        "/lookup",
				Description: "Lookup an item",
				Body: []spec.Param{
					{Name: "pcgs_no", FlagName: "pcgs-no", Type: "string", Required: true, Description: "PCGS number"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.Narrative = &ReadmeNarrative{
		QuickStart: []QuickStartStep{
			{Command: "narrative-unpromoted-path-pp-cli lookup create --pcgs-no 7356"},
		},
	}
	require.NoError(t, gen.Generate())

	source := readGeneratedFile(t, outputDir, "internal", "cli", "promoted_lookup.go")
	assert.NotContains(t, source, "example-value")
	assert.NotContains(t, source, `"  narrative-unpromoted-path-pp-cli lookup create --pcgs-no 7356"`)
	assert.NotContains(t, source, "Example:")
}

func TestDetectAgentMoneyWorkflowFromGenericMoneyMovementShape(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("treasury")
	apiSpec.Resources = map[string]spec.Resource{
		"account": {
			Description: "Manage accounts",
			Endpoints: map[string]spec.Endpoint{
				"get": {
					Method:      "GET",
					Path:        "/account/{accountId}",
					Description: "Get account",
					Params:      []spec.Param{{Name: "accountId", Type: "string", Required: true, Positional: true}},
				},
			},
			SubResources: map[string]spec.Resource{
				"request-send-money": {
					Description: "Manage send-money requests",
					Endpoints: map[string]spec.Endpoint{
						"request_send_money": {
							Method:      "POST",
							Path:        "/account/{accountId}/request-send-money",
							Description: "Create send-money request",
							Alias:       "create",
							Params:      []spec.Param{{Name: "accountId", Type: "string", Required: true, Positional: true}},
							Body: []spec.Param{
								{Name: "amount", Type: "number", Required: true},
								{Name: "recipientId", Type: "string", Required: true},
								{Name: "paymentMethod", Type: "string", Required: true},
								{Name: "idempotencyKey", Type: "string", Required: true},
							},
						},
					},
				},
				"transactions": {
					Description: "Manage transactions",
					Endpoints: map[string]spec.Endpoint{
						"create": {
							Method:      "POST",
							Path:        "/account/{accountId}/transactions",
							Description: "Create transaction",
							Params:      []spec.Param{{Name: "accountId", Type: "string", Required: true, Positional: true}},
							Body: []spec.Param{
								{Name: "amount", Type: "number", Required: true},
								{Name: "recipientId", Type: "string", Required: true},
								{Name: "paymentMethod", Type: "string", Required: true},
								{Name: "idempotencyKey", Type: "string", Required: true},
								{Name: "externalMemo", Type: "string"},
								{Name: "purpose", Type: "object"},
							},
						},
					},
				},
			},
		},
		"transfer": {
			Description: "Move funds between accounts",
			Endpoints: map[string]spec.Endpoint{
				"create": {
					Method:      "POST",
					Path:        "/transfer",
					Description: "Create transfer",
					Body: []spec.Param{
						{Name: "sourceAccountId", Type: "string", Required: true},
						{Name: "destinationAccountId", Type: "string", Required: true},
						{Name: "amount", Type: "number", Required: true},
						{Name: "idempotencyKey", Type: "string", Required: true},
					},
				},
			},
		},
	}

	workflow := detectAgentMoneyWorkflow(apiSpec, map[string]string{"transfer": "create"})

	require.NotNil(t, workflow.Payment)
	assert.Equal(t, []string{"account", "transactions", "create"}, workflow.Payment.CommandPath)
	assert.True(t, workflow.Payment.HasAccountIDPosition)
	assert.Equal(t, "amount", workflow.Payment.AmountFlag)
	assert.Equal(t, "recipient-id", workflow.Payment.RecipientIDFlag)
	assert.Equal(t, "payment-method", workflow.Payment.PaymentMethodFlag)
	assert.Equal(t, "idempotency-key", workflow.Payment.IdempotencyKeyFlag)
	assert.Equal(t, "external-memo", workflow.Payment.ExternalMemoFlag)
	assert.Equal(t, "purpose", workflow.Payment.PurposeFlag)

	require.NotNil(t, workflow.Request)
	assert.Equal(t, []string{"account", "request-send-money", "create"}, workflow.Request.CommandPath,
		"workflow plans should use generated endpoint aliases when available")

	require.NotNil(t, workflow.Transfer)
	assert.Equal(t, []string{"transfer"}, workflow.Transfer.CommandPath,
		"promoted single-endpoint resources must emit the actual registered command path")
	assert.Equal(t, "source-account-id", workflow.Transfer.SourceAccountIDFlag)
	assert.Equal(t, "destination-account-id", workflow.Transfer.DestinationAccountIDFlag)
	assert.True(t, workflow.Enabled())
}

func TestDetectAgentMoneyWorkflowRejectsIncompleteExecutablePlans(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("treasury")
	apiSpec.Resources = map[string]spec.Resource{
		"organizations": {
			Description: "Manage organization payments",
			Endpoints: map[string]spec.Endpoint{
				"create-payment": {
					Method:      "POST",
					Path:        "/organizations/{organizationId}/payments",
					Description: "Create payment",
					Params:      []spec.Param{{Name: "organizationId", Type: "string", Required: true, Positional: true}},
					Body: []spec.Param{
						{Name: "amount", Type: "number", Required: true},
						{Name: "recipientId", Type: "string", Required: true},
						{Name: "paymentMethod", Type: "string", Required: true},
						{Name: "idempotencyKey", Type: "string", Required: true},
					},
				},
			},
		},
		"payments": {
			Description: "Manage payments",
			Endpoints: map[string]spec.Endpoint{
				"create": {
					Method:      "POST",
					Path:        "/payments",
					Description: "Create payment",
					Body: []spec.Param{
						{Name: "amount", Type: "number", Required: true},
						{Name: "recipientId", Type: "string", Required: true},
						{Name: "paymentMethod", Type: "string", Required: true},
						{Name: "idempotencyKey", Type: "string", Required: true},
						{Name: "currency", Type: "string", Required: true},
					},
				},
			},
		},
	}

	workflow := detectAgentMoneyWorkflow(apiSpec, nil)

	assert.False(t, workflow.Enabled(), "payment-plan must not emit execute commands that omit required positionals or body flags")
}

func TestDetectAgentMoneyWorkflowTracksTransferPositionalsAndIntegerAmounts(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("treasury")
	apiSpec.Resources = map[string]spec.Resource{
		"account": {
			Description: "Manage accounts",
			SubResources: map[string]spec.Resource{
				"transfers": {
					Description: "Move funds between account ledgers",
					Endpoints: map[string]spec.Endpoint{
						"create": {
							Method: "POST",
							Path:   "/account/{accountId}/transfers",
							Params: []spec.Param{{Name: "accountId", Type: "string", Required: true, Positional: true}},
							Body: []spec.Param{
								{Name: "sourceAccountId", Type: "string", Required: true},
								{Name: "destinationAccountId", Type: "string", Required: true},
								{Name: "amount", Type: "integer", Required: true},
								{Name: "idempotencyKey", Type: "string", Required: true},
							},
						},
					},
				},
			},
		},
	}

	workflow := detectAgentMoneyWorkflow(apiSpec, nil)

	require.NotNil(t, workflow.Transfer)
	assert.True(t, workflow.Transfer.HasAccountIDPosition)
	assert.True(t, workflow.Transfer.AmountInteger)
}

func TestGeneratedOutput_AgentMoneyWorkflowPaymentPlan(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("treasury")
	apiSpec.Resources["account"] = spec.Resource{
		Description: "Manage accounts",
		Endpoints: map[string]spec.Endpoint{
			"get": {
				Method:      "GET",
				Path:        "/account/{accountId}",
				Description: "Get account",
				Params:      []spec.Param{{Name: "accountId", Type: "string", Required: true, Positional: true}},
			},
		},
		SubResources: map[string]spec.Resource{
			"transactions": {
				Description: "Manage transactions",
				Endpoints: map[string]spec.Endpoint{
					"create": {
						Method:      "POST",
						Path:        "/account/{accountId}/transactions",
						Description: "Create transaction",
						Params:      []spec.Param{{Name: "accountId", Type: "string", Required: true, Positional: true}},
						Body: []spec.Param{
							{Name: "amount", Type: "number", Required: true},
							{Name: "recipientId", Type: "string", Required: true},
							{Name: "paymentMethod", Type: "string", Required: true},
							{Name: "idempotencyKey", Type: "string", Required: true},
							{Name: "purpose", Type: "object"},
						},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "treasury-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	workflowGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "channel_workflow.go"))
	require.NoError(t, err)
	workflowSrc := string(workflowGo)
	assert.Contains(t, workflowSrc, "func newWorkflowPaymentPlanCmd(flags *rootFlags) *cobra.Command")
	assert.Regexp(t, `Use:\s+"payment-plan"`, workflowSrc)
	assert.Contains(t, workflowSrc, `base = []string{"treasury-pp-cli", "account", "transactions", "create"}`)
	assert.Regexp(t, `"dry_run_command":\s+append\(append\(\[\]string\{\}, base\.\.\.\), "--dry-run", "--agent"\)`, workflowSrc)
	assert.Regexp(t, `"execute_command":\s+append\(\[\]string\{\}, base\.\.\.\)`, workflowSrc)

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")

	binaryPath := filepath.Join(outputDir, "treasury-pp-cli")
	runGoCommand(t, outputDir, "build", "-o", binaryPath, "./cmd/treasury-pp-cli")

	cmd := exec.Command(binaryPath, "workflow", "payment-plan",
		"--kind", "payment",
		"--account-id", "acct_123",
		"--recipient-id", "rec_123",
		"--amount", "25",
		"--payment-method", "ach",
		"--idempotency-key", "idem",
		"--json",
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))

	var plan map[string]any
	require.NoError(t, json.Unmarshal(out, &plan))
	assert.Equal(t, "payment", plan["kind"])
	assert.Equal(t, true, plan["read_only"])
	assert.Equal(t, true, plan["requires_approval"])
	assert.Equal(t, []any{"treasury-pp-cli", "account", "transactions", "create", "acct_123", "--amount", "25.00", "--recipient-id", "rec_123", "--payment-method", "ach", "--idempotency-key", "idem", "--dry-run", "--agent"}, plan["dry_run_command"])
	assert.Equal(t, []any{"treasury-pp-cli", "account", "transactions", "create", "acct_123", "--amount", "25.00", "--recipient-id", "rec_123", "--payment-method", "ach", "--idempotency-key", "idem"}, plan["execute_command"])

	cmd = exec.Command(binaryPath, "workflow", "payment-plan",
		"--kind", "payment",
		"--account-id", "acct_123",
		"--recipient-id", "rec_123",
		"--amount", "25",
		"--payment-method", "domesticWire",
		"--idempotency-key", "idem",
	)
	out, err = cmd.CombinedOutput()
	require.Error(t, err)
	assert.Contains(t, string(out), "--purpose is required for domesticWire payment plans")
}

// TestGeneratedOutput_WorkflowArchiveDelegatesToSyncResource pins issue
// #1077's fix: workflow archive must delegate to syncResource (so it
// inherits the spec-driven path, envelope unwrap, and pagination params),
// and the archive subcommand must only emit when Sync is enabled.
// A regression that brings back the inline c.Get("/"+resource), bare
// json.Unmarshal into []json.RawMessage, or hardcoded params["after"]
// would silently re-introduce three P1 bugs across the printed library.
func TestGeneratedOutput_WorkflowArchiveDelegatesToSyncResource(t *testing.T) {
	t.Parallel()

	t.Run("sync_enabled emits archive delegating to syncResource", func(t *testing.T) {
		t.Parallel()
		apiSpec := minimalSpec("archive-sync-on")
		outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
		gen := New(apiSpec, outputDir)
		gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
		require.NoError(t, gen.Generate())

		workflowGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "channel_workflow.go"))
		require.NoError(t, err)
		src := string(workflowGo)
		syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
		require.NoError(t, err)
		syncSrc := string(syncGo)

		assert.Contains(t, src, "func newWorkflowArchiveCmd(flags *rootFlags) *cobra.Command",
			"archive command must be emitted when Sync is enabled")
		assert.Contains(t, src, "syncResource(",
			"archive must delegate to syncResource so it inherits the hardened sync loop")
		assert.Contains(t, src, "syncEventWriter := cmd.OutOrStdout()",
			"archive should default syncResource JSON events to the command stdout writer for non-json wrapper runs")
		assert.Contains(t, src, "syncEventWriter = cmd.ErrOrStderr()",
			"archive --json must route syncResource event NDJSON away from stdout")
		assert.Contains(t, src, `nil, syncEventWriter)`,
			"archive must pass the wrapper-selected event writer into syncResource")
		assert.Contains(t, src, `if resourcesSynced == 0 && len(resources) > 0`,
			"archive must fail closed when every attempted resource failed")
		assert.Contains(t, src, `workflow archive failed: 0 of %d resource(s) archived`,
			"archive all-failed error must name the attempted resource count")
		assert.Contains(t, syncSrc, "syncEvents io.Writer",
			"syncResource should expose an event writer parameter for wrapper callers")
		assert.Contains(t, syncSrc, "syncEventWriter := cmd.OutOrStdout()",
			"direct sync should honor Cobra's stdout writer")
		assert.Contains(t, syncSrc, "machineFormat := wantsMachineOutput(flags)",
			"direct sync --json must detect the shared machine-format contract")
		assert.Contains(t, syncSrc, "syncEventWriter = cmd.ErrOrStderr()",
			"direct sync --json should route NDJSON events off stdout")
		assert.Contains(t, syncSrc, "printJSONFiltered(cmd.OutOrStdout()",
			"direct sync --json should emit one JSON summary document on stdout")
		assert.Contains(t, syncSrc, "userParams, syncEventWriter)",
			"direct sync must pass the wrapper-selected event writer into syncResource")
		assert.Contains(t, syncSrc, `fmt.Fprintf(syncEvents, `+"`"+`{"event":"sync_start"`,
			"syncResource events should write through the selected event writer")

		assert.NotContains(t, src, `c.Get("/"+resource`,
			"archive must not hardcode `/<resource>` paths (#1077 Bug 1)")
		assert.NotContains(t, src, `json.Unmarshal(data, &items)`,
			"archive must not bare-unmarshal arrays; use extractPageItems via syncResource (#1077 Bug 2)")
		assert.NotContains(t, src, `params["after"] = cursor`,
			"archive must not hardcode `?after=` pagination; use determinePaginationDefaults via syncResource (#1077 Bug 3)")
	})

	t.Run("sync_disabled drops archive subcommand", func(t *testing.T) {
		t.Parallel()
		apiSpec := minimalSpec("archive-sync-off")
		outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
		gen := New(apiSpec, outputDir)
		gen.VisionSet = VisionTemplateSet{Store: true}
		require.NoError(t, gen.Generate())

		workflowGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "channel_workflow.go"))
		require.NoError(t, err)
		src := string(workflowGo)

		assert.NotContains(t, src, "func newWorkflowArchiveCmd",
			"archive must not be emitted when Sync is disabled (syncResource is absent)")
		assert.NotContains(t, src, "newWorkflowArchiveCmd(flags)",
			"archive must not be registered when Sync is disabled")
		assert.Contains(t, src, "func newWorkflowStatusCmd",
			"status subcommand must still be emitted")
	})
}

func TestGeneratedOutput_DefaultSyncSkipsUnsatisfiedRequiredParams(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("default-sync-skip")
	apiSpec.Auth = spec.AuthConfig{Type: "none"}
	apiSpec.Resources = map[string]spec.Resource{
		"items": {
			Description: "Items",
			Endpoints: map[string]spec.Endpoint{
				"list": {Method: "GET", Path: "/items", Response: spec.ResponseDef{Type: "array"}},
			},
		},
		"prices": {
			Description: "Batch prices",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:   "GET",
					Path:     "/prices",
					Response: spec.ResponseDef{Type: "array"},
					Params:   []spec.Param{{Name: "ids", Type: "array", Required: true}},
				},
			},
		},
		"paged": {
			Description: "Paged items",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:   "GET",
					Path:     "/paged",
					Response: spec.ResponseDef{Type: "array"},
					Params:   []spec.Param{{Name: "limit", Type: "integer", Required: true}},
				},
			},
		},
		"forced": {
			Description: "Forced syncable resource",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:   "GET",
					Path:     "/forced",
					Response: spec.ResponseDef{Type: "array"},
					Params:   []spec.Param{{Name: "ids", Type: "array", Required: true}},
					Syncable: true,
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, gen.Generate())

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	syncSrc := string(syncGo)
	defaultResources := regexp.MustCompile(`(?s)func defaultSyncResources\(\) \[\]string \{(.*?)\n\}`).FindStringSubmatch(syncSrc)
	require.Len(t, defaultResources, 2)
	assert.Contains(t, defaultResources[1], `"items"`)
	assert.Contains(t, defaultResources[1], `"paged"`)
	assert.Contains(t, defaultResources[1], `"forced"`)
	assert.NotContains(t, defaultResources[1], `"prices"`, "required non-paginator params should be explicit-only")
	assert.Contains(t, syncSrc, `"prices": "/prices"`, "explicit --resources prices should still have a sync path")

	workflowGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "channel_workflow.go"))
	require.NoError(t, err)
	workflowSrc := string(workflowGo)
	archiveResources := regexp.MustCompile(`resources := \[\]string\{([^}]*)\}`).FindStringSubmatch(workflowSrc)
	require.Len(t, archiveResources, 2)
	assert.Contains(t, archiveResources[1], `"items"`)
	assert.Contains(t, archiveResources[1], `"paged"`)
	assert.Contains(t, archiveResources[1], `"forced"`)
	assert.NotContains(t, archiveResources[1], `"prices"`, "workflow archive should mirror default sync resources")

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./cmd/"+naming.CLI(apiSpec.Name))
}

func TestGeneratedSyncExcludesActionGetEndpoints(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "sync-actions",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/sync-actions-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"customers": {
				Description: "Customers",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:   "GET",
						Path:     "/customers.json",
						Response: spec.ResponseDef{Type: "array"},
					},
				},
			},
			"subscriptions_lookup": {
				Description: "Subscription lookup",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:   "GET",
						Path:     "/subscriptions/lookup.json",
						Response: spec.ResponseDef{Type: "array"},
					},
				},
			},
			"invoices_events": {
				Description: "Invoice events",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:   "GET",
						Path:     "/invoices/events.json",
						Response: spec.ResponseDef{Type: "array"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, gen.Generate())

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	syncSrc := string(syncGo)
	defaultResources := regexp.MustCompile(`(?s)func defaultSyncResources\(\) \[\]string \{(.*?)\n\}`).FindStringSubmatch(syncSrc)
	require.Len(t, defaultResources, 2)
	assert.Contains(t, defaultResources[1], `"customers"`)
	assert.NotContains(t, defaultResources[1], `"subscriptions_lookup"`)
	assert.NotContains(t, defaultResources[1], `"invoices_events"`)
	assert.NotContains(t, syncSrc, `"/subscriptions/lookup.json"`)
	assert.NotContains(t, syncSrc, `"/invoices/events.json"`)

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./internal/cli")
}

func TestGeneratedOutput_WorkflowArchiveJSONKeepsSyncEventsOffStdout(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/items", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":"item-1","name":"one"}]`))
	}))
	t.Cleanup(server.Close)

	apiSpec := minimalSpec("archive-json-runtime")
	apiSpec.BaseURL = server.URL
	apiSpec.Auth = spec.AuthConfig{Type: "none"}
	apiSpec.Resources["items"] = spec.Resource{
		Description: "Manage items",
		Endpoints: map[string]spec.Endpoint{
			"list": {
				Method:      "GET",
				Path:        "/items",
				Description: "List items",
				Response:    spec.ResponseDef{Type: "array"},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, gen.Generate())

	binaryPath := filepath.Join(outputDir, naming.CLI(apiSpec.Name))
	runGoCommand(t, outputDir, "build", "-o", binaryPath, "./cmd/"+naming.CLI(apiSpec.Name))

	archiveDB := filepath.Join(t.TempDir(), "archive.db")
	stdout, stderr := runGeneratedBinary(t, binaryPath, "workflow", "archive", "--json", "--db", archiveDB)
	assert.NotContains(t, stdout, `"event":"sync_`,
		"workflow archive --json stdout must be a single JSON document, not sync NDJSON")
	assert.Contains(t, stderr, `"event":"sync_start"`,
		"workflow archive --json should still surface sync progress on stderr")
	var archiveSummary map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &archiveSummary),
		"workflow archive --json stdout should be exactly one JSON document")

	syncJSONDB := filepath.Join(t.TempDir(), "sync-json.db")
	stdout, stderr = runGeneratedBinary(t, binaryPath, "sync", "--json", "--db", syncJSONDB)
	assert.NotContains(t, stdout, `"event":"sync_`,
		"direct sync --json stdout must be a single JSON document, not sync NDJSON")
	assert.Contains(t, stderr, `"event":"sync_start"`,
		"direct sync --json should still surface sync progress on stderr")
	var syncSummary map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &syncSummary),
		"direct sync --json stdout should be exactly one JSON document")
	_, hasRecords := syncSummary["total_records"]
	assert.True(t, hasRecords, "sync --json summary must include total_records, got %v", syncSummary)

	syncHumanDB := filepath.Join(t.TempDir(), "sync-human.db")
	stdout, stderr = runGeneratedBinary(t, binaryPath, "sync", "--human-friendly", "--db", syncHumanDB)
	assert.NotContains(t, stdout, `"event":"sync_`,
		"human-friendly sync should not emit sync NDJSON on stdout")
	assert.Contains(t, stderr, "Sync complete:")
}

func TestGeneratedOutput_WorkflowBoundaries(t *testing.T) {
	apiSpec := &spec.APISpec{
		Name:    "workflowboundary",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/workflowboundary-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"alpha":   workflowBoundaryResource("/alpha"),
			"bravo":   workflowBoundaryResource("/bravo"),
			"charlie": workflowBoundaryResource("/charlie"),
			"delta":   workflowBoundaryResource("/delta"),
		},
	}
	apiSpec.Learn.Disabled = true

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true, MCP: true}
	require.NoError(t, gen.Generate())

	workflowGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "channel_workflow.go"))
	require.NoError(t, err)
	src := string(workflowGo)
	assert.Contains(t, src, `"os"`, "workflow status needs os.Stat for the missing-store preflight")
	assert.Contains(t, src, `store.OpenReadOnlyContext(cmd.Context(), dbPath)`,
		"workflow status must use the context-aware read-only store open")
	assert.Contains(t, src, `schemaVersion, err := s.SchemaVersion()`,
		"workflow status must inspect the schema without running migrations")
	assert.Contains(t, src, `local store schema version %d requires migration`,
		"workflow status must explain why an older store cannot be inspected read-only")
	assert.Contains(t, src, `local store schema version %d is newer than supported version`,
		"workflow status must reject stores newer than the generated schema")
	assert.Contains(t, src, `"workflowboundary-pp-cli/internal/cliutil"`,
		"workflow archive must import the generated dogfood environment helper")
	assert.Contains(t, src, `cmd.Flags().IntVar(&maxPages, "max-pages", 0`,
		"workflow archive must leave normal archive pagination unlimited unless the operator sets a cap")
	assert.Contains(t, src, `cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Minute`,
		"workflow archive must expose a wall-clock bound with an operator escape hatch")
	assert.Contains(t, src, `if maxPages < 0`,
		"workflow archive must reject negative page limits instead of treating them as unlimited")
	assert.Contains(t, src, `if timeout < 0`,
		"workflow archive must reject negative timeouts instead of treating them as no timeout")
	assert.Contains(t, src, `context.WithTimeout(archiveCtx, archiveTimeout)`,
		"workflow archive must pass a timeout-bound context through store open and sync")
	assert.Contains(t, src, `if cliutil.IsDogfoodEnv()`,
		"workflow archive must enter its bounded dogfood path")
	assert.Contains(t, src, `if !cmd.Flags().Changed("max-pages")`,
		"dogfood must not override an explicit archive page cap")
	assert.Contains(t, src, `if !cmd.Flags().Changed("timeout")`,
		"dogfood must not override an explicit archive timeout")
	assert.Contains(t, src, `resources = resources[:3]`,
		"workflow archive must cap the resource list under dogfood")
	assert.Contains(t, src, `archiveMaxPages, false`,
		"workflow archive must pass the dogfood-aware page limit to syncResource")
	assert.Contains(t, src, `if resourcesSynced == 0 && len(resources) > 0`,
		"workflow archive must fail closed when every attempted resource failed")
	assert.Contains(t, src, `workflow archive failed: 0 of %d resource(s) archived`,
		"workflow archive all-failed error must name the attempted resource count")

	substackSpec := minimalSpec("substack")
	substackDir := filepath.Join(t.TempDir(), naming.CLI(substackSpec.Name))
	substackGen := New(substackSpec, substackDir)
	substackGen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, substackGen.Generate())
	substackWorkflow := readGeneratedFile(t, substackDir, "internal", "cli", "channel_workflow.go")
	assert.Contains(t, substackWorkflow, `resolveSubstackPublicationIDTemplate(archiveCtx, c, flags)`,
		"Substack archive publication preflight must share the bounded archive context")
	assert.Contains(t, substackWorkflow, `err = workflowArchiveTimeoutError(archiveTimeout, err)`,
		"Substack archive publication preflight must convert deadline errors into actionable archive timeout errors")
	assert.Contains(t, substackWorkflow, `return fmt.Errorf("archiving %s: %w", resource, err)`,
		"Substack archive publication preflight timeout must hard-fail instead of continuing")
	assert.NotContains(t, substackWorkflow, `resolveSubstackPublicationIDTemplate(cmd.Context(), c, flags)`,
		"Substack archive publication preflight must not bypass the archive timeout")

	syncDisabledDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name)+"-nosync")
	syncDisabledGen := New(apiSpec, syncDisabledDir)
	syncDisabledGen.VisionSet = VisionTemplateSet{Store: true, MCP: true}
	require.NoError(t, syncDisabledGen.Generate())
	syncDisabledWorkflow, err := os.ReadFile(filepath.Join(syncDisabledDir, "internal", "cli", "channel_workflow.go"))
	require.NoError(t, err)
	syncDisabledSrc := string(syncDisabledWorkflow)
	assert.Contains(t, syncDisabledSrc, "this read-only command cannot migrate it",
		"store-only workflow status needs valid migration guidance")
	assert.NotContains(t, syncDisabledSrc, "run 'workflow archive' to migrate it",
		"store-only workflow status must not suggest an absent archive command")
	requireGeneratedCompiles(t, syncDisabledDir)

	behaviorTest := `package cli

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"workflowboundary-pp-cli/internal/store"
)

func runWorkflowBoundaryCommand(args ...string) (string, string, error) {
	root := RootCmd()
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(args)
	err := root.Execute()
	return stdout.String(), stderr.String(), err
}

func TestWorkflowStatusDoesNotCreateColdStore(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))

	stdout, stderr, err := runWorkflowBoundaryCommand("workflow", "status")
	if err != nil {
		t.Fatalf("cold status: %v; stderr=%s", err, stderr)
	}
	if !strings.Contains(stdout, "No archived data") {
		t.Fatalf("cold status stdout = %q, want empty-store message", stdout)
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatalf("read cold home: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("cold status created home entries: %v", entries)
	}
}

func TestWorkflowStatusReadsCompatibleStoreAndRejectsMigration(t *testing.T) {
	compatiblePath := filepath.Join(t.TempDir(), "compatible.db")
	db, err := store.OpenWithContext(context.Background(), compatiblePath)
	if err != nil {
		t.Fatalf("create compatible store: %v", err)
	}
	if _, err := db.DB().Exec("INSERT INTO resources (id, resource_type, data) VALUES (?, ?, ?)", "item-1", "items", "{\"id\":\"item-1\"}"); err != nil {
		db.Close()
		t.Fatalf("seed compatible store: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close compatible store: %v", err)
	}

	stdout, stderr, err := runWorkflowBoundaryCommand("workflow", "status", "--db", compatiblePath)
	if err != nil {
		t.Fatalf("compatible status: %v; stderr=%s", err, stderr)
	}
	if !strings.Contains(stdout, "items") || !strings.Contains(stdout, "1 items") {
		t.Fatalf("compatible status stdout = %q, want item count", stdout)
	}

	migrationPath := filepath.Join(t.TempDir(), "migration.db")
	db, err = store.OpenWithContext(context.Background(), migrationPath)
	if err != nil {
		t.Fatalf("create migration store: %v", err)
	}
	if _, err := db.DB().Exec("PRAGMA user_version = 1"); err != nil {
		db.Close()
		t.Fatalf("mark migration store old: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close migration store: %v", err)
	}

	_, stderr, err = runWorkflowBoundaryCommand("workflow", "status", "--db", migrationPath)
	if err == nil || !strings.Contains(err.Error(), "requires migration") {
		t.Fatalf("migration status error = %v, stderr=%s, want actionable migration error", err, stderr)
	}
	ro, err := store.OpenReadOnlyContext(context.Background(), migrationPath)
	if err != nil {
		t.Fatalf("reopen migration store read-only: %v", err)
	}
	version, err := ro.SchemaVersion()
	if closeErr := ro.Close(); closeErr != nil {
		t.Fatalf("close read-only migration store: %v", closeErr)
	}
	if err != nil {
		t.Fatalf("read migration store version: %v", err)
	}
	if version != 1 {
		t.Fatalf("migration store version = %d, want status to leave it at 1", version)
	}

	futurePath := filepath.Join(t.TempDir(), "future.db")
	db, err = store.OpenWithContext(context.Background(), futurePath)
	if err != nil {
		t.Fatalf("create future store: %v", err)
	}
	if _, err := db.DB().Exec(fmt.Sprintf("PRAGMA user_version = %d", store.StoreSchemaVersion+1)); err != nil {
		db.Close()
		t.Fatalf("mark future store newer: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close future store: %v", err)
	}

	_, stderr, err = runWorkflowBoundaryCommand("workflow", "status", "--db", futurePath)
	if err == nil || !strings.Contains(err.Error(), "newer than supported") {
		t.Fatalf("future status error = %v, stderr=%s, want newer-schema error", err, stderr)
	}
	ro, err = store.OpenReadOnlyContext(context.Background(), futurePath)
	if err != nil {
		t.Fatalf("reopen future store read-only: %v", err)
	}
	version, err = ro.SchemaVersion()
	if closeErr := ro.Close(); closeErr != nil {
		t.Fatalf("close read-only future store: %v", closeErr)
	}
	if err != nil {
		t.Fatalf("read future store version: %v", err)
	}
	if version != store.StoreSchemaVersion+1 {
		t.Fatalf("future store version = %d, want status to leave it at %d", version, store.StoreSchemaVersion+1)
	}
}

func TestWorkflowArchiveCurtailsOnlyUnderDogfood(t *testing.T) {
	var requests int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("cursor") == "" {
			_, _ = w.Write([]byte("{\"items\":[{\"id\":\"item-1\"}],\"has_more\":true,\"next_cursor\":\"page-2\"}"))
			return
		}
		_, _ = w.Write([]byte("{\"items\":[{\"id\":\"item-2\"}],\"has_more\":false,\"next_cursor\":\"\"}"))
	}))
	defer server.Close()
	t.Setenv("WORKFLOWBOUNDARY_BASE_URL", server.URL)

	t.Setenv("PRINTING_PRESS_DOGFOOD", "1")
	stdout, stderr, err := runWorkflowBoundaryCommand("workflow", "archive", "--db", filepath.Join(t.TempDir(), "dogfood.db"))
	if err != nil {
		t.Fatalf("dogfood archive: %v; stdout=%s stderr=%s", err, stdout, stderr)
	}
	if got := atomic.LoadInt32(&requests); got != 3 {
		t.Fatalf("dogfood archive requests = %d, want one page for each of 3 resources", got)
	}
	if !strings.Contains(stdout, "across 3 resources") {
		t.Fatalf("dogfood archive stdout = %q, want curtailed resource count", stdout)
	}

	atomic.StoreInt32(&requests, 0)
	stdout, stderr, err = runWorkflowBoundaryCommand("workflow", "archive", "--db", filepath.Join(t.TempDir(), "dogfood-unlimited.db"), "--max-pages", "0", "--timeout", "0")
	if err != nil {
		t.Fatalf("dogfood archive with explicit escape: %v; stdout=%s stderr=%s", err, stdout, stderr)
	}
	if got := atomic.LoadInt32(&requests); got != 6 {
		t.Fatalf("dogfood archive with explicit escape requests = %d, want two pages for each of 3 resources", got)
	}

	atomic.StoreInt32(&requests, 0)
	t.Setenv("PRINTING_PRESS_DOGFOOD", "")
	stdout, stderr, err = runWorkflowBoundaryCommand("workflow", "archive", "--db", filepath.Join(t.TempDir(), "normal.db"), "--timeout", "0")
	if err != nil {
		t.Fatalf("normal archive: %v; stdout=%s stderr=%s", err, stdout, stderr)
	}
	if got := atomic.LoadInt32(&requests); got != 8 {
		t.Fatalf("normal archive requests = %d, want two pages for each of 4 resources", got)
	}
	if !strings.Contains(stdout, "across 4 resources") {
		t.Fatalf("normal archive stdout = %q, want all-resource count", stdout)
	}
}

func TestWorkflowArchiveTimeoutFailsFast(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{\"items\":[{\"id\":\"item-1\"}],\"has_more\":false,\"next_cursor\":\"\"}"))
	}))
	defer server.Close()
	t.Setenv("WORKFLOWBOUNDARY_BASE_URL", server.URL)

	stdout, stderr, err := runWorkflowBoundaryCommand("workflow", "archive", "--db", filepath.Join(t.TempDir(), "timeout.db"), "--timeout", "1ms")
	if err == nil {
		t.Fatalf("timeout archive unexpectedly succeeded; stdout=%s stderr=%s", stdout, stderr)
	}
	if !strings.Contains(err.Error(), "workflow archive timed out after 1ms") {
		t.Fatalf("timeout archive error = %v; stderr=%s", err, stderr)
	}
}

func TestWorkflowArchiveRejectsNegativeBounds(t *testing.T) {
	for _, tc := range []struct {
		name string
		flag string
		value string
		want string
	}{
		{name: "max pages", flag: "--max-pages", value: "-1", want: "--max-pages must be greater than or equal to 0"},
		{name: "timeout", flag: "--timeout", value: "-1s", want: "--timeout must be greater than or equal to 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "negative.db")
			stdout, stderr, err := runWorkflowBoundaryCommand("workflow", "archive", "--db", dbPath, tc.flag, tc.value)
			if err == nil {
				t.Fatalf("negative %s unexpectedly succeeded; stdout=%s stderr=%s", tc.flag, stdout, stderr)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("negative %s error = %v; stderr=%s", tc.flag, err, stderr)
			}
			if _, statErr := os.Stat(dbPath); !os.IsNotExist(statErr) {
				t.Fatalf("negative %s created db path: stat err=%v", tc.flag, statErr)
			}
		})
	}
}

func TestWorkflowArchiveFailsWhenEveryResourceErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("{\"error\":\"unauthorized\"}"))
	}))
	defer server.Close()
	t.Setenv("WORKFLOWBOUNDARY_BASE_URL", server.URL)

	stdout, stderr, err := runWorkflowBoundaryCommand("workflow", "archive", "--json", "--db", filepath.Join(t.TempDir(), "all-fail.db"))
	if err == nil {
		t.Fatalf("all-failed archive unexpectedly succeeded; stdout=%s stderr=%s", stdout, stderr)
	}
	if !strings.Contains(err.Error(), "workflow archive failed: 0 of 4 resource(s) archived") {
		t.Fatalf("all-failed archive error = %v; stderr=%s", err, stderr)
	}
	if !strings.Contains(stdout, "\"resources_synced\": 0") {
		t.Fatalf("all-failed archive stdout = %q, want resources_synced 0", stdout)
	}
	if strings.Contains(stdout, "Archived 0 items") {
		t.Fatalf("all-failed archive stdout = %q, want no success-shaped human summary", stdout)
	}

	stdout, stderr, err = runWorkflowBoundaryCommand("workflow", "archive", "--db", filepath.Join(t.TempDir(), "all-fail-human.db"))
	if err == nil {
		t.Fatalf("all-failed human archive unexpectedly succeeded; stdout=%s stderr=%s", stdout, stderr)
	}
	if !strings.Contains(err.Error(), "workflow archive failed: 0 of 4 resource(s) archived") {
		t.Fatalf("all-failed human archive error = %v; stderr=%s", err, stderr)
	}
	if strings.Contains(stdout, "Archived 0 items") {
		t.Fatalf("all-failed human archive stdout = %q, want no success-shaped summary", stdout)
	}
}

func TestWorkflowArchivePartialSuccessExitsZero(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alpha") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("{\"items\":[{\"id\":\"a1\"}],\"has_more\":false,\"next_cursor\":\"\"}"))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("{\"error\":\"unauthorized\"}"))
	}))
	defer server.Close()
	t.Setenv("WORKFLOWBOUNDARY_BASE_URL", server.URL)

	stdout, stderr, err := runWorkflowBoundaryCommand("workflow", "archive", "--json", "--db", filepath.Join(t.TempDir(), "partial.db"))
	if err != nil {
		t.Fatalf("partial archive: %v; stdout=%s stderr=%s", err, stdout, stderr)
	}
	if !strings.Contains(stdout, "\"resources_synced\": 1") {
		t.Fatalf("partial archive stdout = %q, want resources_synced 1", stdout)
	}
	if !strings.Contains(stderr, "error:") {
		t.Fatalf("partial archive stderr = %q, want per-resource errors", stderr)
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "cli", "workflow_boundary_runtime_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(behaviorTest), 0o644))
	storeCrashTest := `package store

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStoreWrite_KilledProcessLeavesDatabaseIntegral(t *testing.T) {
	if os.Getenv("PP_STORE_KILL_HELPER") == "1" {
		runStoreKillHelper()
		return
	}

	dbPath := filepath.Join(t.TempDir(), "data.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open seed db: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close seed db: %v", err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestStoreWrite_KilledProcessLeavesDatabaseIntegral$", "-test.count=1")
	cmd.Env = append(os.Environ(),
		"PP_STORE_KILL_HELPER=1",
		"PP_STORE_KILL_DB="+dbPath,
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start kill helper: %v", err)
	}

	time.Sleep(100 * time.Millisecond)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill helper: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}

	ro, err := OpenReadOnly(dbPath)
	if err != nil {
		t.Fatalf("open killed db read-only: %v", err)
	}
	defer ro.Close()
	var integrity string
	if err := ro.DB().QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil {
		t.Fatalf("integrity_check killed db: %v", err)
	}
	if integrity != "ok" {
		t.Fatalf("integrity_check = %q, want ok", integrity)
	}
}

func runStoreKillHelper() {
	dbPath := os.Getenv("PP_STORE_KILL_DB")
	if dbPath == "" {
		fmt.Fprintln(os.Stderr, "PP_STORE_KILL_DB is required")
		os.Exit(2)
	}
	s, err := Open(dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open helper db: %v\n", err)
		os.Exit(3)
	}
	defer s.Close()

	items := make([]json.RawMessage, 0, 100)
	payload := strings.Repeat("x", 1024)
	for i := 0; i < cap(items); i++ {
		items = append(items, json.RawMessage(fmt.Sprintf(` + "`" + `{"id":"kill-%d","payload":%q}` + "`" + `, i, payload)))
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, _, err := s.UpsertBatch("kill_items", items); err != nil {
			fmt.Fprintf(os.Stderr, "upsert helper batch: %v\n", err)
			os.Exit(4)
		}
	}
}
`
	storeCrashPath := filepath.Join(outputDir, "internal", "store", "killed_writer_integrity_test.go")
	require.NoError(t, os.WriteFile(storeCrashPath, []byte(storeCrashTest), 0o644))
	runGoCommand(t, outputDir, "test", "./internal/cli", "-run", "TestWorkflow(Status|Archive)")
	runGoCommand(t, outputDir, "test", "./internal/store", "-run", "TestStoreWrite_KilledProcessLeavesDatabaseIntegral", "-count=1")
	requireGeneratedCompiles(t, outputDir)
}

func workflowBoundaryResource(path string) spec.Resource {
	return spec.Resource{
		Description: "Workflow boundary test resource",
		Endpoints: map[string]spec.Endpoint{
			"list": {
				Method:       "GET",
				Path:         path,
				Response:     spec.ResponseDef{Type: "array"},
				ResponsePath: "items",
				Pagination: &spec.Pagination{
					Type:           "cursor",
					CursorParam:    "cursor",
					NextCursorPath: "next_cursor",
					HasMoreField:   "has_more",
				},
			},
		},
	}
}

func TestGeneratedOutput_PromotedCommandCompiles(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "compiletest",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "api_key", Header: "X-Api-Key", EnvVars: []string{"CT_API_KEY"}},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/compiletest-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"ISteamUser": {
				Description: "Steam user interface",
				Endpoints: map[string]spec.Endpoint{
					"get_player_summaries": {Method: "GET", Path: "/ISteamUser/GetPlayerSummaries/v2", Description: "Get player summaries",
						Params: []spec.Param{{Name: "steamids", Type: "string", Description: "Comma-separated Steam IDs"}}},
				},
			},
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list":   {Method: "GET", Path: "/items", Description: "List items"},
					"create": {Method: "POST", Path: "/items", Description: "Create item"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "compiletest-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	// Single-endpoint resources get promoted shortcuts; multi-endpoint resources
	// stay nested so unknown subcommands cannot run a parent action.
	assert.FileExists(t, filepath.Join(outputDir, "internal", "cli", "promoted_steam-user.go"))
	assert.NoFileExists(t, filepath.Join(outputDir, "internal", "cli", "promoted_items.go"))
	assert.FileExists(t, filepath.Join(outputDir, "internal", "cli", "items.go"))
	// API discovery command should also be generated
	assert.FileExists(t, filepath.Join(outputDir, "internal", "cli", "api_discovery.go"))

	requireGeneratedCompiles(t, outputDir)
}

// A resource named `test` produces `promoted_test.go`; Go treats *_test.go as a
// test file and excludes it from the normal package build, so root.go's
// reference to newTestPromotedCmd fails to compile. Mirrors the safe-stem fix
// that #1021 applied to `<resource>_<verb>.go`.
func TestGeneratedOutput_PromotedCommand_TestResourceCompiles(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "promotedtest",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "api_key", Header: "X-Api-Key", EnvVars: []string{"PT_API_KEY"}},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/promotedtest-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"test": {
				Description: "Single-endpoint resource whose name collides with Go's *_test.go convention",
				Endpoints: map[string]spec.Endpoint{
					"generate": {Method: "POST", Path: "/test/generate", Description: "Generate a test"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "promotedtest-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	assert.NoFileExists(t, filepath.Join(outputDir, "internal", "cli", "promoted_test.go"),
		"promoted_test.go is excluded from go build; safeResourceFileStem must rewrite to promoted_test_cmd.go")
	assert.FileExists(t, filepath.Join(outputDir, "internal", "cli", "promoted_test_cmd.go"))

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

func TestGeneratedOutput_ResourceParentsVisibleWhenAPIBrowserGenerated(t *testing.T) {
	t.Parallel()

	// Multi-endpoint resource -> parent group; single-endpoint resource -> promoted command.
	// Resource parents trigger api_discovery.go emission. They stay visible in
	// root help; API discovery identifies them from pp:api-resource metadata
	// instead of Cobra's Hidden bit.
	apiSpec := &spec.APISpec{
		Name:    "hiddentest",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "api_key", Header: "X-Api-Key", EnvVars: []string{"HT_API_KEY"}},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/hiddentest-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"orders": {
				Description: "Manage orders",
				Endpoints: map[string]spec.Endpoint{
					"list":   {Method: "GET", Path: "/orders", Description: "List orders"},
					"create": {Method: "POST", Path: "/orders", Description: "Create order"},
				},
			},
			"customers": {
				Description: "Single-endpoint customers resource (gets promoted)",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/customers", Description: "List customers"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "hiddentest-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	require.FileExists(t, filepath.Join(outputDir, "internal", "cli", "api_discovery.go"))
	require.FileExists(t, filepath.Join(outputDir, "internal", "cli", "promoted_customers.go"))

	discovery, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "api_discovery.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(discovery), "ALL endpoints")
	assert.NotContains(t, string(discovery), "full API coverage")
	assert.NotContains(t, string(discovery), "Browse and call any API endpoint")

	orders, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "orders.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(orders), "Hidden: true",
		"raw resource parents must remain visible when the api browser is generated")

	runGoCommand(t, outputDir, "mod", "tidy")
	binaryPath := filepath.Join(outputDir, "hiddentest-pp-cli")
	runGoCommand(t, outputDir, "build", "-o", binaryPath, "./cmd/hiddentest-pp-cli")

	helpOut, err := exec.Command(binaryPath, "--help").Output()
	require.NoError(t, err)
	assert.Contains(t, string(helpOut), "orders",
		"root help must advertise raw resource parents")

	apiOut, err := exec.Command(binaryPath, "api").Output()
	require.NoError(t, err)
	assert.Contains(t, string(apiOut), "orders",
		"api discovery must still list visible resource parents")

	requireGeneratedCompiles(t, outputDir)
}

func TestGeneratedOutput_ResourceParentsNotHiddenWithoutAPIBrowser(t *testing.T) {
	t.Parallel()

	// Multi-endpoint resources emit an api browser even without promoted
	// shortcuts, and the parents stay visible in --help rather than being
	// Hidden behind that browser.
	apiSpec := &spec.APISpec{
		Name:    "novisibletest",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "api_key", Header: "X-Api-Key", EnvVars: []string{"NV_API_KEY"}},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/novisibletest-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"orders": {
				Description: "Manage orders",
				Endpoints: map[string]spec.Endpoint{
					"list":   {Method: "GET", Path: "/orders", Description: "List orders"},
					"create": {Method: "POST", Path: "/orders", Description: "Create order"},
				},
			},
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list":   {Method: "GET", Path: "/items", Description: "List items"},
					"create": {Method: "POST", Path: "/items", Description: "Create item"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "novisibletest-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	require.FileExists(t, filepath.Join(outputDir, "internal", "cli", "api_discovery.go"))
	rootSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "root.go"))
	require.NoError(t, err)
	assert.Contains(t, string(rootSrc), "newAPICmd(flags)")

	discovery, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "api_discovery.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(discovery), "ALL endpoints")
	assert.NotContains(t, string(discovery), "full API coverage")

	orders, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "orders.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(orders), "Hidden: true",
		"raw resource parent must remain visible when the api browser is generated")

	runGoCommand(t, outputDir, "mod", "tidy")
	binaryPath := filepath.Join(outputDir, "novisibletest-pp-cli")
	runGoCommand(t, outputDir, "build", "-o", binaryPath, "./cmd/novisibletest-pp-cli")

	apiOut, err := exec.Command(binaryPath, "api").Output()
	require.NoError(t, err)
	assert.Contains(t, string(apiOut), "orders")
	assert.Contains(t, string(apiOut), "items")
}

func TestGeneratedOutput_AgentContextIncludesResourceGroups(t *testing.T) {
	t.Parallel()

	// The agent-context surface must enumerate resource parents and their
	// endpoint subcommands so agents can reach every action a CLI user could.
	apiSpec := &spec.APISpec{
		Name:    "agentctxhide",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "api_key", Header: "X-Api-Key", EnvVars: []string{"AC_API_KEY"}},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/agentctxhide-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"orders": {
				Description: "Manage orders",
				Endpoints: map[string]spec.Endpoint{
					"list":   {Method: "GET", Path: "/orders", Description: "List orders"},
					"create": {Method: "POST", Path: "/orders", Description: "Create order"},
				},
			},
			"customers": {
				Description: "Single-endpoint customers resource (gets promoted)",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/customers", Description: "List customers"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "agentctxhide-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	runGoCommand(t, outputDir, "mod", "tidy")
	binaryPath := filepath.Join(outputDir, "agentctxhide-pp-cli")
	runGoCommand(t, outputDir, "build", "-o", binaryPath, "./cmd/agentctxhide-pp-cli")

	out, err := exec.Command(binaryPath, "agent-context").Output()
	require.NoError(t, err)

	var payload map[string]any
	require.NoError(t, json.Unmarshal(out, &payload))

	orders := findAgentContextCommand(payload["commands"], func(c map[string]any) bool {
		return c["name"] == "orders"
	})
	require.NotNil(t, orders, "resource parent must appear in agent-context")
	subs, ok := orders["subcommands"].([]any)
	require.True(t, ok, "resource parent must report its endpoint subcommands")
	assert.NotEmpty(t, subs, "resource parent must report its endpoint subcommands")
}

func TestGeneratedOutput_RejectsBuiltinResourceCollision(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "builtintest",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "api_key", Header: "X-Api-Key", EnvVars: []string{"BT_API_KEY"}},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/builtintest-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"version": {
				Description: "Version info",
				Endpoints: map[string]spec.Endpoint{
					"get": {Method: "GET", Path: "/version", Description: "Get version"},
				},
			},
			"users": {
				Description: "Manage users",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/users", Description: "List users"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "builtintest-pp-cli")
	gen := New(apiSpec, outputDir)
	err := gen.Generate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), `derived command path "version"`)
	assert.Contains(t, err.Error(), `resource "version"`)
	assert.Contains(t, err.Error(), "emitted framework command")
}

// --- Unit 3: Auth Error Handling Tests ---

func TestGeneratedHelpers_AuthErrorWithEnvVarsAndKeyURL(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "steamauth",
		Version: "0.1.0",
		BaseURL: "https://api.steampowered.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "key",
			In:      "query",
			EnvVars: []string{"STEAM_API_KEY"},
			KeyURL:  "https://steamcommunity.com/dev/apikey",
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/steamauth-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"users": {
				Description: "Manage users",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/users", Description: "List users"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "steamauth-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	helpersGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
	require.NoError(t, err)
	content := string(helpersGo)

	// 400 auth branch should be emitted
	assert.Contains(t, content, `HTTP 400`)
	assert.Contains(t, content, "cliutil.LooksLikeAuthError")
	// Env var should appear in error hints
	assert.Contains(t, content, "STEAM_API_KEY")
	// Key URL should appear in error hints
	assert.Contains(t, content, "https://steamcommunity.com/dev/apikey")
	// Doctor command hint
	assert.Contains(t, content, "steamauth-pp-cli doctor")
	// Sanitization should route through shared cliutil helper
	assert.Contains(t, content, "cliutil.SanitizeErrorBody")
}

func TestGeneratedHelpers_AuthErrorWithEnvVarsNoKeyURL(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "nourlauth",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"NOURL_API_KEY"},
			// KeyURL intentionally empty
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/nourlauth-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/items", Description: "List items"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "nourlauth-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	helpersGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
	require.NoError(t, err)
	content := string(helpersGo)

	// Env var should appear
	assert.Contains(t, content, "NOURL_API_KEY")
	// Key URL should NOT appear
	assert.NotContains(t, content, "Get a key at:")
}

func TestGeneratedHelpers_BearerTokenAuth(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "bearerauth",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "bearer_token",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"BEARER_TOKEN"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/bearerauth-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/items", Description: "List items"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "bearerauth-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	helpersGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
	require.NoError(t, err)
	content := string(helpersGo)

	// Bearer token hint should mention token setup
	assert.Contains(t, content, "check your token")
	assert.Contains(t, content, "BEARER_TOKEN")
	// 400 auth branch should be present (bearer_token is auth)
	assert.Contains(t, content, "cliutil.LooksLikeAuthError")
}

func TestGeneratedAuthHints_DoNotDuplicateRecoveryCommands(t *testing.T) {
	t.Run("oauth2 without a login command names auth setup once", func(t *testing.T) {
		t.Parallel()

		apiSpec := minimalSpec("oauth2hints")
		apiSpec.Auth = spec.AuthConfig{
			Type:    "oauth2",
			EnvVars: []string{"OAUTH2HINTS_TOKEN"},
		}

		outputDir := filepath.Join(t.TempDir(), "oauth2hints-pp-cli")
		require.NoError(t, New(apiSpec, outputDir).Generate())

		helpers := readGeneratedFile(t, outputDir, "internal", "cli", "helpers.go")
		helpers401 := generatedSourceBlock(t, helpers, `case strings.Contains(msg, "HTTP 401"):`, `case strings.Contains(msg, "HTTP 403"):`)
		assert.Equal(t, 1, strings.Count(helpers401, "auth setup"), helpers401)
		assert.NotContains(t, helpers401, "auth login")
		helpers403 := generatedSourceBlock(t, helpers, `case strings.Contains(msg, "HTTP 403"):`, `case strings.Contains(msg, "HTTP 404"):`)
		assert.Equal(t, 1, strings.Count(helpers403, "auth setup"), helpers403)
		assert.NotContains(t, helpers403, "auth login")

		tools := readGeneratedFile(t, outputDir, "internal", "mcp", "tools.go")
		tools401 := generatedSourceBlock(t, tools, `case strings.Contains(msg, "HTTP 401"):`, `case strings.Contains(msg, "HTTP 403"):`)
		assert.Equal(t, 1, strings.Count(tools401, "auth setup"), tools401)
		assert.NotContains(t, tools401, "auth login")
		tools403 := generatedSourceBlock(t, tools, `case strings.Contains(msg, "HTTP 403"):`, `default:`)
		assert.Equal(t, 1, strings.Count(tools403, "auth setup"), tools403)
		assert.NotContains(t, tools403, "auth login")

		doctor := readGeneratedFile(t, outputDir, "internal", "cli", "doctor.go")
		assert.Contains(t, doctor, `report["auth_hint"] = "Run 'oauth2hints-pp-cli auth setup' for credential setup steps."`)
		assert.Contains(t, doctor, `remediationHint := "run auth setup or auth logout"`)
		assert.NotContains(t, doctor, "oauth2hints-pp-cli auth login")
		assert.NotContains(t, doctor, "run auth login")

		requireGeneratedCompiles(t, outputDir)
	})

	t.Run("oauth2 authorization code keeps a single auth login hint", func(t *testing.T) {
		t.Parallel()

		apiSpec := minimalSpec("oauth2codehints")
		apiSpec.Auth = spec.AuthConfig{
			Type:             "oauth2",
			AuthorizationURL: "https://auth.example.com/authorize",
			TokenURL:         "https://auth.example.com/token",
		}

		outputDir := filepath.Join(t.TempDir(), "oauth2codehints-pp-cli")
		require.NoError(t, New(apiSpec, outputDir).Generate())

		helpers := readGeneratedFile(t, outputDir, "internal", "cli", "helpers.go")
		helpers401 := generatedSourceBlock(t, helpers, `case strings.Contains(msg, "HTTP 401"):`, `case strings.Contains(msg, "HTTP 403"):`)
		assert.Equal(t, 1, strings.Count(helpers401, "auth login"), helpers401)
		assert.NotContains(t, helpers401, "auth setup")
		helpers403 := generatedSourceBlock(t, helpers, `case strings.Contains(msg, "HTTP 403"):`, `case strings.Contains(msg, "HTTP 404"):`)
		assert.Equal(t, 1, strings.Count(helpers403, "auth login"), helpers403)

		doctor := readGeneratedFile(t, outputDir, "internal", "cli", "doctor.go")
		assert.Contains(t, doctor, `report["auth_hint"] = "oauth2codehints-pp-cli login"`)
		assert.Contains(t, doctor, `remediationHint := "run auth login or auth logout"`)
		requireGeneratedCompiles(t, outputDir)
	})

	t.Run("oauth2 on the browser template names login", func(t *testing.T) {
		t.Parallel()

		apiSpec := minimalSpec("oauth2browserhints")
		apiSpec.Auth = spec.AuthConfig{
			Type:    "oauth2",
			EnvVars: []string{"OAUTH2BROWSERHINTS_TOKEN"},
		}
		outputDir := filepath.Join(t.TempDir(), "oauth2browserhints-pp-cli")
		gen := New(apiSpec, outputDir)
		gen.TrafficAnalysis = &browsersniff.TrafficAnalysis{GenerationHints: []string{"graphql_persisted_query"}}
		require.NoError(t, gen.Generate())
		require.True(t, gen.authLoginCommandAvailable())
		require.False(t, gen.authSetupCommandAvailable())

		helpers := readGeneratedFile(t, outputDir, "internal", "cli", "helpers.go")
		helpers401 := generatedSourceBlock(t, helpers, `case strings.Contains(msg, "HTTP 401"):`, `case strings.Contains(msg, "HTTP 403"):`)
		assert.Contains(t, helpers401, "auth login")
		assert.NotContains(t, helpers401, "auth setup")

		doctor := readGeneratedFile(t, outputDir, "internal", "cli", "doctor.go")
		assert.Contains(t, doctor, `report["auth_hint"] = "Run 'oauth2browserhints-pp-cli auth login' to re-authenticate."`)
		assert.NotContains(t, doctor, "oauth2browserhints-pp-cli auth setup")
		requireGeneratedCompiles(t, outputDir)
	})

	t.Run("bearer token 401 branches keep a single set-token hint", func(t *testing.T) {
		t.Parallel()

		apiSpec := minimalSpec("bearerhints")
		apiSpec.Auth = spec.AuthConfig{
			Type:    "bearer_token",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"BEARERHINTS_TOKEN"},
		}

		outputDir := filepath.Join(t.TempDir(), "bearerhints-pp-cli")
		require.NoError(t, New(apiSpec, outputDir).Generate())

		helpers := readGeneratedFile(t, outputDir, "internal", "cli", "helpers.go")
		helpers401 := generatedSourceBlock(t, helpers, `case strings.Contains(msg, "HTTP 401"):`, `case strings.Contains(msg, "HTTP 403"):`)
		assert.Equal(t, 1, strings.Count(helpers401, "auth set-token"), helpers401)
		assert.Contains(t, helpers401, `echo \"$TOKEN\" | bearerhints-pp-cli auth set-token`)
		assert.NotContains(t, helpers401, "auth set-token <token>")
		assert.Contains(t, helpers401, `cliutil.EnvAssignHint(true, "BEARERHINTS_TOKEN", "your-token-here")`)

		tools := readGeneratedFile(t, outputDir, "internal", "mcp", "tools.go")
		tools401 := generatedSourceBlock(t, tools, `case strings.Contains(msg, "HTTP 401"):`, `case strings.Contains(msg, "HTTP 403"):`)
		assert.Equal(t, 1, strings.Count(tools401, "auth set-token"), tools401)
		assert.Contains(t, tools401, `echo \"$TOKEN\" | bearerhints-pp-cli auth set-token`)
		assert.NotContains(t, tools401, "auth set-token <token>")

		requireGeneratedCompiles(t, outputDir)
	})

	t.Run("browser login bearer token hints use auth login", func(t *testing.T) {
		t.Parallel()

		apiSpec := minimalSpec("browserbearer")
		apiSpec.Auth = spec.AuthConfig{
			Type:             "bearer_token",
			Header:           "Authorization",
			Format:           "Bearer {token}",
			EnvVars:          []string{"BROWSERBEARER_TOKEN"},
			AuthorizationURL: "https://login.example.com/oauth/authorize",
			TokenURL:         "https://login.example.com/oauth/token",
			OAuth2Grant:      spec.OAuth2GrantAuthorizationCode,
		}

		outputDir := filepath.Join(t.TempDir(), "browserbearer-pp-cli")
		require.NoError(t, New(apiSpec, outputDir).Generate())

		auth := readGeneratedFile(t, outputDir, "internal", "cli", "auth.go")
		assert.Contains(t, auth, `Use:   "login"`)
		assert.NotContains(t, auth, `Use:   "set-token <token>"`)

		helpers := readGeneratedFile(t, outputDir, "internal", "cli", "helpers.go")
		helpers401 := generatedSourceBlock(t, helpers, `case strings.Contains(msg, "HTTP 401"):`, `case strings.Contains(msg, "HTTP 403"):`)
		assert.Contains(t, helpers401, "auth login")
		assert.NotContains(t, helpers401, "auth set-token")

		tools := readGeneratedFile(t, outputDir, "internal", "mcp", "tools.go")
		tools401 := generatedSourceBlock(t, tools, `case strings.Contains(msg, "HTTP 401"):`, `case strings.Contains(msg, "HTTP 403"):`)
		assert.Contains(t, tools401, "auth login")
		assert.NotContains(t, tools401, "auth set-token")

		client := readGeneratedFile(t, outputDir, "internal", "client", "client.go")
		assert.Contains(t, client, "auth login")
		assert.NotContains(t, client, "auth set-token <token>")

		requireGeneratedCompiles(t, outputDir)
	})
}

func generatedSourceBlock(t *testing.T, body, start, end string) string {
	t.Helper()

	startIdx := strings.Index(body, start)
	require.NotEqual(t, -1, startIdx, "missing start marker %q", start)
	body = body[startIdx:]
	endIdx := strings.Index(body[len(start):], end)
	require.NotEqual(t, -1, endIdx, "missing end marker %q", end)
	return body[:len(start)+endIdx]
}

func TestGeneratedAuthHints_BasicCredentialsAreSchemeAware(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "basicauth",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:   "api_key",
			Header: "Authorization",
			Format: "Basic {username}:{password}",
			EnvVarSpecs: []spec.AuthEnvVar{
				{Name: "BASICAUTH_USERNAME", Kind: spec.AuthEnvVarKindPerCall, Required: true, Sensitive: false},
				{Name: "BASICAUTH_PASSWORD", Kind: spec.AuthEnvVarKindPerCall, Required: true, Sensitive: true},
			},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/basicauth-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/items", Description: "List items"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "basicauth-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	helpersGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
	require.NoError(t, err)
	helpers := string(helpersGo)
	assert.Contains(t, helpers, `"Set Basic credentials with: "+cliutil.EnvAssignHint(true, "BASICAUTH_USERNAME", "your-username", "BASICAUTH_PASSWORD", "your-password")`)
	assert.Contains(t, helpers, "check your Basic credentials")
	assert.NotContains(t, helpers, "hint: check your API key")
	assert.NotContains(t, helpers, "Set your API key: export BASICAUTH_USERNAME=<your-key>")
	assert.Contains(t, helpers, `Response: "+cliutil.SanitizeErrorBody(msg)`)

	mcpGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "tools.go"))
	require.NoError(t, err)
	mcp := string(mcpGo)
	assert.Contains(t, mcp, `"Set Basic credentials with: " + cliutil.EnvAssignHint(true, "BASICAUTH_USERNAME", "your-username", "BASICAUTH_PASSWORD", "your-password")`)
	assert.Contains(t, mcp, "check your Basic credentials")
	assert.NotContains(t, mcp, "hint: check your API key")
	assert.NotContains(t, mcp, "Set your API key: export BASICAUTH_USERNAME=<your-key>")
	assert.Contains(t, mcp, `"authentication failed: " + cliutil.SanitizeErrorBody(msg)`)

	doctorGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "doctor.go"))
	require.NoError(t, err)
	doctor := string(doctorGo)
	assert.Contains(t, doctor, `report["auth_hint"] = "Set Basic credentials with: " + cliutil.EnvAssignHint(true, "BASICAUTH_USERNAME", "your-username", "BASICAUTH_PASSWORD", "your-password")`)
	assert.NotContains(t, doctor, `report["auth_hint"] = "export BASICAUTH_USERNAME=<your-key>"`)

	authGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "auth.go"))
	require.NoError(t, err)
	auth := string(authGo)
	assert.Contains(t, auth, `cliutil.EnvAssignHint(true, "BASICAUTH_USERNAME", "your-username")`)
	assert.Contains(t, auth, `cliutil.EnvAssignHint(true, "BASICAUTH_PASSWORD", "your-password")`)
	setupStart := strings.Index(auth, "func newAuthSetupCmd")
	require.NotEqual(t, -1, setupStart)
	setupEnd := strings.Index(auth[setupStart:], "func newAuthStatusCmd")
	require.NotEqual(t, -1, setupEnd)
	assert.NotContains(t, auth[setupStart:setupStart+setupEnd], `basicauth-pp-cli auth set-token <token>`)
	statusStart := strings.Index(auth, "func newAuthStatusCmd")
	require.NotEqual(t, -1, statusStart)
	statusEnd := strings.Index(auth[statusStart:], "func newAuthSetCredentialsCmd")
	require.NotEqual(t, -1, statusEnd)
	statusBlock := auth[statusStart : statusStart+statusEnd]
	assert.Contains(t, statusBlock, "Set your credentials:")
	assert.NotContains(t, statusBlock, `basicauth-pp-cli auth set-token <token>`)

	requireGeneratedCompiles(t, outputDir)
}

func TestGeneratedAuthCredentialCommandReferencesMatchCobraTree(t *testing.T) {
	t.Run("single bearer token registers and advertises set-token", func(t *testing.T) {
		t.Parallel()

		apiSpec := minimalSpec("single-bearer")
		apiSpec.Auth = spec.AuthConfig{
			Type:    "bearer_token",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"SINGLE_BEARER_TOKEN"},
		}

		outputDir := filepath.Join(t.TempDir(), "single-bearer-pp-cli")
		require.NoError(t, New(apiSpec, outputDir).Generate())

		auth := readGeneratedFile(t, outputDir, "internal", "cli", "auth.go")
		assert.Contains(t, auth, "func newAuthSetTokenCmd")
		assert.Contains(t, auth, "cmd.AddCommand(newAuthSetTokenCmd(flags))")

		for _, generatedPath := range [][]string{
			{"README.md"},
			{"SKILL.md"},
			{"internal", "cli", "helpers.go"},
			{"internal", "mcp", "tools.go"},
			{"internal", "client", "client.go"},
			{"internal", "cli", "doctor.go"},
		} {
			content := readGeneratedFile(t, outputDir, generatedPath...)
			assert.Contains(t, content, "auth set-token", strings.Join(generatedPath, "/"))
		}
	})

	t.Run("basic credential pair advertises set-credentials without dead set-token", func(t *testing.T) {
		t.Parallel()

		apiSpec := &spec.APISpec{
			Name:    "basic-pair-surface",
			Version: "0.1.0",
			BaseURL: "https://api.example.com",
			Auth: spec.AuthConfig{
				Type:   "api_key",
				Header: "Authorization",
				Format: "Basic {username}:{password}",
				EnvVarSpecs: []spec.AuthEnvVar{
					{Name: "BASIC_PAIR_USERNAME", Kind: spec.AuthEnvVarKindPerCall, Required: true, Sensitive: false},
					{Name: "BASIC_PAIR_PASSWORD", Kind: spec.AuthEnvVarKindPerCall, Required: true, Sensitive: true},
				},
			},
			Config: spec.ConfigSpec{Format: "toml", Path: "~/.config/basic-pair-surface/config.toml"},
			Resources: map[string]spec.Resource{
				"items": {Endpoints: map[string]spec.Endpoint{"list": {Method: "GET", Path: "/items"}}},
			},
		}

		outputDir := filepath.Join(t.TempDir(), "basic-pair-surface-pp-cli")
		require.NoError(t, New(apiSpec, outputDir).Generate())

		auth := readGeneratedFile(t, outputDir, "internal", "cli", "auth.go")
		assert.Contains(t, auth, "func newAuthSetCredentialsCmd")
		assert.Contains(t, auth, "cmd.AddCommand(newAuthSetCredentialsCmd(flags))")
		assert.NotContains(t, auth, "func newAuthSetTokenCmd")
		assert.NotContains(t, auth, "cmd.AddCommand(newAuthSetTokenCmd(flags))")

		for _, generatedPath := range [][]string{
			{"README.md"},
			{"SKILL.md"},
			{"internal", "cli", "auth.go"},
			{"internal", "cli", "helpers.go"},
			{"internal", "mcp", "tools.go"},
			{"internal", "client", "client.go"},
			{"internal", "cli", "doctor.go"},
		} {
			content := readGeneratedFile(t, outputDir, generatedPath...)
			assert.NotContains(t, content, "auth set-token", strings.Join(generatedPath, "/"))
		}

		readme := readGeneratedFile(t, outputDir, "README.md")
		assert.Contains(t, readme, "auth set-credentials")
		skill := readGeneratedFile(t, outputDir, "SKILL.md")
		assert.Contains(t, skill, "auth set-credentials")
		client := readGeneratedFile(t, outputDir, "internal", "client", "client.go")
		assert.Contains(t, client, "auth set-credentials")
		doctor := readGeneratedFile(t, outputDir, "internal", "cli", "doctor.go")
		assert.Contains(t, doctor, `remediationHint := "run auth set-credentials or auth logout"`)
		assert.NotContains(t, doctor, "credentialRemediation")
	})
}

func TestGeneratedHelpers_NoAuth_No400Branch(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "noauthapi",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "",
			EnvVars: nil,
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/noauthapi-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/items", Description: "List items"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "noauthapi-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	helpersGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
	require.NoError(t, err)
	content := string(helpersGo)

	// Should NOT have 400 auth branch
	assert.NotContains(t, content, "LooksLikeAuthError")
	assert.NotContains(t, content, "SanitizeErrorBody")
	// Should NOT import regexp
	assert.NotContains(t, content, `"regexp"`)
	// classifyAPIError should still exist
	assert.Contains(t, content, "classifyAPIError")
}

func TestGeneratedHelpers_AuthWithKeyURL_Compiles(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "compileauth",
		Version: "0.1.0",
		BaseURL: "https://api.steampowered.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "key",
			In:      "query",
			EnvVars: []string{"STEAM_API_KEY"},
			KeyURL:  "https://steamcommunity.com/dev/apikey",
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/compileauth-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"users": {
				Description: "Manage users",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/users", Description: "List users"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "compileauth-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	clientSrc := readGeneratedFile(t, outputDir, "internal", "client", "client.go")
	assert.Contains(t, clientSrc, "q := req.URL.Query()",
		"query API-key auth must emit cross-host query cleanup")
	assert.Contains(t, clientSrc, "req.URL.RawQuery = cliutil.EncodeQuery(q)",
		"query API-key auth must write the cleaned query back")
	requireGeneratedCompiles(t, outputDir)
}

// Adversarial Instructions values must not break generated Go. The auth setup,
// helpers (401/403 hint paths), and MCP tool description templates all embed
// .Auth.Instructions inside Go string literals; without %q escaping a value
// containing " or \ produces a syntax error at template-render time.
func TestGeneratedHelpers_AuthInstructionsWithSpecialChars_Compiles(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "instrescape",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:         "api_key",
			Header:       "Authorization",
			In:           "header",
			EnvVars:      []string{"INSTRESCAPE_API_KEY"},
			KeyURL:       "https://example.com/keys",
			Instructions: `Settings → "Personal access tokens" → \Generate new\`,
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/instrescape-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"users": {
				Description: "Manage users",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/users", Description: "List users"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "instrescape-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

// --- Unit 4: Doctor Auth Hint Tests ---

func TestGeneratedDoctor_AuthHintsWithKeyURL(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "steamdoc",
		Version: "0.1.0",
		BaseURL: "https://api.steampowered.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "key",
			In:      "query",
			EnvVars: []string{"STEAM_API_KEY"},
			KeyURL:  "https://steamcommunity.com/dev/apikey",
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/steamdoc-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"users": {
				Description: "Manage users",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/users", Description: "List users"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "steamdoc-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	doctorGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "doctor.go"))
	require.NoError(t, err)
	content := string(doctorGo)

	// Should contain the env var hint
	assert.Contains(t, content, `"Set your API key with: " + cliutil.EnvAssignHint(true, "STEAM_API_KEY", "your-token-here")`)
	// Should contain the key URL
	assert.Contains(t, content, `https://steamcommunity.com/dev/apikey`)
}

func TestGeneratedDoctor_AuthHintsWithoutKeyURL(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "nourldoc",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"NOURL_API_KEY"},
			// KeyURL intentionally empty
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/nourldoc-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/items", Description: "List items"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "nourldoc-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	doctorGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "doctor.go"))
	require.NoError(t, err)
	content := string(doctorGo)

	// Should contain the env var hint
	assert.Contains(t, content, `"Set your API key with: " + cliutil.EnvAssignHint(true, "NOURL_API_KEY", "your-token-here")`)
	// Should NOT contain any key URL line
	assert.NotContains(t, content, "auth_key_url")
}

func TestGeneratedDoctor_AuthVerifyPathProbesEndpoint(t *testing.T) {
	t.Parallel()

	// Models the Meta Ads case from issue #267: a versioned base URL where
	// the bare root returns 401 regardless of token validity. The spec sets
	// auth.verify_path so doctor probes a known-good endpoint instead.
	apiSpec := &spec.APISpec{
		Name:    "metadoc",
		Version: "0.1.0",
		BaseURL: "https://graph.facebook.com/v23.0",
		Auth: spec.AuthConfig{
			Type:       "bearer_token",
			Header:     "Authorization",
			Format:     "Bearer {token}",
			EnvVars:    []string{"META_ADS_API_TOKEN"},
			VerifyPath: "/me?fields=id",
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/metadoc-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"accounts": {
				Description: "Manage ad accounts",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/me/adaccounts", Description: "List accounts"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "metadoc-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	doctorGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "doctor.go"))
	require.NoError(t, err)
	content := string(doctorGo)

	// Probe should target baseURL + verify_path via the configured client,
	// not bare baseURL. The doctor uses flags.newClient() now (Surf-aware)
	// instead of stdlib http.Client.
	assert.Contains(t, content, `verifyPath := "/me?fields=id"`)
	assert.Contains(t, content, `c.GetWithHeadersNoCache(cmd.Context(), verifyPath`)
	assert.NotContains(t, content, `authHeaders["Authorization"] = authHeader`, "doctor must let the client inject refresh-capable auth instead of replaying a stale header")
	assert.NotContains(t, content, `authParams["api_key"] = authHeader`, "doctor must let the client inject refresh-capable query auth instead of replaying a stale parameter")
	assert.NotContains(t, content, `&http.Client{`)
	// When verify_path is set, HTTP 401 keeps the strict "invalid" verdict.
	// 403 is handled separately as scope-limited; see
	// TestDoctorClassifiesHTTP401AsInvalidAnd403AsScopeLimited.
	assert.Contains(t, content, `"invalid (HTTP %d) — check your credentials"`)
	// And does NOT emit the inconclusive fallback wording
	assert.NotContains(t, content, "inconclusive (HTTP %d from base URL")
}

func TestGeneratedDoctor_HealthCheckPathProbesEndpoint(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("healthdoc")
	apiSpec.HealthCheckPath = "api/marketStatus"

	outputDir := filepath.Join(t.TempDir(), "healthdoc-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	doctorSrc := readGeneratedFile(t, outputDir, "internal", "cli", "doctor.go")
	assert.Contains(t, doctorSrc, `healthPath := "api/marketStatus"`)
	assert.Contains(t, doctorSrc, `if !strings.HasPrefix(healthPath, "/") {`)
	assert.Contains(t, doctorSrc, `reachBody, reachErr := c.GetWithHeaders(cmd.Context(), healthPath, nil, map[string]string{client.HTMLResponseHeader: "true"})`)
	assert.NotContains(t, doctorSrc, `reachBody, reachErr := c.Get(cmd.Context(), "/", nil)`)
	assert.NotContains(t, doctorSrc, `reachBody, reachErr := c.Get(cmd.Context(), healthPath, nil)`)
}

func TestGeneratedDoctor_InterstitialMarkersAreTitleAnchored(t *testing.T) {
	t.Parallel()

	// looksLikeDoctorInterstitial must anchor loose Cloudflare markers to the
	// <title> tag so a real recipe titled "Just A Moment of Pause Cookies"
	// (or similar benign content) is not mistakenly classified as a Cloudflare
	// challenge page. This guards against a regression where the marker list
	// was checked against the body's lowercased prefix without title context.
	apiSpec := &spec.APISpec{
		Name:    "interstitialdoc",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/interstitialdoc-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/items", Description: "List items"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "interstitialdoc-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	doctorGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "doctor.go"))
	require.NoError(t, err)
	content := string(doctorGo)

	// Cloudflare's loose "just a moment" marker must be anchored to <title>.
	assert.Contains(t, content, `"<title>just a moment"`,
		"Cloudflare 'just a moment' marker should be anchored to <title> to avoid false positives on benign content")
	// And the bare unanchored variant must NOT appear by itself in the
	// switch-case (the tightened version still contains "just a moment" as
	// a substring of the anchored marker, so we check for the anchored form's
	// presence rather than the bare form's absence).
	// The <title-anchored gate at the top of the function is also required.
	assert.Contains(t, content, `if !strings.Contains(prefix, "<title")`,
		"interstitial detector should bail early when no <title> tag is present")
	// DataDome marker must require an additional context word, not just the
	// vendor name (which appears in legitimate analytics scripts on many
	// sites that don't use DataDome for blocking).
	assert.Contains(t, content, `strings.Contains(prefix, "datadome") && (strings.Contains(prefix, "blocked") || strings.Contains(prefix, "captcha") || strings.Contains(prefix, "challenge"))`,
		"DataDome marker should require a context word (blocked/captcha/challenge) alongside the vendor name")
}

func TestGeneratedDoctor_NoVerifyPathReportsCredentialsPresent(t *testing.T) {
	t.Parallel()

	// Without auth.verify_path, doctor still checks API reachability, but it
	// must not turn any bare base URL response into a credential-validity claim.
	apiSpec := &spec.APISpec{
		Name:    "softdoc",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "X-Api-Key",
			EnvVars: []string{"SOFT_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/softdoc-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/items", Description: "List items"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "softdoc-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	doctorGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "doctor.go"))
	require.NoError(t, err)
	content := string(doctorGo)

	// Without spec verify_path, doctor reports local credential presence
	// without pretending the API accepted the key. The "not verified" copy
	// now suggests a read command (resolved at doctor-time from the cobra
	// tree) instead of pointing the user at a spec field they don't own.
	assert.NotContains(t, content, `verifyPath := "/"`)
	assert.NotContains(t, content, `c.GetWithHeaders(cmd.Context(), verifyPath`)
	assert.NotContains(t, content, `&http.Client{`)
	assert.Contains(t, content, `"present, not verified. Run `)
	assert.NotContains(t, content, `set auth.verify_path in spec`,
		"the old WARN copy that scolded the user about a spec field must be gone")
	assert.NotContains(t, content, `"inconclusive (HTTP %d from base URL — set auth.verify_path in spec for a definitive probe)"`)
	assert.NotContains(t, content, `"invalid (HTTP %d) — check your credentials"`)
}

func TestGeneratedDoctor_NoAuthShowsNotRequired(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "noauthdoc",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "",
			EnvVars: nil,
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/noauthdoc-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/items", Description: "List items"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "noauthdoc-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	doctorGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "doctor.go"))
	require.NoError(t, err)
	content := string(doctorGo)

	// Auth report should show "not required" — not "not configured"
	assert.Contains(t, content, `report["auth"] = "not required"`)
	// The auth section should NOT set report["auth"] to "not configured"
	assert.NotContains(t, content, `report["auth"] = "not configured"`)
}

func TestGeneratedHelpers_DeadCodeRemoved(t *testing.T) {
	t.Parallel()

	// Dead code should never appear regardless of spec contents
	apiSpec := &spec.APISpec{
		Name:    "deadcode",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "api_key", Header: "X-Api-Key", EnvVars: []string{"DEAD_API_KEY"}},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/deadcode-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list":   {Method: "GET", Path: "/items", Description: "List items"},
					"delete": {Method: "DELETE", Path: "/items/{id}", Description: "Delete item"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "deadcode-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	helpersGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
	require.NoError(t, err)
	content := string(helpersGo)

	assert.NotContains(t, content, "firstNonEmpty", "firstNonEmpty is dead code and should not be emitted")
	assert.NotContains(t, content, "printOutputFiltered", "printOutputFiltered is dead code and should not be emitted")
	assert.NotContains(t, content, "selectFieldsGlobal", "selectFieldsGlobal is dead code and should not be emitted")

	// Verify useful functions are still present
	assert.Contains(t, content, "printOutputWithFlags")
	assert.Contains(t, content, "func filterFields(data json.RawMessage, fields string) json.RawMessage")
	assert.Contains(t, content, "func filterFieldsChecked(data json.RawMessage, fields string) (json.RawMessage, error)")
	assert.Contains(t, content, "func selectErrorForDryRun(err error, flags *rootFlags, data json.RawMessage) error")
	assert.NotContains(t, content, "payloadHasDryRunTrue")
	assert.Contains(t, content, "classifyAPIError")

	requireGeneratedCompiles(t, outputDir)
}

func TestGenerate_CookieAuthUsesBrowserTemplate(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "cookieapp",
		Version: "0.1.0",
		BaseURL: "https://app.example.com",
		Auth: spec.AuthConfig{
			Type:                           "cookie",
			Header:                         "Cookie",
			In:                             "cookie",
			CookieDomain:                   ".example.com",
			EnvVars:                        []string{"COOKIEAPP_COOKIES"},
			RequiresBrowserSession:         true,
			BrowserSessionValidationPath:   "/api/items",
			BrowserSessionValidationMethod: "GET",
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/cookieapp-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/api/items", Description: "List items"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "cookieapp-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	authGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "auth.go"))
	require.NoError(t, err)
	content := string(authGo)

	// Browser auth template indicators
	assert.Contains(t, content, "--chrome")
	assert.Contains(t, content, "detectCookieTool")
	assert.Contains(t, content, "extractCookies")
	assert.Contains(t, content, "validateExtractedCookieHeader(cookies)")
	assert.Contains(t, content, "http.ParseCookie(header)")
	assert.Contains(t, content, "refusing to save credentials")
	assert.Contains(t, content, "cookieToolSupportsProfiles")
	assert.Contains(t, content, `"pycookiecheat-cli"`)
	assert.Contains(t, content, `exec.LookPath("pycookiecheat")`)
	assert.Contains(t, content, "extractViaPycookiecheatCLI")
	assert.Contains(t, content, "func requiredAuthCookies() []string")
	assert.Contains(t, content, "strings.TrimSpace(name)")
	assert.Contains(t, content, "RequiredCookieCount int")
	assert.Contains(t, content, "discoverChromeProfiles(domain, requiredCookies)")
	assert.Contains(t, content, "SELECT host_key, name FROM cookies")
	assert.Contains(t, content, "cookieDomainMatches(hostKey, domain)")
	assert.NotContains(t, content, "host_key LIKE")
	assert.Contains(t, content, "is missing required cookies")
	assert.Contains(t, content, "required cookies present")
	assert.Contains(t, content, "--url")
	assert.Contains(t, content, "does not support --profile")
	assert.Contains(t, content, ".example.com")
	assert.Contains(t, content, "continuing without auto-detection")
	assert.Contains(t, content, "validateAndWriteBrowserSessionProof")
	assert.Contains(t, content, "validateAndWriteBrowserSessionProofWithRetry")
	assert.Contains(t, content, "browser-session-proof.json")
	assert.Contains(t, content, "legacyPath != proofPath")
	assert.Contains(t, content, "os.Remove(legacyPath)")
	assert.Contains(t, content, "newAuthRefreshCmd")
	assert.Contains(t, content, "auth refresh")
	assert.Contains(t, content, "openBrowserForCookieRefresh")
	assert.Contains(t, content, "waitForCookieRefreshBrowser")
	assert.Contains(t, content, "Complete any login or browser challenge in Chrome")
	assert.NotContains(t, content, "No browser runtime found.")
	assert.NotContains(t, content, "newAuthRefreshQueriesCmd")
	// Should NOT contain auth_simple template indicators. newAuthSetupCmd
	// is the auth_simple signature — auth_browser uses newAuthLoginCmd
	// for the cookie/chrome flow instead. (set-token used to be the
	// proxy here, but auth_browser now also emits it as the Auth0-SPA
	// escape hatch — retro #1598 WU-3a.)
	assert.NotContains(t, content, "newAuthSetupCmd")

	// Config should have cookie branch in AuthHeader
	configGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "config", "config.go"))
	require.NoError(t, err)
	configContent := string(configGo)
	assert.Contains(t, configContent, `"browser"`)

	// Doctor should reference browser auth
	doctorGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "doctor.go"))
	require.NoError(t, err)
	doctorContent := string(doctorGo)
	assert.Contains(t, doctorContent, "auth login --chrome")
	assert.Contains(t, doctorContent, "browser_session_proof")

	runGoCommand(t, outputDir, "mod", "tidy")
	validationTest := `package cli

import "testing"

func TestGeneratedValidateExtractedCookieHeader(t *testing.T) {
	if err := validateExtractedCookieHeader("session-id=abc; ubid-main=def"); err != nil {
		t.Fatalf("valid Cookie header rejected: %v", err)
	}
	if err := validateExtractedCookieHeader("session-id=\x01\xffbinary"); err == nil {
		t.Fatal("malformed Cookie header accepted")
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "auth_cookie_validation_test.go"), []byte(validationTest), 0o644))
	runGoCommand(t, outputDir, "test", "./internal/cli", "-run", "TestGeneratedValidateExtractedCookieHeader")
	runGoCommand(t, outputDir, "build", "./...")
}

// TestGenerate_CookieAuthWindowsCompatibility asserts the cookie-auth template
// emits a portable Python resolver and a Windows-aware fallback for the
// `auth login --chrome` flow. Regression for issue #1101: hardcoded `python3`
// and a non-Windows-friendly install hint made every cookie-auth CLI unusable
// on Windows.
func TestGenerate_CookieAuthWindowsCompatibility(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "winapp",
		Version: "0.1.0",
		BaseURL: "https://app.example.com",
		Auth: spec.AuthConfig{
			Type:         "cookie",
			Header:       "Cookie",
			In:           "cookie",
			CookieDomain: ".example.com",
			EnvVars:      []string{"WINAPP_COOKIES"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/winapp-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Manage items",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/api/items", Description: "List items"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "winapp-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	auth, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "auth.go"))
	require.NoError(t, err)
	content := string(auth)

	// Python resolver tries all three common binary names rather than only `python3`.
	// Match the struct-literal needles so `"python"` isn't vacuously satisfied as
	// a substring of `"python3"`.
	assert.Contains(t, content, "resolvePythonBinary")
	assert.Contains(t, content, `{"python3", nil}`)
	assert.Contains(t, content, `{"python", nil}`)
	assert.Contains(t, content, `{"py", []string{"-3"}}`)

	// pycookiecheat is skipped on Windows because it raises OSError there.
	assert.Contains(t, content, `runtime.GOOS != "windows"`)
	assert.Contains(t, content, "pycookiecheat does not support Windows")

	// The resolved (bin, args) pair is carried on cookieTool so detection and
	// extraction cannot disagree about which interpreter to invoke.
	assert.Contains(t, content, "type cookieTool struct")
	assert.Contains(t, content, "pyBin")
	assert.Contains(t, content, "pyArgs")
	assert.NotContains(t, content, `exec.Command("python3", "-c", script)`)
	assert.NotContains(t, content, `exec.Command(tool.pyBin,`)
	assert.Contains(t, content, "runPythonFile(tool.pyBin, tool.pyArgs, script, scriptArgs...)")
	assert.Contains(t, content, `return exec.Command("python3", args...), nil`)

	// Windows no-extractor remedy must name file import, not --browser
	// (an alias of the --chrome path that just failed).
	assert.Contains(t, content, "pycookiecheat does not support Windows. Import cookies from a file instead:")
	assert.Contains(t, content, "auth login --cookies-file")
	assert.NotContains(t, content, "Read cookies from a live Chrome session instead:")
	assert.NotContains(t, content, "Use `auth login --browser`")
	assert.Contains(t, content, "cookie-scoop-cli")

	// Unix install hint stays on the non-Windows branch.
	assert.Contains(t, content, "pip install pycookiecheat")
	assert.Contains(t, content, "brew install barnardb/cookies/cookies")
}

// TestGenerate_CookieAuthFiltersAllowlistOnLogin pins that `auth login --chrome`
// stores only the cookies named in spec.auth.cookies when an allowlist is
// declared, and falls back to the unfiltered blob when the allowlist is
// empty (legacy specs).
func TestGenerate_CookieAuthFiltersAllowlistOnLogin(t *testing.T) {
	t.Parallel()

	t.Run("allowlist declared filters extracted cookies", func(t *testing.T) {
		t.Parallel()
		apiSpec := &spec.APISpec{
			Name:    "filterapp",
			Version: "0.1.0",
			BaseURL: "https://app.example.com",
			Auth: spec.AuthConfig{
				Type:         "cookie",
				Header:       "Cookie",
				In:           "cookie",
				CookieDomain: ".example.com",
				Cookies:      []string{"session_id"},
				EnvVars:      []string{"FILTERAPP_COOKIES"},
			},
			Config: spec.ConfigSpec{Format: "toml"},
			Resources: map[string]spec.Resource{
				"items": {
					Description: "Manage items",
					Endpoints: map[string]spec.Endpoint{
						"list": {Method: "GET", Path: "/api/items", Description: "List items"},
					},
				},
			},
		}

		outputDir := filepath.Join(t.TempDir(), "filterapp-pp-cli")
		require.NoError(t, New(apiSpec, outputDir).Generate())

		auth, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "auth.go"))
		require.NoError(t, err)
		content := string(auth)

		assert.Contains(t, content, `requiredCookies := []string{"session_id"}`)
		assert.Contains(t, content, "cookieMap := parseCookieString(cookies)")
		assert.Contains(t, content, `cookies = strings.Join(kept, "; ")`)
		assert.Contains(t, content, `cookie %q not found for %s`)

		runGoCommand(t, outputDir, "build", "./...")
	})

	t.Run("empty allowlist preserves legacy behavior", func(t *testing.T) {
		t.Parallel()
		apiSpec := &spec.APISpec{
			Name:    "legacycookieapp",
			Version: "0.1.0",
			BaseURL: "https://app.example.com",
			Auth: spec.AuthConfig{
				Type:         "cookie",
				Header:       "Cookie",
				In:           "cookie",
				CookieDomain: ".example.com",
				EnvVars:      []string{"LEGACYCOOKIEAPP_COOKIES"},
			},
			Config: spec.ConfigSpec{Format: "toml"},
			Resources: map[string]spec.Resource{
				"items": {
					Description: "Manage items",
					Endpoints: map[string]spec.Endpoint{
						"list": {Method: "GET", Path: "/api/items", Description: "List items"},
					},
				},
			},
		}

		outputDir := filepath.Join(t.TempDir(), "legacycookieapp-pp-cli")
		require.NoError(t, New(apiSpec, outputDir).Generate())

		auth, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "auth.go"))
		require.NoError(t, err)
		content := string(auth)

		assert.NotContains(t, content, "requiredCookies := []string{")
		assert.NotContains(t, content, `cookies = strings.Join(kept, "; ")`)
	})

	t.Run("refresh path also filters by allowlist", func(t *testing.T) {
		t.Parallel()
		apiSpec := &spec.APISpec{
			Name:    "refreshfilterapp",
			Version: "0.1.0",
			BaseURL: "https://app.example.com",
			Auth: spec.AuthConfig{
				Type:                           "cookie",
				Header:                         "Cookie",
				In:                             "cookie",
				CookieDomain:                   ".example.com",
				Cookies:                        []string{"session_id"},
				EnvVars:                        []string{"REFRESHFILTERAPP_COOKIES"},
				RequiresBrowserSession:         true,
				BrowserSessionValidationPath:   "/api/items",
				BrowserSessionValidationMethod: "GET",
			},
			Config: spec.ConfigSpec{Format: "toml"},
			Resources: map[string]spec.Resource{
				"items": {
					Description: "Manage items",
					Endpoints: map[string]spec.Endpoint{
						"list": {Method: "GET", Path: "/api/items", Description: "List items"},
					},
				},
			},
		}

		outputDir := filepath.Join(t.TempDir(), "refreshfilterapp-pp-cli")
		require.NoError(t, New(apiSpec, outputDir).Generate())

		auth, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "auth.go"))
		require.NoError(t, err)
		content := string(auth)

		require.Contains(t, content, "func refreshStoredBrowserCookies")
		_, refresh, _ := strings.Cut(content, "func refreshStoredBrowserCookies")
		// Without the fix, the refresh body has SaveTokens(cookies) with no
		// prior filter — the second SaveTokens call would then sit before any
		// allowlist parsing in the function.
		assert.Contains(t, refresh, `requiredCookies := []string{"session_id"}`)
		assert.Contains(t, refresh, `cookies = strings.Join(kept, "; ")`)

		runGoCommand(t, outputDir, "build", "./...")
	})
}

func TestGenerate_UserAgentOverrideGatedByBrowserTransport(t *testing.T) {
	t.Parallel()

	baseSpec := func(name string) *spec.APISpec {
		return &spec.APISpec{
			Name:    name,
			Version: "0.1.0",
			BaseURL: "https://api.example.com",
			Auth:    spec.AuthConfig{Type: "none"},
			Config: spec.ConfigSpec{
				Format: "toml",
				Path:   "~/.config/" + name + "-pp-cli/config.toml",
			},
			Resources: map[string]spec.Resource{
				"items": {
					Description: "Manage items",
					Endpoints: map[string]spec.Endpoint{
						"list": {Method: "GET", Path: "/items", Description: "List items"},
					},
				},
			},
		}
	}

	standardDir := filepath.Join(t.TempDir(), "standard-pp-cli")
	standardSpec := baseSpec("standard")
	require.NoError(t, New(standardSpec, standardDir).Generate())
	standardClient, err := os.ReadFile(filepath.Join(standardDir, "internal", "client", "client.go"))
	require.NoError(t, err)
	assert.Contains(t, string(standardClient), `req.Header.Set("User-Agent", "standard-pp-cli/0.1.0")`)
	assert.Contains(t, string(standardClient), `req.Header.Set("Accept", "application/json")`)
	assert.Contains(t, string(standardClient), `if req.Header.Get("Accept") == "" {`)

	browserDir := filepath.Join(t.TempDir(), "browser-pp-cli")
	browserSpec := baseSpec("browser")
	browserSpec.HTTPTransport = spec.HTTPTransportBrowserChrome
	require.NoError(t, New(browserSpec, browserDir).Generate())
	browserClient, err := os.ReadFile(filepath.Join(browserDir, "internal", "client", "client.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(browserClient), `req.Header.Set("User-Agent"`)
	// surf's Chrome impersonation manages the Accept header alongside
	// User-Agent; the generator must not emit a competing default for either.
	assert.NotContains(t, string(browserClient), `req.Header.Set("Accept",`)
	// auth.go is not emitted for auth.type:none specs (see Generator.renderAuthFiles).
	// Stronger assertion than the previous "no newAuthRefreshCmd in auth.go": there's
	// no auth.go at all for no-auth CLIs.
	_, err = os.Stat(filepath.Join(browserDir, "internal", "cli", "auth.go"))
	assert.True(t, os.IsNotExist(err), "auth.go should not be emitted for auth.type:none specs")
}

func TestGenerateRequiredAcceptHeaderBeatsDefaultAccept(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("acceptoverride")
	apiSpec.RequiredHeaders = []spec.RequiredHeader{
		{Name: "Accept", Value: "application/vnd.api.v3+json"},
	}
	apiSpec.Auth.VerifyPath = "/items"

	outputDir := filepath.Join(t.TempDir(), "acceptoverride-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	clientSrc := readGeneratedFile(t, outputDir, "internal", "client", "client.go")
	requiredIdx := strings.Index(clientSrc, `req.Header.Set("Accept", "application/vnd.api.v3+json")`)
	defaultIdx := strings.Index(clientSrc, `req.Header.Set("Accept", "application/json")`)
	require.GreaterOrEqual(t, requiredIdx, 0, "spec-required Accept header must be emitted")
	require.GreaterOrEqual(t, defaultIdx, 0, "Accept fallback default must still be emitted")
	assert.Less(t, requiredIdx, defaultIdx, "spec-required Accept must be set before the if-empty default")
	assert.Contains(t, clientSrc, `if req.Header.Get("Accept") == "" {`)
}

func TestGenerateRequiredUserAgentHeaderBeatsDefaultUserAgent(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("browserheaders")
	apiSpec.RequiredHeaders = []spec.RequiredHeader{
		{Name: "User-Agent", Value: "Mozilla/5.0 Browser Sniff"},
		{Name: "Referer", Value: "https://www.example.com/"},
	}
	apiSpec.Auth.VerifyPath = "/items"

	outputDir := filepath.Join(t.TempDir(), "browserheaders-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	clientSrc := readGeneratedFile(t, outputDir, "internal", "client", "client.go")
	require.Contains(t, clientSrc, `req.Header.Set("User-Agent", "Mozilla/5.0 Browser Sniff")`)
	require.Contains(t, clientSrc, `req.Header.Set("Referer", "https://www.example.com/")`)
	assert.Contains(t, clientSrc, `if req.Header.Get("User-Agent") == "" {`)
	assert.Contains(t, clientSrc, `req.Header.Set("User-Agent", "browserheaders-pp-cli/0.1.0")`)

	doctorSrc := readGeneratedFile(t, outputDir, "internal", "cli", "doctor.go")
	require.Contains(t, doctorSrc, `authHeaders["User-Agent"] = "Mozilla/5.0 Browser Sniff"`)
	assert.NotContains(t, doctorSrc, `authHeaders["User-Agent"] = "browserheaders-pp-cli"`)
}

// Generated clients preserve explicit headers before applying the optional
// environment override and baked-in User-Agent fallback.
func TestGenerateUserAgentEnvVarOverridesDefault(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("uaenv")
	outputDir := filepath.Join(t.TempDir(), "uaenv-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	clientSrc := readGeneratedFile(t, outputDir, "internal", "client", "client.go")
	assert.Contains(t, clientSrc, `if req.Header.Get("User-Agent") == "" {`)
	assert.Contains(t, clientSrc, `if ua := cliutil.EnvOverride("UAENV_USER_AGENT"); ua != "" {`)
	assert.Contains(t, clientSrc, `req.Header.Set("User-Agent", ua)`)
	assert.Contains(t, clientSrc, `req.Header.Set("User-Agent", "uaenv-pp-cli/0.1.0")`)
	requireGeneratedCompiles(t, outputDir)
}

func TestGenerateObjectBodyDefaultsAreParsedAsJSON(t *testing.T) {
	t.Parallel()

	outputDir := filepath.Join(t.TempDir(), "graphqlbody-pp-cli")
	apiSpec := &spec.APISpec{
		Name:          "graphqlbody",
		Description:   "GraphQL body API",
		Version:       "0.1.0",
		BaseURL:       "https://www.example.com",
		HTTPTransport: spec.HTTPTransportBrowserChromeH3,
		Auth:          spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/graphqlbody-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"graphql": {
				Description: "GraphQL BFF operations",
				Endpoints: map[string]spec.Endpoint{
					"posts_today": {
						Method:      "POST",
						Path:        "/frontend/graphql",
						Description: "Run GraphQL operation PostsToday",
						Body: []spec.Param{
							{Name: "operationName", Type: "string", Required: true, Default: "PostsToday"},
							{Name: "variables", Type: "object", Default: map[string]any{"date": "2026-04-22"}},
							{Name: "extensions", Type: "object", Default: map[string]any{"persistedQuery": map[string]any{"version": 1, "sha256Hash": "oldhash"}}},
						},
					},
					"product_page_launches": {
						Method:      "POST",
						Path:        "/frontend/graphql",
						Description: "Run GraphQL operation ProductPageLaunches",
						Body: []spec.Param{
							{Name: "operationName", Type: "string", Required: true, Default: "ProductPageLaunches"},
							{Name: "variables", Type: "object", Default: map[string]any{"slug": "sample"}},
						},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{},
	}
	gen := New(apiSpec, outputDir)
	gen.TrafficAnalysis = &browsersniff.TrafficAnalysis{GenerationHints: []string{"graphql_persisted_query"}}
	require.NoError(t, gen.Generate())

	var content string
	err := filepath.Walk(filepath.Join(outputDir, "internal", "cli"), func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() || filepath.Ext(path) != ".go" {
			return err
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if strings.Contains(string(data), "bodyExtensions") {
			content = string(data)
		}
		return nil
	})
	require.NoError(t, err)
	require.NotEmpty(t, content)
	assert.Contains(t, content, `StringVar(&bodyVariables, "variables", "{\"date\":\"2026-04-22\"}"`)
	assert.Contains(t, content, `json.Unmarshal([]byte(bodyVariables), &parsedVariables)`)
	assert.Contains(t, content, `bodyMap["variables"] = asMap`)
	assert.Contains(t, content, `json.Unmarshal([]byte(bodyExtensions), &parsedExtensions)`)
	assert.Contains(t, content, `bodyMap["extensions"] = asMap`)
	_, err = parser.ParseFile(token.NewFileSet(), "graphql_posts_today.go", content, parser.ParseComments)
	require.NoError(t, err)

	authGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "auth.go"))
	require.NoError(t, err)
	authContent := string(authGo)
	assert.NotContains(t, authContent, "newAuthRefreshCmd")
	assert.Contains(t, authContent, "newAuthRefreshQueriesCmd")
	assert.NotContains(t, authContent, "waitForBrowserRuntimeClearance")
	assert.NotContains(t, authContent, "Use --chrome to read cookies")
	assert.NotContains(t, authContent, "wait-timeout")
}

func TestGenerateGraphQLBFFUsesSemanticCommandSurface(t *testing.T) {
	t.Parallel()

	capture := &browsersniff.EnrichedCapture{
		TargetURL: "https://www.example.com",
		Entries: []browsersniff.EnrichedEntry{
			graphQLBFFCaptureEntry("ProductPageLaunches", `{"slug":"sample-product"}`, "aaa111"),
			graphQLBFFCaptureEntry("ProductPageMakers", `{"slug":"sample-product"}`, "bbb222"),
			graphQLBFFCaptureEntry("CategoryPageQuery", `{"slug":"productivity"}`, "ccc333"),
		},
	}
	apiSpec, err := browsersniff.AnalyzeCapture(capture)
	require.NoError(t, err)
	// Browser/H3 transport has focused coverage above; this test is about
	// GraphQL BFF command shape, so keep its generated compile path lean.
	apiSpec.HTTPTransport = spec.HTTPTransportStandard
	apiSpec.Auth = spec.AuthConfig{Type: "none"}
	apiSpec.Config = spec.ConfigSpec{Format: "toml", Path: "~/.config/example-pp-cli/config.toml"}

	outputDir := filepath.Join(t.TempDir(), "example-pp-cli")
	gen := New(apiSpec, outputDir)
	gen.TrafficAnalysis = &browsersniff.TrafficAnalysis{GenerationHints: []string{"graphql_persisted_query"}}
	require.NoError(t, gen.Generate())

	rootGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "root.go"))
	require.NoError(t, err)
	rootSrc := string(rootGo)
	assert.Contains(t, rootSrc, "rootCmd.AddCommand(newProductsCmd(flags))")
	assert.NotContains(t, rootSrc, "rootCmd.AddCommand(newGraphqlCmd(flags))")
	assert.FileExists(t, filepath.Join(outputDir, "internal", "cli", "products.go"))
	assert.FileExists(t, filepath.Join(outputDir, "internal", "cli", "products_launches.go"))
	assert.FileExists(t, filepath.Join(outputDir, "internal", "cli", "products_makers.go"))
	assert.NoFileExists(t, filepath.Join(outputDir, "internal", "cli", "graphql.go"))

	runGoCommand(t, outputDir, "mod", "tidy")
	binaryPath := filepath.Join(outputDir, "example-pp-cli")
	runGoCommand(t, outputDir, "build", "-o", binaryPath, "./cmd/example-pp-cli")
	helpOut, err := exec.Command(binaryPath, "--help").CombinedOutput()
	require.NoError(t, err, string(helpOut))
	// GraphQL transport commands stay suppressed while generated resource
	// parents remain directly invocable and available through the api browser.
	assert.NotContains(t, string(helpOut), "graphql")
	apiOut, err := exec.Command(binaryPath, "api").CombinedOutput()
	require.NoError(t, err, string(apiOut))
	assert.Contains(t, string(apiOut), "products")
	productsHelp, err := exec.Command(binaryPath, "products", "--help").CombinedOutput()
	require.NoError(t, err, string(productsHelp))
	assert.Contains(t, string(productsHelp), "launches")
	assert.Contains(t, string(productsHelp), "makers")
}

func TestGenerateWhichFindsUnindexedSubresource(t *testing.T) {
	t.Parallel()

	outputDir := filepath.Join(t.TempDir(), "whichfallback-pp-cli")
	apiSpec := &spec.APISpec{
		Name:        "whichfallback",
		Description: "Which fallback API",
		Version:     "1.0.0",
		BaseURL:     "https://api.example.com",
		Auth:        spec.AuthConfig{Type: "none"},
		Config:      spec.ConfigSpec{Format: "toml", Path: "~/.config/whichfallback-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"products": {
				Description: "Product operations",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/products",
						Description: "List products",
					},
				},
				SubResources: map[string]spec.Resource{
					"reviews": {
						Description: "Review operations",
						Endpoints: map[string]spec.Endpoint{
							"list": {
								Method:      "GET",
								Path:        "/products/{id}/reviews",
								Description: "List product reviews",
								Params: []spec.Param{
									{Name: "id", Type: "string", Required: true, Positional: true},
								},
							},
						},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{},
	}
	require.NoError(t, New(apiSpec, outputDir).Generate())

	whichGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "which.go"))
	require.NoError(t, err)
	whichSrc := string(whichGo)
	assert.Contains(t, whichSrc, `Command: "products"`)
	assert.Contains(t, whichSrc, `pp:which-promoted`)
	assert.NotContains(t, whichSrc, `Command: "products list"`)
	assert.NotContains(t, whichSrc, `Command: "products reviews list"`)
	assert.Contains(t, whichSrc, `"pp:typed-exit-codes": "0,2"`)

	requireGeneratedCompiles(t, outputDir)
	binaryPath := whichCLIBinary(outputDir, "whichfallback-pp-cli")
	runGoCommand(t, outputDir, "build", "-o", binaryPath, "./cmd/whichfallback-pp-cli")

	top := runWhichJSON(t, binaryPath, "reviews", "--json", "--limit", "1")
	require.NotEmpty(t, top.Matches)
	assert.Equal(t, "products reviews", top.Matches[0].Entry.Command)

	exact := runWhichJSON(t, binaryPath, "products", "reviews", "list", "--json", "--limit", "1")
	require.NotEmpty(t, exact.Matches)
	assert.Equal(t, "products reviews list", exact.Matches[0].Entry.Command)

	miss, err := runWhich(t, binaryPath, "teleport", "a", "rhinoceros", "--json")
	require.Error(t, err)
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, 2, exitErr.ExitCode())
	var payload whichRunPayload
	require.NoError(t, json.Unmarshal(miss, &payload), string(miss))
	assert.Empty(t, payload.Matches)
}

func graphQLBFFCaptureEntry(operationName, variablesJSON, hash string) browsersniff.EnrichedEntry {
	return browsersniff.EnrichedEntry{
		Method:              "POST",
		URL:                 "https://www.example.com/frontend/graphql",
		RequestHeaders:      map[string]string{"Content-Type": "application/json"},
		RequestBody:         `{"operationName":"` + operationName + `","variables":` + variablesJSON + `,"extensions":{"persistedQuery":{"version":1,"sha256Hash":"` + hash + `"}}}`,
		ResponseStatus:      200,
		ResponseContentType: "application/json",
		ResponseBody:        `{"data":{"node":{"id":"1"}}}`,
	}
}

func TestGenerate_ComposedAuthUsesBrowserTemplate(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "pagliacci",
		Version: "0.1.0",
		BaseURL: "https://pag-api.azurewebsites.net/api",
		Auth: spec.AuthConfig{
			Type:         "composed",
			Header:       "Authorization",
			Format:       "PagliacciAuth {customerId}|{authToken}",
			CookieDomain: "pagliacci.com",
			Cookies:      []string{"customerId", "authToken"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/pagliacci-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"store": {
				Description: "Manage stores",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/Store", Description: "List stores"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), "pagliacci-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	authGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "auth.go"))
	require.NoError(t, err)
	content := string(authGo)

	// Should use browser auth template (shared with cookie type)
	assert.Contains(t, content, "--chrome")
	assert.Contains(t, content, "detectCookieTool")
	assert.Contains(t, content, "extractCookies")
	assert.Contains(t, content, "pagliacci.com")
	assert.Contains(t, content, `raw := []string{"customerId", "authToken"}`)
	assert.Contains(t, content, "RequiredCookieCount")
	assert.Contains(t, content, "profiles[i].RequiredCookieCount > profiles[j].RequiredCookieCount")
	assert.Contains(t, content, "SELECT host_key, name FROM cookies")
	assert.Contains(t, content, "cookieDomainMatches(hostKey, domain)")
	assert.Contains(t, content, "decodeCookieValue")
	assert.Contains(t, content, "cookieNameLooksCSRF")
	assert.Contains(t, content, `"skip-validation"`)
	assert.Contains(t, content, "validateComposedAuthProbe(composed, validationCookies, !skipValidation, cfg)")
	assert.NotContains(t, content, "host_key LIKE")
	assert.Contains(t, content, "printMissingCookieHint")
	assert.Contains(t, content, "required cookies present")
	assert.NotContains(t, content, "case 0:")
	assert.NotContains(t, content, `profileDir != "" && profileDir != "Default"`)
	// Should NOT contain auth_simple template signature. newAuthSetupCmd
	// is auth_simple-only — auth_browser uses newAuthLoginCmd instead.
	// (set-token used to be the proxy, but auth_browser now also emits
	// it as the Auth0-SPA escape hatch — retro #1598 WU-3a.)
	assert.NotContains(t, content, "newAuthSetupCmd")

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

// --- Regression tests for machinery fixes (cal.com retro 2026-04-04) ---

func TestGeneratedOutput_NoMarkFlagRequired(t *testing.T) {
	t.Parallel()

	outputDir := generatePetstore(t)

	// Read all generated endpoint command files
	cliDir := filepath.Join(outputDir, "internal", "cli")
	entries, err := os.ReadDir(cliDir)
	require.NoError(t, err)

	foundRunEValidation := false
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(cliDir, e.Name()))
		require.NoError(t, err)
		content := string(data)

		// No command should call MarkFlagRequired (except import.go which is not verify-tested).
		// Match call sites only (`.MarkFlagRequired(` with a quote arg) so that
		// docstrings or comments mentioning the symbol don't false-positive.
		if e.Name() != "import.go" && strings.Contains(content, `.MarkFlagRequired("`) {
			t.Errorf("%s still calls MarkFlagRequired", e.Name())
		}

		// Track whether we find the RunE-based validation
		if strings.Contains(content, `!requiredInputWaived()`) && strings.Contains(content, `required flag`) {
			foundRunEValidation = true
		}
	}

	// The petstore spec has required params, so we should find RunE validation
	assert.True(t, foundRunEValidation, "required params should use RunE validation waived only under a harness")
}

func TestGeneratedOutput_PromotedNoImportGuards(t *testing.T) {
	t.Parallel()

	outputDir := generatePetstore(t)

	cliDir := filepath.Join(outputDir, "internal", "cli")
	entries, err := os.ReadDir(cliDir)
	require.NoError(t, err)

	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "promoted_") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(cliDir, e.Name()))
		require.NoError(t, err)
		content := string(data)

		assert.NotContains(t, content, "var _ =", "promoted command %s should not contain import guards", e.Name())
		assert.NotContains(t, content, "var _ json", "promoted command %s should not contain import guards", e.Name())
		assert.NotContains(t, content, `"io"`, "promoted command %s should not import io", e.Name())
		assert.NotContains(t, content, `"strings"`, "promoted command %s should not import strings", e.Name())
	}
}

func TestGeneratedOutput_ObjectFieldsUseRawMessage(t *testing.T) {
	t.Parallel()

	outputDir := generatePetstore(t)

	typesGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "types", "types.go"))
	require.NoError(t, err)
	content := string(typesGo)

	// The petstore spec has object-typed schema fields; they should be json.RawMessage
	assert.Contains(t, content, "json.RawMessage", "types.go should use json.RawMessage for object/array fields")
	assert.Contains(t, content, `import "encoding/json"`, "types.go should import encoding/json when RawMessage is used")
}

func TestMCPDescription(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		desc        string
		noAuth      bool
		authType    string
		publicCount int
		totalCount  int
		want        string
	}{
		{
			name: "all auth — no annotation",
			desc: "List orders", noAuth: false, authType: "api_key",
			publicCount: 0, totalCount: 10,
			want: "List orders",
		},
		{
			name: "all public — no annotation",
			desc: "List items", noAuth: true, authType: "none",
			publicCount: 10, totalCount: 10,
			want: "List items",
		},
		{
			name: "public minority — append (public)",
			desc: "Find stores", noAuth: true, authType: "api_key",
			publicCount: 3, totalCount: 10,
			want: "Find stores (public)",
		},
		{
			name: "public minority — auth endpoint not annotated",
			desc: "Create order", noAuth: false, authType: "api_key",
			publicCount: 3, totalCount: 10,
			want: "Create order",
		},
		{
			name: "auth minority api_key — append suffix",
			desc: "Create order", noAuth: false, authType: "api_key",
			publicCount: 8, totalCount: 10,
			want: "Create order (requires API key)",
		},
		{
			name: "auth minority cookie — append browser login",
			desc: "View account", noAuth: false, authType: "cookie",
			publicCount: 8, totalCount: 10,
			want: "View account (requires browser login)",
		},
		{
			name: "auth minority oauth2 — append requires auth",
			desc: "Update profile", noAuth: false, authType: "oauth2",
			publicCount: 8, totalCount: 10,
			want: "Update profile (requires auth)",
		},
		{
			name: "exact tie — no annotation on either side",
			desc: "Get item", noAuth: true, authType: "api_key",
			publicCount: 5, totalCount: 10,
			want: "Get item",
		},
		{
			name: "exact tie — auth side also not annotated",
			desc: "Delete item", noAuth: false, authType: "api_key",
			publicCount: 5, totalCount: 10,
			want: "Delete item",
		},
		{
			name: "oneline cleanup applied",
			desc: "First line\nSecond line", noAuth: false, authType: "none",
			publicCount: 0, totalCount: 5,
			want: "First line Second line",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := naming.MCPDescription(tt.desc, tt.noAuth, tt.authType, tt.publicCount, tt.totalCount)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestGenerateMCPContextEscapesDomainStrings(t *testing.T) {
	t.Parallel()

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "stytch.yaml"))
	require.NoError(t, err)
	apiSpec.Description = `Stytch "quoted" API \ context`
	apiSpec.CLIDescription = `Manage "quoted" Stytch sessions from C:\tmp.`
	apiSpec.Auth.KeyURL = `https://example.test/keys?label="quoted"&path=\demo`

	users := apiSpec.Resources["users"]
	users.Description = `Manage "users" with \ backslashes`
	apiSpec.Resources["users"] = users

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet.MCP = true
	gen.NovelFeatures = []NovelFeature{
		{
			Name:        `Quote "dashboard"`,
			Command:     `quote run --filter="active"`,
			Description: `Shows "quoted" data from C:\tmp.`,
			Rationale:   `Agents need "literal" strings without breaking generated Go.`,
		},
	}
	require.NoError(t, gen.Generate())

	mcpToolsPath := filepath.Join(outputDir, "internal", "mcp", "tools.go")
	data, err := os.ReadFile(mcpToolsPath)
	require.NoError(t, err)

	_, err = parser.ParseFile(token.NewFileSet(), mcpToolsPath, data, parser.AllErrors)
	require.NoError(t, err, "MCP tools source must remain valid Go when context strings contain quotes and backslashes")

	src := string(data)
	assert.Contains(t, src, `Manage \"quoted\" Stytch sessions from C:\\tmp.`)
	assert.Contains(t, src, `label=\"quoted\"&path=\\demo`)
	assert.Contains(t, src, `Quote \"dashboard\"`)
	assert.Contains(t, src, `filter=\"active\"`)
}

func TestGeneratePreservesDescriptionHeadlinesAcrossAgentSurfaces(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("headlinecopy")
	headline := "The first CLI for Scrape.do: requests, browsers, proxies, retries, webhook replay, license seats, churn analytics, and local SQLite workflows no other tool ships"
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet.MCP = true
	gen.Narrative = &ReadmeNarrative{
		Headline:       headline,
		TriggerPhrases: []string{"check Scrape.do usage"},
	}
	require.NoError(t, gen.Generate())

	skill, err := os.ReadFile(filepath.Join(outputDir, "SKILL.md"))
	require.NoError(t, err)
	assert.Contains(t, string(skill), headline+". Trigger phrases: `check Scrape.do usage`.")
	assert.NotContains(t, string(skill), "Scrape. Trigger phrases")
	assert.NotContains(t, string(skill), "ships.. Trigger phrases")

	goreleaser, err := os.ReadFile(filepath.Join(outputDir, ".goreleaser.yaml"))
	require.NoError(t, err)
	assert.Contains(t, string(goreleaser), `description: "`+headline+`"`)

	agentContext, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "agent_context.go"))
	require.NoError(t, err)
	assert.Contains(t, string(agentContext), `Description: "`+headline+`"`)

	mcpTools, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "tools.go"))
	require.NoError(t, err)
	assert.Contains(t, string(mcpTools), `"description": "`+headline+`"`)
}

func TestGenerateSkillTriggerPhraseTailDoesNotDoublePunctuate(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("punctuatedheadline")
	headline := "Search routes, compare prices, and track reliability."
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.Narrative = &ReadmeNarrative{
		Headline:       headline,
		TriggerPhrases: []string{"track route reliability"},
	}
	require.NoError(t, gen.Generate())

	skill, err := os.ReadFile(filepath.Join(outputDir, "SKILL.md"))
	require.NoError(t, err)
	assert.Contains(t, string(skill), headline+" Trigger phrases: `track route reliability`.")
	assert.NotContains(t, string(skill), "reliability.. Trigger phrases")
}

func TestGenerateMCPCompactsRepeatedParamDescriptions(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("mcp-dedupe")
	sharedDescription := "Select additional nested resource fields to include in the response. Use comma-separated field names such as owner, permissions, metadata, relationships, and auditTrail; unsupported values are ignored by the upstream API."
	apiSpec.Resources = map[string]spec.Resource{
		"items": {
			Description: "Manage items",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:      "GET",
					Path:        "/items",
					Description: "List items",
					Params:      []spec.Param{{Name: "expand", Type: "string", Description: sharedDescription}},
				},
				"search": {
					Method:      "GET",
					Path:        "/items/search",
					Description: "Search items",
					Params:      []spec.Param{{Name: "expand", Type: "string", Description: sharedDescription}},
				},
				"recent": {
					Method:      "GET",
					Path:        "/items/recent",
					Description: "List recent items",
					Params:      []spec.Param{{Name: "expand", Type: "string", Description: sharedDescription}},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	toolsData, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "tools.go"))
	require.NoError(t, err)
	toolsBody := string(toolsData)

	assert.NotContains(t, toolsBody, sharedDescription,
		"generated MCP runtime schema should not repeat long shared parameter descriptions verbatim")
	assert.Equal(t, 3, strings.Count(toolsBody, `mcplib.Description("Select additional nested resource fields to include in the response.")`),
		"shared param descriptions should stay understandable after compaction")
}

func TestEnvVarBuiltinFieldDedup(t *testing.T) {
	t.Parallel()
	tests := []struct {
		envVar    string
		isBuiltin bool
		resolved  string
	}{
		{"HUBSPOT_ACCESS_TOKEN", true, "AccessToken"},
		{"DISCORD_ACCESS_TOKEN", true, "AccessToken"},
		{"MY_CLIENT_ID", true, "ClientID"},
		{"STRIPE_SECRET_KEY", false, "StripeSecretKey"},
		{"LINEAR_API_KEY", false, "LinearApiKey"},
		{"MY_REFRESH_TOKEN", true, "RefreshToken"},
		{"NOTION_TOKEN", false, "NotionToken"},
	}
	for _, tt := range tests {
		t.Run(tt.envVar, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.isBuiltin, envVarIsBuiltinField(tt.envVar))
			assert.Equal(t, tt.resolved, resolveEnvVarField(tt.envVar))
		})
	}
}

func TestGenerateDependentSyncCompiles(t *testing.T) {
	t.Parallel()

	// A spec with parent-child paths should generate compilable sync code
	// that includes the dependent sync functions.
	apiSpec := &spec.APISpec{
		Name:    "messaging",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"MESSAGING_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/messaging-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"channels": {
				Description: "Manage channels",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/channels",
						Description: "List channels",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					},
					"create": {
						Method:      "POST",
						Path:        "/channels",
						Description: "Create a channel",
						Body: []spec.Param{
							{Name: "name", Type: "string"},
							{Name: "description", Type: "string"},
						},
					},
				},
			},
			"messages": {
				Description: "Manage messages",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/channels/{channelId}/messages",
						Description: "List messages in a channel",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					},
					"create": {
						Method:      "POST",
						Path:        "/channels/{channelId}/messages",
						Description: "Send a message",
						Body: []spec.Param{
							{Name: "content", Type: "string"},
							{Name: "title", Type: "string"},
						},
					},
				},
			},
			"users": {
				Description: "Manage users",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/users",
						Description: "List users",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	// Verify sync.go was generated with dependent sync content
	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	syncContent := string(syncGo)
	assert.Contains(t, syncContent, "syncDependentResource", "sync.go should contain dependent sync function")
	assert.Contains(t, syncContent, "dependentResourceDefs", "sync.go should contain dependent resource definitions")
	assert.Contains(t, syncContent, `"messages"`, "sync.go should reference messages as a dependent resource")
	assert.Contains(t, syncContent, `"channels"`, "sync.go should reference channels as the parent")

	// --resources must filter the dependent fan-out the same way it filters
	// flat resources. The capture must happen before defaults expand the
	// slice, and the filter must flow through to syncDependentResources
	// where it gates each dependent.
	assert.Contains(t, syncContent, "parentFilter := append([]string(nil), resources...)",
		"sync.go should capture user --resources filter before default expansion")
	assert.Contains(t, syncContent, "effectiveLatestOnly, prune, parentFilter",
		"sync.go should pass the captured filter into syncDependentResources")
	assert.Contains(t, syncContent, "parentFilter []string",
		"syncDependentResources should accept a parent filter")
	assert.Contains(t, syncContent, "!allow[dep.ParentTable] && !allow[dep.Name]",
		"syncDependentResources should gate dependents on parent name or dep name")
	assert.Contains(t, syncContent, "resources = flatSyncResources(resources)",
		"sync should drop dependent names from the flat worker queue after preserving the parent/dependent filter")
	assert.Contains(t, syncContent, "describeFailedResources(errCount, failedResources)",
		"sync strict/all-failed errors should include the failed resource names")

	inlineTest := `package cli

import "testing"

func TestFlatSyncResourcesDropsDependentsAndNamesFailures(t *testing.T) {
	got := flatSyncResources([]string{"messages", "channels", "users"})
	want := []string{"channels", "users"}
	if len(got) != len(want) {
		t.Fatalf("flatSyncResources len = %d, want %d (%v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("flatSyncResources[%d] = %q, want %q (%v)", i, got[i], want[i], got)
		}
	}
	msg := describeFailedResources(2, []string{"messages", "channels"})
	if msg != "2 resource(s) failed to sync: channels, messages" {
		t.Fatalf("describeFailedResources = %q", msg)
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "cli", "sync_lane_c_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(inlineTest), 0o644))

	// The generated project should compile and the generated store tests
	// should pass — including TestUpsertBatch_SetsMessagesParentID, which
	// verifies dependent-resource sync fills the typed parent_id column
	// (issue #268).
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
	runGoCommand(t, outputDir, "test", "./internal/cli", "-run", "TestFlatSyncResourcesDropsDependentsAndNamesFailures", "-count=1")
	runGoCommand(t, outputDir, "test", "./internal/store")
}

func TestGenerateReservedWordResourceTableNamesCompileAndMigrate(t *testing.T) {
	t.Parallel()

	// A spec whose resource or response field snake_cases to a SQL
	// reserved word must still produce a CLI that builds and whose store
	// migration succeeds. The single fixture exercises three regression
	// classes in one compile cycle:
	//
	//   - "references" as a typed top-level resource: non-strict keyword.
	//     Surfaces as a Go compile failure if safeSQLName ever leaks into
	//     a Go-string context (backfillColumns slice, upgrade-path
	//     t.Fatalf format string).
	//   - "add" as a typed top-level resource: strict-reserved keyword.
	//     A typed CREATE TABLE for `add` is emitted into the migrations
	//     slice. SQLite rejects that unquoted with `near "add": syntax
	//     error`, so migrate() — called from every test in the generated
	//     store package — fails at parse time without quoting.
	//   - "from" as a response field on the shared type: strict-reserved
	//     keyword in column position. The columnNames helper feeds INSERT
	//     INTO and the CREATE TABLE column list; both fail at parse time
	//     unless the column identifier is quoted.
	//
	// Top-level resources are used deliberately. Sub-resources would emit
	// CREATE TABLE statements too, but the generated upsert_batch_test
	// has a NOT NULL constraint bug on FK columns that masks the keyword
	// regression with a different failure.
	mkField := func(name string) spec.TypeField {
		return spec.TypeField{Name: name, Type: "string"}
	}
	endpoints := func(path string) map[string]spec.Endpoint {
		return map[string]spec.Endpoint{
			"list": {
				Method:      "GET",
				Path:        path,
				Description: "List items",
				Response:    spec.ResponseDef{Type: "array", Item: "Item"},
				Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
			},
		}
	}
	apiSpec := &spec.APISpec{
		Name:    "docstore",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"DOCSTORE_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/docstore-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"documents":  {Description: "Documents", Endpoints: endpoints("/documents")},
			"references": {Description: "References", Endpoints: endpoints("/references")},
			"add":        {Description: "Add operations", Endpoints: endpoints("/add")},
		},
		Types: map[string]spec.TypeDef{
			"Item": {
				Fields: []spec.TypeField{
					mkField("id"),
					mkField("title"),
					mkField("body"),
					// `from` is a SQLite strict-reserved keyword,
					// exercising the column-identifier path through
					// columnNames / updateSet.
					mkField("from"),
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	store := string(storeSrc)

	// Cheap pre-check: the bug-shaped strings must appear in the emitted
	// SQL so the compile-and-migrate gates below have something to catch.
	// A previous iteration of this test left `add` without a typed column
	// set — gravity stayed below the typed-table threshold and no CREATE
	// TABLE for `add` was emitted, leaving the regression unreached.
	assert.Contains(t, store, `CREATE TABLE IF NOT EXISTS "add"`,
		"strict-reserved table name must emit a quoted CREATE TABLE")
	assert.Contains(t, store, `CREATE TABLE IF NOT EXISTS "references"`,
		"non-strict-reserved table name must emit a quoted CREATE TABLE")
	assert.Contains(t, store, `"from" TEXT`,
		"strict-reserved column identifier must be quoted in the CREATE TABLE column list")
	assert.Contains(t, store, `INSERT INTO "add"`,
		"strict-reserved table name must be quoted in the upsert INSERT")

	// The generated store.go must compile (no embedded "" leaking into a
	// Go-string context) and the per-table migration must run cleanly —
	// the SQLite parse failure surfaces inside the store tests' migrate()
	// call.
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
	runGoCommand(t, outputDir, "test", "./internal/store")
}

func TestGenerateReservedStoreTableCollisionUsesGenericStore(t *testing.T) {
	t.Parallel()

	resource := func(path, item string) spec.Resource {
		return spec.Resource{
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:      "GET",
					Path:        path,
					Description: "List items",
					Response:    spec.ResponseDef{Type: "array", Item: item},
				},
			},
		}
	}
	fields := []spec.TypeField{
		{Name: "id", Type: "string"},
		{Name: "name", Type: "string"},
		{Name: "notes", Type: "string"},
		{Name: "created_at", Type: "string", Format: "date-time"},
	}
	apiSpec := &spec.APISpec{
		Name:    "CollisionAPI",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/store-collision-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"resources":                     resource("/resources", "Resource"),
			"sync_state":                    resource("/sync-state", "SyncState"),
			"bookings":                      resource("/bookings", "Booking"),
			"Reports":                       resource("/reports", "Report"),
			"reportData":                    resource("/report-data", "ReportData"),
			"reportdata":                    resource("/reportdata", "Reportdata"),
			"idx_resources_type":            resource("/indexed-resources", "IndexedResource"),
			"search_learnings":              resource("/search-learnings", "SearchLearning"),
			"collision_a_p_i_stream_frames": resource("/stream-frames", "StreamFrame"),
		},
		Types: map[string]spec.TypeDef{
			"Resource":        {Fields: fields},
			"SyncState":       {Fields: fields},
			"Booking":         {Fields: fields},
			"Report":          {Fields: fields},
			"ReportData":      {Fields: fields},
			"Reportdata":      {Fields: fields},
			"IndexedResource": {Fields: fields},
			"SearchLearning":  {Fields: fields},
			"StreamFrame":     {Fields: fields},
		},
	}
	apiSpec.Learn.Disabled = true
	resources := apiSpec.Resources["resources"]
	resourcesList := resources.Endpoints["list"]
	resourcesList.Path = "/accounts/{accountId}/resources"
	resourcesList.Params = []spec.Param{{Name: "accountId", Type: "string", Required: true, Positional: true}}
	resources.Endpoints["list"] = resourcesList
	apiSpec.Resources["resources"] = resources
	syncStateResource := apiSpec.Resources["sync_state"]
	syncStateList := syncStateResource.Endpoints["list"]
	syncStateList.Path = "/accounts/{accountId}/sync-state"
	syncStateList.Params = []spec.Param{{Name: "accountId", Type: "string", Required: true, Positional: true}}
	syncStateResource.Endpoints["list"] = syncStateList
	apiSpec.Resources["sync_state"] = syncStateResource

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true, MCP: true}
	gen.profile = &profiler.APIProfile{
		SyncableResources: []profiler.SyncableResource{
			{Name: "idx_resources_type", Path: "/indexed-resources", Method: "GET", ReconcileMode: "flat", TenantScopeColumn: "account_id"},
		},
		DependentSyncResources: []profiler.DependentResource{
			{Name: "resources", ParentResource: "accounts", ParentIDParam: "accountId", Path: "/accounts/{accountId}/resources", Method: "GET", ReconcileMode: "per_parent"},
			{Name: "sync_state", ParentResource: "accounts", ParentIDParam: "accountId", Path: "/accounts/{accountId}/sync-state", Method: "GET", ReconcileMode: "per_parent"},
		},
	}
	require.NoError(t, gen.Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	store := string(storeSrc)
	assert.NotContains(t, store, `CREATE TRIGGER IF NOT EXISTS "resources_ai"`)
	assert.NotContains(t, store, "func (s *Store) upsertResourcesTx(")
	assert.NotContains(t, store, "func (s *Store) SearchResources(")
	assert.NotContains(t, store, "func (s *Store) upsertSearchLearningsTx(",
		"learn table names must stay reserved while learn is disabled")
	assert.NotContains(t, store, "func (s *Store) upsertCollisionAPIStreamFramesTx(",
		"stream table names must stay reserved while streaming is disabled")
	assert.Regexp(t, `"resources":\s*\{\s*"parent_id"`, store)
	assert.NotContains(t, store, `CREATE TABLE IF NOT EXISTS "resources" (
		id TEXT PRIMARY KEY,
		data TEXT NOT NULL,
		synced_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		parent_id TEXT`, "dependent-resource enrichment must not restore the reserved domain table")

	syncSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	syncContent := string(syncSrc)
	assert.Contains(t, syncContent, `seenIDs, reconcileTypedTable(resource), store.CascadeJunctionsFor(resource),`,
		"flat reconcile must resolve its typed deletion target from the generated schema")
	assert.Contains(t, syncContent, `seenIDs, reconcileTypedTable(dep.Name), store.CascadeJunctionsFor(dep.Name),`,
		"dependent reconcile must resolve its typed deletion target from the generated schema")

	runtimeTest := `package store

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestReservedResourceNameDoesNotBreakStoreWrites(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer s.Close()

	resourceA := json.RawMessage(` + "`" + `{"id":"resource-1","parent_id":"account-1","name":"Meeting room","notes":"Quiet floor"}` + "`" + `)
	resourceB := json.RawMessage(` + "`" + `{"id":"resource-1","parent_id":"account-2","name":"Meeting room","notes":"Window floor"}` + "`" + `)
	booking := json.RawMessage(` + "`" + `{"id":"booking-1","name":"Planning session","notes":"Meeting room"}` + "`" + `)
	indexed := json.RawMessage(` + "`" + `{"id":"indexed-1","name":"Indexed room","notes":"Meeting room"}` + "`" + `)
	learning := json.RawMessage(` + "`" + `{"id":"learning-1","name":"Learned room","notes":"Meeting room"}` + "`" + `)
	frame := json.RawMessage(` + "`" + `{"id":"frame-1","name":"Streamed room","notes":"Meeting room"}` + "`" + `)
	if stored, failed, err := s.UpsertBatch("resources", []json.RawMessage{resourceA, resourceB}); err != nil {
		t.Fatalf("upsert resources: %v", err)
	} else if stored != 2 || failed != 0 {
		t.Fatalf("upsert resources stored=%d failed=%d, want 2,0", stored, failed)
	}
	if stored, failed, err := s.UpsertBatch("bookings", []json.RawMessage{booking}); err != nil {
		t.Fatalf("upsert bookings: %v", err)
	} else if stored != 1 || failed != 0 {
		t.Fatalf("upsert bookings stored=%d failed=%d, want 1,0", stored, failed)
	}
	if stored, failed, err := s.UpsertBatch("idx_resources_type", []json.RawMessage{indexed}); err != nil {
		t.Fatalf("upsert indexed resources: %v", err)
	} else if stored != 1 || failed != 0 {
		t.Fatalf("upsert indexed resources stored=%d failed=%d, want 1,0", stored, failed)
	}
	if stored, failed, err := s.UpsertBatch("search_learnings", []json.RawMessage{learning}); err != nil {
		t.Fatalf("upsert search learnings: %v", err)
	} else if stored != 1 || failed != 0 {
		t.Fatalf("upsert search learnings stored=%d failed=%d, want 1,0", stored, failed)
	}
	if stored, failed, err := s.UpsertBatch("collision_a_p_i_stream_frames", []json.RawMessage{frame}); err != nil {
		t.Fatalf("upsert stream frames: %v", err)
	} else if stored != 1 || failed != 0 {
		t.Fatalf("upsert stream frames stored=%d failed=%d, want 1,0", stored, failed)
	}

	wantRows := map[string]int{
		"resources": 2, "bookings": 1, "idx_resources_type": 1,
		"search_learnings": 1, "collision_a_p_i_stream_frames": 1,
	}
	resourceTypes := []string{
		"resources", "bookings", "idx_resources_type",
		"search_learnings", "collision_a_p_i_stream_frames",
	}
	for _, resourceType := range resourceTypes {
		rows, err := s.List(resourceType, 10)
		if err != nil {
			t.Fatalf("list %s: %v", resourceType, err)
		}
		if len(rows) != wantRows[resourceType] {
			t.Fatalf("list %s returned %d rows, want %d", resourceType, len(rows), wantRows[resourceType])
		}
	}

	for _, resourceType := range resourceTypes {
		hits, err := s.Search("Meeting room", 10, resourceType)
		if err != nil {
			t.Fatalf("search %s: %v", resourceType, err)
		}
		if len(hits) != wantRows[resourceType] {
			t.Fatalf("search %s returned %d rows, want %d", resourceType, len(hits), wantRows[resourceType])
		}
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "store", "reserved_table_collision_test.go"), []byte(runtimeTest), 0o644))

	reconcileRuntimeTest := `package cli

import "testing"

func TestReservedReconcileUsesGenericOnlyStorage(t *testing.T) {
	for _, resource := range []string{"resources", "idx_resources_type", "search_learnings", "collision_a_p_i_stream_frames"} {
		if got := reconcileTypedTable(resource); got != "" {
			t.Fatalf("reconcileTypedTable(%q) = %q, want empty generic-only target", resource, got)
		}
	}
	if got := reconcileTypedTable("bookings"); got != "bookings" {
		t.Fatalf("reconcileTypedTable(bookings) = %q, want bookings", got)
	}
	if got := reconcileTypedTable("reports"); got != "reports" {
		t.Fatalf("reconcileTypedTable(reports) = %q, want reports", got)
	}
	if got := reconcileTypedTable("reportdata"); got != "" {
		t.Fatalf("reconcileTypedTable(reportdata) = %q, want empty ambiguous target", got)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "reserved_reconcile_collision_test.go"), []byte(reconcileRuntimeTest), 0o644))

	requireGeneratedCompiles(t, outputDir)
	runGoCommandRequired(t, outputDir, "test", "./internal/store", "-run", "TestReservedResourceNameDoesNotBreakStoreWrites", "-count=1")
	runGoCommandRequired(t, outputDir, "test", "./internal/cli", "-run", "TestReservedReconcileUsesGenericOnlyStorage", "-count=1")
}

func TestSchemaWithDependentParentsPreservesFrameworkSyncState(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("dependent-framework-schema")
	apiSpec.Resources = map[string]spec.Resource{
		"sync_state": {
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:   "GET",
					Path:     "/accounts/{accountId}/resources",
					Response: spec.ResponseDef{Type: "array"},
				},
			},
		},
	}
	gen := New(apiSpec, t.TempDir())
	gen.profile = &profiler.APIProfile{
		DependentSyncResources: []profiler.DependentResource{{Name: "sync_state"}},
	}

	schema := gen.schemaWithDependentParents()
	require.Len(t, schema, 2, "domain and framework sync_state definitions must remain distinct")
	domainSyncState := schema[0]
	assert.Equal(t, "sync_state", domainSyncState.Name)
	assert.Equal(t, baseTableColumns, domainSyncState.Columns,
		"colliding dependent API resource must remain generic-only after parent enrichment")
	assert.Equal(t, "parent_id", domainSyncState.ParentKeyColumn,
		"generic dependent resource must retain its parent identity mapping")

	frameworkSyncState := schema[1]
	assert.Equal(t, "sync_state", frameworkSyncState.Name)
	assert.Equal(t, []ColumnDef{
		{Name: "resource_type", Type: "TEXT", PrimaryKey: true},
		{Name: "last_cursor", Type: "TEXT"},
		{Name: "last_synced_at", Type: "DATETIME"},
		{Name: "total_count", Type: "INTEGER DEFAULT 0"},
	}, frameworkSyncState.Columns, "framework sync_state must keep its cursor/state schema")
	assert.Empty(t, frameworkSyncState.ParentKeyColumn,
		"framework sync_state must not be enriched as a dependent API table")
}

func TestGeneratedSyncTreatsAccessDeniedAsWarning(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "metasync",
		Version: "0.1.0",
		BaseURL: "https://graph.example.com",
		Auth: spec.AuthConfig{
			Type:    "bearer_token",
			Header:  "Authorization",
			EnvVars: []string{"METASYNC_TOKEN"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/metasync-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"accounts": {
				Description: "Manage accounts",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/me/adaccounts",
						Description: "List accounts",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					},
				},
			},
			"targeting": {
				Description: "Manage targeting",
				Endpoints: map[string]spec.Endpoint{
					"search": {
						Method:      "GET",
						Path:        "/search",
						Description: "Search targeting",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	syncContent := string(syncGo)

	// Sync emits the structured warn event and routes to the warn-aware exit branch.
	assert.Contains(t, syncContent, `Warn             error`)
	// The access-denied warning is marshaled via syncWarningJSON (escaping the
	// embedded upstream error body) rather than raw fmt.Fprintf interpolation.
	assert.Contains(t, syncContent, `syncWarningJSON(resource, "", w.Status, w.Reason, w.Message)`)
	assert.Contains(t, syncContent, `{"event":"sync_summary"`)
	assert.Contains(t, syncContent, `Sync complete: %d records across %d resources (%d warned, %.1fs)`)
	assert.Contains(t, syncContent, `successCount == 0`)
	assert.Contains(t, syncContent, `skipped due to insufficient access`)
	assert.Contains(t, syncContent, `return nil`)
	// The classifier moved to helpers.go; sync.go must call into it, not redefine it.
	assert.Contains(t, syncContent, `isSyncAccessWarning(err)`)
	assert.NotContains(t, syncContent, `func isSyncAccessWarning`)
	assert.NotContains(t, syncContent, `func looksLikeSyncAccessDenial`)
	// AGENTS.md: do not hardcode one API into reusable machine artifacts. The
	// pre-fix patch leaked Meta-specific brand names into every printed CLI;
	// guard against regression.
	assert.NotContains(t, syncContent, `"workplace"`)

	helpersGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
	require.NoError(t, err)
	helpersContent := string(helpersGo)
	assert.Contains(t, helpersContent, `func isSyncAccessWarning(err error) (*accessWarning, bool)`)
	assert.Contains(t, helpersContent, `func looksLikeAccessDenial(body string) bool`)
	assert.Contains(t, helpersContent, `*client.APIError`)
	assert.Contains(t, helpersContent, `errors.As`)
	assert.NotContains(t, helpersContent, `"workplace"`)

	// Build to catch template-syntax / import errors that substring assertions miss.
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")

	// Inject a behavioral test that exercises isSyncAccessWarning against real
	// *client.APIError values plus the false-positive vectors flagged in code
	// review (path containing "auth", body "validation failed: token required",
	// "insufficient_funds", HTTP 500). This catches regressions where the helper
	// gets stubbed to "return nil, true" or its negative cases stop holding.
	behaviorTest := `package cli

import (
	"errors"
	"fmt"
	"testing"

	"metasync-pp-cli/internal/client"
)

func TestIsSyncAccessWarningClassification(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantOK     bool
		wantStatus int
		wantReason string
	}{
		{"nil error", nil, false, 0, ""},
		{"403 forbidden", &client.APIError{Method: "GET", Path: "/me/ads", StatusCode: 403, Body: "forbidden: missing scope"}, true, 403, "forbidden"},
		{"400 with insufficient scope", &client.APIError{Method: "GET", Path: "/search", StatusCode: 400, Body: "(#27) insufficient scope to call this method"}, true, 400, "insufficient_access"},
		{"400 with permission denied", &client.APIError{Method: "GET", Path: "/foo", StatusCode: 400, Body: "permission denied for resource"}, true, 400, "insufficient_access"},
		{"400 with unauthorized", &client.APIError{Method: "GET", Path: "/foo", StatusCode: 400, Body: "unauthorized"}, true, 400, "insufficient_access"},
		// Negative cases — these MUST NOT classify as access warnings.
		{"401 token expired (whole-CLI re-auth, not per-resource ACL)", &client.APIError{Method: "GET", Path: "/foo", StatusCode: 401, Body: "token expired"}, false, 0, ""},
		{"500 server error", &client.APIError{Method: "GET", Path: "/foo", StatusCode: 500, Body: "internal error"}, false, 0, ""},
		{"400 validation: missing token field", &client.APIError{Method: "GET", Path: "/foo", StatusCode: 400, Body: "validation failed: token field is required"}, false, 0, ""},
		{"400 billing: insufficient_funds", &client.APIError{Method: "POST", Path: "/charges", StatusCode: 400, Body: "{\"error\":\"insufficient_funds\"}"}, false, 0, ""},
		{"400 with pagination_token in body", &client.APIError{Method: "GET", Path: "/foo", StatusCode: 400, Body: "invalid pagination_token: malformed cursor"}, false, 0, ""},
		{"400 path /authors with no body keyword", &client.APIError{Method: "GET", Path: "/authors/123", StatusCode: 400, Body: "id not found"}, false, 0, ""},
		{"plain Go error", errors.New("connection refused"), false, 0, ""},
		{"wrapped 403 still detected via errors.As", fmt.Errorf("fetching foo: %w", &client.APIError{Method: "GET", Path: "/foo", StatusCode: 403, Body: "forbidden"}), true, 403, "forbidden"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, ok := isSyncAccessWarning(tc.err)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (err=%v)", ok, tc.wantOK, tc.err)
			}
			if !ok {
				return
			}
			if w.Status != tc.wantStatus {
				t.Errorf("status = %d, want %d", w.Status, tc.wantStatus)
			}
			if w.Reason != tc.wantReason {
				t.Errorf("reason = %q, want %q", w.Reason, tc.wantReason)
			}
		})
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "cli", "sync_classify_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(behaviorTest), 0o644))
	runGoCommand(t, outputDir, "test", "./internal/cli", "-run", "TestIsSyncAccessWarningClassification")
}

// TestGeneratedSyncMaxPagesAndStickyCursor verifies that the generated
// sync command (a) defaults --max-pages to 0 so normal runs are unlimited,
// with a bounded dogfood default only when the operator did not pass the flag,
// (b) emits a
// structured sync_warning with reason "max_pages_cap_hit" on BOTH the flat
// and dependent-resource code paths when the cap is reached, and (c) breaks
// the pagination loop with a "stuck_pagination" sync_warning when the API
// echoes a non-advancing next cursor across consecutive pages. The literal
// "%s" interpolation pattern matches the sync_anomaly emission elsewhere in
// sync.go.tmpl rather than %q Go-escaping; this test pins both the JSON
// event shapes and the flag default at the template-emission layer so
// future template churn cannot silently regress them.
func TestGeneratedSyncMaxPagesAndStickyCursor(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "pagedsync",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"PAGEDSYNC_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/pagedsync-pp-cli/config.toml",
		},
		// Parent + child resources so the generated sync.go includes
		// both syncResource (flat path) and syncDependentResource paths,
		// each of which must emit the new max_pages_cap_hit warning and
		// the stuck_pagination detector.
		Resources: map[string]spec.Resource{
			"channels": {
				Description: "Manage channels",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/channels",
						Description: "List channels",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					},
				},
			},
			"messages": {
				Description: "Manage messages",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/channels/{channelId}/messages",
						Description: "List messages in a channel",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	syncContent := string(syncGo)

	// (a) Default --max-pages is 0 (unlimited) for normal users. Dogfood
	// keeps a bounded default unless the operator explicitly passed the flag.
	assert.Contains(t, syncContent, `cmd.Flags().IntVar(&maxPages, "max-pages", 0,`,
		"sync.go must declare --max-pages with default 0")
	assert.Contains(t, syncContent, `if cliutil.IsDogfoodEnv() && !cmd.Flags().Changed("max-pages")`,
		"sync.go must bound dogfood syncs only when --max-pages was not explicitly set")
	assert.Contains(t, syncContent, `maxPages = 1`,
		"sync.go must keep a dogfood-only paginate-once cap")
	assert.NotContains(t, syncContent, `cmd.Flags().IntVar(&maxPages, "max-pages", 100,`,
		"sync.go must not retain the old finite 100-page default")
	assert.NotContains(t, syncContent, `cmd.Flags().IntVar(&maxPages, "max-pages", 10,`,
		"sync.go must not retain the old 10-page default")
	assert.Contains(t, syncContent, `const dogfoodMaxParentRows = 2`,
		"sync.go must bound dependent parent fan-out under dogfood")
	assert.Contains(t, syncContent, `parentRows = parentRows[:dogfoodMaxParentRows]`,
		"sync.go must curtail wide parent tables before dependent fan-out")
	assert.Contains(t, syncContent,
		`{"event":"sync_warning","resource":"%s","parent_table":"%s","reason":"dogfood_parent_rows_cap_hit"`,
		"sync.go must emit a structured warning when dogfood caps dependent parent rows")
	assert.Contains(t, syncContent,
		"dogfood capped parent sync to %d of %d %s parents",
		"sync.go must print a human-friendly warning when dogfood caps dependent parent rows")

	// (b1) Flat-path cap-hit emits structured sync_warning with reason
	// "max_pages_cap_hit". Use the literal %s embedded-quote shape — match
	// the emission in sync.go.tmpl line 374.
	assert.Contains(t, syncContent,
		`{"event":"sync_warning","resource":"%s","reason":"max_pages_cap_hit"`,
		"flat-path cap-hit must emit a structured sync_warning with reason max_pages_cap_hit")

	// (b2) Dependent-path cap-hit emits the same shape (with parent attached).
	// Pre-WU-2 the dependent-resource cap-hit branch was silent — verify
	// the new emission lands.
	assert.Contains(t, syncContent,
		`{"event":"sync_warning","resource":"%s","parent":"%s","reason":"max_pages_cap_hit"`,
		"dependent-resource cap-hit must emit a structured sync_warning with reason max_pages_cap_hit")

	// (b3) Issue #928: --latest-only pins maxPages=1 programmatically, so
	// the cap is hit on every paginated resource by user intent rather
	// than anomaly. Both cap-hit emit blocks must sit inside an
	// `if !latestOnly` guard, otherwise the warning flood masks real
	// sync_anomaly / sync_error events emitted by the same run.
	guardBefore := func(marker string) string {
		idx := strings.Index(syncContent, marker)
		require.NotEqualf(t, -1, idx, "marker %q must appear in generated sync.go", marker)
		return syncContent[max(0, idx-400):idx]
	}
	assert.Contains(t,
		guardBefore(`"resource":"%s","reason":"max_pages_cap_hit"`),
		"if !latestOnly {",
		"flat-path cap-hit emit must be guarded by `if !latestOnly` (issue #928)")
	assert.Contains(t,
		guardBefore(`"resource":"%s","parent":"%s","reason":"max_pages_cap_hit"`),
		"if !latestOnly {",
		"dependent-resource cap-hit emit must be guarded by `if !latestOnly` (issue #928)")

	// (b4) The cap-hit guard must consume an effective value derived from
	// both --latest-only AND --since. When --since is set, --latest-only is
	// already a no-op for the maxPages pin (block at sync.go.tmpl ~154),
	// and any cap hit reflects an explicit operator limit or the dogfood
	// safety limit, a real anomaly worth surfacing. Passing the raw
	// --latest-only flag value would
	// silently suppress legitimate warnings on the --latest-only --since
	// combined path. Pin the derivation and the callsites that consume it.
	assert.Contains(t, syncContent,
		`effectiveLatestOnly := latestOnly && since == ""`,
		"sync.go must derive effectiveLatestOnly so --since overrides re-enable cap-hit warnings (issue #928 Greptile follow-up)")
	assert.Contains(t, syncContent,
		"maxPages, effectiveLatestOnly",
		"syncResource call must pass effectiveLatestOnly, not the raw --latest-only flag (issue #928 Greptile follow-up)")
	assert.Contains(t, syncContent,
		"maxPages, effectiveLatestOnly, prune, parentFilter",
		"syncDependentResources call must pass effectiveLatestOnly, not the raw --latest-only flag (issue #928 Greptile follow-up)")
	assert.Contains(t, syncContent, "capExitHit := false",
		"syncResource must track whether the loop stopped because --max-pages was reached")
	assert.Contains(t, syncContent, "finalCursor := \"\"",
		"syncResource must choose the final saved cursor based on the exit reason")
	assert.Contains(t, syncContent, "finalCursor = capExitCursor",
		"syncResource must preserve the resume cursor on --max-pages cap exit")
	assert.Contains(t, syncContent, "truncatedByCap && capExitCursor != cursor",
		"syncResource must not preserve a self-referential cursor when the cap fires before sticky-cursor detection")

	// (c) Sticky-cursor detection on the flat path. The check must compare
	// against a tracked lastNextCursor and emit the structured warning when
	// the cursor doesn't advance.
	assert.Contains(t, syncContent, "lastNextCursor",
		"sync.go must track lastNextCursor for sticky-cursor detection")
	assert.Contains(t, syncContent, "nextCursor == lastNextCursor",
		"sync.go must compare nextCursor against lastNextCursor to detect stuck pagination")
	assert.Contains(t, syncContent,
		`{"event":"sync_warning","resource":"%s","reason":"stuck_pagination"`,
		"flat-path stuck-pagination must emit a structured sync_warning")

	// (c2) Dependent-path sticky-cursor emission. Includes parent context.
	assert.Contains(t, syncContent,
		`{"event":"sync_warning","resource":"%s","parent":"%s","reason":"stuck_pagination"`,
		"dependent-resource stuck-pagination must emit a structured sync_warning")
	assert.Contains(t, syncContent,
		`{"event":"sync_warning","resource":"%s","reason":"pagination_cursor_missing"`,
		"flat-path full-page-without-cursor must emit a structured sync_warning")
	assert.Contains(t, syncContent,
		`{"event":"sync_warning","resource":"%s","parent":"%s","reason":"pagination_cursor_missing"`,
		"dependent-resource full-page-without-cursor must emit a structured sync_warning")

	// AGENTS.md: emission must use the "%s" embedded-quote pattern, not
	// %q. A %q usage here would be a real bug — JSON shapes for resource
	// names containing quotes/backslashes would diverge across emission
	// sites. The plan (docs/plans/2026-04-30-001) calls this out explicitly.
	assert.NotContains(t, syncContent,
		`"reason":%q,"message"`,
		"sync_warning must use literal %s interpolation, not %q Go-escaping")

	behaviorTest := `package cli

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"` + naming.CLI(apiSpec.Name) + `/internal/store"
)

type resumeCursorClient struct {
	cursors []string
	stuck   bool
}

func (c *resumeCursorClient) Get(ctx context.Context, path string, params map[string]string) (json.RawMessage, error) {
	cursor := params["after"]
	c.cursors = append(c.cursors, cursor)

	nextByCursor := map[string]string{
		"":       "page-2",
		"page-2": "page-3",
		"page-3": "page-4",
		"page-4": "page-5",
	}
	next := nextByCursor[cursor]
	if c.stuck {
		next = cursor
	}
	page := cursor
	if page == "" {
		page = "page-1"
	}
	items := make([]map[string]string, 100)
	for i := range items {
		items[i] = map[string]string{"id": page + "-" + strconv.Itoa(i)}
	}
	return json.Marshal(map[string]any{
		"items":       items,
		"has_more":    next != "",
		"next_cursor": next,
	})
}

func (c *resumeCursorClient) RateLimit() float64 {
	return 0
}

type fullNoCursorClient struct {
	calls int
	explicitFinalPage bool
}

func (c *fullNoCursorClient) Get(ctx context.Context, path string, params map[string]string) (json.RawMessage, error) {
	c.calls++
	items := make([]map[string]string, 100)
	for i := range items {
		items[i] = map[string]string{"id": "item-" + strconv.Itoa(i)}
	}
	response := map[string]any{
		"items": items,
	}
	if c.explicitFinalPage {
		response["has_more"] = false
	}
	return json.Marshal(response)
}

func (c *fullNoCursorClient) RateLimit() float64 {
	return 0
}

func TestSyncResourceWarnsOnFullPageWithoutCursor(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()

	client := &fullNoCursorClient{}
	var events strings.Builder
	res := syncResource(context.Background(), client, db, "channels", "", false, 0, false, false, nil, &events)
	if res.Err != nil {
		t.Fatalf("syncResource error: %v", res.Err)
	}
	if client.calls != 1 {
		t.Fatalf("calls = %d, want 1", client.calls)
	}
	if !strings.Contains(events.String(), ` + "`" + `"reason":"pagination_cursor_missing"` + "`" + `) {
		t.Fatalf("sync events missing pagination_cursor_missing warning: %s", events.String())
	}
}

func TestSyncResourceDoesNotWarnOnExplicitFinalFullPage(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()

	client := &fullNoCursorClient{explicitFinalPage: true}
	var events strings.Builder
	res := syncResource(context.Background(), client, db, "channels", "", false, 0, false, false, nil, &events)
	if res.Err != nil {
		t.Fatalf("syncResource error: %v", res.Err)
	}
	if client.calls != 1 {
		t.Fatalf("calls = %d, want 1", client.calls)
	}
	if strings.Contains(events.String(), ` + "`" + `"reason":"pagination_cursor_missing"` + "`" + `) {
		t.Fatalf("sync events should not warn on explicit final full page: %s", events.String())
	}
}

func TestSyncResourcePreservesCursorOnMaxPagesCap(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()

	first := &resumeCursorClient{}
	res := syncResource(context.Background(), first, db, "channels", "", false, 2, false, false, nil, nil)
	if res.Err != nil {
		t.Fatalf("first syncResource error: %v", res.Err)
	}
	if got := strings.Join(first.cursors, ","); got != ",page-2" {
		t.Fatalf("first run cursors = %q, want %q", got, ",page-2")
	}
	cursor, _, _, err := db.GetSyncState("channels")
	if err != nil {
		t.Fatalf("get sync state after first run: %v", err)
	}
	if cursor != "page-3" {
		t.Fatalf("cursor after first capped run = %q, want page-3", cursor)
	}

	second := &resumeCursorClient{}
	res = syncResource(context.Background(), second, db, "channels", "", false, 2, false, false, nil, nil)
	if res.Err != nil {
		t.Fatalf("second syncResource error: %v", res.Err)
	}
	if got := strings.Join(second.cursors, ","); got != "page-3,page-4" {
		t.Fatalf("second run cursors = %q, want %q", got, "page-3,page-4")
	}
	cursor, _, _, err = db.GetSyncState("channels")
	if err != nil {
		t.Fatalf("get sync state after second run: %v", err)
	}
	if cursor != "page-5" {
		t.Fatalf("cursor after second capped run = %q, want page-5", cursor)
	}

	final := &resumeCursorClient{}
	res = syncResource(context.Background(), final, db, "channels", "", false, 0, false, false, nil, nil)
	if res.Err != nil {
		t.Fatalf("final syncResource error: %v", res.Err)
	}
	if got := strings.Join(final.cursors, ","); got != "page-5" {
		t.Fatalf("final run cursors = %q, want page-5", got)
	}
	cursor, _, _, err = db.GetSyncState("channels")
	if err != nil {
		t.Fatalf("get sync state after natural completion: %v", err)
	}
	if cursor != "" {
		t.Fatalf("cursor after natural completion = %q, want empty", cursor)
	}
}

func TestSyncResourceClearsCursorWhenCapEqualsFinalPage(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()

	if err := db.Upsert("channels", "existing", []byte(` + "`" + `{"id":"existing"}` + "`" + `)); err != nil {
		t.Fatalf("seed existing channel: %v", err)
	}
	if err := db.SaveSyncState("channels", "page-3", 200); err != nil {
		t.Fatalf("seed sync state: %v", err)
	}

	client := &resumeCursorClient{}
	res := syncResource(context.Background(), client, db, "channels", "", false, 3, false, false, nil, nil)
	if res.Err != nil {
		t.Fatalf("syncResource error: %v", res.Err)
	}
	if got := strings.Join(client.cursors, ","); got != "page-3,page-4,page-5" {
		t.Fatalf("run cursors = %q, want %q", got, "page-3,page-4,page-5")
	}
	cursor, _, _, err := db.GetSyncState("channels")
	if err != nil {
		t.Fatalf("get sync state after exact-boundary capped run: %v", err)
	}
	if cursor != "" {
		t.Fatalf("cursor after exact-boundary capped run = %q, want empty", cursor)
	}
}

func TestSyncResourceClearsSelfReferentialCursorOnMaxPagesCap(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()

	if err := db.Upsert("channels", "existing", []byte(` + "`" + `{"id":"existing"}` + "`" + `)); err != nil {
		t.Fatalf("seed existing channel: %v", err)
	}
	if err := db.SaveSyncState("channels", "stuck", 100); err != nil {
		t.Fatalf("seed sync state: %v", err)
	}

	client := &resumeCursorClient{stuck: true}
	res := syncResource(context.Background(), client, db, "channels", "", false, 1, false, false, nil, nil)
	if res.Err != nil {
		t.Fatalf("syncResource error: %v", res.Err)
	}
	if got := strings.Join(client.cursors, ","); got != "stuck" {
		t.Fatalf("run cursors = %q, want %q", got, "stuck")
	}
	cursor, _, _, err := db.GetSyncState("channels")
	if err != nil {
		t.Fatalf("get sync state after self-referential capped run: %v", err)
	}
	if cursor != "" {
		t.Fatalf("cursor after self-referential capped run = %q, want empty", cursor)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "sync_resume_cursor_test.go"), []byte(behaviorTest), 0o644))
	runGoCommand(t, outputDir, "test", "./internal/cli", "-run", "^TestSyncResource(WarnsOnFullPageWithoutCursor|DoesNotWarnOnExplicitFinalFullPage|PreservesCursorOnMaxPagesCap|ClearsCursorWhenCapEqualsFinalPage|ClearsSelfReferentialCursorOnMaxPagesCap)$")

	// Build the generated CLI to catch template-syntax / import errors that
	// substring assertions miss.
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

// assertVerifyEnvConcurrencyPin pins the verify-mode worker-pool override
// in generated sync.go: cliutil import present, IsVerifyEnv() guard pins
// concurrency to 1, and the guard sits after the default-resolution block.
// Ordering is not load-bearing for correctness today (the default block's
// `if concurrency < 1 { concurrency = 4 }` is a no-op when concurrency is
// already 1), but pinning it as a defensive guard prevents future template
// churn from drifting the placement and obscuring the worker-pool comment
// block this override controls.
func assertVerifyEnvConcurrencyPin(t *testing.T, syncContent, cliutilImportPath, label string) {
	t.Helper()
	assert.Contains(t, syncContent, `"`+cliutilImportPath+`"`,
		label+": sync.go must import internal/cliutil to call IsVerifyEnv")
	assert.Contains(t, syncContent, "if cliutil.IsVerifyEnv() {",
		label+": sync.go must consult cliutil.IsVerifyEnv() before starting the worker pool")
	assert.Regexp(t,
		`if cliutil\.IsVerifyEnv\(\) \{\s*concurrency = 1\s*\}`,
		syncContent,
		label+": verify-env block must pin concurrency to 1")

	defaultIdx := strings.Index(syncContent, "concurrency = 4")
	verifyIdx := strings.Index(syncContent, "cliutil.IsVerifyEnv()")
	require.NotEqual(t, -1, defaultIdx, label+": default-resolution block must be present")
	require.NotEqual(t, -1, verifyIdx, label+": verify-env block must be present")
	assert.Less(t, defaultIdx, verifyIdx,
		label+": verify-env override must sit after the default-resolution block (as shipped)")
}

func assertSyncDefaultConcurrency(t *testing.T, syncContent string, want int, label string) {
	t.Helper()
	assert.Contains(t, syncContent,
		fmt.Sprintf(`cmd.Flags().IntVar(&concurrency, "concurrency", %d, "Number of parallel sync workers")`, want),
		label+": --concurrency flag default must match spec rate class")
	assert.Regexp(t,
		fmt.Sprintf(`if concurrency < 1 \{\s*concurrency = %d\s*\}`, want),
		syncContent,
		label+": invalid concurrency fallback must match spec rate class")
}

// TestGeneratedSyncForcesSingleWorkerUnderVerifyEnv pins the verify-mode
// override in the REST sync template. Without it, the worker pool races on
// SQLite writes once network latency disappears, tripping SQLITE_BUSY
// despite _busy_timeout — which fails validate-narrative --full-examples
// for any quickstart or recipe that exercises sync.
func TestGeneratedSyncForcesSingleWorkerUnderVerifyEnv(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "verifysync",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"VERIFYSYNC_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/verifysync-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"channels": {
				Description: "Manage channels",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/channels",
						Description: "List channels",
						Response:    spec.ResponseDef{Type: "array"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)

	assertVerifyEnvConcurrencyPin(t, string(syncGo), naming.CLI(apiSpec.Name)+"/internal/cliutil", "REST sync.go")

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

// TestGeneratedGraphQLSyncEventsUseJSONSafeHelpers pins #2675: the GraphQL
// sync template must share REST's syncWarningJSON/syncErrorJSON event helpers.
// The old GraphQL path escaped only quotes with strings.ReplaceAll, so a
// message containing a quote plus newline corrupted the NDJSON stream.
func TestGeneratedGraphQLSyncEventsUseJSONSafeHelpers(t *testing.T) {
	t.Parallel()

	gqlSpec, err := graphql.ParseSDL(filepath.Join("..", "..", "testdata", "graphql", "test.graphql"))
	require.NoError(t, err)

	outputDir := filepath.Join(t.TempDir(), naming.CLI(gqlSpec.Name))
	gen := New(gqlSpec, outputDir)
	require.NoError(t, gen.Generate())

	helpersSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
	require.NoError(t, err)
	assert.Contains(t, string(helpersSrc), "func syncWarningJSON(",
		"GraphQL CLI helpers.go must define syncWarningJSON")
	assert.Contains(t, string(helpersSrc), "func syncErrorJSON(",
		"GraphQL CLI helpers.go must define syncErrorJSON")

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	assert.Contains(t, string(syncGo), `syncWarningJSON(resource, "", w.Status, w.Reason, w.Message)`,
		"GraphQL sync_warning events must route through syncWarningJSON")
	assert.Contains(t, string(syncGo), `syncErrorJSON(resource, "", err)`,
		"GraphQL sync_error events must route through syncErrorJSON")
	assert.NotContains(t, string(syncGo), `ReplaceAll(w.Message`,
		"GraphQL sync.go must not quote-only-escape warning messages")
	assert.NotContains(t, string(syncGo), `ReplaceAll(err.Error()`,
		"GraphQL sync.go must not quote-only-escape error messages")

	behaviorTest := `package cli

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestGraphQLSyncEventsRoundTripJSONUnsafeMessages(t *testing.T) {
	warningLine := syncWarningJSON("issues", "", 403, "forbidden", "denied \"scope\"\ntry again")
	errorLine := syncErrorJSON("issues", "", errors.New("upstream \"failure\"\ntry again"))

	for name, line := range map[string]string{"warning": warningLine, "error": errorLine} {
		if strings.Contains(line, "\n") {
			t.Fatalf("%s event contains a raw newline: %q", name, line)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(line), &payload); err != nil {
			t.Fatalf("%s event is invalid JSON: %v; line=%q", name, err, line)
		}
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "graphql_sync_json_events_test.go"), []byte(behaviorTest), 0o644))
	runGoCommand(t, outputDir, "test", "./internal/cli", "-run", "^TestGraphQLSyncEventsRoundTripJSONUnsafeMessages$")
}

// TestGeneratedGraphQLSyncForcesSingleWorkerUnderVerifyEnv pins the same
// override in the GraphQL sync template. graphql_sync.go.tmpl drives
// sync.go when isGraphQLSpec selects it; the race-on-SQLite problem under
// PRINTING_PRESS_VERIFY=1 applies the same way.
func TestGeneratedGraphQLSyncForcesSingleWorkerUnderVerifyEnv(t *testing.T) {
	t.Parallel()

	gqlSpec, err := graphql.ParseSDL(filepath.Join("..", "..", "testdata", "graphql", "test.graphql"))
	require.NoError(t, err)

	outputDir := filepath.Join(t.TempDir(), naming.CLI(gqlSpec.Name))
	gen := New(gqlSpec, outputDir)
	require.NoError(t, gen.Generate())

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)

	assertVerifyEnvConcurrencyPin(t, string(syncGo), naming.CLI(gqlSpec.Name)+"/internal/cliutil", "GraphQL sync.go")
	assert.Contains(t, string(syncGo), "sinceTS = ts.UTC().Format(time.RFC3339)",
		"GraphQL sync --since must normalize duration-derived timestamps to UTC before query filters consume them")
	assert.Contains(t, string(syncGo), `cmd.Flags().IntVar(&maxPages, "max-pages", 0,`,
		"GraphQL sync.go must declare --max-pages with default 0")
	assert.Contains(t, string(syncGo), `if cliutil.IsDogfoodEnv() && !cmd.Flags().Changed("max-pages")`,
		"GraphQL sync.go must bound dogfood syncs only when --max-pages was not explicitly set")
	assert.Contains(t, string(syncGo), `maxPages = 1`,
		"GraphQL sync.go dogfood cap must bound generated syncs to one page")
	assert.NotContains(t, string(syncGo), `cmd.Flags().IntVar(&maxPages, "max-pages", 10,`,
		"GraphQL sync.go must not retain the old 10-page default")
	assert.Contains(t, string(syncGo), "attemptComplete := false",
		"GraphQL sync.go must distinguish a proven natural end from a capped walk")
	assert.Contains(t, string(syncGo), "db.SaveSyncProgressInScope(resource, scopeKey, progressCursor, totalCount)",
		"GraphQL sync.go must preserve resumable progress without advancing the completion watermark")
	assert.Contains(t, string(syncGo), "conn.PageInfo.HasNextPage && conn.PageInfo.EndCursor != \"\" && conn.PageInfo.EndCursor != cursor",
		"GraphQL sync.go must only preserve a cap-exit cursor when another page exists")

	behaviorTest := `package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"` + naming.CLI(gqlSpec.Name) + `/internal/client"
	"` + naming.CLI(gqlSpec.Name) + `/internal/config"
	"` + naming.CLI(gqlSpec.Name) + `/internal/store"
)

type gqlResumeHandler struct {
	cursors []string
	stuck   bool
	failPage bool
}

func (h *gqlResumeHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Variables map[string]any ` + "`json:\"variables\"`" + `
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	cursor, _ := req.Variables["after"].(string)
	h.cursors = append(h.cursors, cursor)

	nextByCursor := map[string]string{
		"":       "page-2",
		"page-2": "page-3",
		"page-3": "page-4",
		"page-4": "page-5",
	}
	next := nextByCursor[cursor]
	if h.stuck {
		next = cursor
	}
	page := cursor
	if page == "" {
		page = "page-1"
	}
	endCursor := next
	if endCursor == "" {
		endCursor = page + "-end"
	}
	nodes := make([]map[string]string, 50)
	for i := range nodes {
		nodes[i] = map[string]string{
			"id":    page + "-" + strconv.Itoa(i),
			"title": page + " issue " + strconv.Itoa(i),
		}
	}
	if h.failPage && cursor == "page-2" {
		delete(nodes[0], "id")
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": map[string]any{
			"issues": map[string]any{
				"nodes": nodes,
				"pageInfo": map[string]any{
					"hasNextPage": next != "",
					"endCursor":   endCursor,
				},
			},
		},
	})
}

func newGraphQLSyncClient(t *testing.T, h *gqlResumeHandler) (*client.Client, *store.Store, func()) {
	t.Helper()
	server := httptest.NewServer(h)
	db, err := store.Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	c := client.New(&config.Config{BaseURL: server.URL}, time.Second, 0)
	return c, db, func() {
		db.Close()
		server.Close()
	}
}

func TestGraphQLSyncResourcePreservesCursorOnMaxPagesCap(t *testing.T) {
	handler := &gqlResumeHandler{}
	c, db, cleanup := newGraphQLSyncClient(t, handler)
	defer cleanup()

	res := syncResource(context.Background(), c, db, "issues", "", false, 2, false)
	if res.Err != nil {
		t.Fatalf("first syncResource error: %v", res.Err)
	}
	if got := strings.Join(handler.cursors, ","); got != ",page-2" {
		t.Fatalf("first run cursors = %q, want %q", got, ",page-2")
	}
	cursor, _, _, err := db.GetSyncState("issues")
	if err != nil {
		t.Fatalf("get sync state after first run: %v", err)
	}
	if cursor != "page-3" {
		t.Fatalf("cursor after first capped run = %q, want page-3", cursor)
	}

	handler.cursors = nil
	res = syncResource(context.Background(), c, db, "issues", "", false, 2, false)
	if res.Err != nil {
		t.Fatalf("second syncResource error: %v", res.Err)
	}
	if got := strings.Join(handler.cursors, ","); got != "page-3,page-4" {
		t.Fatalf("second run cursors = %q, want %q", got, "page-3,page-4")
	}
	cursor, _, _, err = db.GetSyncState("issues")
	if err != nil {
		t.Fatalf("get sync state after second run: %v", err)
	}
	if cursor != "page-5" {
		t.Fatalf("cursor after second capped run = %q, want page-5", cursor)
	}
}

func TestGraphQLSyncResourceRetriesLossyPageBeforeCompletion(t *testing.T) {
	handler := &gqlResumeHandler{failPage: true}
	c, db, cleanup := newGraphQLSyncClient(t, handler)
	defer cleanup()
	watermark := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := db.SaveSyncStateAt("issues", "", 0, watermark); err != nil { t.Fatal(err) }
	res := syncResource(context.Background(), c, db, "issues", "", false, 0, false)
	if res.Err == nil || !res.IntegrityFailure { t.Fatalf("lossy page result = %+v", res) }
	cursor, gotTime, _, err := db.GetSyncState("issues")
	if err != nil || cursor != "page-2" || !gotTime.Equal(watermark) {
		t.Fatalf("failed checkpoint = %q, %s, %v", cursor, gotTime, err)
	}
	var complete int
	if err := db.DB().QueryRow("SELECT last_attempt_complete FROM sync_state WHERE resource_type = 'issues'").Scan(&complete); err != nil || complete != 0 {
		t.Fatalf("failed completion marker = %d, %v", complete, err)
	}
	handler.failPage = false
	handler.cursors = nil
	res = syncResource(context.Background(), c, db, "issues", "", false, 0, false)
	if res.Err != nil || res.Warn != nil { t.Fatalf("retry result = %+v", res) }
	if strings.Join(handler.cursors, ",") != "page-2,page-3,page-4,page-5" { t.Fatalf("retry skipped lost page: %v", handler.cursors) }
	if count, err := db.Count("issues"); err != nil || count != 250 { t.Fatalf("final count = %d, %v; want 250", count, err) }
	if err := db.DB().QueryRow("SELECT last_attempt_complete FROM sync_state WHERE resource_type = 'issues'").Scan(&complete); err != nil || complete != 1 {
		t.Fatalf("final completion marker = %d, %v", complete, err)
	}
}

func TestGraphQLSyncResourceClearsCursorWhenCapEqualsFinalPage(t *testing.T) {
	handler := &gqlResumeHandler{}
	c, db, cleanup := newGraphQLSyncClient(t, handler)
	defer cleanup()

	if err := db.SaveSyncState("issues", "page-3", 100); err != nil {
		t.Fatalf("seed sync state: %v", err)
	}
	res := syncResource(context.Background(), c, db, "issues", "", false, 3, false)
	if res.Err != nil {
		t.Fatalf("syncResource error: %v", res.Err)
	}
	if got := strings.Join(handler.cursors, ","); got != "page-3,page-4,page-5" {
		t.Fatalf("run cursors = %q, want %q", got, "page-3,page-4,page-5")
	}
	cursor, _, _, err := db.GetSyncState("issues")
	if err != nil {
		t.Fatalf("get sync state after exact-boundary capped run: %v", err)
	}
	if cursor != "" {
		t.Fatalf("cursor after exact-boundary capped run = %q, want empty", cursor)
	}
}

func TestGraphQLSyncResourcePreservesSelfReferentialCursorOnMaxPagesCap(t *testing.T) {
	handler := &gqlResumeHandler{stuck: true}
	c, db, cleanup := newGraphQLSyncClient(t, handler)
	defer cleanup()

	if err := db.SaveSyncState("issues", "stuck", 100); err != nil {
		t.Fatalf("seed sync state: %v", err)
	}
	_, watermark, _, err := db.GetSyncState("issues")
	if err != nil { t.Fatal(err) }
	res := syncResource(context.Background(), c, db, "issues", "", false, 1, false)
	if res.Err == nil || res.Warn != nil || res.Bounded || strings.Contains(res.Err.Error(), "insufficient access") {
		t.Fatalf("self-referential continuation must fail as unproven pagination: %+v", res)
	}
	if got := strings.Join(handler.cursors, ","); got != "stuck" {
		t.Fatalf("run cursors = %q, want %q", got, "stuck")
	}
	cursor, stamp, _, err := db.GetSyncState("issues")
	if err != nil {
		t.Fatalf("get sync state after self-referential capped run: %v", err)
	}
	if cursor != "stuck" {
		t.Fatalf("cursor after self-referential capped run = %q, want stuck", cursor)
	}
	var complete int
	if err := db.DB().QueryRow("SELECT last_attempt_complete FROM sync_state WHERE resource_type='issues'").Scan(&complete); err != nil { t.Fatal(err) }
	if complete != 0 || !stamp.Equal(watermark) {
		t.Fatalf("self-referential continuation changed readiness: complete=%d stamp=%s watermark=%s", complete, stamp, watermark)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "graphql_sync_resume_cursor_test.go"), []byte(behaviorTest), 0o644))
	runGoCommandRequired(t, outputDir, "test", "./internal/cli", "-run", "^TestGraphQLSyncResource(PreservesCursorOnMaxPagesCap|RetriesLossyPageBeforeCompletion|ClearsCursorWhenCapEqualsFinalPage|PreservesSelfReferentialCursorOnMaxPagesCap)$")
	requireGeneratedCompiles(t, outputDir)

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

func TestGeneratedGraphQLLatestOnlyChoosesNewestPage(t *testing.T) {
	t.Parallel()

	const sdl = `
type Query {
  issues(first: Int, after: String, last: Int, before: String, query: String): IssueConnection
}

type IssueConnection {
  nodes: [Issue]
  pageInfo: PageInfo
}

type PageInfo {
  hasNextPage: Boolean!
  endCursor: String
}

type Issue {
  id: ID!
  title: String!
  createdAt: String
}
`

	gqlSpec, err := graphql.ParseSDLBytes("latest-choice.graphql", []byte(sdl))
	require.NoError(t, err)

	outputDir := filepath.Join(t.TempDir(), naming.CLI(gqlSpec.Name))
	gen := New(gqlSpec, outputDir)
	require.NoError(t, gen.Generate())

	queriesGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "client", "queries.go"))
	require.NoError(t, err)
	require.Contains(t, string(queriesGo), "pageInfo { hasNextPage endCursor }")
	require.NotContains(t, string(queriesGo), "ListLatestQuery = `query($last: Int!, $query")

	behaviorTest := `package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"` + naming.CLI(gqlSpec.Name) + `/internal/client"
	"` + naming.CLI(gqlSpec.Name) + `/internal/config"
	"` + naming.CLI(gqlSpec.Name) + `/internal/store"
)

type gqlLatestChoiceHandler struct {
	forward              []map[string]any
	backward             []map[string]any
	after                []map[string]any
	omitBackwardPageInfo bool
	calls                []string
}

func (h *gqlLatestChoiceHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Variables map[string]any ` + "`json:\"variables\"`" + `
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	nodes := h.forward
	hasNextPage := true
	endCursor := "forward-end"
	includePageInfo := true
	if _, ok := req.Variables["last"]; ok {
		h.calls = append(h.calls, "last")
		nodes = h.backward
		endCursor = "latest-end"
		includePageInfo = !h.omitBackwardPageInfo
	} else if _, ok := req.Variables["after"]; ok {
		h.calls = append(h.calls, "after")
		nodes = h.after
		hasNextPage = false
		endCursor = ""
	} else {
		h.calls = append(h.calls, "first")
	}

	conn := map[string]any{
		"nodes": nodes,
	}
	if includePageInfo {
		conn["pageInfo"] = map[string]any{
			"hasNextPage": hasNextPage,
			"endCursor":   endCursor,
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": map[string]any{
			"issues": conn,
		},
	})
}

func runGraphQLLatestOnlyChoice(t *testing.T, forward, backward []map[string]any) (*gqlLatestChoiceHandler, *store.Store) {
	t.Helper()
	return runGraphQLLatestOnlyChoiceWithMaxPages(t, forward, backward, nil, 1, []string{"first", "last"})
}

func runGraphQLLatestOnlyChoiceWithMaxPages(t *testing.T, forward, backward, after []map[string]any, maxPages int, wantCalls []string) (*gqlLatestChoiceHandler, *store.Store) {
	t.Helper()
	handler := &gqlLatestChoiceHandler{forward: forward, backward: backward, after: after}
	return runGraphQLLatestOnlyChoiceWithHandler(t, handler, maxPages, wantCalls)
}

func runGraphQLLatestOnlyChoiceWithHandler(t *testing.T, handler *gqlLatestChoiceHandler, maxPages int, wantCalls []string) (*gqlLatestChoiceHandler, *store.Store) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	db, err := store.Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	c := client.New(&config.Config{BaseURL: server.URL}, time.Second, 0)
	res := syncResource(context.Background(), c, db, "issues", "", false, maxPages, true)
	if res.Err != nil {
		t.Fatalf("syncResource error: %v", res.Err)
	}
	if !reflect.DeepEqual(handler.calls, wantCalls) {
		t.Fatalf("query calls = %#v, want %#v", handler.calls, wantCalls)
	}
	return handler, db
}

func assertGraphQLLatestOnlyStored(t *testing.T, db *store.Store, wantID, rejectID string) {
	t.Helper()
	if _, err := db.Get("issues", wantID); err != nil {
		t.Fatalf("wanted issue %s to be stored: %v", wantID, err)
	}
	if _, err := db.Get("issues", rejectID); err == nil {
		t.Fatalf("issue %s should not have been stored", rejectID)
	} else if err != sql.ErrNoRows {
		t.Fatalf("checking rejected issue %s: %v", rejectID, err)
	}
}

func TestGraphQLLatestOnlyChoosesBackwardPageForOldestFirst(t *testing.T) {
	_, db := runGraphQLLatestOnlyChoice(t,
		[]map[string]any{
			{"id": "old-1", "title": "oldest first", "createdAt": "2021-08-02T00:00:00Z"},
			{"id": "old-2", "title": "oldest second", "createdAt": "2021-08-03T00:00:00Z"},
		},
		[]map[string]any{
			{"id": "new-1", "title": "newest page", "createdAt": "2026-06-01T00:00:00Z"},
			{"id": "new-2", "title": "newer page", "createdAt": "2026-06-02T00:00:00Z"},
		},
	)
	assertGraphQLLatestOnlyStored(t, db, "new-1", "old-1")
}

func TestGraphQLLatestOnlyKeepsForwardPageForNewestFirst(t *testing.T) {
	_, db := runGraphQLLatestOnlyChoice(t,
		[]map[string]any{
			{"id": "new-1", "title": "newest first", "createdAt": "2026-06-02T00:00:00Z"},
			{"id": "new-2", "title": "newest second", "createdAt": "2026-06-01T00:00:00Z"},
		},
		[]map[string]any{
			{"id": "old-1", "title": "oldest tail", "createdAt": "2021-08-02T00:00:00Z"},
			{"id": "old-2", "title": "oldest tail second", "createdAt": "2021-08-03T00:00:00Z"},
		},
	)
	assertGraphQLLatestOnlyStored(t, db, "new-1", "old-1")
}

func TestGraphQLLatestOnlyKeepsForwardPageWithoutTimestampEvidence(t *testing.T) {
	_, db := runGraphQLLatestOnlyChoice(t,
		[]map[string]any{
			{"id": "forward-1", "title": "forward page"},
			{"id": "forward-2", "title": "forward second"},
		},
		[]map[string]any{
			{"id": "backward-1", "title": "backward page"},
			{"id": "backward-2", "title": "backward second"},
		},
	)
	assertGraphQLLatestOnlyStored(t, db, "forward-1", "backward-1")
}

func TestGraphQLLatestOnlyIgnoresDateLikeNonTimestampFields(t *testing.T) {
	_, db := runGraphQLLatestOnlyChoice(t,
		[]map[string]any{
			{"id": "forward-1", "title": "newest first", "createdAt": "2026-06-02T00:00:00Z"},
		},
		[]map[string]any{
			{
				"id":         "backward-1",
				"title":      "2027-01-01",
				"lastUpdate": "2027-01-01T00:00:00Z",
				"candidate":  "2027-01-02",
				"uptime":     "2027-01-03T00:00:00Z",
				"runtime":    "2027-01-04T00:00:00Z",
			},
		},
	)
	assertGraphQLLatestOnlyStored(t, db, "forward-1", "backward-1")
}

func TestGraphQLLatestOnlyReadsNestedTimestampFields(t *testing.T) {
	_, db := runGraphQLLatestOnlyChoice(t,
		[]map[string]any{
			{"id": "old-1", "title": "oldest first", "createdAt": "2021-08-02T00:00:00Z"},
		},
		[]map[string]any{
			{"id": "new-1", "title": "newest nested", "meta": map[string]any{"updatedAt": "2026-06-02T00:00:00Z"}},
		},
	)
	assertGraphQLLatestOnlyStored(t, db, "new-1", "old-1")
}

func TestGraphQLLatestOnlyCanContinueAfterBackwardPageWins(t *testing.T) {
	handler := &gqlLatestChoiceHandler{
		forward: []map[string]any{
			{"id": "old-1", "title": "oldest first", "createdAt": "2021-08-02T00:00:00Z"},
		},
		backward: []map[string]any{
			{"id": "new-1", "title": "newest page", "createdAt": "2026-06-02T00:00:00Z"},
		},
		after: []map[string]any{
			{"id": "after-1", "title": "after latest", "createdAt": "2026-06-03T00:00:00Z"},
		},
		omitBackwardPageInfo: true,
	}
	_, db := runGraphQLLatestOnlyChoiceWithHandler(t, handler, 2, []string{"first", "last", "after"})
	assertGraphQLLatestOnlyStored(t, db, "new-1", "old-1")
	if _, err := db.Get("issues", "after-1"); err != nil {
		t.Fatalf("wanted issue after-1 to be stored after latest page pagination: %v", err)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "graphql_sync_latest_only_test.go"), []byte(behaviorTest), 0o644))
	selector := "^TestGraphQLLatestOnly(ChoosesBackwardPageForOldestFirst|KeepsForwardPageForNewestFirst|KeepsForwardPageWithoutTimestampEvidence|IgnoresDateLikeNonTimestampFields|ReadsNestedTimestampFields|CanContinueAfterBackwardPageWins)$"
	listCmd := exec.Command("go", "test", "-mod=mod", "./internal/cli", "-list", selector)
	listCmd.Dir = outputDir
	var listOut []byte
	err = withGoBuildCache(outputDir, func(cacheDir string) error {
		listCmd.Env = append(os.Environ(), "GOCACHE="+cacheDir)
		var runErr error
		listOut, runErr = listCmd.CombinedOutput()
		return runErr
	})
	require.NoError(t, err, string(listOut))
	for _, name := range []string{
		"TestGraphQLLatestOnlyChoosesBackwardPageForOldestFirst",
		"TestGraphQLLatestOnlyKeepsForwardPageForNewestFirst",
		"TestGraphQLLatestOnlyKeepsForwardPageWithoutTimestampEvidence",
		"TestGraphQLLatestOnlyIgnoresDateLikeNonTimestampFields",
		"TestGraphQLLatestOnlyReadsNestedTimestampFields",
		"TestGraphQLLatestOnlyCanContinueAfterBackwardPageWins",
	} {
		require.Contains(t, string(listOut), name)
	}
	runGoCommandRequired(t, outputDir, "test", "./internal/cli", "-run", selector)
	requireGeneratedCompiles(t, outputDir)
}

func TestGeneratedGraphQLSyncConcurrencyDefaultHonorsRateClass(t *testing.T) {
	t.Parallel()

	gqlSpec, err := graphql.ParseSDL(filepath.Join("..", "..", "testdata", "graphql", "test.graphql"))
	require.NoError(t, err)
	gqlSpec.RateClass = spec.RateClassMonthly

	outputDir := filepath.Join(t.TempDir(), naming.CLI(gqlSpec.Name))
	gen := New(gqlSpec, outputDir)
	require.NoError(t, gen.Generate())

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)

	assertSyncDefaultConcurrency(t, string(syncGo), 1, "GraphQL sync.go")
}

func TestGeneratedSyncAdvancesOffsetWhenHasMoreWithoutCursor(t *testing.T) {
	t.Parallel()

	offsetPaged := func(path string) spec.Endpoint {
		return spec.Endpoint{
			Method:      "GET",
			Path:        path,
			Description: "List records",
			Response:    spec.ResponseDef{Type: "array"},
			Pagination:  &spec.Pagination{Type: "offset", CursorParam: "offset", LimitParam: "limit", HasMoreField: "has_more"},
		}
	}
	apiSpec := &spec.APISpec{
		Name:    "offsetsync",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"OFFSETSYNC_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/offsetsync-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"accounts": {
				Description: "Accounts",
				Endpoints: map[string]spec.Endpoint{
					"list": offsetPaged("/accounts"),
				},
			},
			"transactions": {
				Description: "Transactions",
				Endpoints: map[string]spec.Endpoint{
					"list": offsetPaged("/accounts/{account_id}/transactions"),
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	syncContent := string(syncGo)

	assert.NotContains(t, syncContent, `if !hasMore || len(items) < pageSize.limit || nextCursor == ""`,
		"sync loops must not require an API-returned next cursor for offset pagination")
	assert.Contains(t, syncContent, `if !hasMore || shortPageEndsPagination(pageSize.cursorType, fetchedThisPage, pageSize.limit) {`,
		"sync loops must break only on real done signals before handling cursor advancement")
	assert.Contains(t, syncContent, `if pageSize.cursorParam != "" && pageSize.cursorType == "offset" {`,
		"offset pagination must advance the cursor client-side when has_more is true")
	assert.Contains(t, syncContent, `nextCursor = strconv.Itoa(currentOffset + pageSize.limit)`,
		"offset pagination must compute the next offset from the current cursor and limit")
	assert.GreaterOrEqual(t, strings.Count(syncContent, `currentOffset, _ := strconv.Atoi(cursor)`), 2,
		"offset advancement must be emitted in both flat and dependent-resource sync loops")

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

func TestGeneratedSyncAdvancesOffsetAfterFullPageWithoutHasMore(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "offsetnosignal",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/offsetnosignal-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"records": {
				Description: "Records",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/records",
						Description: "List records",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{Type: "offset", CursorParam: "offset", LimitParam: "limit"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	gen.profile = &profiler.APIProfile{
		Pagination: profiler.PaginationProfile{
			CursorParam:     "offset",
			CursorType:      "offset",
			PageSizeParam:   "limit",
			DefaultPageSize: 2,
			ItemsKey:        "items",
		},
		SyncableResources: []profiler.SyncableResource{
			{
				Name:                  "records",
				Path:                  "/records",
				Method:                "GET",
				SupportsPagination:    true,
				PaginationCursorParam: "offset",
				PaginationCursorType:  "offset",
				PaginationLimitParam:  "limit",
				PaginationPageSize:    2,
			},
		},
	}
	require.NoError(t, gen.Generate())

	behaviorTest := `package cli

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"` + naming.CLI(apiSpec.Name) + `/internal/store"
)

type offsetNoSignalSyncClient struct {
	responses []json.RawMessage
	params    []map[string]string
}

func (c *offsetNoSignalSyncClient) Get(ctx context.Context, path string, params map[string]string) (json.RawMessage, error) {
	_ = ctx
	copied := map[string]string{}
	for k, v := range params {
		copied[k] = v
	}
	c.params = append(c.params, copied)
	if len(c.responses) == 0 {
		return json.RawMessage(` + "`" + `{"items":[]}` + "`" + `), nil
	}
	next := c.responses[0]
	c.responses = c.responses[1:]
	return next, nil
}

func (c *offsetNoSignalSyncClient) RateLimit() float64 {
	return 0
}

func TestSyncResourceAdvancesOffsetAfterFullPageWithoutHasMore(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()

	client := &offsetNoSignalSyncClient{responses: []json.RawMessage{
		json.RawMessage(` + "`" + `{"items":[{"id":"one"},{"id":"two"}]}` + "`" + `),
		json.RawMessage(` + "`" + `{"items":[{"id":"three"}]}` + "`" + `),
	}}
	res := syncResource(context.Background(), client, db, "records", "", true, 0, false, false, nil, nil)
	if res.Err != nil {
		t.Fatalf("syncResource error: %v", res.Err)
	}
	if res.Count != 3 {
		t.Fatalf("synced count = %d, want 3", res.Count)
	}
	if len(client.params) != 2 {
		t.Fatalf("requests = %d, want 2", len(client.params))
	}
	if client.params[0]["limit"] != "2" {
		t.Fatalf("first request limit = %q, want 2", client.params[0]["limit"])
	}
	if _, ok := client.params[0]["offset"]; ok {
		t.Fatalf("first request should not include an offset cursor, got params=%#v", client.params[0])
	}
	if client.params[1]["offset"] != "2" {
		t.Fatalf("second request offset = %q, want 2", client.params[1]["offset"])
	}

	rows, err := db.List("records", 10)
	if err != nil {
		t.Fatalf("list records: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("stored rows = %d, want 3", len(rows))
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "sync_offset_no_signal_test.go"), []byte(behaviorTest), 0o644))

	runGoCommandRequired(t, outputDir, "mod", "tidy")
	runGoCommandRequired(t, outputDir, "test", "-run", "^TestSyncResourceAdvancesOffsetAfterFullPageWithoutHasMore$", "./internal/cli")
}

// TestGeneratedSyncGatesSinceParamPerResource pins the fix for issue #900:
// generators must only inject the incremental-cursor query parameter on
// resources whose list endpoint actually declares it. Resources that don't
// (e.g. Notion's /v1/users) get a one-shot resource_not_incremental warning
// instead of a blind ?since=... that the API rejects with 400.
func TestGeneratedSyncGatesSinceParamPerResource(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "gatedsync",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"GATEDSYNC_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/gatedsync-pp-cli/config.toml",
		},
		Types: map[string]spec.TypeDef{
			"Ticket": {
				Fields: []spec.TypeField{
					{Name: "id", Type: "integer"},
					{Name: "_info", Type: "object"},
				},
			},
		},
		Resources: map[string]spec.Resource{
			// Declares since — sync should pass it through.
			"events": {
				Description: "Event log",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/events",
						Description: "List events",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
						Params: []spec.Param{
							{Name: "since", Type: "string"},
						},
					},
				},
			},
			// OData-style APIs declare a conditions param instead of a
			// literal since param. When the response type documents a
			// timestamp field, sync should send a formatted conditions
			// expression through the same per-resource switch.
			"tickets": {
				Description: "Tickets",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/tickets",
						Description: "List tickets",
						Response:    spec.ResponseDef{Type: "array", Item: "Ticket"},
						Pagination:  &spec.Pagination{CursorParam: "page", LimitParam: "pageSize"},
						Params: []spec.Param{
							{Name: "conditions", Type: "string"},
						},
					},
				},
			},
			// No temporal-filter param — sync must skip the cursor and warn.
			"users": {
				Description: "User directory",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/users",
						Description: "List users",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					},
				},
			},
			// Dependent (parameterized child) path with no temporal-filter
			// param — exercises the second warning emission site in
			// syncDependentResource so parity assertions can verify both
			// code paths emit the same shape.
			"comments": {
				Description: "Comments per event",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/events/{event_id}/comments",
						Description: "List comments for an event",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	syncContent := string(syncGo)

	// Per-resource lookup replaces the blind global determineSinceParam().
	assert.NotContains(t, syncContent, "determineSinceParam()",
		"pre-fix helper that returned a blind global param name must be gone")
	assert.Contains(t, syncContent, "func syncResourceSinceParam(resource string) string",
		"per-resource helper must be emitted")

	sinceHelperStart := strings.Index(syncContent, "func syncResourceSinceParam(resource string) string")
	require.NotEqual(t, -1, sinceHelperStart, "sync.go must emit syncResourceSinceParam")
	sinceHelperBody := syncContent[sinceHelperStart:]
	if nextFunc := strings.Index(sinceHelperBody[1:], "\nfunc "); nextFunc != -1 {
		sinceHelperBody = sinceHelperBody[:nextFunc+1]
	}

	// events declares since → switch case present with the literal param name.
	assert.Contains(t, sinceHelperBody, `case "events":`,
		"events resource must appear in the per-resource switch")
	assert.Contains(t, sinceHelperBody, `return "since"`,
		"events resource must map to its declared param name")
	assert.Contains(t, sinceHelperBody, `case "tickets":`,
		"tickets resource must appear in the per-resource switch")
	assert.Contains(t, sinceHelperBody, `return "conditions"`,
		"tickets resource must map to the OData conditions param")

	sinceFormatHelperStart := strings.Index(syncContent, "func syncResourceSinceParamFormat(resource string) string")
	require.NotEqual(t, -1, sinceFormatHelperStart, "sync.go must emit syncResourceSinceParamFormat")
	sinceFormatHelperBody := syncContent[sinceFormatHelperStart:]
	if nextFunc := strings.Index(sinceFormatHelperBody[1:], "\nfunc "); nextFunc != -1 {
		sinceFormatHelperBody = sinceFormatHelperBody[:nextFunc+1]
	}
	assert.Contains(t, sinceFormatHelperBody, `case "tickets":`)
	assert.Contains(t, sinceFormatHelperBody, `return "odata-conditions:_info/lastUpdated"`)
	assert.Contains(t, syncContent, `fmt.Sprintf("%s > [%s]", field, value)`,
		"OData conditions format must wrap RFC3339 timestamps in the API's bracketed expression syntax")

	// users declares no since-like param → no case for it (falls through to "").
	assert.NotContains(t, sinceHelperBody, `case "users":`,
		"users resource has no since-like param and must not appear in the switch — empty result skips the cursor")

	// Pin the full warning JSON shape so future template churn can't silently
	// drop a key, rename the event, or break the agent-facing contract.
	const fullWarning = `{"event":"sync_warning","resource":"%s","reason":"resource_not_incremental","message":"endpoint has no usable incremental temporal filter; incremental sync has no effect for this resource"}`
	assert.Contains(t, syncContent, fullWarning,
		"warning event must preserve the full agent-facing JSON shape")
	// Both syncResource (flat) and syncDependentResource (parameterized child
	// paths) must emit the warning. Counting occurrences guards against one
	// site being deleted while a single assert.Contains still passes.
	assert.GreaterOrEqual(t, strings.Count(syncContent, fullWarning), 2,
		"warning must appear on both the flat and dependent-resource code paths")

	// Human-mode warning to stderr — silent-fallback guard for TTY users.
	assert.Contains(t, syncContent,
		`"  %s: incremental sync ignored (endpoint has no usable incremental temporal filter; falling back to full pagination)\n"`,
		"human-mode users must see a stderr warning when --since is dropped")

	// Zeroing the temporal-filter timestamp is what actually prevents the
	// blind ?since= from reaching the API. Pin both sites; without these
	// the warning emission alone is cosmetic.
	assert.Contains(t, syncContent, `effectiveSince = ""`,
		"flat path must zero effectiveSince after warning so no cursor leaks through")
	assert.Contains(t, syncContent, `depSinceTS = ""`,
		"dependent path must zero depSinceTS after warning so no cursor leaks through")

	// Build to catch template-syntax / import errors.
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

func TestGeneratedSyncDoesNotInjectFieldSelectorDefaults(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "fieldsync",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"FIELDSYNC_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/fieldsync-pp-cli/config.toml",
		},
		Types: map[string]spec.TypeDef{
			"Task": {Fields: []spec.TypeField{
				{Name: "gid", Type: "string"},
				{Name: "completed", Type: "bool"},
				{Name: "assignee", Type: "object"},
				{Name: "custom_fields", Type: "array"},
			}},
		},
		Resources: map[string]spec.Resource{
			"tasks": {
				Description: "Tasks",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/tasks",
						Description: "List tasks",
						Response:    spec.ResponseDef{Type: "array", Item: "Task"},
						Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
						Params: []spec.Param{{
							Name:                 "opt_fields",
							Type:                 "string",
							Purpose:              spec.ParamPurposeFieldSelector,
							FieldSelectorDefault: "gid,completed,assignee.gid,custom_fields.gid",
						}},
					},
				},
			},
			"users": {
				Description: "Users",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/users",
						Description: "List users",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	syncContent := string(syncGo)

	assert.NotContains(t, syncContent, "func syncResourceFieldSelector(resource string) (string, string)",
		"sync.go must not emit sync-time field-selector defaults")
	assert.NotContains(t, syncContent, "fieldSelectorKey",
		"sync.go must not inject a generated field-selector query param during sync")
	assert.NotContains(t, syncContent, `return "opt_fields", "gid,completed,assignee.gid,custom_fields.gid"`,
		"sync.go must not carry record-narrowing defaults into sync")
	assert.Contains(t, syncContent, "userParams.applyTo(resource, params, false)",
		"syncResource must still allow explicit user-supplied sync params")

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

func TestGeneratedSyncIgnoresCheckpointWhenStoreEmpty(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "emptystorecheckpoint",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"EMPTYSTORECHECKPOINT_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/emptystorecheckpoint-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"events": {
				Description: "Events",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/events",
						Description: "List events",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
						Params: []spec.Param{
							{Name: "updated_since", Type: "string"},
						},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, gen.Generate())

	inlineTest := `package cli

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"` + naming.CLI(apiSpec.Name) + `/internal/store"
)

type checkpointClient struct {
	params []map[string]string
}

func (c *checkpointClient) Get(ctx context.Context, path string, params map[string]string) (json.RawMessage, error) {
	copied := map[string]string{}
	for k, v := range params {
		copied[k] = v
	}
	c.params = append(c.params, copied)
	return json.RawMessage(` + "`" + `[{"id":"evt-1"}]` + "`" + `), nil
}

func (c *checkpointClient) RateLimit() float64 {
	return 0
}

func TestSyncResourceIgnoresCheckpointWhenStoreEmpty(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()

	if err := db.SaveSyncState("events", "stale-cursor", 10); err != nil {
		t.Fatalf("seed stale sync state: %v", err)
	}

	emptyClient := &checkpointClient{}
	res := syncResource(context.Background(), emptyClient, db, "events", "", false, 0, false, false, nil, nil)
	if res.Err != nil {
		t.Fatalf("empty-store syncResource error: %v", res.Err)
	}
	if got := emptyClient.params[0]["after"]; got != "" {
		t.Fatalf("empty store sent stale cursor %q", got)
	}
	if got := emptyClient.params[0]["updated_since"]; got != "" {
		t.Fatalf("empty store sent stale updated_since %q", got)
	}

	if err := db.SaveSyncState("events", "resume-cursor", 1); err != nil {
		t.Fatalf("seed populated sync state: %v", err)
	}

	populatedClient := &checkpointClient{}
	res = syncResource(context.Background(), populatedClient, db, "events", "", false, 0, false, false, nil, nil)
	if res.Err != nil {
		t.Fatalf("populated-store syncResource error: %v", res.Err)
	}
	if got := populatedClient.params[0]["after"]; got != "resume-cursor" {
		t.Fatalf("populated store cursor = %q, want resume-cursor", got)
	}
	if got := populatedClient.params[0]["updated_since"]; got == "" {
		t.Fatalf("populated store did not send updated_since checkpoint")
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "cli", "sync_empty_store_checkpoint_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(inlineTest), 0o644))

	runGoCommandRequired(t, outputDir, "mod", "tidy")
	runGoCommandRequired(t, outputDir, "test", "-run", "^TestSyncResourceIgnoresCheckpointWhenStoreEmpty$", "./internal/cli")
}

func TestGeneratedSyncGatesPaginationParamsPerResource(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "mixedpaging",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"MIXEDPAGING_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/mixedpaging-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"accounts": {
				Description: "Accounts",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/accounts",
						Description: "List accounts",
						Response:    spec.ResponseDef{Type: "array"},
						Params: []spec.Param{
							{Name: "limit", Type: "integer"},
							{Name: "offset", Type: "integer"},
						},
						Pagination: &spec.Pagination{Type: "offset", CursorParam: "offset", LimitParam: "limit"},
					},
				},
			},
			"transactions": {
				Description: "Transactions",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/accounts/{account_id}/transactions",
						Description: "List transactions",
						Response:    spec.ResponseDef{Type: "array"},
						Params: []spec.Param{
							{Name: "limit", Type: "integer"},
							{Name: "offset", Type: "integer"},
						},
						Pagination: &spec.Pagination{Type: "offset", CursorParam: "offset", LimitParam: "limit"},
					},
				},
			},
			"categories": {
				Description: "Categories",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/categories",
						Description: "List categories",
						Response:    spec.ResponseDef{Type: "array"},
					},
				},
			},
			"ip_addresses": {
				Description: "IP addresses",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/ip_addresses",
						Description: "List IP addresses",
						Response:    spec.ResponseDef{Type: "array"},
						Params:      []spec.Param{{Name: "page_size", Type: "integer"}, {Name: "page", Type: "integer"}},
						Pagination:  &spec.Pagination{Type: "none"},
					},
				},
			},
			"budget_settings": {
				Description: "Budget settings",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/budgets/settings",
						Description: "Get budget settings",
						Response:    spec.ResponseDef{Type: "object"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	syncContent := string(syncGo)

	helperStart := strings.Index(syncContent, "func resourceSupportsPagination(resource string) bool")
	require.NotEqual(t, -1, helperStart, "sync.go must emit resourceSupportsPagination")
	helperBody := syncContent[helperStart:]
	if nextFunc := strings.Index(helperBody[1:], "\nfunc "); nextFunc != -1 {
		helperBody = helperBody[:nextFunc+1]
	}

	assert.Contains(t, helperBody, `case "accounts":`,
		"accounts declares limit/offset and must opt into pagination params")
	assert.Contains(t, helperBody, `case "transactions":`,
		"dependent transactions declares limit/offset and must opt into pagination params")
	assert.NotContains(t, helperBody, `case "categories":`,
		"categories declares no limit param and must not receive pagination params")
	assert.NotContains(t, helperBody, `case "ip_addresses":`,
		"pagination.type none must suppress otherwise recognizable pagination params")
	assert.NotContains(t, helperBody, `case "budget_settings":`,
		"/budgets/settings is non-paginated and must fall through to false")
	assert.Contains(t, syncContent, `if resourceSupportsPagination(resource) {`,
		"flat sync loop must gate page-size and cursor params per resource")
	assert.Contains(t, syncContent, `if resourceSupportsPagination(dep.Name) {`,
		"dependent sync loop must gate page-size and cursor params per resource")

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

func TestGeneratedSyncUsesPerResourcePaginationDefaults(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "per-resource-pagination",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/per-resource-pagination-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"assets": {
				Description: "Assets",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/assets",
						Description: "List assets",
						Response:    spec.ResponseDef{Type: "array"},
						Params:      []spec.Param{{Name: "limit", Type: "integer", Default: 50}, {Name: "skip", Type: "integer"}},
						Pagination:  &spec.Pagination{Type: "offset", CursorParam: "skip", LimitParam: "limit"},
					},
				},
			},
			"photos": {
				Description: "Photos",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/photos",
						Description: "List photos",
						Response:    spec.ResponseDef{Type: "array"},
						Params:      []spec.Param{{Name: "page", Type: "integer"}, {Name: "per_page", Type: "integer", Default: 25}},
						Pagination:  &spec.Pagination{Type: "page", CursorParam: "page", LimitParam: "per_page"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, gen.Generate())

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	syncContent := string(syncGo)

	assert.Contains(t, syncContent, `pageSize := determinePaginationDefaults(resource)`)
	assert.Contains(t, syncContent, `func determinePaginationDefaults(resource string) paginationDefaults`)
	assert.Contains(t, syncContent, `case "assets":`)
	assert.Contains(t, syncContent, `cursorParam:    "skip"`)
	assert.Contains(t, syncContent, `cursorType:     "offset"`)
	assert.Contains(t, syncContent, `limitParam:     "limit"`)
	assert.Contains(t, syncContent, `limit:          50`)
	assert.Contains(t, syncContent, `case "photos":`)
	assert.Contains(t, syncContent, `cursorParam:    "page"`)
	assert.Contains(t, syncContent, `cursorType:     "page"`)
	assert.Contains(t, syncContent, `limitParam:     "per_page"`)
	assert.Contains(t, syncContent, `limit:          25`)

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./internal/cli")
}

func TestPaginationDefaultEntriesDistinguishDependentContext(t *testing.T) {
	entries := paginationDefaultEntries(
		[]profiler.SyncableResource{{
			Name:                     "tasks",
			SupportsPagination:       true,
			PaginationCursorParam:    "after",
			PaginationCursorType:     "cursor",
			PaginationNextCursorPath: "meta.next",
			PaginationLimitParam:     "limit",
			PaginationPageSize:       100,
		}},
		[]profiler.DependentResource{{
			Name:                     "tasks",
			ParentResource:           "projects",
			SupportsPagination:       true,
			PaginationCursorParam:    "offset",
			PaginationCursorType:     "offset",
			PaginationInitialCursor:  "0",
			PaginationNextCursorPath: "paging.next",
			PaginationLimitParam:     "per_page",
			PaginationPageSize:       25,
		}},
	)

	byKey := map[string]paginationDefaultEntry{}
	for _, entry := range entries {
		byKey[entry.Key] = entry
	}

	require.Contains(t, byKey, "tasks")
	require.Contains(t, byKey, "projects/tasks")
	assert.Equal(t, "after", byKey["tasks"].CursorParam)
	assert.Equal(t, "meta.next", byKey["tasks"].NextCursorPath)
	assert.Equal(t, "offset", byKey["projects/tasks"].CursorParam)
	assert.Equal(t, "0", byKey["projects/tasks"].InitialCursor)
	assert.Equal(t, "paging.next", byKey["projects/tasks"].NextCursorPath)
	assert.Equal(t, "per_page", byKey["projects/tasks"].LimitParam)
	assert.Equal(t, 25, byKey["projects/tasks"].Limit)
}

func TestGeneratedSyncUsesPOSTForRPCStyleListResources(t *testing.T) {
	t.Parallel()

	var capturedMethod string
	var capturedQuery url.Values
	var capturedBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedMethod = r.Method
		capturedQuery = r.URL.Query()
		require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[{"id":"item_1"}]}`))
	}))
	t.Cleanup(server.Close)

	apiSpec := &spec.APISpec{
		Name:    "rpcpostsync",
		Version: "0.1.0",
		BaseURL: server.URL,
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/rpcpostsync-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Items",
				Endpoints: map[string]spec.Endpoint{
					"getList": {
						Method:      "POST",
						Path:        "/api/items/getList",
						Description: "List items",
						Body: []spec.Param{
							{Name: "limit", Type: "integer"},
							{Name: "cursor", Type: "string"},
							{Name: "view", Type: "string", Default: "summary"},
						},
						Pagination: &spec.Pagination{Type: "cursor", CursorParam: "cursor", LimitParam: "limit"},
						Response:   spec.ResponseDef{Type: "object", Item: "ItemsResponse"},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"ItemsResponse": {
				Fields: []spec.TypeField{{Name: "items", Type: "array"}},
			},
			"Item": {
				Fields: []spec.TypeField{{Name: "id", Type: "string"}},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	runGoCommand(t, outputDir, "mod", "tidy")
	binaryPath := filepath.Join(outputDir, "rpcpostsync-pp-cli")
	runGoCommand(t, outputDir, "build", "-o", binaryPath, "./cmd/rpcpostsync-pp-cli")

	dbPath := filepath.Join(t.TempDir(), "sync.db")
	cmd := exec.Command(binaryPath, "sync", "--resources", "items", "--max-pages", "1", "--db", dbPath)
	cmd.Env = append(os.Environ(), "RPCPOSTSYNC_BASE_URL="+server.URL)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))

	assert.Equal(t, http.MethodPost, capturedMethod)
	assert.Empty(t, capturedQuery.Get("limit"), "body-declared pagination params must not leak into the query string")
	assert.Equal(t, float64(100), capturedBody["limit"])
	assert.Equal(t, "summary", capturedBody["view"])
}

func TestGeneratedSyncTreatsEmptyWrappedPageAsSuccessfulZeroRecords(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/empty-records":
			_, _ = w.Write([]byte(`{"results":[]}`))
		case "/null-orders-zero":
			_, _ = w.Write([]byte(`{"orders":null,"total":0}`))
		case "/empty-orders-zero":
			_, _ = w.Write([]byte(`{"orders":[],"total":0}`))
		case "/single-order":
			_, _ = w.Write([]byte(`{"id":"ord_1","name":"One"}`))
		case "/null-orders-missing-count":
			_, _ = w.Write([]byte(`{"orders":null}`))
		case "/records":
			_, _ = w.Write([]byte(`{"results":[{"id":"rec_1","name":"One"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	apiSpec := &spec.APISpec{
		Name:    "emptywrapsync",
		Version: "0.1.0",
		BaseURL: server.URL,
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/emptywrapsync-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"empty_records": {
				Description: "Manage empty records",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/empty-records",
						Description: "List empty records",
						Response:    spec.ResponseDef{Type: "array", Item: "Record"},
						Pagination:  &spec.Pagination{CursorParam: "cursor", LimitParam: "limit"},
					},
				},
			},
			"records": {
				Description: "Manage records",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/records",
						Description: "List records",
						Response:    spec.ResponseDef{Type: "array", Item: "Record"},
						Pagination:  &spec.Pagination{CursorParam: "cursor", LimitParam: "limit"},
					},
				},
			},
			"null_orders_zero": {
				Description: "Manage null orders zero",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/null-orders-zero",
						Description: "List null orders zero",
						Response:    spec.ResponseDef{Type: "array", Item: "Order"},
						Pagination:  &spec.Pagination{CursorParam: "cursor", LimitParam: "limit"},
					},
				},
			},
			"empty_orders_zero": {
				Description: "Manage empty orders zero",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/empty-orders-zero",
						Description: "List empty orders zero",
						Response:    spec.ResponseDef{Type: "array", Item: "Order"},
						Pagination:  &spec.Pagination{CursorParam: "cursor", LimitParam: "limit"},
					},
				},
			},
			"single_order": {
				Description: "Manage single order",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/single-order",
						Description: "List single order",
						Response:    spec.ResponseDef{Type: "array", Item: "Order"},
						Pagination:  &spec.Pagination{CursorParam: "cursor", LimitParam: "limit"},
					},
				},
			},
			"null_orders_missing_count": {
				Description: "Manage null orders missing count",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/null-orders-missing-count",
						Description: "List null orders missing count",
						Response:    spec.ResponseDef{Type: "array", Item: "Order"},
						Pagination:  &spec.Pagination{CursorParam: "cursor", LimitParam: "limit"},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"Record": {
				Fields: []spec.TypeField{
					{Name: "id", Type: "string"},
					{Name: "name", Type: "string"},
				},
			},
			"Order": {
				Fields: []spec.TypeField{
					{Name: "id", Type: "string"},
					{Name: "name", Type: "string"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	behaviorTest := `package cli

import (
	"encoding/json"
	"testing"
)

func TestIsEmptyPageResponseRejectsNullSingletonFields(t *testing.T) {
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"known wrapper empty array", ` + "`" + `{"results":[]}` + "`" + `, true},
		{"unknown wrapper empty array", ` + "`" + `{"empty":[]}` + "`" + `, true},
		{"unknown wrapper null with zero total", ` + "`" + `{"orders":null,"total":0}` + "`" + `, true},
		{"unknown wrapper empty array with zero total", ` + "`" + `{"orders":[],"total":0}` + "`" + `, true},
		{"top-level null is not an empty page", ` + "`" + `null` + "`" + `, false},
		{"known wrapper null is not an empty page", ` + "`" + `{"results":null}` + "`" + `, false},
		{"known data wrapper null is not an empty page", ` + "`" + `{"data":null}` + "`" + `, false},
		{"unknown wrapper null with missing count is not an empty page", ` + "`" + `{"orders":null}` + "`" + `, false},
		{"unknown wrapper null with null count is not an empty page", ` + "`" + `{"orders":null,"total":null}` + "`" + `, false},
		{"single null field is not an empty page", ` + "`" + `{"user":null}` + "`" + `, false},
		{"singleton object with null field is not an empty page", ` + "`" + `{"id":"rec_1","user":null}` + "`" + `, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isEmptyPageResponse(json.RawMessage(tc.body)); got != tc.want {
				t.Fatalf("isEmptyPageResponse(%s) = %v, want %v", tc.body, got, tc.want)
			}
		})
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "sync_empty_page_test.go"), []byte(behaviorTest), 0o644))
	runGoCommand(t, outputDir, "test", "./internal/cli", "-run", "TestIsEmptyPageResponseRejectsNullSingletonFields")

	binaryPath := filepath.Join(outputDir, "emptywrapsync-pp-cli")
	runGoCommand(t, outputDir, "build", "-o", binaryPath, "./cmd/emptywrapsync-pp-cli")

	emptyDB := filepath.Join(t.TempDir(), "empty.db")
	cmd := exec.Command(binaryPath, "--json", "sync", "--resources", "empty_records", "--db", emptyDB, "--max-pages", "1")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	output := string(out)
	assert.NotContains(t, output, `"event":"sync_error"`)
	assert.Contains(t, output, `{"event":"sync_complete","resource":"empty_records","total":0`)
	assert.Contains(t, output, `{"event":"sync_summary","total_records":0,"resources":1,"success":1,"warned":0,"errored":0`)

	recordsDB := filepath.Join(t.TempDir(), "records.db")
	cmd = exec.Command(binaryPath, "--json", "sync", "--resources", "records", "--db", recordsDB, "--max-pages", "1")
	out, err = cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	output = string(out)
	assert.NotContains(t, output, `"event":"sync_error"`)
	assert.Contains(t, output, `{"event":"sync_complete","resource":"records","total":1`)
	assert.Contains(t, output, `{"event":"sync_summary","total_records":1,"resources":1,"success":1,"warned":0,"errored":0`)

	nullOrdersZeroDB := filepath.Join(t.TempDir(), "null-orders-zero.db")
	cmd = exec.Command(binaryPath, "--json", "sync", "--resources", "null_orders_zero", "--db", nullOrdersZeroDB, "--max-pages", "1")
	out, err = cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	output = string(out)
	assert.NotContains(t, output, `"event":"sync_error"`)
	assert.Contains(t, output, `{"event":"sync_complete","resource":"null_orders_zero","total":0`)
	assert.Contains(t, output, `{"event":"sync_summary","total_records":0,"resources":1,"success":1,"warned":0,"errored":0`)

	emptyOrdersZeroDB := filepath.Join(t.TempDir(), "empty-orders-zero.db")
	cmd = exec.Command(binaryPath, "--json", "sync", "--resources", "empty_orders_zero", "--db", emptyOrdersZeroDB, "--max-pages", "1")
	out, err = cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	output = string(out)
	assert.NotContains(t, output, `"event":"sync_error"`)
	assert.Contains(t, output, `{"event":"sync_complete","resource":"empty_orders_zero","total":0`)
	assert.Contains(t, output, `{"event":"sync_summary","total_records":0,"resources":1,"success":1,"warned":0,"errored":0`)

	singleOrderDB := filepath.Join(t.TempDir(), "single-order.db")
	cmd = exec.Command(binaryPath, "--json", "sync", "--resources", "single_order", "--db", singleOrderDB, "--max-pages", "1")
	out, err = cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	output = string(out)
	assert.NotContains(t, output, `"event":"sync_error"`)
	assert.Contains(t, output, `{"event":"sync_complete","resource":"single_order","total":1`)
	assert.Contains(t, output, `{"event":"sync_summary","total_records":1,"resources":1,"success":1,"warned":0,"errored":0`)

	nullOrdersMissingCountDB := filepath.Join(t.TempDir(), "null-orders-missing-count.db")
	cmd = exec.Command(binaryPath, "--json", "sync", "--strict", "--resources", "null_orders_missing_count", "--db", nullOrdersMissingCountDB, "--max-pages", "1")
	out, err = cmd.CombinedOutput()
	require.Error(t, err, string(out))
	output = string(out)
	assert.Contains(t, output, `"event":"sync_error"`)
	assert.NotContains(t, output, `{"event":"sync_complete","resource":"null_orders_missing_count","total":0`)
}

// TestGeneratedSyncExitPolicy pins the generated sync command's exit-code
// contract: (a) a --strict flag for callers that want any per-resource
// failure to exit non-zero, (b) a `criticalResources` map literal at the
// top of newSyncCmd projecting SyncableResource.Critical (set from
// x-critical), (c) a four-branch exit-policy that downgrades non-critical
// failures to warnings unless --strict is set, and (d) a one-shot in-band
// sync_warning with reason "exit_policy_default_changed" emitted the first
// time the policy suppresses a non-critical failure, so external callers
// can detect partial-failure tolerance. The literal "%s" embedded-quote
// pattern matches the shape used elsewhere in sync.go.tmpl.
func TestGeneratedSyncExitPolicy(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "exitsync",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"EXITSYNC_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/exitsync-pp-cli/config.toml",
		},
		// Two flat resources: one annotated x-critical: true (channels) and
		// one unannotated (messages). The generator should emit channels in
		// the criticalResources map and omit messages.
		Resources: map[string]spec.Resource{
			"channels": {
				Description: "Manage channels",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/channels",
						Description: "List channels",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
						Critical:    true,
					},
				},
			},
			"messages": {
				Description: "Manage messages",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/messages",
						Description: "List messages",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	syncContent := string(syncGo)

	// (a) --strict flag declared with a description that mentions the
	// per-resource-failure behavior so callers understand the trade-off
	// against the default critical-only exit policy.
	assert.Contains(t, syncContent,
		`cmd.Flags().BoolVar(&strict, "strict", false,`,
		"sync.go must declare --strict flag")
	assert.Contains(t, syncContent,
		"any per-resource failure",
		"--strict flag description should describe the per-resource-failure behavior")

	// (b) criticalResources map literal lists exactly the critical resources.
	assert.Contains(t, syncContent,
		`var criticalResources = map[string]bool{`,
		"sync.go must declare criticalResources as a package-level var")
	assert.Contains(t, syncContent,
		`"channels": true,`,
		"criticalResources must include channels (x-critical: true)")
	// messages is non-critical and must NOT appear with `: true,` in the map.
	// We can't easily assert absence-from-map without a substring scan; ensure
	// the unrelated literal isn't there.
	assert.NotContains(t, syncContent,
		`"messages": true,`,
		"criticalResources must NOT include messages (no x-critical)")

	// (c) Four-branch exit policy. The four guards land in sequence; assert
	// each individually so a refactor can't silently collapse two of them.
	assert.Contains(t, syncContent,
		`if strict && errCount > 0 {`,
		"strict-mode branch must exit non-zero on any error")
	assert.Contains(t, syncContent,
		`if criticalErrCount > 0 {`,
		"critical-failure branch must exit non-zero regardless of --strict")
	assert.Contains(t, syncContent,
		`if successCount == 0 {`,
		"nothing-synced branch must exit non-zero")

	// criticalErrCount must be tallied at result-aggregation time using the
	// criticalResources map. This pins the lookup mechanism so a refactor
	// can't accidentally drop the per-resource classification.
	assert.Contains(t, syncContent,
		`isSyncStatePersistenceError(res.Err) || criticalResources[res.Resource]`,
		"sync.go must classify each errored resource against persistence failures and criticalResources")

	// (d) In-band default-flip signal. Fires once when the new default
	// suppressed a non-zero exit under the old contract.
	assert.Contains(t, syncContent,
		`"reason":"exit_policy_default_changed"`,
		"sync.go must emit one-shot sync_warning with reason exit_policy_default_changed")
	assert.Contains(t, syncContent,
		`if errCount > 0 && !strict && criticalErrCount == 0 && successCount > 0 {`,
		"default-flip signal must fire only when the new default suppressed a non-zero exit")

	// AGENTS.md: emission must use the "%s" embedded-quote pattern, not
	// %q. Match the sync_anomaly shape on line 374 of sync.go.tmpl.
	assert.NotContains(t, syncContent,
		`"reason":%q,"errored"`,
		"exit_policy_default_changed must use literal %s interpolation, not %q Go-escaping")

	// Build the generated CLI to catch template-syntax / import errors that
	// substring assertions miss.
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

// TestGeneratedSyncIDFieldOverridesAndProbes pins the WU-2 U3 contract: the
// generated sync command and store layer (a) emit a resourceIDFieldOverrides
// map literal projecting SyncableResource.IDField (set by U1 from
// x-resource-id or response-schema fallback), (b) drop kalshi-specific names
// (ticker/event_ticker/series_ticker) from the runtime fallback list — no
// other public-library CLIs depend on them and the user owns kalshi, (c)
// emit per-item primary_key_unresolved sync_anomaly events the first time
// silent drops occur (rate-limited via anomalyEmitted), and (d) emit the
// F4b stored_count_zero_after_extraction probe at end-of-resource for the
// case where extraction succeeded but rows didn't land. The AGENTS.md
// "%s" embedded-quote pattern applies — same JSON-shape consistency as U2/U4.
func TestGeneratedSyncIDFieldOverridesAndProbes(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "idfieldsync",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"IDFIELDSYNC_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/idfieldsync-pp-cli/config.toml",
		},
		// One resource with an explicit IDField (templated path), one without
		// (runtime fallback). Both have a list endpoint so syncResource is
		// emitted; messages additionally exercises syncDependentResource via
		// path-templated parent ID.
		Resources: map[string]spec.Resource{
			"events": {
				Description: "Manage events",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/events",
						Description: "List events",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
						IDField:     "event_id", // Templated override path
					},
				},
			},
			"channels": {
				Description: "Manage channels",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/channels",
						Description: "List channels",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
						// No IDField — exercises the runtime fallback path.
					},
				},
			},
			"messages": {
				Description: "Manage messages",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/channels/{channelId}/messages",
						Description: "List messages",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	syncContent := string(syncGo)

	storeGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	storeContent := string(storeGo)

	// (a) resourceIDFieldOverrides map declared in BOTH sync.go and store.go.
	// The map projects SyncableResource.IDField — events with IDField=event_id
	// must appear, channels (no IDField) must NOT.
	assert.Contains(t, syncContent,
		`var resourceIDFieldOverrides = map[string]string{`,
		"sync.go must declare resourceIDFieldOverrides map")
	assert.Contains(t, syncContent,
		`"events": "event_id",`,
		"sync.go resourceIDFieldOverrides must include events: event_id (from IDField)")
	// channels has no IDField — assert it doesn't appear inside the override
	// map. We can't use NotContains on `"channels":` blanket because the
	// resource also appears in syncResourcePath ("channels": "/channels"); pin
	// the absence by extracting the override-map block and asserting.
	overrideStart := strings.Index(syncContent, `var resourceIDFieldOverrides = map[string]string{`)
	require.GreaterOrEqual(t, overrideStart, 0)
	overrideEnd := strings.Index(syncContent[overrideStart:], "}")
	require.Greater(t, overrideEnd, 0)
	overrideBlock := syncContent[overrideStart : overrideStart+overrideEnd]
	assert.NotContains(t, overrideBlock, `"channels"`,
		"resourceIDFieldOverrides block must NOT include channels (no IDField)")
	assert.NotContains(t, overrideBlock, `"messages"`,
		"resourceIDFieldOverrides block must NOT include messages (no IDField)")

	assert.Contains(t, storeContent,
		`var resourceIDFieldOverrides = map[string]string{`,
		"store.go must declare resourceIDFieldOverrides map")
	assert.Contains(t, storeContent,
		`"events": "event_id",`,
		"store.go resourceIDFieldOverrides must include events: event_id")

	// (b) Generic fallback lists reduced — kalshi-specific names dropped.
	// The user owns the kalshi CLI and will regenerate with x-resource-id
	// annotations; no other public-library CLIs depend on these names.
	// Vendor identifiers (gid, sid, uid, uuid, guid) and resource-specific
	// suffixes precede descriptive fields so APIs do not key rows by names.
	assert.Contains(t, storeContent,
		`var genericIDFieldFallbacks = []string{"id", "ID", "_id", "id_", "gid", "sid", "uid", "uuid", "guid", "api_id"}`,
		"store.go genericIDFieldFallbacks must include stable vendor identifiers")
	assert.Contains(t, storeContent,
		`var genericDescriptiveIDFieldFallbacks = []string{"name", "slug", "key", "code"}`,
		"store.go must keep descriptive fallbacks separate from stable identifiers")
	// Negative: kalshi-specific names must not be in the fallback list.
	// We assert a robust shape: no occurrence of "ticker" inside the fallback
	// declaration. The generic check below also pins the absence at a
	// site-independent layer.
	assert.NotContains(t, storeContent, `"ticker"`,
		"store.go must not contain ticker as a fallback ID name (WU-2 U3 dropped it)")
	assert.NotContains(t, storeContent, `"event_ticker"`,
		"store.go must not contain event_ticker as a fallback ID name (WU-2 U3 dropped it)")
	assert.NotContains(t, storeContent, `"series_ticker"`,
		"store.go must not contain series_ticker as a fallback ID name (WU-2 U3 dropped it)")

	// (c) Per-item primary_key_unresolved sync_anomaly emission. Fires
	// when extractFailures > 0 but at least one item landed; rate-limited
	// to one event per resource per sync run via anomalyEmitted.
	assert.Contains(t, syncContent,
		`"reason":"primary_key_unresolved"`,
		"sync.go must emit primary_key_unresolved sync_anomaly")
	assert.Contains(t, syncContent,
		"anomalyEmitted",
		"sync.go must rate-limit primary_key_unresolved emission via anomalyEmitted flag")
	// Pin the literal "%s" interpolation pattern (AGENTS.md).
	assert.Contains(t, syncContent,
		`{"event":"sync_anomaly","resource":"%s","consumed":%d,"stored":%d,"count":%d,"reason":"%s"}`,
		"item-resolution anomalies must use the literal %s interpolation pattern")

	// Existing roll-up sync_anomaly preserved — fires when 100% of items
	// fail extraction (entire page yields stored=0).
	assert.Contains(t, syncContent,
		`"reason":"all_items_failed_id_extraction"`,
		"sync.go must preserve the all_items_failed_id_extraction roll-up event")
	assert.Contains(t, syncContent,
		`err := fmt.Errorf("%s consumed %d items but stored 0 because no item had an extractable primary key", resource, consumedTotal)`,
		"sync.go must surface all-items-failed ID extraction as an integrity error, not a success")
	assert.Contains(t, syncContent,
		`IntegrityFailure: true`,
		"sync.go must mark all-items-failed and typed projection failures as integrity failures")
	assert.Contains(t, syncContent,
		`completed with warnings but no successful syncs`,
		"sync.go all-warned summary must not claim the warning was only access-related")

	// (d) F4b symptom probe at end-of-resource. Fires when consumed > 0
	// AND totalCount (stored) == 0 AND extraction succeeded for at least
	// one item — the symptom that's currently held out for controlled
	// repro. Probe must land in BOTH syncResource and syncDependentResource.
	assert.Contains(t, syncContent,
		`"reason":"stored_count_zero_after_extraction"`,
		"sync.go must emit stored_count_zero_after_extraction sync_anomaly (F4b probe)")
	// Pin the F4b emission shape (literal "%s" embedded quotes).
	assert.Contains(t, syncContent,
		`{"event":"sync_anomaly","resource":"%s","consumed":%d,"stored":0,"extract_failures":%d,"reason":"stored_count_zero_after_extraction"}`,
		"F4b probe must use the literal %s interpolation pattern")

	// upsertResourceBatch's signature is (int, int, int, error) — sync.go must
	// consume the typed-projection failure count as well as ID extraction misses.
	assert.Contains(t, syncContent,
		`stored, extractFailures, typedFailures, err := upsertResourceBatch(db, resource, items)`,
		"sync.go syncResource must consume the four-tuple batch upsert return")
	assert.Contains(t, syncContent,
		`stored, extractFailures, typedFailures, err := upsertResourceBatch(db, dep.Name, items)`,
		"sync.go syncDependentResource must consume the four-tuple batch upsert return")

	// store.go's UpsertBatch declaration matches the new signature.
	assert.Contains(t, storeContent,
		`func (s *Store) UpsertBatch(resourceType string, items []json.RawMessage) (int, int, error) {`,
		"store.go UpsertBatch must return (stored, extractFailures, err)")

	// AGENTS.md guard: literal "%s" interpolation, not %q Go-escaping.
	assert.NotContains(t, syncContent,
		`"reason":%q,"count"`,
		"primary_key_unresolved must not use %q Go-escaping")

	// Build the generated CLI to catch template-syntax / import errors that
	// substring assertions miss. Also run the generated tests so the new
	// per-resource override, fallback-list, and numeric-ID tests execute against real code.
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
	runGoCommand(t, outputDir, "test", "./internal/store/...", "-run", "TestUpsertBatch_(TemplatedIDFieldOverrideWins|GenericFallbackList|SuffixFallbackAcceptsScopedCamelCaseID|UnwrapsIDBearingEnvelopeItems|PreservesLargeIntegerResourceIDs|ExtractFailuresReturnedForPerItemMisses)")
	runGoCommand(t, outputDir, "test", "./internal/cli/...", "-run", "TestSyncSingleObject_PreservesLargeIntegerResourceIDs")
}

func TestGeneratedStoreIDFieldOverrideKeepsDuplicateNames(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("idfieldrows")
	apiSpec.Auth = spec.AuthConfig{Type: "none"}
	apiSpec.Resources = map[string]spec.Resource{
		"scheduled-events": {
			Description: "Manage scheduled events",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:      "GET",
					Path:        "/scheduled_events",
					Description: "List scheduled events",
					Response:    spec.ResponseDef{Type: "array"},
					Pagination:  &spec.Pagination{CursorParam: "page_token", LimitParam: "count"},
					IDField:     "uri",
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	storeGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	assert.Contains(t, string(storeGo), `"scheduled-events": "uri",`)

	storeTest := `package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestURIOverrideKeepsDuplicateDisplayNames(t *testing.T) {
	db, err := OpenWithContext(context.Background(), filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	items := []json.RawMessage{
		json.RawMessage(` + "`" + `{"uri":"https://api.example.com/scheduled_events/event-a","name":"Weekly review"}` + "`" + `),
		json.RawMessage(` + "`" + `{"uri":"https://api.example.com/scheduled_events/event-b","name":"Weekly review"}` + "`" + `),
	}
	stored, extractFailures, typedFailures, err := db.UpsertBatchDetailed("scheduled-events", items)
	if err != nil {
		t.Fatal(err)
	}
	if stored != 2 || extractFailures != 0 || typedFailures != 0 {
		t.Fatalf("UpsertBatchDetailed stored=%d extractFailures=%d typedFailures=%d, want 2/0/0", stored, extractFailures, typedFailures)
	}
	count, err := db.Count("scheduled-events")
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("Count = %d, want 2", count)
	}
	for _, id := range []string{
		"https://api.example.com/scheduled_events/event-a",
		"https://api.example.com/scheduled_events/event-b",
	} {
		if _, err := db.Get("scheduled-events", id); err != nil {
			t.Fatalf("Get(%q): %v", id, err)
		}
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "store", "id_override_test.go"), []byte(storeTest), 0o644))
	runGoCommandRequired(t, outputDir, "test", "./internal/store", "-run", "TestURIOverrideKeepsDuplicateDisplayNames")
	requireGeneratedCompiles(t, outputDir)
}

func TestGeneratedSyncIDFieldOverridesFromMemberPathParam(t *testing.T) {
	t.Parallel()

	apiSpec, err := openapi.Parse([]byte(`openapi: "3.0.3"
info:
  title: Path Param IDs
  version: "1.0"
servers:
  - url: https://api.example.com
paths:
  /identity-providers:
    get:
      operationId: listIdentityProviders
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                type: array
                items:
                  type: object
                  properties:
                    idpId: {type: string}
                    name: {type: string}
  /identity-providers/{idpId}:
    get:
      operationId: getIdentityProvider
      parameters:
        - name: idpId
          in: path
          required: true
          schema: {type: string}
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                type: object
                properties:
                  idpId: {type: string}
                  name: {type: string}
`))
	require.NoError(t, err)
	profile := profiler.Profile(apiSpec)
	require.Len(t, profile.SyncableResources, 1)
	assert.Equal(t, "identity-providers", profile.SyncableResources[0].Name)
	assert.Equal(t, "idpId", profile.SyncableResources[0].IDField)

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	storeGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)

	assert.Contains(t, string(syncGo), `"identity-providers": "idpId",`)
	assert.Contains(t, string(storeGo), `"identity-providers": "idpId",`)
}

func TestGeneratedDependentSyncIDFieldOverridesFromMemberPathParam(t *testing.T) {
	t.Parallel()

	apiSpec, err := openapi.Parse([]byte(`openapi: "3.0.3"
info:
  title: Dependent Path Param IDs
  version: "1.0"
servers:
  - url: https://api.example.com
paths:
  /sites:
    get:
      operationId: listSites
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                type: array
                items:
                  type: object
                  properties:
                    id: {type: string}
                    name: {type: string}
  /sites/{siteId}/identity-providers:
    get:
      operationId: listSiteIdentityProviders
      parameters:
        - name: siteId
          in: path
          required: true
          schema: {type: string}
        - name: limit
          in: query
          schema: {type: integer}
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                type: array
                items:
                  type: object
                  properties:
                    idpId: {type: string}
                    name: {type: string}
  /sites/{siteId}/identity-providers/{idpId}:
    get:
      operationId: getSiteIdentityProvider
      parameters:
        - name: siteId
          in: path
          required: true
          schema: {type: string}
        - name: idpId
          in: path
          required: true
          schema: {type: string}
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                type: object
                properties:
                  idpId: {type: string}
                  name: {type: string}
`))
	require.NoError(t, err)
	profile := profiler.Profile(apiSpec)
	require.Len(t, profile.DependentSyncResources, 1)
	assert.Equal(t, "identity_providers", profile.DependentSyncResources[0].Name)
	assert.Equal(t, "idpId", profile.DependentSyncResources[0].IDField)

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())
	require.Len(t, gen.profile.DependentSyncResources, 1)
	assert.Equal(t, "identity_providers", gen.profile.DependentSyncResources[0].Name)
	assert.Equal(t, "idpId", gen.profile.DependentSyncResources[0].IDField)

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	storeGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)

	assert.Contains(t, string(syncGo), `"identity_providers": "idpId",`)
	assert.Contains(t, string(storeGo), `"identity_providers": "idpId",`)
}

func TestGeneratedSyncSkipsRequiredQueryDependentResources(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("required-query-dependent")
	apiSpec.Resources = map[string]spec.Resource{
		"widgets": {
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:     "GET",
					Path:       "/widgets",
					Response:   spec.ResponseDef{Type: "array", Item: "Widget"},
					Pagination: &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
				},
			},
			SubResources: map[string]spec.Resource{
				"comments": {
					Endpoints: map[string]spec.Endpoint{
						"list": {
							Method:     "GET",
							Path:       "/widgets/{widget_id}/comments",
							Response:   spec.ResponseDef{Type: "array", Item: "Comment"},
							Pagination: &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
						},
					},
				},
				"availableSlots": {
					Endpoints: map[string]spec.Endpoint{
						"list": {
							Method:   "GET",
							Path:     "/widgets/{widget_id}/availableSlots",
							Response: spec.ResponseDef{Type: "array", Item: "AvailableSlot"},
							Params: []spec.Param{{
								Name:     "size",
								Type:     "string",
								Required: true,
							}},
							Pagination: &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
						},
					},
				},
				"typedViews": {
					Endpoints: map[string]spec.Endpoint{
						"list": {
							Method:   "GET",
							Path:     "/widgets/{widget_id}/typedViews",
							Response: spec.ResponseDef{Type: "array", Item: "TypedView"},
							Params: []spec.Param{{
								Name:     "viewType",
								Type:     "string",
								Required: true,
								Enum:     []string{"compact", "full"},
							}},
							Pagination: &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
						},
					},
				},
			},
		},
	}

	profile := profiler.Profile(apiSpec)
	require.Len(t, profile.SyncableResources, 1)
	assert.Equal(t, "widgets", profile.SyncableResources[0].Name)
	require.Len(t, profile.DependentSyncResources, 1)
	assert.Equal(t, "comments", profile.DependentSyncResources[0].Name)

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())
	require.Len(t, gen.profile.DependentSyncResources, 1)
	assert.Equal(t, "comments", gen.profile.DependentSyncResources[0].Name)

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)

	assert.Contains(t, string(syncGo), `case "comments":`)
	assert.NotContains(t, string(syncGo), "/widgets/{widget_id}/availableSlots")
	assert.NotContains(t, string(syncGo), "/widgets/{widget_id}/typedViews")
	requireGeneratedCompiles(t, outputDir)
}

func TestGenerateOperationRoutingPathParamDefault(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "routing",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/routing-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"graphql": {
				Description: "GraphQL endpoints",
				SubResources: map[string]spec.Resource{
					"followers": {
						Description: "Followers",
						Endpoints: map[string]spec.Endpoint{
							"get": {
								Method:      "GET",
								Path:        "/graphql/{pathQueryId}/Followers",
								Description: "Get followers",
								Params: []spec.Param{
									{Name: "pathQueryId", Type: "string", PathParam: true, Default: "followers123", Description: "Path query id"},
									{Name: "variables", Type: "string", Required: true},
								},
								Response: spec.ResponseDef{Type: "array"},
							},
						},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	cliGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "graphql_followers_get.go"))
	require.NoError(t, err)
	cliContent := string(cliGo)
	assert.Regexp(t,
		regexp.MustCompile(`cmd\.Flags\(\)\.StringVar\(&flagPathQueryId,\s*"path-query-id",\s*"followers123",\s*"Path query id"\)`),
		cliContent,
		"defaulted operation-routing path param should be user-overridable")
	assert.Contains(t, cliContent,
		`path = replacePathParam(path, "pathQueryId", formatCLIParamValue(flagPathQueryId))`,
		"generated command must substitute the path template before calling the API")

	helpersGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
	require.NoError(t, err)
	assert.Contains(t, string(helpersGo), "func replacePathParam(path, name, value string) string",
		"helpers.go must emit replacePathParam for flag-shaped path params")

	mcpGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "tools.go"))
	require.NoError(t, err)
	assert.Regexp(t,
		regexp.MustCompile(`makeAPIHandler\("GET",\s*"/graphql/\{pathQueryId\}/Followers",\s*true,\s*false,\s*nil,\s*mcpPageConfig\{\},\s*\[]mcpParamBinding\{.*WireName: "pathQueryId".*\},\s*\[]string\{[^}]*"pathQueryId"`),
		string(mcpGo),
		"MCP handler must receive the routing path param so it can substitute the URL")
}

func TestGenerateSyncRejectsUnknownResourcePath(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "syncpaths",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/syncpaths-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"widgets": {
				Description: "Widgets",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/widgets",
						Description: "List widgets",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "after", LimitParam: "limit"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	syncContent := string(syncGo)
	assert.Contains(t, syncContent,
		`func syncResourcePath(resource string) (string, error)`,
		"syncResourcePath should report unsupported resource names explicitly")
	assert.Contains(t, syncContent,
		`return "", fmt.Errorf("unknown sync resource %q", resource)`,
		"sync must not invent REST-style paths for unknown or GraphQL-only resources")
	assert.NotContains(t, syncContent,
		`return "/" + resource`,
		"sync must not request fake /<resource> paths")
}

func TestGenerateSyncIncludesSiblingListResources(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "trading",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/trading-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"portfolio": {
				Description: "Portfolio",
				Endpoints: map[string]spec.Endpoint{
					"fills": {
						Method:      "GET",
						Path:        "/portfolio/fills",
						Description: "List fills",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "cursor", LimitParam: "limit"},
					},
					"orders": {
						Method:      "GET",
						Path:        "/portfolio/orders",
						Description: "List orders",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "cursor", LimitParam: "limit"},
					},
					"settlements": {
						Method:      "GET",
						Path:        "/portfolio/settlements",
						Description: "List settlements",
						Response:    spec.ResponseDef{Type: "array"},
						Pagination:  &spec.Pagination{CursorParam: "cursor", LimitParam: "limit"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	syncContent := string(syncGo)
	assert.Regexp(t, `"portfolio":\s+"/portfolio/fills"`, syncContent)
	assert.Regexp(t, `"portfolio-orders":\s+"/portfolio/orders"`, syncContent)
	assert.Regexp(t, `"portfolio-settlements":\s+"/portfolio/settlements"`, syncContent)
}

func TestGenerateGraphQLCompiles(t *testing.T) {
	t.Parallel()

	// Parse a GraphQL SDL fixture and verify the generated CLI compiles
	gqlSpec, err := graphql.ParseSDL(filepath.Join("..", "..", "testdata", "graphql", "test.graphql"))
	require.NoError(t, err)

	outputDir := filepath.Join(t.TempDir(), naming.CLI(gqlSpec.Name))
	gen := New(gqlSpec, outputDir)
	require.NoError(t, gen.Generate())

	// Verify GraphQL-specific files were generated
	_, err = os.Stat(filepath.Join(outputDir, "internal", "client", "graphql.go"))
	require.NoError(t, err, "graphql.go should be generated")

	_, err = os.Stat(filepath.Join(outputDir, "internal", "client", "queries.go"))
	require.NoError(t, err, "queries.go should be generated")

	// Verify sync.go uses GraphQL patterns (POST /graphql, not GET-based REST)
	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	syncContent := string(syncGo)
	assert.Contains(t, syncContent, "Query", "sync.go should use GraphQL Query method")
	assert.Contains(t, syncContent, "graphql", "sync.go should reference graphql")
	assert.NotContains(t, syncContent, "c.Get(path", "sync.go should not use REST GET pattern")

	// Verify queries.go has query constants
	queriesGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "client", "queries.go"))
	require.NoError(t, err)
	queriesContent := string(queriesGo)
	assert.Contains(t, queriesContent, "ListQuery", "queries.go should contain list query constants")
	assert.Contains(t, queriesContent, "pageInfo", "queries.go should include pageInfo in queries")
	assert.Contains(t, queriesContent, "hasNextPage", "queries.go should include hasNextPage")
	assert.Contains(t, queriesContent, "endCursor", "queries.go should include endCursor")

	// The generated project should compile
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

func TestGenerateGraphQLInternalSpecEmitsEmptyQueryStubs(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:                "events-graphql",
		Description:         "GraphQL endpoint fixture",
		Version:             "0.1.0",
		BaseURL:             "https://api.example.com",
		GraphQLEndpointPath: "/graphql",
		Auth:                spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/events-graphql-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"events": {
				Description: "Events",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "POST",
						Path:        "/graphql",
						Description: "List events",
						Response: spec.ResponseDef{
							Type: "array",
							Item: "Event",
						},
					},
					"get": {
						Method:      "POST",
						Path:        "/graphql",
						Description: "Get event",
						Params: []spec.Param{{
							Name:       "event_id",
							Type:       "string",
							Required:   true,
							Positional: true,
						}},
						Response: spec.ResponseDef{
							Type: "object",
							Item: "Event",
						},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	queriesGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "client", "queries.go"))
	require.NoError(t, err)
	queriesContent := string(queriesGo)
	assert.Contains(t, queriesContent, `const EventsListQuery = ""`)
	assert.Contains(t, queriesContent, `const EventsGetQuery = ""`)
	assert.Contains(t, queriesContent, "Hand-author")
	assert.NotContains(t, queriesContent, "query {\n   {")
	assert.NotContains(t, queriesContent, "(id: $id)")

	emptyQueryTest := `package client

import (
	"context"
	"testing"
)

func TestGraphQLQueryRejectsEmptyQuery(t *testing.T) {
	_, err := (&Client{}).Query(context.Background(), "", nil)
	if err == nil {
		t.Fatal("expected empty GraphQL query to fail")
	}
	if got := err.Error(); got != "graphql query is empty; hand-author the query constant for this API" {
		t.Fatalf("error = %q", got)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "client", "empty_query_test.go"), []byte(emptyQueryTest), 0o644))
	runGoCommand(t, outputDir, "test", "./internal/client", "-run", "^TestGraphQLQueryRejectsEmptyQuery$")
	requireGeneratedCompiles(t, outputDir)
}

func TestGenerateGraphQLListWiresOptionalQueryVariable(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:                "shopify-query",
		Description:         "Shopify Admin GraphQL query fixture",
		Version:             "2026-04",
		BaseURL:             "https://example.myshopify.com",
		GraphQLEndpointPath: "/admin/api/2026-04/graphql.json",
		Auth:                spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/shopify-query-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"orders": {
				Description: "Orders",
				Endpoints: map[string]spec.Endpoint{
					"get": {
						Method:       "GET",
						Path:         "/graphql",
						Description:  "Get an order",
						ResponsePath: "data.order",
						Params:       []spec.Param{{Name: "id", Type: "string", Required: true, Positional: true}},
						Response:     spec.ResponseDef{Type: "object", Item: "Order"},
					},
					"list": {
						Method:       "GET",
						Path:         "/graphql",
						Description:  "List orders",
						ResponsePath: "data.orders.nodes",
						Params: []spec.Param{
							{Name: "first", Type: "integer", Default: 100},
							{Name: "after", Type: "string"},
							{Name: "query", Type: "string", Description: "Shopify search filter"},
						},
						Pagination: &spec.Pagination{
							Type:           "cursor",
							LimitParam:     "first",
							CursorParam:    "after",
							NextCursorPath: "data.orders.pageInfo.endCursor",
							HasMoreField:   "data.orders.pageInfo.hasNextPage",
						},
						Response: spec.ResponseDef{Type: "array", Item: "Order"},
					},
				},
			},
			"fulfillment-orders": {
				Description: "Fulfillment orders",
				Endpoints: map[string]spec.Endpoint{
					"get": {
						Method:       "GET",
						Path:         "/graphql",
						Description:  "Get a fulfillment order",
						ResponsePath: "data.fulfillmentOrder",
						Params:       []spec.Param{{Name: "id", Type: "string", Required: true, Positional: true}},
						Response:     spec.ResponseDef{Type: "object", Item: "FulfillmentOrder"},
					},
					"list": {
						Method:       "GET",
						Path:         "/graphql",
						Description:  "List fulfillment orders",
						ResponsePath: "data.fulfillmentOrders.nodes",
						Params: []spec.Param{
							{Name: "first", Type: "integer", Default: 100},
							{Name: "after", Type: "string"},
							{Name: "last", Type: "integer"},
							{Name: "before", Type: "string"},
						},
						Pagination: &spec.Pagination{
							Type:           "cursor",
							LimitParam:     "first",
							CursorParam:    "after",
							NextCursorPath: "data.fulfillmentOrders.pageInfo.endCursor",
							HasMoreField:   "data.fulfillmentOrders.pageInfo.hasNextPage",
						},
						Response: spec.ResponseDef{Type: "array", Item: "FulfillmentOrder"},
					},
				},
			},
			"customers": {
				Description: "Customers",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:       "GET",
						Path:         "/graphql",
						Description:  "List customers",
						ResponsePath: "data.customers.nodes",
						Params: []spec.Param{
							{Name: "status", Type: "string"},
						},
						Response: spec.ResponseDef{Type: "array", Item: "Customer"},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"Order":            {Fields: []spec.TypeField{{Name: "id", Type: "string"}, {Name: "name", Type: "string"}}},
			"FulfillmentOrder": {Fields: []spec.TypeField{{Name: "id", Type: "string"}, {Name: "status", Type: "string"}}},
			"Customer":         {Fields: []spec.TypeField{{Name: "id", Type: "string"}, {Name: "email", Type: "string"}}},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	ordersContent := generatedCLISourceContaining(t, outputDir, `variables["query"] = flagQuery`)
	assert.Contains(t, ordersContent, `cmd.Flags().StringVar(&flagQuery, "query", "", "Shopify search filter")`)
	assert.Contains(t, ordersContent, `if cmd.Flags().Changed("query") {`)
	assert.Contains(t, ordersContent, `variables["query"] = flagQuery`)

	queriesGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "client", "queries.go"))
	require.NoError(t, err)
	queriesContent := string(queriesGo)
	assert.Contains(t, queriesContent, "query($first: Int!, $after: String, $query: String)")
	assert.Contains(t, queriesContent, "orders(first: $first, after: $after, query: $query)")
	assert.Contains(t, queriesContent, "query($first: Int!, $after: String) {\n  fulfillmentOrders(first: $first, after: $after)")
	assert.Contains(t, queriesContent, "query($last: Int!) {\n  fulfillmentOrders(last: $last)")
	assert.NotContains(t, queriesContent, "before: $before")
	assert.NotContains(t, queriesContent, "fulfillmentOrders(first: $first, after: $after, query: $query)")
	assert.Contains(t, queriesContent, "query {\n  customers {\n")
	assert.NotContains(t, queriesContent, "query()")
	assert.NotContains(t, queriesContent, "customers()")
}

func TestGraphQLFieldSelectionSupportsNestedSelections(t *testing.T) {
	t.Parallel()

	got := graphqlFieldSelection("Order", map[string]spec.TypeDef{
		"Order": {
			Fields: []spec.TypeField{
				{Name: "id", Type: "string"},
				{Name: "totalPriceSet", Type: "object", Selection: "{ shopMoney { amount currencyCode } }"},
				{Name: "customer", Type: "object", Selection: "{ id email }"},
			},
		},
	})

	assert.Equal(t, []string{
		"id",
		"totalPriceSet { shopMoney { amount currencyCode } }",
		"customer { id email }",
	}, got)
}

// TestGenerateGraphQLEndpointPathRendersTemplatedURL guards PR-1's contract:
// when a GraphQL spec sets BaseURL to a templated host and GraphQLEndpointPath
// to a templated path (the Shopify shape), the generated client must build
// the request URL by concatenating BaseURL + GraphQLEndpointPath without
// stripping or normalizing the {var} placeholders. PR-2 will substitute the
// placeholders against env vars at request time; this test simulates that
// substitution to prove the URL the runtime sees would resolve correctly.
//
// The test deliberately builds the spec by hand (instead of going through
// graphql.ParseSDL) because no real-world API in the parser's
// knownGraphQLDefaults table uses a templated host today — Shopify is the
// motivating case but ships outside this repo. Constructing the spec inline
// keeps the test focused on the template plumbing.
func TestGenerateGraphQLEndpointPathRendersTemplatedURL(t *testing.T) {
	t.Parallel()

	const (
		baseURL          = "https://{shop}"
		endpointPath     = "/admin/api/{version}/graphql.json"
		shopValue        = "foo.myshopify.com"
		versionValue     = "2026-04"
		expectedFinalURL = "https://foo.myshopify.com/admin/api/2026-04/graphql.json"
	)

	apiSpec := &spec.APISpec{
		Name:                 "shopify",
		Description:          "Shopify Admin GraphQL (test fixture)",
		Version:              "2026-04",
		BaseURL:              baseURL,
		GraphQLEndpointPath:  endpointPath,
		EndpointTemplateVars: []string{"shop", "version"},
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "X-Shopify-Access-Token",
			EnvVars: []string{"SHOPIFY_ACCESS_TOKEN"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/shopify-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			// isGraphQLSpec gates emission of graphql.go on every list endpoint
			// having Path == "/graphql". The path field is a sentinel for
			// "this resource flows through the GraphQL transport"; it is
			// distinct from GraphQLEndpointPath, which is the URL path the
			// client posts to at runtime.
			"orders": {
				Description: "Orders",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:       "GET",
						Path:         "/graphql",
						Description:  "List orders",
						ResponsePath: "data.orders.nodes",
						Pagination: &spec.Pagination{
							Type:           "cursor",
							LimitParam:     "first",
							CursorParam:    "after",
							NextCursorPath: "data.orders.pageInfo.endCursor",
							HasMoreField:   "data.orders.pageInfo.hasNextPage",
						},
						Response: spec.ResponseDef{Type: "array", Item: "Order"},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"Order": {Fields: []spec.TypeField{
				{Name: "id", Type: "string"},
				{Name: "name", Type: "string"},
			}},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	graphqlGoPath := filepath.Join(outputDir, "internal", "client", "graphql.go")
	graphqlGoBytes, err := os.ReadFile(graphqlGoPath)
	require.NoError(t, err, "graphql.go should be generated for a GraphQL spec")
	graphqlGo := string(graphqlGoBytes)

	// The endpoint path constant must render the templated value verbatim.
	// Anything that strips or pre-resolves the {var} placeholders here would
	// break PR-2's runtime substitution and quietly send requests to the
	// wrong host once a real shop is configured.
	assert.Contains(t, graphqlGo, `const graphqlEndpointPath = "`+endpointPath+`"`,
		"graphql.go must render GraphQLEndpointPath into a const")
	assert.NotContains(t, graphqlGo, `c.Post("/graphql"`,
		"graphql.go must not retain the hardcoded /graphql path after PR-1")
	queryBody := generatedFunctionBody(t, graphqlGo, "func (c *Client) Query(")
	assert.Contains(t, queryBody, "c.PostQueryWithParams(ctx, graphqlEndpointPath",
		"Query must use the read-only POST helper against the rendered constant")
	assert.NotContains(t, queryBody, "c.Post(ctx, graphqlEndpointPath",
		"GraphQL reads must not use the verify-gated POST helper")

	mutateBody := generatedFunctionBody(t, graphqlGo, "func (c *Client) Mutate(")
	assert.Contains(t, mutateBody, "c.Post(ctx, graphqlEndpointPath",
		"GraphQL mutations must stay on the verify-gated POST helper")
	assert.NotContains(t, mutateBody, "c.PostQueryWithParams(ctx, graphqlEndpointPath",
		"GraphQL mutations must not use the read-only POST helper")

	// The config struct must carry the templated BaseURL through unchanged so
	// PR-2 can resolve {shop} against SHOPIFY_SHOP at Load() time without
	// re-deriving the URL shape.
	configGoBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "config", "config.go"))
	require.NoError(t, err)
	assert.Contains(t, string(configGoBytes), `BaseURL: "`+baseURL+`"`,
		"config.go must carry the templated BaseURL into Load()'s defaults")

	// Simulate the runtime URL build: client.do() concatenates BaseURL+path.
	// PR-1 must produce a URL that — once env vars are substituted — points
	// at the real Shopify endpoint. The substitution itself ships in PR-2;
	// here we mimic it inline to prove the structure is right.
	rawURL := baseURL + endpointPath
	resolved := strings.NewReplacer(
		"{shop}", shopValue,
		"{version}", versionValue,
	).Replace(rawURL)
	assert.Equal(t, expectedFinalURL, resolved,
		"BaseURL + GraphQLEndpointPath must resolve to the Shopify Admin endpoint after env substitution")
}

func generatedFunctionBody(t *testing.T, src, signature string) string {
	t.Helper()

	start := strings.Index(src, signature)
	require.NotEqual(t, -1, start, "generated source must contain %s", signature)

	rest := src[start:]
	next := strings.Index(rest[1:], "\nfunc ")
	if next == -1 {
		return rest
	}
	return rest[:next+1]
}

// shopifyTemplateVarsTestSpec returns a Shopify-shape APISpec used by
// EndpointTemplateVars tests. Variable names follow the {upper Name}_{upper
// var} convention: the spec's var name is "api_version" (not "version")
// because the real-world env var is SHOPIFY_API_VERSION; the URL placeholder
// mirrors the var name so both sides line up.
func shopifyTemplateVarsTestSpec() *spec.APISpec {
	return &spec.APISpec{
		Name:                 "shopify",
		Description:          "Shopify Admin GraphQL (test fixture)",
		Version:              "2026-04",
		BaseURL:              "https://{shop}",
		GraphQLEndpointPath:  "/admin/api/{api_version}/graphql.json",
		EndpointTemplateVars: []string{"shop", "api_version"},
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "X-Shopify-Access-Token",
			EnvVars: []string{"SHOPIFY_ACCESS_TOKEN"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/shopify-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"orders": {
				Description: "Orders",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:       "GET",
						Path:         "/graphql",
						Description:  "List orders",
						ResponsePath: "data.orders.nodes",
						Pagination: &spec.Pagination{
							Type:           "cursor",
							LimitParam:     "first",
							CursorParam:    "after",
							NextCursorPath: "data.orders.pageInfo.endCursor",
							HasMoreField:   "data.orders.pageInfo.hasNextPage",
						},
						Response: spec.ResponseDef{Type: "array", Item: "Order"},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"Order": {Fields: []spec.TypeField{
				{Name: "id", Type: "string"},
				{Name: "name", Type: "string"},
			}},
		},
	}
}

// TestGenerateEndpointTemplateVarsRuntimeSubstitution covers PR-2's contract:
// when a spec declares EndpointTemplateVars, the generated CLI gets a buildURL
// helper that resolves {placeholder} markers against env-backed
// Config.TemplateVars at request time. The test compiles the generated tree
// and runs an injected behavioral test that exercises every required path —
// successful substitution, missing env var (actionable error), and the
// passthrough case where vars is nil. Mirrors the inject-and-go-test pattern
// used by TestGenerateMetaSyncErrorClassification so we exercise the helper
// in its real package context.
func TestGenerateEndpointTemplateVarsRuntimeSubstitution(t *testing.T) {
	t.Parallel()

	apiSpec := shopifyTemplateVarsTestSpec()

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	// url.go must exist; this is where buildURL and templateVarEnvNames live.
	urlGoPath := filepath.Join(outputDir, "internal", "client", "url.go")
	urlGoBytes, err := os.ReadFile(urlGoPath)
	require.NoError(t, err, "url.go should be generated when EndpointTemplateVars is set")
	urlGo := string(urlGoBytes)
	assert.Contains(t, urlGo, "func buildURL(",
		"url.go must define the buildURL helper")
	assert.Regexp(t, `"shop":\s+"SHOPIFY_SHOP"`, urlGo,
		"templateVarEnvNames must wire {shop} to SHOPIFY_SHOP")
	assert.Regexp(t, `"api_version":\s+"SHOPIFY_API_VERSION"`, urlGo,
		"templateVarEnvNames must wire {api_version} to SHOPIFY_API_VERSION")

	// config.go must populate Config.TemplateVars from env at Load() time.
	configGoBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "config", "config.go"))
	require.NoError(t, err)
	configGo := string(configGoBytes)
	assert.Contains(t, configGo, "TemplateVars map[string]string",
		"config struct must carry the TemplateVars map")
	assert.Contains(t, configGo, `cliutil.EnvOverride("SHOPIFY_SHOP")`,
		"config Load() must read SHOPIFY_SHOP from env")
	assert.Contains(t, configGo, `cliutil.EnvOverride("SHOPIFY_API_VERSION")`,
		"config Load() must read SHOPIFY_API_VERSION from env (spec var name 'api_version')")

	// client.go must route requests through buildURL, not the old c.BaseURL+path concat.
	clientGoBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "client", "client.go"))
	require.NoError(t, err)
	clientGo := string(clientGoBytes)
	assert.Contains(t, clientGo, "buildURL(c.BaseURL, path,",
		"client.do() must call buildURL when EndpointTemplateVars is set")
	assert.NotContains(t, clientGo, "targetURL := c.BaseURL + path",
		"client.do() must not retain the raw concat once EndpointTemplateVars is set")
	// Cache key must include the template-var values so two shops never
	// collide on the same path. Without this, a warm SHOPIFY_SHOP=A cache
	// would feed responses to a SHOPIFY_SHOP=B caller.
	assert.Contains(t, clientGo, `c.Config.TemplateVars[name]`,
		"cacheKey must mix template-var values into the cache identity")

	// Compile the generated tree before injecting a behavioral test — a syntax
	// error in url.go.tmpl should surface here, not as a confusing test
	// runner failure.
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")

	// Inject a unit test for buildURL in its real package context. Covers the
	// three acceptance paths from PR-2: full substitution, actionable error
	// for missing env var, and pure passthrough when no placeholders are
	// present. The test file is package-local so it sees buildURL and
	// templateVarEnvNames directly.
	behaviorTest := `package client

import (
	"strings"
	"testing"

	cfgpkg "shopify-pp-cli/internal/config"
	"shopify-pp-cli/internal/cliutil"
)

func TestBuildURLSubstitutes(t *testing.T) {
	vars := map[string]string{
		"shop":        "foo.myshopify.com",
		"api_version": "2026-04",
	}
	got, err := buildURL("https://{shop}", "/admin/api/{api_version}/graphql.json", vars)
	if err != nil {
		t.Fatalf("buildURL: %v", err)
	}
	const want = "https://foo.myshopify.com/admin/api/2026-04/graphql.json"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestBuildURLMissingShopReturnsActionableError(t *testing.T) {
	orig := cliutil.EnvAssignHintGOOS
	t.Cleanup(func() { cliutil.EnvAssignHintGOOS = orig })
	vars := map[string]string{"api_version": "2026-04"}
	check := func(goos, want string, rejectExport bool) {
		t.Helper()
		cliutil.EnvAssignHintGOOS = goos
		_, err := buildURL("https://{shop}", "/admin/api/{api_version}/graphql.json", vars)
		if err == nil {
			t.Fatal("expected error when {shop} cannot be resolved")
		}
		msg := err.Error()
		if !strings.Contains(msg, "SHOPIFY_SHOP not set") {
			t.Errorf("%s error must name SHOPIFY_SHOP; got %q", goos, msg)
		}
		if !strings.Contains(msg, want) {
			t.Errorf("%s error = %q, want %q", goos, msg, want)
		}
		if rejectExport && strings.Contains(msg, "export SHOPIFY_SHOP") {
			t.Errorf("%s error included export: %q", goos, msg)
		}
	}
	check("linux", "export SHOPIFY_SHOP=<value>", false)
	check("darwin", "export SHOPIFY_SHOP=<value>", false)
	check("windows", "$env:SHOPIFY_SHOP = \"<value>\"", true)
}

func TestBuildURLPassthroughWhenNoPlaceholders(t *testing.T) {
	got, err := buildURL("https://api.example.com", "/v1/items", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	const want = "https://api.example.com/v1/items"
	if got != want {
		t.Errorf("got %q, want %q (no substitution should be attempted)", got, want)
	}
}

func TestBuildURLSubstitutesTemplatedSchemeAndHost(t *testing.T) {
	templateVarEnvNames["protocol"] = "SHOPIFY_PROTOCOL"
	templateVarEnvNames["host"] = "SHOPIFY_HOST"
	t.Cleanup(func() {
		delete(templateVarEnvNames, "protocol")
		delete(templateVarEnvNames, "host")
	})

	vars := map[string]string{
		"protocol": "http",
		"host":     "localhost:41184",
	}
	got, err := buildURL("{protocol}://{host}", "/notes", vars)
	if err != nil {
		t.Fatalf("buildURL: %v", err)
	}
	const want = "http://localhost:41184/notes"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	for _, tc := range []struct {
		name    string
		vars    map[string]string
		wantErr string
	}{
		{
			name:    "missing protocol",
			vars:    map[string]string{"host": "localhost:41184"},
			wantErr: "SHOPIFY_PROTOCOL not set",
		},
		{
			name:    "missing host",
			vars:    map[string]string{"protocol": "http"},
			wantErr: "SHOPIFY_HOST not set",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := buildURL("{protocol}://{host}", "/notes", tc.vars)
			if err == nil {
				t.Fatal("expected missing template variable error")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("expected error to contain %q; got %q", tc.wantErr, err.Error())
			}
		})
	}
}

func TestBuildURLEmptyVarValueIsTreatedAsUnset(t *testing.T) {
	// An env var that exists but is empty must produce the same actionable
	// error as one that's not set — otherwise a stray "export FOO=" silently
	// sends requests to literal "{foo}" URLs.
	vars := map[string]string{"shop": "", "api_version": "2026-04"}
	_, err := buildURL("https://{shop}", "/admin/api/{api_version}/graphql.json", vars)
	if err == nil {
		t.Fatal("expected error when {shop} value is empty")
	}
	if !strings.Contains(err.Error(), "SHOPIFY_SHOP") {
		t.Errorf("expected error to name SHOPIFY_SHOP; got %q", err.Error())
	}
}

// TestCacheKeyIncludesTemplateVars guards the per-tenant isolation contract:
// the same path under two different shops must produce two different cache
// keys, and flipping a value back to unset must miss the warm cache.
func TestCacheKeyIncludesTemplateVars(t *testing.T) {
	mk := func(shop, ver string) *Client {
		cfg := &cfgpkg.Config{TemplateVars: map[string]string{}}
		if shop != "" {
			cfg.TemplateVars["shop"] = shop
		}
		if ver != "" {
			cfg.TemplateVars["api_version"] = ver
		}
		return &Client{Config: cfg}
	}

	keyA := mk("storeA.myshopify.com", "2026-04").cacheKey("/v1/orders", nil)
	keyB := mk("storeB.myshopify.com", "2026-04").cacheKey("/v1/orders", nil)
	if keyA == keyB {
		t.Fatalf("cacheKey collided across shops: storeA and storeB share %q", keyA)
	}
	keyEmpty := mk("", "2026-04").cacheKey("/v1/orders", nil)
	if keyEmpty == keyA {
		t.Fatalf("cacheKey collided when SHOPIFY_SHOP unset matched a warm shop value: both produced %q", keyA)
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "client", "url_behavior_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(behaviorTest), 0o644))
	runGoCommand(t, outputDir, "test", "./internal/client", "-run", "TestBuildURL")
}

func TestGenerateInfersEndpointTemplateVarsFromBaseURL(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("tenant-api")
	apiSpec.BaseURL = "https://{tenant}.api.example.com"
	require.Empty(t, apiSpec.EndpointTemplateVars)

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.Equal(t, []string{"tenant"}, apiSpec.EndpointTemplateVars)
	require.NoError(t, gen.Generate())

	_, err := os.Stat(filepath.Join(outputDir, "internal", "client", "url.go"))
	require.NoError(t, err, "url.go should be generated when BaseURL contains a placeholder")

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

// TestGenerateEndpointTemplateVarsVerifyPlaceholderFallback covers the
// PRINTING_PRESS_VERIFY=1 fallback in config.Load(): when a spec declares
// EndpointTemplateVars and the runtime env var (e.g. SHOPIFY_SHOP) is unset,
// verify mode must seed Config.TemplateVars with a "<name>_placeholder" so
// dry-run / validate-narrative / dogfood legs reach Cobra. Production
// behavior — the actionable unset-variable error from buildURL — must stay
// unchanged when verify mode is off.
func TestGenerateEndpointTemplateVarsVerifyPlaceholderFallback(t *testing.T) {
	t.Parallel()

	apiSpec := shopifyTemplateVarsTestSpec()
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	configGoBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "config", "config.go"))
	require.NoError(t, err)
	configGo := string(configGoBytes)
	assert.Contains(t, configGo, `os.Getenv("PRINTING_PRESS_VERIFY") == "1"`,
		"config Load() must consult PRINTING_PRESS_VERIFY for the template-var fallback")
	assert.Contains(t, configGo, `cfg.TemplateVars["shop"] = "shop_placeholder"`,
		"config Load() must seed the {shop} placeholder under verify mode")
	assert.Contains(t, configGo, `cfg.TemplateVars["api_version"] = "api_version_placeholder"`,
		"config Load() must seed the {api_version} placeholder under verify mode")

	// Behavioral coverage: the Load() helper must populate TemplateVars only
	// when verify mode is on, and a real env var must always win over the
	// placeholder so production runs are unaffected. The injected `go test`
	// run also serves as the compile check — a template-emitted syntax error
	// in config.go surfaces as a build failure here.
	runGoCommand(t, outputDir, "mod", "tidy")
	behaviorTest := `package config

import (
	"path/filepath"
	"testing"
)

func clearTemplateEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{"SHOPIFY_SHOP", "SHOPIFY_API_VERSION", "PRINTING_PRESS_VERIFY"} {
		t.Setenv(name, "")
	}
}

func TestLoadTemplateVarsVerifyPlaceholder(t *testing.T) {
	clearTemplateEnv(t)
	t.Setenv("PRINTING_PRESS_VERIFY", "1")

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.TemplateVars["shop"]; got != "shop_placeholder" {
		t.Errorf("TemplateVars[\"shop\"] = %q, want \"shop_placeholder\"", got)
	}
	if got := cfg.TemplateVars["api_version"]; got != "api_version_placeholder" {
		t.Errorf("TemplateVars[\"api_version\"] = %q, want \"api_version_placeholder\"", got)
	}
}

func TestLoadTemplateVarsProductionUnchanged(t *testing.T) {
	clearTemplateEnv(t)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if v, ok := cfg.TemplateVars["shop"]; ok {
		t.Errorf("TemplateVars[\"shop\"] should be absent without verify mode; got %q", v)
	}
	if v, ok := cfg.TemplateVars["api_version"]; ok {
		t.Errorf("TemplateVars[\"api_version\"] should be absent without verify mode; got %q", v)
	}
}

func TestLoadTemplateVarsRealEnvWinsOverPlaceholder(t *testing.T) {
	clearTemplateEnv(t)
	t.Setenv("PRINTING_PRESS_VERIFY", "1")
	t.Setenv("SHOPIFY_SHOP", "real-store.myshopify.com")

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.TemplateVars["shop"]; got != "real-store.myshopify.com" {
		t.Errorf("real env must beat placeholder: TemplateVars[\"shop\"] = %q", got)
	}
	if got := cfg.TemplateVars["api_version"]; got != "api_version_placeholder" {
		t.Errorf("unset companion var should still get placeholder: got %q", got)
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "config", "verify_placeholder_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(behaviorTest), 0o644))
	runGoCommand(t, outputDir, "test", "./internal/config", "-run", "TestLoadTemplateVars")
}

// freshserviceTemplateVarsTestSpec returns a Freshservice-shape APISpec
// used by EndpointTemplateVars-with-defaults tests. The `{domain}`
// placeholder carries a spec-declared default so config.Load can fall
// back to a real URL when the user's env var is unset.
func freshserviceTemplateVarsTestSpec() *spec.APISpec {
	return &spec.APISpec{
		Name:                        "freshservice",
		Description:                 "Freshservice (test fixture)",
		Version:                     "v2",
		BaseURL:                     "https://{domain}/api/v2",
		EndpointTemplateVars:        []string{"domain"},
		EndpointTemplateVarDefaults: map[string]string{"domain": "yourcompany.freshservice.com"},
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "X-Api-Key",
			EnvVars: []string{"FRESHSERVICE_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/freshservice-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"tickets": {
				Description: "Tickets",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:       "GET",
						Path:         "/tickets",
						Description:  "List tickets",
						ResponsePath: "tickets",
						Response:     spec.ResponseDef{Type: "array", Item: "Ticket"},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"Ticket": {Fields: []spec.TypeField{
				{Name: "id", Type: "string"},
				{Name: "subject", Type: "string"},
			}},
		},
	}
}

// TestGenerateEndpointTemplateVarsDefaultFallback covers the multi-tenant
// base-URL substitution path. When servers[0].url declares a `{var}`
// placeholder with a `default:` value, config.Load must:
//   - substitute the env-var value (normalized) into Config.TemplateVars
//     when the env var is set,
//   - keep a value already stored in template_vars when the env var is unset, and
//   - fall back to the spec-declared default only when neither is set,
//
// so doctor and verify probe a real-shaped URL instead of one with a
// literal {domain} in it. The normalizer strips scheme + trailing slash
// because users routinely paste browser-bar URLs into shell exports. A later
// save must persist the saved host, not the spec default.
func TestGenerateEndpointTemplateVarsDefaultFallback(t *testing.T) {
	t.Parallel()

	apiSpec := freshserviceTemplateVarsTestSpec()
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	configGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "config", "config.go"))
	require.NoError(t, err)
	configGoStr := string(configGo)
	assert.Contains(t, configGoStr, `cfg.TemplateVars["domain"] = "yourcompany.freshservice.com"`,
		"config.Load must bake the spec default as the env-var-unset fallback")
	assert.Contains(t, configGoStr, `strings.TrimSpace(cfg.TemplateVars["domain"]) == ""`,
		"a value already stored in template_vars must win over the spec default")
	assert.Contains(t, configGoStr, "normalizeEndpointTemplateValue",
		"config.go must emit the normalizer helper when a server-URL default is present")
	assert.NotContains(t, configGoStr, `BaseURL: "https://yourcompany.freshservice.com/api/v2"`,
		"BaseURL must keep the {domain} placeholder, not bake the default into the constant")
	assert.Contains(t, configGoStr, `BaseURL: "https://{domain}/api/v2"`,
		"BaseURL constant must carry the placeholder for runtime substitution")

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")

	behaviorTest := `package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func clearFreshserviceEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"FRESHSERVICE_DOMAIN", "FRESHSERVICE_BASE_URL", "FRESHSERVICE_CONFIG", "PRINTING_PRESS_VERIFY"} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
}

func TestLoadDomainDefaultFallback(t *testing.T) {
	clearFreshserviceEnv(t)
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.TemplateVars["domain"]; got != "yourcompany.freshservice.com" {
		t.Errorf("unset env var should fall back to spec default; got %q", got)
	}
}

func TestLoadDomainEnvVarOverridesDefault(t *testing.T) {
	clearFreshserviceEnv(t)
	t.Setenv("FRESHSERVICE_DOMAIN", "acme.freshservice.com")
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.TemplateVars["domain"]; got != "acme.freshservice.com" {
		t.Errorf("env var should beat default; got %q", got)
	}
}

func TestLoadDomainSavedValueBeatsSpecDefault(t *testing.T) {
	clearFreshserviceEnv(t)
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	body := "[template_vars]\ndomain = \"acme.freshservice.com\"\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.TemplateVars["domain"]; got != "acme.freshservice.com" {
		t.Fatalf("saved template var = %q, want acme.freshservice.com", got)
	}
	if err := cfg.save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "acme.freshservice.com") {
		t.Fatalf("save dropped the saved host:\n%s", text)
	}
	if strings.Contains(text, "yourcompany.freshservice.com") {
		t.Fatalf("save persisted the spec default:\n%s", text)
	}
	again, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := again.TemplateVars["domain"]; got != "acme.freshservice.com" {
		t.Fatalf("reload template var = %q, want acme.freshservice.com", got)
	}
}

func TestLoadDomainBlankSavedValueUsesSpecDefault(t *testing.T) {
	clearFreshserviceEnv(t)
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfgPath, []byte("[template_vars]\ndomain = \"   \"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.TemplateVars["domain"]; got != "yourcompany.freshservice.com" {
		t.Fatalf("blank saved value = %q, want spec default", got)
	}
}

func TestLoadDomainEnvBeatsSavedValue(t *testing.T) {
	clearFreshserviceEnv(t)
	t.Setenv("FRESHSERVICE_DOMAIN", "https://from-env.freshservice.com/")
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfgPath, []byte("[template_vars]\ndomain = \"acme.freshservice.com\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.TemplateVars["domain"]; got != "from-env.freshservice.com" {
		t.Fatalf("env var = %q, want normalized env host", got)
	}
}

func TestLoadDomainNormalizesPastedURL(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"acme.freshservice.com", "acme.freshservice.com"},
		{"https://acme.freshservice.com", "acme.freshservice.com"},
		{"https://acme.freshservice.com/", "acme.freshservice.com"},
		{"http://acme.freshservice.com//", "acme.freshservice.com"},
		{"  acme.freshservice.com  ", "acme.freshservice.com"},
		{"HTTPS://acme.freshservice.com", "acme.freshservice.com"},
		{"Https://acme.freshservice.com/", "acme.freshservice.com"},
		{"HTTP://acme.freshservice.com", "acme.freshservice.com"},
	}
	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			clearFreshserviceEnv(t)
			t.Setenv("FRESHSERVICE_DOMAIN", tc.input)
			cfgPath := filepath.Join(t.TempDir(), "config.toml")
			cfg, err := Load(cfgPath)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got := cfg.TemplateVars["domain"]; got != tc.want {
				t.Errorf("Load(%q): TemplateVars[\"domain\"] = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "config", "domain_fallback_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(behaviorTest), 0o644))
	runGoCommand(t, outputDir, "test", "./internal/config", "-run", "TestLoadDomain")

	clientTest := strings.ReplaceAll(`package client

import (
	"os"
	"path/filepath"
	"testing"

	cfgpkg "__MODULE__/internal/config"
)

func TestRequestURLUsesSavedDomain(t *testing.T) {
	t.Setenv("FRESHSERVICE_DOMAIN", "")
	t.Setenv("FRESHSERVICE_BASE_URL", "")
	t.Setenv("FRESHSERVICE_CONFIG", "")
	t.Setenv("PRINTING_PRESS_VERIFY", "")
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfgPath, []byte("[template_vars]\ndomain = \"acme.freshservice.com\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := cfgpkg.Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	got, err := buildURL(cfg.BaseURL, "/tickets", cfg.TemplateVars)
	if err != nil {
		t.Fatalf("buildURL: %v", err)
	}
	const want = "https://acme.freshservice.com/api/v2/tickets"
	if got != want {
		t.Fatalf("request URL = %q, want %q", got, want)
	}
}
`, "__MODULE__", generatedModulePath(t, outputDir))
	clientTestPath := filepath.Join(outputDir, "internal", "client", "saved_domain_url_test.go")
	require.NoError(t, os.WriteFile(clientTestPath, []byte(clientTest), 0o644))
	runGoCommand(t, outputDir, "test", "./internal/client", "-run", "TestRequestURLUsesSavedDomain", "-count=1")
}

// TestGenerateEndpointTemplateDefaultIsEscaped guards against a malicious
// or hand-edited OpenAPI spec whose server-variable default contains Go
// string-literal syntax (a stray double quote, backslash, or newline).
// Without proper %q escaping the generator emits invalid Go and the
// printed CLI fails to compile — or worse, the default becomes a vector
// for injecting Go statements into config.Load() that run on every CLI
// invocation.
func TestGenerateEndpointTemplateDefaultIsEscaped(t *testing.T) {
	t.Parallel()

	apiSpec := freshserviceTemplateVarsTestSpec()
	apiSpec.EndpointTemplateVarDefaults = map[string]string{
		"domain": `evil"; os.Exit(1); //`,
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	configGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "config", "config.go"))
	require.NoError(t, err)
	got := string(configGo)
	assert.Contains(t, got, `cfg.TemplateVars["domain"] = "evil\"; os.Exit(1); //"`,
		"%q escaping must quote internal double quotes so the default can never close the Go string literal")
	assert.NotContains(t, got, `cfg.TemplateVars["domain"] = "evil"; os.Exit(1); //`,
		"unescaped emission would close the string and execute os.Exit on every Load")

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

// TestGenerateNoEndpointTemplateVarsByteCompat guards the byte-compat
// promise: a spec that doesn't declare EndpointTemplateVars must regenerate
// without url.go and with the original c.BaseURL+path concat in client.do().
// Adding url.go to every printed CLI would silently bump file counts in
// downstream library mirrors; this test catches that regression.
func TestGenerateNoEndpointTemplateVarsByteCompat(t *testing.T) {
	t.Parallel()

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "loops.yaml"))
	require.NoError(t, err)
	require.Empty(t, apiSpec.EndpointTemplateVars,
		"loops fixture must keep EndpointTemplateVars empty for the byte-compat case")

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())
	require.Empty(t, apiSpec.SyncPathContextVars,
		"loops fixture must not invent sync path-context vars from ordinary path params")

	_, err = os.Stat(filepath.Join(outputDir, "internal", "client", "url.go"))
	assert.True(t, os.IsNotExist(err),
		"url.go must NOT be emitted for specs without EndpointTemplateVars; got err=%v", err)

	clientGoBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "client", "client.go"))
	require.NoError(t, err)
	clientGo := string(clientGoBytes)
	assert.Contains(t, clientGo, "targetURL := c.BaseURL + path",
		"client.do() must keep the raw concat when EndpointTemplateVars is empty")
	assert.NotContains(t, clientGo, "buildURL(",
		"client.do() must not call buildURL when EndpointTemplateVars is empty")

	configGoBytes, err := os.ReadFile(filepath.Join(outputDir, "internal", "config", "config.go"))
	require.NoError(t, err)
	configGo := string(configGoBytes)
	assert.NotContains(t, configGo, "TemplateVars",
		"config struct must not carry TemplateVars when EndpointTemplateVars is empty")

	// --path-context is profiler-driven: emitting it on a plain API would
	// add a flag with nothing to substitute and bloat the help surface for
	// every printed CLI that does not need it (#1332).
	syncGoPath := filepath.Join(outputDir, "internal", "cli", "sync.go")
	if syncGoBytes, syncErr := os.ReadFile(syncGoPath); syncErr == nil {
		syncGo := string(syncGoBytes)
		assert.NotContains(t, syncGo, "path-context",
			"sync must not emit --path-context when EndpointTemplateVars is empty")
		assert.NotContains(t, syncGo, "pathContextFlags",
			"sync must not declare pathContextFlags when EndpointTemplateVars is empty")
	}
}

// TestGenerateResourceBaseURLOverrideRoutesToOverrideHost — Open-Meteo
// shape: top-level BaseURL points at api.open-meteo.com, but the
// geocoding resource lives at geocoding-api.open-meteo.com. The
// generated handler must emit the override host into `path` so the
// client's absolute-URL branch routes the request to the right host.
//
// Each resource carries two endpoints so the generator emits per-
// endpoint handler files instead of promoting them to top-level
// commands (single-endpoint resources are inlined into a promoted
// command, which would skip the per-endpoint file emit path).
func TestGenerateResourceBaseURLOverrideRoutesToOverrideHost(t *testing.T) {
	t.Parallel()
	apiSpec := minimalSpec("multihost")
	apiSpec.BaseURL = "https://api.example.com/v1"
	apiSpec.Resources["forecast"] = spec.Resource{
		Description: "Weather forecast",
		Endpoints: map[string]spec.Endpoint{
			"now":    {Method: "GET", Path: "/forecast", Description: "Current"},
			"hourly": {Method: "GET", Path: "/forecast/hourly", Description: "Hourly"},
		},
	}
	apiSpec.Resources["geocoding"] = spec.Resource{
		Description: "Geocoding lookup",
		BaseURL:     "https://geocoding-api.example.com/v1",
		Endpoints: map[string]spec.Endpoint{
			"search":  {Method: "GET", Path: "/search", Description: "Search"},
			"reverse": {Method: "GET", Path: "/reverse", Description: "Reverse"},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	// The geocoding handler emits the absolute URL into `path`.
	geoHandler, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "geocoding_search.go"))
	require.NoError(t, err)
	assert.Contains(t, string(geoHandler), `path := "https://geocoding-api.example.com/v1/search"`,
		"geocoding handler must emit the absolute URL into path")

	// The forecast handler keeps the relative path (no override on this resource).
	fcHandler, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "forecast_now.go"))
	require.NoError(t, err)
	assert.Contains(t, string(fcHandler), `path := "/forecast"`,
		"forecast handler must keep the relative path when its resource has no override")

	// The client emits the absolute-URL branch + isAbsoluteURL helper.
	clientGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "client", "client.go"))
	require.NoError(t, err)
	assert.Contains(t, string(clientGo), "func isAbsoluteURL(path string) bool",
		"client must emit isAbsoluteURL helper when at least one resource has a BaseURL override")
	assert.Contains(t, string(clientGo), "if isAbsoluteURL(path) {",
		"client.do() must branch on isAbsoluteURL")

	// Typed MCP endpoint tools must use the same effective path as the CLI
	// command. The cobratree walker skips pp:endpoint commands, so a raw
	// endpoint-mirror tool with "/search" would route agents to the spec-level
	// BaseURL instead of the resource override host.
	mcpTools, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "tools.go"))
	require.NoError(t, err)
	mcpToolsStr := string(mcpTools)
	assert.Contains(t, mcpToolsStr, `makeAPIHandler("GET", "https://geocoding-api.example.com/v1/search", true, false`,
		"geocoding MCP endpoint mirror must emit the absolute override URL")
	assert.Contains(t, mcpToolsStr, `makeAPIHandler("GET", "/forecast", true, false`,
		"forecast MCP endpoint mirror must keep the relative path when its resource has no override")

	// Must compile.
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

// TestGenerateSubResourceInheritsParentBaseURL — a sub-resource without
// its own BaseURL inherits the parent resource's override. An explicit
// sub-resource override takes precedence.
func TestGenerateSubResourceInheritsParentBaseURL(t *testing.T) {
	t.Parallel()
	apiSpec := minimalSpec("multihost-sub")
	apiSpec.BaseURL = "https://api.example.com/v1"
	apiSpec.Resources["geocoding"] = spec.Resource{
		Description: "Geocoding",
		BaseURL:     "https://geocoding-api.example.com/v1",
		SubResources: map[string]spec.Resource{
			// Inherits parent override.
			"city": {
				Description: "City lookup",
				Endpoints: map[string]spec.Endpoint{
					"get": {Method: "GET", Path: "/city", Description: "Get"},
				},
			},
			// Explicit override beats parent.
			"reverse": {
				Description: "Reverse geocoding",
				BaseURL:     "https://reverse-api.example.com/v1",
				Endpoints: map[string]spec.Endpoint{
					"get": {Method: "GET", Path: "/reverse", Description: "Get"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	cityHandler, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "geocoding_city_get.go"))
	require.NoError(t, err)
	assert.Contains(t, string(cityHandler), `path := "https://geocoding-api.example.com/v1/city"`,
		"sub-resource without its own BaseURL must inherit the parent's override")

	reverseHandler, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "geocoding_reverse_get.go"))
	require.NoError(t, err)
	assert.Contains(t, string(reverseHandler), `path := "https://reverse-api.example.com/v1/reverse"`,
		"sub-resource with its own BaseURL must use its own override")

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

func TestGenerateEndpointBaseURLOverrideRoutesToOverrideHost(t *testing.T) {
	t.Parallel()
	apiSpec := minimalSpec("endpoint-multihost")
	apiSpec.BaseURL = "https://api.example.com/v1"
	apiSpec.Resources["forecast"] = spec.Resource{
		Description: "Weather forecast",
		Endpoints: map[string]spec.Endpoint{
			"now": {Method: "GET", Path: "/forecast", Description: "Current"},
			"geocode": {
				Method:      "GET",
				Path:        "/search",
				BaseURL:     "https://geocoding-api.example.com/v1",
				Description: "Geocode",
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	geoHandler, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "forecast_geocode.go"))
	require.NoError(t, err)
	assert.Contains(t, string(geoHandler), `path := "https://geocoding-api.example.com/v1/search"`,
		"endpoint override must emit the absolute URL into path")

	fcHandler, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "forecast_now.go"))
	require.NoError(t, err)
	assert.Contains(t, string(fcHandler), `path := "/forecast"`,
		"sibling endpoint without override must keep the relative path")

	mcpTools, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "tools.go"))
	require.NoError(t, err)
	assert.Contains(t, string(mcpTools), `makeAPIHandler("GET", "https://geocoding-api.example.com/v1/search", true, false`,
		"typed MCP endpoint tool must use the endpoint override URL")
}

// TestGenerateNoResourceBaseURLOverrideByteCompat — specs without any
// per-resource BaseURL override must regenerate without the
// isAbsoluteURL helper or the absolute-URL branch in client.do().
// Mirrors the EndpointTemplateVars byte-compat guarantee at the
// resource level.
func TestGenerateNoResourceBaseURLOverrideByteCompat(t *testing.T) {
	t.Parallel()
	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "loops.yaml"))
	require.NoError(t, err)
	for _, r := range apiSpec.Resources {
		require.Empty(t, r.BaseURL,
			"loops fixture must keep resource BaseURL empty for the byte-compat case")
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	clientGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "client", "client.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(clientGo), "isAbsoluteURL",
		"client.go must not carry the isAbsoluteURL helper when no resource has a BaseURL override")
	assert.Contains(t, string(clientGo), "targetURL := c.BaseURL + path",
		"client.do() must keep the raw concat when no resource has a BaseURL override")
}

// TestGenerateResourceBaseURLTrailingSlashTrimmed — the most likely
// spec-author mistake is `base_url: "https://api.example.com/v1/"`
// (trailing slash) paired with `endpoints[].path: "/search"` (leading
// slash). Without normalization the emitted handler concatenates to
// `https://api.example.com/v1//search`. Trim trailing slash off
// the override at the data-passing site so spec authors don't have
// to memorize the convention.
func TestGenerateResourceBaseURLTrailingSlashTrimmed(t *testing.T) {
	t.Parallel()
	apiSpec := minimalSpec("trailingslash")
	apiSpec.Resources["geocoding"] = spec.Resource{
		Description: "Geocoding lookup",
		BaseURL:     "https://geocoding-api.example.com/v1/",
		Endpoints: map[string]spec.Endpoint{
			"search":  {Method: "GET", Path: "/search", Description: "Search"},
			"reverse": {Method: "GET", Path: "/reverse", Description: "Reverse"},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	geoHandler, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "geocoding_search.go"))
	require.NoError(t, err)
	assert.Contains(t, string(geoHandler), `path := "https://geocoding-api.example.com/v1/search"`,
		"trailing slash on the override must be trimmed before concatenation")
	assert.NotContains(t, string(geoHandler), `path := "https://geocoding-api.example.com/v1//search"`,
		"double slash from base+path concat must not leak into the generated handler")
}

// TestGenerateResourceBaseURLWithEndpointTemplateVars — confirms
// per-resource BaseURL composes correctly with EndpointTemplateVars.
// A resource declares both a templated host (`{shop}` resolved from
// env at runtime) and a fixed override host. The generator emits the
// templated absolute URL into `path`; the client's buildURL substitutes
// the placeholder before the request fires.
func TestGenerateResourceBaseURLWithEndpointTemplateVars(t *testing.T) {
	t.Parallel()
	apiSpec := minimalSpec("multitenant-multihost")
	apiSpec.BaseURL = "https://{shop}.api.example.com/v1"
	apiSpec.EndpointTemplateVars = []string{"shop"}
	apiSpec.Resources["storefront"] = spec.Resource{
		Description: "Storefront API on a per-tenant host",
		BaseURL:     "https://{shop}.storefront-api.example.com/v1",
		Endpoints: map[string]spec.Endpoint{
			"products":    {Method: "GET", Path: "/products", Description: "List products"},
			"collections": {Method: "GET", Path: "/collections", Description: "List collections"},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	// Handler emits the override host with the placeholder intact;
	// resolution happens in the client at request time.
	handler, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "storefront_products.go"))
	require.NoError(t, err)
	assert.Contains(t, string(handler),
		`path := "https://{shop}.storefront-api.example.com/v1/products"`,
		"override host with {placeholder} markers must flow into path verbatim")

	// Client emits both the EndpointTemplateVars resolution AND the
	// absolute-URL detection — the combined branch goes through
	// `buildURL("", path, endpointVars)` for absolute paths.
	clientGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "client", "client.go"))
	require.NoError(t, err)
	clientStr := string(clientGo)
	assert.Contains(t, clientStr, "func isAbsoluteURL(path string) bool",
		"isAbsoluteURL helper must be emitted")
	assert.Contains(t, clientStr, `buildURL("", path, endpointVars)`,
		"absolute-URL branch must call buildURL with empty BaseURL so {placeholder} markers in path still substitute")

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

// TestGenerateResourceBaseURLOverrideRoutesAgentDispatchSurfaces covers MCP
// surfaces that execute through generated registries instead of Cobra
// commands. The CLI command templates already prepend Resource.BaseURL; these
// registries must do the same or agents route overridden resources to the
// wrong host.
func TestGenerateResourceBaseURLOverrideRoutesAgentDispatchSurfaces(t *testing.T) {
	t.Parallel()
	apiSpec := minimalSpec("multihost-agent")
	apiSpec.BaseURL = "https://api.example.com/v1"
	apiSpec.Resources["geocoding"] = spec.Resource{
		Description: "Geocoding lookup",
		BaseURL:     "https://geocoding-api.example.com/v1",
		Endpoints: map[string]spec.Endpoint{
			"search": {
				Method:      "GET",
				Path:        "/search",
				Description: "Search",
				Params: []spec.Param{
					{Name: "q", Type: "string", Required: true, Description: "query"},
				},
			},
			"reverse": {Method: "GET", Path: "/reverse", Description: "Reverse"},
		},
	}
	apiSpec.MCP = spec.MCPConfig{
		Orchestration: "code",
		Intents: []spec.Intent{
			{
				Name:        "geocode",
				Description: "Geocode a query",
				Params: []spec.IntentParam{
					{Name: "q", Type: "string", Required: true, Description: "query"},
				},
				Steps: []spec.IntentStep{
					{
						Endpoint: "geocoding.search",
						Bind:     map[string]string{"q": "${input.q}"},
						Capture:  "results",
					},
				},
				Returns: "results",
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	codeOrch, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "code_orch.go"))
	require.NoError(t, err)
	assert.Regexp(t, `Path:\s+"https://geocoding-api\.example\.com/v1/search"`, string(codeOrch),
		"code-orchestration execute must use the effective resource override URL")

	intents, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "intents.go"))
	require.NoError(t, err)
	assert.Contains(t, string(intents), `"geocoding.search": {method: "GET", path: "https://geocoding-api.example.com/v1/search"}`,
		"intent dispatch must use the effective resource override URL")

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

// TestGenerateMCPMainSmallAPIDefaultsHTTP confirms that a small-API spec
// (typed-endpoint count at or below spec.DefaultRemoteTransportEndpointThreshold)
// with no mcp: block gets http compiled in alongside stdio. The default lifts
// mcp_remote_transport from 5/10 to 10/10 at zero cost: there's no extra tool,
// no extra agent-context overhead, and the same binary can now reach
// cloud-hosted agents that cannot spawn a subprocess. Issue #1603.
func TestGenerateMCPMainSmallAPIDefaultsHTTP(t *testing.T) {
	t.Parallel()

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "loops.yaml"))
	require.NoError(t, err)
	require.Empty(t, apiSpec.MCP.Transport, "baseline loops spec should not declare MCP transports")
	require.LessOrEqual(t, apiSpec.TypedEndpointCount(), spec.DefaultRemoteTransportEndpointThreshold,
		"loops fixture must stay small enough to exercise the auto-http default")

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	mainPath := filepath.Join(outputDir, "cmd", naming.MCP(apiSpec.Name), "main.go")
	data, err := os.ReadFile(mainPath)
	require.NoError(t, err)
	body := string(data)

	for _, want := range []string{
		`"flag"`,
		`"strings"`,
		`server.ServeStdio(s)`,
		`server.NewStreamableHTTPServer(s)`,
		`flag.String("transport"`,
		`PP_MCP_TRANSPORT`,
		`requireHTTPCallerToken()`,
		`requireBearerAuth(`,
		`requireTLSForNonLoopback(`,
		`flag.String("tls-cert"`,
		`flag.String("tls-key"`,
	} {
		assert.Contains(t, body, want, "small-API auto-http default should emit %q", want)
	}
	assertMCPMainUsesVersionVar(t, body)
}

// TestGenerateMCPMainExplicitStdioOnlyHonored covers the negative half of
// the issue #1603 acceptance criteria: an explicit `mcp.transport: [stdio]`
// is honored even at small endpoint counts. The auto-http default only fires
// when the field is empty; an opt-out should not be silently overridden.
func TestGenerateMCPMainExplicitStdioOnlyHonored(t *testing.T) {
	t.Parallel()

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "loops.yaml"))
	require.NoError(t, err)
	apiSpec.MCP = spec.MCPConfig{Transport: []string{"stdio"}}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	mainPath := filepath.Join(outputDir, "cmd", naming.MCP(apiSpec.Name), "main.go")
	data, err := os.ReadFile(mainPath)
	require.NoError(t, err)
	body := string(data)

	assert.Contains(t, body, "server.ServeStdio(s)", "explicit stdio-only spec must still call ServeStdio")
	assert.NotContains(t, body, "flag.String", "explicit stdio-only spec must not pull in the flag package")
	assert.NotContains(t, body, "NewStreamableHTTPServer", "explicit stdio-only spec must not reference the HTTP transport")
	assert.NotContains(t, body, "PP_MCP_TRANSPORT", "explicit stdio-only spec must not reference the transport env override")
	assert.NotContains(t, body, "requireHTTPCallerToken")
	_, err = os.Stat(filepath.Join(outputDir, "cmd", naming.MCP(apiSpec.Name), "http_auth_test.go"))
	assert.True(t, os.IsNotExist(err), "stdio-only spec must not emit HTTP auth tests")
	assertMCPMainUsesVersionVar(t, body)
}

// TestGenerateMCPMainLargeAPIDefaultsCodeOrchestration confirms that large
// APIs with no explicit orchestration mode get the Cloudflare MCP pattern by
// default: remote-capable transport plus the thin search/read surface.
func TestGenerateMCPMainLargeAPIDefaultsCodeOrchestration(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:      "demo",
		BaseURL:   "https://api.example.com",
		Auth:      spec.AuthConfig{Type: "none"},
		Resources: map[string]spec.Resource{},
	}
	// Synthesize an above-threshold typed-endpoint surface.
	r := spec.Resource{Endpoints: map[string]spec.Endpoint{}}
	for i := range spec.DefaultOrchestrationThreshold + 1 {
		name := fmt.Sprintf("get_%d", i)
		r.Endpoints[name] = spec.Endpoint{Method: "GET", Path: fmt.Sprintf("/items/%d", i)}
	}
	apiSpec.Resources["items"] = r
	require.Greater(t, apiSpec.TypedEndpointCount(), spec.DefaultOrchestrationThreshold,
		"synthetic spec must exceed the orchestration threshold")

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	mainPath := filepath.Join(outputDir, "cmd", naming.MCP(apiSpec.Name), "main.go")
	data, err := os.ReadFile(mainPath)
	require.NoError(t, err)
	body := string(data)

	assert.Equal(t, "code", apiSpec.MCP.Orchestration)
	assert.Equal(t, "hidden", apiSpec.MCP.EndpointTools)
	assert.Equal(t, []string{"stdio", "http"}, apiSpec.MCP.Transport)
	assert.Contains(t, body, "server.ServeStdio(s)", "large-API default must still call ServeStdio")
	assert.Contains(t, body, "NewStreamableHTTPServer", "large-API default must auto-enable http transport")

	codeOrchPath := filepath.Join(outputDir, "internal", "mcp", "code_orch.go")
	codeOrch, err := os.ReadFile(codeOrchPath)
	require.NoError(t, err, "code_orch.go must be emitted by the large-API default")
	assert.Contains(t, string(codeOrch), `mcplib.NewTool("demo_search"`)
	assert.Contains(t, string(codeOrch), `mcplib.NewTool("demo_read"`)
	assert.NotContains(t, string(codeOrch), `mcplib.NewTool("demo_execute"`,
		"a read-only spec must not register the mutating execute tool")

	toolsPath := filepath.Join(outputDir, "internal", "mcp", "tools.go")
	toolsData, err := os.ReadFile(toolsPath)
	require.NoError(t, err)
	toolsBody := string(toolsData)
	assert.Contains(t, toolsBody, "RegisterCodeOrchestrationTools(s)")
	assert.NotContains(t, toolsBody, `mcplib.NewTool("items_get_0"`)
}

// TestGenerateMCPMainLargeAPIExplicitEndpointMirrorHonored covers the opt-out
// path for users who deliberately want the raw endpoint mirror past the default
// orchestration threshold.
func TestGenerateMCPMainLargeAPIExplicitEndpointMirrorHonored(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:      "demo",
		BaseURL:   "https://api.example.com",
		Auth:      spec.AuthConfig{Type: "none"},
		MCP:       spec.MCPConfig{Orchestration: "endpoint-mirror"},
		Resources: map[string]spec.Resource{},
	}
	r := spec.Resource{Endpoints: map[string]spec.Endpoint{}}
	for i := range spec.DefaultOrchestrationThreshold + 1 {
		name := fmt.Sprintf("get_%d", i)
		r.Endpoints[name] = spec.Endpoint{Method: "GET", Path: fmt.Sprintf("/items/%d", i)}
	}
	apiSpec.Resources["items"] = r

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	assert.Equal(t, "endpoint-mirror", apiSpec.MCP.Orchestration)
	assert.Empty(t, apiSpec.MCP.EndpointTools)
	assert.Empty(t, apiSpec.MCP.Transport)

	_, err := os.Stat(filepath.Join(outputDir, "internal", "mcp", "code_orch.go"))
	assert.True(t, os.IsNotExist(err), "explicit endpoint-mirror opt-out must not emit code_orch.go")

	mainPath := filepath.Join(outputDir, "cmd", naming.MCP(apiSpec.Name), "main.go")
	data, err := os.ReadFile(mainPath)
	require.NoError(t, err)
	body := string(data)
	assert.Contains(t, body, "server.ServeStdio(s)")
	assert.NotContains(t, body, "NewStreamableHTTPServer")
}

func TestGenerateMCPMainRemoteOptInDefaultsHTTPAddrToLoopback(t *testing.T) {
	t.Parallel()

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "loops.yaml"))
	require.NoError(t, err)
	apiSpec.MCP = spec.MCPConfig{
		Transport: []string{"stdio", "http"},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())
	requireGeneratedCompiles(t, outputDir)

	body := readGeneratedMCPMain(t, outputDir, apiSpec.Name)
	assert.Contains(t, body, `defaultHTTPAddr = "127.0.0.1:7777"`)
	assert.NotContains(t, body, `defaultHTTPAddr = ":7777"`)
	assert.Contains(t, body, "requireHTTPCallerToken()")
	assert.Contains(t, body, `httpTokenEnvVar = "`+naming.EnvPrefix(apiSpec.Name)+`_MCP_HTTP_TOKEN"`)
	_, err = os.Stat(filepath.Join(outputDir, "cmd", naming.MCP(apiSpec.Name), "http_auth_test.go"))
	require.NoError(t, err, "HTTP transport must emit generated HTTP auth tests")
}

// TestGenerateMCPMainRemoteOptIn confirms that declaring mcp.transport: [stdio, http]
// emits a flag-aware main with both transport branches, including the env-based
// default and the custom --addr. Uses a byte-level check on the template
// output rather than parsing the generated AST to match the Share test style.
func TestGenerateMCPMainRemoteOptIn(t *testing.T) {
	t.Parallel()

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "loops.yaml"))
	require.NoError(t, err)
	apiSpec.MCP = spec.MCPConfig{
		Transport: []string{"stdio", "http"},
		Addr:      "0.0.0.0:7777",
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	body := readGeneratedMCPMain(t, outputDir, apiSpec.Name)

	for _, want := range []string{
		`"flag"`,
		`"strings"`,
		`defaultHTTPAddr = "0.0.0.0:7777"`,
		`flag.String("transport"`,
		`flag.String("addr"`,
		`flag.String("tls-cert"`,
		`flag.String("tls-key"`,
		`server.ServeStdio(s)`,
		`server.NewStreamableHTTPServer(s)`,
		`requireHTTPCallerToken()`,
		`requireBearerAuth(`,
		`requireTLSForNonLoopback(`,
		`httpSrv.ListenAndServe()`,
		`PP_MCP_TRANSPORT`,
	} {
		assert.Contains(t, body, want, "remote-opt-in main should contain %q", want)
	}
	assert.NotContains(t, body, "httpSrv.Start(*addr)")
	assertMCPMainUsesVersionVar(t, body)
}

func readGeneratedMCPMain(t *testing.T, outputDir, apiName string) string {
	t.Helper()

	mainPath := filepath.Join(outputDir, "cmd", naming.MCP(apiName), "main.go")
	data, err := os.ReadFile(mainPath)
	require.NoError(t, err)
	return string(data)
}

func assertMCPMainUsesVersionVar(t *testing.T, body string) {
	t.Helper()

	assert.Contains(t, body, `var version = "0.0.0-dev"`)
	assert.Contains(t, body, "server.NewMCPServer(")
	assert.Contains(t, body, "\n\t\tversion,\n\t\tserver.WithToolCapabilities(false),")
	assert.NotContains(t, body, "\n\t\t\"1.0.0\",\n\t\tserver.WithToolCapabilities(false),")
}

// TestGenerateMCPCodeOrchestrationEmitsRegistryTools proves that when the
// spec opts into code-orchestration, the generator emits only the registry
// tools <api>_search, <api>_get, <api>_read, and <api>_execute as MCP tools, covering every
// endpoint via a single registry. This is the thin surface pattern referenced by
// Anthropic's 2026-04-22 post (Cloudflare's ~2,500-endpoint server in ~1K
// tokens).
func TestGenerateMCPCodeOrchestrationEmitsRegistryTools(t *testing.T) {
	t.Parallel()

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "loops.yaml"))
	require.NoError(t, err)
	apiSpec.MCP = spec.MCPConfig{Orchestration: "code"}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	codeOrchPath := filepath.Join(outputDir, "internal", "mcp", "code_orch.go")
	data, err := os.ReadFile(codeOrchPath)
	require.NoError(t, err, "code_orch.go must be emitted when orchestration is code")
	body := string(data)

	for _, want := range []string{
		`func RegisterCodeOrchestrationTools(`,
		`mcplib.NewTool("loops_search"`,
		`mcplib.NewTool("loops_get"`,
		`mcplib.NewTool("loops_read"`,
		`mcplib.NewTool("loops_execute"`,
		`codeOrchEndpoints = []codeOrchEndpoint`,
		`func handleCodeOrchSearch(`,
		`func handleCodeOrchExecute(`,
	} {
		assert.Contains(t, body, want, "code_orch.go missing expected snippet %q", want)
	}
	assert.Contains(t, body, `path = strings.ReplaceAll(path, "{"+p+"}", mcpPathValue(v))`,
		"code orchestration path params must use the shared MCP path-value helper")

	toolsPath := filepath.Join(outputDir, "internal", "mcp", "tools.go")
	toolsData, err := os.ReadFile(toolsPath)
	require.NoError(t, err)
	toolsBody := string(toolsData)
	assert.Contains(t, toolsBody, "RegisterCodeOrchestrationTools(s)",
		"code-orchestration RegisterTools must call RegisterCodeOrchestrationTools")
	assert.NotContains(t, toolsBody, `mcplib.NewTool("contacts_list"`,
		"endpoint-mirror tools must be fully suppressed in code-orch mode")

	// End-to-end: the generated project must compile.
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

func TestGenerateMCPCodeOrchestrationGlobalPathTemplateVars(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:                 "tenant-code-orch",
		Description:          "Tenant code orchestration API (test fixture)",
		Version:              "1.0",
		BaseURL:              "https://api.example.com",
		EndpointTemplateVars: []string{"tenant_id"},
		EndpointTemplateEnvOverrides: map[string]string{
			"tenant_id": "TENANT_CODE_ORCH_TENANT_ID",
		},
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			EnvVars: []string{"TENANT_CODE_ORCH_TOKEN"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/tenant-code-orch-pp-cli/config.toml",
		},
		MCP: spec.MCPConfig{Orchestration: "code"},
		Resources: map[string]spec.Resource{
			"accounts": {
				Description: "Accounts",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/tenants/{tenant_id}/accounts", Response: spec.ResponseDef{Type: "array", Item: "Account"}},
					"get":  {Method: "GET", Path: "/tenants/{tenant_id}/accounts/{account_id}", Response: spec.ResponseDef{Type: "object", Item: "Account"}},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"Account": {Fields: []spec.TypeField{{Name: "id", Type: "string"}}},
		},
	}
	apiSpec.EnrichPathParams()

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	codeOrchPath := filepath.Join(outputDir, "internal", "mcp", "code_orch.go")
	data, err := os.ReadFile(codeOrchPath)
	require.NoError(t, err)
	src := string(data)
	assert.Contains(t, src, `TemplateParams []codeOrchParamBinding`)
	assert.Contains(t, src, `TemplateParams: []codeOrchParamBinding{{PublicName: "tenant_id", WireName: "tenant_id"}}`)
	assert.Contains(t, src, `c.Config.TemplateVars[binding.WireName] = formatMCPParamValue(v)`)
	assert.Contains(t, src, `delete(params, binding.PublicName)`,
		"code-orchestration execute must not also route promoted template params as query/body inputs")

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

// TestGenerateMCPAutoCodeOrchestrationPreservesDeclaredIntents proves that
// the large-surface default suppresses raw endpoint mirrors without dropping
// explicit intent tools authored in the spec.
func TestGenerateMCPAutoCodeOrchestrationPreservesDeclaredIntents(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "demo",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		MCP: spec.MCPConfig{
			Intents: []spec.Intent{
				{
					Name:        "fetch_first_item",
					Description: "Fetch the first item through the typed client",
					Steps: []spec.IntentStep{
						{Endpoint: "items.get_0", Capture: "item"},
					},
					Returns: "item",
				},
			},
		},
		Resources: map[string]spec.Resource{},
	}
	r := spec.Resource{Endpoints: map[string]spec.Endpoint{}}
	for i := range spec.DefaultOrchestrationThreshold + 1 {
		name := fmt.Sprintf("get_%d", i)
		r.Endpoints[name] = spec.Endpoint{Method: "GET", Path: fmt.Sprintf("/items/%d", i)}
	}
	apiSpec.Resources["items"] = r

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	toolsPath := filepath.Join(outputDir, "internal", "mcp", "tools.go")
	toolsData, err := os.ReadFile(toolsPath)
	require.NoError(t, err)
	toolsBody := string(toolsData)
	assert.Contains(t, toolsBody, "RegisterCodeOrchestrationTools(s)")
	assert.Contains(t, toolsBody, "RegisterIntents(s)")
	assert.NotContains(t, toolsBody, `mcplib.NewTool("items_get_0"`)

	intentsPath := filepath.Join(outputDir, "internal", "mcp", "intents.go")
	intentsData, err := os.ReadFile(intentsPath)
	require.NoError(t, err)
	assert.Contains(t, string(intentsData), `mcplib.NewTool("fetch_first_item"`)

	_, err = os.Stat(filepath.Join(outputDir, "internal", "mcp", "code_orch.go"))
	require.NoError(t, err)

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

// TestGenerateMCPSurfaceAppliesLargeDefault proves partial MCP regeneration
// (used by mcp-sync) resolves the same large-surface default as a full
// Generate() call before rendering tools.go and the MCP entrypoint.
func TestGenerateMCPSurfaceAppliesLargeDefault(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:      "demo",
		BaseURL:   "https://api.example.com",
		Auth:      spec.AuthConfig{Type: "none"},
		Resources: map[string]spec.Resource{},
	}
	r := spec.Resource{Endpoints: map[string]spec.Endpoint{}}
	for i := range spec.DefaultOrchestrationThreshold + 1 {
		name := fmt.Sprintf("get_%d", i)
		r.Endpoints[name] = spec.Endpoint{Method: "GET", Path: fmt.Sprintf("/items/%d", i)}
	}
	apiSpec.Resources["items"] = r

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.GenerateMCPSurface())

	assert.Equal(t, "code", apiSpec.MCP.Orchestration)
	assert.Equal(t, "hidden", apiSpec.MCP.EndpointTools)
	assert.Equal(t, []string{"stdio", "http"}, apiSpec.MCP.Transport)

	toolsPath := filepath.Join(outputDir, "internal", "mcp", "tools.go")
	toolsData, err := os.ReadFile(toolsPath)
	require.NoError(t, err)
	assert.Contains(t, string(toolsData), "RegisterCodeOrchestrationTools(s)")
	assert.NotContains(t, string(toolsData), `mcplib.NewTool("items_get_0"`)

	mainPath := filepath.Join(outputDir, "cmd", naming.MCP(apiSpec.Name), "main.go")
	mainData, err := os.ReadFile(mainPath)
	require.NoError(t, err)
	assert.Contains(t, string(mainData), "NewStreamableHTTPServer")
}

// TestGenerateMCPCodeOrchestrationSkippedByDefault guards against the
// template accidentally emitting code_orch.go for specs that didn't opt in.
// Small APIs should keep today's endpoint-mirror shape; the thin surface
// costs a discovery round-trip the agent doesn't need when there are only
// a handful of tools.
func TestGenerateMCPCodeOrchestrationSkippedByDefault(t *testing.T) {
	t.Parallel()

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "loops.yaml"))
	require.NoError(t, err)
	require.False(t, apiSpec.MCP.IsCodeOrchestration())

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	_, err = os.Stat(filepath.Join(outputDir, "internal", "mcp", "code_orch.go"))
	assert.True(t, os.IsNotExist(err), "code_orch.go must not be emitted without orchestration: code")
}

// TestGenerateMCPNewClientUsesPoliteRateLimitAndSkipsCache proves that
// newMCPClient keeps MCP calls on the adaptive limiter path and sets
// c.NoCache = true. Agents calling through MCP need fresh data every call;
// the on-disk response cache survives across MCP server invocations, so
// without this the next GET after a DELETE/PATCH returns the pre-mutation
// snapshot for up to the cache TTL. Interactive CLI commands construct
// their own client and are unaffected.
func TestGenerateMCPNewClientUsesPoliteRateLimitAndSkipsCache(t *testing.T) {
	t.Parallel()

	t.Run("default spec source", func(t *testing.T) {
		t.Parallel()
		assertNewMCPClientUsesPoliteRateLimitAndSkipsCache(t, "")
	})

	// SpecSource=sniffed already defaulted to a paced client. Keep it on the
	// same MCP default path as other specs so future edits cannot reintroduce
	// an unpaced branch.
	t.Run("sniffed spec source", func(t *testing.T) {
		t.Parallel()
		assertNewMCPClientUsesPoliteRateLimitAndSkipsCache(t, "sniffed")
	})

	t.Run("interactive CLI client is not statically NoCache=true", func(t *testing.T) {
		t.Parallel()
		apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "loops.yaml"))
		require.NoError(t, err)

		outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
		require.NoError(t, New(apiSpec, outputDir).Generate())

		rootData, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "root.go"))
		require.NoError(t, err)
		rootBody := string(rootData)

		assert.Contains(t, rootBody, `c.NoCache = f.noCache || f.dataSource == "live"`,
			"interactive CLI's newClient must drive cache from --no-cache and --data-source live, not statically")
	})
}

// assertNewMCPClientUsesPoliteRateLimitAndSkipsCache generates a CLI from
// loops.yaml with the given SpecSource and asserts the MCP server's
// newMCPClient is paced and bypasses the response cache.
func assertNewMCPClientUsesPoliteRateLimitAndSkipsCache(t *testing.T, specSource string) {
	t.Helper()
	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "loops.yaml"))
	require.NoError(t, err)
	apiSpec.SpecSource = specSource

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	toolsData, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "tools.go"))
	require.NoError(t, err)
	toolsBody := string(toolsData)
	assert.Contains(t, toolsBody, "defaultMCPRateLimit = 2",
		"newMCPClient must use a non-zero MCP rate limit so agent fan-out stays paced")
	assert.Contains(t, toolsBody, "client.New(cfg, 60*time.Second, defaultMCPRateLimit)",
		"newMCPClient must pass the MCP rate limit to the generated client")
	assert.NotContains(t, toolsBody, "client.New(cfg, 60*time.Second, 0)",
		"newMCPClient must not disable rate limiting for MCP-driven calls")
	assert.Contains(t, toolsBody, "c.NoCache = true",
		"newMCPClient must disable the response cache so MCP-driven reads see fresh state across mutations")
	assert.Contains(t, toolsBody, "if err := cli.ApplyClientHooks(c); err != nil {",
		"newMCPClientFromConfig must run the same preserved clientHooks registry as the CLI")
	assert.Contains(t, toolsBody, "session.ZeroCredentials()",
		"newMCPClientFromConfig must clear bound credentials when a hook fails")
	requireGeneratedCompiles(t, outputDir)
}

// TestGenerateWaitForJobBypassesResponseCache proves that the polling loop
// in WaitForJob uses GetNoCache, not Get. The response cache is keyed by
// (path, params), so a cached non-terminal status (Pending/Busy/Running)
// from the first poll would be returned to every subsequent poll for the
// cache TTL, locking the loop on the initial response even after the
// server-side job has completed. The fix exposes per-call GetNoCache /
// GetWithHeadersNoCache helpers on the generated client so polling code
// can bypass the cache without mutating the global c.NoCache toggle.
func TestGenerateWaitForJobBypassesResponseCache(t *testing.T) {
	t.Parallel()

	// Build a spec that triggers async-job detection (POST returning
	// {job_id, status} + sibling GET status endpoint) so jobs.go is
	// emitted; minimalSpec alone has no async surface.
	apiSpec := minimalSpec("asyncpoll")
	apiSpec.Types = map[string]spec.TypeDef{
		"RenderJob": {Fields: []spec.TypeField{
			{Name: "job_id", Type: "string"},
			{Name: "status", Type: "string"},
		}},
	}
	apiSpec.Resources = map[string]spec.Resource{
		"renders": {
			Description: "Async render jobs",
			Endpoints: map[string]spec.Endpoint{
				"submit": {Method: "POST", Path: "/renders", Description: "Submit a render", Response: spec.ResponseDef{Type: "object", Item: "RenderJob"}},
				"get":    {Method: "GET", Path: "/renders/{id}", Description: "Get a render", Response: spec.ResponseDef{Type: "object", Item: "RenderJob"}},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	clientData, err := os.ReadFile(filepath.Join(outputDir, "internal", "client", "client.go"))
	require.NoError(t, err)
	clientBody := string(clientData)

	assert.Contains(t, clientBody, "func (c *Client) GetNoCache(",
		"client.go must expose GetNoCache so polling callers can bypass cache without mutating c.NoCache")
	assert.Contains(t, clientBody, "func (c *Client) GetWithHeadersNoCache(",
		"client.go must expose GetWithHeadersNoCache for header-bearing polling fetches")

	jobsData, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "jobs.go"))
	require.NoError(t, err)
	jobsBody := string(jobsData)

	assert.Contains(t, jobsBody, "c.GetNoCache(pollCtx, path, nil)",
		"WaitForJob must poll with GetNoCache to avoid locking on the cached initial response")
	assert.NotContains(t, jobsBody, "c.Get(ctx, path, nil)",
		"WaitForJob must not call c.Get(ctx, path, nil); cached non-terminal status would lock the poll")
}

func TestGenerateJobsCommandsEmitExamples(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("asyncjobs")
	apiSpec.Types = map[string]spec.TypeDef{
		"RenderJob": {Fields: []spec.TypeField{
			{Name: "job_id", Type: "string"},
			{Name: "status", Type: "string"},
		}},
	}
	apiSpec.Resources = map[string]spec.Resource{
		"renders": {
			Description: "Async render jobs",
			Endpoints: map[string]spec.Endpoint{
				"submit": {Method: "POST", Path: "/renders", Description: "Submit a render", Response: spec.ResponseDef{Type: "object", Item: "RenderJob"}},
				"get":    {Method: "GET", Path: "/renders/{id}", Description: "Get a render", Response: spec.ResponseDef{Type: "object", Item: "RenderJob"}},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	jobsBody := readGeneratedFile(t, outputDir, "internal", "cli", "jobs.go")
	for _, want := range []string{
		"Example: `  asyncjobs-pp-cli jobs list --limit 10",
		"Example:     `  asyncjobs-pp-cli jobs list --limit 10 --json`,",
		"Example:     `  asyncjobs-pp-cli jobs get example-job-id --json`,",
		"Example: `  asyncjobs-pp-cli jobs prune --older-than 168h --json`,",
	} {
		assert.Contains(t, jobsBody, want)
	}

	binaryPath := filepath.Join(outputDir, naming.CLI(apiSpec.Name))
	runGoCommand(t, outputDir, "build", "-o", binaryPath, "./cmd/"+naming.CLI(apiSpec.Name))
	for _, args := range [][]string{
		{"jobs", "--help"},
		{"jobs", "list", "--help"},
		{"jobs", "get", "--help"},
		{"jobs", "prune", "--help"},
	} {
		stdout, _ := runGeneratedBinary(t, binaryPath, args...)
		assert.Contains(t, stdout, "Examples:", "%v help should render an Examples section", args)
	}
}

// TestGenerateMCPHandlerPreservesQueryPositionals proves the makeAPIHandler
// body in generated MCP tools.go distinguishes real URL path placeholders
// (e.g. /movie/{movieId}) from CLI positional args that map to query
// params (e.g. `search <query>` -> ?query=). The bug was that the handler
// dropped every positionalParams entry from the query map, so a query-style
// positional like `query` silently disappeared from the request — TMDb
// returned an empty page for movies_search even with a non-empty query.
func TestGenerateMCPHandlerPreservesQueryPositionals(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("mcphandler")
	apiSpec.Resources = map[string]spec.Resource{
		"movies": {
			Description: "Movies",
			Endpoints: map[string]spec.Endpoint{
				// Query-style positional: `query` is a CLI positional but
				// must be sent as ?query=… because the path has no {query}.
				"search": {
					Method:      "GET",
					Path:        "/search/movie",
					Description: "Search movies",
					Params: []spec.Param{
						{Name: "query", Type: "string", Required: true, Positional: true, Description: "Search query"},
						{Name: "year", Type: "string", Description: "Release year"},
					},
				},
				// Real path param: `movieId` is substituted into the URL.
				"get": {
					Method:      "GET",
					Path:        "/movie/{movieId}",
					Description: "Get a movie",
					Params: []spec.Param{
						{Name: "movieId", Type: "string", Required: true, PathParam: true, Description: "Movie ID"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	toolsData, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "tools.go"))
	require.NoError(t, err)
	tools := string(toolsData)

	// Call sites still pass both names — the upstream emit is unchanged;
	// the fix lives entirely inside the handler body.
	assert.Regexp(t,
		regexp.MustCompile(`makeAPIHandler\("GET",\s*"/search/movie",\s*true,\s*false,\s*nil,\s*mcpPageConfig\{\},\s*\[]mcpParamBinding\{.*WireName: "query".*\},\s*\[]string\{[^}]*"query"`),
		tools,
		"search call site must still pass `query` in positionalParams (handler decides path vs query at runtime)")
	assert.Regexp(t,
		regexp.MustCompile(`makeAPIHandler\("GET",\s*"/movie/\{movieId\}",\s*true,\s*false,\s*nil,\s*mcpPageConfig\{\},\s*\[]mcpParamBinding\{.*WireName: "movieId".*\},\s*\[]string\{[^}]*"movieId"`),
		tools,
		"get-by-id call site must pass `movieId` in positionalParams")

	assert.Regexp(t,
		regexp.MustCompile(`strings\.Contains\(pathTemplate,`),
		tools,
		"makeAPIHandler must guard the path-substitution loop with a placeholder-presence check so query-style positionals stay in the query map")
	assert.NotContains(t, tools, "isPositional := false",
		"old handler shape skipped every positionalParams entry from query — must not regress")

	// Generated CLI must still compile.
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

func TestGenerateMCPHandlerFormatsNumericPathAndQueryScalars(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("mcpnumericformat")
	apiSpec.Resources = map[string]spec.Resource{
		"projects": {
			Description: "Projects",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:      "GET",
					Path:        "/projects/business/{businessId}/projects",
					Description: "List projects",
					Params: []spec.Param{
						{Name: "businessId", Type: "number", Required: true, PathParam: true, Description: "Business ID"},
						{Name: "page", Type: "number", Description: "Page cursor"},
						{Name: "archived", Type: "boolean", Description: "Archived filter"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	tools := readGeneratedFile(t, outputDir, "internal", "mcp", "tools.go")
	assert.Contains(t, tools, "func formatMCPParamValue(v any) string",
		"generated MCP handler must emit a scalar formatter shared by path and query binding")
	assert.Contains(t, tools, `return cliutil.EscapePathParam(formatMCPParamValue(v))`,
		"path params must use scalar formatting before percent-encoding")
	assert.Contains(t, tools, `path = strings.Replace(path, placeholder, mcpPathValue(v), 1)`,
		"path params must use plain-decimal formatting and percent-encoding")
	assert.Contains(t, tools, `params[binding.WireName] = formatMCPParamValue(v)`,
		"query params must use scalar formatting so large JSON numbers do not render as e+ notation")
	assert.NotContains(t, tools, `path = strings.Replace(path, placeholder, fmt.Sprintf("%v", v), 1)`)
	assert.NotContains(t, tools, `params[binding.WireName] = fmt.Sprintf("%v", v)`)

	inlineTest := `package mcp

import (
	"strings"
	"testing"
)

func TestFormatMCPParamValueFormatsNumbersWithoutExponent(t *testing.T) {
	tests := []struct {
		name  string
		input any
		want  string
	}{
		{name: "large integer float", input: float64(14229361), want: "14229361"},
		{name: "fractional float", input: float64(1.5), want: "1.5"},
		{name: "large float above threshold", input: float64(2e15), want: "2000000000000000"},
		{name: "negative integer float", input: float64(-14229361), want: "-14229361"},
		{name: "string", input: "abc123", want: "abc123"},
		{name: "bool", input: true, want: "true"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := formatMCPParamValue(tt.input)
			if got != tt.want {
				t.Fatalf("formatMCPParamValue(%v) = %q, want %q", tt.input, got, tt.want)
			}
			if strings.Contains(got, "e+") || strings.Contains(got, "E+") {
				t.Fatalf("formatMCPParamValue(%v) used exponent notation: %q", tt.input, got)
			}
		})
	}
}
`
	testPath := filepath.Join(outputDir, "internal", "mcp", "scalar_string_test.go")
	require.NoError(t, os.WriteFile(testPath, []byte(inlineTest), 0o644))
	runGoCommandRequired(t, outputDir, "test", "./internal/mcp", "-run", "TestFormatMCPParamValueFormatsNumbersWithoutExponent")
	requireGeneratedCompiles(t, outputDir)
}

func TestGenerateMCPToolsEmitsParamDefaultFallback(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("mcpdefaults")
	apiSpec.Resources = map[string]spec.Resource{
		"places": {
			Description: "Places",
			Endpoints: map[string]spec.Endpoint{
				"search": {
					Method:      "GET",
					Path:        "/places/search",
					Description: "Search places",
					Params: []spec.Param{
						{Name: "location", Type: "string", Default: "city", Description: "Search location"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	toolsData, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "tools.go"))
	require.NoError(t, err)
	tools := string(toolsData)

	assert.Contains(t, tools, `Default: "city"`,
		"defaulted query params must carry the spec default into typed MCP bindings")
	assert.Contains(t, tools, `if binding.Default != ""`,
		"handler must fall back to binding defaults only when an MCP arg is absent")
}

func TestGeneratePublicParamNamesAcrossCLISurfaces(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("public-params")
	delete(apiSpec.Resources, "items")
	apiSpec.Resources["stores"] = spec.Resource{
		Description: "Stores",
		Endpoints: map[string]spec.Endpoint{
			"find": {
				Method:      "GET",
				Path:        "/power/store-locator",
				Description: "Find nearby stores by address",
				Params: []spec.Param{
					{Name: "s", FlagName: "address", Aliases: []string{"s"}, Type: "string", Required: true, Description: "Street address"},
					{Name: "c", FlagName: "city", Aliases: []string{"c"}, Type: "string", Required: true, Description: "City, state, zip"},
				},
			},
			"create": {
				Method:      "POST",
				Path:        "/stores",
				Description: "Create a store",
				Body: []spec.Param{
					{Name: "store_code", FlagName: "store-code", Type: "string", Required: true, Description: "Store code"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	findSource := readGeneratedFile(t, outputDir, "internal", "cli", "stores_find.go")
	assert.NotContains(t, findSource, "example-value")
	assert.NotContains(t, findSource, "Example:")
	assert.NotContains(t, findSource, "pp:happy-args")
	assert.Contains(t, findSource, `StringVar(&flagS, "address", "", "Street address")`)
	assert.Contains(t, findSource, `StringVar(&flagS, "s", "", "Street address")`)
	assert.Contains(t, findSource, `_ = cmd.Flags().MarkHidden("s")`)
	assert.Contains(t, findSource, `if !(cmd.Flags().Changed("address") || cmd.Flags().Changed("s")) && flagS == "" && !requiredInputWaived()`)
	assert.Contains(t, findSource, `params["s"] = formatCLIParamValue(flagS)`)
	assert.NotContains(t, findSource, `required flag "s" not set`)

	createSource := readGeneratedFile(t, outputDir, "internal", "cli", "stores_create.go")
	assert.NotContains(t, createSource, "example-value")
	assert.NotContains(t, createSource, "Example:")
	assert.NotContains(t, createSource, "pp:happy-args")
	assert.Contains(t, createSource, `StringVar(&bodyStoreCode, "store-code", "", "Store code")`)
	assert.Contains(t, createSource, `bodyMap["store_code"] = bodyStoreCode`)

	mcpSource := readGeneratedFile(t, outputDir, "internal", "mcp", "tools.go")
	assert.Contains(t, mcpSource, `mcplib.WithString("address", mcplib.Required(), mcplib.Description("Street address"))`)
	assert.Contains(t, mcpSource, `PublicName: "address", WireName: "s", Location: "query"`)
	assert.Contains(t, mcpSource, `params[binding.WireName] = formatMCPParamValue(v)`)
	assert.Contains(t, mcpSource, `mcplib.WithString("store-code", mcplib.Required(), mcplib.Description("Store code"))`)
	assert.Contains(t, mcpSource, `PublicName: "store-code", WireName: "store_code", Location: "body"`)
	assert.Contains(t, mcpSource, `bodyArgs[binding.WireName] = v`)

	readme := readGeneratedFile(t, outputDir, "README.md")
	assert.Contains(t, readme, `public-params-pp-cli stores find --address example-value --city example-value`)

	skill := readGeneratedFile(t, outputDir, "SKILL.md")
	assert.Contains(t, skill, `public-params-pp-cli stores find --address example-value --city example-value`)
}

func TestGenerateBodyNameAcrossCLISurfaces(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("body-wire")
	delete(apiSpec.Resources, "items")
	apiSpec.Resources["contacts"] = spec.Resource{
		Description: "Contacts",
		Endpoints: map[string]spec.Endpoint{
			"search": {
				Method:      "POST",
				Path:        "/contacts/search",
				Description: "Search contacts",
				Body: []spec.Param{
					{Name: "startAfter", BodyName: "searchAfter", Type: "array", Description: "Pagination cursor"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	searchSource := readGeneratedFile(t, outputDir, "internal", "cli", "promoted_contacts.go")
	assert.Contains(t, searchSource, `StringVar(&bodyStartAfter, "start-after", "", "Pagination cursor")`)
	assert.Contains(t, searchSource, `bodyMap["searchAfter"] = asArray`)
	assert.NotContains(t, searchSource, `bodyMap["startAfter"] = asArray`)

	mcpSource := readGeneratedFile(t, outputDir, "internal", "mcp", "tools.go")
	// CLI takes the array cursor as a JSON-string flag (StringVar + json.Unmarshal
	// above); MCP binds it as a native array. The BodyName mapping (startAfter ->
	// searchAfter) holds across both surfaces.
	assert.Contains(t, mcpSource, `mcplib.WithArray("startAfter", mcplib.Description("Pagination cursor"))`)
	assert.Contains(t, mcpSource, `PublicName: "startAfter", WireName: "searchAfter", Location: "body"`)
}

// TestMCPHandlerPassesBodyArgsMap pins that POST/PUT/PATCH branches forward
// the bodyArgs map directly to the client, not via a pre-marshal. The client's
// do() json.Marshals what it receives; passing []byte causes encoding/json to
// base64-encode it into a quoted string, which strict APIs reject.
func TestMCPHandlerPassesBodyArgsMap(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("mcp-body-passthrough")
	apiSpec.Resources["widgets"] = spec.Resource{
		Description: "Widgets",
		Endpoints: map[string]spec.Endpoint{
			"create": {
				Method:      "POST",
				Path:        "/widgets",
				Description: "Create a widget",
				Body: []spec.Param{
					{Name: "label", Type: "string", Required: true, Description: "Widget label"},
				},
			},
			"replace": {
				Method:      "PUT",
				Path:        "/widgets/{id}",
				Description: "Replace a widget",
				Params: []spec.Param{
					{Name: "id", Type: "string", Required: true, Description: "Widget id"},
				},
				Body: []spec.Param{
					{Name: "label", Type: "string", Required: true, Description: "Widget label"},
				},
			},
			"update": {
				Method:      "PATCH",
				Path:        "/widgets/{id}",
				Description: "Update a widget",
				Params: []spec.Param{
					{Name: "id", Type: "string", Required: true, Description: "Widget id"},
				},
				Body: []spec.Param{
					{Name: "label", Type: "string", Required: true, Description: "Widget label"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	mcpSource := readGeneratedFile(t, outputDir, "internal", "mcp", "tools.go")

	assert.NotContains(t, mcpSource, "json.Marshal(bodyArgs)",
		"MCP handler must not pre-marshal bodyArgs: client.do() json.Marshals what it receives, "+
			"so a []byte arrives base64-encoded on the wire and strict APIs reject the payload")

	assert.Contains(t, mcpSource, "c.PostWithParams(ctx, path, params, bodyArgs)",
		"POST branch must forward bodyArgs directly to the client")
	assert.Contains(t, mcpSource, "c.PutWithParams(ctx, path, params, bodyArgs)",
		"PUT branch must forward bodyArgs directly to the client")
	assert.Contains(t, mcpSource, "c.PatchWithParams(ctx, path, params, bodyArgs)",
		"PATCH branch must forward bodyArgs directly to the client")
}

// TestMCPCodeOrchPassesParamsMap pins the same body-passthrough contract for
// the code-orchestration handler template (mcp_code_orch.go.tmpl). Sibling of
// TestMCPHandlerPassesBodyArgsMap: an earlier pre-marshal stored []byte in the
// body slot, which client.do() then json.Marshaled into a base64-encoded
// string that strict APIs reject.
func TestMCPCodeOrchPassesParamsMap(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("mcp-orch-body-passthrough")
	apiSpec.MCP = spec.MCPConfig{Orchestration: "code", EndpointTools: "hidden"}
	apiSpec.Resources["widgets"] = spec.Resource{
		Description: "Widgets",
		Endpoints: map[string]spec.Endpoint{
			"create": {
				Method:      "POST",
				Path:        "/widgets",
				Description: "Create a widget",
				Body: []spec.Param{
					{Name: "label", Type: "string", Required: true, Description: "Widget label"},
				},
			},
			"replace": {
				Method:      "PUT",
				Path:        "/widgets/{id}",
				Description: "Replace a widget",
				Params: []spec.Param{
					{Name: "id", Type: "string", Required: true, Description: "Widget id"},
				},
				Body: []spec.Param{
					{Name: "label", Type: "string", Required: true, Description: "Widget label"},
				},
			},
			"update": {
				Method:      "PATCH",
				Path:        "/widgets/{id}",
				Description: "Update a widget",
				Params: []spec.Param{
					{Name: "id", Type: "string", Required: true, Description: "Widget id"},
				},
				Body: []spec.Param{
					{Name: "label", Type: "string", Required: true, Description: "Widget label"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	mcpSource := readGeneratedFile(t, outputDir, "internal", "mcp", "code_orch.go")

	assert.NotContains(t, mcpSource, "json.Marshal(params)",
		"code-orch handler must not pre-marshal params: client.do() json.Marshals what it receives, "+
			"so a []byte arrives base64-encoded on the wire and strict APIs reject the payload")

	assert.Contains(t, mcpSource, "return codeOrchWriteBody(params)",
		"object write bodies must forward the structured params map to the client")
	assert.Contains(t, mcpSource, "c.Post(ctx, path, body)",
		"POST branch must forward the structured write body directly to the client")
	assert.Contains(t, mcpSource, "c.Put(ctx, path, body)",
		"PUT branch must forward the structured write body directly to the client")
	assert.Contains(t, mcpSource, "c.Patch(ctx, path, body)",
		"PATCH branch must forward the structured write body directly to the client")
}

// TestMCPBindingNumericTypesAcrossSpecShapes pins template wiring: both
// OpenAPI-parsed shapes ("int", "bool") and internal-spec literals
// ("integer", "boolean") flow through mcpBindingFunc to WithNumber /
// WithBoolean across body and query surfaces.
func TestMCPBindingNumericTypesAcrossSpecShapes(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("mcp-numeric-binding")
	apiSpec.Resources["messages"] = spec.Resource{
		Description: "Messages",
		Endpoints: map[string]spec.Endpoint{
			"openapi-shape": {
				Method:      "POST",
				Path:        "/messages",
				Description: "Send a message (OpenAPI-parsed types)",
				Params: []spec.Param{
					{Name: "silent", Type: "bool", Description: "Suppress notifications"},
				},
				Body: []spec.Param{
					{Name: "priority", Type: "int", Required: true, Description: "Priority level"},
				},
			},
			"internal-shape": {
				Method:      "POST",
				Path:        "/messages/legacy",
				Description: "Send a message (internal-spec types)",
				Params: []spec.Param{
					{Name: "enabled", Type: "boolean", Description: "Enabled"},
				},
				Body: []spec.Param{
					{Name: "count", Type: "integer", Required: true, Description: "Count"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	mcpSource := readGeneratedFile(t, outputDir, "internal", "mcp", "tools.go")

	assert.Contains(t, mcpSource, `mcplib.WithBoolean("silent"`,
		"OpenAPI bool query param must bind WithBoolean")
	assert.Contains(t, mcpSource, `mcplib.WithNumber("priority", mcplib.Required()`,
		"OpenAPI int body field must bind WithNumber (Pushover trigger case)")
	assert.Contains(t, mcpSource, `mcplib.WithBoolean("enabled"`,
		"internal-spec boolean query param must bind WithBoolean")
	assert.Contains(t, mcpSource, `mcplib.WithNumber("count", mcplib.Required()`,
		"internal-spec integer body field must bind WithNumber")
}

func TestGeneratePublicParamNamesInPromotedExamples(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("promoted-public-params")
	apiSpec.Resources["checkout"] = spec.Resource{
		Description: "Checkout",
		Endpoints: map[string]spec.Endpoint{
			"create": {
				Method:      "POST",
				Path:        "/checkout",
				Description: "Create a checkout",
				Body: []spec.Param{
					{Name: "store_code", FlagName: "store-code", Type: "string", Required: true, Description: "Store code"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	promotedSource := readGeneratedFile(t, outputDir, "internal", "cli", "promoted_checkout.go")
	assert.NotContains(t, promotedSource, "example-value")
	assert.NotContains(t, promotedSource, "Example:")
	assert.NotContains(t, promotedSource, "pp:happy-args")
}

// TestGenerateMCPCodeOrchKeywordsHasStopwordFilter proves the keyword
// extractor in the code-orchestration thin surface filters short tokens
// and a stopword set. Without this, two-letter substrings like "is"/"in"
// inside endpoint descriptions match every query token via the
// substring-contains rank rule, polluting search results.
func TestGenerateMCPCodeOrchKeywordsHasStopwordFilter(t *testing.T) {
	t.Parallel()

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "loops.yaml"))
	require.NoError(t, err)
	apiSpec.MCP = spec.MCPConfig{Orchestration: "code"}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	codeOrchData, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "code_orch.go"))
	require.NoError(t, err)
	body := string(codeOrchData)

	assert.Contains(t, body, "var codeOrchStopwords = map[string]bool{",
		"code_orch.go must declare codeOrchStopwords")
	assert.Contains(t, body, `len(tok) < 3 || codeOrchStopwords[tok]`,
		"keyword extractor must filter short tokens and stopwords")
	for _, sw := range []string{`"is"`, `"in"`, `"the"`, `"and"`} {
		assert.Contains(t, body, sw, "stopword set missing %q", sw)
	}
}

// TestGenerateMCPIntentsEmittedWhenDeclared proves that a spec with mcp.intents
// emits internal/mcp/intents.go, wires the intent handler into RegisterTools
// via RegisterIntents, and keeps endpoint-mirror tools by default.
func TestGenerateMCPIntentsEmittedWhenDeclared(t *testing.T) {
	t.Parallel()

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "loops.yaml"))
	require.NoError(t, err)
	apiSpec.MCP = spec.MCPConfig{
		Intents: []spec.Intent{
			{
				Name:        "fetch_contact_then_noop",
				Description: "Fetch a contact, then do nothing (integration fixture)",
				Params: []spec.IntentParam{
					{Name: "contact_id", Type: "string", Required: true, Description: "contact id"},
				},
				Steps: []spec.IntentStep{
					{
						Endpoint: "contacts.list",
						Bind:     map[string]string{"limit": "${input.contact_id}"},
						Capture:  "contacts",
					},
				},
				Returns: "contacts",
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	intentsPath := filepath.Join(outputDir, "internal", "mcp", "intents.go")
	data, err := os.ReadFile(intentsPath)
	require.NoError(t, err, "intents.go must be emitted when intents are declared")
	body := string(data)

	for _, want := range []string{
		`func RegisterIntents(`,
		`handleFetchContactThenNoop`,
		`mcplib.NewTool("fetch_contact_then_noop"`,
		`intentEndpoints = map[string]intentEndpointMeta{`,
		`"contacts.list"`,
		`func resolveIntentBinding(`,
		`func callIntentEndpoint(`,
	} {
		assert.Contains(t, body, want, "intents.go missing expected snippet %q", want)
	}
	assert.Contains(t, body, `path = strings.ReplaceAll(path, placeholder, mcpPathValue(v))`,
		"intent path params must use the shared MCP path-value helper")
	assert.Contains(t, body, `mcplib.WithReadOnlyHintAnnotation(true)`,
		"GET-only intents must advertise read-only tool annotations")
	assert.NotContains(t, body, "then do nothing",
		"intent descriptions must not keep unimplemented trailing clauses")

	toolsPath := filepath.Join(outputDir, "internal", "mcp", "tools.go")
	toolsData, err := os.ReadFile(toolsPath)
	require.NoError(t, err)
	assert.Contains(t, string(toolsData), "RegisterIntents(s)",
		"RegisterTools must wire in RegisterIntents when intents are declared")
	assert.Contains(t, string(toolsData), `mcplib.NewTool("contacts_list"`,
		"raw endpoint-mirror tools remain visible by default")

	// End-to-end signal — the whole generated project must compile.
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

// TestGenerateMCPIntentsDeduplicatesEndpointMeta proves that overlapping
// intent steps do not emit duplicate keys in the intentEndpoints map literal.
func TestGenerateMCPIntentsDeduplicatesEndpointMeta(t *testing.T) {
	t.Parallel()

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "loops.yaml"))
	require.NoError(t, err)
	apiSpec.MCP = spec.MCPConfig{
		Intents: []spec.Intent{
			{
				Name:        "first_contacts_lookup",
				Description: "First fixture lookup",
				Steps: []spec.IntentStep{
					{Endpoint: "contacts.list", Capture: "contacts"},
				},
				Returns: "contacts",
			},
			{
				Name:        "second_contacts_lookup",
				Description: "Second fixture lookup",
				Steps: []spec.IntentStep{
					{Endpoint: "contacts.list", Capture: "contacts"},
				},
				Returns: "contacts",
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	intentsPath := filepath.Join(outputDir, "internal", "mcp", "intents.go")
	data, err := os.ReadFile(intentsPath)
	require.NoError(t, err)
	body := string(data)
	assert.Equal(t, 1, strings.Count(body, `"contacts.list": {method:`),
		"shared intent endpoint must be emitted once in intentEndpoints")

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

// TestGenerateMCPEndpointToolsHiddenSuppressesEndpointTools proves that
// endpoint_tools: hidden removes the raw per-endpoint MCP tools but keeps
// the intent registration wired in. This is the surface agents see when the
// intent declarations fully cover the useful operations.
func TestGenerateMCPEndpointToolsHiddenSuppressesEndpointTools(t *testing.T) {
	t.Parallel()

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "loops.yaml"))
	require.NoError(t, err)
	apiSpec.MCP = spec.MCPConfig{
		EndpointTools: "hidden",
		Intents: []spec.Intent{
			{
				Name:        "noop_intent",
				Description: "Fixture intent",
				Steps: []spec.IntentStep{
					{Endpoint: "contacts.list", Capture: "contacts"},
				},
				Returns: "contacts",
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	toolsPath := filepath.Join(outputDir, "internal", "mcp", "tools.go")
	data, err := os.ReadFile(toolsPath)
	require.NoError(t, err)
	body := string(data)

	assert.NotContains(t, body, `mcplib.NewTool("contacts_list"`,
		"raw endpoint tools must be hidden when endpoint_tools: hidden")
	assert.Contains(t, body, "RegisterIntents(s)",
		"intent registration must still be called when endpoint tools are hidden")

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

// TestGenerateMCPMainRemoteRuntime is the runtime signal for U1. Building the
// binary is necessary but not sufficient — we also want to catch the shape of
// failures the build cannot see (e.g., a panic in defaultTransport or an
// unreachable switch arm). This test spawns the generated binary with the
// default --help and with an unknown --transport value, then asserts on the
// exit codes + stderr. Full JSON-RPC handshake over stdio or HTTP is out of
// scope here — U4's scorecard integration test will cover that.
func TestGenerateMCPMainRemoteRuntime(t *testing.T) {
	t.Parallel()

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "loops.yaml"))
	require.NoError(t, err)
	apiSpec.MCP = spec.MCPConfig{Transport: []string{"stdio", "http"}}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	runGoCommand(t, outputDir, "mod", "tidy")

	mcpBinary := filepath.Join(outputDir, naming.MCP(apiSpec.Name))
	runGoCommand(t, outputDir, "build", "-o", mcpBinary, "./cmd/"+naming.MCP(apiSpec.Name))

	// --help should print both flags so an agent can discover transport + addr.
	helpOut, err := exec.Command(mcpBinary, "--help").CombinedOutput()
	// cobra-style --help exits 0 or 2 depending on the library; we only care
	// that the usage string mentions both flags.
	_ = err
	helpStr := string(helpOut)
	assert.Contains(t, helpStr, "-transport", "--help must mention the transport flag")
	assert.Contains(t, helpStr, "-addr", "--help must mention the addr flag")

	// An unknown transport should fail fast with exit code 2 and a stderr
	// message naming the valid set. This is the primary agent-facing error.
	cmd := exec.Command(mcpBinary, "--transport", "grpc")
	errOut, runErr := cmd.CombinedOutput()
	require.Error(t, runErr, "unknown transport must return a non-zero exit")
	assert.Contains(t, string(errOut), "unknown --transport",
		"stderr should name the unknown-transport failure mode")
	assert.Contains(t, string(errOut), "stdio, http",
		"stderr should enumerate the supported transports")
}

// TestGenerateMCPMainRemoteCompiles is the integration signal for U1: when a
// spec opts into the http transport, the generated project must still compile
// end to end. This is where a missing import or symbol mismatch in the
// template would blow up, so it catches what the string-based test cannot.
func TestGenerateMCPMainRemoteCompiles(t *testing.T) {
	t.Parallel()

	apiSpec, err := spec.Parse(filepath.Join("..", "..", "testdata", "loops.yaml"))
	require.NoError(t, err)
	apiSpec.MCP = spec.MCPConfig{Transport: []string{"stdio", "http"}}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")

	mcpBinary := filepath.Join(outputDir, naming.MCP(apiSpec.Name))
	runGoCommand(t, outputDir, "build", "-o", mcpBinary, "./cmd/"+naming.MCP(apiSpec.Name))

	info, err := os.Stat(mcpBinary)
	require.NoError(t, err)
	require.False(t, info.IsDir())
	require.NotZero(t, info.Size())
}

func TestToKebab_SnakeCaseInput(t *testing.T) {
	t.Parallel()
	tests := []struct {
		input    string
		expected string
		why      string
	}{
		{"customer_feedback", "customer-feedback", "snake_case spec key flows to user-facing kebab-case"},
		{"slot_list_for_date", "slot-list-for-date", "multi-segment snake → kebab"},
		{"window_days", "window-days", "two-word snake → kebab"},
		{"already-kebab", "already-kebab", "kebab passes through unchanged"},
		{"mixed_caseInput", "mixed-case-input", "mixed snake + camel both convert"},
		{"single", "single", "single-word lowercase unchanged"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			t.Parallel()
			got := toKebab(tt.input)
			require.Equal(t, tt.expected, got, tt.why)
		})
	}
}

// TestTemplatesEmitReadOnlyAnnotation locks in the contract that
// novel-command templates whose only effect is reading from the API,
// the local store, or the CLI tree itself emit the mcp:read-only Cobra
// annotation. The runtime walker uses this annotation to set
// readOnlyHint on the resulting MCP tool so hosts skip the per-call
// permission prompt. See AGENTS.md "Tool safety annotations".
//
// Templates intentionally NOT in this list because they mutate state
// or write user-visible files outside the local cache:
// export.go.tmpl (--output writes user files), import/sync/feedback/graphql_sync (writes).
func TestTemplatesEmitReadOnlyAnnotation(t *testing.T) {
	t.Parallel()
	// Match the read-only annotation inside an Annotations map literal,
	// tolerating additional annotations (e.g. pp:no-error-path-probe on tail).
	// [^}]* stays within a single map literal so per-command counts hold.
	annotationRE := regexp.MustCompile(`Annotations:\s+map\[string\]string\{[^}]*"mcp:read-only":\s*"true"[^}]*\}`)

	cases := []struct {
		template string
		// minMatches is the number of distinct cobra.Command literals
		// inside the template that should carry the annotation. Templates
		// emitting one command have minMatches=1; multi-command templates
		// list the read-only subcommands' count.
		minMatches int
		why        string
	}{
		{"analytics.go.tmpl", 1, "analytics queries on the local store"},
		{"agent_context.go.tmpl", 1, "walks cobra tree, emits introspection JSON"},
		{"api_discovery.go.tmpl", 1, "walks cobra tree, prints help"},
		{"tail.go.tmpl", 1, "polls API GETs, NDJSON to stdout"},
		{"jobs.go.tmpl", 3, "parent help, list, and get; prune is omitted (mutates ledger)"},
		{"channel_workflow.go.tmpl", 3, "parent help, status, and generated payment-plan are read-only; archive omitted"},
		{"share_commands.go.tmpl", 1, "parent help only; share subcommands write files, local cache, or git state"},
		{"workflows/pm_stale.go.tmpl", 1, "queries the local store for stale items"},
		{"workflows/pm_orphans.go.tmpl", 1, "queries the local store for missing fields"},
		{"workflows/pm_load.go.tmpl", 1, "queries the local store for workload distribution"},
	}

	for _, tc := range cases {
		t.Run(tc.template, func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile(filepath.Join("templates", tc.template))
			require.NoError(t, err)
			matches := annotationRE.FindAllString(string(data), -1)
			assert.Len(t, matches, tc.minMatches,
				"%s should carry exactly %d mcp:read-only annotation(s) — %s",
				tc.template, tc.minMatches, tc.why)
		})
	}
}

func TestProjectManagementWorkflowsEmitReadOnlyAnnotations(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("pmworkflows")
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{
		Store: true,
		Sync:  true,
		Workflows: []string{
			"workflows/pm_stale.go.tmpl",
			"workflows/pm_orphans.go.tmpl",
			"workflows/pm_load.go.tmpl",
		},
	}
	require.NoError(t, gen.Generate())

	annotationRE := regexp.MustCompile(`Annotations:\s+map\[string\]string\{"mcp:read-only":\s*"true"\}`)
	for _, file := range []string{"pm_stale.go", "pm_orphans.go", "pm_load.go"} {
		data, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", file))
		require.NoError(t, err)
		assert.Len(t, annotationRE.FindAllString(string(data), -1), 1,
			"%s should emit exactly one mcp:read-only annotation", file)
	}
}

func TestGeneratedFrameworkCommandsEmitReadOnlyAnnotations(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("framework-readonly")
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	readFile := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", name))
		require.NoError(t, err)
		return string(data)
	}
	readonlyAnnotation := regexp.MustCompile(`"mcp:read-only":\s+"true"`)

	whichSrc := readFile("which.go")
	assert.Regexp(t, readonlyAnnotation, generatedFunctionBody(t, whichSrc, "func newWhichCmd(flags *rootFlags) *cobra.Command"),
		"which only reads the generated capability index")

	feedbackSrc := readFile("feedback.go")
	assert.Regexp(t, readonlyAnnotation, generatedFunctionBody(t, feedbackSrc, "func newFeedbackListCmd(flags *rootFlags) *cobra.Command"),
		"feedback list only reads the local feedback ledger")
	assert.NotRegexp(t, readonlyAnnotation, generatedFunctionBody(t, feedbackSrc, "func newFeedbackCmd(flags *rootFlags) *cobra.Command"),
		"feedback (record/POST) must not be emitted as mcp read-only true")

	profileSrc := readFile("profile.go")
	assert.Regexp(t, readonlyAnnotation, generatedFunctionBody(t, profileSrc, "func newProfileListCmd(flags *rootFlags) *cobra.Command"),
		"profile list only reads the local profile store")
	assert.Regexp(t, readonlyAnnotation, generatedFunctionBody(t, profileSrc, "func newProfileShowCmd(flags *rootFlags) *cobra.Command"),
		"profile show only reads the local profile store")
	assert.NotRegexp(t, readonlyAnnotation, generatedFunctionBody(t, profileSrc, "func newProfileUseCmd(flags *rootFlags) *cobra.Command"),
		"profile use must not be emitted as mcp read-only true")
}

func TestProjectManagementWorkflowsEmitSyncHints(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("pmworkflows")
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{
		Store:     true,
		Sync:      true,
		Search:    true,
		Analytics: true,
		Workflows: []string{
			"workflows/pm_stale.go.tmpl",
			"workflows/pm_orphans.go.tmpl",
			"workflows/pm_load.go.tmpl",
		},
	}
	require.NoError(t, gen.Generate())

	rootSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "root.go"))
	require.NoError(t, err)
	assert.Contains(t, string(rootSrc), "maxAge")
	assert.Contains(t, string(rootSrc), "time.Duration")
	assert.Contains(t, string(rootSrc), `DurationVar(&flags.maxAge, "max-age", 30*time.Minute`)

	syncHintSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync_hint.go"))
	require.NoError(t, err, "local-store-backed CLIs should emit sync_hint.go")
	for _, snippet := range []string{
		"func hintIfUnsynced(cmd *cobra.Command, db *store.Store, resourceType string) bool",
		"func hintIfStale(cmd *cobra.Command, db *store.Store, resourceType string, maxAge time.Duration) bool",
		`const syncHintCommand = "pmworkflows-pp-cli sync"`,
	} {
		assert.Contains(t, string(syncHintSrc), snippet, "sync_hint.go missing %q", snippet)
	}

	for _, file := range []string{"pm_stale.go", "pm_orphans.go", "pm_load.go"} {
		data, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", file))
		require.NoError(t, err)
		src := string(data)
		assert.Contains(t, src, `maybeEmitSyncHints(cmd, db, "", flags.maxAge)`,
			"%s should emit cold-start and stale-read hints before reading the local store", file)
	}
	searchSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "search.go"))
	require.NoError(t, err)
	assert.Contains(t, string(searchSrc), `maybeEmitSyncHints(cmd, db, resourceType, flags.maxAge)`,
		"search should emit sync hints for local FTS reads")
	analyticsSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "analytics.go"))
	require.NoError(t, err)
	assert.Contains(t, string(analyticsSrc), `maybeEmitSyncHints(cmd, db, resourceType, flags.maxAge)`,
		"analytics should emit sync hints for local aggregate reads")
	assert.NotContains(t, string(analyticsSrc), `counts["<nil>"]`,
		"analytics must not bucket missing group-by values under Go's <nil> string")
	assert.Contains(t, string(analyticsSrc), `const missingGroupLabel = "(none)"`,
		"analytics table output should use a documented missing-value label")
	assert.Contains(t, string(analyticsSrc), "Value any",
		"analytics group-by JSON should encode missing values as null via any")
	dataSourceSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "data_source.go"))
	require.NoError(t, err)
	assert.Contains(t, string(dataSourceSrc), `emitSyncHints(hintWriter, db, storedType, flags.maxAge)`,
		"data-source local fallback should emit sync hints for the stored resource name")

	testSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync_hint_test.go"))
	require.NoError(t, err, "sync_hint_test.go must compile the helper behavior in generated CLIs")
	for _, snippet := range []string{
		"func TestHintIfUnsynced_EmptySyncStateWritesHintToStderr(t *testing.T)",
		"func TestHintIfStale_BackdatedSyncStateWritesHintToStderr(t *testing.T)",
		"func TestHintIfStale_MaxAgeZeroDisablesHint(t *testing.T)",
		"func TestHintIfUnsynced_NullTimestampWritesHint(t *testing.T)",
		"func TestHintIfUnsynced_ZeroTimestampWritesHint(t *testing.T)",
		"func TestHintIfStale_AllResourcesIgnoresNullTimestampRows(t *testing.T)",
		"func TestHintIfStale_ResourceFilterUsesRequestedResource(t *testing.T)",
	} {
		assert.Contains(t, string(testSrc), snippet, "sync_hint_test.go missing %q", snippet)
	}

	commandTest := `package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pmworkflows-pp-cli/internal/store"
)

func runPMHintCommand(t *testing.T, dbPath string, args ...string) (string, string) {
	return runPMCommand(t, dbPath, true, args...)
}

func runPMCommand(t *testing.T, dbPath string, asJSON bool, args ...string) (string, string) {
	t.Helper()
	stdout, stderr, err := runPMCommandErr(t, dbPath, asJSON, args...)
	if err != nil {
		t.Fatalf("execute %v: %v; stderr=%s", args, err, stderr)
	}
	return stdout, stderr
}

func runPMCommandErr(t *testing.T, dbPath string, asJSON bool, args ...string) (string, string, error) {
	t.Helper()
	root := RootCmd()
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	fullArgs := append(args, "--db", dbPath)
	if asJSON {
		fullArgs = append(fullArgs, "--json")
	}
	root.SetArgs(fullArgs)
	err := root.Execute()
	return stdout.String(), stderr.String(), err
}

func TestPMWorkflowCommandEmitsSyncHints(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "data.db")
	db, err := store.OpenWithContext(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	_, stderr := runPMHintCommand(t, dbPath, "load")
	if !strings.Contains(stderr, "has not been synced yet") {
		t.Fatalf("stderr = %q, want unsynced hint", stderr)
	}

	db, err = store.OpenWithContext(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	if _, err := db.DB().Exec(
		` + "`" + `INSERT INTO sync_state(resource_type, last_synced_at, total_count) VALUES (?, ?, ?)` + "`" + `,
		"issues", time.Now().Add(-2*time.Hour), 1,
	); err != nil {
		t.Fatalf("seed sync_state: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close seeded store: %v", err)
	}

	_, stderr = runPMHintCommand(t, dbPath, "load", "--max-age", "30m")
	if !strings.Contains(stderr, "older than --max-age=30m0s") {
		t.Fatalf("stderr = %q, want stale hint", stderr)
	}

	_, stderr = runPMHintCommand(t, dbPath, "load", "--max-age", "0")
	if strings.Contains(stderr, "older than --max-age") {
		t.Fatalf("stderr = %q, want max-age 0 to disable stale hint", stderr)
	}
}

func TestAnalyticsCommandWritesToConfiguredOutput(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "data.db")
	db, err := store.OpenWithContext(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	for _, raw := range []string{
		` + "`" + `{"id":"issue-1","status":"open","stage_id":"qualified"}` + "`" + `,
		` + "`" + `{"id":"issue-2","status":"open","stage_id":"qualified"}` + "`" + `,
		` + "`" + `{"id":"issue-3","status":"closed","stage_id":null}` + "`" + `,
		` + "`" + `{"id":"issue-4","status":"closed"}` + "`" + `,
		` + "`" + `{"id":"issue-5","status":"closed","stage_id":"(none)"}` + "`" + `,
	} {
		var payload json.RawMessage = []byte(raw)
		var obj map[string]any
		if err := json.Unmarshal(payload, &obj); err != nil {
			t.Fatalf("unmarshal seed: %v", err)
		}
		id, _ := obj["id"].(string)
		if err := db.Upsert("issues", id, payload); err != nil {
			t.Fatalf("upsert seed: %v", err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	stdout, _ := runPMCommand(t, dbPath, false, "analytics")
	for _, want := range []string{"Resource Type\tCount", "issues\t5"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("analytics text summary stdout = %q, want %q in configured output", stdout, want)
		}
	}

	stdout, _ = runPMCommand(t, dbPath, false, "analytics", "--type", "issues")
	if !strings.Contains(stdout, "issues: 5 records") {
		t.Fatalf("analytics text count stdout = %q, want issues count in configured output", stdout)
	}

	stdout, _ = runPMCommand(t, dbPath, false, "analytics", "--type", "issues", "--group-by", "status")
	for _, want := range []string{"status\tCount", "open\t2"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("analytics text group-by stdout = %q, want %q in configured output", stdout, want)
		}
	}

	stdout, _ = runPMCommand(t, dbPath, false, "analytics", "--type", "issues", "--group-by", "stage")
	for _, want := range []string{"stage\tCount", "qualified\t2", "(none)\t2", "\"(none)\"\t1"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("analytics friendly group-by stdout = %q, want %q in configured output", stdout, want)
		}
	}
	if strings.Contains(stdout, "<nil>") {
		t.Fatalf("analytics friendly group-by stdout = %q, want no Go nil string", stdout)
	}

	stdout, stderr, err := runPMCommandErr(t, dbPath, false, "analytics", "--type", "issues", "--group-by", "bogus")
	if err == nil {
		t.Fatalf("analytics bogus group-by stdout = %q, stderr = %q, want error", stdout, stderr)
	}
	if strings.Contains(stdout, "<nil>") {
		t.Fatalf("analytics bogus group-by stdout = %q, want no nil bucket", stdout)
	}
	for _, want := range []string{` + "`" + `group-by field "bogus" was not found` + "`" + `, "valid group-by fields:", "stage_id", "status", "aliases:", "stage"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("analytics bogus group-by stderr = %q, want %q", stderr, want)
		}
	}

	stdout, _ = runPMHintCommand(t, dbPath, "analytics")
	if !strings.Contains(stdout, ` + "`" + `"issues": 5` + "`" + `) {
		t.Fatalf("analytics summary stdout = %q, want issues count in configured output", stdout)
	}

	stdout, _ = runPMHintCommand(t, dbPath, "analytics", "--type", "issues", "--group-by", "status")
	for _, want := range []string{` + "`" + `"value": "open"` + "`" + `, ` + "`" + `"count": 2` + "`" + `} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("analytics group-by stdout = %q, want %q in configured output", stdout, want)
		}
	}

	stdout, _ = runPMHintCommand(t, dbPath, "analytics", "--type", "issues", "--group-by", "stage")
	if strings.Contains(stdout, "<nil>") || strings.Contains(stdout, ` + "`" + `\u003cnil\u003e` + "`" + `) {
		t.Fatalf("analytics null group stdout = %q, want no Go nil string", stdout)
	}
	var groups []struct {
		Value any ` + "`" + `json:"value"` + "`" + `
		Count int ` + "`" + `json:"count"` + "`" + `
	}
	if err := json.Unmarshal([]byte(stdout), &groups); err != nil {
		t.Fatalf("analytics null group stdout = %q, want JSON array: %v", stdout, err)
	}
	var nullCount, qualifiedCount, noneCount int
	var sawNull bool
	for _, g := range groups {
		switch v := g.Value.(type) {
		case nil:
			sawNull = true
			nullCount = g.Count
		case string:
			switch v {
			case "qualified":
				qualifiedCount = g.Count
			case "(none)":
				noneCount = g.Count
			}
		}
	}
	if !sawNull || nullCount != 2 {
		t.Fatalf("analytics null group count = %d, present=%v, want 2; stdout=%s", nullCount, sawNull, stdout)
	}
	if qualifiedCount != 2 {
		t.Fatalf("analytics qualified group count = %d, want 2; stdout=%s", qualifiedCount, stdout)
	}
	if noneCount != 1 {
		t.Fatalf("analytics literal (none) group count = %d, want 1; stdout=%s", noneCount, stdout)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "pm_sync_hint_command_test.go"), []byte(commandTest), 0o644))

	runGoCommand(t, outputDir, "test", "./internal/cli")
}

func TestNetworkFallbackReason(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "api_unreachable", networkFallbackReason(nil))

	cases := []struct {
		name    string
		kind    string
		baseURL string
		want    string
	}{
		{
			name:    "synthetic kind",
			kind:    spec.KindSynthetic,
			baseURL: "https://example.com",
			want:    "synthetic_anchor_fallback",
		},
		{
			name:    "local placeholder host",
			baseURL: "https://example.local",
			want:    "synthetic_anchor_fallback",
		},
		{
			name:    "live api",
			baseURL: "https://api.example.com",
			want:    "api_unreachable",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			apiSpec := adsCampaignSpec()
			apiSpec.Name = "fallback-" + strings.ReplaceAll(tc.name, " ", "-")
			apiSpec.Kind = tc.kind
			apiSpec.BaseURL = tc.baseURL
			assert.Equal(t, tc.want, networkFallbackReason(apiSpec))
		})
	}
}

func TestLocalReadIsList(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name                  string
		supportsAllPagination bool
		apiSpec               *spec.APISpec
		endpointName          string
		endpoint              spec.Endpoint
		want                  bool
	}{
		{
			name:         "top-level list endpoint",
			endpointName: "list",
			endpoint:     spec.Endpoint{Method: "GET", Path: "/campaigns", Response: spec.ResponseDef{Type: "array"}},
			want:         true,
		},
		{
			name:         "collection-name array response without list name",
			endpointName: "search",
			endpoint:     spec.Endpoint{Method: "GET", Path: "/campaigns/search", Response: spec.ResponseDef{Type: "array"}},
			want:         true,
		},
		{
			name:         "find collection endpoint",
			endpointName: "find",
			endpoint:     spec.Endpoint{Method: "GET", Path: "/events", Response: spec.ResponseDef{Type: "array"}},
			want:         true,
		},
		{
			name:         "collection-name wrapped array response path",
			endpointName: "find",
			endpoint:     spec.Endpoint{Method: "GET", Path: "/events", Response: spec.ResponseDef{Type: "array"}, ResponsePath: "_embedded.events"},
			want:         true,
		},
		{
			name:         "collection-name wrapped object response path",
			endpointName: "find",
			endpoint:     spec.Endpoint{Method: "GET", Path: "/events/latest", Response: spec.ResponseDef{Type: "object"}, ResponsePath: "data.event"},
			want:         false,
		},
		{
			name:         "non-collection array response without list name",
			endpointName: "status",
			endpoint:     spec.Endpoint{Method: "GET", Path: "/campaigns/status", Response: spec.ResponseDef{Type: "array"}},
			want:         false,
		},
		{
			name:         "unscoped all is not a new collection heuristic",
			endpointName: "all",
			endpoint:     spec.Endpoint{Method: "GET", Path: "/campaigns/all", Response: spec.ResponseDef{Type: "array"}},
			want:         false,
		},
		{
			name:         "unscoped index is not a new collection heuristic",
			endpointName: "index",
			endpoint:     spec.Endpoint{Method: "GET", Path: "/campaigns/index", Response: spec.ResponseDef{Type: "array"}},
			want:         false,
		},
		{
			name:         "synthetic array response without list name",
			apiSpec:      &spec.APISpec{Kind: spec.KindSynthetic},
			endpointName: "status",
			endpoint:     spec.Endpoint{Method: "GET", Path: "/campaigns/search", Response: spec.ResponseDef{Type: "array"}},
			want:         true,
		},
		{
			name:         "path-scoped array response stays out of unscoped fallback",
			endpointName: "list",
			endpoint: spec.Endpoint{
				Method:   "GET",
				Path:     "/teams/{team_id}/users",
				Params:   []spec.Param{{Name: "team_id", Type: "string", Positional: true, PathParam: true}},
				Response: spec.ResponseDef{Type: "array"},
			},
			want: false,
		},
		{
			name:                  "existing paginated local fallback behavior is preserved",
			supportsAllPagination: true,
			endpointName:          "list",
			endpoint: spec.Endpoint{
				Method:   "GET",
				Path:     "/teams/{team_id}/users",
				Params:   []spec.Param{{Name: "team_id", Type: "string", Positional: true, PathParam: true}},
				Response: spec.ResponseDef{Type: "array"},
			},
			want: true,
		},
		{
			name:         "single-object endpoint",
			endpointName: "get",
			endpoint:     spec.Endpoint{Method: "GET", Path: "/campaigns/{id}", Response: spec.ResponseDef{Type: "object"}},
			want:         false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, localReadIsList(tc.supportsAllPagination, tc.apiSpec, tc.endpointName, tc.endpoint))
		})
	}
}

func TestGeneratedCollectionNamedReadUsesLocalList(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "eventfinder",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/eventfinder-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"events": {
				Description: "Manage events",
				Endpoints: map[string]spec.Endpoint{
					"find": {
						Method:      "GET",
						Path:        "/events",
						Description: "Find events",
						Response:    spec.ResponseDef{Type: "array", Item: "Event"},
					},
					"get": {
						Method:      "GET",
						Path:        "/events/{id}",
						Description: "Get event",
						Params:      []spec.Param{{Name: "id", Type: "string", Positional: true, PathParam: true}},
						Response:    spec.ResponseDef{Type: "object", Item: "Event"},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"Event": {
				Fields: []spec.TypeField{
					{Name: "id", Type: "string"},
					{Name: "name", Type: "string"},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, MCP: true}
	require.NoError(t, gen.Generate())

	findSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "events_find.go"))
	require.NoError(t, err)
	assert.Contains(t, string(findSrc), `"events", true, path, params`,
		"collection-style GET endpoints named find must route --data-source local through db.List")

	getSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "events_get.go"))
	require.NoError(t, err)
	assert.Contains(t, string(getSrc), `"events", false, path, params`,
		"get-by-id endpoints must continue routing --data-source local through db.Get")

	requireGeneratedCompiles(t, outputDir)
}

func TestLocalReadSupportedRejectsNestedSubresources(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		path      string
		supported bool
	}{
		{name: "flat collection", path: "/stores", supported: true},
		{name: "resource by ID", path: "/stores/{storeId}", supported: true},
		{name: "nested collection", path: "/stores/{storeId}/disclaimers", supported: false},
		{name: "nested item", path: "/stores/{storeId}/disclaimers/{disclaimerId}", supported: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.supported, localReadSupported(spec.Endpoint{Path: tc.path}))
		})
	}
}

func TestGeneratedNestedSubresourceRejectsLocalDataSource(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("nested-local")
	apiSpec.Auth = spec.AuthConfig{Type: "none"}
	apiSpec.Resources = map[string]spec.Resource{
		"stores": {
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:   "GET",
					Path:     "/stores",
					Response: spec.ResponseDef{Type: "array", Item: "Store"},
				},
				"get-disclaimers": {
					Method:   "GET",
					Path:     "/stores/{storeId}/disclaimers",
					Params:   []spec.Param{{Name: "storeId", Type: "string", Positional: true, PathParam: true}},
					Response: spec.ResponseDef{Type: "array", Item: "Disclaimer"},
					Pagination: &spec.Pagination{
						Type:        "cursor",
						CursorParam: "cursor",
						LimitParam:  "limit",
					},
				},
			},
		},
	}
	apiSpec.Types = map[string]spec.TypeDef{
		"Store":      {Fields: []spec.TypeField{{Name: "id", Type: "string"}}},
		"Disclaimer": {Fields: []spec.TypeField{{Name: "id", Type: "string"}}},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true, MCP: true}
	require.NoError(t, gen.Generate())
	requireGeneratedCompiles(t, outputDir)

	binaryPath := filepath.Join(outputDir, naming.CLI(apiSpec.Name))
	runGoCommand(t, outputDir, "build", "-o", binaryPath, "./cmd/"+naming.CLI(apiSpec.Name))
	cmd := exec.Command(binaryPath, "stores", "get-disclaimers", "store-123", "--data-source", "local")
	out, err := cmd.CombinedOutput()
	require.Error(t, err)
	assert.Contains(t, string(out), "no local data source for this command")
}

func TestGeneratedAutoRefreshRespectsNoLearn(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("no-learn-refresh")
	apiSpec.Cache.Enabled = true
	apiSpec.Learn.Enabled = true
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true, MCP: true}
	require.NoError(t, gen.Generate())

	autoRefreshTest, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "auto_refresh_test.go"))
	require.NoError(t, err)
	assert.Contains(t, string(autoRefreshTest), "context.Background()")
	assert.NotContains(t, string(autoRefreshTest), "t.Context()")

	runGoCommand(t, outputDir, "test", "./internal/cli/...", "-run", "^TestAutoRefreshNoLearnDoesNotOpenStore$", "-count=1")
}

func TestGeneratedSyntheticAnchorCommandFallsBackToLocalStore(t *testing.T) {
	t.Parallel()

	apiSpec := adsCampaignSpec()
	apiSpec.Name = "syntheticanchors"
	apiSpec.Kind = spec.KindSynthetic
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	unreachableAddr := ln.Addr().String()
	require.NoError(t, ln.Close())
	apiSpec.BaseURL = "http://" + unreachableAddr
	campaigns := apiSpec.Resources["campaigns"]
	listEndpoint := campaigns.Endpoints["list"]
	// This exercises endpointNeedsClientLimit and truncateJSONArray after
	// resolveRead falls back to the local store.
	listEndpoint.Params = append(listEndpoint.Params, spec.Param{Name: "limit", Type: "int"})
	campaigns.Endpoints["list"] = listEndpoint
	apiSpec.Resources["campaigns"] = campaigns
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true}
	require.NoError(t, gen.Generate())

	inlineTest := `package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"syntheticanchors-pp-cli/internal/store"
)

func TestSyntheticAnchorCommandFallsBackToLocalStore(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	db, err := store.OpenWithContext(context.Background(), defaultDBPath("syntheticanchors-pp-cli"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if _, err := db.DB().Exec(` + "`" + `INSERT INTO resources(resource_type, id, data) VALUES
		(?, ?, ?),
		(?, ?, ?),
		(?, ?, ?),
		(?, ?, ?)` + "`" + `,
		"campaigns", "camp_1", ` + "`" + `{"id":"camp_1","name":"Launch","status":"active","account_id":"acct_1"}` + "`" + `,
		"campaigns", "camp_2", ` + "`" + `{"id":"camp_2","name":"Sustain","status":"paused","account_id":"acct_1"}` + "`" + `,
		"campaigns", "camp_3", ` + "`" + `{"id":"camp_3","name":"Winback","status":"active","account_id":"acct_2"}` + "`" + `,
		"campaigns", "camp_4", ` + "`" + `{"id":"camp_4","name":"Nurture","status":"active","account_id":"acct_2"}` + "`" + `,
	); err != nil {
		t.Fatalf("seed campaigns: %v", err)
	}
	if err := db.SaveSyncState("campaigns", "", 1); err != nil {
		t.Fatalf("save sync state: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	root := RootCmd()
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs([]string{"campaigns", "--limit", "3", "--agent"})
	if err := root.Execute(); err != nil {
		t.Fatalf("execute campaigns: %v; stderr=%s", err, stderr.String())
	}

	var payload struct {
		Meta struct {
			Source       string ` + "`" + `json:"source"` + "`" + `
			Reason       string ` + "`" + `json:"reason"` + "`" + `
			ResourceType string ` + "`" + `json:"resource_type"` + "`" + `
		} ` + "`" + `json:"meta"` + "`" + `
		Results []json.RawMessage ` + "`" + `json:"results"` + "`" + `
	}
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("parse output: %v\nstdout=%s\nstderr=%s", err, stdout.String(), stderr.String())
	}
	if payload.Meta.Source != "local" || payload.Meta.Reason != "synthetic_anchor_fallback" || payload.Meta.ResourceType != "campaigns" {
		t.Fatalf("meta = %+v, want local synthetic_anchor_fallback campaigns", payload.Meta)
	}
	if len(payload.Results) != 3 {
		t.Fatalf("results = %d, want 3; stdout=%s", len(payload.Results), stdout.String())
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "synthetic_anchor_fallback_test.go"), []byte(inlineTest), 0o644))

	runGoCommandRequired(t, outputDir, "mod", "tidy")
	runGoCommandRequired(t, outputDir, "test", "-run", "TestSyntheticAnchorCommandFallsBackToLocalStore", "./internal/cli")
}

func TestGeneratedLiveCommandPrefersAPIOverLocalStore(t *testing.T) {
	t.Parallel()

	var requestCount atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount.Add(1)
		assert.Equal(t, "/campaigns", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":"live_1","name":"Live","status":"active","account_id":"acct_live"}]`))
	}))
	defer server.Close()

	apiSpec := adsCampaignSpec()
	apiSpec.Name = "livefallback"
	apiSpec.BaseURL = server.URL
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true}
	require.NoError(t, gen.Generate())

	inlineTest := `package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"livefallback-pp-cli/internal/store"
)

func TestLiveCommandPrefersAPIOverLocalStore(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	db, err := store.OpenWithContext(context.Background(), defaultDBPath("livefallback-pp-cli"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if _, err := db.DB().Exec(` + "`" + `INSERT INTO resources(resource_type, id, data) VALUES (?, ?, ?)` + "`" + `,
		"campaigns", "local_1", ` + "`" + `{"id":"local_1","name":"Local","status":"paused","account_id":"acct_local"}` + "`" + `,
	); err != nil {
		t.Fatalf("seed campaigns: %v", err)
	}
	if err := db.SaveSyncState("campaigns", "", 1); err != nil {
		t.Fatalf("save sync state: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	root := RootCmd()
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs([]string{"campaigns", "--agent"})
	if err := root.Execute(); err != nil {
		t.Fatalf("execute campaigns: %v; stderr=%s", err, stderr.String())
	}

	var payload struct {
		Meta struct {
			Source string ` + "`" + `json:"source"` + "`" + `
			Reason string ` + "`" + `json:"reason"` + "`" + `
		} ` + "`" + `json:"meta"` + "`" + `
		Results []map[string]any ` + "`" + `json:"results"` + "`" + `
	}
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("parse output: %v\nstdout=%s\nstderr=%s", err, stdout.String(), stderr.String())
	}
	if payload.Meta.Source != "live" || payload.Meta.Reason != "" {
		t.Fatalf("meta = %+v, want live with no fallback reason", payload.Meta)
	}
	if len(payload.Results) != 1 || payload.Results[0]["id"] != "live_1" {
		t.Fatalf("results = %#v, want live payload only", payload.Results)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "live_preferred_test.go"), []byte(inlineTest), 0o644))

	runGoCommandRequired(t, outputDir, "mod", "tidy")
	runGoCommandRequired(t, outputDir, "test", "-run", "TestLiveCommandPrefersAPIOverLocalStore", "./internal/cli")
	assert.Greater(t, requestCount.Load(), int32(0), "generated command should call the live API in auto mode")
}

func TestGeneratedLocalSearchIndexesMeaningfulContent(t *testing.T) {
	t.Parallel()

	apiSpec := adsCampaignSpec()
	apiSpec.Name = "localsearch"
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Search: true}
	require.NoError(t, gen.Generate())

	inlineTest := `package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"localsearch-pp-cli/internal/store"
)

func TestLocalSearchIndexesMeaningfulContent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dbPath := defaultDBPath("localsearch-pp-cli")

	db, err := store.OpenWithContext(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	for _, seed := range []struct {
		resourceType string
		id           string
		data         json.RawMessage
	}{
		{"campaigns", "camp_1", json.RawMessage(` + "`" + `{"id":"camp_1","description":"Blue taxi hotel transfer","currency":"USD","cost":"120.50","created_at":"2026-06-07","account_id":"acct_1","url":"https://example.com/taxi"}` + "`" + `)},
		{"campaigns", "camp_2", json.RawMessage(` + "`" + `{"id":"camp_2","description":"Airport rail pass","currency":"USD","account_id":"acct_1"}` + "`" + `)},
		{"transactions", "tx_1", json.RawMessage(` + "`" + `{"id":"tx_1","description":"Taxi hotel receipt","note":"yellow cab","currency":"USD","account_id":"acct_2"}` + "`" + `)},
		{"transactions", "tx_2", json.RawMessage(` + "`" + `{"id":"tx_2","description":"Museum pass","currency":"USD","account_id":"acct_2"}` + "`" + `)},
	} {
		if err := db.Upsert(seed.resourceType, seed.id, seed.data); err != nil {
			t.Fatalf("upsert %s/%s: %v", seed.resourceType, seed.id, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	fieldNameHits := runLocalSearch(t, dbPath, "description")
	if len(fieldNameHits) != 0 {
		t.Fatalf("searching JSON field name returned %d hits, want 0: %#v", len(fieldNameHits), fieldNameHits)
	}

	punctuatedHits := runLocalSearch(t, dbPath, "taxi-hotel")
	if got := ids(punctuatedHits); !sameIDs(got, []string{"camp_1", "tx_1"}) {
		t.Fatalf("punctuated search ids = %#v, want camp_1 and tx_1", got)
	}

	transactionHits := runLocalSearch(t, dbPath, "taxi-hotel", "--type", "transactions")
	if got := ids(transactionHits); !sameIDs(got, []string{"tx_1"}) {
		t.Fatalf("--type transactions ids = %#v, want tx_1 only", got)
	}

	multiTermHits := runLocalSearch(t, dbPath, "taxi receipt")
	if got := ids(multiTermHits); !sameIDs(got, []string{"tx_1"}) {
		t.Fatalf("multi-term search ids = %#v, want tx_1 only", got)
	}
}

func runLocalSearch(t *testing.T, dbPath, query string, extra ...string) []map[string]any {
	t.Helper()
	root := RootCmd()
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	args := append([]string{"search", query, "--data-source", "local", "--json", "--db", dbPath}, extra...)
	root.SetArgs(args)
	if err := root.Execute(); err != nil {
		t.Fatalf("execute %v: %v; stderr=%s", args, err, stderr.String())
	}
	var payload struct {
		Results []map[string]any ` + "`" + `json:"results"` + "`" + `
	}
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("parse search output: %v\nstdout=%s\nstderr=%s", err, stdout.String(), stderr.String())
	}
	return payload.Results
}

func ids(rows []map[string]any) []string {
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		if id, ok := row["id"].(string); ok {
			out = append(out, id)
		}
	}
	return out
}

func sameIDs(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	seen := make(map[string]int, len(got))
	for _, id := range got {
		seen[id]++
	}
	for _, id := range want {
		seen[id]--
		if seen[id] < 0 {
			return false
		}
	}
	return true
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "local_search_test.go"), []byte(inlineTest), 0o644))

	runGoCommandRequired(t, outputDir, "mod", "tidy")
	runGoCommandRequired(t, outputDir, "test", "-run", "TestLocalSearchIndexesMeaningfulContent", "./internal/cli")
}

// TestSearchTemplateEmptyTypeQueriesGenericFTS pins #1390 — the
// no-type branch must include a generic db.Search(query, limit) call
// alongside the per-table typed Search<Resource> loop. Rows indexed
// only in resources_fts (not in any typed FTS table) otherwise return
// zero on the default search path.
func TestSearchTemplateEmptyTypeQueriesGenericFTS(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("templates", "search.go.tmpl"))
	require.NoError(t, err)
	body := string(data)

	caseEmptyIdx := strings.Index(body, `case "":`)
	require.GreaterOrEqual(t, caseEmptyIdx, 0, "search.go.tmpl must have a case \"\": branch")

	// Anchor on the column-zero `default:` that closes the empty-type
	// branch, so a stray "default:" inside a comment can't shift the
	// slice boundary.
	defaultIdx := strings.Index(body[caseEmptyIdx:], "\n\t\t\tdefault:")
	require.GreaterOrEqual(t, defaultIdx, 0, "search.go.tmpl must have a tab-indented default: after case \"\":")
	emptyBranch := body[caseEmptyIdx : caseEmptyIdx+defaultIdx]

	assert.Contains(t, emptyBranch, "db.Search(query, limit)",
		"case \"\": must call db.Search(query, limit) so rows indexed only in resources_fts (not in a typed FTS table) are returned")
	assert.Contains(t, emptyBranch, `"search resources_fts failed:`,
		"the generic-search error path must mention resources_fts so the failure is debuggable")
}

// TestBrowserLikeUserAgentTemplates pins that BOTH the client.go.tmpl
// and auth_browser.go.tmpl branch User-Agent emission on
// UsesBrowserLikeUserAgent so that cookie/composed/session_handshake
// auth and Kind: synthetic ship a Chrome-shaped UA instead of the
// script-flavored `<cli>-pp-cli/<ver>`. Otherwise WAFs (Wordfence,
// Imperva, Akamai bot-mode, DataDome, Cloudflare bot-fight) bucket
// every CLI request as bot traffic — including the auth-verify call,
// which must clear the same bar or the user can't bootstrap session
// state.
func TestBrowserLikeUserAgentTemplates(t *testing.T) {
	t.Parallel()
	for _, tmpl := range []string{"client.go.tmpl", "auth_browser.go.tmpl"} {
		t.Run(tmpl, func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile(filepath.Join("templates", tmpl))
			require.NoError(t, err)
			body := string(data)

			assert.Contains(t, body, "{{- if .UsesBrowserLikeUserAgent}}",
				"%s must branch UA emission on UsesBrowserLikeUserAgent", tmpl)
			assert.Contains(t, body, "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/148.0.0.0 Safari/537.36",
				"%s must emit a Chrome UA string on the browser-like branch", tmpl)
			assert.Contains(t, body, `"{{.Name}}-pp-cli/{{.Version}}"`,
				"%s must keep the script-flavored UA on the default branch so documented APIs stay identifiable", tmpl)
		})
	}
}

// TestStaleTemplateCoversCommonTimestampFields pins the timestamp-key
// list in pm_stale.go.tmpl so APIs that use modified_at (Asana),
// last_edited_time (Notion), updated (Stripe), and similar variants
// don't silently return zero stale items. The WHERE/ORDER BY/scan
// loop all read from the same constant, so testing the constant is
// the cheap-and-correct way to guard the bug.
func TestStaleTemplateCoversCommonTimestampFields(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("templates", "workflows", "pm_stale.go.tmpl"))
	require.NoError(t, err)
	body := string(data)

	for _, field := range []string{
		"updatedAt",
		"updated_at",
		"updatedDate",
		"modifiedAt",
		"modified_at",
		"lastModified",
		"last_modified",
		"lastEditedTime",
		"last_edited_time",
		"updated",
		"last_updated",
	} {
		assert.Contains(t, body, `"`+field+`"`,
			"pm_stale.go.tmpl must list %q as a stale-timestamp field; %s users return zero results otherwise",
			field, field)
	}

	// Pin the dynamic-build approach so the WHERE/ORDER BY/scan stay in
	// lockstep with the field list — a future maintainer adding a field
	// must update one place, not three.
	assert.Contains(t, body, "buildStaleTimestampPredicate()",
		"pm_stale.go.tmpl should build SQL from staleTimestampFields instead of hardcoding columns")

	// Pin the COALESCE-based ORDER BY so a future refactor doesn't
	// regress to a multi-column sort, which SQLite's NULL-first ASC
	// ordering would corrupt for rows from APIs that don't populate the
	// leading field.
	assert.Contains(t, body, `"COALESCE(" + strings.Join(coalesceArgs, ", ") + ") ASC"`,
		"pm_stale.go.tmpl ORDER BY must COALESCE across staleTimestampFields, not sort multi-column")

	// Pin the typeof-gated WHERE so integer-typed timestamps (Stripe's
	// `updated`) compare against an epoch cutoff rather than the
	// RFC 3339 cutoff. Without the gate SQLite's type-class ordering
	// makes every numeric row unconditionally match the predicate.
	assert.Contains(t, body, "typeof(",
		"pm_stale.go.tmpl WHERE must gate string/numeric comparisons with typeof()")
	assert.Contains(t, body, "cutoffEpoch",
		"pm_stale.go.tmpl must bind a numeric cutoff alongside the RFC 3339 cutoff for integer-typed timestamps")
}

// TestSyncTemplateShortCircuitsOnDryRunSentinel: client.dryRun returns
// `{"dry_run": true}` instead of a real response, and the sync loop
// must detect this with isDryRunResponse and emit a synthetic
// sync_dryrun event before falling through to upsertSingleObject —
// otherwise validate-narrative --full-examples (which auto-appends
// --dry-run) blocks shipcheck on a spurious "missing id for <resource>"
// error.
func TestSyncTemplateShortCircuitsOnDryRunSentinel(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("templates", "helpers.go.tmpl"))
	require.NoError(t, err)
	body := string(data)

	assert.Contains(t, body, "func isDryRunResponse(dryRun bool, data json.RawMessage) bool",
		"helpers.go.tmpl must define isDryRunResponse helper that detects the client.dryRun sentinel")
	syncData, err := os.ReadFile(filepath.Join("templates", "sync.go.tmpl"))
	require.NoError(t, err)
	syncBody := string(syncData)
	assert.Contains(t, syncBody, `"sync_dryrun"`,
		"sync.go.tmpl must emit a sync_dryrun event on the short-circuit path so validate-narrative sees a structured success")

	// Ordering pin: the dry-run check must run BEFORE upsertSingleObject,
	// otherwise the sentinel reaches the upsert path and triggers a spurious
	// "missing id for <resource>" error.
	dryRunCheckIdx := strings.Index(syncBody, "if isDryRunResponseForClient(c, data)")
	upsertSingleIdx := strings.Index(syncBody, "if err := upsertSingleObject(db, resource, data)")
	require.GreaterOrEqual(t, dryRunCheckIdx, 0, "sync.go.tmpl must call isDryRunResponse on the response")
	require.GreaterOrEqual(t, upsertSingleIdx, 0, "sync.go.tmpl must still call upsertSingleObject for live single-object responses")
	assert.Less(t, dryRunCheckIdx, upsertSingleIdx,
		"isDryRunResponse check must run before upsertSingleObject so the dry-run sentinel doesn't fall through to the missing-id error")
}

// TestSearchTemplateEmitsEmptyJSONEnvelope pins the contract: the
// generated `search` command in --json (or piped) mode must always emit
// a valid JSON envelope, including on no matches. Agents pipe stdout
// through json.loads / jq and a silent return-nil breaks parsing.
func TestSearchTemplateEmitsEmptyJSONEnvelope(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("templates", "search.go.tmpl"))
	require.NoError(t, err)
	body := string(data)

	assert.Contains(t, body, `!wantsHumanTable(cmd.OutOrStdout(), flags)`,
		"search.go.tmpl must route explicit machine formats and default piped output through the envelope path even on no matches")
	assert.NotContains(t, body, "selectErrorForDryRun",
		"search is not a dry-run plan path; all-miss --select must still exit 2 even when the persistent --dry-run flag is set")

	// Ordering pin: the machine/piped block must come before the human-mode
	// "No results" stderr line. Reversing the order would skip the JSON
	// envelope on empty results — the original failure mode.
	machineModeIdx := strings.Index(body, "!wantsHumanTable(cmd.OutOrStdout(), flags)")
	noResultsIdx := strings.Index(body, `"No results (source: %s)\n"`)
	require.GreaterOrEqual(t, machineModeIdx, 0)
	require.GreaterOrEqual(t, noResultsIdx, 0)
	assert.Less(t, machineModeIdx, noResultsIdx,
		"machine/piped check must come before the human-mode 'No results' stderr line; otherwise the JSON-envelope path is skipped on empty results")
}

// TestStoreSkipsDeadTablesForResourcesWithoutTypedUpsert pins the gate that
// ties table creation to typed-Upsert generation. Without it, resources
// whose names collide with framework cobra commands get renamed
// `<api-slug>-<name>` and produce 3-column tables that nothing writes to —
// UpsertBatch's switch has no case for them, so inserts only land in
// `resources`. The dead typed table bloats schema without ever being
// populated.
func TestStoreSkipsDeadTablesForResourcesWithoutTypedUpsert(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "demo",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/demo-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"auth": { // Will rename to `demo-auth` (framework collision)
				Description: "Auth tokens",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/auth", Description: "List auth tokens"},
				},
			},
			"items": { // Has typed columns -> keeps its table + Upsert
				Description: "Items",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/items",
						Description: "List items",
						Response:    spec.ResponseDef{Type: "array", Item: "Item"},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"Item": {
				Fields: []spec.TypeField{
					{Name: "id", Type: "string"},
					{Name: "name", Type: "string"},
					{Name: "status", Type: "string"},
					{Name: "created_at", Type: "string", Format: "date-time"},
				},
			},
		},
	}

	// Post-flip: opt out so this test exercises the non-learn shape it asserts.
	apiSpec.Learn.Disabled = true

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true}
	require.NoError(t, gen.Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	store := string(storeSrc)

	// Pin the exact CREATE TABLE set: only resources, sync_state (always
	// emitted), and items (has typed columns) survive. No demo_auth, no
	// renamed-with-suffix dead table, nothing else snuck in. The framework
	// tables (resources, sync_state) are hand-written in the template
	// without safeSQLName, so the regex accepts both quoted and unquoted
	// forms.
	createRe := regexp.MustCompile("`CREATE TABLE IF NOT EXISTS \"?(\\w+)\"? \\(")
	gotTables := map[string]bool{}
	for _, m := range createRe.FindAllStringSubmatch(store, -1) {
		gotTables[m[1]] = true
	}
	assert.Equal(t, map[string]bool{"resources": true, "sync_state": true, "items": true}, gotTables,
		"only typed-table resources + the always-on resources/sync_state should be created")

	// items keeps its typed Upsert; demo_auth/demo-auth gets none.
	assert.Contains(t, store, "func (s *Store) UpsertItems(", "typed Upsert should exist for items")
	assert.NotRegexp(t, regexp.MustCompile(`func \(s \*Store\) Upsert(Demo)?Auth\(`), store,
		"no typed Upsert for the renamed dead resource (under any casing)")

	// Renamed resources still flow through the generic path. Anchor the
	// claim that UpsertBatch keeps writing to `resources` for unknown types.
	assert.Contains(t, store, "upsertGenericResourceTx(tx, resourceType, id",
		"UpsertBatch must still call upsertGenericResourceTx so renamed resources land in `resources`")
}

func TestGenerateStoreKeepsBareResourceTableForPaginatedUnionListWithActionSiblings(t *testing.T) {
	t.Parallel()

	apiSpec, err := openapi.Parse([]byte(`openapi: "3.0.3"
info:
  title: Todoish
  version: "1.0.0"
servers:
  - url: https://api.example.com
paths:
  /projects:
    get:
      tags: [Projects]
      operationId: list_projects
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/PaginatedProjects"
  /projects/{project_id}/archive:
    post:
      tags: [Projects]
      operationId: archive_project
      parameters:
        - name: project_id
          in: path
          required: true
          schema: {type: string}
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                anyOf:
                  - $ref: "#/components/schemas/PersonalProject"
                  - $ref: "#/components/schemas/WorkspaceProject"
                title: Project object
  /sections:
    get:
      tags: [Sections]
      operationId: list_sections
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                type: array
                items:
                  $ref: "#/components/schemas/Section"
  /sections/{section_id}/archive:
    post:
      tags: [Sections]
      operationId: archive_section
      parameters:
        - name: section_id
          in: path
          required: true
          schema: {type: string}
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/Section"
components:
  schemas:
    PaginatedProjects:
      type: object
      required: [results, next_cursor]
      properties:
        results:
          type: array
          items:
            anyOf:
              - $ref: "#/components/schemas/PersonalProject"
              - $ref: "#/components/schemas/WorkspaceProject"
            title: Project object
        next_cursor:
          anyOf:
            - type: string
            - type: "null"
    PersonalProject:
      type: object
      required: [id, name]
      properties:
        id: {type: string}
        name: {type: string}
        color: {type: string}
    WorkspaceProject:
      type: object
      required: [id, name, workspace_id]
      properties:
        id: {type: string}
        name: {type: string}
        workspace_id: {type: string}
    Section:
      type: object
      required: [id, name, project_id]
      properties:
        id: {type: string}
        name: {type: string}
        project_id: {type: string}
`))
	require.NoError(t, err)

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true}
	require.NoError(t, gen.Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	store := string(storeSrc)

	assert.Contains(t, store, `CREATE TABLE IF NOT EXISTS "projects"`,
		"bare projects list resource must keep its typed table even when archive action siblings shard")
	assert.Contains(t, store, `"name" TEXT`,
		"projects table should derive columns from the paginated union list items, not from the envelope")
	assert.Contains(t, store, "func (s *Store) UpsertProjects(",
		"projects rows synced from the list endpoint must have a typed upsert")
	assert.Contains(t, store, `case "projects":`,
		"UpsertBatch must dispatch projects rows into the typed projects table")
	assert.Contains(t, store, `CREATE TABLE IF NOT EXISTS "projects_archive"`,
		"action sibling sharding should remain distinct from the bare resource table")

	runGoCommand(t, outputDir, "test", "./internal/store", "-run", "TestUpsertBatch_PopulatesProjectsTable")
}

func TestGenerateStoreWideResourceFallsBackToJSONOnlyTable(t *testing.T) {
	t.Parallel()

	fields := []spec.TypeField{{Name: "id", Type: "string"}}
	for i := range maxStoreDomainTableColumns {
		fields = append(fields, spec.TypeField{Name: fmt.Sprintf("setting_%d", i), Type: "string"})
	}

	apiSpec := &spec.APISpec{
		Name:    "widecontrol",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/widecontrol-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"control": {
				Description: "Tenant-wide control settings",
				Endpoints: map[string]spec.Endpoint{
					"get": {
						Method:      "GET",
						Path:        "/Control",
						Description: "Get control settings",
						Response:    spec.ResponseDef{Type: "object", Item: "Control"},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"Control": {Fields: fields},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true}
	require.NoError(t, gen.Generate())

	storeSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "store", "store.go"))
	require.NoError(t, err)
	store := string(storeSrc)

	controlCreate := regexp.MustCompile("(?s)`CREATE TABLE IF NOT EXISTS \"control\" \\((.*?)\\)`").FindStringSubmatch(store)
	require.Len(t, controlCreate, 2, "control table should still be emitted as JSON-only")
	assert.Contains(t, controlCreate[1], `"id" TEXT PRIMARY KEY`)
	assert.Contains(t, controlCreate[1], `"data" JSON NOT NULL`)
	assert.Contains(t, controlCreate[1], `"synced_at" DATETIME DEFAULT CURRENT_TIMESTAMP`)
	assert.NotContains(t, controlCreate[1], "setting_1499", "wide typed columns must not be emitted")
	assert.Contains(t, store, "func (s *Store) UpsertControl(", "JSON-only fallback table still needs a typed upsert")

	runGoCommandRequired(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "test", "./internal/store")
}

func TestSchemaWithDependentParentsFallsBackWhenParentColumnExceedsWideCap(t *testing.T) {
	t.Parallel()

	scalarFieldCount := maxStoreDomainTableColumns - len(baseTableColumns)
	fields := []spec.TypeField{}
	for i := range scalarFieldCount {
		fields = append(fields, spec.TypeField{Name: fmt.Sprintf("setting_%d", i), Type: "string"})
	}

	apiSpec := &spec.APISpec{
		Name:    "widechild",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config:  spec.ConfigSpec{Format: "toml", Path: "~/.config/widechild-pp-cli/config.toml"},
		Resources: map[string]spec.Resource{
			"control": {
				Description: "Tenant-wide child settings",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/parents/{parent_id}/control",
						Description: "List child control settings",
						Response:    spec.ResponseDef{Type: "array", Item: "Control"},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"Control": {Fields: fields},
		},
	}

	gen := New(apiSpec, t.TempDir())
	gen.profile = &profiler.APIProfile{
		DependentSyncResources: []profiler.DependentResource{{Name: "control"}},
	}

	control := findTable(gen.schemaWithDependentParents(), "control")
	require.NotNil(t, control)
	assert.True(t, control.JSONOnlyFallback, "parent_id must not push dependent tables over the wide-table cap")
	assert.Equal(t, maxStoreDomainTableColumns+1, control.OriginalColumnCount)

	names := make([]string, 0, len(control.Columns))
	for _, c := range control.Columns {
		names = append(names, c.Name)
	}
	assert.ElementsMatch(t, []string{"id", "data", "synced_at"}, names)
	assert.Empty(t, control.Indexes)
	assert.False(t, control.FTS5)
}

// TestGenerateEndpointTemplateEnvOverridesWireThrough: when the spec
// declares an explicit env-var name for a template placeholder (e.g.
// ST_TENANT_ID for {tenant}), every emitted artifact that touches env-var
// resolution must use the override instead of the default
// <APINAME>_<PLACEHOLDER> convention. Sync also needs to surface the
// template-resolvable path without skipping it as "requires parent context".
func TestGenerateEndpointTemplateEnvOverridesWireThrough(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:                 "servicetitan-crm",
		Description:          "ServiceTitan CRM (test fixture)",
		Version:              "1.0",
		BaseURL:              "https://api.servicetitan.io",
		EndpointTemplateVars: []string{"tenant"},
		EndpointTemplateEnvOverrides: map[string]string{
			"tenant": "ST_TENANT_ID",
		},
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			EnvVars: []string{"ST_API_TOKEN"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/servicetitan-crm-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"customers": {
				Description: "Customers",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:     "GET",
						Path:       "/tenant/{tenant}/customers",
						Pagination: &spec.Pagination{CursorParam: "pageToken", LimitParam: "pageSize"},
						Response:   spec.ResponseDef{Type: "array", Item: "Customer"},
					},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"Customer": {Fields: []spec.TypeField{{Name: "id", Type: "string"}}},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	urlGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "client", "url.go"))
	require.NoError(t, err)
	assert.Regexp(t, `"tenant":\s+"ST_TENANT_ID"`, string(urlGo),
		"templateVarEnvNames must use the spec-declared override, not the SERVICETITAN_CRM_TENANT default")
	assert.NotContains(t, string(urlGo), "SERVICETITAN_CRM_TENANT",
		"the default <APINAME>_<PLACEHOLDER> name must not leak when an override is declared")

	configGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "config", "config.go"))
	require.NoError(t, err)
	assert.Contains(t, string(configGo), `cliutil.EnvOverride("ST_TENANT_ID")`,
		"config Load() must read the override env var name")
	assert.NotContains(t, string(configGo), `cliutil.EnvOverride("SERVICETITAN_CRM_TENANT")`,
		"the default env var name must not appear when an override exists")

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	syncSrc := string(syncGo)
	assert.Contains(t, syncSrc, `"customers": "/tenant/{tenant}/customers"`,
		"defaultSyncResources/syncResourcePath must include the tenant-scoped path with the placeholder preserved")
	assert.Contains(t, syncSrc, `endpointTemplateVarSet = map[string]bool`,
		"sync must declare the template-var set so the unresolved-key check ignores {tenant}")
	assert.Contains(t, syncSrc, `slices.DeleteFunc`,
		"sync must filter template-var placeholders out of the missing-keys list before warning")
	// --path-context is the runtime override hatch for spec-declared
	// EndpointTemplateVars (#1332). It must appear on the sync command when
	// the spec has template-var placeholders so users can fill any {key} at
	// the call site instead of re-exporting an env var.
	assert.Contains(t, syncSrc, `&pathContextFlags, "path-context"`,
		"sync must register the --path-context flag when EndpointTemplateVars is non-empty")
	assert.Contains(t, syncSrc, `parseSyncKVFlags(pathContextFlags, "--path-context")`,
		"sync RunE must parse --path-context entries via the shared KV parser")
	assert.Contains(t, syncSrc, "c.Config.TemplateVars[k] = v",
		"sync must merge --path-context values into Config.TemplateVars so buildURL substitution picks them up")

	readme, err := os.ReadFile(filepath.Join(outputDir, "README.md"))
	require.NoError(t, err)
	assert.Contains(t, string(readme), "ST_TENANT_ID",
		"README must surface the override env var name in the runtime endpoint instructions")

	// Compile the generated tree so the --path-context emission and the
	// Config.TemplateVars merge land as valid Go; a template-level bracket
	// mistake would otherwise pass the string-Contains checks above but
	// blow up at install time for every printed CLI.
	runGoCommand(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "build", "./...")
}

// TestGenerateRootDeclaredEndpointTemplateExtensions: parser fields that
// drive config.go / sync.go / url.go must populate from document-root
// x-tenant-env-var and x-path-template-env-vars (root winning over info)
// and the generated CLI must compile with those overrides wired through.
func TestGenerateRootDeclaredEndpointTemplateExtensions(t *testing.T) {
	t.Parallel()

	apiSpec, err := openapi.Parse([]byte(`
openapi: 3.0.3
info:
  title: Tenant Workspace API
  version: 1.0.0
  x-tenant-env-var: INFO_TENANT_ID
  x-path-template-env-vars:
    workspace:
      env: INFO_WORKSPACE
servers:
  - url: https://api.example.com/{workspace}
paths:
  /tenant/{tenant}/items:
    get:
      operationId: listItems
      parameters:
        - name: tenant
          in: path
          required: true
          schema: {type: string}
      responses:
        "200":
          description: ok
          content:
            application/json:
              schema:
                type: array
                items:
                  type: object
                  properties:
                    id: {type: string}
x-tenant-env-var: ROOT_TENANT_ID
x-path-template-env-vars:
  workspace:
    env: ROOT_WORKSPACE
`))
	require.NoError(t, err)
	assert.Equal(t, "ROOT_TENANT_ID", apiSpec.EndpointTemplateEnvName("tenant"))
	assert.Equal(t, "ROOT_WORKSPACE", apiSpec.EndpointTemplateEnvName("workspace"))

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	urlGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "client", "url.go"))
	require.NoError(t, err)
	urlSrc := string(urlGo)
	assert.Regexp(t, `"tenant":\s+"ROOT_TENANT_ID"`, urlSrc,
		"url.go must wire {tenant} to the root-declared env override")
	assert.Regexp(t, `"workspace":\s+"ROOT_WORKSPACE"`, urlSrc,
		"url.go must wire {workspace} to the root-declared env override")
	assert.NotContains(t, urlSrc, "INFO_TENANT_ID",
		"info-level x-tenant-env-var must lose to the document-root value")
	assert.NotContains(t, urlSrc, "INFO_WORKSPACE",
		"info-level x-path-template-env-vars must lose to the document-root value")

	configGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "config", "config.go"))
	require.NoError(t, err)
	configSrc := string(configGo)
	assert.Contains(t, configSrc, `cliutil.EnvOverride("ROOT_TENANT_ID")`,
		"config Load() must read the root-declared tenant env var")
	assert.Contains(t, configSrc, `cliutil.EnvOverride("ROOT_WORKSPACE")`,
		"config Load() must read the root-declared workspace env var")
	assert.NotContains(t, configSrc, `cliutil.EnvOverride("INFO_TENANT_ID")`)
	assert.NotContains(t, configSrc, `cliutil.EnvOverride("INFO_WORKSPACE")`)

	syncGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	syncSrc := string(syncGo)
	assert.Contains(t, syncSrc, "/tenant/{tenant}/items",
		"sync must keep the tenant-scoped path once the root-declared tenant override is parsed")
	assert.Contains(t, syncSrc, `endpointTemplateVarSet = map[string]bool`,
		"sync must declare the template-var set so the unresolved-key check ignores root-declared placeholders")

	requireGeneratedCompiles(t, outputDir)
}

func TestGenerateSyncIncludesMultiLeafCollectionResources(t *testing.T) {
	t.Parallel()

	apiSpec, err := openapi.Parse([]byte(`
openapi: 3.0.3
info:
  title: Wearable Metrics
  version: "1.0"
servers:
  - url: https://api.example.com
paths:
  /v2/usercollection/daily_sleep:
    get:
      operationId: get_daily_sleep
      parameters:
        - name: start_date
          in: query
          schema: {type: string, format: date}
        - name: end_date
          in: query
          schema: {type: string, format: date}
        - name: next_token
          in: query
          schema: {type: string}
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/DailySleepEnvelope"
  /v2/usercollection/heartrate:
    get:
      operationId: get_heartrate
      parameters:
        - name: start_datetime
          in: query
          schema: {type: string, format: date-time}
        - name: end_datetime
          in: query
          schema: {type: string, format: date-time}
        - name: next_token
          in: query
          schema: {type: string}
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/HeartrateEnvelope"
  /v2/usercollection/personal_info:
    get:
      operationId: get_personal_info
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/PersonalInfoEnvelope"
  /v2/webhook/subscription:
    get:
      operationId: list_webhook_subscriptions
      tags: [oauth]
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/WebhookEnvelope"
components:
  schemas:
    DailySleepEnvelope:
      type: object
      properties:
        data:
          type: array
          items:
            $ref: "#/components/schemas/DailySleep"
        next_token:
          type: string
          nullable: true
    HeartrateEnvelope:
      type: object
      properties:
        data:
          type: array
          items:
            $ref: "#/components/schemas/Heartrate"
        next_token:
          type: string
          nullable: true
    PersonalInfoEnvelope:
      type: object
      properties:
        data:
          type: array
          items:
            $ref: "#/components/schemas/PersonalInfo"
    WebhookEnvelope:
      type: object
      properties:
        data:
          type: array
          items:
            $ref: "#/components/schemas/Webhook"
    DailySleep:
      type: object
      properties:
        id: {type: string}
        day: {type: string, format: date}
    Heartrate:
      type: object
      properties:
        id: {type: string}
        timestamp: {type: string, format: date-time}
    PersonalInfo:
      type: object
      properties:
        id: {type: string}
        age: {type: integer}
    Webhook:
      type: object
      properties:
        id: {type: string}
`))
	require.NoError(t, err)

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, gen.Generate())

	syncSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	src := string(syncSrc)

	assert.Contains(t, src, `"/v2/usercollection/daily_sleep"`,
		"syncResourcePath must include every data list resource under a shared collection prefix")
	assert.Contains(t, src, `"/v2/usercollection/heartrate"`,
		"syncResourcePath must include sibling list resources instead of collapsing to one resource")
	assert.Contains(t, src, `"/v2/usercollection/personal_info"`,
		"single-page data resources under the shared prefix must stay syncable")
	assert.Contains(t, src, `"/v2/webhook/subscription"`,
		"auth-tagged resources remain accepted when explicitly requested")

	defaultResources := regexp.MustCompile(`(?s)func defaultSyncResources\(\) \[\]string \{(.*?)\n\}`).FindStringSubmatch(src)
	require.Len(t, defaultResources, 2)
	assert.Contains(t, defaultResources[1], `"usercollection",`)
	assert.Contains(t, defaultResources[1], `"usercollection-heartrate",`)
	assert.Contains(t, defaultResources[1], `"usercollection-personal-info",`)
	assert.NotContains(t, defaultResources[1], `"usercollection-daily-sleep",`,
		"daily_sleep should stay absorbed by the canonical usercollection resource")
	assert.NotContains(t, defaultResources[1], `"webhook",`,
		"auth-tagged webhook resources must stay out of the default sync set")

	paginationSwitch := regexp.MustCompile(`(?s)func resourceSupportsPagination\(resource string\) bool \{(.*?)\n\}`).FindStringSubmatch(src)
	require.Len(t, paginationSwitch, 2)
	assert.Contains(t, paginationSwitch[1], `case "usercollection":`)
	assert.Contains(t, paginationSwitch[1], `case "usercollection-heartrate":`)
	assert.NotContains(t, paginationSwitch[1], `case "usercollection-personal-info":`,
		"single-object resources without cursor params must not be marked paginated")
	assert.Contains(t, src, `cursorParam:    "next_token"`,
		"the generated sync layer must derive the API cursor param instead of hardcoding after")
	assert.NotContains(t, src, `"time/tzdata"`,
		"a date window with no named zone must not embed the zone database")

	sinceFormatTest := `package cli

import "testing"

func TestSyncSinceParamFormatForDateOnlyResources(t *testing.T) {
	if got := syncResourceSinceParamFormat("usercollection"); got != "date" {
		t.Fatalf("daily sleep since format = %q, want date", got)
	}
	// The canonical usercollection endpoint is daily_sleep because no endpoint is named list and get_daily_sleep sorts before get_heartrate.
	if got := syncResourceSinceParamFormat("usercollection-heartrate"); got != "date-time" {
		t.Fatalf("heartrate since format = %q, want date-time", got)
	}
	if got := formatSyncSinceValue("2026-06-07T12:34:56Z", "date"); got != "2026-06-07" {
		t.Fatalf("date-formatted since value = %q, want YYYY-MM-DD", got)
	}
	if got := formatSyncSinceValue("2026-06-07T12:34:56.789Z", "date"); got != "2026-06-07" {
		t.Fatalf("date-formatted fractional since value = %q, want YYYY-MM-DD", got)
	}
	if got := formatSyncSinceValue("not-a-date-value", "date"); got != "not-a-date-value" {
		t.Fatalf("invalid date-formatted since value = %q, want original value", got)
	}
	if got := formatSyncSinceValue("2026-06-07T12:34:56Z", "date-time"); got != "2026-06-07T12:34:56Z" {
		t.Fatalf("date-time since value = %q, want original RFC3339", got)
	}
	if got := formatSyncSinceValue("2026-06-07T12:34:56Z", "odata-conditions:_info/lastUpdated"); got != "_info/lastUpdated > [2026-06-07T12:34:56Z]" {
		t.Fatalf("odata conditions since value = %q, want bracketed conditions expression", got)
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "internal", "cli", "sync_since_format_test.go"), []byte(sinceFormatTest), 0o644))
	runGoCommandRequired(t, outputDir, "mod", "tidy")
	runGoCommand(t, outputDir, "test", "./internal/cli", "-run", "^TestSyncSinceParamFormatForDateOnlyResources$")
}

func TestGenerateGlobalPathTemplateVarRootFlag(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:                 "tenant-scope",
		Description:          "Tenant-scoped API (test fixture)",
		Version:              "1.0",
		BaseURL:              "https://api.example.com",
		EndpointTemplateVars: []string{"tenant_id"},
		EndpointTemplateEnvOverrides: map[string]string{
			"tenant_id": "TENANT_SCOPE_TENANT_ID",
		},
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			EnvVars: []string{"TENANT_SCOPE_TOKEN"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/tenant-scope-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"accounts": {
				Description: "Accounts",
				Endpoints: map[string]spec.Endpoint{
					"list":   {Method: "GET", Path: "/tenants/{tenant_id}/accounts", Response: spec.ResponseDef{Type: "array", Item: "Account"}},
					"get":    {Method: "GET", Path: "/tenants/{tenant_id}/accounts/{account_id}", Response: spec.ResponseDef{Type: "object", Item: "Account"}},
					"create": {Method: "POST", Path: "/tenants/{tenant_id}/accounts", Body: []spec.Param{{Name: "name", Type: "string", Required: true}}, Response: spec.ResponseDef{Type: "object", Item: "Account"}},
				},
			},
			"contacts": {
				Description: "Contacts",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/tenants/{tenant_id}/contacts", Response: spec.ResponseDef{Type: "array", Item: "Contact"}},
					"get":  {Method: "GET", Path: "/contacts/{contact_id}", Response: spec.ResponseDef{Type: "object", Item: "Contact"}},
				},
			},
		},
		Types: map[string]spec.TypeDef{
			"Account": {Fields: []spec.TypeField{{Name: "id", Type: "string"}, {Name: "name", Type: "string"}}},
			"Contact": {Fields: []spec.TypeField{{Name: "id", Type: "string"}}},
		},
	}
	apiSpec.EnrichPathParams()

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	rootGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "root.go"))
	require.NoError(t, err)
	rootSrc := string(rootGo)
	assert.Contains(t, rootSrc, `StringVar(&flags.templateVarTenantId, "tenant-id", ""`,
		"global tenant path var must be emitted as a persistent root flag")
	assert.Contains(t, rootSrc, `cfg.TemplateVars["tenant_id"] = f.templateVarTenantId`,
		"root flag must override the env-populated Config.TemplateVars value")

	accountsGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "accounts_list.go"))
	require.NoError(t, err)
	assert.Contains(t, string(accountsGo), `Use:         "list"`,
		"global path var should not appear as a per-command positional")
	assert.NotContains(t, string(accountsGo), "<tenant_id>")

	accountsGetGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "accounts_get.go"))
	require.NoError(t, err)
	assert.Contains(t, string(accountsGetGo), `Use:   "get <account_id>"`,
		"sparse path params must remain per-command positionals")
	assert.NotContains(t, string(accountsGetGo), "<tenant_id>")

	mcpGo, err := os.ReadFile(filepath.Join(outputDir, "internal", "mcp", "tools.go"))
	require.NoError(t, err)
	mcpSrc := string(mcpGo)
	accountsListTool := generatedMCPToolBlock(t, mcpSrc, "accounts_list")
	assert.Contains(t, accountsListTool, `mcplib.WithString("tenant_id", mcplib.Description("Path template value for {tenant_id}; overrides env/config for this MCP call"))`,
		"MCP endpoint tools must expose a per-call override matching the CLI root flag")
	assert.Contains(t, mcpSrc, `Location: "template"`,
		"MCP handler binding must route tenant_id into Config.TemplateVars instead of query params")
	assert.Contains(t, mcpSrc, `c.Config.TemplateVars[binding.WireName] = formatMCPParamValue(v)`,
		"MCP handler must merge global template inputs into Config.TemplateVars before the request")
	contactsGetTool := generatedMCPToolBlock(t, mcpSrc, "contacts_get")
	assert.NotContains(t, contactsGetTool, `"tenant_id"`,
		"MCP tools for paths that do not contain the promoted placeholder must not expose the root-scoped input")

	runGoCommand(t, outputDir, "mod", "tidy")
	binaryPath := filepath.Join(outputDir, "tenant-scope-pp-cli")
	runGoCommand(t, outputDir, "build", "-o", binaryPath, "./cmd/tenant-scope-pp-cli")

	cmd := exec.Command(binaryPath, "accounts", "list", "--tenant-id", "flag/tenant 1", "--dry-run")
	cmd.Env = append(os.Environ(),
		"TENANT_SCOPE_TOKEN=test-token",
		"TENANT_SCOPE_TENANT_ID=env-tenant",
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	assert.Contains(t, string(out), "GET https://api.example.com/tenants/flag%2Ftenant%201/accounts",
		"root flag value must feed buildURL path substitution, escape as one path segment, and win over env")
	assert.NotContains(t, string(out), "env-tenant")
}

func generatedMCPToolBlock(t *testing.T, src, toolName string) string {
	t.Helper()
	anchor := fmt.Sprintf(`mcplib.NewTool("%s"`, toolName)
	start := strings.Index(src, anchor)
	require.NotEqual(t, -1, start, "generated MCP tool %q missing", toolName)
	rest := src[start:]
	end := strings.Index(rest, "\n\t\t),\n\t\tmakeAPIHandler")
	require.NotEqual(t, -1, end, "generated MCP tool %q block boundary missing", toolName)
	return rest[:end]
}

// TestGenerateParentNoSubcommandRunE_WiredOnResourceParents: every generated
// resource parent command must wire the parentNoSubcommandRunE helper so
// invocations without a subcommand in --agent / --json mode get a structured
// JSON error instead of human-readable cobra help on stdout. Before the fix,
// agents driving the CLI silently received help text and exit 0. The helper
// also has to be defined exactly once in helpers.go so the generated package
// compiles. Multi-endpoint resources are exercised so a parent is actually
// emitted (single-endpoint resources get promoted to a direct subcommand).
func TestGenerateParentNoSubcommandRunE_WiredOnResourceParents(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("parent-runE-wired")
	apiSpec.Resources = map[string]spec.Resource{
		"items": {
			Description: "Manage items",
			Endpoints: map[string]spec.Endpoint{
				"list": {Method: "GET", Path: "/items", Description: "List items"},
				"get":  {Method: "GET", Path: "/items/{id}", Description: "Get one item"},
			},
		},
	}
	apiSpec.Share = spec.ShareConfig{Enabled: true, SnapshotTables: []string{"items"}}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, gen.Generate())

	helpersSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
	require.NoError(t, err)
	assert.Contains(t, string(helpersSrc), "func parentNoSubcommandRunE(flags *rootFlags)",
		"helpers.go must define parentNoSubcommandRunE so generated parents can wire it")
	assert.Contains(t, string(helpersSrc), `"subcommand required"`,
		"the helper must emit a structured JSON error envelope")
	assert.Contains(t, string(helpersSrc), `"valid_subcommands"`,
		"the JSON envelope must list valid subcommands so agents can self-correct")

	parentSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "items.go"))
	require.NoError(t, err)
	assert.Regexp(t, `RunE:\s+parentNoSubcommandRunE\(flags\)`, string(parentSrc),
		"the resource parent must call the shared helper instead of falling through to cobra's default help")
	assert.Contains(t, string(parentSrc), `"pp:parent-group": "true"`,
		"the resource parent must identify the generated no-subcommand shim to live dogfood")

	authSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "auth.go"))
	require.NoError(t, err)
	assert.Regexp(t, `RunE:\s+parentNoSubcommandRunE\(flags\)`, string(authSrc),
		"the auth parent shares the same bug class and must wire the helper too")

	profileSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "profile.go"))
	require.NoError(t, err)
	assert.Regexp(t, `RunE:\s+parentNoSubcommandRunE\(flags\)`, string(profileSrc),
		"the profile parent shares the same bug class and must wire the helper too")

	workflowSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "channel_workflow.go"))
	require.NoError(t, err)
	assert.Regexp(t, `RunE:\s+parentNoSubcommandRunE\(flags\)`, string(workflowSrc),
		"the workflow parent shares the same bug class and must wire the helper too")

	shareSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "share_commands.go"))
	require.NoError(t, err)
	assert.Regexp(t, `RunE:\s+parentNoSubcommandRunE\(flags\)`, string(shareSrc),
		"the share parent shares the same bug class and must wire the helper too")
}

func TestGenerateParentGroupersEmitReadOnlyAnnotation(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("parent-grouper-readonly")
	apiSpec.Resources = map[string]spec.Resource{
		"items": {
			Description: "Manage items",
			Endpoints: map[string]spec.Endpoint{
				"list": {Method: "GET", Path: "/items", Description: "List items"},
				"get":  {Method: "GET", Path: "/items/{id}", Description: "Get one item"},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, gen.Generate())

	parentSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "items.go"))
	require.NoError(t, err)
	assert.Contains(t, string(parentSrc), `"mcp:read-only": "true"`,
		"parent groupers must always emit mcp:read-only=true so cobratree/tools-audit treat them as read-only")
	assert.Contains(t, string(parentSrc), `"pp:typed-exit-codes": "0,2"`,
		"parent groupers intentionally exit 2 for bare usage, so generated commands must declare that typed exit code")
	assert.Regexp(t, `RunE:\s+parentNoSubcommandRunE\(flags\)`, string(parentSrc),
		"test fixture must exercise a parent grouper command, not a promoted single-endpoint command")
}

func TestGenerateParentCommandShorts_AreAgentGradeForGroupers(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("parent-short-agent-grade")
	apiSpec.Resources = map[string]spec.Resource{
		"accounts": {
			Description: "Manage accounts",
			Endpoints: map[string]spec.Endpoint{
				"list": {Method: "GET", Path: "/accounts", Description: "List accounts"},
				"get":  {Method: "GET", Path: "/accounts/{id}", Description: "Get one account"},
			},
			SubResources: map[string]spec.Resource{
				"attachments": {
					Description: "Manage attachments",
					Endpoints: map[string]spec.Endpoint{
						"list": {Method: "GET", Path: "/accounts/{account_id}/attachments", Description: "List account attachments"},
						"get":  {Method: "GET", Path: "/accounts/{account_id}/attachments/{id}", Description: "Get an account attachment"},
					},
				},
				"cancel": {
					Description: "Manage cancel",
					Endpoints: map[string]spec.Endpoint{
						"create": {Method: "POST", Path: "/accounts/{account_id}/cancel", Description: "Cancel an account"},
						"status": {Method: "GET", Path: "/accounts/{account_id}/cancel", Description: "Get cancellation status"},
					},
				},
				"reports": {
					Description: "Manage reports",
					Endpoints: map[string]spec.Endpoint{
						"query": {Method: "POST", Path: "/accounts/{account_id}/reports/query", Description: "Query account reports"},
					},
				},
				"jobs": {
					Description: "Manage jobs",
					Endpoints: map[string]spec.Endpoint{
						"run": {Method: "POST", Path: "/accounts/{account_id}/jobs/run", Description: "Run account jobs"},
					},
				},
			},
		},
		"teams": {
			Description: "Manage teams",
			SubResources: map[string]spec.Resource{
				"members": {
					Description: "Manage members",
					Endpoints: map[string]spec.Endpoint{
						"list": {Method: "GET", Path: "/teams/{team_id}/members", Description: "List team members"},
						"get":  {Method: "GET", Path: "/teams/{team_id}/members/{id}", Description: "Get a team member"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	accountSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "accounts.go"))
	require.NoError(t, err)
	assert.Regexp(t, `Short:\s+"List and get accounts"`, string(accountSrc),
		"top-level generated parent groupers need agent-grade descriptions, not thin Manage stubs")

	attachmentsSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "accounts_attachments.go"))
	require.NoError(t, err)
	assert.Regexp(t, `Short:\s+"List and get attachments for accounts"`, string(attachmentsSrc),
		"nested noun groupers should carry parent context in their Short")

	cancelSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "accounts_cancel.go"))
	require.NoError(t, err)
	assert.Regexp(t, `Short:\s+"Run cancel operations for accounts"`, string(cancelSrc),
		"verb-shaped groupers should not emit nonsense like Manage cancel")

	reportsSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "accounts_reports.go"))
	require.NoError(t, err)
	assert.Regexp(t, `Short:\s+"Query reports for accounts"`, string(reportsSrc),
		"POST query-style groupers should describe read-shaped actions, not create operations")
	assert.NotRegexp(t, `Short:\s+"Create reports for accounts"`, string(reportsSrc),
		"read-shaped POST endpoints must not be mislabeled as creates")

	jobsSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "accounts_jobs.go"))
	require.NoError(t, err)
	assert.Regexp(t, `Short:\s+"Run jobs for accounts"`, string(jobsSrc),
		"common action-style POST endpoints should use their endpoint verb, not the generic create fallback")
	assert.NotRegexp(t, `Short:\s+"Create jobs for accounts"`, string(jobsSrc),
		"action-style POST endpoints must not be mislabeled as creates")

	teamsSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "teams.go"))
	require.NoError(t, err)
	assert.Regexp(t, `Short:\s+"Manage teams command groups"`, string(teamsSrc),
		"endpoint-less parent groupers should still avoid thin Manage stubs")
	assert.False(t, naming.IsThinCommandShort("Manage teams command groups"),
		"endpoint-less parent fallback must stay above the tools-audit thin-short floor")

	topLevelReportsShort := parentCommandShort("reports", "", spec.Resource{
		Description: "Manage reports",
		Endpoints: map[string]spec.Endpoint{
			"query": {Method: "POST", Path: "/reports/query", Description: "Query reports"},
		},
	}, "")
	assert.Equal(t, "Manage reports command groups", topLevelReportsShort,
		"single-action top-level groupers should fall back when the action-derived Short is still thin")
	assert.NotEqual(t, "Query reports", topLevelReportsShort,
		"top-level parent groupers must not emit action-derived Shorts that tools-audit still flags")
}

func TestParentCommandInfoDescriptionShort(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		description string
		want        string
	}{
		{
			name:        "first sentence",
			description: "Coordinate video publishing workflows across channels. This second sentence belongs in longer docs.",
			want:        "Coordinate video publishing workflows across channels.",
		},
		{
			name:        "thin first sentence does not fall through",
			description: "API. Coordinate video publishing workflows across channels.",
			want:        "",
		},
		{
			name:        "abbreviation period stays in first sentence",
			description: "The U.S. Census Bureau API provides access to datasets. This second sentence belongs in longer docs.",
			want:        "The U.S. Census Bureau API provides access to datasets.",
		},
		{
			name:        "decimal period stays in first sentence",
			description: "Use the v2.0 reporting API for exports. This second sentence belongs in longer docs.",
			want:        "Use the v2.0 reporting API for exports.",
		},
		{
			name:        "version placeholder period stays in first sentence",
			description: "Use the v1.x reporting API for exports. This second sentence belongs in longer docs.",
			want:        "Use the v1.x reporting API for exports.",
		},
		{
			name:        "long version placeholder sentence stays useful",
			description: "Use the v1.x reporting API for exporting analytics dashboards billing records team usage metrics attribution windows cohort slices retention curves and billing forecasts. This second sentence belongs in longer docs.",
			want:        "Use the v1.x reporting API for exporting analytics dashboards billing records team usage metrics attribution windows",
		},
		{
			name:        "long first sentence stays compact",
			description: "Coordinate video publishing workflows across channels, regions, partners, approval queues, localization states, analytics exports, campaign plans, compliance reviews, and publishing calendars. This second sentence belongs in longer docs.",
			want:        "Coordinate video publishing workflows across channels, regions, partners, approval queues, localization states",
		},
		{
			name:        "no punctuation uses full description",
			description: "Coordinate video publishing workflows across channels",
			want:        "Coordinate video publishing workflows across channels",
		},
		{
			name:        "long unpunctuated description stays compact",
			description: "Coordinate video publishing workflows across channels regions partners approval queues localization states analytics exports campaign plans compliance reviews and publishing calendars",
			want:        "Coordinate video publishing workflows across channels regions partners approval queues localization states analytics",
		},
		{
			name:        "thin unpunctuated description ignored",
			description: "Video API",
			want:        "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, parentCommandInfoDescriptionShort(tt.description))
		})
	}
}

func TestGenerateParentCommandShorts_UseOpenAPIProseFallbacks(t *testing.T) {
	t.Parallel()

	t.Run("tag description", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
openapi: 3.0.3
info:
  title: Billing API
  version: 1.0.0
  description: Generic billing API fallback.
servers:
  - url: https://api.example.com
tags:
  - name: Customers
    description: Manage customer records, subscriptions, and billing profiles.
paths:
  /customers:
    get:
      operationId: listCustomers
      tags: [Customers]
      summary: List customers
      responses:
        '200':
          description: OK
  /customers/{customer_id}:
    get:
      operationId: getCustomer
      tags: [Customers]
      summary: Get customer
      parameters:
        - name: customer_id
          in: path
          required: true
          schema:
            type: string
      responses:
        '200':
          description: OK
`)

		apiSpec, err := openapi.Parse(data)
		require.NoError(t, err)

		outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
		require.NoError(t, New(apiSpec, outputDir).Generate())

		src, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "customers.go"))
		require.NoError(t, err)
		assert.Regexp(t, `Short:\s+"Manage customer records, subscriptions, and billing profiles\."`, string(src))
		assert.NotRegexp(t, `Short:\s+"Generic billing API fallback\."`, string(src))
	})

	t.Run("info description first sentence", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
openapi: 3.0.3
info:
  title: Video API
  version: 1.0.0
  description: Coordinate video publishing workflows across channels. This second sentence belongs in longer docs.
servers:
  - url: https://api.example.com
paths:
  /videos:
    get:
      operationId: listVideos
      summary: List videos
      responses:
        '200':
          description: OK
  /videos/{video_id}:
    get:
      operationId: getVideo
      summary: Get video
      parameters:
        - name: video_id
          in: path
          required: true
          schema:
            type: string
      responses:
        '200':
          description: OK
`)

		apiSpec, err := openapi.Parse(data)
		require.NoError(t, err)

		outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
		require.NoError(t, New(apiSpec, outputDir).Generate())

		src, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "videos.go"))
		require.NoError(t, err)
		assert.Regexp(t, `Short:\s+"Coordinate video publishing workflows across channels\."`, string(src))
		assert.NotRegexp(t, `This second sentence`, string(src))
	})

	t.Run("multi resource spec keeps resource-specific shorts", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
openapi: 3.0.3
info:
  title: Commerce API
  version: 1.0.0
  description: Coordinate commerce workflows across customer and invoice records.
servers:
  - url: https://api.example.com
paths:
  /customers:
    get:
      operationId: listCustomers
      summary: List customers
      responses:
        '200':
          description: OK
  /customers/{customer_id}:
    get:
      operationId: getCustomer
      summary: Get customer
      parameters:
        - name: customer_id
          in: path
          required: true
          schema:
            type: string
      responses:
        '200':
          description: OK
  /invoices:
    get:
      operationId: listInvoices
      summary: List invoices
      responses:
        '200':
          description: OK
  /invoices/{invoice_id}:
    get:
      operationId: getInvoice
      summary: Get invoice
      parameters:
        - name: invoice_id
          in: path
          required: true
          schema:
            type: string
      responses:
        '200':
          description: OK
`)

		apiSpec, err := openapi.Parse(data)
		require.NoError(t, err)

		outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
		require.NoError(t, New(apiSpec, outputDir).Generate())

		customersSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "customers.go"))
		require.NoError(t, err)
		assert.Regexp(t, `Short:\s+"List and get customers"`, string(customersSrc))
		assert.NotRegexp(t, `Coordinate commerce workflows`, string(customersSrc))

		invoicesSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "invoices.go"))
		require.NoError(t, err)
		assert.Regexp(t, `Short:\s+"List and get invoices"`, string(invoicesSrc))
		assert.NotRegexp(t, `Coordinate commerce workflows`, string(invoicesSrc))
	})
}

// TestSyncWarningEmitsValidJSON guards the contract that sync_warning events
// are emitted as valid single-line JSON. The message field carries an upstream
// error body that can be multi-line pretty-printed JSON; the old raw
// fmt.Fprintf path escaped only quotes, so embedded newlines broke the NDJSON
// stream (dogfood json_fidelity rejected it). The generated code must route
// warnings through syncWarningJSON, which marshals the event.
func TestSyncWarningEmitsValidJSON(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "warnjson",
		Version: "0.1.0",
		BaseURL: "https://warnjson.example.com",
		Auth:    spec.AuthConfig{Type: "none"},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/warnjson-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"messages": {
				Description: "Messages",
				Endpoints: map[string]spec.Endpoint{
					"list": {
						Method:      "GET",
						Path:        "/messages",
						Description: "List messages",
						Response:    spec.ResponseDef{Type: "array"},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true}
	require.NoError(t, gen.Generate())

	helpersSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "helpers.go"))
	require.NoError(t, err)
	assert.Contains(t, string(helpersSrc), "func syncWarningJSON(",
		"helpers.go must define syncWarningJSON")
	assert.Contains(t, string(helpersSrc), "json.Marshal(payload)",
		"syncWarningJSON must marshal the event rather than interpolate it")

	syncSrc, err := os.ReadFile(filepath.Join(outputDir, "internal", "cli", "sync.go"))
	require.NoError(t, err)
	assert.Contains(t, string(syncSrc), "syncWarningJSON(",
		"sync.go must route sync_warning events through syncWarningJSON")
	assert.NotContains(t, string(syncSrc), `ReplaceAll(w.Message`,
		"sync.go must not quote-only-escape the warning message (drops newline escaping)")
	// Compile-level proof for the emitted sync.go + helpers.go is covered by
	// scripts/verify-generator-output.sh (which builds the generate-golden-api
	// module, exercising the syncWarningJSON call site); asserting the contract
	// here keeps the canary close to the template change.
}

// TestGenerateSkipsOptionsEndpoints exercises the guards that drop
// OPTIONS-method endpoints before the per-endpoint render loop in
// generator.go. The guards exist because command_endpoint.go.tmpl's
// HTTP-method branch table covers GET/HEAD, POST, PUT, PATCH, and DELETE
// — any other method (OPTIONS in the case observed in browser-sniffed
// HARs from real-world sites) falls through, producing a .go file that
// references undefined template-local identifiers (statusCode, data, c)
// and breaks `go build`.
//
// Without this test the guards are only exercised by a real customer HAR
// containing OPTIONS endpoints — the existing testdata/ corpus has none
// (confirmed via grep at the time of the patch), so a future refactor
// that accidentally removes either continue would silently regress the
// fix and only surface in end-to-end smoke tests.
//
// The test asserts both the structural property (no *_options_*.go file
// emitted at either nesting level) and the behavioral property (the
// resulting CLI still compiles), so a regression where the files are
// emitted under a different name would still trip the go build at the
// end.
func TestGenerateSkipsOptionsEndpoints(t *testing.T) {
	t.Parallel()

	apiSpec := &spec.APISpec{
		Name:    "skipoptions",
		Version: "0.1.0",
		BaseURL: "https://api.example.com",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "Authorization",
			Format:  "Bearer {token}",
			EnvVars: []string{"SKIPOPTIONS_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/skipoptions-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"things": {
				Description: "Manage things",
				Endpoints: map[string]spec.Endpoint{
					// Normal GET — must be emitted.
					"list": {Method: "GET", Path: "/things", Description: "List things"},
					// OPTIONS at top-level — must NOT be emitted (the patch
					// under test, top-level resource loop).
					"options-things": {Method: "OPTIONS", Path: "/things", Description: "CORS preflight"},
				},
				SubResources: map[string]spec.Resource{
					"items": {
						Description: "Items under a thing",
						Endpoints: map[string]spec.Endpoint{
							// Normal sub-resource GET — must be emitted.
							"get": {
								Method:      "GET",
								Path:        "/things/{thingId}/items",
								Description: "Get items",
								Params:      []spec.Param{{Name: "thingId", Type: "string", Required: true, Positional: true}},
							},
							// OPTIONS at sub-resource — must NOT be emitted
							// (the patch under test, sub-resource loop).
							"options-items": {
								Method:      "OPTIONS",
								Path:        "/things/{thingId}/items",
								Description: "CORS preflight",
								Params:      []spec.Param{{Name: "thingId", Type: "string", Required: true, Positional: true}},
							},
						},
					},
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	require.NoError(t, New(apiSpec, outputDir).Generate())

	cliDir := filepath.Join(outputDir, "internal", "cli")

	// Sanity: the normal endpoints must still be emitted. Without these,
	// a generator change that drops EVERY endpoint would pass the
	// negative assertions below and we wouldn't notice.
	for _, name := range []string{"things_list.go", "things_items_get.go"} {
		_, err := os.Stat(filepath.Join(cliDir, name))
		require.NoError(t, err, "expected normal endpoint file %s to be emitted", name)
	}

	// The patch under test: OPTIONS endpoint files at both nesting
	// levels must NOT be emitted.
	for _, name := range []string{
		"things_options-things.go",
		"things_items_options-items.go",
	} {
		_, err := os.Stat(filepath.Join(cliDir, name))
		require.True(t, os.IsNotExist(err), "OPTIONS endpoint file %s must NOT be emitted", name)
	}

	// Behavioral confirmation: the generated CLI compiles cleanly.
	// Catches the case where a future refactor *renames* the emitted
	// files (passing the absence checks above) but still emits
	// uncompileable Go.
	runGoCommand(t, outputDir, "build", "./...")
}

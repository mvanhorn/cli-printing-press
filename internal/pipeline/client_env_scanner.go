package pipeline

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
)

// systemEnvVarDenylist names env vars the manifest reconciler must never
// promote to user_config, even when internal/config or internal/client
// reads them. Keys are uppercase; matching is case-insensitive.
//
// The set is platform conventions a process inherits (home, temp, PATH,
// Windows shell folders) plus harness flags the verifier injects. They
// are not credentials and not per-CLI knobs. Injecting ${user_config.appdata}
// breaks the Windows default path lookup when a host leaves the template
// unresolved. Every XDG_* name is denied even when it is not listed here.
// The match is exact, so a prefixed name such as <API>_USERNAME stays.
var systemEnvVarDenylist = map[string]struct{}{
	"HOME":                            {},
	"USERPROFILE":                     {},
	"HOMEDRIVE":                       {},
	"HOMEPATH":                        {},
	"USERNAME":                        {},
	"APPDATA":                         {},
	"LOCALAPPDATA":                    {},
	"PROGRAMFILES":                    {},
	"PROGRAMFILES(X86)":               {},
	"PROGRAMDATA":                     {},
	"PATH":                            {},
	"TEMP":                            {},
	"TMP":                             {},
	"TMPDIR":                          {},
	"XDG_CACHE_HOME":                  {},
	"XDG_CONFIG_HOME":                 {},
	"XDG_DATA_HOME":                   {},
	"XDG_RUNTIME_DIR":                 {},
	"XDG_STATE_HOME":                  {},
	"PRINTING_PRESS_VERIFY":           {},
	"PRINTING_PRESS_VERIFY_LIVE_HTTP": {},
	"PRINTING_PRESS_DOGFOOD":          {},
}

const configFileEnvSuffix = "_CONFIG"

// nonCredentialEnvSuffixes are per-instance, non-secret inputs that
// internal/config (and occasionally internal/client) reads via os.Getenv
// or cliutil.EnvOverride. Absence does not affect authentication, so
// discovered entries stay non-sensitive. Vars with a compile-time
// fallback are omitted from the MCPB manifest; vars without one stay
// required.
var nonCredentialEnvSuffixes = []string{
	"_USER_AGENT",
	"_BASE_URL",
	"_BASE_PATH",
	"_AUTHORIZATION_URL",
	"_DEVICE_AUTHORIZATION_URL",
	"_TOKEN_URL",
	"_AUTH_ROLE",
	"_SKIP_TLS_VERIFY",
	"_CA_CERT",
	"_TLS_SERVER_NAME",
	"_OAUTH_SCOPE",
	"_TENANT_ID",
	"_SUBDOMAIN",
	"_REGION",
}

// Only the generated HTTP client and config loader: those packages own
// per-instance request settings. Broader trees (cmd/, internal/cli/) mix
// debug flags, test helpers, and IDE shims into the same Getenv pattern.
var operatorEnvScanPackages = []string{
	filepath.Join("internal", "client"),
	filepath.Join("internal", "config"),
}

func scanClientEnvReads(dir string) ([]string, error) {
	seen := make(map[string]struct{})
	for _, rel := range operatorEnvScanPackages {
		if err := scanPackageEnvReads(filepath.Join(dir, rel), seen); err != nil {
			return nil, err
		}
	}

	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	return names, nil
}

func scanPackageEnvReads(pkgDir string, seen map[string]struct{}) error {
	entries, err := os.ReadDir(pkgDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("reading env-scan dir %s: %w", pkgDir, err)
	}

	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		if strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		path := filepath.Join(pkgDir, e.Name())
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			// One malformed file must not block the rest of the
			// install-prompt inventory; stderr names the skip so
			// publish operators can see it.
			fmt.Fprintf(os.Stderr, "warning: skipping unparseable env-scan file %s: %v\n", path, err)
			continue
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || !isScannedEnvReadCall(call) {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			name, err := strconv.Unquote(lit.Value)
			if err != nil || name == "" {
				return true
			}
			if isDeniedDiscoveredEnvVar(name) {
				return true
			}
			seen[name] = struct{}{}
			return true
		})
	}
	return nil
}

func isScannedEnvReadCall(call *ast.CallExpr) bool {
	if call == nil || len(call.Args) != 1 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	switch {
	case pkg.Name == "os" && sel.Sel.Name == "Getenv":
		return true
	case pkg.Name == "cliutil" && sel.Sel.Name == "EnvOverride":
		return true
	default:
		return false
	}
}

func isPlatformEnvVar(name string) bool {
	upper := strings.ToUpper(name)
	if _, deny := systemEnvVarDenylist[upper]; deny {
		return true
	}
	return strings.HasPrefix(upper, "XDG_")
}

func isDeniedDiscoveredEnvVar(name string) bool {
	// _CONFIG is the generated config-file path (HUDU_CONFIG). It is not a
	// platform variable: a spec-declared auth or endpoint input may use
	// that suffix, and a refresh must not delete it.
	return isPlatformEnvVar(name) || strings.HasSuffix(strings.ToUpper(name), configFileEnvSuffix)
}

// The writer already declared spec-driven auth and endpoint-template
// keys; this pass fills gaps the spec did not name (per-instance
// BASE_URL, hand-written auth helpers) without re-reading
// .printing-press.json, which may not be on disk yet.
//
// Safe by construction:
//   - APIs with neither scanned package produce no changes.
//   - Env vars already declared in mcp_config.env are skipped.
//   - Goldens for spec-driven APIs without hand-written client code are
//     untouched for credential names because those env reads all
//     resolve to names already in mcp_config.env.
func reconcileMCPBManifestFromClient(dir string, cli CLIManifest) error {
	manifestPath := filepath.Join(dir, MCPBManifestFilename)
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("reading MCPB manifest: %w", err)
	}

	var manifest MCPBManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return fmt.Errorf("parsing MCPB manifest: %w", err)
	}

	envReads, err := scanClientEnvReads(dir)
	if err != nil {
		return err
	}
	if len(envReads) == 0 {
		return nil
	}

	generated := make(map[string]struct{}, len(envReads))
	for _, name := range envReads {
		generated[name] = struct{}{}
	}
	cli.generatedEnvReads = generated
	cli = dropCollidingEndpointTemplateOverrides(cli, generated)

	var missing []string
	for _, name := range envReads {
		if _, declared := manifest.Server.MCPConfig.Env[name]; declared {
			continue
		}
		missing = append(missing, name)
	}
	if len(missing) == 0 {
		return nil
	}

	if manifest.Server.MCPConfig.Env == nil {
		manifest.Server.MCPConfig.Env = make(map[string]string, len(missing))
	}
	if manifest.UserConfig == nil {
		manifest.UserConfig = make(map[string]MCPBVar, len(missing))
	}

	for _, name := range missing {
		key := userConfigKey(name)
		if templateVar, ok := endpointTemplateVarForEnv(cli, name); ok {
			manifest.Server.MCPConfig.Env[name] = "${user_config." + key + "}"
			_, entry := endpointTemplateUserConfigEntry(cli, templateVar)
			manifest.UserConfig[key] = entry
			continue
		}
		entryRequired, sensitive, omit := discoveredEnvInstallFlags(dir, cli, name)
		if omit {
			continue
		}
		manifest.Server.MCPConfig.Env[name] = "${user_config." + key + "}"
		manifest.UserConfig[key] = MCPBVar{
			Type:        mcpbVarTypeString,
			Title:       name,
			Description: discoveredEnvDescription(cli, name, entryRequired, sensitive),
			Sensitive:   sensitive,
			Required:    entryRequired,
		}
	}

	out, err := marshalMCPBManifest(manifest)
	if err != nil {
		return err
	}
	return os.WriteFile(manifestPath, out, 0o644)
}

// discoveredEnvDescription mirrors envVarDescription's shape but flags the
// field as discovered from generated source so an install-page reader knows
// why it appeared in the user_config block alongside the spec-declared keys.
func discoveredEnvDescription(m CLIManifest, envVar string, required, sensitive bool) string {
	var b strings.Builder
	if !required {
		b.WriteString("Optional. ")
	}
	b.WriteString("Sets ")
	b.WriteString(envVar)
	b.WriteString(" for the ")
	if m.DisplayName != "" {
		b.WriteString(displayNameForConcat(m.DisplayName))
	} else if m.APIName != "" {
		b.WriteString(m.APIName)
	} else {
		b.WriteString("CLI")
	}
	b.WriteString(" MCP server.")
	switch {
	case isNonCredentialDiscoveredEnvVar(envVar):
		b.WriteString(" Per-instance, non-secret setting; not a credential.")
	case sensitive:
		b.WriteString(" Secret-shaped value the generated client reads.")
	default:
		b.WriteString(" Discovered setting; not a credential.")
	}
	return b.String()
}

// discoveredEnvInstallFlags classifies a scraped env var the spec-driven
// manifest builder did not already emit.
//
// Spec-declared auth config wins. A credential the spec marks required stays
// required, and sensitive follows that auth entry (including AuthOptional).
//
// Every other scraped name is optional, so a debug flag, path, project id,
// URL, or alternate auth route cannot block install. Sensitive stays set
// only when the name is secret-shaped (token, key, secret, password, cookie).
//
// Non-credential suffixes that already have a compile-time fallback are
// omitted. A default-less ${user_config.*} binding is passed through
// unresolved and overrides that fallback. The same suffixes without a
// fallback (base URL, base path, tenant, region, subdomain) stay required:
// a blank value cannot be dialed, and an optional binding has the same
// placeholder hazard.
func discoveredEnvInstallFlags(dir string, cli CLIManifest, name string) (required, sensitive, omit bool) {
	if ev, ok := declaredAuthEnvVar(cli, name); ok {
		return ev.Required, ev.Sensitive, false
	}
	if isNonCredentialDiscoveredEnvVar(name) {
		if discoveredEnvHasWorkingDefault(dir, name) {
			return false, false, true
		}
		return true, false, false
	}
	return false, discoveredEnvLooksSensitive(name), false
}

func declaredAuthEnvVar(cli CLIManifest, name string) (spec.AuthEnvVar, bool) {
	for _, ev := range mcpbUserConfigAuthEnvVars(cli) {
		if ev.Name != name {
			continue
		}
		if cli.AuthOptional {
			ev.Required = false
		}
		return ev, true
	}
	return spec.AuthEnvVar{}, false
}

// discoveredEnvLooksSensitive is the name-only half of the sensitive rule.
// Spec auth config is handled by declaredAuthEnvVar and wins over this.
// Substring KEY is too broad (TURKEY); only a trailing _KEY or the exact
// name KEY counts beyond spec.IsCredentialShapedEnvVarName. COOKIE is a
// substring because session cookies show up as COOKIE, _COOKIE, and
// COOKIE_HEADER.
func discoveredEnvLooksSensitive(name string) bool {
	if spec.IsCredentialShapedEnvVarName(name) {
		return true
	}
	upper := strings.ToUpper(name)
	if strings.Contains(upper, "COOKIE") {
		return true
	}
	return upper == "KEY" || strings.HasSuffix(upper, "_KEY")
}

// Request-behavior and per-instance overrides are optional and non-sensitive
// because their absence does not affect authentication. Match by environment-
// variable suffix so classification stays independent of the generated file
// that reads the value.
func isNonCredentialDiscoveredEnvVar(name string) bool {
	for _, suffix := range nonCredentialEnvSuffixes {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

// discoveredEnvHasWorkingDefault reports whether the printed binary already
// has a usable fallback when this env var is unset. Those vars must not be
// declared as optional default-less MCPB user_config keys: hosts leave
// `${user_config.*}` unresolved, and a non-empty placeholder overrides the
// compile-time value.
func discoveredEnvHasWorkingDefault(dir, name string) bool {
	switch {
	case strings.HasSuffix(name, "_USER_AGENT"),
		strings.HasSuffix(name, "_SKIP_TLS_VERIFY"),
		strings.HasSuffix(name, "_CA_CERT"),
		strings.HasSuffix(name, "_TLS_SERVER_NAME"),
		strings.HasSuffix(name, "_AUTH_ROLE"),
		strings.HasSuffix(name, "_OAUTH_SCOPE"),
		strings.HasSuffix(name, "_AUTHORIZATION_URL"),
		strings.HasSuffix(name, "_DEVICE_AUTHORIZATION_URL"),
		strings.HasSuffix(name, "_TOKEN_URL"):
		return true
	case strings.HasSuffix(name, "_BASE_URL"):
		return configFieldHasNonEmptyStringLiteral(dir, "BaseURL")
	case strings.HasSuffix(name, "_BASE_PATH"):
		return configFieldHasNonEmptyStringLiteral(dir, "BasePath")
	default:
		return false
	}
}

func configFieldHasNonEmptyStringLiteral(dir, field string) bool {
	path := filepath.Join(dir, "internal", "config", "config.go")
	src, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
	if err != nil {
		return false
	}
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		cl, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		for _, elt := range cl.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			ident, ok := kv.Key.(*ast.Ident)
			if !ok || ident.Name != field {
				continue
			}
			lit, ok := kv.Value.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				continue
			}
			val, err := strconv.Unquote(lit.Value)
			if err != nil {
				continue
			}
			if strings.TrimSpace(val) != "" {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

// snapshotMCPBManifest reads manifest.json before a refresh. A missing or
// unparseable file yields nil so the writer can replace it; the unparseable
// case is warned so a publish operator can see the skipped hand-edit.
func snapshotMCPBManifest(dir string) *MCPBManifest {
	data, err := os.ReadFile(filepath.Join(dir, MCPBManifestFilename))
	if err != nil {
		if !os.IsNotExist(err) {
			fmt.Fprintf(os.Stderr, "warning: ignoring MCPB manifest before refresh: %v\n", err)
		}
		return nil
	}
	var existing MCPBManifest
	if err := json.Unmarshal(data, &existing); err != nil {
		fmt.Fprintf(os.Stderr, "warning: ignoring unparseable MCPB manifest before refresh: %v\n", err)
		return nil
	}
	return &existing
}

// applyOperatorMCPBOverrides merges operator required/sensitive edits back
// onto user_config keys the classifier still emits. publish package rewrites
// manifest.json on every package; without this merge a reviewed correction
// is restored to the classifier output.
//
// Keys the classifier omitted are not put back. Rename drops a stale env
// name on purpose, and promote regenerates an unpatched manifest. A patch
// record is what freezes the whole file. The pre-fix scrape marked every
// discovered variable required and sensitive; that signature on a name the
// spec does not declare is repaired instead of preserved. Platform env vars
// are dropped either way. A spec-declared name is kept even when it ends
// in _CONFIG. An on-disk required:true that the current spec no longer
// requires is the previous generation, so the spec update wins. An
// on-disk required:false against a spec that still requires the credential
// is the hand edit publish must keep.
func applyOperatorMCPBOverrides(dir string, existing *MCPBManifest, cli CLIManifest) error {
	if existing == nil {
		return nil
	}
	path := filepath.Join(dir, MCPBManifestFilename)
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading MCPB manifest for operator merge: %w", err)
	}
	var fresh MCPBManifest
	if err := json.Unmarshal(data, &fresh); err != nil {
		return fmt.Errorf("parsing MCPB manifest for operator merge: %w", err)
	}
	merged, warnings, changed := mergeOperatorMCPBUserConfig(*existing, fresh, cli)
	for _, warning := range warnings {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
	}
	if !changed {
		return nil
	}
	out, err := marshalMCPBManifest(merged)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		return fmt.Errorf("writing MCPB manifest after operator merge: %w", err)
	}
	return nil
}

// mergeOperatorMCPBUserConfig returns the manifest to persist, warnings for
// stderr, and whether user_config or mcp_config.env changed relative to fresh.
func mergeOperatorMCPBUserConfig(existing, fresh MCPBManifest, cli CLIManifest) (MCPBManifest, []string, bool) {
	var warnings []string
	changed := false
	warned := map[string]struct{}{}
	warnDenied := func(name string) {
		if name == "" {
			return
		}
		if _, ok := warned[name]; ok {
			return
		}
		warned[name] = struct{}{}
		warnings = append(warnings, fmt.Sprintf("omitting platform env var %s from MCPB user_config", name))
	}

	if fresh.Server.MCPConfig.Env != nil {
		for name := range fresh.Server.MCPConfig.Env {
			if !isPlatformEnvVar(name) {
				continue
			}
			delete(fresh.Server.MCPConfig.Env, name)
			if fresh.UserConfig != nil {
				delete(fresh.UserConfig, userConfigKey(name))
			}
			warnDenied(name)
			changed = true
		}
	}

	declared := specDeclaredUserConfigKeys(cli)
	keys := make([]string, 0, len(existing.UserConfig))
	for key := range existing.UserConfig {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	for _, key := range keys {
		prev := existing.UserConfig[key]
		envName := envNameForUserConfigKey(existing, key)
		if deniedUserConfigKey(key, envName) {
			if fresh.UserConfig != nil {
				if _, ok := fresh.UserConfig[key]; ok {
					delete(fresh.UserConfig, key)
					changed = true
				}
			}
			if envName != "" && fresh.Server.MCPConfig.Env != nil {
				if _, ok := fresh.Server.MCPConfig.Env[envName]; ok {
					delete(fresh.Server.MCPConfig.Env, envName)
					changed = true
				}
			}
			name := envName
			if name == "" {
				name = strings.ToUpper(key)
			}
			warnDenied(name)
			continue
		}
		cur, inFresh := lookupUserConfig(fresh.UserConfig, key)
		if !inFresh {
			// Absence from the classifier is a drop (stale rename, unpatched
			// promote, platform var), not an operator prompt to keep.
			continue
		}
		if prev.Required == cur.Required && prev.Sensitive == cur.Sensitive {
			continue
		}
		// The old reconciler stored required+sensitive on every scrape.
		// Repair that signature when the spec does not declare the name.
		if _, isSpec := declared[key]; !isSpec && prev.Required && prev.Sensitive && (!cur.Required || !cur.Sensitive) {
			continue
		}
		// required:true on disk and required:false from the current spec is
		// the previous generation (auth became optional, or an endpoint
		// gained a default). Restoring it would block that spec update.
		// required:false on disk against a spec that still requires the
		// value is the hand edit publish package must keep.
		if prev.Required && !cur.Required {
			continue
		}
		warnings = append(warnings, fmt.Sprintf(
			"preserving operator MCPB user_config %s required=%t sensitive=%t (classifier would set required=%t sensitive=%t)",
			key, prev.Required, prev.Sensitive, cur.Required, cur.Sensitive,
		))
		if handWrittenMCPBEntry(prev, cur, envName) {
			fresh.UserConfig[key] = prev
		} else {
			cur.Required = prev.Required
			cur.Sensitive = prev.Sensitive
			fresh.UserConfig[key] = cur
		}
		changed = true
	}
	sort.Strings(warnings)
	return fresh, warnings, changed
}

func deniedUserConfigKey(key, envName string) bool {
	if isPlatformEnvVar(strings.ToUpper(key)) {
		return true
	}
	return envName != "" && isPlatformEnvVar(envName)
}

// handWrittenMCPBEntry reports whether the on-disk user_config text was
// edited by hand. Generated titles are the env var name or the current
// classifier title, and generated descriptions name the MCP server or an
// endpoint template variable.
func handWrittenMCPBEntry(prev, cur MCPBVar, envName string) bool {
	if prev.Type != "" && cur.Type != "" && prev.Type != cur.Type {
		return true
	}
	title := strings.TrimSpace(prev.Title)
	if title != "" && !strings.EqualFold(title, envName) && title != cur.Title {
		return true
	}
	description := strings.TrimSpace(prev.Description)
	if description == "" || description == cur.Description {
		return false
	}
	return !generatedMCPBDescription(description)
}

func generatedMCPBDescription(description string) bool {
	switch {
	case strings.Contains(description, " MCP server."):
		return true
	case strings.Contains(description, "endpoint template variable {"):
		return true
	case strings.Contains(description, "Required by the generated client"):
		return true
	case strings.Contains(description, "not a credential"):
		return true
	case strings.Contains(description, "Secret-shaped value the generated client reads."):
		return true
	default:
		return false
	}
}

func lookupUserConfig(vars map[string]MCPBVar, key string) (MCPBVar, bool) {
	if vars == nil {
		return MCPBVar{}, false
	}
	entry, ok := vars[key]
	return entry, ok
}

func specDeclaredUserConfigKeys(cli CLIManifest) map[string]struct{} {
	declared := mcpbUserConfigAuthEnvVars(cli)
	keys := make(map[string]struct{}, len(declared))
	for _, ev := range declared {
		if ev.Name == "" {
			continue
		}
		keys[userConfigKey(ev.Name)] = struct{}{}
	}
	return keys
}

func envNameForUserConfigKey(manifest MCPBManifest, key string) string {
	want := "${user_config." + key + "}"
	for name, binding := range manifest.Server.MCPConfig.Env {
		if binding == want {
			return name
		}
	}
	return ""
}

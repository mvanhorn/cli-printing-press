package pipeline

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/mvanhorn/cli-printing-press/v4/internal/version"
)

// MCPB-bundle constants. Promoted from string literals so a typo here can't
// silently flip semantics — particularly authRequiresCredential, where a
// renamed auth type would otherwise default to "not required."
const (
	mcpbServerTypeBinary = "binary"
	mcpbVarTypeString    = "string"

	authTypeAPIKey        = "api_key"
	authTypeBearerToken   = "bearer_token"
	authTypeOAuth2        = "oauth2"
	authTypeOAuth2Refresh = "oauth2_refresh"

	mcpbClientProfileEnvName = "PRINTING_PRESS_CLIENT_PROFILE"
	mcpbClientProfileUserKey = "printing_press_client_profile"
)

// defaultMCPBPlatforms is the set of host platforms our generated bundles
// target. Matches goreleaser's default Go cross-compile matrix.
var defaultMCPBPlatforms = []string{"darwin", "linux", "win32"}

var semverVersionRE = regexp.MustCompile(`^\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)

// minClaudeDesktopVersion is the minimum Claude Desktop release that
// understands the MCPB bundle format we emit. 1.0.0 is the version that
// introduced MCPB support (Nov 2025); bump this if we adopt schema fields
// that older Claude Desktop releases reject. Living in one place beats
// hunting it down across goldens and templates if/when that day comes.
const minClaudeDesktopVersion = ">=1.0.0"

// MCPBManifestFilename is the file the host (Claude Desktop, Claude Code,
// MCP for Windows, future MCPB-aware clients) reads when installing a
// .mcpb bundle. Spec: https://github.com/modelcontextprotocol/mcpb
const MCPBManifestFilename = "manifest.json"

// MCPBManifestVersion pins the manifest schema version we emit. Bump when
// the upstream MCPB spec advances and we adopt newer fields.
const MCPBManifestVersion = "0.3"

// MCPBManifest is the on-disk shape of the manifest.json sitting at the
// root of an MCPB bundle ZIP. Field names and JSON tags match the upstream
// schema at https://github.com/modelcontextprotocol/mcpb/blob/main/MANIFEST.md.
// We do not exhaustively model every optional field — only what the
// generator can fill from existing spec or manifest metadata. Authors who need
// niche fields (icons, screenshots, prompts, localization) can hand-edit
// the emitted manifest.json before bundling, which lives next to the CLI
// source like .printing-press.json does.
type MCPBManifest struct {
	ManifestVersion string             `json:"manifest_version"`
	Name            string             `json:"name"`
	DisplayName     string             `json:"display_name,omitempty"`
	Version         string             `json:"version"`
	Description     string             `json:"description"`
	LongDescription string             `json:"long_description,omitempty"`
	Author          MCPBAuthor         `json:"author"`
	Repository      *MCPBRepo          `json:"repository,omitempty"`
	License         string             `json:"license,omitempty"`
	Keywords        []string           `json:"keywords,omitempty"`
	Server          MCPBServer         `json:"server"`
	UserConfig      map[string]MCPBVar `json:"user_config,omitempty"`
	Compatibility   *MCPBCompat        `json:"compatibility,omitempty"`
}

// MCPBAuthor identifies the bundle publisher. The upstream schema accepts
// either a string or this object form; the object form gives Claude Desktop
// a clickable URL on the install page.
type MCPBAuthor struct {
	Name  string `json:"name"`
	Email string `json:"email,omitempty"`
	URL   string `json:"url,omitempty"`
}

// MCPBRepo points the host at the bundle's source for "view repository" links.
type MCPBRepo struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

// MCPBServer describes how to launch the server inside the unpacked bundle.
// For our generated CLIs we always emit type "binary" — Go produces a
// pre-compiled native executable, no Node/Python runtime needed on the
// user's machine.
type MCPBServer struct {
	Type       string         `json:"type"`
	EntryPoint string         `json:"entry_point"`
	MCPConfig  MCPBLaunchSpec `json:"mcp_config"`
}

// MCPBLaunchSpec is the command/args/env triple the host substitutes at
// runtime. Use ${__dirname} for paths inside the bundle and
// ${user_config.<key>} for values the user filled in at install time.
type MCPBLaunchSpec struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env,omitempty"`
}

// MCPBVar is one entry in user_config — a value the host collects from the
// user during install. Sensitive fields are masked in the input UI and
// persisted to the OS keychain on hosts that support it.
type MCPBVar struct {
	Type        string `json:"type"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Sensitive   bool   `json:"sensitive,omitempty"`
	Required    bool   `json:"required,omitempty"`
	Default     string `json:"default,omitempty"`
}

// MCPBCompat declares supported host versions and platforms. We default to
// claude_desktop >=1.0.0 (the version that introduced MCPB support) and the
// three desktop platforms goreleaser builds for.
type MCPBCompat struct {
	ClaudeDesktop string   `json:"claude_desktop,omitempty"`
	Platforms     []string `json:"platforms,omitempty"`
}

// WriteMCPBManifest emits manifest.json for a CLI directory by reading
// .printing-press.json. When mcp_binary is empty and cmd contains exactly
// one *-pp-mcp directory, that directory name is used. An internal/mcp tree
// with no cmd/*-pp-mcp entry point is an error: the bundle manifest must
// not name a binary the tree cannot build. A missing CLI manifest returns
// nil so mcp-sync can refresh MCP packages before provenance exists; package
// and promote call EnsureMCPBManifest, which fails in that case. Any other
// read or write failure is returned.
//
// Callers that already have the CLIManifest in memory should use
// WriteMCPBManifestFromStruct to avoid the re-read.
func WriteMCPBManifest(dir string) error {
	data, err := os.ReadFile(filepath.Join(dir, CLIManifestFilename))
	if err != nil {
		if os.IsNotExist(err) {
			// mcp-sync refreshes partial trees before a CLI manifest exists.
			// Package and promote use EnsureMCPBManifest, which still fails
			// when that surface cannot produce manifest.json.
			return nil
		}
		return fmt.Errorf("reading %s for MCPB: %w", CLIManifestFilename, err)
	}
	var m CLIManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("parsing manifest for MCPB: %w", err)
	}
	if strings.TrimSpace(m.MCPBinary) == "" {
		surface, err := mcpSurfacePresent(dir)
		if err != nil {
			return err
		}
		if !surface {
			return nil
		}
		name, err := inferMCPBinaryName(dir, m)
		if err != nil {
			return err
		}
		m.MCPBinary = name
	}
	if err := WriteMCPBManifestFromStruct(dir, m); err != nil {
		return err
	}
	return requireMCPBManifestFile(dir)
}

// EnsureMCPBManifest writes manifest.json and fails when an MCP surface is
// present but the bundle manifest was not produced. WriteMCPBManifest still
// returns nil when .printing-press.json is absent so in-progress syncs can
// refresh the MCP packages before provenance exists.
func EnsureMCPBManifest(dir string) error {
	if err := WriteMCPBManifest(dir); err != nil {
		return err
	}
	surface, err := mcpSurfacePresent(dir)
	if err != nil {
		return err
	}
	if !surface {
		return nil
	}
	info, err := os.Stat(filepath.Join(dir, MCPBManifestFilename))
	if err == nil && info.Mode().IsRegular() {
		return nil
	}
	if _, statErr := os.Stat(filepath.Join(dir, CLIManifestFilename)); os.IsNotExist(statErr) {
		return fmt.Errorf("MCP surface present but %s is missing", CLIManifestFilename)
	}
	return fmt.Errorf("MCP surface present but %s was not written", MCPBManifestFilename)
}

func requireMCPBManifestFile(dir string) error {
	surface, err := mcpSurfacePresent(dir)
	if err != nil {
		return err
	}
	if !surface {
		return nil
	}
	info, err := os.Stat(filepath.Join(dir, MCPBManifestFilename))
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("MCP surface present but %s was not written", MCPBManifestFilename)
	}
	return nil
}

func mcpSurfacePresent(dir string) (bool, error) {
	names, err := mcpCommandNames(dir)
	if err != nil {
		return false, err
	}
	if len(names) > 0 {
		return true, nil
	}
	info, err := os.Stat(filepath.Join(dir, "internal", "mcp"))
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return info.IsDir(), nil
}

func mcpCommandNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(dir, "cmd"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() && strings.HasSuffix(entry.Name(), naming.MCPSuffix) {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

func inferMCPBinaryName(dir string, m CLIManifest) (string, error) {
	names, err := mcpCommandNames(dir)
	if err != nil {
		return "", err
	}
	switch len(names) {
	case 1:
		return names[0], nil
	case 0:
		return "", fmt.Errorf("MCP surface present but no cmd/*%s entry point", naming.MCPSuffix)
	default:
		want := map[string]struct{}{}
		if api := strings.TrimSpace(m.APIName); api != "" {
			want[naming.MCP(api)] = struct{}{}
		}
		if cli := strings.TrimSpace(m.CLIName); cli != "" {
			want[naming.MCP(naming.TrimCLISuffix(cli))] = struct{}{}
		}
		var matched []string
		for _, name := range names {
			if _, ok := want[name]; ok {
				matched = append(matched, name)
			}
		}
		if len(matched) == 1 {
			return matched[0], nil
		}
		return "", fmt.Errorf("ambiguous MCP command directories: %s", strings.Join(names, ", "))
	}
}

// WriteMCPBManifestFromStruct is the in-memory variant of WriteMCPBManifest.
// Use it when the CLIManifest was just built and writing it back to disk
// only to re-read it would be wasted work.
func WriteMCPBManifestFromStruct(dir string, m CLIManifest) error {
	if m.MCPBinary == "" {
		return nil
	}
	// Snapshot before the rewrite. publish package calls this on every
	// package, and a hand-edited required/sensitive flag has to survive.
	prior := snapshotMCPBManifest(dir)
	// Generated os.Getenv names move with the CLI env prefix; endpoint
	// metadata can still name the pre-rename variable. Bind against the
	// name the printed client reads so the installer and first request
	// stay paired. Drop colliding auth-named overrides only when the
	// printed client already reads the default name (or no longer reads
	// the override); a manifest-only refresh must not rebind to
	// SHOPIFY_SHOP while legacy source still Getenvs the credential.
	generated := scanGeneratedEnvSet(dir)
	m.generatedEnvReads = generated
	m = dropCollidingEndpointTemplateOverrides(m, generated)
	m = alignEndpointTemplateEnvNames(dir, m)
	out, err := marshalMCPBManifest(buildMCPBManifest(dir, m))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, MCPBManifestFilename), out, 0o644); err != nil {
		return err
	}
	// Extend the just-written manifest with env vars the spec-driven
	// build didn't surface (per-instance BASE_URL, credential-flow JWT
	// refreshers, hand-written auth helpers). Runs from every writer
	// call site so lock+promote and one-off bundle builds read the same
	// reconciled file.
	if err := reconcileMCPBManifestFromClient(dir, m); err != nil {
		return err
	}
	// Keep operator required/sensitive edits on keys the classifier still
	// emits. Keys it dropped stay dropped. The legacy "every scrape is
	// required and sensitive" shape is repaired; platform env vars are
	// never put back.
	return applyOperatorMCPBOverrides(dir, prior, m)
}

// marshalMCPBManifest serializes an MCPBManifest with the same encoder
// settings the writer uses end-to-end. SetEscapeHTML(false) so `>=1.0.0`
// stays readable instead of `>=1.0.0`.
func marshalMCPBManifest(manifest MCPBManifest) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(manifest); err != nil {
		return nil, fmt.Errorf("marshaling MCPB manifest: %w", err)
	}
	return buf.Bytes(), nil
}

func buildMCPBManifest(dir string, m CLIManifest) MCPBManifest {
	// display_name and description use opposite preservation rules:
	// canonical wins for display_name (so spec updates flow through),
	// existing wins for description (so hand-edits survive regen). Both
	// consult the existing manifest.json — load once, share the snapshot.
	existing := loadExistingMCPBManifest(dir)

	displayName := m.DisplayName
	if displayName == "" && existing != nil && existing.DisplayName != "" && existing.DisplayName != m.APIName {
		displayName = existing.DisplayName
	}
	if displayName == "" {
		displayName = m.APIName
	}
	launchEnv := buildMCPBEnv(m)
	userConfig := buildMCPBUserConfig(m)
	launchEnv, userConfig = ensureMCPBClientProfileBinding(dir, launchEnv, userConfig)

	return MCPBManifest{
		ManifestVersion: MCPBManifestVersion,
		Name:            m.MCPBinary,
		DisplayName:     displayName,
		// The generated on-disk manifest does not know the printed CLI's
		// release tag yet. Release packaging can stamp the bundle version
		// into the ZIP without mutating this generate-time manifest.
		Version:     bundleVersion(m),
		Description: manifestDescription(existing, m, displayName),
		Author:      MCPBAuthor{Name: "CLI Printing Press"},
		License:     "Apache-2.0",
		Server: MCPBServer{
			Type:       mcpbServerTypeBinary,
			EntryPoint: "bin/" + m.MCPBinary,
			MCPConfig: MCPBLaunchSpec{
				Command: "${__dirname}/bin/" + m.MCPBinary,
				Args:    []string{},
				Env:     launchEnv,
			},
		},
		UserConfig: userConfig,
		Compatibility: &MCPBCompat{
			ClaudeDesktop: minClaudeDesktopVersion,
			Platforms:     defaultMCPBPlatforms,
		},
	}
}

// bundleVersion returns the best known printed CLI bundle version at generate
// time. Release packaging may still stamp the final public-library version
// into the ZIP without mutating this generate-time manifest.
func bundleVersion(m CLIManifest) string {
	if v := strings.TrimSpace(m.APIVersion); isSemverVersion(v) {
		return v
	}
	if v := strings.TrimSpace(m.PrintingPressVersion); isSemverVersion(v) {
		return v
	}
	if v := strings.TrimSpace(version.Version); isSemverVersion(v) {
		return v
	}
	return "0.0.0"
}

func isSemverVersion(v string) bool {
	return semverVersionRE.MatchString(v)
}

// manifestDescription preserves hand-edited bundle descriptions while letting
// canonical manifest descriptions refresh known generated defaults and legacy
// literal-ellipsis truncations.
func manifestDescription(existing *existingMCPBManifest, m CLIManifest, displayName string) string {
	derivedDefault := displayNameForConcat(displayName) + " API surface as MCP tools."
	priorDerivedDefault := displayName + " API surface as MCP tools."
	if existing != nil && existing.Description != "" &&
		existing.Description != derivedDefault &&
		existing.Description != priorDerivedDefault &&
		!naming.HasLiteralEllipsisSuffix(existing.Description) {
		return existing.Description
	}
	if m.Description != "" {
		return m.Description
	}
	return derivedDefault
}

// displayNameForConcat strips a trailing " API" from displayName so
// concatenating with text that already names the API doesn't read
// "Stripe API API surface as MCP tools." or "Stripe API MCP server."
// Spec authors commonly include " API" as a suffix in info.title and
// x-display-name; we let them keep that form for the manifest's
// display_name field while removing the redundancy at concat sites.
func displayNameForConcat(displayName string) string {
	return strings.TrimSuffix(displayName, " API")
}

// existingMCPBManifest is the subset of manifest.json the manifest writer
// reads when refreshing a published CLI's bundle. Single load site so the
// display_name and description preservation rules don't each re-read the
// file on every WriteMCPBManifest call.
type existingMCPBManifest struct {
	DisplayName string `json:"display_name"`
	Description string `json:"description"`
}

// loadExistingMCPBManifest returns nil when the file is missing or
// unparseable. Callers branch on nil; non-nil means the snapshot is
// usable but each field still needs its own "is this a derived default?"
// check (see buildMCPBManifest and manifestDescription).
func loadExistingMCPBManifest(dir string) *existingMCPBManifest {
	data, err := os.ReadFile(filepath.Join(dir, MCPBManifestFilename))
	if err != nil {
		return nil
	}
	var existing existingMCPBManifest
	if err := json.Unmarshal(data, &existing); err != nil {
		return nil
	}
	return &existing
}

// Fresh MCPB installs have no default_client_profile. A registered
// platform source exits at startup unless the installer collects the
// tenant selector. That selector is not a substitute for the credentials
// the binary reads.
func ensureMCPBClientProfileBinding(dir string, env map[string]string, vars map[string]MCPBVar) (map[string]string, map[string]MCPBVar) {
	if !needsMCPBClientProfileBinding(dir) {
		return env, vars
	}
	if env == nil {
		env = make(map[string]string, 1)
	}
	if vars == nil {
		vars = make(map[string]MCPBVar, 1)
	}
	env[mcpbClientProfileEnvName] = "${user_config." + mcpbClientProfileUserKey + "}"
	vars[mcpbClientProfileUserKey] = MCPBVar{
		Type:        mcpbVarTypeString,
		Title:       "Client profile",
		Required:    true,
		Description: "Binds the MCP server to an existing tenant-gated Printing Press client profile.",
	}
	return env, vars
}

func needsMCPBClientProfileBinding(dir string) bool {
	var needed bool
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || needed {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case "testdata", "vendor", ".git":
				return filepath.SkipDir
			default:
				return nil
			}
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil
		}
		if sourceRegistersPlatformSource(string(data)) {
			needed = true
			return filepath.SkipAll
		}
		return nil
	})
	return needed
}

func sourceRegistersPlatformSource(src string) bool {
	for {
		i := strings.Index(src, "registerPlatformSource(")
		if i < 0 {
			return false
		}
		prefix := strings.TrimRight(src[:i], " \t")
		if strings.HasSuffix(prefix, "func") {
			src = src[i+len("registerPlatformSource("):]
			continue
		}
		return true
	}
}

// buildMCPBEnv maps each declared auth env var into the launch spec's env
// block, pointing at the corresponding user_config slot. The host fills in
// the value at runtime from what the user typed (or whatever the keychain
// has cached). Empty list returns nil so the manifest stays compact.
func buildMCPBEnv(m CLIManifest) map[string]string {
	authEnvVarSpecs := mcpbUserConfigAuthEnvVars(m)
	if len(authEnvVarSpecs) == 0 && len(m.EndpointTemplateVars) == 0 {
		return nil
	}
	env := make(map[string]string, len(authEnvVarSpecs)+len(m.EndpointTemplateVars))
	for _, envVar := range authEnvVarSpecs {
		env[envVar.Name] = "${user_config." + userConfigKey(envVar.Name) + "}"
	}
	bindEndpointTemplateVars(m, env, nil)
	return env
}

// buildMCPBUserConfig translates each declared auth env var and endpoint
// template var into a user_config entry. Required-ness for auth depends on
// auth type: composed/cookie flows mean some tools work unauthenticated, so
// we keep the field optional and let the user skip it; api_key/bearer_token
// mean the API needs the credential to do anything useful, so we mark
// required. Endpoint template vars are required only when the spec offers
// no fallback default: path-positional placeholders (Shopify {shop},
// ServiceTitan {tenant}) have no spec-level default and must be supplied,
// but a server-URL variable carrying a `default:` value resolves at runtime
// without user input, so marking it Required = true alongside a Default
// presents Claude Desktop with a contradictory user_config (required field
// pre-filled with a vendor-placeholder value the user is unlikely to want).
func buildMCPBUserConfig(m CLIManifest) map[string]MCPBVar {
	authEnvVarSpecs := mcpbUserConfigAuthEnvVars(m)
	if len(authEnvVarSpecs) == 0 && len(m.EndpointTemplateVars) == 0 {
		return nil
	}
	vars := make(map[string]MCPBVar, len(authEnvVarSpecs)+len(m.EndpointTemplateVars))
	singleAuthEnvVar := len(authEnvVarSpecs) == 1
	for _, envVar := range authEnvVarSpecs {
		required := envVar.Required && !m.AuthOptional
		title, description := authUserConfigText(m, envVar, required, singleAuthEnvVar)
		vars[userConfigKey(envVar.Name)] = MCPBVar{
			Type:        mcpbVarTypeString,
			Title:       title,
			Description: description,
			Sensitive:   envVar.Sensitive,
			Required:    required,
		}
	}
	bindEndpointTemplateVars(m, nil, vars)
	return vars
}

func mcpbUserConfigAuthEnvVars(m CLIManifest) []spec.AuthEnvVar {
	envVarSpecs := (ManifestAuth{
		EnvVars:     m.AuthEnvVars,
		EnvVarSpecs: m.AuthEnvVarSpecs,
	}).EffectiveEnvVarSpecs()
	if len(m.AuthEnvVarSpecs) == 0 && len(m.AuthEnvVars) > 0 {
		required := authRequiresCredential(m.AuthType)
		for i := range envVarSpecs {
			envVarSpecs[i].Required = required
		}
	}
	if len(envVarSpecs) == 0 && len(m.AuthAdditionalHeaders) == 0 {
		return nil
	}
	filtered := make([]spec.AuthEnvVar, 0, len(envVarSpecs)+len(m.AuthAdditionalHeaders))
	seen := make(map[string]struct{}, len(envVarSpecs))
	for _, envVar := range envVarSpecs {
		if envVar.Name == "" {
			continue
		}
		envVar.Kind = envVar.EffectiveKind()
		seen[envVar.Name] = struct{}{}
		filtered = append(filtered, envVar)
	}
	// Sibling-scheme credentials (e.g. an apiKey header alongside an OAuth
	// bearer) ride the same user_config + env-forwarding path so MCP hosts
	// prompt for them at install time. Without this, composed-auth specs ship
	// install bundles that silently 401 at first request.
	for _, ah := range m.AuthAdditionalHeaders {
		ev := ah.EnvVar
		if ev.Name == "" {
			continue
		}
		if _, dup := seen[ev.Name]; dup {
			continue
		}
		ev.Kind = spec.AuthEnvVarKindPerCall
		seen[ev.Name] = struct{}{}
		filtered = append(filtered, ev)
	}
	return filtered
}

func endpointTemplateEnvVar(m CLIManifest, templateVar string) string {
	override := ""
	if v, ok := m.EndpointTemplateEnvOverrides[templateVar]; ok {
		override = v
	}
	resolved := spec.ResolveEndpointTemplateEnvName(m.APIName, templateVar, override, manifestAuthEnvNames(m))
	// Resolve rejects a credential-named override of a different
	// placeholder. Fresh prints drop that override and emit the default
	// Getenv. A later manifest-only refresh must not rebind to the
	// default while existing source still reads the colliding name.
	if generatedReadsLegacyOverride(m.generatedEnvReads, strings.TrimSpace(override), spec.DefaultEndpointTemplateEnvName(m.APIName, templateVar)) {
		return strings.TrimSpace(override)
	}
	return resolved
}

func manifestAuthEnvNames(m CLIManifest) []string {
	names := make([]string, 0, len(m.AuthEnvVars)+len(m.AuthEnvVarSpecs))
	for _, envVar := range mcpbUserConfigAuthEnvVars(m) {
		if envVar.Name != "" {
			names = append(names, envVar.Name)
		}
	}
	names = append(names, m.AuthEnvVars...)
	for _, envVar := range m.AuthEnvVarSpecs {
		if envVar.Name != "" {
			names = append(names, envVar.Name)
		}
	}
	return names
}

func dropCollidingEndpointTemplateOverrides(m CLIManifest, generated map[string]struct{}) CLIManifest {
	if len(m.EndpointTemplateEnvOverrides) == 0 {
		return m
	}
	cleaned := cloneEndpointTemplateEnvOverrides(m.EndpointTemplateEnvOverrides)
	changed := false
	authNames := manifestAuthEnvNames(m)
	for placeholder, override := range cleaned {
		trimmed := strings.TrimSpace(override)
		resolved := spec.ResolveEndpointTemplateEnvName(m.APIName, placeholder, override, authNames)
		if resolved == trimmed {
			continue
		}
		if generatedReadsLegacyOverride(generated, trimmed, resolved) {
			continue
		}
		delete(cleaned, placeholder)
		changed = true
	}
	if !changed {
		return m
	}
	m.EndpointTemplateEnvOverrides = cleaned
	return m
}

func generatedReadsLegacyOverride(generated map[string]struct{}, override, defaultName string) bool {
	if len(generated) == 0 || override == "" {
		return false
	}
	_, readsOverride := generated[override]
	_, readsDefault := generated[defaultName]
	return readsOverride && !readsDefault
}

func scanGeneratedEnvSet(dir string) map[string]struct{} {
	reads, err := scanClientEnvReads(dir)
	if err != nil || len(reads) == 0 {
		return nil
	}
	generated := make(map[string]struct{}, len(reads))
	for _, name := range reads {
		generated[name] = struct{}{}
	}
	return generated
}

// Generated Getenv names move with the CLI env prefix; stored overrides
// can still name the pre-rename variable. Only accept a rewrite when the
// printed client actually reads the aligned name — an intentional
// override that keeps a vendor's shorter env var must stay put.
func alignEndpointTemplateEnvNames(dir string, m CLIManifest) CLIManifest {
	if len(m.EndpointTemplateVars) == 0 {
		return m
	}
	reads, err := scanClientEnvReads(dir)
	if err != nil || len(reads) == 0 {
		return m
	}
	generated := make(map[string]struct{}, len(reads))
	for _, name := range reads {
		generated[name] = struct{}{}
	}
	cloned := false
	for _, templateVar := range m.EndpointTemplateVars {
		override := ""
		if v, ok := m.EndpointTemplateEnvOverrides[templateVar]; ok {
			override = strings.TrimSpace(v)
		}
		defaultName := spec.DefaultEndpointTemplateEnvName(m.APIName, templateVar)
		if generatedReadsLegacyOverride(generated, override, defaultName) {
			continue
		}
		name := endpointTemplateEnvVar(m, templateVar)
		if _, ok := generated[name]; ok {
			continue
		}
		aligned := alignPrefixedEnvName(name, m.APIName)
		if aligned == name {
			continue
		}
		if _, ok := generated[aligned]; !ok {
			continue
		}
		if !cloned {
			m.EndpointTemplateEnvOverrides = cloneEndpointTemplateEnvOverrides(m.EndpointTemplateEnvOverrides)
			cloned = true
		}
		m.EndpointTemplateEnvOverrides[templateVar] = aligned
	}
	return m
}

func cloneEndpointTemplateEnvOverrides(in map[string]string) map[string]string {
	if in == nil {
		return map[string]string{}
	}
	return maps.Clone(in)
}

// A stale override begins with a leading segment of the current CLI env
// prefix (SHOPIFY_SHOP after shopify → shopify-alt). Custom names that
// do not share that prefix (ST_TENANT_ID) are left alone.
func alignPrefixedEnvName(name, apiName string) string {
	if strings.TrimSpace(name) == "" || strings.TrimSpace(apiName) == "" {
		return name
	}
	newPrefix := naming.EnvPrefix(apiName)
	if newPrefix == "" || name == newPrefix || strings.HasPrefix(name, newPrefix+"_") {
		return name
	}
	parts := strings.Split(newPrefix, "_")
	for i := len(parts) - 1; i >= 1; i-- {
		oldPrefix := strings.Join(parts[:i], "_")
		if name == oldPrefix {
			return newPrefix
		}
		if strings.HasPrefix(name, oldPrefix+"_") {
			return newPrefix + name[len(oldPrefix):]
		}
	}
	return name
}

// Auth-named or credential-shaped env vars stay on the sensitive auth
// user_config slot. Emitting them as unmasked endpoint fields would
// prompt the installer for the raw secret.
func isAuthOrCredentialEnvVar(m CLIManifest, name string) bool {
	return spec.IsAuthOrCredentialEnvName(name, manifestAuthEnvNames(m))
}

// Path-positional placeholders such as {shop} are not credentials: the
// platform profile selector does not fill them, and the first API call
// fails if they are unset. Spec-defaulted placeholders stay optional so
// MCPB hosts do not present Required+Default as a contradictory install
// field. Credential-named *overrides* of a different placeholder are
// rejected so the installer never collects an access token in an
// unmasked field; a placeholder whose own default name is
// credential-shaped is still bound, masked.
func bindEndpointTemplateVars(m CLIManifest, env map[string]string, vars map[string]MCPBVar) {
	for _, templateVar := range m.EndpointTemplateVars {
		name, entry := endpointTemplateUserConfigEntry(m, templateVar)
		if env != nil {
			env[name] = "${user_config." + userConfigKey(name) + "}"
		}
		if vars != nil {
			vars[userConfigKey(name)] = entry
		}
	}
}

func endpointTemplateUserConfigEntry(m CLIManifest, templateVar string) (string, MCPBVar) {
	name := endpointTemplateEnvVar(m, templateVar)
	defaultValue := endpointTemplateDefault(m, templateVar)
	return name, MCPBVar{
		Type:        mcpbVarTypeString,
		Title:       name,
		Description: endpointTemplateVarDescription(templateVar, name),
		Required:    defaultValue == "",
		Default:     defaultValue,
		Sensitive:   isAuthOrCredentialEnvVar(m, name),
	}
}

func endpointTemplateVarForEnv(m CLIManifest, name string) (string, bool) {
	for _, templateVar := range m.EndpointTemplateVars {
		if endpointTemplateEnvVar(m, templateVar) == name {
			return templateVar, true
		}
	}
	return "", false
}

// userConfigKey lowercases the env var so manifest user_config keys match
// the `${user_config.foo_bar}` substitution syntax in mcp_config.env.
func userConfigKey(envVar string) string {
	return strings.ToLower(envVar)
}

func endpointTemplateVarDescription(templateVar, envVar string) string {
	return fmt.Sprintf("Sets %s for the endpoint template variable {%s}.", envVar, templateVar)
}

func authUserConfigText(m CLIManifest, envVar spec.AuthEnvVar, required bool, singleAuthEnvVar bool) (string, string) {
	title := envVar.Name
	if singleAuthEnvVar {
		if override := strings.TrimSpace(m.AuthTitle); override != "" {
			title = override
		}
		if description := strings.TrimSpace(m.AuthDescription); description != "" {
			return title, description
		}
	}
	if description := strings.TrimSpace(envVar.Description); description != "" {
		if !required {
			return title, "Optional. " + description
		}
		return title, description
	}
	return title, envVarDescription(m, envVar, required)
}

func endpointTemplateDefault(m CLIManifest, templateVar string) string {
	if v := m.EndpointTemplateVarDefaults[templateVar]; v != "" {
		return v
	}
	if strings.EqualFold(templateVar, "api_version") {
		return m.APIVersion
	}
	return ""
}

// envVarDescription is the help text under each user_config field. The
// registration URL (when we have one) is what makes the difference between
// "fill this in" and "I don't know where to get this value."
func envVarDescription(m CLIManifest, envVar spec.AuthEnvVar, required bool) string {
	var b strings.Builder
	if !required {
		b.WriteString("Optional. ")
	}
	switch envVar.EffectiveKind() {
	case spec.AuthEnvVarKindAuthFlowInput:
		b.WriteString("Collects ")
		b.WriteString(envVar.Name)
		b.WriteString(" for the auth setup flow used by the ")
	case spec.AuthEnvVarKindHarvested:
		b.WriteString("Stores ")
		b.WriteString(envVar.Name)
		b.WriteString(" after it is harvested by the auth setup flow for the ")
	default:
		b.WriteString("Sets ")
		b.WriteString(envVar.Name)
		b.WriteString(" for the ")
	}
	if m.DisplayName != "" {
		b.WriteString(displayNameForConcat(m.DisplayName))
	} else {
		b.WriteString(m.APIName)
	}
	b.WriteString(" MCP server.")
	if m.AuthKeyURL != "" && envVar.EffectiveKind() != spec.AuthEnvVarKindHarvested {
		b.WriteString(" Get a credential from ")
		b.WriteString(m.AuthKeyURL)
		b.WriteString(".")
	}
	return b.String()
}

// authRequiresCredential decides whether a user_config field is required.
// api_key/bearer_token/oauth2/oauth2_refresh gate every API call on the credential.
// cookie/composed flows have unauth fallbacks for some tools, so we let
// the user skip and hit the parts that work without credentials.
func authRequiresCredential(authType string) bool {
	switch authType {
	case authTypeAPIKey, authTypeBearerToken, authTypeOAuth2, authTypeOAuth2Refresh:
		return true
	default:
		return false
	}
}

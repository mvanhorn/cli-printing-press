package cartridge

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// ParserType selects how raw HTTP or browser response bodies are parsed into
// structured JSON data before `extract` and `compact_fields` run.
type ParserType string

const (
	ParserAuto ParserType = ""
	ParserJSON ParserType = "json"
	ParserRSS  ParserType = "rss"
	ParserHTML ParserType = "html"
	ParserRSC  ParserType = "rsc"
	ParserText ParserType = "text"
)

// TransportMode selects how HTTP and GraphQL commands are transported.
type TransportMode string

const (
	TransportAuto    TransportMode = ""
	TransportHTTP    TransportMode = "http"
	TransportBrowser TransportMode = "browser"
	TransportArdia   TransportMode = "ardia"
	TransportBrowse  TransportMode = "browse"
)

const (
	SchemaVersionV1 = "pp-cartridge/v1"
	SchemaVersionV2 = "pp-cartridge/v2"

	DriverHTTP         = "http"
	DriverGraphQL      = "graphql"
	DriverLocalSQLite  = "local-sqlite"
	DriverLocalFiles   = "local-files"
	DriverOSAutomation = "os-automation"

	AuthStrategyNone          = "none"
	AuthStrategyEnvBearer     = "env_bearer"
	AuthStrategyEnvAPIKey     = "env_api_key"
	AuthStrategyOnePassword   = "op_secret"
	AuthStrategyHeader        = "header"
	AuthStrategyBrowserCookie = "browser_cookie"
	AuthStrategyAgentCookie   = "agentcookie"
)

// Cartridge is a declarative, inspectable, SHA-256-pinnable tool definition
// executed directly by the single `pp` runtime without requiring Go compilation.
type Cartridge struct {
	Schema      string                 `yaml:"schema" json:"schema"`
	Name        string                 `yaml:"name" json:"name"`
	Version     string                 `yaml:"version" json:"version"`
	Description string                 `yaml:"description" json:"description"`
	Category    string                 `yaml:"category,omitempty" json:"category,omitempty"`
	Homepage    string                 `yaml:"homepage,omitempty" json:"homepage,omitempty"`
	Domains     []string               `yaml:"domains,omitempty" json:"domains,omitempty"`
	Transport   TransportMode          `yaml:"transport,omitempty" json:"transport,omitempty"`
	Trust       TrustPolicy            `yaml:"trust" json:"trust"`
	Auth        AuthConfig             `yaml:"auth,omitempty" json:"auth,omitzero"`
	Commands    map[string]CommandSpec `yaml:"commands" json:"commands"`
	Source      string                 `yaml:"-" json:"source,omitempty"`
	SHA256      string                 `yaml:"-" json:"sha256,omitempty"`
}

// TrustPolicy constrains outbound network hosts and declares mutating commands
// so the runtime fails closed on unexpected destinations or side effects.
type TrustPolicy struct {
	AllowedHosts []string `yaml:"allowed_hosts,omitempty" json:"allowed_hosts,omitempty"`
	Mutates      []string `yaml:"mutates,omitempty" json:"mutates,omitempty"`
	ReadOnly     bool     `yaml:"read_only,omitempty" json:"read_only,omitempty"`
}

// AuthConfig describes how the cartridge obtains credentials or browser sessions.
type AuthConfig struct {
	Strategy           string   `yaml:"strategy,omitempty" json:"strategy,omitempty"`
	EnvVar             string   `yaml:"env_var,omitempty" json:"env_var,omitempty"`
	OnePasswordRef     string   `yaml:"op_ref,omitempty" json:"op_ref,omitempty"`
	Header             string   `yaml:"header,omitempty" json:"header,omitempty"`
	Prefix             string   `yaml:"prefix,omitempty" json:"prefix,omitempty"`
	QueryParam         string   `yaml:"query_param,omitempty" json:"query_param,omitempty"`
	Domains            []string `yaml:"domains,omitempty" json:"domains,omitempty"`
	AgentCookieAdapter string   `yaml:"agentcookie_adapter,omitempty" json:"agentcookie_adapter,omitempty"`
}

// CommandSpec defines one invokable subcommand inside a Cartridge.
type CommandSpec struct {
	Description    string               `yaml:"description" json:"description"`
	Driver         string               `yaml:"driver,omitempty" json:"driver,omitempty"`
	Transport      TransportMode        `yaml:"transport,omitempty" json:"transport,omitempty"`
	Method         string               `yaml:"method,omitempty" json:"method,omitempty"`
	URL            string               `yaml:"url,omitempty" json:"url,omitempty"`
	Headers        map[string]string    `yaml:"headers,omitempty" json:"headers,omitempty"`
	Query          map[string]string    `yaml:"query,omitempty" json:"query,omitempty"`
	Body           string               `yaml:"body,omitempty" json:"body,omitempty"`
	GraphQLQuery   string               `yaml:"graphql_query,omitempty" json:"graphql_query,omitempty"`
	PersistedQuery string               `yaml:"persisted_query,omitempty" json:"persisted_query,omitempty"`
	Parser         ParserType           `yaml:"parser,omitempty" json:"parser,omitempty"`
	Extract        string               `yaml:"extract,omitempty" json:"extract,omitempty"`
	ExtractRules   *ExtractRules        `yaml:"extract_rules,omitempty" json:"extract_rules,omitempty"`
	Steps          []StepSpec           `yaml:"steps,omitempty" json:"steps,omitempty"`
	CompactFields  []string             `yaml:"compact_fields,omitempty" json:"compact_fields,omitempty"`
	Params         map[string]ParamSpec `yaml:"params,omitempty" json:"params,omitempty"`
	Mutates        bool                 `yaml:"mutates,omitempty" json:"mutates,omitempty"`
	SyncDefault    bool                 `yaml:"sync_default,omitempty" json:"sync_default,omitempty"`

	// Local driver fields (zero binary decompilation; reads user-owned local data).
	DBPath   string `yaml:"db_path,omitempty" json:"db_path,omitempty"`
	SQL      string `yaml:"sql,omitempty" json:"sql,omitempty"`
	Root     string `yaml:"root,omitempty" json:"root,omitempty"`
	Glob     string `yaml:"glob,omitempty" json:"glob,omitempty"`
	Format   string `yaml:"format,omitempty" json:"format,omitempty"`
	OSEngine string `yaml:"os_engine,omitempty" json:"os_engine,omitempty"`
	OSScript string `yaml:"os_script,omitempty" json:"os_script,omitempty"`

	// LakeProjection maps extracted rows into the unified ~/.pp/lake.db FTS5 store.
	LakeProjection *LakeProjection `yaml:"lake_projection,omitempty" json:"lake_projection,omitempty"`
}

// StepSpec defines one step in a multi-step Cartridge v2 command chain.
// Saved variables from earlier steps are bound into `{var}` templates for later steps.
type StepSpec struct {
	Name           string            `yaml:"name,omitempty" json:"name,omitempty"`
	Driver         string            `yaml:"driver,omitempty" json:"driver,omitempty"`
	Transport      TransportMode     `yaml:"transport,omitempty" json:"transport,omitempty"`
	Method         string            `yaml:"method,omitempty" json:"method,omitempty"`
	URL            string            `yaml:"url" json:"url"`
	Headers        map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	Query          map[string]string `yaml:"query,omitempty" json:"query,omitempty"`
	Body           string            `yaml:"body,omitempty" json:"body,omitempty"`
	GraphQLQuery   string            `yaml:"graphql_query,omitempty" json:"graphql_query,omitempty"`
	PersistedQuery string            `yaml:"persisted_query,omitempty" json:"persisted_query,omitempty"`
	Parser         ParserType        `yaml:"parser,omitempty" json:"parser,omitempty"`
	Extract        string            `yaml:"extract,omitempty" json:"extract,omitempty"`
	ExtractRules   *ExtractRules     `yaml:"extract_rules,omitempty" json:"extract_rules,omitempty"`
	Save           map[string]string `yaml:"save,omitempty" json:"save,omitempty"`
	SaveRegex      map[string]string `yaml:"save_regex,omitempty" json:"save_regex,omitempty"`
	Optional       bool              `yaml:"optional,omitempty" json:"optional,omitempty"`
}

// ExtractRules configures structured extraction for html, rsc, rss, or text parsers.
type ExtractRules struct {
	ItemSelector string               `yaml:"item_selector,omitempty" json:"item_selector,omitempty"`
	Regex        string               `yaml:"regex,omitempty" json:"regex,omitempty"`
	RSCKey       string               `yaml:"rsc_key,omitempty" json:"rsc_key,omitempty"`
	Fields       map[string]FieldRule `yaml:"fields,omitempty" json:"fields,omitempty"`
}

// FieldRule extracts a single named field from an HTML element, RSC object, or text body.
type FieldRule struct {
	Selector string `yaml:"selector,omitempty" json:"selector,omitempty"`
	Attr     string `yaml:"attr,omitempty" json:"attr,omitempty"`
	Regex    string `yaml:"regex,omitempty" json:"regex,omitempty"`
	Group    int    `yaml:"group,omitempty" json:"group,omitempty"`
	Path     string `yaml:"path,omitempty" json:"path,omitempty"`
	Prefix   string `yaml:"prefix,omitempty" json:"prefix,omitempty"`
	Trim     *bool  `yaml:"trim,omitempty" json:"trim,omitempty"`
}

// ParamSpec declares a typed CLI/MCP parameter for a cartridge command.
type ParamSpec struct {
	Type        string `yaml:"type,omitempty" json:"type,omitempty"`
	Required    bool   `yaml:"required,omitempty" json:"required,omitempty"`
	Default     string `yaml:"default,omitempty" json:"default,omitempty"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}

// LakeProjection maps command output fields into normalized Life Lake columns.
type LakeProjection struct {
	Entity    string            `yaml:"entity" json:"entity"`
	Key       string            `yaml:"key" json:"key"`
	Title     string            `yaml:"title,omitempty" json:"title,omitempty"`
	Summary   string            `yaml:"summary,omitempty" json:"summary,omitempty"`
	URL       string            `yaml:"url,omitempty" json:"url,omitempty"`
	Timestamp string            `yaml:"timestamp,omitempty" json:"timestamp,omitempty"`
	Fields    map[string]string `yaml:"fields,omitempty" json:"fields,omitempty"`
}

// DigestBytes returns the hex-encoded SHA-256 digest of raw cartridge bytes.
func DigestBytes(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Parse decodes and validates a Cartridge from YAML bytes.
func Parse(raw []byte, source string) (*Cartridge, error) {
	var c Cartridge
	if err := yaml.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("parsing cartridge %s: %w", source, err)
	}
	c.Source = source
	c.SHA256 = DigestBytes(raw)
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("validating cartridge %s: %w", source, err)
	}
	return &c, nil
}

// LoadFile reads, parses, and validates a cartridge from disk.
func LoadFile(path string) (*Cartridge, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(raw, path)
}

// MarshalYAML serializes a cartridge to canonical YAML bytes.
func (c *Cartridge) MarshalYAML() ([]byte, error) {
	return yaml.Marshal(c)
}

// IsValidParser reports whether p is a supported response parser mode.
func IsValidParser(p ParserType) bool {
	switch ParserType(strings.ToLower(strings.TrimSpace(string(p)))) {
	case ParserAuto, ParserJSON, ParserRSS, ParserHTML, ParserRSC, ParserText:
		return true
	default:
		return false
	}
}

// IsValidTransport reports whether t is a supported transport mode.
func IsValidTransport(t TransportMode) bool {
	switch TransportMode(strings.ToLower(strings.TrimSpace(string(t)))) {
	case TransportAuto, TransportHTTP, TransportBrowser, TransportArdia, TransportBrowse:
		return true
	default:
		return false
	}
}

// Validate enforces structural, driver, parser, transport, and host-allowlist invariants.
func (c *Cartridge) Validate() error {
	if c.Schema != SchemaVersionV1 && c.Schema != SchemaVersionV2 {
		return fmt.Errorf("unsupported cartridge schema %q (expected %q or %q)", c.Schema, SchemaVersionV1, SchemaVersionV2)
	}
	if strings.TrimSpace(c.Name) == "" {
		return errors.New("cartridge name is required")
	}
	if strings.ContainsAny(c.Name, "/\\ \t\n") {
		return fmt.Errorf("invalid cartridge name %q", c.Name)
	}
	if !IsValidTransport(c.Transport) {
		return fmt.Errorf("unsupported cartridge transport %q", c.Transport)
	}
	if len(c.Commands) == 0 {
		return errors.New("cartridge must define at least one command")
	}
	for _, host := range c.Trust.AllowedHosts {
		h := strings.TrimSpace(host)
		if h == "" || h == "*" || h == "*.*" {
			return fmt.Errorf("unsafe wildcard host %q in trust.allowed_hosts", host)
		}
	}
	for cmdName, cmd := range c.Commands {
		if !IsValidTransport(cmd.Transport) {
			return fmt.Errorf("command %q has unsupported transport %q", cmdName, cmd.Transport)
		}
		if !IsValidParser(cmd.Parser) {
			return fmt.Errorf("command %q has unsupported parser %q", cmdName, cmd.Parser)
		}
		if err := validateExtractRules(cmdName, cmd.ExtractRules); err != nil {
			return err
		}
		if len(cmd.Steps) > 0 {
			for i, step := range cmd.Steps {
				label := step.Name
				if label == "" {
					label = fmt.Sprintf("step[%d]", i)
				}
				stepDriver := EffectiveStepDriver(step)
				if stepDriver != DriverHTTP && stepDriver != DriverGraphQL {
					return fmt.Errorf("command %q %s has unsupported step driver %q (expected http or graphql)", cmdName, label, stepDriver)
				}
				if !IsValidTransport(step.Transport) {
					return fmt.Errorf("command %q %s has unsupported transport %q", cmdName, label, step.Transport)
				}
				if !IsValidParser(step.Parser) {
					return fmt.Errorf("command %q %s has unsupported parser %q", cmdName, label, step.Parser)
				}
				if err := c.validateCommandURL(fmt.Sprintf("%s.%s", cmdName, label), step.URL); err != nil {
					return err
				}
				if err := validateExtractRules(fmt.Sprintf("%s.%s", cmdName, label), step.ExtractRules); err != nil {
					return err
				}
				for k, pattern := range step.SaveRegex {
					if _, err := regexp.Compile(pattern); err != nil {
						return fmt.Errorf("command %q %s save_regex[%q] invalid regex: %w", cmdName, label, k, err)
					}
				}
			}
			continue
		}

		driver := EffectiveDriver(cmd)
		switch driver {
		case DriverHTTP, DriverGraphQL:
			if err := c.validateCommandURL(cmdName, cmd.URL); err != nil {
				return err
			}
		case DriverLocalSQLite:
			if strings.TrimSpace(cmd.DBPath) == "" || strings.TrimSpace(cmd.SQL) == "" {
				return fmt.Errorf("local-sqlite command %q requires db_path and sql", cmdName)
			}
		case DriverLocalFiles:
			if strings.TrimSpace(cmd.Glob) == "" {
				return fmt.Errorf("local-files command %q requires glob", cmdName)
			}
			if root := strings.TrimSpace(cmd.Root); root != "" {
				if strings.Contains(root, "{") || strings.ContainsAny(root, "*?[") {
					return fmt.Errorf("local-files command %q root %q must be a static directory path", cmdName, cmd.Root)
				}
				if err := validateRelativeGlobPattern(cmd.Glob); err != nil {
					return fmt.Errorf("local-files command %q invalid glob: %w", cmdName, err)
				}
			} else if strings.Contains(cmd.Glob, "{") {
				if _, ok := staticGlobRoot(cmd); !ok {
					return fmt.Errorf("local-files command %q parameterized glob %q requires root or static directory prefix", cmdName, cmd.Glob)
				}
			}
		case DriverOSAutomation:
			if strings.TrimSpace(cmd.OSScript) == "" {
				return fmt.Errorf("os-automation command %q requires os_script", cmdName)
			}
		default:
			return fmt.Errorf("command %q has unsupported driver %q", cmdName, driver)
		}
	}
	return nil
}

func (c *Cartridge) validateCommandURL(label, rawURL string) error {
	if strings.TrimSpace(rawURL) == "" {
		return fmt.Errorf("command %q requires url", label)
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return fmt.Errorf("command %q has invalid url %q", label, rawURL)
	}
	if !c.HostAllowed(u.Hostname()) {
		return fmt.Errorf("command %q target host %q is not in trust.allowed_hosts", label, u.Hostname())
	}
	return nil
}

func validateExtractRules(label string, rules *ExtractRules) error {
	if rules == nil {
		return nil
	}
	if rules.Regex != "" {
		if _, err := regexp.Compile(rules.Regex); err != nil {
			return fmt.Errorf("command %q extract_rules.regex invalid: %w", label, err)
		}
	}
	for fieldName, rule := range rules.Fields {
		if rule.Regex != "" {
			if _, err := regexp.Compile(rule.Regex); err != nil {
				return fmt.Errorf("command %q extract_rules.fields[%q].regex invalid: %w", label, fieldName, err)
			}
		}
	}
	return nil
}

// EffectiveDriver returns the normalized driver name for a command.
func EffectiveDriver(cmd CommandSpec) string {
	if strings.TrimSpace(cmd.Driver) != "" {
		return strings.ToLower(strings.TrimSpace(cmd.Driver))
	}
	if len(cmd.Steps) > 0 {
		return EffectiveStepDriver(cmd.Steps[len(cmd.Steps)-1])
	}
	if cmd.GraphQLQuery != "" || cmd.PersistedQuery != "" {
		return DriverGraphQL
	}
	return DriverHTTP
}

// EffectiveStepDriver returns the normalized driver name for a multi-step entry.
func EffectiveStepDriver(step StepSpec) string {
	if strings.TrimSpace(step.Driver) != "" {
		return strings.ToLower(strings.TrimSpace(step.Driver))
	}
	if step.GraphQLQuery != "" || step.PersistedQuery != "" {
		return DriverGraphQL
	}
	return DriverHTTP
}

// IsMutating reports whether cmdName is declared as a mutating command either
// on the command itself or in the cartridge-level trust.mutates list.
func (c *Cartridge) IsMutating(cmdName string) bool {
	if cmd, ok := c.Commands[cmdName]; ok && cmd.Mutates {
		return true
	}
	return slices.Contains(c.Trust.Mutates, cmdName)
}

// HostAllowed reports whether hostname matches an entry in trust.allowed_hosts.
// Leading dot patterns (".example.com") match subdomains and the apex domain.
func (c *Cartridge) HostAllowed(hostname string) bool {
	target := strings.ToLower(strings.TrimSpace(hostname))
	if target == "" {
		return false
	}
	for _, allowed := range c.Trust.AllowedHosts {
		a := strings.ToLower(strings.TrimSpace(allowed))
		if a == "" {
			continue
		}
		if apex, ok := strings.CutPrefix(a, "."); ok {
			if target == apex || strings.HasSuffix(target, a) {
				return true
			}
			continue
		}
		if apex, ok := strings.CutPrefix(a, "*."); ok {
			if target == apex || strings.HasSuffix(target, "."+apex) {
				return true
			}
			continue
		}
		if target == a {
			return true
		}
	}
	return false
}

// MatchDomain reports whether host matches any declared domain or, when no
// explicit domains are configured, a root-level homepage host.
func (c *Cartridge) MatchDomain(host string) bool {
	h := normalizeHost(host)
	if h == "" {
		return false
	}
	for _, d := range c.Domains {
		dn := normalizeHost(d)
		if dn != "" && (h == dn || strings.HasSuffix(h, "."+dn)) {
			return true
		}
	}
	if len(c.Domains) == 0 && c.Homepage != "" {
		if u, err := url.Parse(c.Homepage); err == nil && (u.Path == "" || u.Path == "/") {
			hp := normalizeHost(u.Hostname())
			if hp != "" && (h == hp || strings.HasSuffix(h, "."+hp)) {
				return true
			}
		}
	}
	return false
}

// staticGlobRoot returns the containment directory for a local-files command:
// an explicit cmd.Root when set, or a non-root static directory prefix before
// the first placeholder in cmd.Glob.
func staticGlobRoot(cmd CommandSpec) (string, bool) {
	if root := strings.TrimSpace(cmd.Root); root != "" {
		if strings.Contains(root, "{") || strings.ContainsAny(root, "*?[") {
			return "", false
		}
		return root, true
	}
	glob := strings.TrimSpace(cmd.Glob)
	prefix, _, ok := strings.Cut(glob, "{")
	if !ok {
		return "", false
	}
	lastSep := strings.LastIndexAny(prefix, "/\\")
	if lastSep < 0 {
		return "", false
	}
	dir := strings.TrimRight(prefix[:lastSep+1], "/\\")
	if dir == "" || dir == "." || dir == ".." || (len(dir) == 2 && dir[1] == ':') || strings.ContainsAny(dir, "*?[") {
		return "", false
	}
	return dir, true
}

func validateRelativeGlobPattern(glob string) error {
	trimmed := strings.TrimSpace(glob)
	if trimmed == "" {
		return fmt.Errorf("empty glob")
	}
	if strings.HasPrefix(trimmed, "~") || strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, `\`) || filepath.IsAbs(trimmed) || filepath.VolumeName(trimmed) != "" {
		return fmt.Errorf("glob %q must be relative to root", glob)
	}
	if slices.Contains(strings.FieldsFunc(trimmed, func(r rune) bool { return r == '/' || r == '\\' }), "..") {
		return fmt.Errorf("glob %q must not contain '..'", glob)
	}
	return nil
}

func normalizeHost(raw string) string {
	h := strings.ToLower(strings.TrimSpace(raw))
	h = strings.TrimPrefix(h, "https://")
	h = strings.TrimPrefix(h, "http://")
	if idx := strings.IndexByte(h, '/'); idx >= 0 {
		h = h[:idx]
	}
	if idx := strings.IndexByte(h, ':'); idx >= 0 {
		h = h[:idx]
	}
	h = strings.TrimPrefix(h, "www.")
	h = strings.TrimPrefix(h, ".")
	return h
}

// HomeDir resolves the Printing Press 2.0 state directory (~/.pp or PP_HOME).
func HomeDir() (string, error) {
	if env := strings.TrimSpace(os.Getenv("PP_HOME")); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving user home dir: %w", err)
	}
	return filepath.Join(home, ".pp"), nil
}

// CartridgesDir returns the directory holding installed user cartridges.
func CartridgesDir() (string, error) {
	base, err := HomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "cartridges"), nil
}

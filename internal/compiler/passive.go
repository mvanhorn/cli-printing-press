package compiler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/mvanhorn/cli-printing-press/v4/internal/cartridge"
)

// PassiveTrace is a PII- and cookie-stripped browser network trace emitted by
// an Ardia or Chrome passive observer hook so repeated page visits compile
// directly into a 2 KB pp-cartridge/v2 definition.
type PassiveTrace struct {
	PageURL string              `json:"page_url"`
	AppName string              `json:"app_name,omitempty"`
	Entries []PassiveTraceEntry `json:"entries"`
}

// PassiveTraceEntry describes one captured network request/response pair.
type PassiveTraceEntry struct {
	Method        string `json:"method"`
	URL           string `json:"url"`
	Status        int    `json:"status"`
	ContentType   string `json:"content_type,omitempty"`
	RequestBody   string `json:"request_body,omitempty"`
	ResponseBody  string `json:"response_body,omitempty"`
	Authenticated bool   `json:"authenticated,omitempty"`
}

// CompileFromTraceFile reads a PassiveTrace JSON file and compiles it into a
// validated, host-allowlisted pp-cartridge/v2 bundle.
func CompileFromTraceFile(tracePath, nameOverride string) (*CompileResult, error) {
	raw, err := os.ReadFile(tracePath)
	if err != nil {
		return nil, fmt.Errorf("reading trace %s: %w", tracePath, err)
	}
	var trace PassiveTrace
	if err := json.Unmarshal(raw, &trace); err != nil {
		return nil, fmt.Errorf("parsing passive trace %s: %w", tracePath, err)
	}
	return CompileFromTrace(&trace, nameOverride, "trace:"+filepath.Base(tracePath))
}

// CompileFromTrace turns an in-memory PassiveTrace into a validated pp-cartridge/v2
// bundle, stripping noise/analytics hosts and never persisting cookies or tokens.
func CompileFromTrace(trace *PassiveTrace, nameOverride, source string) (*CompileResult, error) {
	start := time.Now()
	if trace == nil || len(trace.Entries) == 0 {
		return nil, errors.New("passive trace has no entries")
	}

	name := sanitizeSlug(nameOverride)
	if name == "" {
		name = sanitizeSlug(trace.AppName)
	}
	pageHost := ""
	if trace.PageURL != "" {
		if pu, err := url.Parse(trace.PageURL); err == nil && pu.Hostname() != "" {
			pageHost = strings.ToLower(pu.Hostname())
			if name == "" {
				trimmed := strings.TrimPrefix(pageHost, "www.")
				if first, _, ok := strings.Cut(trimmed, "."); ok && first != "" {
					name = sanitizeSlug(first)
				} else {
					name = sanitizeSlug(trimmed)
				}
			}
		}
	}
	if name == "" {
		name = "app"
	}

	hostSet := make(map[string]struct{})
	if pageHost != "" {
		hostSet[pageHost] = struct{}{}
	}
	commands := make(map[string]cartridge.CommandSpec)
	var mutating []string
	anyAuth := false

	for _, e := range trace.Entries {
		if e.Status < 200 || e.Status >= 400 {
			continue
		}
		u, err := url.Parse(strings.TrimSpace(e.URL))
		if err != nil || u.Hostname() == "" {
			continue
		}
		host := strings.ToLower(u.Hostname())
		if isNoiseHost(host) {
			continue
		}
		method := strings.ToUpper(strings.TrimSpace(e.Method))
		if method == "" {
			method = "GET"
		}
		parser := detectTraceParser(e.ContentType, e.ResponseBody)
		if parser == "" {
			continue
		}

		// Strip sensitive query parameters before saving into the cartridge.
		cleanURL := scrubTraceURL(u)
		hostSet[host] = struct{}{}
		if e.Authenticated {
			anyAuth = true
		}

		driver := cartridge.DriverHTTP
		persistedOp := ""
		gqlQuery := ""
		scrubbedBody := ""
		if strings.Contains(strings.ToLower(u.Path), "graphql") && strings.TrimSpace(e.RequestBody) != "" {
			driver = cartridge.DriverGraphQL
			var gqlReq struct {
				OperationName string `json:"operationName"`
				Query         string `json:"query"`
			}
			if json.Unmarshal([]byte(e.RequestBody), &gqlReq) == nil {
				persistedOp = strings.TrimSpace(gqlReq.OperationName)
				gqlQuery = strings.TrimSpace(gqlReq.Query)
			}
			scrubbedBody = scrubJSONRequestBody(e.RequestBody)
		} else if (method == "POST" || method == "PUT" || method == "PATCH") && strings.TrimSpace(e.RequestBody) != "" {
			scrubbedBody = scrubJSONRequestBody(e.RequestBody)
		}

		cmdName := deriveTraceCommandName(u, persistedOp, method)
		if _, exists := commands[cmdName]; exists {
			continue
		}

		isMut := method == "PUT" || method == "PATCH" || method == "DELETE"
		if method == "POST" && driver != cartridge.DriverGraphQL {
			isMut = true
		}
		if driver == cartridge.DriverGraphQL &&
			(strings.Contains(strings.ToLower(persistedOp), "mutation") || !graphQLReadOnly(gqlQuery)) {
			isMut = true
		}
		if isMut {
			mutating = append(mutating, cmdName)
		}

		cmdSpec := cartridge.CommandSpec{
			Description:    fmt.Sprintf("%s %s", method, u.Path),
			Driver:         driver,
			Method:         method,
			URL:            cleanURL,
			Body:           scrubbedBody,
			GraphQLQuery:   gqlQuery,
			PersistedQuery: persistedOp,
			Parser:         parser,
			Mutates:        isMut,
		}
		if len(commands) == 0 && !isMut {
			cmdSpec.SyncDefault = true
		}
		commands[cmdName] = cmdSpec
	}

	if len(commands) == 0 {
		return nil, errors.New("no structured API, RSS, HTML, or RSC endpoints found in passive trace")
	}

	allowedHosts := make([]string, 0, len(hostSet))
	for h := range hostSet {
		allowedHosts = append(allowedHosts, h)
	}
	sort.Strings(allowedHosts)
	sort.Strings(mutating)

	authCfg := cartridge.AuthConfig{Strategy: cartridge.AuthStrategyNone}
	transport := cartridge.TransportHTTP
	if anyAuth {
		authCfg.Strategy = cartridge.AuthStrategyBrowserCookie
		authCfg.Domains = allowedHosts
		transport = cartridge.TransportBrowser
	}

	cleanHomepage := ""
	if strings.TrimSpace(trace.PageURL) != "" {
		if pu, err := url.Parse(strings.TrimSpace(trace.PageURL)); err == nil && pu.Hostname() != "" {
			cleanHomepage = scrubTraceURL(pu)
		}
	}

	cart := &cartridge.Cartridge{
		Schema:      cartridge.SchemaVersionV2,
		Name:        name,
		Version:     "2.0.0",
		Description: fmt.Sprintf("Compiled v2 Cartridge for %s", name),
		Homepage:    cleanHomepage,
		Domains:     allowedHosts,
		Transport:   transport,
		Trust: cartridge.TrustPolicy{
			AllowedHosts: allowedHosts,
			Mutates:      mutating,
			ReadOnly:     len(mutating) == 0,
		},
		Auth:     authCfg,
		Commands: commands,
	}
	if err := cart.Validate(); err != nil {
		return nil, fmt.Errorf("validating compiled trace cartridge: %w", err)
	}
	yamlBytes, err := cart.MarshalYAML()
	if err != nil {
		return nil, err
	}
	cart.SHA256 = cartridge.DigestBytes(yamlBytes)
	cart.Source = source

	return &CompileResult{
		Cartridge:    cart,
		YAMLBytes:    yamlBytes,
		SkillMD:      GenerateSkillMarkdown(cart),
		CommandCount: len(commands),
		ElapsedMS:    time.Since(start).Milliseconds(),
		Source:       source,
		AllowedHosts: allowedHosts,
	}, nil
}

func detectTraceParser(contentType, body string) cartridge.ParserType {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	trimmed := strings.TrimSpace(body)
	switch {
	case strings.Contains(ct, "json") || strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "["):
		return cartridge.ParserJSON
	case strings.Contains(ct, "rss") || strings.Contains(ct, "atom") || strings.Contains(trimmed, "<rss") || strings.Contains(trimmed, "<feed"):
		return cartridge.ParserRSS
	case strings.Contains(body, "__next_f.push("):
		return cartridge.ParserRSC
	case strings.Contains(ct, "html"):
		return cartridge.ParserHTML
	default:
		return ""
	}
}

func deriveTraceCommandName(u *url.URL, gqlOp, method string) string {
	if gqlOp != "" {
		return sanitizeSlug(gqlOp)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	var kept []string
	for _, p := range parts {
		clean := strings.TrimSpace(p)
		if clean == "" || clean == "api" || clean == "v1" || clean == "v2" || clean == "v3" {
			continue
		}
		kept = append(kept, clean)
	}
	if len(kept) == 0 {
		return sanitizeSlug(strings.ToLower(method) + "-root")
	}
	if len(kept) > 2 {
		kept = kept[len(kept)-2:]
	}
	return sanitizeSlug(strings.Join(kept, "-"))
}

func scrubTraceURL(u *url.URL) string {
	clone := *u
	clone.User = nil
	q := clone.Query()
	for k := range q {
		lk := strings.ToLower(k)
		if isSensitiveTraceKey(lk) {
			q.Del(k)
		}
	}
	clone.RawQuery = q.Encode()
	return clone.String()
}

func scrubJSONRequestBody(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		// Non-JSON bodies cannot be safely key-scrubbed; omit rather than risk leaking secrets.
		return ""
	}
	cleaned := scrubJSONValue(parsed)
	encoded, err := json.Marshal(cleaned)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func scrubJSONValue(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, val := range typed {
			if isSensitiveTraceKey(strings.ToLower(k)) {
				continue
			}
			out[k] = scrubJSONValue(val)
		}
		return out
	case []any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			out = append(out, scrubJSONValue(item))
		}
		return out
	default:
		return v
	}
}

func isSensitiveTraceKey(lowerKey string) bool {
	for _, tok := range []string{
		"token", "secret", "password", "passwd", "api_key", "apikey",
		"authorization", "cookie", "session", "csrf", "xsrf", "credit_card",
		"card_number", "cvv", "ssn", "sig", "signature", "auth",
	} {
		if lowerKey == tok || strings.Contains(lowerKey, tok) {
			// Preserve GraphQL persistedQuery sha256Hash and Instacart inventory/session ids
			// only when they are not credentials; wait — keep sha256Hash intact.
			if lowerKey == "sha256hash" {
				return false
			}
			return true
		}
	}
	return false
}

var (
	graphQLIgnoredText = regexp.MustCompile(`"""(?s:.*?)"""|"(?:\\.|[^"\\\n])*"|#[^\n]*`)
	graphQLReadStart   = regexp.MustCompile(`^(?:\{|(?:query|fragment)\b)`)
)

// graphQLReadOnly reports whether every operation in the captured document is a
// read. Only the keyword that opens each top-level definition counts, so a field
// named "subscription" stays a read. A persisted query sends only a hash, so it
// stays unknown and needs --yes.
func graphQLReadOnly(document string) bool {
	rest := strings.TrimSpace(graphQLIgnoredText.ReplaceAllString(document, " "))
	if rest == "" {
		return false
	}
	for rest != "" {
		if !graphQLReadStart.MatchString(rest) {
			return false
		}
		end := graphQLDefinitionEnd(rest)
		if end < 0 {
			return false
		}
		rest = strings.TrimSpace(rest[end:])
	}
	return true
}

// graphQLDefinitionEnd returns the offset just past the selection set that closes
// the first definition, or -1 when the document is unbalanced.
func graphQLDefinitionEnd(text string) int {
	depth := 0
	for i, r := range text {
		switch r {
		case '{', '(', '[':
			depth++
		case '}', ')', ']':
			depth--
			if depth < 0 {
				return -1
			}
			if depth == 0 && r == '}' {
				return i + 1
			}
		}
	}
	return -1
}

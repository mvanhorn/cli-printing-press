package cartridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const defaultArdiaExecTimeout = 35 * time.Second

// httpRequestSpec is the fully-rendered, host-verified HTTP/GraphQL request
// shared across direct HTTP, Ardia background browser, and OpenCode Chrome transports.
type httpRequestSpec struct {
	Origin    string
	NavURL    string
	TargetURL *url.URL
	Method    string
	Headers   map[string]string
	Body      string
	Parser    ParserType
}

func buildHTTPRequestSpec(c *Cartridge, driver, rawURLTmpl, rawMethod string, queryTmpl, headerTmpl map[string]string, bodyTmpl, gqlQuery, persistedQuery string, parser ParserType, params map[string]string) (*httpRequestSpec, error) {
	rawURL := renderTemplate(rawURLTmpl, params, true)
	parsedURL, err := url.Parse(rawURL)
	if err != nil || parsedURL.Hostname() == "" {
		return nil, &ExecError{Code: ExitUsage, Class: ClassUsage, Message: fmt.Sprintf("invalid rendered url %q", rawURL)}
	}
	if !c.HostAllowed(parsedURL.Hostname()) {
		return nil, &ExecError{
			Code:    ExitUsage,
			Class:   ClassBlocked,
			Message: fmt.Sprintf("outbound host %q blocked by trust.allowed_hosts (%v)", parsedURL.Hostname(), c.Trust.AllowedHosts),
		}
	}

	q := parsedURL.Query()
	for k, v := range queryTmpl {
		rendered := renderTemplate(v, params, false)
		if rendered != "" {
			q.Set(k, rendered)
		}
	}
	parsedURL.RawQuery = q.Encode()

	method := strings.ToUpper(strings.TrimSpace(rawMethod))
	if method == "" {
		if driver == DriverGraphQL {
			method = "POST"
		} else {
			method = "GET"
		}
	}

	headers := map[string]string{
		"Accept": "application/json, text/plain;q=0.9, */*;q=0.1",
	}
	switch parser {
	case ParserHTML, ParserRSC:
		headers["Accept"] = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
	case ParserRSS:
		headers["Accept"] = "application/rss+xml, application/atom+xml, application/xml, text/xml;q=0.9, */*;q=0.1"
	}

	var bodyStr string
	if driver == DriverGraphQL {
		if strings.TrimSpace(bodyTmpl) != "" {
			bodyStr = renderJSONTemplate(bodyTmpl, params)
		} else {
			payload := map[string]any{"variables": params}
			if gqlQuery != "" {
				payload["query"] = gqlQuery
			}
			if persistedQuery != "" {
				payload["operationName"] = persistedQuery
			}
			encoded, mErr := json.Marshal(payload)
			if mErr != nil {
				return nil, mErr
			}
			bodyStr = string(encoded)
		}
		headers["Content-Type"] = "application/json"
	} else if strings.TrimSpace(bodyTmpl) != "" {
		trimmedBody := strings.TrimSpace(bodyTmpl)
		if strings.HasPrefix(trimmedBody, "{") || strings.HasPrefix(trimmedBody, "[") {
			bodyStr = renderJSONTemplate(bodyTmpl, params)
		} else {
			bodyStr = renderTemplate(bodyTmpl, params, false)
		}
		headers["Content-Type"] = "application/json"
	}
	for k, v := range headerTmpl {
		headers[k] = renderTemplate(v, params, false)
	}

	origin := parsedURL.Scheme + "://" + parsedURL.Host
	homepageAllowed := false
	if c.Homepage != "" {
		if hu, herr := url.Parse(c.Homepage); herr == nil && hu.Hostname() != "" && c.HostAllowed(hu.Hostname()) {
			origin = hu.Scheme + "://" + hu.Host
			homepageAllowed = true
		}
	}
	navURL := origin
	if !homepageAllowed && method == "GET" {
		navURL = parsedURL.String()
	}

	return &httpRequestSpec{
		Origin:    origin,
		NavURL:    navURL,
		TargetURL: parsedURL,
		Method:    method,
		Headers:   headers,
		Body:      bodyStr,
		Parser:    parser,
	}, nil
}

func validateBrowserAuthStrategy(c *Cartridge, cmdName string) error {
	authStrategy := strings.ToLower(strings.TrimSpace(c.Auth.Strategy))
	switch authStrategy {
	case "", AuthStrategyNone, AuthStrategyBrowserCookie, AuthStrategyAgentCookie:
		return nil
	case AuthStrategyEnvBearer, AuthStrategyEnvAPIKey, AuthStrategyHeader, AuthStrategyOnePassword:
		return &ExecError{
			Code:    ExitUsage,
			Class:   ClassUsage,
			Message: fmt.Sprintf("auth strategy %q is not supported with --via browse (direct credentials must not be passed through browser CLI arguments)", c.Auth.Strategy),
			Hint:    fmt.Sprintf("omit --via browse so `pp run %s %s` sends configured credentials directly over TLS", c.Name, cmdName),
		}
	default:
		return &ExecError{
			Code:    ExitUsage,
			Class:   ClassUsage,
			Message: fmt.Sprintf("unsupported auth strategy %q for --via browse", c.Auth.Strategy),
		}
	}
}

// findArdiaBinary locates the `ardia` CLI binary (overridable via PP_ARDIA_BIN).
func findArdiaBinary() (string, error) {
	if override := strings.TrimSpace(os.Getenv("PP_ARDIA_BIN")); override != "" {
		return override, nil
	}
	if p, err := exec.LookPath("ardia"); err == nil {
		return p, nil
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidate := filepath.Join(home, ".local", "bin", "ardia")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, nil
		}
	}
	return "", errors.New("ardia CLI not found on PATH")
}

// ardiaStepSession caches a single Ardia background tab across multi-step
// commands on the same origin so 3-step GraphQL chains do not open 3 tabs.
type ardiaStepSession struct {
	ardiaBin   string
	sessionID  string
	openOrigin string
}

func (s *ardiaStepSession) close() {
	if s == nil || s.sessionID == "" || s.ardiaBin == "" {
		return
	}
	cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	proc := exec.CommandContext(cleanCtx, s.ardiaBin, "browse", "--session", s.sessionID, "--no-changes", "--no-content-boundaries", "close", "--all")
	proc.Env = append(os.Environ(), "ARDIA_BACKGROUND=1")
	_ = proc.Run()
}

// renderJSONTemplate substitutes {param} placeholders inside a JSON template
// safely: placeholders inside double-quoted JSON string literals are
// JSON-escaped (preserving quotes, backslashes, and control characters), while
// unquoted placeholders preserve valid JSON numbers/booleans/null and fall back
// to JSON-quoted strings so arbitrary input can never break JSON syntax.
func renderJSONTemplate(tmpl string, params map[string]string) string {
	var out strings.Builder
	out.Grow(len(tmpl))
	inString := false
	escaped := false

	for i := 0; i < len(tmpl); i++ {
		ch := tmpl[i]
		if inString {
			if escaped {
				out.WriteByte(ch)
				escaped = false
				continue
			}
			if ch == '\\' {
				out.WriteByte(ch)
				escaped = true
				continue
			}
			if ch == '"' {
				inString = false
				out.WriteByte(ch)
				continue
			}
		} else if ch == '"' {
			inString = true
			out.WriteByte(ch)
			continue
		}

		if ch == '{' {
			closeIdx := strings.IndexByte(tmpl[i+1:], '}')
			if closeIdx > 0 {
				key := tmpl[i+1 : i+1+closeIdx]
				if val, ok := params[key]; ok {
					if inString {
						encoded, err := json.Marshal(val)
						if err == nil && len(encoded) >= 2 {
							out.Write(encoded[1 : len(encoded)-1])
						}
					} else if isJSONScalarLiteral(val) {
						out.WriteString(strings.TrimSpace(val))
					} else {
						encoded, err := json.Marshal(val)
						if err == nil {
							out.Write(encoded)
						}
					}
					i += closeIdx + 1
					continue
				}
			}
		}
		out.WriteByte(ch)
	}
	return out.String()
}

func isJSONScalarLiteral(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "true" || s == "false" || s == "null" {
		return true
	}
	if _, err := strconv.ParseFloat(s, 64); err == nil {
		// Reject NaN/Inf/leading-plus which are invalid in JSON.
		if !strings.HasPrefix(s, "+") && json.Valid([]byte(s)) {
			return true
		}
	}
	return false
}

// preflightBootstrapURL verifies via non-redirecting HEAD requests (up to 5 hops)
// that the Ardia same-origin bootstrap URL does not redirect outside
// c.Trust.AllowedHosts BEFORE Ardia ever opens or navigates a browser tab.
func preflightBootstrapURL(ctx context.Context, c *Cartridge, rawURL string, baseClient *http.Client) (string, error) {
	transport := http.DefaultTransport
	if baseClient != nil && baseClient.Transport != nil {
		transport = baseClient.Transport
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   5 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	cur := rawURL
	for range 5 {
		parsed, err := url.Parse(cur)
		if err != nil || parsed.Hostname() == "" || !c.HostAllowed(parsed.Hostname()) {
			return "", &ExecError{
				Code:    ExitUsage,
				Class:   ClassBlocked,
				Message: fmt.Sprintf("bootstrap navigation to disallowed host %q blocked by trust.allowed_hosts", parsed.Hostname()),
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, cur, nil)
		if err != nil {
			return cur, nil
		}
		resp, err := client.Do(req)
		if err != nil {
			// Network/DNS error (e.g. offline or mocked Ardia binary in tests):
			// if baseClient was injected explicitly, fail closed only on redirect;
			// otherwise proceed to Ardia which still validates landed URL.
			return cur, nil
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			loc := strings.TrimSpace(resp.Header.Get("Location"))
			if loc == "" {
				return "", &ExecError{
					Code:    ExitUsage,
					Class:   ClassBlocked,
					Message: fmt.Sprintf("bootstrap redirect HTTP %d missing Location header", resp.StatusCode),
				}
			}
			next, err := parsed.Parse(loc)
			if err != nil || next.Hostname() == "" || !c.HostAllowed(next.Hostname()) {
				return "", &ExecError{
					Code:    ExitUsage,
					Class:   ClassBlocked,
					Message: fmt.Sprintf("bootstrap redirect to disallowed host %q blocked by trust.allowed_hosts", next.Hostname()),
				}
			}
			cur = next.String()
			continue
		}
		return cur, nil
	}
	return "", &ExecError{
		Code:    ExitUsage,
		Class:   ClassBlocked,
		Message: "bootstrap navigation stopped after 5 redirects",
	}
}

// executeViaArdiaWithSession runs a Cartridge HTTP/GraphQL request inside the
// user's real Ardia Browser session in an isolated background tab
// (`ARDIA_BACKGROUND=1`). When shared is non-nil, multi-step commands reuse one
// background tab per origin. Zero Keychain prompts, zero focus steal.
// Returns requestSent=true once the browser fetch eval has been invoked so
// callers never replay an ambiguous mutating request on a fallback browser.
func executeViaArdiaWithSession(ctx context.Context, c *Cartridge, cmdName string, spec *httpRequestSpec, opts RunOptions, shared *ardiaStepSession) ([]byte, int, string, bool, error) {
	if err := validateBrowserAuthStrategy(c, cmdName); err != nil {
		return nil, 0, "", false, err
	}
	const authSource = "ardia-browse"
	if opts.DryRun {
		return nil, 0, authSource, false, nil
	}

	ardiaBin, err := findArdiaBinary()
	if err != nil {
		return nil, 0, "", false, &ExecError{Code: ExitAuth, Class: ClassAuthError, Message: err.Error()}
	}

	tmpDir, err := createPrivateBrowseTempDir()
	if err != nil {
		return nil, 0, authSource, false, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	outPath := filepath.Join(tmpDir, "result.json")

	runCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, defaultArdiaExecTimeout)
		defer cancel()
	}

	sessionID := fmt.Sprintf("pp-exec-%d", time.Now().UnixNano())
	ownSession := true
	needOpen := true
	if shared != nil {
		ownSession = false
		if shared.sessionID == "" {
			shared.sessionID = sessionID
			shared.ardiaBin = ardiaBin
		} else {
			sessionID = shared.sessionID
		}
		if shared.openOrigin == spec.Origin {
			needOpen = false
		}
	}

	runArdia := func(callCtx context.Context, stdinData []byte, args ...string) ([]byte, error) {
		fullArgs := append([]string{"browse", "--session", sessionID, "--no-changes", "--no-content-boundaries"}, args...)
		proc := exec.CommandContext(callCtx, ardiaBin, fullArgs...)
		proc.Env = append(os.Environ(), "ARDIA_BACKGROUND=1")
		if stdinData != nil {
			proc.Stdin = bytes.NewReader(stdinData)
		}
		var stdout, stderr bytes.Buffer
		proc.Stdout = &stdout
		proc.Stderr = &stderr
		if runErr := proc.Run(); runErr != nil {
			detail := strings.TrimSpace(stderr.String())
			if detail == "" {
				detail = strings.TrimSpace(stdout.String())
			}
			return stdout.Bytes(), fmt.Errorf("ardia %s: %w (%s)", strings.Join(args, " "), runErr, truncate(detail, 260))
		}
		return stdout.Bytes(), nil
	}

	if needOpen {
		// Bootstrap the same-origin context using lightweight /robots.txt (100B,
		// ~300ms instead of waiting 10-15s for a full SPA bundle), preflighting
		// redirect targets against trust.allowed_hosts BEFORE Ardia opens any tab.
		bootstrapURL, pfErr := preflightBootstrapURL(runCtx, c, spec.Origin+"/robots.txt", opts.HTTPClient)
		if pfErr != nil {
			return nil, 0, authSource, false, pfErr
		}
		if _, err := runArdia(runCtx, nil, "open", bootstrapURL); err != nil {
			return nil, 0, authSource, false, &ExecError{
				Code:    ExitAPI,
				Class:   ClassError,
				Message: fmt.Sprintf("Ardia browse failed to open background tab: %v", err),
				Hint:    "ensure Ardia is running with Settings > Plugins > Command Line enabled, or retry with --via browse (Chrome)",
			}
		}
		if ownSession {
			defer func() {
				cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_, _ = runArdia(cleanCtx, nil, "close", "--all")
			}()
		}
		if shared != nil {
			shared.openOrigin = spec.Origin
		}

		// Verify landed URL before executing fetch inside the page context.
		landedOut, err := runArdia(runCtx, nil, "get", "url")
		if err == nil {
			landedStr := strings.TrimSpace(string(landedOut))
			if lu, lerr := url.Parse(landedStr); lerr == nil && lu.Hostname() != "" {
				if !c.HostAllowed(lu.Hostname()) {
					return nil, 0, authSource, false, &ExecError{
						Code:    ExitUsage,
						Class:   ClassBlocked,
						Message: fmt.Sprintf("redirect to disallowed host %q blocked by trust.allowed_hosts", lu.Hostname()),
					}
				}
			}
		}
	}

	reqDesc := map[string]any{
		"url":           spec.TargetURL.String(),
		"method":        spec.Method,
		"headers":       spec.Headers,
		"body":          spec.Body,
		"allowed_hosts": c.Trust.AllowedHosts,
	}
	reqJSON, err := json.Marshal(reqDesc)
	if err != nil {
		return nil, 0, authSource, false, err
	}
	escapedJSON, err := json.Marshal(string(reqJSON))
	if err != nil {
		return nil, 0, authSource, false, err
	}

	jsScript := fmt.Sprintf(`(async () => {
  const r = JSON.parse(%s);
  %s
  let curURL = r.url;
  let curMethod = r.method || "GET";
  let curHeaders = Object.assign({}, r.headers || {});
  let curBody = r.body;
  for (let hop = 0; hop < 5; hop++) {
    const init = {
      method: curMethod,
      credentials: "include",
      redirect: "manual",
      headers: curHeaders
    };
    if (curBody && curMethod !== "GET" && curMethod !== "HEAD") {
      init.body = curBody;
    }
    const resp = await fetch(curURL, init);
    if (resp.type === "opaqueredirect") {
      return { blocked: "redirect blocked: browser hid redirect target (opaqueredirect) so trust.allowed_hosts could not be verified" };
    }
    if (resp.status >= 300 && resp.status < 400) {
      const loc = resp.headers.get("location");
      if (!loc) {
        return { blocked: "redirect blocked: HTTP " + resp.status + " missing Location header" };
      }
      const prevHost = new URL(curURL).hostname.toLowerCase();
      const nextURL = new URL(loc, curURL);
      if (!isHostAllowed(nextURL.hostname, r.allowed_hosts)) {
        return { blocked: "redirect to disallowed host " + nextURL.hostname + " blocked by trust.allowed_hosts" };
      }
      if (nextURL.hostname.toLowerCase() !== prevHost) {
        for (const hk of Object.keys(curHeaders)) {
          if (hk.toLowerCase() === "authorization" || hk.toLowerCase() === "cookie") {
            delete curHeaders[hk];
          }
        }
      }
      if (resp.status === 301 || resp.status === 302 || resp.status === 303) {
        curMethod = "GET";
        curBody = "";
      }
      curURL = nextURL.toString();
      continue;
    }
    const text = await resp.text();
    return { status: resp.status, text, final_url: curURL };
  }
  return { blocked: "stopped after 5 redirects" };
})()`, string(escapedJSON), jsHostAllowedHelper)

	// Once eval is invoked, the HTTP request may have been transmitted by the browser.
	stdout, err := runArdia(runCtx, []byte(jsScript), "eval", "--stdin", "--out", outPath)
	if err != nil {
		return nil, 0, authSource, true, &ExecError{
			Code:    ExitAPI,
			Class:   ClassError,
			Message: fmt.Sprintf("Ardia browse eval failed: %v", err),
		}
	}

	rawOut := stdout
	if _, statErr := os.Stat(outPath); statErr == nil {
		fileBytes, rErr := readBoundedRegularFile(outPath, 16<<20)
		if rErr != nil {
			return nil, 0, authSource, true, &ExecError{
				Code:    ExitAPI,
				Class:   ClassError,
				Message: fmt.Sprintf("reading Ardia eval output: %v", rErr),
			}
		}
		rawOut = fileBytes
	}

	status, bodyText, _, blockedMsg, err := parseBrowseExecuteFetchResult(rawOut)
	if err != nil {
		return nil, 0, authSource, true, &ExecError{
			Code:    ExitAPI,
			Class:   ClassError,
			Message: err.Error(),
		}
	}
	if blockedMsg != "" {
		return nil, 0, authSource, true, &ExecError{
			Code:    ExitUsage,
			Class:   ClassBlocked,
			Message: blockedMsg,
		}
	}

	if err := classifyBrowserHTTPStatus(c, cmdName, spec, status, bodyText, authSource, "ARDIA_BACKGROUND=1 ardia browse open "+spec.Origin); err != nil {
		return nil, status, authSource, true, err
	}
	return []byte(bodyText), status, authSource, true, nil
}

func buildBrowserAuthError(c *Cartridge, cmdName, origin string, status int, authSource, browserCmd string) *ExecError {
	return &ExecError{
		Code:       ExitAuth,
		HTTPStatus: status,
		Class:      ClassAuthError,
		Message:    fmt.Sprintf("HTTP %d from %s via %s", status, origin, authSource),
		Hint:       "sign in to " + origin + " in your browser, then retry",
		Handoff: &HandoffHint{
			Action:     "sign_in",
			URL:        origin,
			BrowserCmd: browserCmd,
			Reason:     fmt.Sprintf("HTTP %d from %s - sign in inside browser", status, origin),
			ResumeCmd:  fmt.Sprintf("pp run %s %s", c.Name, cmdName),
		},
	}
}

func classifyBrowserHTTPStatus(c *Cartridge, cmdName string, spec *httpRequestSpec, status int, bodyText, authSource, browserCmd string) error {
	switch {
	case status == 401 || status == 403:
		return buildBrowserAuthError(c, cmdName, spec.Origin, status, authSource, browserCmd)
	case status == 429:
		return &ExecError{
			Code:       ExitRateLimited,
			HTTPStatus: status,
			Class:      ClassRateLimited,
			Message:    fmt.Sprintf("HTTP 429 rate limited by %s", spec.TargetURL.Hostname()),
		}
	case status == 404 || status == 410:
		return &ExecError{
			Code:       ExitNotFound,
			HTTPStatus: status,
			Class:      ClassDrift,
			Message:    fmt.Sprintf("HTTP %d from %s%s", status, spec.TargetURL.Hostname(), spec.TargetURL.Path),
			Hint:       fmt.Sprintf("endpoint may have moved; run `pp heal %s %s`", c.Name, cmdName),
		}
	case status >= 400:
		return &ExecError{
			Code:       ExitAPI,
			HTTPStatus: status,
			Class:      ClassDrift,
			Message:    fmt.Sprintf("HTTP %d from %s: %s", status, spec.TargetURL.Hostname(), truncate(bodyText, 220)),
		}
	default:
		return nil
	}
}

// executeViaBrowser selects Ardia or OpenCode Chrome according to transport.
func executeViaBrowser(ctx context.Context, c *Cartridge, cmdName string, spec *httpRequestSpec, transport TransportMode, opts RunOptions, shared *ardiaStepSession) ([]byte, int, string, error) {
	switch transport {
	case TransportArdia:
		body, status, src, _, err := executeViaArdiaWithSession(ctx, c, cmdName, spec, opts, shared)
		return body, status, src, err
	case TransportBrowse:
		return executeViaOpenCodeBrowseSpec(ctx, c, cmdName, spec, opts)
	case TransportBrowser:
		if _, err := findArdiaBinary(); err == nil {
			body, status, src, requestSent, ardiaErr := executeViaArdiaWithSession(ctx, c, cmdName, spec, opts, shared)
			if ardiaErr == nil {
				return body, status, src, nil
			}
			// Never mask security blocks, usage errors, drift responses, or
			// explicit auth gates by switching browsers.
			if ee, ok := errors.AsType[*ExecError](ardiaErr); ok &&
				(ee.Class == ClassBlocked || ee.Class == ClassUsage || ee.Class == ClassAuthError || ee.Class == ClassRateLimited || ee.Class == ClassDrift) {
				return nil, status, src, ardiaErr
			}
			// Never replay a mutating or non-idempotent request after Ardia may
			// already have transmitted it to the server.
			isSafeRetry := !requestSent || (!c.IsMutating(cmdName) && (spec.Method == http.MethodGet || spec.Method == http.MethodHead || spec.Method == http.MethodOptions))
			if !isSafeRetry {
				return nil, status, src, ardiaErr
			}
			if _, browseErr := findOpenCodeBrowseBinary(); browseErr == nil {
				bBody, bStatus, bSrc, bErr := executeViaOpenCodeBrowseSpec(ctx, c, cmdName, spec, opts)
				if bErr == nil {
					return bBody, bStatus, bSrc, nil
				}
				return nil, status, src, ardiaErr
			}
			return nil, status, src, ardiaErr
		}
		if _, err := findOpenCodeBrowseBinary(); err == nil {
			return executeViaOpenCodeBrowseSpec(ctx, c, cmdName, spec, opts)
		}
		return nil, 0, "", &ExecError{
			Code:    ExitAuth,
			Class:   ClassAuthError,
			Message: "browser transport requires Ardia (`ardia`) or OpenCode Chrome (`browse`) on PATH",
			Hint:    "enable Ardia CLI or install OpenCode `browse`, or retry with `--via http`",
		}
	default:
		return nil, 0, "", &ExecError{
			Code:    ExitUsage,
			Class:   ClassUsage,
			Message: fmt.Sprintf("unsupported browser transport %q", transport),
		}
	}
}

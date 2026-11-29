package cartridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const defaultBrowseExecTimeout = 30 * time.Second

// jsHostAllowedHelper mirrors Cartridge.HostAllowed in JavaScript so page.route,
// post-navigation checks, and manual fetch redirect verification enforce the
// exact same host allowlist semantics (exact host, ".example.com", "*.example.com").
// Uses pure string/regex URL parsing because OpenCode browse's relay sandbox
// does not expose the WHATWG URL constructor globally.
const jsHostAllowedHelper = `const parseHTTPURLParts = (raw) => {
  const m = String(raw || "").trim().match(/^([a-zA-Z][a-zA-Z0-9+.-]*):\/\/(?:[^\/@]+@)?(\[[^\]]+\]|[^\/:?#]+)/);
  if (!m) return { protocol: "", hostname: "" };
  return { protocol: m[1].toLowerCase() + ":", hostname: m[2].toLowerCase() };
};
const isHostAllowed = (host, allowed) => {
  const h = String(host || "").toLowerCase().trim();
  if (!h || !Array.isArray(allowed) || allowed.length === 0) return false;
  for (const raw of allowed) {
    const a = String(raw || "").toLowerCase().trim();
    if (!a) continue;
    if (a.startsWith(".")) {
      const apex = a.slice(1);
      if (apex && (h === apex || h.endsWith(a))) return true;
      continue;
    }
    if (a.startsWith("*.")) {
      const apex = a.slice(2);
      if (apex && (h === apex || h.endsWith("." + apex))) return true;
      continue;
    }
    if (h === a) return true;
  }
  return false;
};`

// executeViaOpenCodeBrowseSpec runs a pre-rendered httpRequestSpec inside the
// user's real Google Chrome session via OpenCode `browse execute` and returns
// the raw response body bytes so v2 parsers (JSON, RSS, HTML, RSC) run uniformly.
func executeViaOpenCodeBrowseSpec(ctx context.Context, c *Cartridge, cmdName string, spec *httpRequestSpec, opts RunOptions) ([]byte, int, string, error) {
	if err := validateBrowserAuthStrategy(c, cmdName); err != nil {
		return nil, 0, "", err
	}

	const authSource = "opencode-browse"
	if opts.DryRun {
		return nil, 0, authSource, nil
	}

	browseBin, err := findOpenCodeBrowseBinary()
	if err != nil {
		return nil, 0, "", &ExecError{Code: ExitAuth, Class: ClassAuthError, Message: err.Error()}
	}

	tmpDir, err := createPrivateBrowseTempDir()
	if err != nil {
		return nil, 0, authSource, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	bodyFilePath := filepath.Join(tmpDir, "body.txt")

	useDocumentDOM := spec.Method == "GET" && (spec.Parser == ParserHTML || spec.Parser == ParserRSC) && spec.NavURL == spec.TargetURL.String()
	bufKey := fmt.Sprintf("__pp_fetch_%d", time.Now().UnixNano())
	reqDesc := map[string]any{
		"origin":        spec.Origin,
		"nav_url":       spec.NavURL,
		"url":           spec.TargetURL.String(),
		"method":        spec.Method,
		"headers":       spec.Headers,
		"body":          spec.Body,
		"allowed_hosts": c.Trust.AllowedHosts,
		"body_file":     bodyFilePath,
		"buf_key":       bufKey,
		"use_dom":       useDocumentDOM,
	}
	reqJSON, err := json.Marshal(reqDesc)
	if err != nil {
		return nil, 0, "", err
	}

	// Build a safe JS body passing the JSON descriptor as a literal parsed JSON
	// string (escaped by json.Marshal, never interpolated into JS code).
	// Enforce trust.allowed_hosts via tab allowedOrigins (Chrome extension level),
	// post-navigation host verification, and manual fetch redirect verification.
	// Chunk responses >48KB across page.evaluate and spill to Go's private 0700
	// body_file so browse's 100KB bridge and stdout caps never truncate JSON.
	escapedJSON, err := json.Marshal(string(reqJSON))
	if err != nil {
		return nil, 0, "", err
	}
	jsCode := fmt.Sprintf(`const req = JSON.parse(%s);
%s
await page.goto(req.nav_url || req.origin, { waitUntil: "domcontentloaded", timeout: 15000 });
const landed = parseHTTPURLParts(page.url());
if (!isHostAllowed(landed.hostname, req.allowed_hosts)) {
  return { blocked: "redirect to disallowed host " + landed.hostname + " blocked by trust.allowed_hosts" };
}
const CHUNK = 48000;
const result = await page.evaluate(async (r) => {
  %s
  if (r.use_dom) {
    const text = document.documentElement.outerHTML;
    if (text.length > 48000 && r.buf_key) {
      globalThis[r.buf_key] = text;
      return { status: 200, total: text.length, chunk: text.slice(0, 48000), final_url: location.href };
    }
    return { status: 200, text, final_url: location.href };
  }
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
    if (text.length > 48000 && r.buf_key) {
      globalThis[r.buf_key] = text;
      return { status: resp.status, total: text.length, chunk: text.slice(0, 48000) };
    }
    return { status: resp.status, text };
  }
  return { blocked: "stopped after 5 redirects" };
}, req);
if (result && !result.blocked && typeof result.total === "number" && result.total > 48000) {
  let fullText = result.chunk || "";
  try {
    for (let off = fullText.length; off < result.total; off += CHUNK) {
      const part = await page.evaluate((a) => {
        const s = globalThis[a.k] || "";
        return s.slice(a.o, a.o + a.n);
      }, { k: req.buf_key, o: off, n: CHUNK });
      fullText += part || "";
    }
  } finally {
    await page.evaluate((k) => { delete globalThis[k]; }, req.buf_key).catch(() => {});
  }
  await files.write(req.body_file, fullText);
  return { status: result.status, body_file: true };
}
return result;`, string(escapedJSON), jsHostAllowedHelper, jsHostAllowedHelper)

	runCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, defaultBrowseExecTimeout)
		defer cancel()
	}

	tabLabel := fmt.Sprintf("pp-exec-%d", time.Now().UnixNano())
	newTabArgs, err := json.Marshal(map[string]any{
		"action":         "new",
		"id":             tabLabel,
		"allowedOrigins": browseAllowedOrigins(c.Trust.AllowedHosts),
	})
	if err != nil {
		return nil, 0, authSource, err
	}
	openProc := exec.CommandContext(runCtx, browseBin, "tabs", "--json", string(newTabArgs))
	if openOut, err := openProc.CombinedOutput(); err != nil {
		errDetail := truncate(strings.TrimSpace(string(openOut)), 220)
		return nil, 0, authSource, &ExecError{
			Code:    ExitAPI,
			Class:   ClassError,
			Message: fmt.Sprintf("OpenCode browse failed to open background tab: %v (%s)", err, errDetail),
			Hint:    "ensure Google Chrome is running and paired with OpenCode browse (`browse status` / `browse install`), or run via Ardia without --via browse",
		}
	}
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		closeArgs, _ := json.Marshal(map[string]any{"action": "close", "tab": tabLabel})
		_ = exec.CommandContext(cleanCtx, browseBin, "tabs", "--json", string(closeArgs)).Run()
	}()

	execArgs, err := json.Marshal(map[string]any{
		"tab":  tabLabel,
		"code": jsCode,
	})
	if err != nil {
		return nil, 0, authSource, err
	}
	proc := exec.CommandContext(runCtx, browseBin, "execute", "--json", string(execArgs))
	var stdout, stderr bytes.Buffer
	proc.Stdout = &stdout
	proc.Stderr = &stderr
	if err := proc.Run(); err != nil {
		errDetail := strings.TrimSpace(stderr.String())
		if errDetail == "" {
			errDetail = strings.TrimSpace(stdout.String())
		}
		return nil, 0, authSource, &ExecError{
			Code:    ExitAPI,
			Class:   ClassError,
			Message: fmt.Sprintf("OpenCode browse execute failed: %v (%s)", err, truncate(errDetail, 260)),
			Hint:    "ensure Google Chrome is running and paired with OpenCode browse (`browse status` / `browse install`), or run via Ardia without --via browse",
		}
	}

	status, bodyText, usedBodyFile, blockedMsg, err := parseBrowseExecuteFetchResult(stdout.Bytes())
	if err != nil {
		return nil, 0, authSource, &ExecError{
			Code:    ExitAPI,
			Class:   ClassError,
			Message: err.Error(),
		}
	}
	if blockedMsg != "" {
		return nil, 0, authSource, &ExecError{
			Code:    ExitUsage,
			Class:   ClassBlocked,
			Message: blockedMsg,
		}
	}
	if usedBodyFile {
		rawFile, rErr := readBoundedRegularFile(bodyFilePath, 16<<20)
		if rErr != nil {
			return nil, 0, authSource, &ExecError{
				Code:    ExitAPI,
				Class:   ClassError,
				Message: fmt.Sprintf("reading spilled browse response body: %v", rErr),
			}
		}
		bodyText = string(rawFile)
	}

	if err := classifyBrowserHTTPStatus(c, cmdName, spec, status, bodyText, authSource, "browse navigate "+spec.Origin); err != nil {
		return nil, status, authSource, err
	}
	return []byte(bodyText), status, authSource, nil
}

// parseBrowseExecuteFetchResult extracts {status, text, body_file} or {blocked}
// from OpenCode browse's stdout (which may prefix metadata lines like `tab: <id>`
// before the JSON return value, or wrap it under `result`/`value`).
func parseBrowseExecuteFetchResult(raw []byte) (int, string, bool, string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return 0, "", false, "", errors.New("OpenCode browse execute returned empty output")
	}
	// Locate the first JSON object in stdout (skipping any `tab: ...` header line).
	start := strings.IndexByte(trimmed, '{')
	if start < 0 {
		return 0, "", false, "", fmt.Errorf("unexpected browse execute output (no JSON object): %s", truncate(trimmed, 200))
	}
	dec := json.NewDecoder(strings.NewReader(trimmed[start:]))
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return 0, "", false, "", fmt.Errorf("parsing browse execute JSON: %w", err)
	}
	if nested, ok := doc["result"].(map[string]any); ok {
		doc = nested
	} else if nested, ok := doc["value"].(map[string]any); ok {
		doc = nested
	}
	if blocked, ok := doc["blocked"].(string); ok && strings.TrimSpace(blocked) != "" {
		return 0, "", false, strings.TrimSpace(blocked), nil
	}
	statusFloat, ok := doc["status"].(float64)
	if !ok {
		return 0, "", false, "", fmt.Errorf("browse execute response missing HTTP status field")
	}
	usedBodyFile := false
	switch v := doc["body_file"].(type) {
	case bool:
		usedBodyFile = v
	case string:
		usedBodyFile = strings.TrimSpace(v) != ""
	}
	text, _ := doc["text"].(string)
	return int(statusFloat), text, usedBodyFile, "", nil
}

// createPrivateBrowseTempDir creates a 0700 temp directory inside /tmp (on
// Unix, resolved via EvalSymlinks to /private/tmp on macOS) so OpenCode browse's
// `files.write` accepts it as a private subdirectory within its allowed roots.
func createPrivateBrowseTempDir() (string, error) {
	base := ""
	if runtime.GOOS != "windows" {
		if info, err := os.Stat("/tmp"); err == nil && info.IsDir() {
			base = "/tmp"
		}
	}
	dir, err := os.MkdirTemp(base, "pp-browse-*")
	if err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return resolved, nil
	}
	return dir, nil
}

func readBoundedRegularFile(path string, maxBytes int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("expected regular file at %s", path)
	}
	if info.Size() > maxBytes {
		return nil, fmt.Errorf("browse response body (%d bytes) exceeds %d-byte limit", info.Size(), maxBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("browse response body exceeds %d-byte limit", maxBytes)
	}
	return data, nil
}

func findOpenCodeBrowseBinary() (string, error) {
	if override := strings.TrimSpace(os.Getenv("PP_BROWSE_BIN")); override != "" {
		return override, nil
	}
	if p, err := exec.LookPath("browse"); err == nil {
		return p, nil
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidate := filepath.Join(home, ".local", "bin", "browse")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, nil
		}
	}
	return "", errors.New("OpenCode `browse` CLI not found on PATH")
}

// browseAllowedOrigins converts Cartridge trust.allowed_hosts patterns into the
// host/wildcard list expected by OpenCode `browse tabs --allowedOrigins`.
func browseAllowedOrigins(allowed []string) []string {
	seen := make(map[string]bool, len(allowed)*2)
	out := make([]string, 0, len(allowed)*2)
	add := func(v string) {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for _, raw := range allowed {
		a := strings.ToLower(strings.TrimSpace(raw))
		if a == "" {
			continue
		}
		if apex, ok := strings.CutPrefix(a, "."); ok && apex != "" {
			add(apex)
			add("*." + apex)
			continue
		}
		if apex, ok := strings.CutPrefix(a, "*."); ok && apex != "" {
			add(apex)
			add("*." + apex)
			continue
		}
		add(a)
	}
	return out
}

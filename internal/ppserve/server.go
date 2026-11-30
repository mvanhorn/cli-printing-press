package ppserve

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mvanhorn/cli-printing-press/v4/internal/cartridge"
	"github.com/mvanhorn/cli-printing-press/v4/internal/compiler"
	"github.com/mvanhorn/cli-printing-press/v4/internal/heal"
	"github.com/mvanhorn/cli-printing-press/v4/internal/registry"
	"github.com/mvanhorn/cli-printing-press/v4/internal/version"
)

const (
	DefaultPort         = 19989
	maxRequestBodyBytes = 2 << 20 // 2 MiB
)

// Server exposes Printing Press's Cartridge engine over localhost HTTP or a
// local Unix domain socket so browser extensions, desktop apps, and agent
// frameworks can embed `pp` without spawning subprocesses per call.
type Server struct {
	Registry   *registry.Client
	Journal    *cartridge.Journal
	HTTPClient *http.Client
	AutoHeal   cartridge.AutoHealFunc
	// AuthToken is the required client bearer token for all mutating/exec/read
	// endpoints (all /v1/* routes except /v1/health). ListenAndServe generates a
	// fresh 256-bit random token automatically when left empty.
	AuthToken string
}

// GenerateAuthToken returns a cryptographically random 256-bit hex token.
func GenerateAuthToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generating server auth token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// Handler returns the configured http.Handler for the `/v1/*` API surface,
// enforcing CORS preflight handling for trusted localhost/extension origins,
// Bearer token auth, and JSON Content-Type validation.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", s.handleHealth)
	mux.HandleFunc("GET /v1/cartridges", s.requireClientAuth(false, s.handleListCartridges))
	mux.HandleFunc("POST /v1/match", s.requireClientAuth(true, s.handleMatch))
	mux.HandleFunc("POST /v1/exec", s.requireClientAuth(true, s.handleExec))
	mux.HandleFunc("POST /v1/compile", s.requireClientAuth(true, s.handleCompile))
	mux.HandleFunc("POST /v1/heal", s.requireClientAuth(true, s.handleHeal))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin != "" {
			if !isTrustedOrigin(origin) {
				writeError(w, http.StatusForbidden, cartridge.ClassBlocked, fmt.Sprintf("untrusted Origin %q rejected", origin))
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-PP-Token")
			w.Header().Set("Access-Control-Max-Age", "300")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) requireClientAuth(requireJSON bool, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
			if !isTrustedOrigin(origin) {
				writeError(w, http.StatusForbidden, cartridge.ClassBlocked, fmt.Sprintf("untrusted Origin %q rejected", origin))
				return
			}
		}
		if strings.TrimSpace(s.AuthToken) == "" {
			writeError(w, http.StatusUnauthorized, cartridge.ClassAuthError, "server auth token not configured")
			return
		}
		provided := extractClientToken(r)
		if len(provided) == 0 || subtle.ConstantTimeCompare([]byte(provided), []byte(s.AuthToken)) != 1 {
			writeError(w, http.StatusUnauthorized, cartridge.ClassAuthError, "missing or invalid Authorization Bearer token")
			return
		}
		if requireJSON {
			ct := strings.TrimSpace(r.Header.Get("Content-Type"))
			mediaType, _, err := mime.ParseMediaType(ct)
			if err != nil || !strings.EqualFold(mediaType, "application/json") {
				writeError(w, http.StatusUnsupportedMediaType, cartridge.ClassUsage, "Content-Type must be application/json")
				return
			}
		}
		next(w, r)
	}
}

func extractClientToken(r *http.Request) string {
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); auth != "" {
		if after, ok := strings.CutPrefix(auth, "Bearer "); ok {
			return strings.TrimSpace(after)
		}
		if after, ok := strings.CutPrefix(auth, "bearer "); ok {
			return strings.TrimSpace(after)
		}
	}
	return strings.TrimSpace(r.Header.Get("X-PP-Token"))
}

func isTrustedOrigin(rawOrigin string) bool {
	u, err := url.Parse(rawOrigin)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "chrome-extension", "moz-extension", "safari-web-extension", "ardia-extension":
		return u.Host != ""
	case "http", "https":
		return isLoopbackHost(u.Hostname())
	default:
		return false
	}
}

// EnsureAuthToken ensures s.AuthToken is populated (generating one if empty)
// and returns it so callers (such as `pp serve`) can display it to local clients.
func (s *Server) EnsureAuthToken() (string, error) {
	if strings.TrimSpace(s.AuthToken) != "" {
		return s.AuthToken, nil
	}
	tok, err := GenerateAuthToken()
	if err != nil {
		return "", err
	}
	s.AuthToken = tok
	return tok, nil
}

// ListenAndServe starts the local HTTP server on either socketPath (Unix socket,
// 0600 permissions) or loopback TCP host:port, shutting down cleanly on ctx cancel.
func (s *Server) ListenAndServe(ctx context.Context, host string, port int, socketPath string, allowRemote bool) error {
	if _, err := s.EnsureAuthToken(); err != nil {
		return err
	}

	var (
		ln  net.Listener
		err error
	)
	if strings.TrimSpace(socketPath) != "" {
		cleanSock := filepath.Clean(socketPath)
		if err := os.MkdirAll(filepath.Dir(cleanSock), 0o700); err != nil {
			return fmt.Errorf("creating socket parent dir: %w", err)
		}
		if err := prepareUnixSocketPath(cleanSock); err != nil {
			return err
		}
		ln, err = net.Listen("unix", cleanSock)
		if err != nil {
			return fmt.Errorf("listening on unix socket %s: %w", cleanSock, err)
		}
		if chmodErr := os.Chmod(cleanSock, 0o600); chmodErr != nil {
			_ = ln.Close()
			return fmt.Errorf("securing unix socket %s: %w", cleanSock, chmodErr)
		}
		defer func() { _ = os.Remove(cleanSock) }()
	} else {
		bindHost := strings.TrimSpace(host)
		if bindHost == "" {
			bindHost = "127.0.0.1"
		}
		if !allowRemote && !isLoopbackHost(bindHost) {
			return fmt.Errorf("refusing to bind pp serve to non-loopback host %q without --allow-remote", bindHost)
		}
		if port <= 0 {
			port = DefaultPort
		}
		ln, err = net.Listen("tcp", net.JoinHostPort(bindHost, strconv.Itoa(port)))
		if err != nil {
			return fmt.Errorf("listening on %s:%d: %w", bindHost, port, err)
		}
	}

	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
		return nil
	case err := <-errCh:
		return err
	}
}

// prepareUnixSocketPath refuses to overwrite existing regular files or active
// listening sockets; it removes an existing path only after verifying it is a
// stale Unix socket with no live listener.
func prepareUnixSocketPath(cleanSock string) error {
	info, err := os.Lstat(cleanSock)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("inspecting socket path %s: %w", cleanSock, err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("refusing to overwrite existing non-socket path %s", cleanSock)
	}
	conn, dialErr := net.DialTimeout("unix", cleanSock, 500*time.Millisecond)
	if dialErr == nil {
		_ = conn.Close()
		return fmt.Errorf("unix socket %s is already active", cleanSock)
	}
	if rmErr := os.Remove(cleanSock); rmErr != nil {
		return fmt.Errorf("removing stale unix socket %s: %w", cleanSock, rmErr)
	}
	return nil
}

func isLoopbackHost(host string) bool {
	lower := strings.ToLower(strings.TrimSpace(host))
	if lower == "localhost" {
		return true
	}
	ip := net.ParseIP(lower)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	builtins, _ := cartridge.Builtins()
	installed, _ := cartridge.Installed()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"version":         version.Version,
		"builtin_count":   len(builtins),
		"installed_count": len(installed),
	})
}

func (s *Server) handleListCartridges(w http.ResponseWriter, _ *http.Request) {
	installed, _ := cartridge.Installed()
	builtins, _ := cartridge.Builtins()
	seen := make(map[string]bool)
	type summary struct {
		Name        string                  `json:"name"`
		Schema      string                  `json:"schema"`
		Version     string                  `json:"version"`
		Description string                  `json:"description"`
		Transport   cartridge.TransportMode `json:"transport,omitempty"`
		Commands    []string                `json:"commands"`
		Source      string                  `json:"source"`
		SHA256      string                  `json:"sha256"`
	}
	var out []summary
	add := func(c *cartridge.Cartridge) {
		if c == nil || seen[c.Name] {
			return
		}
		seen[c.Name] = true
		cmds := make([]string, 0, len(c.Commands))
		for k := range c.Commands {
			cmds = append(cmds, k)
		}
		sort.Strings(cmds)
		out = append(out, summary{
			Name:        c.Name,
			Schema:      c.Schema,
			Version:     c.Version,
			Description: c.Description,
			Transport:   c.Transport,
			Commands:    cmds,
			Source:      c.Source,
			SHA256:      c.SHA256,
		})
	}
	for _, c := range installed {
		add(c)
	}
	for _, c := range builtins {
		add(c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, map[string]any{"cartridges": out})
}

func (s *Server) handleMatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Target string `json:"target"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, cartridge.ClassUsage, err.Error())
		return
	}
	if strings.TrimSpace(req.Target) == "" {
		writeError(w, http.StatusBadRequest, cartridge.ClassUsage, "target is required")
		return
	}
	reg := s.Registry
	if reg == nil {
		var err error
		reg, err = registry.NewClient()
		if err != nil {
			writeError(w, http.StatusInternalServerError, cartridge.ClassError, err.Error())
			return
		}
	}
	dec, err := reg.Route(r.Context(), req.Target)
	if err != nil {
		writeError(w, http.StatusBadRequest, cartridge.ClassUsage, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, dec)
}

func (s *Server) handleExec(w http.ResponseWriter, r *http.Request) {
	var req struct {
		App             string            `json:"app"`
		Command         string            `json:"command"`
		Params          map[string]string `json:"params"`
		Compact         *bool             `json:"compact"`
		SelectFields    []string          `json:"select_fields"`
		Limit           int               `json:"limit"`
		DryRun          bool              `json:"dry_run"`
		ConfirmMutation bool              `json:"confirm_mutation"`
		Transport       string            `json:"transport"`
		NoAutoHeal      bool              `json:"no_auto_heal"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, cartridge.ClassUsage, err.Error())
		return
	}
	if strings.TrimSpace(req.App) == "" || strings.TrimSpace(req.Command) == "" {
		writeError(w, http.StatusBadRequest, cartridge.ClassUsage, "app and command are required")
		return
	}
	transport := cartridge.TransportMode(strings.ToLower(strings.TrimSpace(req.Transport)))
	if !cartridge.IsValidTransport(transport) {
		writeError(w, http.StatusBadRequest, cartridge.ClassUsage, fmt.Sprintf("invalid transport %q", req.Transport))
		return
	}
	c, err := cartridge.Resolve(req.App)
	if err != nil {
		writeError(w, http.StatusNotFound, cartridge.ClassUsage, err.Error())
		return
	}
	compact := true
	if req.Compact != nil {
		compact = *req.Compact
	}
	var autoHealFn cartridge.AutoHealFunc
	if !req.NoAutoHeal {
		if s.AutoHeal != nil {
			autoHealFn = s.AutoHeal
		} else {
			autoHealFn = heal.NewAutoHealCallback("auto")
		}
	}

	res, err := cartridge.Execute(r.Context(), c, req.Command, cartridge.RunOptions{
		Params:       req.Params,
		Compact:      compact,
		SelectFields: req.SelectFields,
		Limit:        req.Limit,
		DryRun:       req.DryRun,
		ConfirmWrite: req.ConfirmMutation,
		ViaTransport: transport,
		NoAutoHeal:   req.NoAutoHeal,
		AutoHeal:     autoHealFn,
		HTTPClient:   s.HTTPClient,
		Journal:      s.Journal,
	})
	if err != nil {
		if ee, ok := errors.AsType[*cartridge.ExecError](err); ok {
			status := execErrorHTTPStatus(ee)
			writeJSON(w, status, map[string]any{"error": ee})
			return
		}
		writeError(w, http.StatusBadGateway, cartridge.ClassError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCompile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Trace   *compiler.PassiveTrace `json:"trace"`
		Name    string                 `json:"name"`
		Install bool                   `json:"install"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, cartridge.ClassUsage, err.Error())
		return
	}
	if req.Trace == nil {
		writeError(w, http.StatusBadRequest, cartridge.ClassUsage, "trace object is required")
		return
	}
	res, err := compiler.CompileFromTrace(req.Trace, req.Name, "pp-serve:compile")
	if err != nil {
		writeError(w, http.StatusBadRequest, cartridge.ClassUsage, err.Error())
		return
	}
	installedPath := ""
	if req.Install {
		_, installedPath, err = cartridge.InstallBytes(res.YAMLBytes, res.Source)
		if err != nil {
			writeError(w, http.StatusInternalServerError, cartridge.ClassError, err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name":           res.Cartridge.Name,
		"schema":         res.Cartridge.Schema,
		"commands":       res.CommandCount,
		"allowed_hosts":  res.AllowedHosts,
		"sha256":         res.Cartridge.SHA256,
		"installed_path": installedPath,
		"yaml":           string(res.YAMLBytes),
	})
}

func (s *Server) handleHeal(w http.ResponseWriter, r *http.Request) {
	var req struct {
		App     string `json:"app"`
		Command string `json:"command"`
		Backend string `json:"backend"`
		Apply   bool   `json:"apply"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, cartridge.ClassUsage, err.Error())
		return
	}
	if strings.TrimSpace(req.App) == "" || strings.TrimSpace(req.Command) == "" {
		writeError(w, http.StatusBadRequest, cartridge.ClassUsage, "app and command are required")
		return
	}
	c, err := cartridge.Resolve(req.App)
	if err != nil {
		writeError(w, http.StatusNotFound, cartridge.ClassUsage, err.Error())
		return
	}
	if !req.Apply {
		diag, dErr := heal.Diagnose(r.Context(), c, req.Command, s.Journal, cartridge.RunOptions{
			HTTPClient: s.HTTPClient,
			Journal:    s.Journal,
		})
		if dErr != nil {
			writeError(w, http.StatusBadRequest, cartridge.ClassUsage, dErr.Error())
			return
		}
		writeJSON(w, http.StatusOK, diag)
		return
	}
	updated, patchRes, hErr := heal.AutoHeal(r.Context(), c, req.Command, req.Backend)
	if hErr != nil {
		writeError(w, http.StatusBadGateway, cartridge.ClassDrift, hErr.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"cartridge": updated.Name,
		"sha256":    updated.SHA256,
		"patch":     patchRes,
	})
}

func execErrorHTTPStatus(ee *cartridge.ExecError) int {
	switch ee.Class {
	case cartridge.ClassUsage:
		return http.StatusBadRequest
	case cartridge.ClassBlocked:
		return http.StatusForbidden
	case cartridge.ClassAuthError:
		return http.StatusUnauthorized
	case cartridge.ClassRateLimited:
		return http.StatusTooManyRequests
	default:
		if ee.HTTPStatus >= 400 && ee.HTTPStatus < 600 {
			return ee.HTTPStatus
		}
		return http.StatusBadGateway
	}
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	dec := json.NewDecoder(io.LimitReader(r.Body, maxRequestBodyBytes))
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, class cartridge.ErrorClass, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"class":   class,
			"message": message,
		},
	})
}

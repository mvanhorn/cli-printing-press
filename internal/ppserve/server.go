package ppserve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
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
}

// Handler returns the configured http.Handler for the `/v1/*` API surface.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", s.handleHealth)
	mux.HandleFunc("GET /v1/cartridges", s.handleListCartridges)
	mux.HandleFunc("POST /v1/match", s.handleMatch)
	mux.HandleFunc("POST /v1/exec", s.handleExec)
	mux.HandleFunc("POST /v1/compile", s.handleCompile)
	mux.HandleFunc("POST /v1/heal", s.handleHeal)
	return mux
}

// ListenAndServe starts the local HTTP server on either socketPath (Unix socket,
// 0600 permissions) or loopback TCP host:port, shutting down cleanly on ctx cancel.
func (s *Server) ListenAndServe(ctx context.Context, host string, port int, socketPath string, allowRemote bool) error {
	var (
		ln  net.Listener
		err error
	)
	if strings.TrimSpace(socketPath) != "" {
		cleanSock := filepath.Clean(socketPath)
		if err := os.MkdirAll(filepath.Dir(cleanSock), 0o700); err != nil {
			return fmt.Errorf("creating socket parent dir: %w", err)
		}
		_ = os.Remove(cleanSock)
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
		ln, err = net.Listen("tcp", fmt.Sprintf("%s:%d", bindHost, port))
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
		writeError(w, http.StatusBadRequest, "usage", err.Error())
		return
	}
	if strings.TrimSpace(req.Target) == "" {
		writeError(w, http.StatusBadRequest, "usage", "target is required")
		return
	}
	reg := s.Registry
	if reg == nil {
		var err error
		reg, err = registry.NewClient()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "error", err.Error())
			return
		}
	}
	dec, err := reg.Route(r.Context(), req.Target)
	if err != nil {
		writeError(w, http.StatusBadRequest, "usage", err.Error())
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
		writeError(w, http.StatusBadRequest, "usage", err.Error())
		return
	}
	if strings.TrimSpace(req.App) == "" || strings.TrimSpace(req.Command) == "" {
		writeError(w, http.StatusBadRequest, "usage", "app and command are required")
		return
	}
	transport := cartridge.TransportMode(strings.ToLower(strings.TrimSpace(req.Transport)))
	if !cartridge.IsValidTransport(transport) {
		writeError(w, http.StatusBadRequest, "usage", fmt.Sprintf("invalid transport %q", req.Transport))
		return
	}
	c, err := cartridge.Resolve(req.App)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", err.Error())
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
		writeError(w, http.StatusBadGateway, "error", err.Error())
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
		writeError(w, http.StatusBadRequest, "usage", err.Error())
		return
	}
	if req.Trace == nil {
		writeError(w, http.StatusBadRequest, "usage", "trace object is required")
		return
	}
	res, err := compiler.CompileFromTrace(req.Trace, req.Name, "pp-serve:compile")
	if err != nil {
		writeError(w, http.StatusBadRequest, "usage", err.Error())
		return
	}
	installedPath := ""
	if req.Install {
		_, installedPath, err = cartridge.InstallBytes(res.YAMLBytes, res.Source)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "error", err.Error())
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
		writeError(w, http.StatusBadRequest, "usage", err.Error())
		return
	}
	if strings.TrimSpace(req.App) == "" || strings.TrimSpace(req.Command) == "" {
		writeError(w, http.StatusBadRequest, "usage", "app and command are required")
		return
	}
	c, err := cartridge.Resolve(req.App)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	if !req.Apply {
		diag, dErr := heal.Diagnose(r.Context(), c, req.Command, s.Journal, cartridge.RunOptions{
			HTTPClient: s.HTTPClient,
			Journal:    s.Journal,
		})
		if dErr != nil {
			writeError(w, http.StatusBadRequest, "usage", dErr.Error())
			return
		}
		writeJSON(w, http.StatusOK, diag)
		return
	}
	updated, patchRes, hErr := heal.AutoHeal(r.Context(), c, req.Command, req.Backend)
	if hErr != nil {
		writeError(w, http.StatusBadGateway, "heal_failed", hErr.Error())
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

func writeError(w http.ResponseWriter, status int, class, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"class":   class,
			"message": message,
		},
	})
}

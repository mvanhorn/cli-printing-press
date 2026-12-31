package generator

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/require"
)

func TestBinaryResponseHonorsDeliverAndDryRun(t *testing.T) {
	payload := []byte("%PDF-1.7\nbinary fixture")
	var hookMu sync.Mutex
	var hookBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/hook" && r.Method == http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			hookMu.Lock()
			hookBody = body
			hookMu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/reports/export" && r.Method == http.MethodGet:
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = w.Write(payload)
		case r.URL.Path == "/audio/speech" && r.Method == http.MethodPost:
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write(payload)
		case r.URL.Path == "/certificate" && r.Method == http.MethodGet:
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = w.Write(payload)
		case r.URL.Path == "/items" && r.Method == http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"id":"1"}]`))
		case r.URL.Path == "/lookalike" && r.Method == http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"_pp_binary":true,"encoding":"base64","data":"QUJDRA==","content_type":"application/pdf"}`))
		default:
			http.Error(w, "unexpected request", http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	apiSpec := minimalSpec("binary-deliver")
	apiSpec.BaseURL = server.URL
	apiSpec.Learn.Disabled = true
	apiSpec.Resources = map[string]spec.Resource{
		"reports": {
			Description: "Reports",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:      http.MethodGet,
					Path:        "/reports",
					Description: "List reports",
				},
			},
			SubResources: map[string]spec.Resource{
				"export": {
					Description: "Report export",
					Endpoints: map[string]spec.Endpoint{
						"report-year": {
							Method:         http.MethodGet,
							Path:           "/reports/export",
							Description:    "Download the annual report as a binary file",
							ResponseFormat: spec.ResponseFormatBinary,
						},
					},
				},
			},
		},
		"audio": {
			Description: "Audio",
			Endpoints: map[string]spec.Endpoint{
				"create-speech": {
					Method:         http.MethodPost,
					Path:           "/audio/speech",
					Description:    "Create speech audio",
					ResponseFormat: spec.ResponseFormatBinary,
					Body: []spec.Param{
						{Name: "input", Type: "string", Required: true, Description: "Text"},
					},
				},
				"voices": {
					Method:      http.MethodGet,
					Path:        "/audio/voices",
					Description: "List voices",
				},
			},
		},
		"certificate": {
			Description: "Download a certificate",
			Endpoints: map[string]spec.Endpoint{
				"get": {
					Method:         http.MethodGet,
					Path:           "/certificate",
					Description:    "Download a certificate",
					ResponseFormat: spec.ResponseFormatBinary,
				},
			},
		},
		"items": {
			Description: "JSON items",
			Endpoints: map[string]spec.Endpoint{
				"list": {
					Method:      http.MethodGet,
					Path:        "/items",
					Description: "List items",
				},
			},
		},
		"lookalike": {
			Description: "JSON that resembles a binary envelope",
			Endpoints: map[string]spec.Endpoint{
				"get": {
					Method:      http.MethodGet,
					Path:        "/lookalike",
					Description: "Return JSON with binary-envelope field names",
				},
			},
		},
	}

	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	gen.VisionSet = VisionTemplateSet{Store: true, Sync: true, Search: true, MCP: true}
	require.NoError(t, gen.Generate())
	requireGeneratedCompiles(t, outputDir)

	endpointSrc := readGeneratedFile(t, outputDir, "internal", "cli", "reports_export_report-year.go")
	require.Contains(t, endpointSrc, `handleBinaryResponseDelivery(cmd, flags, data)`)
	require.NotContains(t, endpointSrc, `deliverSinkIsNonStdout`)
	require.Contains(t, endpointSrc, `binary response cannot be rendered as structured output`)
	require.Contains(t, endpointSrc, `return writeBinaryStdout(cmd.OutOrStdout(), data)`)
	require.NotContains(t, endpointSrc, `cmd.OutOrStdout().Write(data)`)

	audioSrc := readGeneratedFile(t, outputDir, "internal", "cli", "audio_create-speech.go")
	require.Contains(t, audioSrc, `handleBinaryResponseDelivery(cmd, flags, data)`)
	require.NotContains(t, audioSrc, `deliverSinkIsNonStdout`)

	promotedSrc := readGeneratedFile(t, outputDir, "internal", "cli", "promoted_certificate.go")
	require.Contains(t, promotedSrc, `handleBinaryResponseDelivery(cmd, flags, data)`)
	require.Contains(t, promotedSrc, `return writeBinaryStdout(cmd.OutOrStdout(), data)`)
	require.NotContains(t, promotedSrc, `cmd.OutOrStdout().Write(data)`)

	deliverSrc := readGeneratedFile(t, outputDir, "internal", "cli", "deliver.go")
	require.Contains(t, deliverSrc, `unwrapBinaryDeliverBody(body)`)
	require.Contains(t, deliverSrc, `client.UnwrapBinaryResponse`)
	require.NotContains(t, deliverSrc, `func deliverSinkIsNonStdout`)
	require.Contains(t, deliverSrc, `func writeBinaryStdout(w io.Writer, data []byte) error`)
	require.NotContains(t, deliverSrc, `if raw, _, ok := unwrapBinaryDeliverBody(body); ok {`)

	clientSrc := readGeneratedFile(t, outputDir, "internal", "client", "client.go")
	require.Contains(t, clientSrc, `func UnwrapBinaryResponse(`)

	helpersSrc := readGeneratedFile(t, outputDir, "internal", "cli", "helpers.go")
	require.Contains(t, helpersSrc, `writeBinaryDeliverReceipt(cmd.OutOrStdout()`)
	require.Contains(t, helpersSrc, `if err := Deliver(flags.deliverSink, raw, flags.compact); err != nil {`)

	binaryPath := filepath.Join(outputDir, naming.CLI(apiSpec.Name))
	runGoCommand(t, outputDir, "build", "-o", binaryPath, "./cmd/"+naming.CLI(apiSpec.Name))

	baseEnv := append(os.Environ(),
		"HOME="+t.TempDir(),
		"MYAPI_TOKEN=test-token",
		strings.ToUpper(strings.ReplaceAll(apiSpec.Name, "-", "_"))+"_BASE_URL="+server.URL,
	)

	t.Run("endpoint-json-refuses-without-deliver", func(t *testing.T) {
		out, err := runGeneratedCLI(t, binaryPath, baseEnv, "reports", "export", "report-year", "--json")
		require.Error(t, err, out)
		require.Contains(t, out, "binary response cannot be rendered as structured output")
		require.Contains(t, out, "--deliver file:")
		requireExitCode(t, err, 2)
	})

	t.Run("endpoint-csv-webhook-still-refuses", func(t *testing.T) {
		out, err := runGeneratedCLI(t, binaryPath, baseEnv, "reports", "export", "report-year", "--csv", "--deliver", "webhook:http://127.0.0.1:1/x")
		require.Error(t, err, out)
		require.Contains(t, out, "binary response cannot be rendered as structured output")
		requireExitCode(t, err, 2)
	})

	t.Run("endpoint-json-deliver-writes-raw-bytes", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "report.pdf")
		out, err := runGeneratedCLI(t, binaryPath, baseEnv, "reports", "export", "report-year", "--json", "--deliver", "file:"+dest)
		require.NoError(t, err, out)
		require.NotContains(t, out, "binary response cannot be rendered as structured output")
		got, readErr := os.ReadFile(dest)
		require.NoError(t, readErr)
		require.Equal(t, payload, got)
		require.NotContains(t, string(got), `_pp_binary`)
		receipt := decodeLastJSONObject(t, out)
		require.Equal(t, true, receipt["delivered"])
		require.Equal(t, "file", receipt["sink"])
		require.Equal(t, dest, receipt["target"])
		require.Equal(t, float64(len(payload)), receipt["bytes"])
	})

	t.Run("endpoint-deliver-without-json-writes-raw-bytes", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "report.pdf")
		out, err := runGeneratedCLI(t, binaryPath, baseEnv, "reports", "export", "report-year", "--deliver", "file:"+dest)
		require.NoError(t, err, out)
		got, readErr := os.ReadFile(dest)
		require.NoError(t, readErr)
		require.Equal(t, payload, got)
	})

	t.Run("endpoint-failed-file-deliver-does-not-claim-success", func(t *testing.T) {
		parent := filepath.Join(t.TempDir(), "not-a-dir")
		require.NoError(t, os.WriteFile(parent, []byte("x"), 0o644))
		dest := filepath.Join(parent, "report.pdf")
		out, err := runGeneratedCLI(t, binaryPath, baseEnv, "reports", "export", "report-year", "--deliver", "file:"+dest)
		require.Error(t, err, out)
		require.NotContains(t, out, `"delivered":true`)
		require.NotContains(t, out, `"delivered": true`)
	})

	t.Run("endpoint-dry-run-json", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "should-not-exist.pdf")
		out, err := runGeneratedCLI(t, binaryPath, baseEnv, "reports", "export", "report-year", "--dry-run", "--json", "--deliver", "file:"+dest)
		require.NoError(t, err, out)
		require.NotContains(t, out, "binary response cannot be rendered as structured output")
		require.Contains(t, out, `"dry_run"`)
		require.Regexp(t, `"action":\s*"get"`, out, "binary GET dry-run JSON must carry the action live dogfood requires")
		_, statErr := os.Stat(dest)
		require.Error(t, statErr)
	})

	t.Run("endpoint-dry-run-select-and-agent-keep-contract", func(t *testing.T) {
		for _, extra := range [][]string{{"--json", "--select", "id"}, {"--agent"}} {
			args := append([]string{"reports", "export", "report-year", "--dry-run"}, extra...)
			out, err := runGeneratedCLI(t, binaryPath, baseEnv, args...)
			require.NoError(t, err, "%v: %s", extra, out)
			var envelope map[string]any
			require.NoError(t, json.Unmarshal([]byte(firstJSONObject(out)), &envelope), "%v: %s", extra, out)
			require.Equal(t, true, envelope["dry_run"], "%v must keep dry_run top-level: %s", extra, out)
			require.Equal(t, "get", envelope["action"], "%v must keep action top-level: %s", extra, out)
		}
	})

	t.Run("endpoint-dry-run-plain-prints", func(t *testing.T) {
		out, err := runGeneratedCLI(t, binaryPath, baseEnv, "reports", "export", "report-year", "--dry-run", "--plain")
		require.NoError(t, err, out)
		require.NotEmpty(t, strings.TrimSpace(out))
		require.Contains(t, out, "dry_run")
	})

	t.Run("post-json-deliver-writes-raw-bytes", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "speech.mp3")
		out, err := runGeneratedCLI(t, binaryPath, baseEnv, "audio", "create-speech", "--input", "hello", "--json", "--deliver", "file:"+dest)
		require.NoError(t, err, out)
		require.NotContains(t, out, "binary response cannot be rendered as structured output")
		got, readErr := os.ReadFile(dest)
		require.NoError(t, readErr)
		require.Equal(t, payload, got)
	})

	t.Run("post-dry-run-json", func(t *testing.T) {
		out, err := runGeneratedCLI(t, binaryPath, baseEnv, "audio", "create-speech", "--input", "hello", "--dry-run", "--json")
		require.NoError(t, err, out)
		require.NotContains(t, out, "binary response cannot be rendered as structured output")
		require.Contains(t, out, `"dry_run"`)
		require.Regexp(t, `"action":\s*"post"`, out, "binary POST dry-run JSON must carry the action live dogfood requires")
	})

	t.Run("promoted-json-deliver-writes-raw-bytes", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "cert.pdf")
		out, err := runGeneratedCLI(t, binaryPath, baseEnv, "certificate", "--json", "--deliver", "file:"+dest)
		require.NoError(t, err, out)
		got, readErr := os.ReadFile(dest)
		require.NoError(t, readErr)
		require.Equal(t, payload, got)
		require.NotContains(t, string(got), `_pp_binary`)
	})

	redirected := map[string][]string{
		"endpoint": {"reports", "export", "report-year"},
		"post":     {"audio", "create-speech", "--input", "hello"},
		"promoted": {"certificate"},
	}
	for name, args := range redirected {
		t.Run(name+"-redirected-stdout-writes-raw-bytes", func(t *testing.T) {
			stdout, err := runGeneratedCLIStdout(t, binaryPath, baseEnv, args...)
			require.NoError(t, err)
			require.Equal(t, payload, stdout)
			require.NotContains(t, string(stdout), `_pp_binary`)
		})
	}

	t.Run("webhook-deliver-keeps-envelope-and-stdout-gets-raw-bytes", func(t *testing.T) {
		hookMu.Lock()
		hookBody = nil
		hookMu.Unlock()
		stdout, err := runGeneratedCLIStdout(t, binaryPath, baseEnv, "reports", "export", "report-year", "--deliver", "webhook:"+server.URL+"/hook")
		require.NoError(t, err)
		require.Equal(t, payload, stdout)
		hookMu.Lock()
		captured := hookBody
		hookMu.Unlock()
		var envelope struct {
			PPBinary bool   `json:"_pp_binary"`
			Encoding string `json:"encoding"`
			Data     string `json:"data"`
		}
		require.NoError(t, json.Unmarshal(captured, &envelope), string(captured))
		require.True(t, envelope.PPBinary)
		require.Equal(t, "base64", envelope.Encoding)
		decoded, decodeErr := base64.StdEncoding.DecodeString(envelope.Data)
		require.NoError(t, decodeErr)
		require.Equal(t, payload, decoded)
	})

	t.Run("json-items-deliver-stays-json", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "items.json")
		out, err := runGeneratedCLI(t, binaryPath, baseEnv, "items", "--json", "--deliver", "file:"+dest)
		require.NoError(t, err, out)
		got, readErr := os.ReadFile(dest)
		require.NoError(t, readErr)
		require.Contains(t, string(got), `"id"`)
		require.NotEqual(t, payload, got)
	})

	t.Run("json-lookalike-envelope-is-not-decoded", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "lookalike.json")
		out, err := runGeneratedCLI(t, binaryPath, baseEnv, "lookalike", "--json", "--deliver", "file:"+dest)
		require.NoError(t, err, out)
		got, readErr := os.ReadFile(dest)
		require.NoError(t, readErr)
		require.Contains(t, string(got), `"_pp_binary"`)
		require.NotEqual(t, []byte("ABCD"), got)
	})
}

func decodeLastJSONObject(t *testing.T, out string) map[string]any {
	t.Helper()
	start := strings.LastIndex(out, "{")
	require.NotEqual(t, -1, start, out)
	var receipt map[string]any
	require.NoError(t, json.Unmarshal([]byte(out[start:]), &receipt), out)
	return receipt
}

// firstJSONObject returns the first JSON object in combined CLI output, which
// can interleave a human-readable request preview from stderr.
func firstJSONObject(out string) string {
	for i := strings.Index(out, "{"); i >= 0; {
		var raw json.RawMessage
		if err := json.NewDecoder(strings.NewReader(out[i:])).Decode(&raw); err == nil {
			return string(raw)
		}
		next := strings.Index(out[i+1:], "{")
		if next < 0 {
			break
		}
		i += next + 1
	}
	return out
}

// runGeneratedCLIStdout captures stdout alone, as a shell `> file` redirect does.
func runGeneratedCLIStdout(t *testing.T, binaryPath string, env []string, args ...string) ([]byte, error) {
	t.Helper()
	cmd := exec.Command(binaryPath, args...)
	cmd.Env = env
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Logf("stderr: %s", stderr.String())
	}
	return out, err
}

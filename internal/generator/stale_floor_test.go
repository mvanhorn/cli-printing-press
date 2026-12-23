package generator

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseGovulncheckFindingsClassifiesStdlibAndModules(t *testing.T) {
	t.Parallel()

	stdlib := parseGovulncheckFindings(stdlibGovulncheckOutput("1.26.11", "1.26.12"))
	require.Len(t, stdlib, 1)
	assert.True(t, stdlib[0].stdlib)
	assert.Equal(t, "1.26.12", stdlib[0].fixedIn)

	mod := parseGovulncheckFindings(thirdPartyGovulncheckOutput())
	require.Len(t, mod, 1)
	assert.False(t, mod[0].stdlib)
	assert.Empty(t, mod[0].fixedIn)

	mixed := parseGovulncheckFindings(stdlibGovulncheckOutput("1.26.11", "1.26.12") + "\n" + thirdPartyGovulncheckOutput())
	require.Len(t, mixed, 2)
	assert.True(t, mixed[0].stdlib)
	assert.False(t, mixed[1].stdlib)
}

func TestStaleStdlibFloorDiagnostic(t *testing.T) {
	t.Parallel()

	floor := librarySafeGoDirective
	next := nextGoPatch(t, floor)
	dir := writeGoMod(t, floor)

	findings := parseGovulncheckFindings(stdlibGovulncheckOutput(floor, next))
	assert.True(t, staleStdlibFloorFindings(findings, floor, floor))
	assert.False(t, staleStdlibFloorFindings(findings, next, next))
	assert.False(t, staleStdlibFloorFindings(parseGovulncheckFindings(thirdPartyGovulncheckOutput()), floor, floor))
	assert.False(t, staleStdlibFloorFindings(parseGovulncheckFindings(stdlibGovulncheckOutput(floor, next)+"\n"+thirdPartyGovulncheckOutput()), floor, floor))
	assert.False(t, staleStdlibFloorFindings(findings, floor, next))

	diag := staleStdlibFloorDiagnostic(dir, stdlibGovulncheckOutput(floor, next))
	assert.Contains(t, diag, "stale Go floor (go "+floor+")")
	assert.Contains(t, diag, "fixed in go "+next)
	assert.Contains(t, diag, "Upgrade the cli-printing-press binary")
	assert.Contains(t, diag, "cli-printing-press validate --dir")
	assert.NotContains(t, diag, "golang.org/x/net")

	assert.Empty(t, staleStdlibFloorDiagnostic(dir, thirdPartyGovulncheckOutput()))
	assert.Empty(t, staleStdlibFloorDiagnostic(dir, stdlibGovulncheckOutput(floor, next)+"\n"+thirdPartyGovulncheckOutput()))
	assert.Empty(t, staleStdlibFloorDiagnostic(dir, "fake govulncheck failure"))
	assert.Empty(t, staleStdlibFloorDiagnostic(dir, stdlibGovulncheckOutput(floor, floor)))
}

func TestStaleStdlibFloorDiagnosticIgnoresCuredGoMod(t *testing.T) {
	t.Parallel()

	floor := librarySafeGoDirective
	next := nextGoPatch(t, floor)
	dir := writeGoMod(t, next)
	assert.Empty(t, staleStdlibFloorDiagnostic(dir, stdlibGovulncheckOutput(floor, next)))
}

func TestGovulncheckFailureTextIncludesCommandOutput(t *testing.T) {
	t.Parallel()

	err := os.ErrInvalid
	got := govulncheckFailureText("Standard library", err)
	assert.Contains(t, got, err.Error())
	assert.Contains(t, got, "Standard library")
}

func stdlibGovulncheckOutput(foundIn, fixedIn string) string {
	return `Vulnerability #1: GO-2026-7049
    Example stdlib issue
  More info: https://pkg.go.dev/vuln/GO-2026-7049
  Standard library
    Found in: crypto/tls@go` + foundIn + `
    Fixed in: crypto/tls@go` + fixedIn + `
    Example traces found:
      #1: example.go:1:2: example.Func calls crypto/tls.Conn.Handshake

Your code is affected by 1 vulnerability from the Go standard library.
`
}

func thirdPartyGovulncheckOutput() string {
	return `Vulnerability #1: GO-2024-1234
    Example module issue
  More info: https://pkg.go.dev/vuln/GO-2024-1234
  Module: golang.org/x/net
    Found in: golang.org/x/net@v0.1.0
    Fixed in: golang.org/x/net@v0.2.0

Your code is affected by 1 vulnerability from modules you require.
`
}

func writeGoMod(t *testing.T, goVersion string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/cli\n\ngo "+goVersion+"\n"), 0o644))
	return dir
}

func nextGoPatch(t *testing.T, version string) string {
	t.Helper()
	parts := strings.Split(version, ".")
	require.Len(t, parts, 3)
	patch, err := strconv.Atoi(parts[2])
	require.NoError(t, err)
	return parts[0] + "." + parts[1] + "." + strconv.Itoa(patch+1)
}

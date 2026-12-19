// Copyright 2026 mvanhorn. Licensed under Apache-2.0. See LICENSE.

package generator

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/semver"

	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
)

// fixedGorillaWebsocket is the first pseudo-version govulncheck accepts for
// GO-2026-6278. v1.5.3 is the newest tag and is still affected.
const fixedGorillaWebsocket = "v1.5.4-0.20240701034025-d67f41855da4"

func TestWebsocketVersionAffected(t *testing.T) {
	t.Parallel()

	cases := []struct {
		version  string
		affected bool
	}{
		{version: "", affected: true},
		{version: "1.5.4", affected: true},
		{version: "v1.4.2", affected: true},
		{version: "v1.5.0", affected: true},
		{version: "v1.5.1", affected: false},
		{version: "v1.5.2", affected: false},
		{version: "v1.5.3", affected: true},
		{version: "v1.5.4-0.20240601000000-aaaaaaaaaaaa", affected: true},
		{version: fixedGorillaWebsocket, affected: false},
		{version: "v1.5.4-0.20240801000000-bbbbbbbbbbbb", affected: false},
		{version: "v1.5.4", affected: false},
	}
	for _, tc := range cases {
		t.Run(tc.version, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.affected, websocketVersionAffected(tc.version))
		})
	}
}

func TestGeneratedCookieAuthWebsocketModuleResolvesFixedVersion(t *testing.T) {
	if testing.Short() {
		t.Skip("resolves the websocket module and compiles the generated CLI")
	}

	apiSpec := minimalSpec("ws-pin-cookie")
	apiSpec.Auth = spec.AuthConfig{
		Type:    "cookie",
		Header:  "Authorization",
		EnvVars: []string{"WS_PIN_TOKEN"},
	}
	outputDir := filepath.Join(t.TempDir(), "ws-pin-cookie-pp-cli")
	require.NoError(t, New(apiSpec, outputDir).Generate())

	goMod := readGeneratedFile(t, outputDir, "go.mod")
	assertFixedWebsocketRequire(t, goMod)
	assert.NotContains(t, goMod, "github.com/gorilla/websocket v1.5.3")

	runRealGo(t, outputDir, "mod", "tidy")
	tidied := readGeneratedFile(t, outputDir, "go.mod")
	assertFixedWebsocketRequire(t, tidied)
	sum := readGeneratedFile(t, outputDir, "go.sum")
	assert.Contains(t, sum, "github.com/gorilla/websocket "+fixedGorillaWebsocket)
	assert.NotContains(t, sum, "github.com/gorilla/websocket v1.5.3")

	listed := strings.TrimSpace(runRealGo(t, outputDir, "list", "-m", "-f", "{{.Version}}", "github.com/gorilla/websocket"))
	assert.Equal(t, fixedGorillaWebsocket, listed)
	assert.False(t, websocketVersionAffected(listed))

	modBefore := readGeneratedFile(t, outputDir, "go.mod")
	sumBefore := readGeneratedFile(t, outputDir, "go.sum")
	runRealGo(t, outputDir, "mod", "tidy")
	assert.Equal(t, modBefore, readGeneratedFile(t, outputDir, "go.mod"))
	assert.Equal(t, sumBefore, readGeneratedFile(t, outputDir, "go.sum"))

	requireGeneratedCompiles(t, outputDir)
}

func assertFixedWebsocketRequire(t *testing.T, goMod string) {
	t.Helper()
	version := goModRequireVersion(goMod, "github.com/gorilla/websocket")
	require.NotEmpty(t, version, "go.mod should require gorilla/websocket:\n%s", goMod)
	require.False(t, websocketVersionAffected(version), "emitted websocket version %s is affected by GO-2026-6278", version)
	require.GreaterOrEqual(t, semver.Compare(version, fixedGorillaWebsocket), 0, "pin must stay at or above %s so MVS cannot select v1.5.3", fixedGorillaWebsocket)
	require.NotContains(t, goMod, "\nreplace ")
}

func assertNoWebsocketRequire(t *testing.T, goMod string) {
	t.Helper()
	require.Empty(t, goModRequireVersion(goMod, "github.com/gorilla/websocket"))
	require.NotContains(t, goMod, "github.com/gorilla/websocket")
}

func websocketVersionAffected(version string) bool {
	if !semver.IsValid(version) {
		return true
	}
	if semver.Compare(version, "v1.5.1") < 0 {
		return true
	}
	if semver.Compare(version, "v1.5.3") >= 0 && semver.Compare(version, fixedGorillaWebsocket) < 0 {
		return true
	}
	return false
}

func goModRequireVersion(goMod, module string) string {
	for line := range strings.SplitSeq(goMod, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}
		if i := strings.Index(line, "//"); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == module {
			return fields[1]
		}
	}
	return ""
}

func runRealGo(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), sandboxHomeEnv(t)...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	return string(out)
}

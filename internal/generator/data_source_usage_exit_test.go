package generator

import (
	"path/filepath"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/mvanhorn/cli-printing-press/v4/internal/platform"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/require"
)

// TestGeneratedDataSourceUsageExit proves a printed CLI, not the template
// text: an unrecognized --data-source (flag or env default) and the same
// shape of --throttle-mode exit 2 with the existing message. Valid values
// still run. A CLI without a store has no --data-source flag. Strategy
// mismatches stay plain errors (exit 1 from PreRun, exit 5 once a command
// classifies them). The no-local-data conflict stays exit 1.
func TestGeneratedDataSourceUsageExit(t *testing.T) {
	storeSpec := minimalSpec("dsusage")
	storeSpec.Auth = spec.AuthConfig{Type: "none"}
	storeSpec.Throttling = spec.ThrottlingConfig{Enabled: true, Shape: spec.ThrottleShapeShopify}
	storeSpec.Resources["notes"] = spec.Resource{
		Description: "Local-only notes",
		Endpoints: map[string]spec.Endpoint{
			"list": {
				Method:             "GET",
				Path:               "/notes",
				Description:        "List notes",
				DataSourceStrategy: spec.DataSourceStrategyLocal,
			},
		},
	}
	storeDir, storeBin := buildPrintedCLI(t, storeSpec, VisionTemplateSet{Store: true, Sync: true, Tail: true})

	storeRoot := readGeneratedFile(t, storeDir, "internal", "cli", "root.go")
	require.Contains(t, storeRoot, `return usageErr(fmt.Errorf("invalid --data-source value %q: must be auto, live, or local", flags.dataSource))`)
	require.Contains(t, storeRoot, `return usageErr(fmt.Errorf("invalid %s value %q: must be auto, live, or local", dataSourceEnvVar, value))`)
	require.Contains(t, storeRoot, `return usageErr(fmt.Errorf("invalid --throttle-mode value %q: must be strict, lenient, or off", flags.throttleMode))`)
	require.Contains(t, storeRoot, `return fmt.Errorf("--data-source auto conflicts with %s=1:`)
	require.Contains(t, storeRoot, `return fmt.Errorf("%s is disabled while %s=1:`)

	dataSourceEnv := naming.EnvPrefix(storeSpec.Name) + "_DATA_SOURCE"
	noLocalEnv := naming.EnvPrefix(storeSpec.Name) + "_NO_LOCAL_DATA"
	invalidFlag := `invalid --data-source value "bogus": must be auto, live, or local`
	invalidEmpty := `invalid --data-source value "": must be auto, live, or local`
	invalidEnv := `invalid ` + dataSourceEnv + ` value "bogus": must be auto, live, or local`
	invalidThrottle := `invalid --throttle-mode value "bogus": must be strict, lenient, or off`

	for _, source := range []string{"auto", "live", "local"} {
		source := source
		t.Run("valid flag "+source, func(t *testing.T) {
			assertPrintedExit(t, storeBin, nil, 0, "", invalidFlag, "version", "--data-source", source)
		})
	}
	t.Run("bogus flag on a command", func(t *testing.T) {
		assertPrintedExit(t, storeBin, nil, 2, invalidFlag, "", "items", "--data-source", "bogus", "--json")
	})
	t.Run("bogus flag on version", func(t *testing.T) {
		assertPrintedExit(t, storeBin, nil, 2, invalidFlag, "", "version", "--data-source", "bogus", "--json")
	})
	t.Run("empty flag", func(t *testing.T) {
		assertPrintedExit(t, storeBin, nil, 2, invalidEmpty, "", "version", "--data-source=")
	})
	t.Run("valid env defaults", func(t *testing.T) {
		for _, source := range []string{"auto", "live", "local"} {
			assertPrintedExit(t, storeBin, []string{dataSourceEnv + "=" + source}, 0, "", "invalid "+dataSourceEnv, "version")
		}
	})
	t.Run("bogus env default", func(t *testing.T) {
		assertPrintedExit(t, storeBin, []string{dataSourceEnv + "=bogus"}, 2, invalidEnv, invalidFlag, "version", "--json")
	})
	t.Run("explicit flag wins over bogus env", func(t *testing.T) {
		assertPrintedExit(t, storeBin, []string{dataSourceEnv + "=bogus"}, 0, "", invalidEnv, "version", "--data-source", "live")
	})
	for _, mode := range []string{"strict", "lenient", "off"} {
		mode := mode
		t.Run("valid throttle "+mode, func(t *testing.T) {
			assertPrintedExit(t, storeBin, nil, 0, "", "invalid --throttle-mode", "version", "--throttle-mode", mode)
		})
	}
	t.Run("bogus throttle", func(t *testing.T) {
		assertPrintedExit(t, storeBin, nil, 2, invalidThrottle, "", "version", "--data-source", "auto", "--throttle-mode", "bogus")
	})
	t.Run("command strategy mismatch stays an API error", func(t *testing.T) {
		// The read command classifies the plain strategy error as an API
		// failure. Wrapping it as a usage error would make this exit 2.
		assertPrintedExit(t, storeBin, nil, 5, `no live equivalent for this command (requested "live")`, `invalid --data-source value`, "notes", "--data-source", "live")
	})
	t.Run("prerun strategy mismatch stays exit 1", func(t *testing.T) {
		assertPrintedExit(t, storeBin, nil, 1, `no local data source for this command (requested "local")`, `invalid --data-source value`, "tail", "--data-source", "local")
	})
	t.Run("valid local strategy is not a usage error", func(t *testing.T) {
		code, out := runExitCodeCLI(t, storeBin, nil, "notes", "--data-source", "local")
		require.NotEqual(t, 2, code, "output:\n%s", out)
		require.NotContains(t, out, `invalid --data-source value`)
	})
	t.Run("no-local-data conflict stays exit 1", func(t *testing.T) {
		assertPrintedExit(t, storeBin, []string{noLocalEnv + "=1"}, 1, "conflicts with "+noLocalEnv, invalidFlag, "version", "--data-source", "auto")
	})
	t.Run("no-local-data writer block stays exit 1", func(t *testing.T) {
		assertPrintedExit(t, storeBin, []string{noLocalEnv + "=1"}, 1, "is disabled while "+noLocalEnv, "", "sync")
	})
	t.Run("bogus flag still usage under no-local-data", func(t *testing.T) {
		assertPrintedExit(t, storeBin, []string{noLocalEnv + "=1"}, 2, invalidFlag, "", "version", "--data-source", "bogus")
	})
	t.Run("missing profile stays exit 1", func(t *testing.T) {
		assertPrintedExit(t, storeBin, nil, 1, "not found", invalidFlag, "version", "--profile", "missing")
	})

	plainSpec := minimalSpec("dsplain")
	plainSpec.Auth = spec.AuthConfig{Type: "none"}
	plainSpec.Learn.Disabled = true
	plainDir, plainBin := buildPrintedCLI(t, plainSpec, VisionTemplateSet{Export: true})
	plainRoot := readGeneratedFile(t, plainDir, "internal", "cli", "root.go")
	require.NotContains(t, plainRoot, "invalid --data-source value")
	require.NotContains(t, plainRoot, "invalid --throttle-mode value")

	t.Run("no-store version", func(t *testing.T) {
		assertPrintedExit(t, plainBin, nil, 0, "", "invalid --data-source", "version")
	})
	t.Run("no-store has no data-source flag", func(t *testing.T) {
		assertPrintedExit(t, plainBin, nil, 2, "unknown flag: --data-source", "invalid --data-source value", "version", "--data-source", "bogus")
	})
	t.Run("no-store ignores data-source env", func(t *testing.T) {
		envName := naming.EnvPrefix(plainSpec.Name) + "_DATA_SOURCE"
		assertPrintedExit(t, plainBin, []string{envName + "=bogus"}, 0, "", "invalid "+envName, "version")
	})
}

func buildPrintedCLI(t *testing.T, apiSpec *spec.APISpec, vision VisionTemplateSet) (string, string) {
	t.Helper()
	outputDir := filepath.Join(t.TempDir(), naming.CLI(apiSpec.Name))
	gen := New(apiSpec, outputDir)
	// The MCP command is always emitted and imports internal/mcp. That
	// package's non-test files exist only when MCP is selected.
	vision.MCP = true
	gen.VisionSet = vision
	require.NoError(t, gen.Generate())
	requireGeneratedCompiles(t, outputDir)

	binName := platform.ExecutablePath(naming.CLI(apiSpec.Name))
	runGoCommand(t, outputDir, "build", "-o", "./"+binName, "./cmd/"+naming.CLI(apiSpec.Name))
	return outputDir, filepath.Join(outputDir, binName)
}

func assertPrintedExit(t *testing.T, bin string, extra []string, want int, wantText, forbidText string, args ...string) {
	t.Helper()
	code, out := runExitCodeCLI(t, bin, extra, args...)
	require.Equal(t, want, code, "args %v\noutput:\n%s", args, out)
	if wantText != "" {
		require.Contains(t, out, wantText, "args %v\noutput:\n%s", args, out)
	}
	if forbidText != "" {
		require.NotContains(t, out, forbidText, "args %v\noutput:\n%s", args, out)
	}
}

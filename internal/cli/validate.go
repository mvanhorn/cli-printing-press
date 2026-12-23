package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mvanhorn/cli-printing-press/v4/internal/generator"
	"github.com/mvanhorn/cli-printing-press/v4/internal/pipeline"
	"github.com/spf13/cobra"
)

var runGeneratedCLIValidation = generator.ValidateGeneratedCLI

func newValidateCmd() *cobra.Command {
	var dir string
	var asJSON bool

	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Re-run generate-time quality gates on an existing CLI",
		Long: `Re-run the generate-time quality gates against an existing generated CLI
directory and refresh validate_gate_failure in .printing-press.json.

A passing run clears validate_gate_failure so scorecard, shipcheck, and
publish stop holding. A failing gate persists that gate name and exits
non-zero.`,
		Example: `  cli-printing-press validate --dir ./generated/example-pp-cli
  cli-printing-press validate --dir ./generated/example-pp-cli --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(dir) == "" {
				return &ExitError{Code: ExitInputError, Err: fmt.Errorf("--dir is required")}
			}
			canonicalDir, err := pipeline.ResolveTargetDir(dir)
			if err != nil {
				return &ExitError{Code: ExitInputError, Err: err}
			}
			info, err := os.Stat(canonicalDir)
			if err != nil {
				if os.IsNotExist(err) {
					return &ExitError{Code: ExitInputError, Err: fmt.Errorf("CLI directory %q does not exist", dir)}
				}
				return &ExitError{Code: ExitInputError, Err: fmt.Errorf("reading CLI directory %q: %w", dir, err)}
			}
			if !info.IsDir() {
				return &ExitError{Code: ExitInputError, Err: fmt.Errorf("CLI directory %q is not a directory", dir)}
			}

			manifest, err := pipeline.ReadCLIManifest(canonicalDir)
			if err != nil {
				if os.IsNotExist(err) {
					return &ExitError{Code: ExitInputError, Err: fmt.Errorf("%s is missing from %s", pipeline.CLIManifestFilename, canonicalDir)}
				}
				return &ExitError{Code: ExitInputError, Err: fmt.Errorf("reading %s: %w", pipeline.CLIManifestFilename, err)}
			}

			cliName, err := generatedCLIName(canonicalDir, manifest)
			if err != nil {
				return &ExitError{Code: ExitInputError, Err: err}
			}

			gateErr := runGeneratedCLIValidation(canonicalDir, cliName)
			gate := ""
			if gateErr != nil {
				gate = recordedValidateGate(gateErr)
			}
			if persistErr := pipeline.PersistValidateGateFailure(canonicalDir, gate); persistErr != nil {
				return &ExitError{Code: ExitGenerationError, Err: fmt.Errorf("updating %s: %w", pipeline.CLIManifestFilename, persistErr)}
			}

			if asJSON {
				payload := map[string]any{
					"dir":    canonicalDir,
					"passed": gateErr == nil,
				}
				if gate != "" {
					payload["validate_gate_failure"] = gate
				}
				if gateErr != nil {
					payload["error"] = gateErr.Error()
				}
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				if encErr := enc.Encode(payload); encErr != nil {
					return encErr
				}
				if gateErr != nil {
					return &ExitError{Code: ExitGenerationError, Err: fmt.Errorf("gate %q failed", gate), Silent: true}
				}
				return nil
			}

			if gateErr != nil {
				return validationExit("validating generated project", gateErr, "")
			}
			fmt.Fprintf(os.Stderr, "Quality gates passed; cleared validate_gate_failure in %s\n", filepath.Join(canonicalDir, pipeline.CLIManifestFilename))
			return nil
		},
	}

	cmd.Flags().StringVar(&dir, "dir", "", "Path to generated CLI directory")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Output as JSON")
	return cmd
}

func generatedCLIName(dir string, manifest pipeline.CLIManifest) (string, error) {
	cliName := pipeline.ReadCLIBinaryName(dir)
	if cliName == "" {
		cliName = strings.TrimSpace(manifest.CLIName)
	}
	if cliName == "" {
		cliName = filepath.Base(dir)
	}
	if cliName == "" || cliName == "." || cliName == ".." || filepath.IsAbs(cliName) || strings.ContainsAny(cliName, `/\\`) {
		return "", fmt.Errorf("could not resolve CLI name from %s", dir)
	}
	cmdDir := filepath.Join(dir, "cmd", cliName)
	if info, err := os.Stat(cmdDir); err != nil || !info.IsDir() {
		return "", fmt.Errorf("generated CLI command directory %s is missing", cmdDir)
	}
	return cliName, nil
}

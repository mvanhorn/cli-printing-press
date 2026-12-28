package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/mvanhorn/cli-printing-press/v4/internal/pipeline/regenmerge"
	"github.com/spf13/cobra"
)

func newRegenMergeCmd() *cobra.Command {
	var (
		freshDir           string
		baseDir            string
		apply              bool
		asJSON             bool
		force              bool
		allowDeclConflicts bool
	)
	cmd := &cobra.Command{
		Use:           "regen-merge <cli-dir>",
		Short:         "Merge a fresh-generated CLI tree into a published library CLI without losing hand-edits",
		SilenceUsage:  true,
		SilenceErrors: true,
		Long: `Classify each Go file under <cli-dir>/internal and <cli-dir>/cmd by
comparing its top-level decl-set against a fresh-generated tree (--fresh).
Apply safe templated overwrites, restore lost AddCommand registrations in
root.go and resource-parents, and merge go.mod while preserving the
published module path.

Files with hand-edited additions (decls present in published but absent
from fresh) are flagged TEMPLATED-WITH-ADDITIONS and left untouched —
the human reviews via 'git diff' and merges by hand.

Default mode is --dry-run (classify and report only). Pass --apply to
write changes via stage-and-swap-with-recovery: changes stage to a
sibling tempdir, then a two-step rename atomically replaces the published
tree. Failure mid-rename surfaces a recovery path so original data is
never lost.

Supported on macOS and Linux. Windows is not supported (rename semantics
differ when files are held by editors). --apply requires a clean git
tree at <cli-dir> by default; --force overrides.

When --base is available (or synthesized), a function changed on both
the published side and the fresh side is line-merged when those edits
do not overlap. An overlapping edit is listed under both_sides and
--apply refuses it. --allow-decl-conflicts continues by keeping the
fresh body for those functions.`,
		Example: `  # Dry-run classification report against a fresh-generated tree:
  cli-printing-press regen-merge ~/library/postman-explore --fresh /tmp/fresh-postman

  # Apply the safe changes:
  cli-printing-press regen-merge ~/library/postman-explore --fresh /tmp/fresh-postman --apply

  # JSON output for piping into other tools:
  cli-printing-press regen-merge ~/library/postman-explore --fresh /tmp/fresh-postman --json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if freshDir == "" {
				return &ExitError{Code: ExitInputError, Err: fmt.Errorf("--fresh is required")}
			}
			cliDir, err := filepath.Abs(args[0])
			if err != nil {
				return &ExitError{Code: ExitInputError, Err: fmt.Errorf("resolving cli dir: %w", err)}
			}
			if err := ensureNotOlderThanCLIManifest(cliDir, "regen-merge"); err != nil {
				return &ExitError{Code: ExitInputError, Err: err}
			}
			freshAbs, err := filepath.Abs(freshDir)
			if err != nil {
				return &ExitError{Code: ExitInputError, Err: fmt.Errorf("resolving fresh dir: %w", err)}
			}

			resolvedBase := baseDir
			if resolvedBase == "" {
				var cleanup func()
				resolvedBase, cleanup = synthesizeForceRegenBase(cliDir, specBytesForRegenBase(cliDir, freshAbs), false)
				if cleanup != nil {
					defer cleanup()
				}
			} else {
				absBase, err := filepath.Abs(resolvedBase)
				if err != nil {
					return &ExitError{Code: ExitInputError, Err: fmt.Errorf("resolving --base: %w", err)}
				}
				resolvedBase = absBase
			}

			opts := regenmerge.Options{Force: force, BaseDir: resolvedBase, AllowDeclConflicts: allowDeclConflicts}
			report, err := regenmerge.Classify(cliDir, freshAbs, opts)
			if err != nil {
				return &ExitError{Code: ExitInputError, Err: err}
			}

			if apply {
				if err := regenmerge.Apply(report, opts); err != nil {
					return &ExitError{Code: ExitPublishError, Err: err}
				}
			}

			if asJSON {
				return printJSONReport(cmd.OutOrStdout(), report)
			}
			return printHumanRegenReport(cmd.OutOrStderr(), report, apply)
		},
	}
	cmd.Flags().StringVar(&freshDir, "fresh", "", "Path to the fresh-generated CLI tree (required)")
	cmd.Flags().StringVar(&baseDir, "base", "", "Original template emission for the published tree (optional; synthesized from printing_press_version when omitted)")
	cmd.Flags().BoolVar(&apply, "apply", false, "Apply safe changes (default: dry-run)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Emit machine-readable JSON instead of the human report")
	cmd.Flags().BoolVar(&force, "force", false, "Override path-containment and dirty-tree safety checks")
	cmd.Flags().BoolVar(&allowDeclConflicts, "allow-decl-conflicts", false, "Keep the fresh body for shared functions that changed on both sides and did not merge cleanly")
	return cmd
}

func specBytesForRegenBase(cliDir, freshDir string) []byte {
	for _, dir := range []string{freshDir, cliDir} {
		for _, name := range []string{"spec.yaml", "spec.yml", "spec.json"} {
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err == nil && len(bytes.TrimSpace(data)) > 0 {
				return data
			}
		}
	}
	return nil
}

func printJSONReport(w io.Writer, report *regenmerge.MergeReport) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(report)
}

func printHumanRegenReport(w io.Writer, report *regenmerge.MergeReport, applied bool) error {
	mode := "DRY-RUN"
	if applied {
		mode = "APPLIED"
	}
	fmt.Fprintf(w, "regen-merge %s\n", mode)
	fmt.Fprintf(w, "  cli:   %s\n", report.CLIDir)
	fmt.Fprintf(w, "  fresh: %s\n", report.FreshDir)
	if report.BothSidesNote != "" {
		fmt.Fprintf(w, "  note:  %s\n", report.BothSidesNote)
	}
	fmt.Fprintln(w)

	counts := map[regenmerge.Verdict]int{}
	for _, fc := range report.Files {
		counts[fc.Verdict]++
	}
	fmt.Fprintln(w, "verdicts:")
	for _, v := range []regenmerge.Verdict{
		regenmerge.VerdictTemplatedClean,
		regenmerge.VerdictNewTemplateEmission,
		regenmerge.VerdictPublishedOnlyTemplated,
		regenmerge.VerdictNovel,
		regenmerge.VerdictTemplatedWithAdditions,
		regenmerge.VerdictTemplatedBodyDrift,
		regenmerge.VerdictTemplatedValueDrift,
		regenmerge.VerdictNovelCollision,
	} {
		fmt.Fprintf(w, "  %-26s %d\n", v, counts[v])
	}
	fmt.Fprintln(w)

	// Files needing human review.
	var needsReview []regenmerge.FileClassification
	for _, fc := range report.Files {
		switch fc.Verdict {
		case regenmerge.VerdictTemplatedWithAdditions,
			regenmerge.VerdictTemplatedBodyDrift,
			regenmerge.VerdictTemplatedValueDrift,
			regenmerge.VerdictNovelCollision:
			needsReview = append(needsReview, fc)
		}
	}
	if len(needsReview) > 0 {
		fmt.Fprintln(w, "files needing human review:")
		for _, fc := range needsReview {
			fmt.Fprintf(w, "  %s [%s]\n", fc.Path, fc.Verdict)
			if fc.DeclSetDelta != nil {
				if len(fc.DeclSetDelta.InPublishedNotFresh) > 0 {
					fmt.Fprintf(w, "    in_published_not_fresh: %v\n", fc.DeclSetDelta.InPublishedNotFresh)
				}
				if len(fc.DeclSetDelta.InFreshNotPublished) > 0 {
					fmt.Fprintf(w, "    in_fresh_not_published: %v\n", fc.DeclSetDelta.InFreshNotPublished)
				}
			}
			if fc.BodyDrift != nil {
				for fn, calls := range fc.BodyDrift.Functions {
					fmt.Fprintf(w, "    body_drift in %s: %v\n", fn, calls)
				}
			}
			if fc.ValueDrift != nil {
				for declName := range fc.ValueDrift.Decls {
					fmt.Fprintf(w, "    value_drift in %s\n", declName)
				}
			}
			if fc.BothSides != nil {
				for _, name := range fc.BothSides.Merged {
					fmt.Fprintf(w, "    both_sides merged: %s\n", name)
				}
				for _, c := range fc.BothSides.Conflicts {
					fmt.Fprintf(w, "    both_sides conflict: %s\n", c.Name)
					fmt.Fprintf(w, "      base: %s\n", c.Base)
					fmt.Fprintf(w, "      fresh: %s\n", c.Fresh)
					fmt.Fprintf(w, "      published: %s\n", c.Published)
				}
			}
		}
		fmt.Fprintln(w)
	}

	// Lost registrations.
	if len(report.LostRegistrations) > 0 {
		fmt.Fprintln(w, "lost registrations:")
		for _, lr := range report.LostRegistrations {
			fmt.Fprintf(w, "  %s: %d call(s)\n", lr.HostFile, len(lr.Calls))
			for _, c := range lr.Calls {
				fmt.Fprintf(w, "    %s\n", c)
			}
			if len(lr.SkippedForMissingReferent) > 0 {
				fmt.Fprintf(w, "    skipped (referent missing in fresh+novels): %v\n", lr.SkippedForMissingReferent)
			}
		}
		fmt.Fprintln(w)
	}

	if len(report.ReemittedRemovedFiles) > 0 {
		fmt.Fprintln(w, "warning: generator re-emitted files a patch record lists in removed_files:")
		for _, rel := range report.ReemittedRemovedFiles {
			fmt.Fprintf(w, "  %s\n", rel)
		}
		fmt.Fprintln(w)
	}

	// go.mod summary.
	if report.GoMod != nil {
		fmt.Fprintln(w, "go.mod:")
		fmt.Fprintf(w, "  preserved module: %s\n", report.GoMod.PreservedModulePath)
		if len(report.GoMod.AddedRequires) > 0 {
			fmt.Fprintf(w, "  added requires:   %v\n", report.GoMod.AddedRequires)
		}
		if len(report.GoMod.PreservedRequires) > 0 {
			fmt.Fprintf(w, "  preserved requires: %v\n", report.GoMod.PreservedRequires)
		}
		if len(report.GoMod.PreservedReplaces) > 0 {
			fmt.Fprintf(w, "  preserved local replaces: %v\n", report.GoMod.PreservedReplaces)
		}
	}

	return nil
}

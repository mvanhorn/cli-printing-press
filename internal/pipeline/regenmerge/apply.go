package regenmerge

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dave/dst"
	"github.com/dave/dst/decorator"
	"golang.org/x/mod/modfile"

	"github.com/mvanhorn/cli-printing-press/v4/internal/pipeline"
)

// Apply executes a MergeReport's plan against the published CLI directory,
// using stage-and-swap-with-recovery transactional semantics.
//
// Steps:
//  1. Pre-flight: refuse non-clean git tree unless opts.Force
//  2. Stage to an exclusive sibling tempdir (MkdirTemp under <parent>, so the
//     rename stays on one filesystem). A pre-created path is not adopted.
//  3. Deep-copy published → tempdir (preserves novels and collisions)
//  4. Overwrite TEMPLATED-CLEAN files from fresh
//  5. Copy NEW-TEMPLATE-EMISSION files from fresh
//  6. Delete PUBLISHED-ONLY-TEMPLATED files from tempdir
//     6b. Overlay TEMPLATED-BODY-DRIFT / VALUE-DRIFT / WITH-ADDITIONS onto
//     fresh (hand additions kept; rewritten templated bodies from fresh)
//  7. Write fresh's go.mod into tempdir, then run RewriteModulePath
//     (rewrites all .go imports + go.mod module line in one sweep)
//  8. Overwrite tempdir's go.mod with the merged form (published module +
//     fresh requires + smart replaces)
//  9. Apply restoration plans (referent-existence check against tempdir)
//  10. Two-step rename: move <cli-dir> into an exclusive bak dir; rename
//     tempdir to <cli-dir>; remove the bak dir this run created. The tempdir
//     is chmod'd back to the published directory's mode before the swap.
//
// On any failure pre-rename, removes the tempdir this run created; published
// is untouched. A path this run did not create is not removed.
// On rename-2 failure, attempts to restore from bak.
// On both renames failing, returns an error with the absolute bak path so the
// user can recover manually.
func Apply(report *MergeReport, opts Options) error {
	if report == nil {
		return errors.New("nil report")
	}
	if !opts.AllowDeclConflicts {
		if err := declConflictRefusal(report.Files); err != nil {
			return err
		}
	}
	cliDir := report.CLIDir
	freshDir := report.FreshDir

	// Pre-flight: require clean git tree (unless --force).
	if !opts.Force {
		if err := assertGitClean(cliDir); err != nil {
			return err
		}
	}

	// Stage beside cliDir so the publish rename stays on one filesystem.
	// MkdirTemp is exclusive and unpredictable; MkdirAll would adopt a
	// pre-created directory and cleanup would RemoveAll it.
	parent := filepath.Dir(cliDir)
	base := filepath.Base(cliDir)
	cliInfo, err := os.Stat(cliDir)
	if err != nil {
		return fmt.Errorf("statting cli dir: %w", err)
	}
	if !cliInfo.IsDir() {
		return fmt.Errorf("cli dir %s is not a directory", cliDir)
	}
	stage, err := mkdirOwned(parent, scratchPattern(base, "regen-merge-"))
	if err != nil {
		return fmt.Errorf("creating tempdir: %w", err)
	}
	tempDir := stage.path
	cleanup := func() { _ = stage.remove() }

	// Deep-copy published → tempdir. pipeline.CopyDir handles symlink-target
	// containment as defense-in-depth.
	if err := pipeline.CopyDir(cliDir, tempDir); err != nil {
		cleanup()
		return fmt.Errorf("deep-copy to tempdir: %w", err)
	}
	if err := preserveGitMetadata(cliDir, tempDir); err != nil {
		cleanup()
		return fmt.Errorf("preserving git metadata: %w", err)
	}

	// Apply file-level changes from the report.
	for i := range report.Files {
		fc := &report.Files[i]
		switch fc.Verdict {
		case VerdictTemplatedClean, VerdictNewTemplateEmission:
			src := filepath.Join(freshDir, fc.Path)
			dst := filepath.Join(tempDir, fc.Path)
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				cleanup()
				return fmt.Errorf("mkdir for %s: %w", fc.Path, err)
			}
			data, err := os.ReadFile(src)
			if err != nil {
				cleanup()
				return fmt.Errorf("reading fresh %s: %w", fc.Path, err)
			}
			if err := writeFileAtomic(dst, data); err != nil {
				cleanup()
				return fmt.Errorf("writing %s: %w", fc.Path, err)
			}
			fc.Applied = true
		case VerdictPublishedOnlyTemplated:
			dst := filepath.Join(tempDir, fc.Path)
			if err := os.Remove(dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
				cleanup()
				return fmt.Errorf("removing stale %s: %w", fc.Path, err)
			}
			fc.Applied = true
		case VerdictTemplatedBodyDrift, VerdictTemplatedValueDrift, VerdictTemplatedWithAdditions:
			wrote, oerr := tryOverlayHandEditedDecls(cliDir, freshDir, opts.BaseDir, tempDir, fc.Path)
			var unsafe *bothSidesUnsafeError
			if errors.As(oerr, &unsafe) {
				cleanup()
				return oerr
			}
			var conflict *bothSidesConflictError
			if errors.As(oerr, &conflict) {
				if !opts.AllowDeclConflicts {
					cleanup()
					return oerr
				}
				fc.Applied = true
				continue
			}
			if wrote {
				fc.Applied = true
				continue
			}
			// Preserve: tempDir already holds published's copy.
		case VerdictNovel,
			VerdictNovelCollision:
			// Preserve verdicts: tempDir already holds published's copy from
			// the deep-copy step, and the human-review path keeps it
			// untouched. No file-level action needed here.
		default:
			cleanup()
			return fmt.Errorf("unhandled verdict %q for %s", fc.Verdict, fc.Path)
		}
	}

	// Module-path rewrite: go.mod from fresh first, then RewriteModulePath
	// rewrites all .go imports + go.mod module line. Then overwrite go.mod
	// with the merged form (which has the published module path).
	pubModulePath, freshModulePath, err := readModulePaths(cliDir, freshDir)
	if err != nil {
		cleanup()
		return fmt.Errorf("reading module paths: %w", err)
	}
	freshGoMod := filepath.Join(freshDir, "go.mod")
	if data, err := os.ReadFile(freshGoMod); err == nil {
		if err := writeFileAtomic(filepath.Join(tempDir, "go.mod"), data); err != nil {
			cleanup()
			return fmt.Errorf("writing fresh go.mod into tempdir: %w", err)
		}
	}
	if pubModulePath != "" && freshModulePath != "" && pubModulePath != freshModulePath {
		if err := pipeline.RewriteModulePath(tempDir, freshModulePath, pubModulePath); err != nil {
			cleanup()
			return fmt.Errorf("rewriting module path: %w", err)
		}
	}

	// Owner-attribution rewrite: fresh files carry whatever owner the runner's
	// generator produced (their git config, typically). Without this step,
	// every TC + NEW file copied from fresh ships with the wrong copyright
	// when a different operator runs the sweep — observed concretely on the
	// flightgoat sweep where 100 files flipped to trevin-chow despite the
	// CLI being matt-van-horn. Resolve both trees' owners via the same
	// precedence chain the generator uses (manifest > copyright > empty)
	// and rewrite only when both are determinable and they differ.
	pubOwner := resolveOwnerForTree(cliDir)
	freshOwner := resolveOwnerForTree(freshDir)
	if pubOwner != "" && freshOwner != "" && pubOwner != freshOwner {
		if err := pipeline.RewriteOwner(tempDir, freshOwner, pubOwner); err != nil {
			cleanup()
			return fmt.Errorf("rewriting owner: %w", err)
		}
	}

	// Overwrite go.mod with the final merged form. If either tree lacks a
	// go.mod, renderMergedGoMod returns os.ErrNotExist and we skip the
	// merge — there's nothing to merge. Any other error surfaces as a hard
	// failure so partial state can't ship as success.
	if report.GoMod != nil {
		mergedBytes, err := renderMergedGoMod(cliDir, freshDir)
		switch {
		case err == nil:
			if err := writeFileAtomic(filepath.Join(tempDir, "go.mod"), mergedBytes); err != nil {
				cleanup()
				return fmt.Errorf("writing merged go.mod: %w", err)
			}
			report.GoMod.Merged = true
		case errors.Is(err, fs.ErrNotExist):
			// Nothing to merge; leave whatever's in tempdir.
		default:
			cleanup()
			return fmt.Errorf("rendering merged go.mod: %w", err)
		}
	}

	// Apply restoration plans.
	for i := range report.LostRegistrations {
		lr := &report.LostRegistrations[i]
		hostPath := filepath.Join(tempDir, lr.HostFile)
		if err := injectAddCommands(hostPath, lr.Calls, lr.EnclosingFunc); err != nil {
			cleanup()
			return fmt.Errorf("injecting AddCommand into %s: %w", lr.HostFile, err)
		}
		lr.Applied = true
	}

	if err := refreshMergedCLIManifest(freshDir, tempDir); err != nil {
		cleanup()
		return fmt.Errorf("refreshing CLI manifest provenance: %w", err)
	}

	// removed_files that the fresh tree re-emitted fail here. Dry-run names
	// them on the report; apply does not keep the file.
	if err := pipeline.ValidatePatchRecords(tempDir); err != nil {
		cleanup()
		return fmt.Errorf("recorded patches no longer match the merged tree: %w", err)
	}

	// Bak lives under its own exclusive directory. Renaming onto a predictable
	// sibling would replace an empty directory on Unix and share that path
	// across same-second runs. The child path does not exist yet, so Windows
	// rename (which refuses an existing destination) still works.
	bak, err := mkdirOwned(parent, scratchPattern(base, "regen-merge-bak-"))
	if err != nil {
		cleanup()
		return fmt.Errorf("creating bak dir: %w", err)
	}
	if hook := applyScratchHook.Load(); hook != nil {
		(*hook)(tempDir, bak.path)
	}
	// MkdirTemp is 0700. The staged root becomes the published directory, so
	// restore the mode users had before the swap.
	if err := chmodOwned(stage, publishedDirMode(cliInfo)); err != nil {
		cleanup()
		_ = bak.remove()
		return fmt.Errorf("preserving cli dir mode: %w", err)
	}
	bakDest := filepath.Join(bak.path, bakChildName)
	if _, err := os.Lstat(bakDest); err == nil {
		cleanup()
		_ = bak.remove()
		return fmt.Errorf("bak destination %s already exists", bakDest)
	} else if !errors.Is(err, fs.ErrNotExist) {
		cleanup()
		_ = bak.remove()
		return fmt.Errorf("checking bak destination: %w", err)
	}
	if !stage.matches() || !bak.matches() {
		cleanup()
		_ = bak.remove()
		return fmt.Errorf("staging directory changed before publish")
	}
	if err := os.Rename(cliDir, bakDest); err != nil {
		cleanup()
		_ = bak.remove()
		return fmt.Errorf("renaming original to bak: %w", err)
	}
	if err := os.Rename(tempDir, cliDir); err != nil {
		if rerr := os.Rename(bakDest, cliDir); rerr != nil {
			return fmt.Errorf("UNRECOVERABLE: rename to final failed (%v) AND restore from bak failed (%v); your data is at %s",
				err, rerr, bakDest)
		}
		_ = stage.remove()
		_ = bak.remove()
		return fmt.Errorf("rename to final failed (recovered from bak): %w", err)
	}
	if err := bak.remove(); err != nil {
		// Tree is fine; bak just lingers.
		fmt.Fprintf(os.Stderr, "warning: failed to remove bak dir %s: %v\n", bak.path, err)
	}

	report.Applied = true
	return nil
}

// assertGitClean returns an error if the git tree at dir has uncommitted
// changes, OR if dir isn't a git repo / git isn't available. Mitigates the
// "uncommitted edits to TEMPLATED-CLEAN files silently destroyed" failure
// mode. Documented contract: --apply requires a clean git tree by default;
// pass --force to override (which short-circuits this check entirely).
func assertGitClean(dir string) error {
	cmd := exec.Command("git", "status", "--porcelain", dir)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("git status failed at %s (not a git repo or git unavailable); commit/init or pass --force: %w", dir, err)
	}
	if len(out) > 0 {
		return fmt.Errorf("git tree at %s has uncommitted changes; commit/stash first or pass --force:\n%s", dir, out)
	}
	return nil
}

func preserveGitMetadata(srcDir, dstDir string) error {
	for _, name := range []string{".git", ".gitmodules"} {
		src := filepath.Join(srcDir, name)
		dst := filepath.Join(dstDir, name)
		info, err := os.Lstat(src)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return fmt.Errorf("stat %s: %w", name, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink; refusing to preserve git metadata through regen-merge", src)
		}
		if info.IsDir() {
			if err := pipeline.CopyDir(src, dst); err != nil {
				return fmt.Errorf("copy %s directory: %w", name, err)
			}
			continue
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file or directory", src)
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}
		if err := os.WriteFile(dst, data, info.Mode().Perm()); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
	}
	return nil
}

var regenManifestProvenanceKeys = []string{
	"printing_press_version",
	"generated_at",
	"run_id",
	"schema_version",
}

func refreshMergedCLIManifest(freshDir, destDir string) error {
	freshPath := filepath.Join(freshDir, pipeline.CLIManifestFilename)
	destPath := filepath.Join(destDir, pipeline.CLIManifestFilename)
	freshData, err := os.ReadFile(freshPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("reading fresh %s: %w", pipeline.CLIManifestFilename, err)
	}
	destData, err := os.ReadFile(destPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return writeFileAtomic(destPath, freshData)
		}
		return fmt.Errorf("reading dest %s: %w", pipeline.CLIManifestFilename, err)
	}
	var destObj, freshObj map[string]json.RawMessage
	if json.Unmarshal(destData, &destObj) != nil || json.Unmarshal(freshData, &freshObj) != nil {
		return writeFileAtomic(destPath, freshData)
	}
	changed := false
	for _, key := range regenManifestProvenanceKeys {
		v, ok := freshObj[key]
		if !ok {
			continue
		}
		if string(destObj[key]) == string(v) {
			continue
		}
		destObj[key] = v
		changed = true
	}
	if !changed {
		return nil
	}
	out, err := json.MarshalIndent(destObj, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding merged %s: %w", pipeline.CLIManifestFilename, err)
	}
	out = append(out, '\n')
	return writeFileAtomic(destPath, out)
}

// readModulePaths reads the module paths from both go.mod files. Either
// or both may be empty if go.mod is missing.
func readModulePaths(pubDir, freshDir string) (string, string, error) {
	read := func(p string) (string, error) {
		data, err := os.ReadFile(filepath.Join(p, "go.mod"))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return "", nil
			}
			return "", err
		}
		mf, err := modfile.Parse("go.mod", data, nil)
		if err != nil {
			return "", err
		}
		if mf.Module == nil {
			return "", nil
		}
		return mf.Module.Mod.Path, nil
	}
	pub, err := read(pubDir)
	if err != nil {
		return "", "", err
	}
	fresh, err := read(freshDir)
	if err != nil {
		return "", "", err
	}
	return pub, fresh, nil
}

// injectAddCommands appends the given AddCommand call expressions to a
// host file just before the trailing `return ...` statement of the target
// function. When enclosingFunc is set, the calls go into the function of that
// name (so a lost call lands back in the function it came from even when a
// host has more than one registration function); when it is empty (plans
// produced before the field existed), it falls back to the first function
// that already contains AddCommand calls.
//
// Uses dave/dst to preserve comments and formatting on the surrounding
// code. If the target function can't be found, the function returns an error
// so the caller surfaces a warning rather than silently misplacing the calls.
func injectAddCommands(hostPath string, calls []string, enclosingFunc string) error {
	if len(calls) == 0 {
		return nil
	}
	data, err := os.ReadFile(hostPath)
	if err != nil {
		return err
	}
	dec := decorator.NewDecorator(nil)
	file, err := dec.ParseFile(hostPath, data, 0)
	if err != nil {
		return fmt.Errorf("parsing %s: %w", hostPath, err)
	}

	// Find the target function. Inject the new calls just before its trailing
	// return statement (or at the end of its body if no trailing return).
	injected := false
	dst.Inspect(file, func(n dst.Node) bool {
		fn, ok := n.(*dst.FuncDecl)
		if !ok || fn.Body == nil {
			return true
		}
		if enclosingFunc != "" {
			if fn.Name.Name != enclosingFunc {
				return true
			}
		} else if !slices.ContainsFunc(fn.Body.List, isAddCommandStmt) {
			return true
		}

		have := existingAddCommandRegs(fn)
		var newStmts []dst.Stmt
		for _, src := range calls {
			stmt, perr := parseStmtViaDST(src)
			if perr != nil {
				continue
			}
			if key := addCommandRegistrationKey(stmt); key != "" {
				if have[key] {
					continue
				}
				have[key] = true
			}
			newStmts = append(newStmts, stmt)
		}

		// Insert before the last `return` statement, or at the end if no
		// trailing return.
		insertAt := len(fn.Body.List)
		for i, stmt := range slices.Backward(fn.Body.List) {
			if _, isRet := stmt.(*dst.ReturnStmt); isRet {
				insertAt = i
				break
			}
		}
		fn.Body.List = append(fn.Body.List[:insertAt], append(newStmts, fn.Body.List[insertAt:]...)...)
		injected = true
		return false
	})

	if !injected {
		if enclosingFunc != "" {
			return fmt.Errorf("function %q not found in %s for AddCommand re-injection", enclosingFunc, hostPath)
		}
		return fmt.Errorf("no function with AddCommand calls found in %s", hostPath)
	}

	var buf strings.Builder
	if err := decorator.Fprint(&buf, file); err != nil {
		return fmt.Errorf("rendering %s: %w", hostPath, err)
	}
	return writeFileAtomic(hostPath, []byte(buf.String()))
}

func existingAddCommandRegs(fn *dst.FuncDecl) map[string]bool {
	have := map[string]bool{}
	if fn == nil || fn.Body == nil {
		return have
	}
	for _, stmt := range fn.Body.List {
		if key := addCommandRegistrationKey(stmt); key != "" {
			have[key] = true
		}
	}
	return have
}

func addCommandRegistrationKey(stmt dst.Stmt) string {
	parent, ctor := addCommandParentAndCtor(stmt)
	if parent == "" || ctor == "" {
		return ""
	}
	return parent + ".AddCommand(" + ctor + ")"
}

func addCommandParentAndCtor(stmt dst.Stmt) (string, string) {
	es, ok := stmt.(*dst.ExprStmt)
	if !ok {
		return "", ""
	}
	ce, ok := es.X.(*dst.CallExpr)
	if !ok {
		return "", ""
	}
	if ident, ok := ce.Fun.(*dst.Ident); ok && ident.Name == novelCommandIfAbsentHelper {
		if len(ce.Args) != 2 {
			return "", ""
		}
		parent := ""
		if id, ok := ce.Args[0].(*dst.Ident); ok {
			parent = id.Name
		}
		return parent, dstCtorNameFromArg(ce.Args[1])
	}
	sel, ok := ce.Fun.(*dst.SelectorExpr)
	if !ok || sel.Sel == nil || sel.Sel.Name != "AddCommand" || len(ce.Args) == 0 {
		return "", ""
	}
	parent := ""
	if id, ok := sel.X.(*dst.Ident); ok {
		parent = id.Name
	}
	return parent, dstCtorNameFromArg(ce.Args[0])
}

func dstCtorNameFromArg(arg dst.Expr) string {
	switch a := arg.(type) {
	case *dst.CallExpr:
		if id, ok := a.Fun.(*dst.Ident); ok {
			return id.Name
		}
	case *dst.Ident:
		return a.Name
	}
	return ""
}

// isAddCommandStmt returns true if the statement is a call to
// `<recv>.AddCommand(...)` or `addNovelCommandIfAbsent(<recv>, ...)`.
func isAddCommandStmt(stmt dst.Stmt) bool {
	es, ok := stmt.(*dst.ExprStmt)
	if !ok {
		return false
	}
	ce, ok := es.X.(*dst.CallExpr)
	if !ok {
		return false
	}
	switch fun := ce.Fun.(type) {
	case *dst.SelectorExpr:
		return fun.Sel != nil && fun.Sel.Name == "AddCommand"
	case *dst.Ident:
		return fun.Name == novelCommandIfAbsentHelper && len(ce.Args) == 2
	default:
		return false
	}
}

// parseStmtViaDST parses a single Go statement into a dst.Stmt via the
// decorator. Wraps the source in a minimal func and extracts the body
// statement.
func parseStmtViaDST(src string) (dst.Stmt, error) {
	wrapped := "package x\nfunc _() {\n" + src + "\n}\n"
	dec := decorator.NewDecorator(nil)
	file, err := dec.ParseFile("inject.go", []byte(wrapped), 0)
	if err != nil {
		return nil, fmt.Errorf("parsing injection: %w", err)
	}
	for _, d := range file.Decls {
		fn, ok := d.(*dst.FuncDecl)
		if !ok {
			continue
		}
		if fn.Body == nil || len(fn.Body.List) == 0 {
			continue
		}
		return fn.Body.List[0], nil
	}
	return nil, fmt.Errorf("no statement in: %s", src)
}

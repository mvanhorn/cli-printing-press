package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Runs the restore-point commands as the reference documents them, from an
// unrelated checkout that holds a stash and an unsaved edit of its own.
func TestCodexDelegationRestorePoint(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	data, err := os.ReadFile("../../skills/printing-press/references/codex-delegation.md")
	require.NoError(t, err)
	blocks := regexp.MustCompile("(?s)```bash\n(.*?)```").FindAllStringSubmatch(string(data), -1)
	step := func(label string) string {
		t.Helper()
		_, rest, found := strings.Cut(string(data), "**"+label+"**")
		require.True(t, found, "missing step %q", label)
		block := regexp.MustCompile("(?s)```bash\n(.*?)```").FindStringSubmatch(rest)
		require.NotNil(t, block, "step %q has no commands", label)
		return block[1]
	}
	snapshot, success, failure := step("Snapshot"), step("On success"), step("On failure")
	assert.NotRegexp(t, `git stash (push|drop|pop)`, string(data))

	type fixture struct {
		workDir string
		run     func(script string) error
	}
	setup := func(t *testing.T) fixture {
		t.Helper()
		root := t.TempDir()
		runDir := filepath.Join(root, "run")
		workDir := filepath.Join(runDir, "working", "acme-pp-cli")
		checkout := filepath.Join(root, "checkout")
		require.NoError(t, os.MkdirAll(workDir, 0o755))
		require.NoError(t, os.MkdirAll(checkout, 0o755))
		f := fixture{workDir: workDir}
		f.run = func(script string) error {
			cmd := exec.Command("bash", "-c", script)
			cmd.Dir = checkout
			cmd.Env = []string{
				"PATH=" + os.Getenv("PATH"),
				"HOME=" + root,
				"GIT_CONFIG_NOSYSTEM=1",
				"API_RUN_DIR=" + filepath.ToSlash(runDir),
				"CLI_WORK_DIR=" + filepath.ToSlash(workDir),
				"PRESS_LIBRARY=" + filepath.Join(root, "library"),
			}
			out, err := cmd.CombinedOutput()
			t.Logf("%s%s", script, out)
			return err
		}
		require.NoError(t, f.run(`git init -q && git config user.name t && git config user.email t@example.com
echo base > notes && git add notes && git commit -qm base
echo stashed > notes && git stash push -q && echo unsaved > notes`))
		t.Cleanup(func() {
			assert.NoError(t, f.run(`chmod -R u+w "$API_RUN_DIR"`))
			assert.NoError(t, f.run(`[ "$(cat notes)" = unsaved ] && [ "$(git show stash@{0}:notes)" = stashed ]`),
				"the unrelated checkout must keep its edit and its stash")
		})
		return f
	}
	write := func(t *testing.T, f fixture, name, content string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(f.workDir, name), []byte(content), 0o644))
	}
	tree := func(t *testing.T, f fixture) map[string]string {
		t.Helper()
		entries, err := os.ReadDir(f.workDir)
		require.NoError(t, err)
		files := map[string]string{}
		for _, entry := range entries {
			if entry.IsDir() {
				files[entry.Name()] = "directory"
				continue
			}
			content, err := os.ReadFile(filepath.Join(f.workDir, entry.Name()))
			require.NoError(t, err)
			files[entry.Name()] = string(content)
		}
		return files
	}

	t.Run("accepted tasks accumulate and a failed one is undone", func(t *testing.T) {
		f := setup(t)
		write(t, f, "root.go", "generated")
		for _, task := range []string{"one.go", "two.go"} {
			require.NoError(t, f.run(snapshot+"cat root.go"), "the prompt is built from the working directory")
			write(t, f, task, "accepted")
			require.NoError(t, f.run(success))
		}
		accepted := map[string]string{"root.go": "generated", "one.go": "accepted", "two.go": "accepted"}
		require.Equal(t, accepted, tree(t, f))
		require.Error(t, f.run(failure), "success must discard the restore point")

		require.NoError(t, f.run(snapshot))
		write(t, f, "root.go", "partial")
		write(t, f, "three.go", "partial")
		require.NoError(t, os.Remove(filepath.Join(f.workDir, "one.go")))
		require.Error(t, f.run(snapshot), "an interrupted task's restore point must not be overwritten")
		require.NoError(t, f.run(failure+"cat root.go"))
		assert.Equal(t, accepted, tree(t, f))
		assert.NoError(t, f.run(`cat "$API_RUN_DIR"/codex-failed-*/three.go`), "the failed tree is kept")
	})

	t.Run("read-only directories do not block success or failure", func(t *testing.T) {
		f := setup(t)
		readOnlyDir := func(name string) {
			t.Helper()
			require.NoError(t, os.Mkdir(filepath.Join(f.workDir, name), 0o755))
			write(t, f, filepath.Join(name, "mod.go"), "cached")
			require.NoError(t, os.Chmod(filepath.Join(f.workDir, name), 0o555))
		}
		readOnlyDir("accepted")
		for range 3 {
			require.NoError(t, f.run(snapshot))
			_ = f.run(success)
			require.Error(t, f.run(failure), "success must discard the restore point")
		}
		require.NoError(t, f.run(snapshot))
		readOnlyDir("partial")
		require.NoError(t, f.run(failure))
		assert.Equal(t, map[string]string{"accepted": "directory"}, tree(t, f))
	})

	t.Run("a symlinked working directory is restored", func(t *testing.T) {
		f := setup(t)
		write(t, f, "root.go", "generated")
		target := f.workDir + "-target"
		require.NoError(t, os.Rename(f.workDir, target))
		if err := os.Symlink(target, f.workDir); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		require.NoError(t, f.run(snapshot))
		write(t, f, "root.go", "partial")
		require.NoError(t, f.run(failure))
		assert.Equal(t, map[string]string{"root.go": "generated"}, tree(t, f))
	})

	t.Run("an interrupted snapshot or restore can be repeated", func(t *testing.T) {
		f := setup(t)
		write(t, f, "root.go", "generated")
		require.NoError(t, f.run(`mkdir "$API_RUN_DIR/codex-restore-acme-pp-cli.tmp" && echo stale > "$API_RUN_DIR/codex-restore-acme-pp-cli.tmp/stale.go"`))
		require.NoError(t, f.run(snapshot))
		require.NoError(t, f.run(`mv "$CLI_WORK_DIR" "$API_RUN_DIR/codex-failed-1"`))
		require.NoError(t, f.run(failure))
		assert.Equal(t, map[string]string{"root.go": "generated"}, tree(t, f))
	})

	t.Run("each CLI of a run has its own restore point", func(t *testing.T) {
		f := setup(t)
		write(t, f, "root.go", "generated")
		require.NoError(t, f.run(snapshot))
		write(t, f, "root.go", "partial")
		other := "CLI_WORK_DIR=\"$API_RUN_DIR/working/other-pp-cli\"\nmkdir -p \"$CLI_WORK_DIR\"\n"
		require.NoError(t, f.run(other+snapshot))
		require.NoError(t, f.run(other+failure))
		require.NoError(t, f.run(failure))
		assert.Equal(t, map[string]string{"root.go": "generated"}, tree(t, f))
	})

	t.Run("no command runs without a run directory", func(t *testing.T) {
		for _, script := range []string{snapshot, "mkdir codex-restore-acme-pp-cli\n" + failure} {
			f := setup(t)
			write(t, f, "root.go", "generated")
			assert.Error(t, f.run("unset API_RUN_DIR\n"+script))
			assert.Equal(t, map[string]string{"root.go": "generated"}, tree(t, f))
		}
	})

	t.Run("no restore point without the working directory", func(t *testing.T) {
		f := setup(t)
		require.NoError(t, os.Remove(f.workDir))
		assert.Error(t, f.run(snapshot))
		assert.Error(t, f.run(failure))
	})

	t.Run("failure without a restore point keeps the working directory", func(t *testing.T) {
		f := setup(t)
		write(t, f, "root.go", "generated")
		assert.Error(t, f.run(failure))
		assert.Equal(t, map[string]string{"root.go": "generated"}, tree(t, f))
	})

	t.Run("codex does not start without a working directory", func(t *testing.T) {
		delegations := 0
		for _, block := range blocks {
			if !strings.Contains(block[1], "codex exec") {
				continue
			}
			delegations++
			f := setup(t)
			assert.Error(t, f.run("codex() { echo codex > notes; }\nunset CLI_WORK_DIR\n"+block[1]))
		}
		assert.Equal(t, 2, delegations)
	})
}

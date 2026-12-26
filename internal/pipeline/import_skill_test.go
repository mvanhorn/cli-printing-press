package pipeline

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPrintingPressImportSkillBlocks runs the skill's bash blocks the way an
// agent does: inline, each in a fresh shell, from a directory unrelated to the
// skill.
func TestPrintingPressImportSkillBlocks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the skill's shell blocks are exercised on POSIX shells")
	}

	skillDir, err := filepath.Abs(filepath.Join("..", "..", "skills", "printing-press-import"))
	require.NoError(t, err)
	skill := readContractFile(t, filepath.Join(skillDir, "SKILL.md"))
	bashBlock := func(heading string) string {
		_, section, found := strings.Cut(skill, heading)
		require.True(t, found, "missing %q", heading)
		match := regexp.MustCompile("(?s)```bash\n(.*?)\n```").FindStringSubmatch(section)
		require.NotNil(t, match, "no bash block after %q", heading)
		return match[1]
	}
	setupBlock := bashBlock("\n## Setup")
	importBlock := bashBlock("\n## Phase 3")

	// The only host tools the blocks may use. Kept apart from the per-test stubs,
	// because writing a stub over one of these symlinks would edit the real tool.
	tools := t.TempDir()
	for _, tool := range []string{
		"awk", "basename", "bash", "cp", "date", "df", "dirname", "find", "mkdir",
		"mktemp", "mv", "perl", "rm", "rmdir", "touch", "tr", "xargs",
	} {
		linkHostToolIfNeeded(t, tools, tool)
	}

	type fixture struct {
		skillDir, libPath, apiSlug string
		clone, pressHome, stubs    string
	}
	newFixture := func(t *testing.T) fixture {
		t.Helper()
		f := fixture{
			skillDir: skillDir,
			libPath:  "library/other/fixture",
			// Unique because import-backup.sh writes under a shared /tmp directory.
			apiSlug:   fmt.Sprintf("fixture-import-%d", time.Now().UnixNano()),
			clone:     t.TempDir(),
			pressHome: t.TempDir(),
			stubs:     t.TempDir(),
		}
		src := filepath.Join(f.clone, f.libPath)
		require.NoError(t, os.MkdirAll(filepath.Join(src, ".manuscripts", "run-1"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(src, "go.mod"), []byte("module github.com/mvanhorn/printing-press-library/"+f.libPath+"\n"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(src, ".manuscripts", "run-1", "research.json"), []byte("public\n"), 0o644))
		writeExecutable(t, filepath.Join(f.stubs, "zip"), "#!/bin/sh\ntouch \"$2\"\n")
		writeExecutable(t, filepath.Join(f.stubs, "go"), "#!/bin/sh\nexit 0\n")
		t.Cleanup(func() {
			zips, _ := filepath.Glob(filepath.Join("/tmp/printing-press", f.apiSlug+"-*.zip"))
			for _, zip := range zips {
				_ = os.Remove(zip)
			}
		})
		return f
	}
	addExistingCopy := func(t *testing.T, f fixture) {
		t.Helper()
		lib := filepath.Join(f.pressHome, "library", f.apiSlug)
		run := filepath.Join(f.pressHome, "manuscripts", f.apiSlug, "run-1")
		require.NoError(t, os.MkdirAll(lib, 0o755))
		require.NoError(t, os.MkdirAll(run, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(lib, "keep.txt"), []byte("local\n"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(run, "research.json"), []byte("local\n"), 0o644))
	}
	assertExistingCopyIntact := func(t *testing.T, f fixture) {
		t.Helper()
		assert.Equal(t, "local\n", readContractFile(t, filepath.Join(f.pressHome, "library", f.apiSlug, "keep.txt")))
		assert.Equal(t, "local\n", readContractFile(t, filepath.Join(f.pressHome, "manuscripts", f.apiSlug, "run-1", "research.json")))
		leftovers, err := filepath.Glob(filepath.Join(f.pressHome, ".import-hold*"))
		require.NoError(t, err)
		assert.Empty(t, leftovers)
	}
	run := func(t *testing.T, shell, block string, f fixture) (string, error) {
		t.Helper()
		script := strings.NewReplacer("<skill-dir>", f.skillDir, "<lib-path>", f.libPath, "<api-slug>", f.apiSlug, "<clone-path>", f.clone).Replace(block)
		cmd := exec.Command(shell, "-c", script)
		cmd.Dir = t.TempDir()
		home := t.TempDir()
		// Built from scratch so no profile path, harness or auth setting leaks in.
		cmd.Env = []string{
			"HOME=" + home,
			"USERPROFILE=" + home,
			"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
			"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
			"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
			"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
			"TMPDIR=" + t.TempDir(),
			"PRINTING_PRESS_HOME=" + f.pressHome,
			"PRINTING_PRESS_DISK_WARN_KB=0",
			"PRINTING_PRESS_DISK_FAIL_KB=0",
			"PATH=" + f.stubs + string(os.PathListSeparator) + tools,
		}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	for _, shell := range []string{"bash", "zsh"} {
		t.Run(shell, func(t *testing.T) {
			if _, err := exec.LookPath(shell); err != nil {
				t.Skip(shell + " not available")
			}

			t.Run("imports without announcing a backup when there is no local copy", func(t *testing.T) {
				f := newFixture(t)
				out, err := run(t, shell, importBlock, f)
				require.NoError(t, err, out)
				assert.NotContains(t, out, "Backed up to:")
				assert.Contains(t, readContractFile(t, filepath.Join(f.pressHome, "library", f.apiSlug, "go.mod")), "module "+f.apiSlug+"-pp-cli")
			})

			t.Run("succeeds for a CLI that has no manuscripts", func(t *testing.T) {
				f := newFixture(t)
				require.NoError(t, os.RemoveAll(filepath.Join(f.clone, f.libPath, ".manuscripts")))
				out, err := run(t, shell, importBlock, f)
				require.NoError(t, err, out)
				assert.Contains(t, out, "placed:")
			})

			t.Run("backs up the local copy before replacing it", func(t *testing.T) {
				f := newFixture(t)
				addExistingCopy(t, f)
				out, err := run(t, shell, importBlock, f)
				require.NoError(t, err, out)
				match := regexp.MustCompile(`Backed up to: (\S+)`).FindStringSubmatch(out)
				require.NotNil(t, match, out)
				assert.FileExists(t, match[1])
				assert.NoFileExists(t, filepath.Join(f.pressHome, "library", f.apiSlug, "keep.txt"))
				assert.Equal(t, "public\n", readContractFile(t, filepath.Join(f.pressHome, "manuscripts", f.apiSlug, "run-1", "research.json")))
			})

			blocks := map[string]string{"setup": setupBlock, "import": importBlock}
			for name, block := range blocks {
				for label, dir := range map[string]string{"missing": t.TempDir(), "not filled in": "<skill-dir>"} {
					t.Run(name+" stops when the scripts folder is "+label, func(t *testing.T) {
						f := newFixture(t)
						addExistingCopy(t, f)
						f.skillDir = dir
						out, err := run(t, shell, block, f)
						require.Error(t, err, out)
						assert.Contains(t, out, "[setup-error] Import scripts not found")
						assert.NotContains(t, out, "Backed up to:")
						assertExistingCopyIntact(t, f)
					})
				}
			}

			failures := map[string]func(t *testing.T, f *fixture){
				"the slug is not filled in": func(t *testing.T, f *fixture) {
					f.apiSlug = "<api-slug>"
				},
				"the slug is a dot path": func(t *testing.T, f *fixture) {
					f.apiSlug = "."
				},
				"the clone path is not filled in": func(t *testing.T, f *fixture) {
					f.clone = "<clone-path>"
					// Falling back to GitHub would ignore a requested --from-clone.
					writeExecutable(t, filepath.Join(f.stubs, "git"), "#!/bin/sh\necho 'placed: from GitHub'\nexit 1\n")
				},
				"fetch fails": func(t *testing.T, f *fixture) {
					f.libPath = "library/other/absent"
				},
				"backup fails": func(t *testing.T, f *fixture) {
					writeExecutable(t, filepath.Join(f.stubs, "zip"), "#!/bin/sh\nexit 1\n")
				},
				"rewrite fails": func(t *testing.T, f *fixture) {
					require.NoError(t, os.Remove(filepath.Join(f.clone, f.libPath, "go.mod")))
				},
				"placing manuscripts fails": func(t *testing.T, f *fixture) {
					writeExecutable(t, filepath.Join(f.stubs, "mv"), "#!/bin/sh\ncase \"$1\" in */.manuscripts/*) exit 1 ;; esac\nexec /bin/mv \"$@\"\n")
				},
				"placing the CLI fails": func(t *testing.T, f *fixture) {
					writeExecutable(t, filepath.Join(f.stubs, "mv"), "#!/bin/sh\ncase \"$2\" in */library/fixture-import-*) case \"$1\" in *.import-hold*) ;; *) exit 1 ;; esac ;; esac\nexec /bin/mv \"$@\"\n")
				},
			}
			t.Run("a failed placement undoes only its own manuscript runs", func(t *testing.T) {
				f := newFixture(t)
				addExistingCopy(t, f)
				require.NoError(t, os.MkdirAll(filepath.Join(f.clone, f.libPath, ".manuscripts", "run-2"), 0o755))
				manuscripts := filepath.Join(f.pressHome, "manuscripts", f.apiSlug)
				// Another process archives a run just before the CLI move fails.
				writeExecutable(t, filepath.Join(f.stubs, "mv"), "#!/bin/sh\ncase \"$2\" in */library/fixture-import-*) case \"$1\" in *.import-hold*) ;; *) mkdir '"+filepath.Join(manuscripts, "run-3")+"'; exit 1 ;; esac ;; esac\nexec /bin/mv \"$@\"\n")
				out, err := run(t, shell, importBlock, f)
				require.Error(t, err, out)
				assertExistingCopyIntact(t, f)
				assert.NoDirExists(t, filepath.Join(manuscripts, "run-2"))
				assert.DirExists(t, filepath.Join(manuscripts, "run-3"))
			})

			for name, breakStep := range failures {
				t.Run("keeps the local copy when "+name, func(t *testing.T) {
					f := newFixture(t)
					addExistingCopy(t, f)
					existing := f
					breakStep(t, &f)
					out, err := run(t, shell, importBlock, f)
					require.Error(t, err, out)
					assert.NotContains(t, out, "placed:")
					assertExistingCopyIntact(t, existing)
				})
			}
		})
	}
}

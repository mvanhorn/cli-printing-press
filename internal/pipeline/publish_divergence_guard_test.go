package pipeline

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// publishSkillBlock returns the publish skill's shell block that starts with
// first, exactly as the skill ships it, with its placeholders filled in.
func publishSkillBlock(t *testing.T, first string) string {
	t.Helper()
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-publish", "SKILL.md"))
	start := strings.Index(skill, "```bash\n"+first)
	require.NotEqual(t, -1, start, "block starting with %q not found", first)
	block := skill[start+len("```bash\n"):]
	end := strings.Index(block, "\n```")
	require.NotEqual(t, -1, end, "block starting with %q not closed", first)
	return strings.NewReplacer("<api-slug>", "demo", "<category>", "tools").Replace(block[:end])
}

// isolatedShellEnv is the host environment without Git overrides, shell startup
// files or the real home directory.
func isolatedShellEnv(home string) []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch {
		case strings.HasPrefix(name, "GIT_"), strings.HasPrefix(name, "XDG_"),
			name == "HOME", name == "USERPROFILE", name == "ZDOTDIR", name == "BASH_ENV", name == "ENV":
			continue
		}
		env = append(env, kv)
	}
	return append(env,
		"HOME="+home, "USERPROFILE="+home, "ZDOTDIR="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"), "XDG_CACHE_HOME="+filepath.Join(home, ".cache"),
		"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"), "XDG_STATE_HOME="+filepath.Join(home, ".local", "state"),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_AUTHOR_NAME=p", "GIT_AUTHOR_EMAIL=p@example.com",
		"GIT_COMMITTER_NAME=p", "GIT_COMMITTER_EMAIL=p@example.com")
}

func TestPublishDivergenceGuard(t *testing.T) {
	const (
		dir       = "library/tools/demo/"
		published = "one\ntwo\nthree\nfour\nfive\n"
		fixed     = "one\ntwo\nfixed\nfour\nfive\n"
	)
	tests := []struct {
		name string
		// onMain is the CLI as origin/main already has it; nil means a new print.
		onMain map[string]string
		// unrecorded means the PR was published before the skill kept a record.
		unrecorded bool
		// review is work someone else pushed to the PR branch; nil means none.
		review map[string]string
		// reviewDeletes are files the same review work deletes.
		reviewDeletes []string
		// amend means review rewrote the publish commit instead of following it.
		amend bool
		// earlier are updates pushed after review, before the one under test.
		earlier []map[string]string
		// laterDeletes are files a second review deletes after the first of them.
		laterDeletes []string
		// update is the newly packaged tree.
		update map[string]string
		holds  []string
	}{
		{
			name:   "new print with only the skill's commit",
			update: map[string]string{"main.go": "rewritten\n", "extra.go": "new\n"},
		},
		{
			name:   "existing CLI with only the skill's commit",
			onMain: map[string]string{"main.go": "zero\n"},
			update: map[string]string{"main.go": "rewritten\n", "old.go": "old\n"},
		},
		{
			name:    "second update with only the skill's commits",
			earlier: []map[string]string{{"main.go": "second\n"}},
			update:  map[string]string{"main.go": "third\n"},
		},
		{
			name:       "publish the skill has no record of",
			unrecorded: true,
			update:     map[string]string{"main.go": "rewritten\n", "old.go": "old\n"},
			holds:      []string{"main.go"},
		},
		{
			name:   "review edit the update drops",
			review: map[string]string{"main.go": fixed},
			update: map[string]string{"main.go": published, "old.go": "old\n"},
			holds:  []string{"main.go"},
		},
		{
			name:   "review edit the update keeps",
			review: map[string]string{"main.go": fixed},
			update: map[string]string{"main.go": fixed + "six\n", "old.go": "old\n"},
		},
		{
			name:   "review file the update drops",
			review: map[string]string{"review.go": "added in review\n"},
			update: map[string]string{"main.go": published, "old.go": "old\n"},
			holds:  []string{"review.go"},
		},
		{
			name:   "review edit amended into the publish commit",
			review: map[string]string{"main.go": fixed},
			amend:  true,
			update: map[string]string{"main.go": published, "old.go": "old\n"},
			holds:  []string{"main.go"},
		},
		{
			name:    "review edit an earlier update kept and this one drops",
			review:  map[string]string{"main.go": fixed},
			earlier: []map[string]string{{"main.go": fixed, "old.go": "old\n"}},
			update:  map[string]string{"main.go": published, "old.go": "old\n"},
			holds:   []string{"main.go"},
		},
		{
			name:          "review deletion the update restores",
			reviewDeletes: []string{"old.go"},
			update:        map[string]string{"main.go": published, "old.go": "old\n"},
			holds:         []string{"old.go"},
		},
		{
			name:          "review deletion amended into the publish commit",
			reviewDeletes: []string{"old.go"},
			amend:         true,
			update:        map[string]string{"main.go": published, "old.go": "old\n"},
			holds:         []string{"old.go"},
		},
		{
			name:          "review deletion an earlier update kept and this one restores",
			reviewDeletes: []string{"old.go"},
			earlier:       []map[string]string{{"main.go": published}},
			update:        map[string]string{"main.go": published, "old.go": "old\n"},
			holds:         []string{"old.go"},
		},
		{
			name:          "review deletion two earlier updates kept and this one restores",
			reviewDeletes: []string{"old.go"},
			earlier:       []map[string]string{{"main.go": published}, {"main.go": published, "new.go": "new\n"}},
			update:        map[string]string{"main.go": published, "new.go": "new\n", "old.go": "old\n"},
			holds:         []string{"old.go"},
		},
		{
			name:         "second review's deletion an earlier update kept and this one restores",
			review:       map[string]string{"main.go": fixed},
			earlier:      []map[string]string{{"main.go": fixed, "old.go": "old\n"}, {"main.go": fixed}},
			laterDeletes: []string{"old.go"},
			update:       map[string]string{"main.go": fixed, "old.go": "old\n"},
			holds:        []string{"old.go"},
		},
		{
			name:          "review deletion every update keeps",
			reviewDeletes: []string{"old.go"},
			earlier:       []map[string]string{{"main.go": published}},
			update:        map[string]string{"main.go": published, "new.go": "new\n"},
		},
	}

	guard := publishSkillBlock(t, `UPDATE_BRANCH="feat/<api-slug>"`)
	record := publishSkillBlock(t, `PUBLISHED_REF="refs/printing-press-published/<api-slug>"`)
	for _, shell := range []string{"bash", "zsh"} {
		if _, err := exec.LookPath(shell); err != nil {
			t.Logf("%s not installed; skipping it", shell)
			continue
		}
		for _, tt := range tests {
			t.Run(shell+"/"+tt.name, func(t *testing.T) {
				t.Parallel()
				root := t.TempDir()
				env := isolatedShellEnv(filepath.Join(root, "home"))
				origin := filepath.Join(root, "origin.git")
				others := filepath.Join(root, "others") // main and reviewers
				clone := filepath.Join(root, "clone")   // the skill's managed clone

				run := func(repo, prNumber, name string, args ...string) (string, error) {
					cmd := exec.Command(name, args...)
					cmd.Dir = repo
					cmd.Env = append(env, "EXISTING_PR_NUMBER="+prNumber)
					out, err := cmd.CombinedOutput()
					return string(out), err
				}
				git := func(repo string, args ...string) {
					t.Helper()
					out, err := run(repo, "", "git", args...)
					require.NoError(t, err, "git %v: %s", args, out)
				}
				write := func(repo string, files map[string]string) {
					t.Helper()
					for name, body := range files {
						file := filepath.Join(repo, dir, name)
						require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
						require.NoError(t, os.WriteFile(file, []byte(body), 0o644))
					}
				}
				// advanceMain lands an unrelated commit, as other publishes do.
				advanceMain := func() {
					t.Helper()
					git(others, "checkout", "-q", "main")
					git(others, "commit", "-q", "--allow-empty", "-m", "other work")
					git(others, "push", "-q", "origin", "main")
				}
				// pack syncs the clone the way Step 5 does and packages files.
				pack := func(files map[string]string) {
					t.Helper()
					git(clone, "fetch", "-q", "--depth", "1", "origin")
					git(clone, "checkout", "-q", "main")
					git(clone, "reset", "-q", "--hard", "origin/main")
					require.NoError(t, os.RemoveAll(filepath.Join(clone, dir)))
					write(clone, files)
				}
				publish := func(prNumber string) {
					t.Helper()
					git(clone, "checkout", "-q", "-B", "feat/demo")
					git(clone, "add", "-A")
					git(clone, "commit", "-q", "-m", "feat(demo): add demo")
					git(clone, "push", "-q", "--force", "origin", "feat/demo")
					out, err := run(clone, prNumber, shell, "-c", record)
					require.NoError(t, err, "record block failed:\n%s", out)
				}

				require.NoError(t, os.MkdirAll(others, 0o755))
				git(root, "init", "-q", "--bare", "-b", "main", origin)
				git(others, "init", "-q", "-b", "main")
				git(others, "remote", "add", "origin", origin)
				write(others, tt.onMain)
				git(others, "add", "-A")
				git(others, "commit", "-q", "--allow-empty", "-m", "base")
				advanceMain()
				git(root, "clone", "-q", "--depth", "1", "file://"+filepath.ToSlash(origin), clone)

				pack(map[string]string{"main.go": published, "old.go": "old\n"})
				publish("")
				if tt.unrecorded {
					git(clone, "update-ref", "-d", "refs/printing-press-published/demo")
				}
				// reviewPR changes the PR branch from another clone.
				reviewPR := func(files map[string]string, deletes []string, amend bool) {
					t.Helper()
					git(others, "fetch", "-q", "origin")
					git(others, "checkout", "-q", "-B", "feat/demo", "origin/feat/demo")
					write(others, files)
					for _, name := range deletes {
						git(others, "rm", "-q", dir+name)
					}
					git(others, "add", "-A")
					if amend {
						git(others, "commit", "-q", "--amend", "--no-edit")
					} else {
						git(others, "commit", "-q", "-m", "fix(demo): review fix")
					}
					git(others, "push", "-q", "--force", "origin", "feat/demo")
				}
				if tt.review != nil || tt.reviewDeletes != nil {
					reviewPR(tt.review, tt.reviewDeletes, tt.amend)
				}
				advanceMain()
				for i, earlier := range tt.earlier {
					pack(earlier)
					out, err := run(clone, "7", shell, "-c", guard)
					require.NoError(t, err, "guard held earlier update %d:\n%s", i+1, out)
					publish("7")
					if i == 0 && tt.laterDeletes != nil {
						reviewPR(nil, tt.laterDeletes, false)
					}
					advanceMain()
				}
				pack(tt.update)

				out, err := run(clone, "7", shell, "-c", guard)
				if len(tt.holds) == 0 {
					require.NoError(t, err, "guard held a clean update:\n%s", out)
					return
				}
				require.Error(t, err, "guard passed an update that drops branch work:\n%s", out)
				assert.Contains(t, out, "HOLD: updating PR #7")
				for _, name := range tt.holds {
					assert.Contains(t, out, "- "+dir+name)
				}
			})
		}
	}
}

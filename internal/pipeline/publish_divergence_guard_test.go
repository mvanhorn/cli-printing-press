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

// publishDivergenceGuard returns the update-path guard exactly as the publish
// skill ships it, with its placeholders filled in.
func publishDivergenceGuard(t *testing.T) string {
	t.Helper()
	skill := readContractFile(t, filepath.Join("..", "..", "skills", "printing-press-publish", "SKILL.md"))
	start := strings.Index(skill, `UPDATE_BRANCH="feat/<api-slug>"`)
	require.NotEqual(t, -1, start, "divergence guard not found")
	block := skill[start:]
	end := strings.Index(block, "\n```")
	require.NotEqual(t, -1, end, "divergence guard fence not closed")
	return strings.NewReplacer("<api-slug>", "demo", "<category>", "tools").Replace(block[:end])
}

func TestPublishDivergenceGuard(t *testing.T) {
	const (
		dir       = "library/tools/demo/"
		publisher = "publisher@example.com"
		published = "one\ntwo\nthree\nfour\nfive\n"
	)
	tests := []struct {
		name string
		// onMain is the CLI as origin/main already has it; nil means a new print.
		onMain map[string]string
		// committer is who committed the publish commit on the PR branch.
		committer string
		// review is a later commit on the PR branch; nil means none.
		review map[string]string
		// update is the newly packaged tree.
		update map[string]string
		holds  []string
	}{
		{
			name:      "new print with only the skill's commit",
			committer: publisher,
			update:    map[string]string{"main.go": "rewritten\n", "extra.go": "new\n"},
		},
		{
			name:      "review edit the update drops",
			committer: publisher,
			review:    map[string]string{"main.go": "one\ntwo\nfixed\nfour\nfive\n"},
			update:    map[string]string{"main.go": published, "old.go": "old\n"},
			holds:     []string{"main.go"},
		},
		{
			name:      "review edit the update keeps",
			committer: publisher,
			review:    map[string]string{"main.go": "one\ntwo\nfixed\nfour\nfive\n"},
			update:    map[string]string{"main.go": "one\ntwo\nfixed\nfour\nfive\nsix\n", "old.go": "old\n"},
		},
		{
			name:      "review file the update drops",
			committer: publisher,
			review:    map[string]string{"review.go": "added in review\n"},
			update:    map[string]string{"main.go": published, "old.go": "old\n"},
			holds:     []string{"review.go"},
		},
		{
			name:      "publish commit rewritten by someone else",
			committer: "maintainer@example.com",
			update:    map[string]string{"main.go": "rewritten\n", "old.go": "old\n"},
			holds:     []string{"main.go"},
		},
		{
			name:      "existing CLI with only the skill's commit",
			onMain:    map[string]string{"main.go": "zero\n"},
			committer: publisher,
			update:    map[string]string{"main.go": "rewritten\n", "old.go": "old\n"},
		},
	}

	guard := publishDivergenceGuard(t)
	for _, shell := range []string{"bash", "zsh"} {
		if _, err := exec.LookPath(shell); err != nil {
			t.Logf("%s not installed; skipping it", shell)
			continue
		}
		for _, tt := range tests {
			t.Run(shell+"/"+tt.name, func(t *testing.T) {
				root := t.TempDir()
				repo := filepath.Join(root, "repo")
				env := append(os.Environ(),
					"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull,
					"GIT_AUTHOR_NAME=p", "GIT_AUTHOR_EMAIL="+publisher, "GIT_COMMITTER_NAME=p")
				git := func(email string, args ...string) {
					t.Helper()
					cmd := exec.Command("git", args...)
					cmd.Dir = repo
					cmd.Env = append(env, "GIT_COMMITTER_EMAIL="+email)
					out, err := cmd.CombinedOutput()
					require.NoError(t, err, "git %v: %s", args, out)
				}
				write := func(files map[string]string) {
					t.Helper()
					for name, body := range files {
						file := filepath.Join(repo, dir, name)
						require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
						require.NoError(t, os.WriteFile(file, []byte(body), 0o644))
					}
				}
				commit := func(email, subject string) {
					t.Helper()
					git(email, "add", "-A")
					git(email, "commit", "-q", "--allow-empty", "-m", subject)
				}

				require.NoError(t, os.MkdirAll(repo, 0o755))
				git(publisher, "init", "-q", "-b", "main")
				git(publisher, "config", "user.email", publisher)
				write(tt.onMain)
				commit(publisher, "base")
				git(publisher, "checkout", "-q", "-b", "feat/demo")
				write(map[string]string{"main.go": published, "old.go": "old\n"})
				commit(tt.committer, "feat(demo): add demo")
				if tt.review != nil {
					write(tt.review)
					commit("maintainer@example.com", "fix(demo): review fix")
				}
				git(publisher, "clone", "-q", "--bare", ".", filepath.Join(root, "origin.git"))
				git(publisher, "remote", "add", "origin", filepath.Join(root, "origin.git"))
				git(publisher, "checkout", "-q", "main")
				require.NoError(t, os.RemoveAll(filepath.Join(repo, dir)))
				write(tt.update)

				cmd := exec.Command(shell, "-c", guard)
				cmd.Dir = repo
				cmd.Env = append(env, "EXISTING_PR_NUMBER=7")
				out, err := cmd.CombinedOutput()
				if len(tt.holds) == 0 {
					require.NoError(t, err, "guard held a clean update:\n%s", out)
					return
				}
				require.Error(t, err, "guard passed an update that drops branch work:\n%s", out)
				assert.Contains(t, string(out), "HOLD: updating PR #7")
				for _, name := range tt.holds {
					assert.Contains(t, string(out), "- "+dir+name)
				}
			})
		}
	}
}

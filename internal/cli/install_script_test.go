package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const installStubCurl = `#!/bin/sh
echo "$*" >> "$STUB_CALLS"
out=""
url=""
while [ $# -gt 0 ]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    -w|--connect-timeout|--max-time|--proxy) shift 2 ;;
    -*) shift ;;
    *) url="$1"; shift ;;
  esac
done
case "$url" in
  */releases/latest)
    if [ -n "${STUB_RELEASES_EFFECTIVE:-}" ] && [ "$out" != "/dev/null" ]; then
      : > "$out"
    fi
    printf '%s' "${STUB_RELEASES_EFFECTIVE:-}"
    ;;
  *) [ -n "$out" ] && [ "$out" != "/dev/null" ] && : > "$out"; :
esac
`

func TestInstallScriptPinsSkillsToTheLatestReleaseTag(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	script, err := filepath.Abs("../../scripts/install.sh")
	require.NoError(t, err)

	run := func(t *testing.T, effective string) (string, string) {
		t.Helper()
		stubs := t.TempDir()
		writeStub := func(name, body string) {
			require.NoError(t, os.WriteFile(filepath.Join(stubs, name), []byte(body), 0o755))
		}
		writeStub("curl", installStubCurl)
		writeStub("uname", "#!/bin/sh\ncase \"$1\" in -s) echo Linux ;; -m) echo x86_64 ;; *) echo Linux ;; esac\n")
		writeStub("npx", "#!/bin/sh\necho \"npx $*\" >> \"$STUB_CALLS\"\n")
		cache := t.TempDir()
		home := filepath.Join(t.TempDir(), "home")
		calls := filepath.Join(cache, "calls")
		cmd := exec.Command("bash", script, "--skills-only", "--no-gum", "--quiet")
		cmd.Env = []string{
			"PATH=" + stubs + string(os.PathListSeparator) + os.Getenv("PATH"),
			"HOME=" + home,
			"USERPROFILE=" + home,
			"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
			"TMPDIR=" + cache,
			"STUB_CALLS=" + calls,
			"STUB_RELEASES_EFFECTIVE=" + effective,
		}
		out, err := cmd.CombinedOutput()
		require.NoErrorf(t, err, "install.sh failed:\n%s", out)
		records, err := os.ReadFile(calls)
		require.NoError(t, err)
		return string(records), string(out)
	}

	t.Run("installs skills from the release tag the binary comes from", func(t *testing.T) {
		calls, _ := run(t, "https://github.com/mvanhorn/cli-printing-press/releases/tag/v4.36.2")
		assert.Contains(t, calls, "npx -y skills@latest add mvanhorn/cli-printing-press/skills#v4.36.2 --skill * -g -y -a claude-code")
		assert.Contains(t, calls, "/releases/latest")
	})

	t.Run("falls back to main when the release tag cannot be resolved", func(t *testing.T) {
		calls, _ := run(t, "")
		assert.Contains(t, calls, "npx -y skills@latest add mvanhorn/cli-printing-press/skills --skill * -g -y -a claude-code")
	})

	t.Run("does not pin when the redirect is not a release tag", func(t *testing.T) {
		calls, _ := run(t, "https://github.com/mvanhorn/cli-printing-press/releases")
		assert.True(t, strings.Contains(calls, "add mvanhorn/cli-printing-press/skills --skill"), calls)
		assert.NotContains(t, calls, "skills#")
	})
}

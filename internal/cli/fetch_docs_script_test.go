package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const fetchDocsStubCurl = `#!/bin/sh
echo call >> "$STUB_CALLS"
while [ $# -gt 0 ]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    -D|-w|--connect-timeout|--max-time) shift 2 ;;
    *) url="$1"; shift ;;
  esac
done
echo '<html><nav>nav</nav><p>body</p></html>' > "$out"
printf 'status=200\ncontent_type=text/html\neffective_url=%s\n' "$url"
`

func TestFetchDocsCacheHonorsRequestedRepresentation(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	script, err := filepath.Abs("../../skills/printing-press/references/fetch-docs.sh")
	require.NoError(t, err)

	stubs := t.TempDir()
	writeStub := func(name, body string) {
		require.NoError(t, os.WriteFile(filepath.Join(stubs, name), []byte(body), 0o755))
	}
	writeStub("curl", fetchDocsStubCurl)
	writeStub("readability-cli", "#!/bin/sh\ncat\n")
	writeStub("turndown-cli", "#!/bin/sh\ncat >/dev/null\n[ -z \"$TURNDOWN_FAIL\" ] || exit 1\necho '# converted'\n")

	const url = "https://docs.example.com/guide"
	run := func(cache string, md bool, extraEnv ...string) map[string]string {
		t.Helper()
		args := []string{script, url}
		if md {
			args = []string{script, "--md", url}
		}
		cmd := exec.Command("bash", args...)
		cmd.Env = append(os.Environ(),
			"TMPDIR="+cache,
			"STUB_CALLS="+filepath.Join(cache, "calls"),
			"PATH="+stubs+string(os.PathListSeparator)+os.Getenv("PATH"),
		)
		cmd.Env = append(cmd.Env, extraEnv...)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		fields := map[string]string{}
		for line := range strings.SplitSeq(string(out), "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				fields[k] = v
			}
		}
		return fields
	}
	fetchCount := func(cache string) int {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(cache, "calls"))
		require.NoError(t, err)
		return strings.Count(string(data), "call")
	}

	for _, order := range [][]bool{{true, false, true, false}, {false, true, false, true}} {
		cache := t.TempDir()
		fetch := func(md bool) map[string]string { return run(cache, md) }

		for i, md := range order {
			res := fetch(md)
			body, err := os.ReadFile(res["path"])
			require.NoError(t, err)
			if md {
				require.True(t, strings.HasSuffix(res["path"], ".md"), "call %d: %v", i, res)
				require.Equal(t, "text/markdown; converted-from=text/html", res["content_type"])
				require.Equal(t, "# converted\n", string(body))
			} else {
				require.True(t, strings.HasSuffix(res["path"], ".html"), "call %d: %v", i, res)
				require.Equal(t, "text/html", res["content_type"])
				require.Contains(t, string(body), "<nav>nav</nav>")
			}
		}

		// A --md fetch also records its raw capture, so only a raw-first order
		// needs a second network fetch; every repeat is a cache hit.
		wantFetches := 2
		if order[0] {
			wantFetches = 1
		}
		require.Equal(t, wantFetches, fetchCount(cache), "order %v", order)
	}

	// A failed conversion falls back to raw HTML but is not cached as the
	// --md result, so the next --md call converts once converters work again.
	cache := t.TempDir()
	res := run(cache, true, "TURNDOWN_FAIL=1")
	require.Equal(t, "text/html", res["content_type"])
	res = run(cache, true)
	require.Equal(t, "text/markdown; converted-from=text/html", res["content_type"])
	require.Equal(t, 2, fetchCount(cache))
	res = run(cache, true)
	require.Equal(t, "text/markdown; converted-from=text/html", res["content_type"])
	require.Equal(t, 2, fetchCount(cache))
}

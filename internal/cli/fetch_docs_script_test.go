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
status="${STUB_STATUS:-200}"
case "$url" in
  *.md) ct=text/markdown; body='# native' ;;
  *) ct=text/html; body='<html><nav>nav</nav><p>body</p></html>' ;;
esac
[ "$status" = 200 ] || body='error page'
echo "$body" > "$out"
printf 'status=%s\ncontent_type=%s\neffective_url=%s\n' "$status" "$ct" "$url"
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
	invoke := func(cache string, args []string, extraEnv ...string) (map[string]string, error) {
		t.Helper()
		cmd := exec.Command("bash", append([]string{script}, args...)...)
		// Build the environment from scratch so no harness, auth or stub
		// settings leak in from the parent, and keep HOME, USERPROFILE and
		// XDG_* inside a throwaway directory.
		home := filepath.Join(cache, "home")
		cmd.Env = []string{
			"PATH=" + stubs + string(os.PathListSeparator) + os.Getenv("PATH"),
			"HOME=" + home,
			"USERPROFILE=" + home,
			"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
			"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
			"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
			"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
			"TMPDIR=" + cache,
			"STUB_CALLS=" + filepath.Join(cache, "calls"),
		}
		cmd.Env = append(cmd.Env, extraEnv...)
		out, err := cmd.Output()
		fields := map[string]string{}
		for line := range strings.SplitSeq(string(out), "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				fields[k] = v
			}
		}
		return fields, err
	}
	run := func(cache string, md bool, extraEnv ...string) map[string]string {
		t.Helper()
		args := []string{url}
		if md {
			args = []string{"--md", url}
		}
		fields, err := invoke(cache, args, extraEnv...)
		require.NoError(t, err)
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

	// Caches written by the previous script kept converted --md results in the
	// raw .meta file; a raw call must not return them.
	cache = t.TempDir()
	run(cache, true)
	mdMeta, err := filepath.Glob(filepath.Join(cache, "printing-press-fetch-docs", "*.md.meta"))
	require.NoError(t, err)
	require.Len(t, mdMeta, 1)
	legacy, err := os.ReadFile(mdMeta[0])
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(strings.TrimSuffix(mdMeta[0], ".md.meta")+".meta", legacy, 0o644))
	res = run(cache, false)
	require.Equal(t, "text/html", res["content_type"])
	require.True(t, strings.HasSuffix(res["path"], ".html"), "%v", res)
	require.Equal(t, 2, fetchCount(cache))

	// For a native Markdown URL the raw and --md entries share one body file,
	// so a failed raw --force refetch must also invalidate the --md entry.
	cache = t.TempDir()
	const mdURL = "https://docs.example.com/guide.md"
	res, err = invoke(cache, []string{"--md", mdURL})
	require.NoError(t, err)
	require.Equal(t, "text/markdown", res["content_type"])
	_, err = invoke(cache, []string{"--force", mdURL}, "STUB_STATUS=500")
	require.Error(t, err)
	_, err = invoke(cache, []string{"--md", mdURL})
	require.Error(t, err, "--md must not report the overwritten error body as a 200")
	require.Equal(t, 2, fetchCount(cache))

	// An HTML URL whose --md fetch failed with an HTTP error must not have that
	// entry turned into a 200 by a later raw refetch: the body still needs
	// conversion, so the next --md call converts it.
	cache = t.TempDir()
	_, err = invoke(cache, []string{"--md", url}, "STUB_STATUS=500")
	require.Error(t, err)
	res, err = invoke(cache, []string{"--force", url})
	require.NoError(t, err)
	require.Equal(t, "text/html", res["content_type"])
	res = run(cache, true)
	require.Equal(t, "text/markdown; converted-from=text/html", res["content_type"])
	require.True(t, strings.HasSuffix(res["path"], ".md"), "%v", res)
	require.Equal(t, 3, fetchCount(cache))
}

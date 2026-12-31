package generator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGeneratedAgentsGuideRendersPortableAgentContract(t *testing.T) {
	t.Parallel()

	apiSpec := minimalSpec("finance")
	outputDir := filepath.Join(t.TempDir(), "finance-pp-cli")
	gen := New(apiSpec, outputDir)
	require.NoError(t, gen.Generate())

	agents, err := os.ReadFile(filepath.Join(outputDir, "AGENTS.md"))
	require.NoError(t, err)
	content := string(agents)

	assert.Contains(t, content, "# Finance Printed CLI Agent Guide")
	assert.Contains(t, content, "generated `finance-pp-cli` printed CLI")
	assert.Contains(t, content, "devcli doctor --json")
	assert.Contains(t, content, "devcli agent-context --pretty")
	assert.Contains(t, content, `devcli which "<capability>" --json`)
	assert.Contains(t, content, "devcli <command> --help")
	assert.Contains(t, content, "MCP framework tools are not necessarily human CLI commands")
	assert.Contains(t, content, "When renaming a Cobra command, update its reachability test")
	assert.Contains(t, content, "make the first fixture page exactly the configured page size")
	assert.Contains(t, content, "inspect preserved generated files such as `internal/cli/which.go`")
	assert.Contains(t, content, "devcli <command> --agent")
	assert.Contains(t, content, "devcli <command> --dry-run --agent")
	assert.Contains(t, content, `env HOME="$iso" USERPROFILE="$iso"`)
	assert.Contains(t, content, "## Novel Command Data Sources")
	assert.Contains(t, content, "// pp:data-source auto")
	assert.Contains(t, content, "Use exactly one of `auto`, `local`, `live`, or `computed`")
	assert.Contains(t, content, `cmd.Annotations["pp:data-source"]`)
	assert.Contains(t, content, "README.md")
	assert.Contains(t, content, "SKILL.md")

	assert.NotContains(t, content, "## Command Reference")
	assert.NotContains(t, content, "npx -y @mvanhorn/printing-press-library install")
	assert.Contains(t, content, "export FINANCE_HOME=")
	assert.Contains(t, content, `export FINANCE_CONFIG="$iso/config.toml"`)
	assert.Contains(t, content, "export FINANCE_CONFIG_DIR=")
	assert.NotContains(t, content, "export HOME=")
	assert.NotContains(t, content, "export USERPROFILE=")
	assert.NotContains(t, content, "<cli>")
	assert.NotContains(t, content, "Claude Code")
	assertASCII(t, content)

	// Claude Code auto-loads CLAUDE.md, not AGENTS.md, so the generator emits a
	// CLAUDE.md that imports the contract. Body is exactly the import pointer.
	claude, err := os.ReadFile(filepath.Join(outputDir, "CLAUDE.md"))
	require.NoError(t, err)
	assert.Equal(t, "@AGENTS.md", strings.TrimSpace(string(claude)))
}

func assertASCII(t *testing.T, content string) {
	t.Helper()
	for _, r := range content {
		require.LessOrEqualf(t, r, rune(127), "generated AGENTS.md should stay ASCII-only; found %q", r)
	}
}

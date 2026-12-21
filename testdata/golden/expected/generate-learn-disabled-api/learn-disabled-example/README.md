# Learn Disabled Example CLI

Golden fixture exercising the learn.disabled generation-time opt-out. With
the self-learning loop on by default for every fresh print, this fixture
pins the ONLY sanctioned way to print without it: `learn.disabled: true`.
The locked artifacts must carry no internal/learn tree, no
teach/recall/learnings commands, no learn store schema, and no
self-learning sections in README.md / SKILL.md / AGENTS.md. A regression
here means either the opt-out stopped working (learn surface appears) or
the default leaked into an opted-out spec.


Created by [@printing-press-golden](https://github.com/printing-press-golden) (printing-press-golden).

## Install

The recommended path installs both the `learn-disabled-example-pp-cli` binary and the `pp-learn-disabled-example` agent skill (Claude Code, Codex, Cursor, Gemini CLI, GitHub Copilot, and other agents supported by the upstream [`skills`](https://github.com/vercel-labs/skills) CLI) in one shot:

```bash
npx -y @mvanhorn/printing-press-library install learn-disabled-example
```

For CLI only (no skill):

```bash
npx -y @mvanhorn/printing-press-library install learn-disabled-example --cli-only
```

For skill only — installs the skill into the same agents as the default command above, but skips the CLI binary (use this to update or reinstall just the skill):

```bash
npx -y @mvanhorn/printing-press-library install learn-disabled-example --skill-only
```

To constrain the skill install to one or more specific agents (repeatable — agent names match the [`skills`](https://github.com/vercel-labs/skills) CLI):

```bash
npx -y @mvanhorn/printing-press-library install learn-disabled-example --agent claude-code
npx -y @mvanhorn/printing-press-library install learn-disabled-example --agent claude-code --agent codex
```

### Without Node

The generated install path is category-agnostic until this CLI is published. If `npx` is not available before publish, install Node or use the category-specific Go fallback from the public-library entry after publish.

### Pre-built binary

Download a pre-built binary for your platform from the [latest release](https://github.com/mvanhorn/printing-press-library/releases/tag/learn-disabled-example-current). On macOS, clear the Gatekeeper quarantine: `xattr -d com.apple.quarantine <binary>`. On Unix, mark it executable: `chmod +x <binary>`.

<!-- pp-hermes-install-anchor -->
## Install for Hermes

Install the CLI binary first. The installer writes binaries to a per-user managed bin directory by default: `$HOME/.local/bin` on macOS/Linux and `%LOCALAPPDATA%\Programs\PrintingPress\bin` on Windows.

```bash
npx -y @mvanhorn/printing-press-library install learn-disabled-example --cli-only
```

Then install the focused Hermes skill.

From the Hermes CLI:

```bash
hermes skills install mvanhorn/printing-press-library/cli-skills/pp-learn-disabled-example --force
```

Inside a Hermes chat session:

```bash
/skills install mvanhorn/printing-press-library/cli-skills/pp-learn-disabled-example --force
```

Restart the Hermes session or gateway if the newly installed skill is not visible immediately.

## Install for OpenClaw
Install both the CLI binary and the focused OpenClaw skill. The installer defaults binaries to a per-user bin directory (`$HOME/.local/bin` on macOS/Linux, `%LOCALAPPDATA%\Programs\PrintingPress\bin` on Windows):

```bash
npx -y @mvanhorn/printing-press-library install learn-disabled-example --agent openclaw
```

Restart the OpenClaw session or gateway if the newly installed skill is not visible immediately.

## Use with Claude Desktop

This CLI ships an [MCPB](https://github.com/modelcontextprotocol/mcpb) bundle — Claude Desktop's standard format for one-click MCP extension installs (no JSON config required).

To install:

1. Download the `.mcpb` for your platform from the [latest release](https://github.com/mvanhorn/printing-press-library/releases/tag/learn-disabled-example-current).
2. Double-click the `.mcpb` file. Claude Desktop opens and walks you through the install.
3. Fill in `LEARN_DISABLED_TOKEN` when Claude Desktop prompts you.

Requires Claude Desktop 1.0.0 or later. Pre-built bundles ship for macOS Apple Silicon (`darwin-arm64`) and Windows (`amd64`, `arm64`); for other platforms, use the manual config below.

<details>
<summary>Manual JSON config (advanced)</summary>

If you can't use the MCPB bundle (older Claude Desktop, unsupported platform), install the MCP binary and configure it manually.


Install the MCP binary from this CLI's published public-library entry or pre-built release.

Add to your Claude Desktop config (`~/Library/Application Support/Claude/claude_desktop_config.json` on macOS, `%APPDATA%\Claude\claude_desktop_config.json` on Windows):

```json
{
  "mcpServers": {
    "learn-disabled-example": {
      "command": "learn-disabled-example-pp-mcp",
      "env": {
        "LEARN_DISABLED_TOKEN": "<your-key>"
      }
    }
  }
}
```

</details>

### Remote MCP over HTTP

`learn-disabled-example-pp-mcp --transport http` (or `PP_MCP_TRANSPORT=http`) serves streamable HTTP at `http://127.0.0.1:7777/mcp`. It refuses to start until `LEARN_DISABLED_EXAMPLE_MCP_HTTP_TOKEN` is set to at least 32 characters, and every request must send `Authorization: Bearer <token>`. The command below prints 64 hex characters and meets that minimum. Plain HTTP is allowed only on a loopback `--addr`; any other bind, including `:7777` (every interface), also needs `--tls-cert` and `--tls-key`. Requests with no `Origin` header are accepted, as are loopback origins (`localhost`, `127.0.0.1`, or `[::1]`, any port). Any other `Origin` is refused unless it is listed in `LEARN_DISABLED_EXAMPLE_MCP_HTTP_ALLOWED_ORIGINS`, a comma-separated list of `scheme://host[:port]` values with no path. That list is not a CORS policy; the server does not emit CORS headers. A reverse proxy on the same machine (Tailscale Funnel, cloudflared) forwards its public `Host` to the loopback listener; list those hostnames in `LEARN_DISABLED_EXAMPLE_MCP_HTTP_ALLOWED_HOSTS` (comma-separated bare hostnames, no scheme or port) or every proxied request gets `403 invalid Host header`. Loopback hosts are always accepted.

```bash
export LEARN_DISABLED_EXAMPLE_MCP_HTTP_TOKEN="$(openssl rand -hex 32)"
learn-disabled-example-pp-mcp --transport http
```

Set `LEARN_DISABLED_EXAMPLE_MCP_READ_ONLY=1` (exactly `1`) to drop mirrored commands that are not marked read-only and make the raw execute tool refuse state-changing calls. Commands marked local-write, which write only this CLI's own learn store, stay available.

## Quick Start

### 1. Install

See [Install](#install) above.

### 2. Set Up Credentials

Get your access token from your API provider's developer portal, then store it:

```bash
echo "$TOKEN" | learn-disabled-example-pp-cli auth set-token
```

Or set it via environment variable:

```bash
export LEARN_DISABLED_TOKEN="your-token-here"
```

### 3. Verify Setup

```bash
learn-disabled-example-pp-cli doctor
```

This checks your configuration and credentials.

### 4. Try Your First Command

```bash
learn-disabled-example-pp-cli games
```

## Usage

Run `learn-disabled-example-pp-cli --help` for the full command reference and flag list.

## Paths & environment variables

This CLI separates local files into four path kinds:

| Kind | Contents |
|------|----------|
| `config` | User-editable settings such as `config.toml` and saved profiles |
| `data` | Durable local data: `credentials.toml`, `data.db`, cookies, browser-session proof files, and other auth sidecars |
| `state` | Runtime state such as persisted queries, jobs, and `teach.log` |
| `cache` | Regenerable HTTP/cache files |

Each kind resolves independently. The ladder is:

1. Per-kind env var: `LEARN_DISABLED_EXAMPLE_CONFIG_DIR`, `LEARN_DISABLED_EXAMPLE_DATA_DIR`, `LEARN_DISABLED_EXAMPLE_STATE_DIR`, or `LEARN_DISABLED_EXAMPLE_CACHE_DIR`
2. `--home <dir>` for this invocation
3. `LEARN_DISABLED_EXAMPLE_HOME` for a flat relocated root
4. XDG env vars: `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, `XDG_STATE_HOME`, `XDG_CACHE_HOME`
5. Platform defaults matching existing installs

For containers and agent sandboxes, prefer a single relocated root:

```bash
export LEARN_DISABLED_EXAMPLE_HOME=/srv/learn-disabled-example
learn-disabled-example-pp-cli doctor
```

Under `LEARN_DISABLED_EXAMPLE_HOME=/srv/learn-disabled-example`, the four dirs resolve to `/srv/learn-disabled-example/config`, `/srv/learn-disabled-example/data`, `/srv/learn-disabled-example/state`, and `/srv/learn-disabled-example/cache`.

On Windows, set the same variable in PowerShell:

```powershell
$env:LEARN_DISABLED_EXAMPLE_HOME = "C:\srv\learn-disabled-example"
learn-disabled-example-pp-cli doctor
```

Under `$env:LEARN_DISABLED_EXAMPLE_HOME = "C:\srv\learn-disabled-example"`, the four dirs resolve to `C:\srv\learn-disabled-example\config`, `C:\srv\learn-disabled-example\data`, `C:\srv\learn-disabled-example\state`, and `C:\srv\learn-disabled-example\cache`.

MCP servers do not receive CLI flags from the host. Put relocation in the host `env` block:

```json
{
  "mcpServers": {
    "learn-disabled-example": {
      "command": "learn-disabled-example-pp-mcp",
      "env": {
        "LEARN_DISABLED_EXAMPLE_HOME": "/srv/learn-disabled-example"
      }
    }
  }
}
```

Precedence matters in fleets: an ambient per-kind variable such as `LEARN_DISABLED_EXAMPLE_DATA_DIR` overrides an explicit `--home` for that kind. Use `LEARN_DISABLED_EXAMPLE_HOME` or the per-kind variables for durable fleet relocation; treat `--home` as the weaker per-invocation lever.

Relocation is one-way. Unsetting `LEARN_DISABLED_EXAMPLE_HOME` does not move files back to platform defaults, and `doctor` cannot find credentials left under a former root. Move the files manually before unsetting relocation variables.

Existing installs keep working because the platform-default rung matches the legacy layout. On the first auth write, stored secrets leave `config.toml` and are consolidated into `credentials.toml` under the data directory. Run `learn-disabled-example-pp-cli doctor --fail-on warn` to check path and credential-location warnings in automation.

### Local data

Reads are saved locally by default: in `--data-source auto` mode every successful read is also written to the SQLite store (`data.db`, or `data-<hash>.db` per credential) in the data directory. GET responses are cached for five minutes under `http/` in the cache directory. Credentials live in `credentials.toml` in the data directory. `learn-disabled-example-pp-cli doctor` prints the resolved paths, every store file, and the response-cache size.

None of it is encrypted. New files are created owner-only; beyond that the data relies on OS account permissions and full-disk encryption (FileVault, BitLocker, LUKS).

- **Erase it:** `learn-disabled-example-pp-cli local-data purge` lists the store files, response cache, and learn journal it would delete; add `--yes` to delete them, or `--only store|cache|journal` to narrow it. Config and credentials are kept.
- **Run without a local copy:** set `LEARN_DISABLED_EXAMPLE_NO_LOCAL_DATA=1`. Reads go to the API (`--data-source live`; `--data-source local` still reads an existing store), the response cache is off (`--no-cache`), nothing new is written to the store, and `sync` and `workflow archive` refuse to run. Set it in an MCP host's `env` block and every command the server runs inherits it.
- **Choose the read source without flags:** `LEARN_DISABLED_EXAMPLE_DATA_SOURCE=auto|live|local` sets the `--data-source` default; an explicit flag wins.

## Commands

### games

Minimal syncable resource so the disabled shape still keeps its profile-derived store; the opt-out must remove the learn surface, not the ordinary data layer.

- **`learn-disabled-example-pp-cli games`** - List games


## Output Formats

```bash
# Human-readable table (default in terminal, JSON when piped)
learn-disabled-example-pp-cli games

# JSON for scripting and agents
learn-disabled-example-pp-cli games --json
# Filter to specific fields by name
learn-disabled-example-pp-cli games --json --select <field>[,<field>...]

# Dry run — show the request without sending
learn-disabled-example-pp-cli games --dry-run

# Agent mode — JSON + compact + no prompts in one flag
learn-disabled-example-pp-cli games --agent
```

`--csv` prefixes a leading `'` on cells and header keys that start with `=`, `+`, `-`, `@`, a tab, or a line break (including fullwidth `＝＋－＠`) so a spreadsheet does not run them as formulas. Plain signed numbers such as `-5` and `+2.5e3` are left unchanged.

## Agent Usage

This CLI is designed for AI agent consumption:

- **Non-interactive** - never prompts, every input is a flag
- **Pipeable** - `--json` output to stdout, errors to stderr
- **Filterable** - `--select <field>[,<field>...]` returns only fields you need
- **Previewable** - `--dry-run` shows the request without sending
- **Read-only by default** - this CLI does not create, update, delete, publish, send, or mutate remote resources
- **Offline-friendly** - sync/search commands can use the local SQLite store when available
- **Agent-safe by default** - no colors or formatting unless `--human-friendly` is set

Exit codes: `0` success, `2` usage error, `3` not found, `4` auth error, `5` API error, `7` rate limited, `10` config error.

## Health Check

```bash
learn-disabled-example-pp-cli doctor
```

Verifies configuration, credentials, and connectivity to the API.

## Configuration

Run `learn-disabled-example-pp-cli doctor` to see the resolved config, data, state, and cache directories. The platform-default config path is `~/.config/learn-disabled-example-pp-cli/config.toml` on macOS/Linux and `%USERPROFILE%\.config\learn-disabled-example-pp-cli\config.toml` on Windows; `--home`, `LEARN_DISABLED_EXAMPLE_HOME`, and per-kind env vars can relocate it.

Static request headers can be configured under `headers`; per-command header overrides take precedence.

`--ca-cert`, `LEARN_DISABLED_EXAMPLE_CA_CERT`, or `ca_cert` adds a PEM CA bundle to the system trust roots. `--tls-server-name`, `LEARN_DISABLED_EXAMPLE_TLS_SERVER_NAME`, or `tls_server_name` is the name checked against the certificate when the dialed address does not match it. Precedence is flag, then environment, then the config file. A config file other users can change does not supply these settings. Certificate verification failures are not retried.

Environment variables:

| Name | Kind | Required | Description |
| --- | --- | --- | --- |
| `LEARN_DISABLED_TOKEN` | per_call | Yes | Set to your API credential. |

### agentcookie (optional)

If you use agentcookie to sync secrets across machines, this CLI auto-adopts agentcookie-managed credentials with no extra setup. When the daemon writes to this CLI's config, `learn-disabled-example-pp-cli doctor` reports `agentcookie: detected` and `auth-status` labels the source as `agentcookie`. Skip this section if you don't use agentcookie - the CLI works the same as any other.

## Troubleshooting
**Authentication errors (exit code 4)**
- Run `learn-disabled-example-pp-cli doctor` to check credentials
- Verify the environment variable is set: `echo $LEARN_DISABLED_TOKEN`
**Not found errors (exit code 3)**
- Check the resource ID is correct
- Run the `list` command to see available items

---

Generated by [CLI Printing Press](https://github.com/mvanhorn/cli-printing-press)

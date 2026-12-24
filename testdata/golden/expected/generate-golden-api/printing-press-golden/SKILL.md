---
name: pp-printing-press-golden
description: "Printing Press CLI for Printing Press Studio. Purpose-built fixture for golden generation coverage."
author: "printing-press-golden"
license: "Apache-2.0"
argument-hint: "<command> [args] | install cli|mcp"
allowed-tools: "Read Bash"
metadata:
  openclaw:
    requires:
      bins:
        - printing-press-golden-pp-cli
---

# Printing Press Studio — Printing Press CLI

## Prerequisites: Install the CLI

This skill drives the `printing-press-golden-pp-cli` binary. **You must verify the CLI is installed before invoking any command from this skill.** If it is missing, install it first:

1. Install via the Printing Press installer. It defaults binaries to `$HOME/.local/bin` on macOS/Linux and `%LOCALAPPDATA%\Programs\PrintingPress\bin` on Windows:
   ```bash
   npx -y @mvanhorn/printing-press-library install printing-press-golden --cli-only
   ```
2. Verify: `printing-press-golden-pp-cli --version`
3. Ensure the reported install directory is on `$PATH` for the agent/runtime that will invoke this skill.

If the `npx` install fails before this CLI has a public-library category, install Node or use the category-specific Go fallback after publish.

If `--version` reports "command not found" after install, the runtime cannot see the binary directory on `$PATH`. Do not proceed with skill commands until verification succeeds.

Purpose-built fixture for golden generation coverage.

`--ca-cert`, `PRINTING_PRESS_GOLDEN_CA_CERT`, or `ca_cert` adds a PEM CA bundle to the system trust roots. `--tls-server-name`, `PRINTING_PRESS_GOLDEN_TLS_SERVER_NAME`, or `tls_server_name` is the name checked against the certificate. Precedence is flag, then environment, then the config file. A config file other users can change does not supply these settings. `doctor` reports the trust in use and names the setting that fixes a chain or hostname failure.

## Command Reference

**currencies** — Manage currencies

- `printing-press-golden-pp-cli currencies` — List supported currencies

**projects** — Manage projects

- `printing-press-golden-pp-cli projects create` — Create project
- `printing-press-golden-pp-cli projects get` — Get project
- `printing-press-golden-pp-cli projects list` — List projects

**public** — Manage public

- `printing-press-golden-pp-cli public` — Get public service status

**reports** — Manage reports


**tickets** — Manage tickets

- `printing-press-golden-pp-cli tickets` — Query tickets


## Freshness Contract

This printed CLI owns bounded freshness only for registered store-backed read command paths. In `--data-source auto` mode, those paths check `sync_state` and may run a bounded refresh before reading local data. `--data-source local` never refreshes. `--data-source live` reads the API and does not mutate the local store. Set `PRINTING_PRESS_GOLDEN_NO_AUTO_REFRESH=1` to skip the freshness hook without changing source selection.

Covered paths:

- `printing-press-golden-pp-cli currencies`
- `printing-press-golden-pp-cli currencies get`
- `printing-press-golden-pp-cli currencies list`
- `printing-press-golden-pp-cli currencies search`
- `printing-press-golden-pp-cli projects`
- `printing-press-golden-pp-cli projects get`
- `printing-press-golden-pp-cli projects list`
- `printing-press-golden-pp-cli projects search`
- `printing-press-golden-pp-cli tickets`
- `printing-press-golden-pp-cli tickets get`
- `printing-press-golden-pp-cli tickets list`
- `printing-press-golden-pp-cli tickets search`

When JSON output uses the generated provenance envelope, freshness metadata appears at `meta.freshness`. Treat it as current-cache freshness for the covered command path, not a guarantee of complete historical backfill or API-specific enrichment.

### Finding the right command

When you know what you want to do but not which command does it, ask the CLI directly:

```bash
printing-press-golden-pp-cli which "<capability in your own words>"
```

`which` resolves a natural-language capability query to the best matching runnable command. Curated features and promoted commands keep their descriptions as ranking boosts, and an exact command path or name outranks a fuzzy match. Exit code `0` means at least one match; exit code `2` means no confident match — fall back to `--help` or use a narrower query. `--json` (and other machine formats) keep that exit-2 contract and write `{"matches":[]}` on stdout so agents can inspect the envelope without treating a miss as success.

## Auth Setup
Run `printing-press-golden-pp-cli auth setup` to print the URL and steps for getting a key (add `--launch` to open the URL). Then set:

```bash
export PRINTING_PRESS_GOLDEN_API_KEY="<your-key>"
```
To persist credentials, use `echo "$TOKEN" | printing-press-golden-pp-cli auth set-token`. Stored secrets live in `credentials.toml` under the data dir, not in `config.toml`.

Run `printing-press-golden-pp-cli doctor` to verify setup.

## Agent Mode

Add `--agent` to any command. Expands to: `--json --compact --no-input --no-color`.

Global format flags share one contract on promoted, novel, sync, and `--deliver` paths:

- `--json` — one JSON document on stdout (sync progress events go to stderr)
- `--compact` — keep identity/status/timestamp fields; does not change the document vs stream shape
- `--csv` / `--plain` — tabular rows (collection envelopes unwrap to the row array). `--csv` prefixes `'` on a cell or header key that starts with `=`, `+`, `-`, `@`, tab, CR, or LF (fullwidth `＝＋－＠` too) so a spreadsheet does not run it as a formula; a plain signed number such as `-5` or `+2.5e3` is unchanged.
- `--quiet` — one identity value per row, no envelope

- **Pipeable** — JSON on stdout, errors on stderr
- **Filterable** — `--select` keeps a subset of fields. Dotted paths descend into nested structures; arrays traverse element-wise. Critical for keeping context small on verbose APIs:

  ```bash
  printing-press-golden-pp-cli currencies --x-api-version 2026-04-01 --agent --select code,decimals,symbol
  ```
- **Previewable** — `--dry-run` shows the request without sending. A completed dry run exits 0 with `"success": true` and `"dry_run": true` and no HTTP `status`; validation failures still exit non-zero with `"success": false`.
- **Offline-friendly** — sync/search commands can use the local SQLite store when available
- **Non-interactive** — never prompts, every input is a flag
- **Explicit confirmation** — `--agent` does not imply `--yes`; pass `--yes` separately only after the target, arguments, and side effects are clear
- **Explicit retries** — use `--idempotent` only when an already-existing create should count as success

### Response envelope

Commands that read from the local store or the API wrap output in a provenance envelope:

```json
{
  "meta": {"source": "live" | "local", "synced_at": "...", "reason": "..."},
  "results": <data>
}
```

Parse `.results` for data and `.meta.source` to know whether it's live or local. A human-readable `N results (live)` summary is printed to stderr only when stdout is a terminal AND no machine-format flag (`--json`, `--csv`, `--compact`, `--quiet`, `--plain`, `--select`) is set — piped/agent consumers and explicit-format runs get pure JSON on stdout.

On a single list page, `meta.count` is the response `count` when that field is a non-negative integer, and the collection total otherwise. When the response has both a page-size `count` and a separate total, `meta.count` stays the page size and `meta.total_count` is that total. `meta.total_count` stays unset when the response has only one of them.

## Paths and state

Agents should treat the CLI's path resolver as part of the runtime contract:

- Use `--home <dir>` for one invocation, or set `PRINTING_PRESS_GOLDEN_HOME=<dir>` to relocate all four path kinds under one root.
- Use per-kind env vars only when a specific kind must diverge: `PRINTING_PRESS_GOLDEN_CONFIG_DIR`, `PRINTING_PRESS_GOLDEN_DATA_DIR`, `PRINTING_PRESS_GOLDEN_STATE_DIR`, `PRINTING_PRESS_GOLDEN_CACHE_DIR`.
- Resolution order is per-kind env var, `--home`, `PRINTING_PRESS_GOLDEN_HOME`, XDG (`XDG_CONFIG_HOME`, `XDG_DATA_HOME`, `XDG_STATE_HOME`, `XDG_CACHE_HOME`), then platform defaults.
- `config` contains settings like `config.toml` and profiles. `data` contains `credentials.toml`, `data.db`, cookies, and auth sidecars. `state` contains persisted queries, jobs, and `teach.log`. `cache` contains regenerable HTTP/cache files.
- Stored secrets live in `credentials.toml` under the data dir. Existing legacy `config.toml` secrets are read for compatibility and leave `config.toml` on the first auth write.
- Run `printing-press-golden-pp-cli doctor --fail-on warn` to surface path and credential-location warnings. `agent-context` exposes a schema v4 `paths` block for agents that need the resolved dirs.
- For MCP, pass relocation through the MCP host config. The MCP binary does not inherit CLI flags:

  ```json
  {
    "mcpServers": {
      "printing-press-golden": {
        "command": "printing-press-golden-pp-mcp",
        "env": {
          "PRINTING_PRESS_GOLDEN_HOME": "/srv/printing-press-golden"
        }
      }
    }
  }
  ```

Fleet precedence: an inherited per-kind env var overrides an explicit `--home` for that kind. Use `PRINTING_PRESS_GOLDEN_HOME` or per-kind vars as durable fleet levers, and use `--home` only for a single invocation. Relocation is not reversible by unsetting env vars; move files manually before clearing `PRINTING_PRESS_GOLDEN_HOME`, or `doctor` will not find credentials left under the former root.

Local data is unencrypted and relies on OS account permissions plus disk encryption. Reads in the default `--data-source auto` mode are written to the SQLite store; GET responses are cached for five minutes under the cache dir. `local-data purge` previews what it would erase (store files, response cache, learn journal) and deletes only with `--yes`; it is not exposed over MCP. `PRINTING_PRESS_GOLDEN_NO_LOCAL_DATA=1` disables the response cache and store writes, turns `auto` reads into live reads, and blocks `sync` and `workflow archive`; `--data-source local` still reads an existing store, and `PRINTING_PRESS_GOLDEN_DATA_SOURCE` sets the `--data-source` default.

## Automatic learning

This CLI journals every invocation and learns from it: `recall` returns stored answers, playbooks, and auto-derived candidates; `teach` records your final answer. Pass the user's question to `printing-press-golden-pp-cli recall --agent` before discovery as an argv or MCP argument, never spliced into shell text, and `teach` the answer afterward.

Read [references/automatic-learning.md](references/automatic-learning.md) before you act on a `recall` response, run `teach`, `teach-playbook`, `playbook amend`, or `learnings confirm`/`reject`, or answer a question about this CLI's learnings. It holds the recall envelope, the decision tree, warning meanings, the teach and playbook contracts, and PII rules. If the file is missing, `printing-press-golden-pp-cli agent-context` carries the core rules under `learn_protocol`.

Disable with `--no-learn` on one command or `PRINTING_PRESS_GOLDEN_NO_LEARN=true` for the environment.

## Agent Feedback

When you (or the agent) notice something off about this CLI, record it:

```
printing-press-golden-pp-cli feedback "the --since flag is inclusive but docs say exclusive"
printing-press-golden-pp-cli feedback --stdin < notes.txt
printing-press-golden-pp-cli feedback list --json --limit 10
```

Entries are stored locally as `feedback.jsonl` under the resolved data dir. They are never POSTed unless `PRINTING_PRESS_GOLDEN_FEEDBACK_ENDPOINT` is set AND either `--send` is passed or `PRINTING_PRESS_GOLDEN_FEEDBACK_AUTO_SEND=true`. Default behavior is local-only.

Write what *surprised* you, not a bug report. Short, specific, one line: that is the part that compounds.

## Output Delivery

Every command accepts `--deliver <sink>`. The output goes to the named sink in addition to (or instead of) stdout, so agents can route command results without hand-piping. Three sinks are supported:

| Sink | Effect |
|------|--------|
| `stdout` | Default; write to stdout only |
| `file:<path>` | Atomically write output to `<path>` as a private 0600 file (exclusive randomly named temp in the destination directory, then rename; a planted symlink is not followed). Binary-response commands write decoded payload bytes (not the base64 JSON envelope) and print a small JSON receipt on stdout; `--json`/`--csv` do not refuse when this sink is set. |
| `webhook:<url>` | POST the output body to the URL (`application/json`). Redirects are not followed; a 3xx response fails the delivery and the body is not sent to the `Location`. |

Unknown schemes are refused with a structured error naming the supported set. Webhook failures, including redirects, return non-zero and log the URL and HTTP status on stderr.

## Named Profiles

A profile is a saved set of flag values, reused across invocations. Use it when a scheduled or recurring agent reuses the same saved flags while providing different input each run.

```
printing-press-golden-pp-cli profile save briefing --json
printing-press-golden-pp-cli --profile briefing currencies --x-api-version 2026-04-01
printing-press-golden-pp-cli profile list --json
printing-press-golden-pp-cli profile show briefing
printing-press-golden-pp-cli profile delete briefing --yes
```

Explicit flags always win over profile values; profile values win over defaults. `agent-context` lists all available profiles under `available_profiles` so introspecting agents discover them at runtime.

## Exit Codes

| Code | Meaning |
|------|---------|
| 0 | Success |
| 2 | Usage error (wrong arguments) |
| 3 | Resource not found |
| 4 | Authentication required |
| 5 | API error (upstream issue) |
| 6 | Partial failure |
| 7 | Rate limited (wait and retry) |
| 10 | Config error |

## Argument Parsing

Parse `$ARGUMENTS`:

1. **Empty, `help`, or `--help`** → show `printing-press-golden-pp-cli --help` output
2. **Starts with `install`** → ends with `mcp` → MCP installation; otherwise → see Prerequisites above
3. **Anything else** → Direct Use (execute as CLI command with `--agent`)

## MCP Server Installation

Install the MCP binary from this CLI's published public-library entry or pre-built release, then register it:

```bash
claude mcp add printing-press-golden-pp-mcp -- printing-press-golden-pp-mcp
```

Verify: `claude mcp list`

For a remote host, `printing-press-golden-pp-mcp --transport http` requires `PRINTING_PRESS_GOLDEN_MCP_HTTP_TOKEN` set to at least 32 characters (callers send `Authorization: Bearer <token>`; `openssl rand -hex 32` prints 64 hex characters and meets that minimum), binds `127.0.0.1:7777` by default, and needs `--tls-cert`/`--tls-key` for any non-loopback `--addr`. Requests with no `Origin` header are accepted. Loopback origins are accepted; any other `Origin` is refused unless listed in `PRINTING_PRESS_GOLDEN_MCP_HTTP_ALLOWED_ORIGINS` (comma-separated `scheme://host[:port]` values). Behind a same-machine reverse proxy (Tailscale Funnel, cloudflared), list its public hostnames in `PRINTING_PRESS_GOLDEN_MCP_HTTP_ALLOWED_HOSTS` (comma-separated bare hostnames) or every proxied request gets `403 invalid Host header`. `PRINTING_PRESS_GOLDEN_MCP_READ_ONLY=1` drops mirrored write commands (local-write commands that only touch the CLI's own learn store stay) and makes the raw execute tool refuse state-changing calls.

## Direct Use

1. Check if installed: `which printing-press-golden-pp-cli`
   If not found, offer to install (see Prerequisites at the top of this skill).
2. Match the user query to the best command from the Unique Capabilities and Command Reference above.
3. Execute with the `--agent` flag:
   ```bash
   printing-press-golden-pp-cli <command> [subcommand] [args] --agent
   ```
4. If ambiguous, drill into subcommand help: `printing-press-golden-pp-cli <command> --help`.

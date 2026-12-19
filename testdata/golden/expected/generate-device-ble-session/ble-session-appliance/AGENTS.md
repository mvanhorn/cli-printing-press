# BLE Session Appliance Printed CLI Agent Guide

This directory is a generated `ble-session-appliance-pp-cli` BLE device CLI. It was produced by [CLI Printing Press](https://github.com/mvanhorn/cli-printing-press), so treat systemic fixes as upstream Printing Press fixes first. Keep local edits narrow and document why a generated-tree patch belongs here.

## Local Operating Contract

This file is for agents changing this CLI's source. Build and test here, then run that binary:

```bash
go build -o ./ble-session-appliance-pp-cli ./cmd/ble-session-appliance-pp-cli
go test ./...
./ble-session-appliance-pp-cli doctor --json
./ble-session-appliance-pp-cli capabilities --json
```

Leave any installed `ble-session-appliance-pp-cli` on `PATH` unused. `doctor` and `capabilities` without `--live` report compile-time and protocol metadata only: they do not open the user cache and they do not actuate the device. Pass `--live`, or build with `-tags ble_live`, only when the task requires the physical device.

`doctor` reports whether live BLE is compiled in, the active verify/dogfood state, the device's service UUIDs, and any operating quirks or proven workflows synthesized from the device's protocol sources. `capabilities` lists every telemetry field and command, including commands withheld from the callable surface and why.

This CLI is **replay-backed by default**: `status`, `telemetry`, and command runs return generated/captured values and never touch hardware. Contacting the physical device requires both a `--live` flag and a binary built with the live BLE backend:

```bash
go build -tags ble_live -o ./ble-session-appliance-pp-cli ./cmd/ble-session-appliance-pp-cli
./ble-session-appliance-pp-cli status --live --json
```

The default build links no BLE stack (pure-Go, no CGO). `scan` and any `--live` operation are no-ops without `-tags ble_live`.

Telemetry and session files are created under `os.UserCacheDir` unless relocated. On Linux that is `$XDG_CACHE_HOME` when set, otherwise `$HOME/.cache`. On macOS it is `$HOME/Library/Caches`. On Windows it is `%LocalAppData%`. Point the variable this operating system reads at an empty directory before those commands.

Telemetry commands take `--store <file>` (a jsonl path) and then skip the user cache for that file.

The session runtime directory still follows `os.UserCacheDir`.

Inspect any command's help and prefer a dry run before a physical-effect command:

```bash
./ble-session-appliance-pp-cli <command> --help
./ble-session-appliance-pp-cli <command> --dry-run --json
```

Commands with a `physical-effect` or `configuration-risk` safety class require `--confirm-physical-effect` (or `--dry-run` to preview). Add `--json` for machine-readable output.

## Release Ledger

`CHANGELOG.md` and `.printing-press-release.json` are the public library's per-CLI release ledger. Fresh prints carry an unstamped runtime version such as `0.0.0-dev`; the final `YYYY.M.N` CLI release version is assigned only after a publish PR merges in `mvanhorn/printing-press-library`. Do not hand-bump those files or edit `var version = ...` for release bookkeeping; preserve existing ledger files on reprint and let the library workflow stamp the next release.

## Local Customizations

The default (no-codec) runtime is Tier-1: it writes captured command payloads verbatim and surfaces raw telemetry frames. To drive a device whose protocol needs framing, scaling, checksums, or parameterized values, extend the CLI **without editing generated files**:

- Implement `device.DeviceCodec` in an operator-owned file and register it from an `init` function (`codec = myCodec{}`). It encodes command payloads and decodes telemetry frames.
- Add hand-authored commands via the additive `registerNovelCommand` hook in package `cli`: each preserved-across-regen file registers its own callback from `init`, adding commands built on `device.Dial` + `device.Link` for stateful, held-connection choreography without replacing another extension.

Record each customization as one file per patch under `.printing-press-patches/` at this CLI's root (parallel to `.printing-press.json`). Regen and publish-validate read those records and fail closed when a recorded file or call site is gone, or when a file a record says was removed is present again, so a dropped customization cannot ship as if it were still applied. One file per patch (`.printing-press-patches/<id>.json`) means two concurrent PRs never conflict on patch metadata.

Minimum shape:

```json
{
  "schema_version": 2,
  "id": "short-identifier",
  "applied_at": "YYYY-MM-DD",
  "base_run_id": "<copy from .printing-press.json>",
  "base_printing_press_version": "<copy from .printing-press.json>",
  "summary": "What changed (one sentence).",
  "reason": "Why this customization was needed (one or two sentences).",
  "files": ["internal/cli/novel_ops.go"],
  "validated_outcome": "Optional: non-obvious test result that confirms the fix."
}
```

A patch that deletes a generated file lists that path in `removed_files` instead of `files`. The path must stay absent.

Use `deferred_to_upstream` when a local patch is a temporary bridge for behavior the Printing Press should eventually generate correctly (a missing codec idiom, a quirk the generator could auto-handle). Search `mvanhorn/cli-printing-press` issues first; reuse a matching issue or open one, then set `upstream_issue` so the next regen knows what must supersede the patch:

```json
{
  "schema_version": 2,
  "id": "temporary-bridge",
  "summary": "What changed (one sentence).",
  "reason": "Why this customization was needed (one or two sentences).",
  "files": ["internal/cli/novel_ops.go"],
  "validated_outcome": "Optional: non-obvious test result that confirms the fix.",
  "deferred_to_upstream": [
    {
      "feature": "Generator behavior or device-protocol capability that should eventually supersede this patch",
      "reason": "Why the local patch is temporary or device-specific"
    }
  ],
  "upstream_issue": "https://github.com/mvanhorn/cli-printing-press/issues/<n>"
}
```

These entries are an **index of customizations**, not a second copy of the diff. Diffs live in `git`; the directory is what tells the next agent (or regeneration tooling) what was customized and why. Keep `summary` and `reason` short.

For install, longer product guidance, and the command surface, read `README.md` and `SKILL.md`. This file intentionally stays small so repo-local agents get invariant local guidance without duplicating the generated docs.

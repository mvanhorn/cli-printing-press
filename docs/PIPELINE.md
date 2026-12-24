# The Printing Press Pipeline

This document is the portable contract for the 9-phase generation pipeline the Printing Press runs when producing a CLI for an API. It describes what each phase consumes, what it produces, what gates it has to pass, and what artifacts it leaves behind. Everything here is implementation-agnostic: anyone porting this flow to another tool, another language, or another agent host should be able to follow this document without reading the Go source.

## Two views of the same work

The Printing Press has a fast path and a managed path.

The fast path is the `/printing-press` skill. It runs the flow end to end in one session, produces a CLI plus an MCP server, and reports back. The high-level step list lives in `README.md` under "How It Works."

The managed path is the 9-phase pipeline. It breaks the same work into phases the user can stop at, resume, re-run, and inspect. Each phase has its own plan file, its own artifacts directory, and its own gate. This is what `printing-press print` creates. It is also how this contract should be read: the fast path compresses these phases, it does not replace them.

Both paths converge on the same quality bar. A CLI produced by the fast path should score the same as one produced by the managed path.

## Phase order

    preflight  ->  research  ->  scaffold  ->  enrich  ->  regenerate  ->  review  ->  agent-readiness  ->  comparative  ->  ship

Phase names and ordering are defined in `internal/pipeline/state.go` (`PhaseOrder`). Phase numbering for plan-file prefixes lives in the same file (`phaseNumber`) and uses gaps (0, 10, 20 ...) so future phases can slot in without renaming existing files. The per-phase seed plans that describe each phase to the operator live in `internal/pipeline/seeds.go`.

## Shared run directory layout

Every managed run gets three sibling directories under the run root:

- `pipeline/`  per-phase plan files, `state.json`, and phase-produced JSON artifacts
- `research/`  research-phase artifacts and discovery snapshots
- `proofs/`    review-phase artifacts: dogfood, verification, scorecard

The working CLI tree lives separately under the API's output directory until `ship` promotes it.

`pipeline/state.json` records run identity (`api_name`, `run_id`, working-directory pointers) and optional operator inputs that later phases cannot recover from the archived spec. `category` is the public-library slug from `generate --category`. Ship/promote copies it into `.printing-press.json`. A missing category still promotes, with a warning. The research-directory `state.json` may carry the same `category` so generate can persist it before a runstate working dir exists.

### Which run `lock promote` uses

In-place `lock promote --dir <working-dir>` loads the run that supplies promotion proofs with `FindStateByWorkingDir` (`internal/pipeline/state.go`). The path is made absolute. Candidates are readable `state.json` files under `.runstate/<scope>/runs/` in the current scope and in every scope, limited to runs whose effective working directory equals that path (`working_dir`, otherwise `output_dir`). Unreadable or unparsable state files are ignored. An empty `run_id` or `scope` is filled from the state file's path.

When several runs share the directory:

1. A current-run pointer in the current scope (`current/<api>.json`) whose `state_path` is one of those candidates wins. Pointers that do not parse, have an empty `state_path`, or name a run for another directory are ignored. Pointers stored under a different scope are not consulted. If several current-scope pointers match, the latest `updated_at` wins; equal timestamps use the recency order below.
2. Otherwise the newest candidate wins: later `started_at`, then later `state.json` modification time, then the lexicographically greater `run_id`, then the lexicographically greater state path. A zero `started_at` loses to any timestamp.

That run's id is the one promote checks. Phase 5 markers are read, in order, from `<working-dir>/.manuscripts/<run_id>/proofs`, the published manuscripts tree for the API name, the published manuscripts tree for the CLI name, and that run's runstate `proofs/` directory. Missing directories are skipped, and a failing marker does not block a later candidate; the first passing marker satisfies the gate. The same run's runstate `proofs/`, `research/`, and `discovery/` are copied into the promoted tree's `.manuscripts/<run_id>/` where the working tree does not already have them.

If no candidate matches, promote uses a minimal state. A run for the CLI's API name is borrowed when one can be loaded: the current scope's pointer for that name when its state file exists, otherwise the current-scope run for that name with the latest `state.json` modification time (runs excluded from current resolution are skipped), otherwise a legacy state file. The borrowed run's id and scope select the proofs; the caller's directory stays the copy source. With no recoverable run id, the Phase 5 gate and the manuscript copy are skipped.

The source fingerprint on the Phase 5 marker hashes Go sources, `go.mod`, `go.sum`, and spec files in the working tree (`internal/pipeline/source_fingerprint.go`). Before hashing, the string token of a single-line package-level `var version = "..."` in `internal/cli/root.go`, `internal/cli/version.go`, or `cmd/<name>-pp-mcp/main.go` is replaced with a fixed placeholder. That is the literal `lock promote` copies from a stamped library, and it is build-time data. Every other byte in those files, including the rest of that line, still changes the fingerprint. A marker recorded before the placeholder still matches the tree it was recorded on. The tree root stays in the fingerprint when it is itself a module or a git checkout. A nested directory is omitted when it is a separate tree: a regular `go.mod` file, or a `.git` checkout (a `gitdir:` file, or a `.git` directory whose `HEAD` is a regular file containing a ref or a 40- or 64-character commit id). Directories named `.git`, `.manuscripts`, and `.printing-press` are always omitted. A symlink `.git`, or a `go.mod` that is not a regular file, does not mark a separate tree.

## Phase status model

Every phase has two orthogonal status fields:

| Field | Values |
|-------|--------|
| `Status`     | pending, planned, executing, completed, failed |
| `PlanStatus` | seed, expanded, completed |

`Status` tracks the execution state of the phase. `PlanStatus` tracks the state of the phase's plan file: a freshly-initialized phase has a `seed` plan; once expanded by the planner it becomes `expanded`; once the phase finishes it becomes `completed`. Both are defined in `internal/pipeline/state.go`.

`LoadState` and `save()` defensively initialize the on-disk `phases` map to an empty object when it is unmarshaled as nil. Phase names, ordering, transitions, and the version-migration semantics described in this document are unaffected by that guard.

## Phases

Each phase below lists four fields: what it consumes, what it produces, what gates it must pass, and which artifacts it leaves on disk.

### 1. preflight

Purpose: confirm the local environment and the source inputs are fit for a pipeline run.

Inputs:
- Operator intent (API name, spec source)
- Local Go toolchain
- Printing Press binary

Outputs:
- Verified Go environment
- Verified printing-press binary
- Downloaded and validated OpenAPI spec for the target API
- `conventions.json` in the pipeline directory

Gates:
- Spec parses cleanly as OpenAPI 3.0+ (or the configured alternate format)
- printing-press binary version is recent enough for the pipeline features in use

Artifacts:
- `pipeline/conventions.json`
- Downloaded spec under the research directory

### 2. research

Purpose: discover and score the existing CLI landscape for the target API before committing to generation.

Inputs:
- Validated spec URL from preflight

Outputs:
- `research.json` in the pipeline directory with:
  - Discovered alternative CLIs (name, URL, language, stars)
  - Novelty score (1-10)
  - Recommendation: `proceed`, `proceed-with-gaps`, or `skip`
  - Gap analysis: what alternatives miss
  - Pattern analysis: what alternatives do well

Gates:
- If the novelty score is 3 or lower, the phase flags "an official or mature CLI already exists; consider whether this CLI adds value." The operator can still proceed.

Artifacts:
- `pipeline/research.json`
- Any competitor-identification notes under the research directory

### 3. scaffold

Purpose: generate the first working CLI from the validated spec.

Inputs:
- `conventions.json` from preflight
- Validated spec URL and downloaded spec source

Outputs:
- Generated CLI source tree under the API's output directory
- Root `AGENTS.md` operating guide for shell agents working inside the generated CLI tree
- Working CLI binary for the target API

Freshness ownership:
- Store-backed CLIs that opt into `cache.enabled` get a generated command-path freshness registry. Generated syncable resource read commands are registered automatically; hand-authored commands must opt in explicitly with command-path coverage.
- `--data-source auto` may run a bounded pre-read refresh for registered paths. `--data-source local` never refreshes. `--data-source live` reads the API and must not mutate the local store.
- Freshness metadata belongs in the existing JSON provenance envelope at `meta.freshness`. It describes current-cache freshness for the covered path only; it must not be described as full historical backfill or API-specific enrichment.

Gates:
- The [generator quality gates](../internal/generator/validate.go) all pass. They cover dependency resolution and version floors, fresh generated tests, default-mode `govulncheck`, `go vet`, builds, and the binary's `--help`, `version`, and `doctor` commands. After a cured gate failure, `cli-printing-press validate --dir <cli>` re-runs the same gates and refreshes `validate_gate_failure`.

Artifacts:
- Full CLI source tree in the output directory
- Compiled binary

### 4. enrich

Purpose: capture the spec enrichments missed by the first generation pass, without editing the source spec directly.

Inputs:
- `conventions.json` from preflight
- Scaffold-generated CLI in the output directory

Outputs:
- `overlay.yaml` in the pipeline directory
- At least one verified enrichment over the source spec
- Overlay content valid for downstream merge

Gates:
- Overlay merges cleanly against the source spec (checked in the regenerate phase before merge is committed)

Artifacts:
- `pipeline/overlay.yaml`

### 5. regenerate

Purpose: merge the enrichments into the source spec and regenerate the CLI without losing quality.

Inputs:
- `overlay.yaml` from enrich
- Original scaffolded CLI in the output directory

Outputs:
- Merged spec artifact
- Re-generated CLI in the output directory

Gates:
- Overlay merge completes without conflicts
- The generator quality gates pass again after regeneration.

Artifacts:
- Merged spec (format follows the source spec)
- Updated CLI source tree and binary

### 6. review

Purpose: evaluate the regenerated CLI with one shipcheck block - dogfood, runtime verification, and scorecard together.

Inputs:
- Working CLI binary from regenerate (or from scaffold if regenerate was skipped)
- Spec used to generate the CLI

Outputs:
- `dogfood-results.json` in the pipeline directory
- `verification-report.json` in the output directory
- `scorecard.md` in the pipeline directory
- `review.md` summarizing the combined shipcheck result

Gates:
- Dogfood: structural checks (path validity, auth, dead flags, wiring, MCP surface parity) pass at the configured tier. The `mcp_surface_parity` check requires generated MCP files to use the runtime Cobra-tree mirror; stale static novel-feature lists fail with a `printing-press mcp-sync <cli-dir>` remediation.
- Verify: runtime behavioral checks against the real API or a mock server return PASS (or WARN after an auto-remediation pass)
- Scorecard: overall grade clears the operator's configured threshold. Tier-1 dimensions include three MCP-shape dimensions (`mcp_remote_transport`, `mcp_tool_design`, `mcp_surface_strategy`) added in the April 2026 MCP production-readiness pass — opt-in via the `(score, bool)` pattern so CLIs without the relevant surface remain unscored.

Artifacts:
- `pipeline/dogfood-results.json`
- `proofs/verification-report.json`
- `pipeline/scorecard.md`
- `pipeline/review.md`

### 7. agent-readiness

Purpose: run the `compound-engineering:cli-agent-readiness-reviewer` against the generated CLI and apply its recommended fixes in a severity-gated loop (two passes at most).

Inputs:
- Runtime verification results from review
- Working CLI binary in the output directory

Outputs:
- Reviewer scorecard across seven principles and three severities
- Fix implementation log (which fixes were applied, which were skipped or reverted)
- Phase verdict: `Pass`, `Warn`, or `Degrade`
- `pipeline/agent-readiness.md` with a parseable `Phase verdict: Pass|Warn|Degrade` line and remaining Blocker/Friction findings as bullets or table rows

Gates:
- `Pass` - zero Blockers and zero Frictions
- `Warn` - Frictions remain but no Blockers
- `Degrade` - Blockers remain; phase fails

Artifacts:
- `pipeline/agent-readiness.md`
- Fix log in the pipeline directory

### 8. comparative

Purpose: score the generated CLI against the discovered alternatives on six dimensions.

Inputs:
- `research.json` from research
- `dogfood-results.json` from review
- Working CLI binary

Outputs:
- `comparative-analysis.md` in the pipeline directory with:
  - Score table (this CLI vs each alternative, 100 points maximum)
  - Gap summary
  - Advantage summary
  - Ship recommendation: `ship`, `ship-with-gaps`, or `hold`

Scoring dimensions:

| Dimension          | Points | How measured                                          |
|--------------------|--------|-------------------------------------------------------|
| Breadth            | 20     | Command count ratio vs the best alternative          |
| Install friction   | 20     | Single binary = 20, clone+build = 15, runtime = 10   |
| Auth UX            | 15     | env var + config = 15, env only = 10, manual = 5     |
| Output formats     | 15     | 5 per format (JSON, table, plain)                    |
| Agent friendliness | 15     | `--json` (5) + `--dry-run` (5) + non-interactive (5) |
| Freshness          | 15     | under 30d = 15, under 90d = 10, under 1yr = 5, older = 0 |

Gates:
- Ship recommendation is `ship` or `ship-with-gaps` (hold fails the phase)

Artifacts:
- `pipeline/comparative-analysis.md`

### 9. ship

Purpose: package the generated CLI output and produce the final handoff report.

Inputs:
- Review score and `review.md` from the review phase
- Agent-readiness verdict from `agent-readiness.md`
- Working CLI binary ready for handoff

Outputs:
- Git repository initialized in the output directory
- Morning report written in the pipeline directory
- `.printing-press.json` provenance manifest at the CLI's root

Gates:
- All prior phases are `completed`
- `agent-readiness.md` reports `Pass`, unless a maintainer records an explicit override in the handoff
- Output directory contains a valid CLI source tree and compiled binary

Artifacts:
- Initialized git repo in the output directory
- Morning report in the pipeline directory
- Provenance manifest at the CLI root

## Related flows

Two other Printing Press entrypoints run flows that share structure with the managed pipeline:

- `printing-press run` drives `MakeBestCLI` in `internal/pipeline/fullrun.go`. It compresses the full flow into one call and reports a single `FullRunResult`. Its internal step list (research, generate, polish, coverage, dogfood, verification, workflow-verify, scorecard, fix plans, publish) maps to the managed phases but does not use the phase state machine.
- The `/printing-press` skill executes 21 files under `skills/printing-press/phases/` keyed by filename stems (`10-generate`, not "Phase 2"). Receipts start at `02-run-initialization`. The Phase 0..5 diagram in `README.md` is a compression map of that workflow, not the receipt IDs.

Both flows should produce artifacts that match the shape described here for the phases they cover.

## Shipcheck and phase gates

The `review` phase is where the shipcheck block runs - dogfood, verify, and scorecard together. These three checks also exist as standalone subcommands (`printing-press dogfood`, `printing-press verify`, `printing-press scorecard`) for operators who want to re-run a single check without advancing the pipeline. See `AGENTS.md` glossary entries for `dogfood`, `verify`, `scorecard`, and `shipcheck` for the canonical definitions.

## Keeping this document in sync

Phase names, ordering, and numbering are authoritative in `internal/pipeline/state.go`. Per-phase intent, inputs, outputs, and pointers are authoritative in `internal/pipeline/seeds.go`. Working-directory run selection for `lock promote` is `FindStateByWorkingDir` in the same file. The source-fingerprint walk those proofs compare against is `CaptureSourceFingerprint` in `internal/pipeline/source_fingerprint.go`. When those files change, update this document in the same PR. A future follow-up may generate this document from those sources automatically.

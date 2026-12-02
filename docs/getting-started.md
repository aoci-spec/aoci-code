# Getting Started

AOCI-CODE gives an AI Agent a maintained Cognition Layer for your repository:
a governed, Git-reviewable index of what each file is responsible for, what it
depends on, which contracts it exposes, and what must not be broken. The first
week has three steps: install and initialize, connect your Agent and build the
index, then keep it aligned as part of every task.

AOCI-CODE is not an AI Agent, RAG replacement, AST replacement, CodeGraph
replacement, vector database, daemon, or cloud service. Agents and structural
tools still read real source and tests; AOCI-CODE lets them reuse
repository-level understanding and governs candidate cognition before it
becomes formal. Public command and write classes are defined by the
[`AOCI-CODE CLI Runtime Contract`](../spec/public/aoci-code-cli-runtime-v1.txt).

## Step 1: install and initialize (day one)

Install a released binary following [`install.md`](install.md), or build from
source:

```bash
git clone https://github.com/aoci-spec/aoci-code.git aoci-code
cd aoci-code
go mod verify
mkdir -p build
make build
./build/aoci --version
```

Copy the binary to a stable absolute path; the MCP configuration written in
the next step points at it.

Initialize your repository, or a copy of
[`examples/minimal-repository`](../examples/minimal-repository) outside this
checkout if you want to try things first:

```bash
aoci --repo . init --locale en-US --agent codex
aoci --repo . scan
```

`init` creates Root, Meta, and an empty Code Volume, installs the repository
`AGENTS.md` block, and with `--agent` registers the MCP server for that host.
It never invents repository semantics. `scan` is not optional: it establishes
the governed Baseline that every later step binds to. Without it the Guide
reports `blocked` with a `baseline_missing` stop, and no authoring path exists
yet. Fresh initialization uses Code-only Cognition Volumes. Database stays
absent until you declare a source. The scope proposal in `init` describes
the tree before initialization writes. The round estimate in `init` and
the one in `scan` include generated files such as `AGENTS.md`,
`.gitattributes`, and the root `.gitignore` when the final rules put them
in the Index role.

`init` reports how many files need a Code Entry and estimates the Maintain
rounds for one session and for the configured number of sessions authoring
at once. A repository set to one batch gets a preview of four sessions.
Read that estimate before `scan`. On a large repository, `init` prints
the exclusion command to start with a smaller scope. After the first scan,
use the [Managed Scope workflow](managed-scope-and-budget.md#container-directories-and-progressive-onboarding)
to change that scope.

`aoci --help` lists the five everyday commands first: `init`, `scan`, `mcp`,
`verify`, and `check`. Everything else sits under Additional Commands and is
explained by `aoci <command> --help`.

## When the repository already has an index

A clone of a repository that carries `aoci.txt`, `aoci.meta.txt`,
`aoci.code.txt`, and `.aoci/baseline.json` has the index as it is. Every Entry
is bound to a repository-relative path and a source digest, nothing in the
formal assets names a machine or a directory, and a checkout at any path reads
them unchanged. Do not run `scan`: the Baseline is committed, and `scan`
refuses to replace one that exists. What a clone lacks is the host
integration, which is machine-bound and ignored by Git, so run `init` once for
your host:

```bash
aoci --repo . init --agent codex
```

On a repository that has an index, `init` leaves the formal assets alone and
writes only the host configuration for this machine. Reload the MCP server in
your host, and your first session starts with the complete `aoci_overview`
described in Step 2, like every session after it.

## Step 2: connect your Agent and build the index (days two and three)

Open the repository in Codex, Claude Code, Cursor, or another MCP-capable
host; `init --agent` already registered `aoci mcp` for it, and
[`agent-integrations.md`](agent-integrations.md) covers the other hosts and
the data-flow boundaries. The host's model does the authoring; AOCI-CODE
issues, validates, binds, and records it. Nothing leaves the machine and no
model client is involved.

In this layout the host follows the live Guide,
calls ordinary no-argument `aoci_maintain`, submits every candidate in the
complete current machine-issued batch through `aoci_update_entry`, and
continues according to the tool's result. Each batch is machine-issued, bound
to source digests, and applied atomically. When the final batch reports
alignment, its `terminal_proof` closes the build, and later sessions start with
one `aoci_overview` that delivers the complete index and checks that the model
assimilated it.

Commit the formal assets with your code: `aoci.txt`, `aoci.meta.txt`,
`aoci.code.txt`, and the files `.aoci/.gitignore` lets through
(`baseline.json`, `config.json`, and `curation.json` when it exists). Runtime
state under `.aoci` stays ignored. The index is reviewed in Git like code, and
a clone gets the same cognition without rebuilding it.

Without a host model in the loop, scanning, status, validation, querying, and
CI still run deterministically; only semantic generation needs the Agent.

### Build Code batches in parallel

On the first scan, use `aoci --repo . scan --json` to see
`authoring_estimate.rounds` for a single session and `parallel_rounds` for
`parallel_batches` authoring sessions. `source_lines` estimates the amount
of source the Agent will read. Use these figures to plan the build.

When Maintain lists additional batches in `code_plan.siblings`, a Host
with subagents can assign each listed batch to a separate subagent while it
authors its current batch. Each subagent fetches its assigned batch with
`aoci_maintain`, passing the issued `batch_id` and
`include_instructions: true`, then authors and submits the complete batch.
Authoring can overlap, and Apply serializes the formal writes. Let every
issued sibling finish before the next round. `remaining` counts work yet
to be issued and can reach zero while a sibling is still in flight.
A Host working in one session submits the current batch and calls
`aoci_maintain` again.

In Codex, ask for subagents explicitly.

> Build the AOCI index following the live Guide. Spawn one subagent for
> each sibling batch listed by Maintain and author the lead batch here.
> Have each subagent follow Maintain's instructions for its assigned
> batch. Wait for the sibling results and continue until the final Apply
> reports alignment.

See [the Volumes guide](cognition-volumes.md#daily-governance) for the full
workflow and [the troubleshooting guide](troubleshooting.md#initial-cognition-authoring-is-unexpectedly-slow)
to compare AOCI call time with time spent in the Host and model.

## Step 3: keep it aligned (every task from then on)

An index is worth only as much as its alignment with the code. Close every
task the same way: the Agent runs `aoci_maintain` once after the files reach
their final state, authors the candidates it is issued, and proves alignment:

```bash
aoci --repo . verify
aoci --repo . check
```

`verify` reports the governance state, names the files behind each finding,
and says what to do next; `check` is the pre-commit gate and lists the same
files when it fails. Neither changes the formal index or Baseline, though both
may append local audit evidence when Ledger is enabled. `status` shows a
compact alignment readout at any time, and `check` run in CI catches an index
that drifted from the code before it merges. The repository `AGENTS.md` carries the same closing
rule for the Agent, so a host that reads it closes tasks this way on its own.

`status --deep` is a Legacy-only read command, and `index score` reads both
layouts as a quality readout. A Legacy single-file repository is read-only
since 0.2.0 and migrates with `aoci cognition onboard start --json`; see
[`upgrading.md`](upgrading.md).

## Record a design decision

Keep the context and trade-offs in a versioned architecture decision record
(ADR). For example, create `docs/decisions/0001-preserve-tenant-overrides.md`:

```markdown
# Preserve tenant overrides during upgrades

**Status** Accepted

## Context

Replacing defaults during an upgrade also discarded tenant overrides.

## Decision

Merge new defaults beneath explicit tenant overrides.

## Trade-off

Upgrades must verify which setting wins when both define it.

## Evidence

See `internal/settings/merge.go`. Link the implementing commit and
the regression test when they are available.
```

Use `aoci scope explain docs/decisions/0001-preserve-tenant-overrides.md` to
check that the ADR has the `index` role. If it needs to be admitted, follow
[Managed Scope](managed-scope-and-budget.md). Review the ADR in Git with its
implementation. After the files settle, let `aoci_maintain` issue candidates
and submit each complete batch through `aoci_update_entry`. Give the ADR
Entry an `F` summary such as `Records the decision to preserve tenant overrides
during upgrades`. When the decision is needed to safely change
`internal/settings/merge.go`, the code Entry's `R` can include
`code:docs/decisions/0001-preserve-tenant-overrides.md`. Keep any still-relevant
strong relations. Historical rationale belongs in the ADR.
[FRAS v2](../spec/public/aoci-object-fras-v2.txt) reserves `S` for current
constraints that are hard to infer and matter to a safe change.

In a later session, establish cognition as in Step 2. To investigate this
file, call `aoci_get_entries` with `{"paths":["internal/settings/merge.go"]}`
and read its `R` field. Open `docs/decisions/0001-preserve-tenant-overrides.md`
from the repository root to read the original reasoning. To start with a
topic, call `aoci_search` with `{"scope":"code","keyword":"tenant overrides"}`.
The search matches Entry text. Find the ADR Entry and open its source file.

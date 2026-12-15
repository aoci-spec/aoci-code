# Troubleshooting

## Confirm the executable actually in use

Record the absolute path, `aoci --version`, and file SHA-256. For MCP, first
check the server loaded by the current Host and compare `serverInfo.version`.
If the target server is not loaded or an old version remains active, refresh or
reconnect that project's MCP integration, or reopen the project session when
the Host requires it. A matching binary on disk does not prove that the active
server is using those bytes.

The running server also watches its own binary: when the on-disk file no longer
matches what the process started from, `aoci_maintain`, `aoci_rules`, and the
final Overview metadata carry `service_binary_replaced_on_disk: true`. The fact
is advisory only — nothing blocks — and it means exactly one thing: restart the
host MCP integration to load the replaced binary.

## Section roots show an old absolute path

Code Volume section headers such as `===/old/machine/path/project/===` are
historical structural coordinates, not runtime paths. The public index format
defines them that way: after a clone or relocation the formal bytes are
preserved, and every reader derives repository-relative identities from the
invocation root, never from the recorded prefix. An outdated prefix is
harmless to the machine, but a person or a model reading the file sees a
directory that may no longer exist: `aoci index relocate` rewrites every
header to the neutral root `/<repository>` and adds the Meta line that names
it, as one receipted transaction over Meta, Code Volume, and Baseline; commit
the three files together. An index created by 0.2.0 or later records that
root from the start.

A repository whose own path holds a space, `=`, `(`, or `（` shows two spellings
of that prefix: the full one in its root section and a truncated one in every
later section. Every release before 0.2.0 wrote it that way, because the original reading
of a header stops at that character and later sections continue what was read
back. Both resolve to the same repository root, at the origin and in a checkout
elsewhere; do not rewrite the headers by hand to make them match.

An index authored inside a git worktree nested under the primary checkout,
such as `<repo>/.worktrees/wt`, records that worktree as its root. Once the
branch is merged, the primary checkout reads the same bytes with the recorded
root below its own; the reader recognises the family and resolves every Entry
against the recorded root, so the primary checkout, the worktree, and an
unrelated clone all read one index (#77). Releases up to v0.1.0-rc14 filed
every Entry under `.worktrees/wt/` from the primary checkout instead, which
looked like the whole index missing and orphaned at once.

## Maintain or an update stops with `directory_unspellable`

A candidate lives in a directory the index cannot record: its name begins or
ends with whitespace, so no section header for it reads back to the same path,
or, far more rarely, the header it would get already resolves to another
directory of this index. Its Entries would resolve somewhere else, and no edit
to an Entry can change that. `aoci_maintain` finds it before issuing the batch
and answers `stopped` with `next_action: resolve_unspellable_directory` and
`stop` facts that quote the directory (`code_directory_unspellable`); it issues
no candidates, because a model would author the whole batch only for the update
to stop. A caller that submits such a path anyway gets the same `stopped` answer
from `aoci_update_entry`, never `repair_required`.

Two things clear it, and then `aoci_maintain` issues the batch again:

- Rename the directory.
- Take its files out of the index role: with a governed scope rule of kind
  `glob` or `file`, for example `trail /**`, or by listing the exact files under
  `curation_exclude` before the first scan. A `directory`-kind pattern is
  trimmed, so it cannot name a directory with leading or trailing whitespace,
  and a `curation_exclude` entry names a file, never a directory.

`code_root_unspellable` is the same stop for the repository root itself, which
happens only when no part of the root path reads back as a usable root: a
repository directory directly under `/` or a drive root (or under nothing but
such segments) whose name begins with `(`, `（`, `=`, or whitespace. No scope
rule helps there; move or rename the repository directory. A root whose first
segment merely begins with such a character, or that has a segment with leading
or trailing whitespace, is not refused: the index records the part of the path
that a header can carry, and resolves the same way at the origin and in every
checkout.

## Host config points to a moved binary or repository

After the `aoci` binary or the repository moves, host configs written by
`aoci init --agent` keep the old absolute paths: the MCP server fails to start
or launches an older binary. On Volumes v1 repositories (not Legacy single-file
repositories), `aoci doctor` inspects the host MCP config files read-only
(never executing configured commands, ignoring wrapper commands such as
`wsl.exe`, and skipping symlinked or non-regular files with a warning and
remediation) and warns whenever a configured `aoci`/`aoci.exe` command points
to a different binary than the running `aoci`, or uses a bare or relative
command that relies on `PATH`. On Volumes v1 repositories, `doctor` also checks
`AGENTS.md` managed-block drift (including diagnosing a missing
`<!-- aoci:end -->` closing marker without `init` deleting user text) and
legacy root-level `AGENTS.md.backup.*` files. Separately, when a Managed Scope
Baseline is present, `doctor` checks whether the desired Managed Scope policy
or cognition budget identity matches the active Baseline (without walking the
tree, pointing to the running binary's `verify` command when they differ).
OpenCode fails closed on an existing `mcp.aoci` conflict. Follow the
remediation commands printed by `doctor` (which quote the running binary's
absolute path): remove any stale `aoci` entry (`mcpServers.aoci` in
`.mcp.json`, the `[mcp_servers.aoci]` table in `.codex/config.toml`, `mcp.aoci`
in `opencode.json`, and any stale `PreToolUse` command in
`.claude/settings.json`) and re-run
`/absolute/path/to/aoci --repo <root> init --agent <name>` from the new
location.

## AOCI tools appear in unrelated projects

Each `aoci mcp` server is bound to the repository named by its `--repo`
argument. If that server is registered in a Host's user-level or global MCP
configuration, every project may expose the same tools, but those tools still
read and govern the one bound repository.

Remove that global entry and configure AOCI inside the intended project:
`.mcp.json` for Claude Code, `.codex/config.toml` for Codex, `opencode.json` for
OpenCode V1, or `.cursor/mcp.json` for Cursor. `aoci init --agent cursor` prints
the Cursor configuration but does not write it. After moving the entry, refresh
or reopen only the intended project session if its tools have not reloaded.

## MCP closes with EOF

stdio MCP is incremental. Keep stdin open, send `initialize`, wait for its response, send `notifications/initialized`, and only then send requests such as `tools/list`. MCP stdout must contain JSON-RPC only; inspect stderr for diagnostics.

## Verify or Check wrote files

They do not change the formal index or Baseline. With Ledger enabled they may append local audit events, and Verify may write Verify History. Use an isolated copy when an audit requires literally zero filesystem writes.

## Reading what happened from `.aoci/ledger.jsonl`

`result` stays coarse: a Maintain waiting for authoring reads
`repair_required`, and a stopped one reads `error`. Since Ledger schema 9 the
event also says why. `governance_result` is the machine verdict the response
carried (`authoring_required`, `blocked`, `evidence_required`, `aligned`);
`blocker` is the finding that stopped it, such as `observed_pending`,
`scope_change_required`, or `recovery_pending`; `next_action` is the action the
response named; `formal_writes_started` says whether formal assets were
touched; and `batch_id` joins a Maintain to the `update_entries_batch` that
consumed its batch, or to the `update_entries_batch_recover` that reconciled
it when the submitted Entries were already in place, as a resubmission of
unchanged Entries is. A refused candidate reads `result=repair_required`, not
`error`. For `check` and `verify`, `result` means the command ran and
`check_passed` is the verdict, so a failing check is `check_passed=false` with
its exit code. Events written before schema 9 carry none of these fields and
cannot be reclassified.

## Formal Volume Baseline drift

`managed_scope_formal_volume_baseline_drift: <asset>` means Scope Change could
not read a formal cognition asset or its fingerprint differs from the active
Baseline. This can follow an out-of-band edit to a Volume even when its syntax
still passes validation. It is different from an indexed business source
becoming Stale or a desired policy changing. `scope activate` cannot approve
that edit, and `scan --force` is not a recovery override.

Preserve the current formal assets, Baseline, and transaction evidence before
attempting recovery. Check that the named asset is readable, then inspect
`aoci index agent guide --agent <host> --json` for pending Recovery and follow the existing
receipt-specific resume or rollback route in
[Overview refuses on a file under `.aoci/transactions`](#overview-refuses-on-a-file-under-aocitransactions).
Do not discard a
receipt or overwrite its preimage to make activation pass.

If there is no recoverable transaction, use a known matching backup or Git
snapshot: first verify the formal assets and Baseline belong together, then
restore that consistent state and replay the intended changes through the
supported authoring/removal workflow. Preserve any later work separately;
restoring only one file from an unrelated snapshot is not a consistent
recovery. Without a verified matching state, stop for maintainer-reviewed
recovery. Editing Baseline hashes merely accepts unverified bytes and is not
a supported substitute. After recovery, run Verify, Check, and the Guide;
resume any remaining source or policy maintenance from their current results.

For byte-identical orphan Entry lines in different directory sections, the
path-based deletion fix in commit `6b4f0cc` addresses the original refusal
(#117). Use an official release containing that fix when available; manually
deleting lines from a formal Volume can instead create this Baseline drift.

## After merging two branches that both maintained the index

Both branches wrote Entries, so `.aoci/baseline.json` conflicts and often a
Volume does too. Keep one side's index whole and let Maintain re-issue the
rest; never resolve the two files by hand or take them from different sides.

While the merge is open, take the Root, the Meta, every Volume, and the
Baseline from the same side (`HEAD` is the branch you are on, `MERGE_HEAD` the
one being merged):

```bash
git checkout MERGE_HEAD -- aoci.txt aoci.meta.txt aoci.code.txt .aoci/baseline.json
```

Then run `aoci_maintain`. It returns every source the kept side's Entries do
not describe (what the other branch changed or added), and the batch aligns
the repository. Add `aoci.database.txt` when the Root enables a Database
Volume.

Straight after `git merge` reports the conflict, while `.aoci/baseline.json`
still holds conflict markers, Maintain already answers
`volumes_governance_baseline_invalid` with that command as its next step.

If only one of the files was taken, Maintain stops with
`next_action=restore_formal_assets_from_one_commit`, the
`code_volume_unbaselined` finding carries `cause=changed_after_baseline`, and
`next_commands` holds that same `git checkout {commit} -- ...` with the exact
paths of this repository; fill `{commit}` and run it. After the merge was
committed, `{commit}` is a parent of the merge commit (`HEAD^1` or `HEAD^2`).
The Guide's stop carries the same command. It is offered only while it is
the stop that comes first: a pending receipt under `.aoci/transactions` is
closed before anything is restored, and a pending Scope Change waits for the
restore.

If git answers `pathspec ... did not match`, the commit you named does not
have one of the listed files (only the other branch enabled a Database
Volume, for example). Nothing was written; name the other side.

The other way round, the commit you named may enable a Volume the working
tree's Root did not, so the command did not list it: the checkout succeeds,
the restored Root declares that Volume, and Maintain answers
`declared_volume_missing` naming the file. Check it out from the same commit
(`git checkout MERGE_HEAD -- aoci.database.txt`) and run Maintain again.

When both branches also accepted new Database Evidence,
`.aoci/database-baseline.json` conflicts too and is not part of the restore.
Resolve that file to either side's whole file (`git checkout HEAD --
.aoci/database-baseline.json`, or `MERGE_HEAD`); while it holds conflict
markers the evidence commands Maintain returns cannot bind a snapshot. The
merged database may match neither branch, and it does not need to: the
`database snapshot` and `database baseline accept` Maintain names next
rebind the Evidence to the database as it is now, and Maintain then returns
the tables whose Entries no longer describe it.

A Volume left holding conflict markers may not load at all. Maintain then
answers the load failure naming the asset; the same checkout repairs it.

## A Volume shows as `observed_removed`, and nothing can acknowledge it

Through rc22 a Managed Scope rule could match a formal asset. A rule that gave
`aoci.code.txt` the observe role recorded the Volume in the Baseline as Observe
evidence, and the readers disagreed about that record: Verify, Check, and the
Guide listed the Volume as `observed_removed` with `observed_pending=1`,
`scope acknowledge` answered `observed_evidence_review_not_pending`, and every
`scope preview`, including one that would restore the rule, answered
`observed_evidence_review_required` (#158).

From v0.1.0-rc23 formal assets are outside policy: a rule never changes the
role of the Root or a declared Volume, status, governance, and a Scope Change
Plan strip them through one projection, and `scope rule add` or `update`
refuses an exact file rule naming one as
`managed_scope_rule_targets_formal_asset`. A repository already in that state
reads aligned as soon as the fixed binary runs. Then:

```bash
aoci scope activate --json
aoci verify --json && aoci check --json
```

Under `apply_authorization: auto` activation applies with nothing to approve
and writes the Volume's Baseline role back to `index`; under `review` it
pauses for the usual `scope approve` and `scope apply`. The rule can stay,
be switched off with `scope rule update <id> --enabled=false`, or go; it no
longer reaches the Volume either way. Nothing here edits the Baseline by hand
or uses `scan --force`. A Legacy index file is not a formal asset of this
kind: its `aoci.txt` stays governed by the rules exactly as before.

## A run returns `repair_required`

Repair only the candidates explicitly identified by the current response, preserve their source and candidate/batch bindings, and resubmit the complete current machine-issued batch. Do not drop unrelated candidates or construct a replacement state manually. If `remaining` is nonzero after a successful Apply, call Maintain again; do not reduce Scope or slice the returned batch to fit transport.

## A run returns `stopped`

Stop at the reported failed step and follow its recovery evidence. Do not bypass CAS, edit manifests, delete pending evidence, or turn a stopped run into an applied result.

## Verify lists `code_skipped` files, or the first Maintain skips images

Index-role files whose bytes carry nothing a model can read are held out of
authoring: an empty file, a binary (a NUL byte in its first 8000 bytes), or a
file above 1 MiB. `aoci scan` announces how many,
`aoci verify --json` lists them under `governance.code_drift.skipped` with one
`code_skipped` finding per file whose `cause` is `empty`, `binary`, or
`oversize`, and an index-role file kept out by a valid `exclude`
decision in `curation.json` is listed under `code_drift.curation_excluded` as
`code_curation_excluded` (a path in `curation_exclude` never enters the index
role in the first place). They need no Entry
and no decision, they never block, and a repository whose only findings are
these is aligned. To give one of them an Entry anyway, call `aoci_update_entry`
for it directly with its `source_sha256`; it then leaves the skipped list and
is governed like any other object. Releases up to v0.1.0-rc14 stopped the first
Maintain of such a repository with `pending_curation:` markers in
`orphan_remove_candidates` and no authoring contract; after upgrading, the next
Maintain issues the ordinary batch. A file AOCI cannot read at all (permissions,
a vanished file) is a different matter: the business-source manifest refuses
with `business_source_manifest_invalid` until it is readable or excluded.

## Overview refuses on a file under `.aoci/transactions`

A `.json` file directly under `.aoci/transactions/` is an unfinished
transaction receipt, and every surface treats it the same way: Overview,
Header, and Search refuse full delivery, `aoci verify --json` reports
`recovery_pending` with the file under `governance.pending_transaction_files`,
and `aoci index agent guide --agent <host> --json` stops on it with the closure that fits its
kind. A `remove-*.json` receipt closes through `aoci_remove_entry` for the same
object: when the Volume has moved past the receipt and the object is absent,
the receipt completes as superseded and nothing else is written; when the
object is still present with the text the receipt recorded, the stale receipt
is discarded and the removal is re-planned from the current Volume. On a
Legacy index, which is read-only since 0.2.0, `aoci_remove_entry` and
`aoci remove-entry` refuse the removal and clean up only a receipt already
marked completed; any other Legacy receipt is closed by the manual step below.
When the Entry came back after a completed removal or
with different text, the call is refused with `recovery_entry_reappeared`,
because the decision the receipt carried no longer describes that Entry:
inspect the receipt, and move it out of `.aoci/transactions` by hand so the
next call is a fresh decision. The same manual step closes a receipt the tool
cannot load or resume: one with invalid content, one written under the other
layout before a migration, or one whose Root or Meta guard moved while the
Volume still sits at its preimage. When a layout receipt (bootstrap,
migration, reversal, scope) is pending beside an MCP write receipt, finish the
layout transaction first: its resume and rollback proceed over MCP write
receipts, which are then closed as above. An `entries-*.json`
receipt resumes when the same complete batch is resubmitted through
`aoci_update_entry` (Maintain issues no candidates while it is pending, so the
batch comes from the model's own context), a `header-*.json` receipt is a Legacy
Header write that 0.2.0 can no longer finish (close it with the 0.1.x binary
that wrote it, `aoci index header diff` then `apply` for that run, before
migrating), bootstrap, migration, and scope receipts have their `status`,
`resume`, and `rollback` commands, and a reversal receipt has `status` and `resume`. A
file whose name matches no receipt kind is not something AOCI wrote: inspect
it and move it out of the directory by hand. While an MCP write receipt or a
foreign file is pending, `verify`, `check`, `status`, `scope status`,
`remove-entry`, and the Guide stay available and every other command is
refused until it closes, and when receipts of several kinds are pending only
the commands every kind allows run; the remove and update paths also refuse to
write over any receipt that is not their own. Releases up to v0.1.0-rc14 recognised only
five receipt kinds outside Overview, so a stale remove receipt blocked delivery
while Verify reported aligned (#74). A hard kill (`SIGKILL` or power loss) can
still leave three classes of staging files that recovery cannot safely auto-delete:
untagged `.aoci-tmp-<digits>` files (from older binaries or plain non-CAS writes
such as `init`), `.aoci-create-<digits>` files, and non-empty partial
`.aoci-tmp-<12hex>-<digits>` files whose bytes do not match a pending intent's
`new_sha256`. Safe Inventory hard-excludes all of them as runtime artifacts so
they do not affect governance, and they may be deleted manually once no
transaction receipt is pending. If an unsettled `.aoci-cas.intent`, `.aoci-cas.swap`,
`.aoci-cas.swap.capture`, or `.aoci-cas.swap.exchange-backup` file sits beside a
formal asset or `.aoci/baseline.json` with no receipt under
`.aoci/transactions`, `aoci verify`, `aoci check`, `aoci status`, and
`aoci index agent guide` report `recovery_pending` (`pending_atomic_write`)
without writing, and write tools (`aoci_update_entry`, `aoci_remove_entry`, CLI
`remove-entry`, `config set locale`, `index relocate`, and other fresh
transactional applies) refuse with `pending_atomic_write` (or their earlier
contract stop code) and zero formal writes when the leftover cannot be
delete-only settled. Call ordinary `aoci_maintain` (no arguments, or
`scope=code`/`scope=all`) to remove content-proven exchange files under the
index lock without modifying any guarded asset's bytes. On receipt-less paths,
automatic settlement bounds intents to `4 KiB` and swaps to
`max(16 MiB, 4 * target_size + 1 MiB)` (receipted resumes impose no size cap);
if the leftover exceeds that limit (oversize) or cannot be settled without
changing asset bytes (such as a swap-only, `.capture`/`.exchange-backup`,
corrupt, or mismatched exchange file), `aoci verify`, `aoci index agent guide`,
and `aoci_maintain` stay `blocked`—inspect the reported exchange file's contents
to see whether you need them, move it out of the repository, and then call
`aoci_maintain`.

## Stale optimization receipt left in `.aoci/transactions/` after upgrading from 0.1.x

In 0.1.x releases, if an outside source file changed while a
`cognition_optimization` batch was being authored, `aoci_update_entry` could
commit the batch's Code Volume and Baseline writes, stop on ordinary governance
drift, and leave its `entries-*.json` receipt under `.aoci/transactions/`
instead of archiving it into `.aoci/transactions/history/` (fixed in 0.2.0).
After upgrading to 0.2.0, `aoci verify` and `aoci_maintain` stop with
`close_pending_recovery` while that receipt remains in `.aoci/transactions/`.

Open the pending `.aoci/transactions/entries-*.json` receipt and find the
`assets[]` item for `aoci.code.txt`. Compare its `post_sha256` with the output
of `sha256sum aoci.code.txt`. Use the per-file `assets[]` hashes only; the
receipt's `pre_index_sha256` and `post_index_sha256` are composite index
digests and do not equal a file hash.

1. **Current `aoci.code.txt` equals the receipt's `post_sha256`, and you still
   have the original submitted batch payload**: resubmit that exact batch
   payload once via `aoci_update_entry`. AOCI verifies the proven postimage
   and archives the receipt automatically.
2. **Current `aoci.code.txt` has moved past the receipt's `post_sha256`**:
   look in `.aoci/transactions/history/entries-*.json` for an archived receipt
   whose `assets[]` item for `aoci.code.txt` has a `pre_sha256` equal to the
   pending receipt's `post_sha256`. That hash link proves a later committed
   write built directly on the pending receipt's result, so the pending file
   is a superseded leftover. Move only that pending `entries-*.json` file out
   of `.aoci/transactions/` to a backup directory outside the repository. Do
   not edit or delete `aoci.code.txt`, `.aoci/baseline.json`, or
   `.aoci/drafts/code-cognition/optimization-active.json`. Then call
   no-argument `aoci_maintain`, apply the batches it issues until aligned, and
   resume the pass with `aoci_maintain` (`intent=cognition_optimization`).
3. **Any other state**, including a current `aoci.code.txt` that equals
   `post_sha256` when the original payload is gone, or a moved file with no
   archived receipt chaining from `post_sha256`: do not delete, edit, or move
   any file. Keep the repository as it is and file an issue with the pending
   receipt's `assets[]` `pre_sha256` and `post_sha256` for `aoci.code.txt` and
   the current `sha256sum aoci.code.txt`.

## Files appear under the Host's own data directory

If helper scripts or entry drafts show up under `~/.claude/projects/<project>/…/tool-results/` (or the equivalent for another Host), the Host spilled an oversized tool result to disk and the model kept working next to it. aoci never writes there: its writes are `.aoci/` and the formal Volume files inside the repository, plus a tiny CAS lock file under the system temp directory. The cause is a Maintain response or authoring batch larger than the Host window; current versions cut the batch by the transport budget (`maintain_transport_budget_bytes`, default 24 KiB) under the cap `code_cognition_batch_entries` (default 50) and bound the governance enumerations so the response fits inline. Upgrade, or lower the team budget, and let the model author entries directly as `aoci_update_entry` arguments.

## Initial cognition authoring is unexpectedly slow

First separate deterministic AOCI time from Host and model time. When a response
includes `metrics.deterministic_ms`, compare it with the tool call's wall-clock
duration. A small deterministic value with a long wall-clock delay points
outside AOCI's deterministic core. Check first whether the Host asks for
confirmation on every AOCI tool call; after reviewing the exact project-level
server, use the Host's project or session trust controls instead of weakening a
global policy.

Every governance call appends its own `duration_ms` to `.aoci/ledger.jsonl`,
so the repository already holds the timings its host produced.
`python3 scripts/blackbox/ledger_timings.py <repository>` (from a source
checkout; it reads the Ledger and writes nothing) prints them per operation as
one JSON line: count, median, p90, and maximum in milliseconds, with the index
source count. Attach that line and `aoci --version` when reporting a slow
repository; the Ledger carries no source, Entry text, or credentials.

The Code authoring batch is cut by two settings: the cap
`code_cognition_batch_entries` (default 50) and the response budget
`maintain_transport_budget_bytes` (default 24 KiB), and the budget is the
operative bound in practice: about 27 new Entries or 12 updated ones per round
at the default. A larger budget reduces model round trips when the Host can
carry the response. Claude Code delivers about 50 KB inline, so a repository
initialized with `--agent claude` starts at 40 KiB; Codex truncates a tool
result near 10,000 tokens and keeps the default. Raise it gradually rather than
assuming a window:

A round after the first in one server process carries `instructions_ref` in
place of `instructions` and `authoring_meta`: the contract is the same text
every round, so the process sends it once per refresh generation and spends
the bytes on candidates. If your context no longer holds it, call
`aoci_maintain` with `include_instructions: true`; after a context-compaction
reload that completes an Overview it comes back by itself.

```bash
aoci --repo . config set maintain_transport_budget_bytes 40960
aoci --repo . config set code_cognition_batch_entries 100
```

`overview_delivery.chunk_tokens` affects Whole-Index delivery, not semantic
authoring throughput. Raising it can reduce Overview round trips on a Host that
preserves the complete response. If the Host truncates or spills a result,
lower it and restart the Chunk chain. The example uses the supported minimum
of 4000.

```bash
aoci --repo . config set overview_delivery.chunk_tokens 4000
```

When the Host controls model selection, a faster model that can still follow
the authoring contract may also shorten the first build. AOCI does not select
the Host model. Change one factor at a time and compare confirmations, model
latency, batch count, and `deterministic_ms` before attributing the delay.

Before the first `scan`, check what the index role holds. A first build that is
slow because the model is authoring Entries for jQuery, Bootstrap, or a font
directory is a scope problem, not a throughput problem. A repository
initialized with the production profile carries starter `observe` rules for
vendored static assets and generated bundles: `libs`, `lib`, and `plugins`
directories under `static/`, `*.min.js`, `*.min.css`, `*.map`, `fonts/`, and
since 0.2.0 `third_party/` and `third-party/` trees, `*.svg`, `*.crt`, `*.cer`,
and the common lockfiles (`vendor`, `dist`, and `build` directories are already
refused by the safety boundary), described under "Starter rules for vendored static assets" in
[`managed-scope-and-budget.md`](managed-scope-and-budget.md). Run
`aoci scope status` and `aoci scope rule list` before that scan, and
`aoci scope explain <path>` on any directory you suspect; add an `observe` rule
for a third-party directory the starter set does not name, or remove a starter
rule whose path holds your own code. After the first scan, narrowing the index
is a coverage reduction that needs approval, so this is the cheap moment.

If `scan`, `verify`, or every Maintain is slow or never returns on a
repository with a large ignored tree, the cause before v0.1.0-rc18 was the
inventory asking git to list every ignored file: a `node_modules` with tens of
thousands of files cost tens of seconds on every call, and a pnpm workspace
whose package links form a cycle never finished on Windows (`Filename too
long` warnings by the megabyte, #97). Since rc18 a git-ignored `node_modules`,
`dist`, `target`, or `exclude_dirs` directory is one inventory line and git
does not list it. On an older release, keep `node_modules` outside the working
tree for as long as you use AOCI there, or upgrade; moving it out only for the
first `init` and `scan` does not help later `verify` and Maintain calls. Do not
rename it inside the repository: a renamed directory no longer matches the
ignore rule and git then walks all of it.

Every governance call (`verify`, `check`, the Guide, `scope status`, and each
Maintain) evaluates the Managed Scope policy over the whole tree and
fingerprints every governed file, so its time grows with the file count.
Since the 0.2.0 line that cost is about a third of what it was: the policy
is evaluated once per call instead of twice, glob rules are matched without
the regular-expression engine, and a stat cache under
`.aoci/fingerprints.json` (a git-ignored runtime asset, never part of the
Baseline or any identity) answers an unchanged file by size and
modification time instead of reading it. On a 13,850-file tree a Maintain
went from 3.8 s to 1.3 s and `verify` from 3.6 s to 1.1 s. A cache hit
requires size and mtime to match an entry whose mtime was already more than
two seconds old when hashed. A same-size rewrite that preserves mtime
(`touch -r` over new content) can be missed, even when Git detects it,
because its index also records the ctime, which a rewrite cannot preserve.
Set `AOCI_FINGERPRINT_CACHE=off` to hash every file on every call, for a
diagnosis or on a filesystem whose mtimes cannot be trusted. The status page
and `scan --dry-run` read the cache and never write it.

Within one server process the second call is cheaper than the first: the
Managed Scope evaluation is remembered by a digest of everything it was
computed from (the policy, the walk options, the curation exclusions, the
root layout, and every path the walk listed), and the decoded Baseline and
fingerprint cache are remembered by the digest of their bytes. Nothing is
keyed on time, so a changed input is always a miss. On the same 13,850-file
tree a Maintain goes from 1.09 s on the first call of a process to 0.50 s
once the process has seen the tree, and an Overview check takes 0.27 s. Set
`AOCI_PROCESS_MEMO=off` to make every call evaluate and decode afresh. One cause outside AOCI: the ignored-path listing runs
`git status`, and AOCI never lets git write its index, so a repository whose
index is stale pays git's full refresh on every call (about 0.45 s on that
tree). If every call is slow and a `git status` you run by hand makes the
next one fast, that was it; git wrote the refreshed index for you.

When the inventory's git query fails, the error reads
`safe_inventory_git_query_failed`, and `init`, `scan`, `scope`, and
`source manifest` print git's own stderr, verbatim, on the next line. `verify`,
`check`, and Maintain report the same failure as a
`business_source_manifest_invalid` finding; run `aoci scan` to see git's
message.

If the index itself is too large for the Host's context (one report: a 123K
token index in a 256K window, re-read after every compaction), the lever is
scope, not delivery: set the directories the model never needs to `observe`
with a scope rule before the first scan, or narrow with an approved Scope
Change after it, and raise the Host's context window where the Host allows it.
Since the 0.2.0 line the reload no longer loops: once a compaction reload has
itself been compacted, the server answers the next one with
`delivery_mode=capacity_stop` and the task continues source-bound (see
[`cognition-refresh.md`](cognition-refresh.md)); `check_only` reports the whole
chain's `estimated_tokens` and `chunk_count` under `delivery_plan` before any
transfer. Lowering `chunk_tokens` does not help in either case.

For scale, one observed Codex session with a built-in model authored a
20-entry batch in about seven minutes on a 590-file Java repository, which
put the whole first index near three hours at the then-default batch of 20;
the deterministic side of each batch was well under a second. Since
v0.1.0-rc16 the batch is cut by the transport budget, so on that Host the
round trips fall only when the budget rises, and Codex's built-in models
truncate a tool result around 10,000 tokens, so keep
`overview_delivery.chunk_tokens` at its default of 7000 there rather than
raising it, and keep `maintain_transport_budget_bytes` at its default of 24 KiB:
a Maintain response is subject to the same cap, and an update batch of long
existing Entries is the response most likely to reach it.

## Windows: governed writes fail on a ReFS volume

AOCI replaces formal assets and the Baseline atomically, which on Windows uses
`ReplaceFileW`. ReFS (including a Dev Drive) refuses that call with "Access is
denied" where NTFS performs it, so `aoci_update_entry`, `scope acknowledge`,
and every other governed write stop with
`atomic_exchange_unsupported_filesystem[ReFS]` (before v0.2.0-rc4 the message
read `ReplaceFileW失败: Access is denied`). Nothing is written when it stops.

Keep the repository, or a worktree of it, on an NTFS volume and run AOCI
there. The formal assets and `.aoci/baseline.json` are ordinary tracked files,
so a ReFS checkout receives them through Git like any other change.

## Windows host cannot start MCP

Use an absolute `.exe` path and explicit `--repo` path. Avoid PowerShell 5 text pipelines for signed or non-ASCII JSON. See [`windows-host-agent.en.md`](windows-host-agent.en.md) (English) or the Chinese original [`windows-host-agent.md`](windows-host-agent.md).

## Alignment does not converge

Follow the current Guide. For Cognition Volumes, call ordinary no-argument
`aoci_maintain`, author every candidate in the complete current machine-issued
batch, submit that batch through `aoci_update_entry`, and continue until a
batch reports remaining=0; its `terminal_proof` is the closing verdict. Do
not infer recovery solely from old logs or documentation;
the Guide is bound to current repository evidence.

`status --deep` reads Legacy repositories only; `index score` reads both
layouts, and on a Volumes repository its numbers are the ones `verify`
reports. A `volume_read_only` response from `status --deep` means the command
is not the Volumes route; it does not by itself prove that the CLI and running
MCP Server have different versions. The converse answer,
`legacy_read_only_migrate_required` from a write tool, means the repository is
still the Legacy layout: migrate with `aoci cognition onboard start --json`
and its `next_commands`; `docs/upgrading.md` walks through every step.

If Maintain stops with `scope_change_required` instead of offering candidates,
no batch will converge anything until the policy is active; the next section
is the exit.

## Maintain stops with `scope_change_required`

Desired policy differs from the active one: a scope rule or a budget was
edited, and every authoring path refuses to write until one governed Apply
activates it. Run:

```
aoci scope activate
```

Sources that changed since the Baseline do not stop this under Volumes v1: the
plan lists them under `source_stale_retained`, keeps their old fingerprints,
and `aoci_maintain` plans them once the policy is active. A candidate set that
carries `entries`, `dispositions`, or a `header` is refused under Volumes with
`managed_scope_volumes_entry_candidates_unsupported`; Entries there are written
only through Maintain. Under the Legacy layout the same state answers
`managed_scope_index_source_stale: <path>` and needs an Entry candidate for
that path; the fields are listed in `docs/managed-scope-and-budget.md` under
"The candidate set". Reverting the edit (`aoci scope rule remove <rule-id>`)
is the other exit in either layout.

If activation answers `managed_scope_human_approval_required` (exit 2), it saved
the preview under `.aoci/scope-change/` and a person has to approve it. In an
MCP host that shows dialogs, the agent calls `aoci_maintain` with the
`host_dialog_request` arguments from the error's `details` and the person
answers in the dialog. Otherwise run the printed approve and apply commands in
order, as printed; approve asks a person for `yes` in a real TTY. Review mode and policy relaxations can require this boundary even without
a coverage reduction. With `--json`, the paths and commands are in the error's
`details` object. Existing safety refusals still require resolving the
reported cause.

## The approval dialog never appears

`aoci_maintain` with `intent=human_approval` reports why in `status`:

- `host_dialog_unavailable`: the MCP host did not declare form elicitation, so
  it cannot show the dialog. Approve in a terminal with the two commands in
  `next_commands`.
- `host_dialog_disabled`: the team set `human_approval_channel` to `tty_only`.
  Approve in a terminal, or change the setting with
  `aoci config set human_approval_channel tty_or_host_dialog`.
- `tty_required`: the repository lists high-risk content in
  `safe_inventory_high_risk_opt_in`, so its approvals stay in the terminal.
- `stale`: the repository changed after the preview was saved. Run
  `aoci scope activate` (or `aoci cognition onboard prepare`) again and ask
  again. On the `2026-07-28` revision `stale` after a dialog means the answer
  came back beside a `requestState` this server process did not issue for that
  dialog: the change moved after it was shown, or the server restarted in
  between. Call again and the person sees the current change.

`rejected` means the person chose Reject in the dialog. `dismissed` means no
decision came back: the person closed it, or the host answered for them
(declined, timed out, or never showed it). Nothing was written in either
case, and only `rejected` is the person's answer; after `dismissed`, ask again
or use the terminal commands in `next_commands`. A host that limits how long
one tool call may run can close the dialog before the person answers; raising
the host's MCP tool timeout gives the person more time.

## A directory named `backup`, `cache`, `build`, or `coverage` is missing from the index

Run `aoci scope explain <path>`. Through v0.1.0-rc18 those names were a
built-in safety rule matched against every path component, so a feature module
named like an artifact directory was excluded with no finding and no rule could
pull it back (#100). Since rc19 the explanation reads
`exclude_dirs:<name>:configured`: the component is in `exclude_dirs` in
`.aoci/config.json`, which `init` filled with the usual artifact names before
rc20. Remove the name with `aoci config set exclude_dirs ...`, run
`aoci scope activate`, and the files become Missing Entries for the next
Maintain; keep a root-level directory of that name out by adding it to
`exclude_root_dirs`. A repository initialized by rc20 or later already uses
`exclude_root_dirs` for those names, so a tracked nested module is never
excluded by its name there and the explanation reads
`exclude_root_dirs:<name>:configured` only at the root or under a git-ignored
directory of that name. A path that
`explain` reports as `builtin_generated_directory` (`node_modules`,
`__pycache__`, ...) stays out.

## A `prod.env` or `api-credentials.yaml` file is in the index

Run `aoci config get sensitive_name_rules`. Through v0.1.1 the built-in
sensitive-name rule (`v1`) knew `.env` and `.env.<name>`, named credential
files, private keys, and `secrets.*`; a `prod.env`, `manager-login.env`, or
`api-credentials.yaml` was source like any other file (#148). The `v2` set
matches those shapes by name, and `init` persists it for new repositories.
A repository initialized earlier keeps `v1`, because the rule set is part of
its scope identity. `aoci doctor` lists the indexed paths `v2` would take
out; opt in with `aoci config set sensitive_name_rules v2`, then run
`aoci scope activate` and approve the coverage reduction, and the next
Maintain retires their Entries. Until then an `exclude` rule on the exact
path keeps a file out, and afterwards a `safe_inventory_high_risk_opt_in`
entry keeps a `v2`-excluded path in.

## `scope apply` fails with a replay mismatch after another tool wrote a file

Through v0.1.0-rc18 a file that appeared in a git-ignored directory between
`scope preview` and `scope apply` (CodeGraph rewriting `.codegraph/` while a
human reviewed the preview, for example) changed the replay envelope, and
Apply stopped with `deterministic_replay_failed` or
`managed_scope_replay_mismatch` although every step was correct (#101). Since
rc19 a git-ignored path that no rule governs is not part of the envelope, and
`.codegraph` is a built-in runtime directory. A preview minted by rc18 or
older fails replay once after the upgrade: run `scope preview` again. On an
older release, add the tool's directory to `exclude_dirs` and run
`aoci scope activate` first; the directory is then one inventory line and its
files are never listed.

## Files inside a git submodule are missing from the index

A submodule is a separate repository: the superproject tracks only its
commit. With `recurse_submodules` off (the default), `scan` lists none of its
files, announces how many submodules it left alone, and `scope explain
<path>` on anything beneath one answers `git_submodule`. Set `aoci config set
recurse_submodules true` to read initialized submodules from the
superproject, or initialize the submodule itself to index its code. With the
switch on, a submodule is still a `git_submodule` boundary when its checkout
is unavailable locally (never initialized, or after `git submodule deinit`):
run `git submodule update --init`. Its existing Entries are kept meanwhile,
not offered as orphans. Before
rc20 the gitlink was reported as `unsafe_filesystem_object`, which said
nothing about why (#107).

## After a large rename, nothing seems able to refresh the Baseline

Under Volumes v1 the Baseline is maintained, not rescanned. Run
`aoci_maintain`: it issues the new paths as Missing Entries and names the old
ones under `orphan_remove_candidates`; the batch drops them through
`removals` in the same `aoci_update_entry` call that writes the new Entries,
so a rename closes in one round. `aoci scan --force` refuses over a Managed Scope Baseline by design and
names the commands that work (#102); the Legacy `baseline scope` refresh it
used to point at is gone since 0.2.0-rc1. A policy edit is applied with
`aoci scope activate`. An Entry whose file is still on disk but which a
pending exclude rule covers is not an orphan until that edit is activated:
orphan proof follows the active Baseline, and the removal's refusal names the
activation command (#112). A plain repository-relative path names the same
Code object as `code:<path>`, and an orphan whose Entry line is byte-identical
to a line in another section is removed by its path, so the twin stays (#117).
A removal that had written the Volume and the Baseline but could not complete
its Ledger event left a receipt nothing could close; a Ledger line that does
not decode, or exceeds the read bound, is now skipped, and a disabled Ledger
is refused before anything is written (#121).

## Entries carry a scale letter the file size contradicts

`verify` and `check` audit every Code Entry's E letter against the source
line count under the Meta's own bands and print how many disagree, with a
sample; `--json` carries the list under `e_scale`. It is information only: a
file growing across a band is ordinary, the letter is corrected on the
Entry's next drift, and `aoci_maintain` with `intent=cognition_optimization`
ranks those Entries for review right after high-importance Entries without an
S (#103).

## The cognition layer must be visible to Git

`scan` takes its file inventory from Git. A formal cognition asset covered by
`.gitignore`, `.git/info/exclude`, or `core.excludesFile` is therefore absent
from the Baseline it publishes, and the Volume it governs can never align.
`scan` refuses with `formal_cognition_assets_git_ignored` and names both the
asset and the rule that hides it; remove the rule and run `scan` again.

`aoci.txt`, `aoci.meta.txt`, `aoci.code.txt`, and `AGENTS.md` are versioned
cognition meant to be committed, exactly as this repository commits its own.
Only the host integration file `init` writes — `opencode.json`, `.mcp.json`,
`.codex/config.toml` — carries machine-bound absolute paths and belongs in
`.gitignore`, which `init` arranges by itself.

## A Volume reports line-ending-only difference

`core.autocrlf=true` is the Git for Windows default, so an ordinary checkout can
rewrite every line ending in the repository. AOCI baselines exact raw bytes, so
those Volumes differ from their Baseline records while carrying identical
content. Under the default `line_ending_tolerance` this is reported as
`code_volume_line_ending_only` (or its `root_`, `meta_`, `database_` siblings)
and does not block authoring, but a Scope Change still requires the original
bytes. Restore LF endings, or set `* text=auto eol=lf` in `.gitattributes` and
check the files out again. `init` writes that file for new repositories and
never rewrites an existing one.

## A tree-wide digest must exclude `.aoci/`

Reproducible-build proofs, release attestations, and review records often hash
the whole tree and commit the result back. `.aoci/baseline.json` is tracked by
design, so a digest that covers it forms a fixed point: the digest depends on
the Baseline, and the Baseline records the fingerprint of the file holding the
digest. No pair of contents satisfies both, and the repository is left with one
permanently stale Entry that reappears after every maintenance round.

Exclude `.aoci/` from any such digest. This is what AOCI does internally —
`internal/fs/walk.go` excludes `.aoci` and `.git` unconditionally, and the
Business Source manifest therefore never contains a governance asset. Nothing
under `.aoci/` participates in a build or in the source a review covers, so
excluding it makes the digest answer its intended question rather than weakening
it.

## The repository must keep a clean working tree

Some build tooling refuses to run while the tree is dirty. AOCI cannot be made
invisible to Git without breaking the Baseline, so the honest options are:

- commit the cognition layer, and do authoring in a dedicated window — each
  authoring batch writes `aoci.code.txt` and `.aoci/baseline.json`, so the tree
  is dirty until those are committed;
- run authoring in a separate `git worktree`, leaving the primary tree clean;
- do not use AOCI in that repository.

Adding the cognition assets to an ignore file is not among them: it produces a
Baseline that omits the Volumes it governs.

## Seeing every repository at once

`aoci ui` opens a loopback-only status page for one or more repositories. On
Linux and WSL it also lists the running `aoci mcp` processes of the current
user with the executable each one loaded, and marks a server whose binary has
since been replaced on disk — the same fact the server self-reports as
`service_binary_replaced_on_disk`, seen from outside the process. The page is
read-only, takes no lock, and writes nothing, so it can stay open beside a
working agent.

```bash
aoci ui --repo /path/to/repository --also /path/to/another --open
```

To keep a panel running after the shell that started it has gone — the case
when an agent starts it for you — use `--detach`; it prints the link and
returns, reuses a panel already running for the repository, and `--stop` ends
it:

```bash
aoci ui --detach --json
aoci ui --stop
```

Open the complete link printed by the current process: the fragment carries
the page's access capability. Repository API requests without it return 401.
The browser stores it for the current tab, never in persistent local storage,
and removes it from the address bar when session storage is available. Do not
share the readiness link. A legacy page can still be stopped, but a new detach
command refuses to replace its registration while it is live: run
`aoci ui --stop` for that repository first. Only authenticated pages are reused.
If the browser shows the access notice instead of the index, open the
complete printed link: `--open` on some systems hands the browser the URL
without its fragment. Before downgrading, stop the page using the same binary
that started it.


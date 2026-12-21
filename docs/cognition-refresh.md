# Cognition refresh in long-running tasks

Start a normal task with one complete AOCI Overview, then keep using it while
it remains useful and reliable. AOCI can report checkpoint facts when the host
reports context compaction, the current deduplicated semantic-change count
reaches the project threshold, or the work crosses a genuinely major phase
boundary. Semantic-threshold and phase-transition facts advise the AI Agent;
known Host context compaction requires the complete reload described below.
None of these facts vetoes an explicit Overview.

This is a refresh gate around the existing Overview and Maintain tools. It is
not an AI Agent runtime, watcher, daemon, or second maintenance workflow.

## The short rule

Use `check_only=true` when only compact checkpoint facts are needed. An
ordinary call (`check_only` absent or false) is an explicit cognition request
and returns the complete requested scope whenever AOCI can form a coherent
snapshot. A matching receipt, a below-threshold count, or no pending reason
does not suppress that body.

An opted-in `check_only` with `cognition_state_version: cognition-state/v2`
reports the same proof in its assessment, `host_delivery_status`, and v2
projection. It reuses the current delivery and Attestation result for that
Host session and scope while the scope identity and Baseline still match.
Dirty or Stale governance can retain confirmed delivery and a strict verdict
while making current cognition unreliable. A declared compaction, another
Host connection, or an MCP restart leaves the checkpoint without the prior
proof. The check sends no body, consumes no generation, and leaves the
session's stored receipt intact.

If the repository has semantic drift, finish the nearest stable work unit and
run the normal formatting, lint, and tests first. Then run `aoci_maintain` once,
resolve `repair_required`, classify any `stopped` attempt from its formal-write
and Recovery evidence, and use Verify, Check, and Guide
to prove alignment. An ordinary Overview can still deliver the formal body
before alignment, but it marks that cognition Dirty and unreliable; current
source and tests remain implementation truth.

## Project threshold

The team-owned setting lives in `.aoci/config.json`:

```json
{
  "cognition_refresh_threshold": 30
}
```

Use the CLI rather than editing the file by hand:

```bash
aoci --repo . config get cognition_refresh_threshold
aoci --repo . config set cognition_refresh_threshold 50
```

The default is 30. Values from 1 through 100000 are accepted. Older repositories
without the field use the default. Invalid values stop configuration loading;
they never become a zero threshold. This is team policy, so
`.aoci/config.local.json` cannot override it.

The count is the number of distinct current paths that are real semantic Stale,
Actionable Missing, or Pending Curation. Repeated edits to one file count once.
Format-only and line-ending-only changes, Curation exclusions, technical skips,
Git ignores, AOCI runtime files, Baseline restorations, and out-of-scope objects
do not count. Orphans keep their existing explicit governance and are not added
to this count.

## Declaring host events

Hosts declare events through the existing `aoci_overview` input. AOCI does not
claim to detect context compaction itself.

```json
{
  "check_only": true,
  "refresh_reasons": ["context_compaction"],
  "refresh_event_id": "host-run-42-compaction-1",
  "stable_checkpoint": false
}
```

For a major phase change, use `phase_transition`. Do not use it for a completed
function, a single test run, or a small checklist item. The same event ID may be
retried safely. When context compaction, the semantic threshold, and a phase
change coincide, AOCI merges all three reasons.

A known Host context-compaction event is not a local-recall uncertainty. Its
compacted handoff must not retain or summarize the formal Whole-Index or any
Overview Header, Entry, Chunk, Challenge, or Attestation body. It may retain
only receipt identity, unfinished write or Recovery state needed for safe
continuation, and an instruction to reload immediately. Index semantics or a
receipt copied into the handoff cannot prove that the resumed model's current
cognition is reliable.

If `aoci_rules` is no longer reliably present, read it first. Before continuing
the business task, declare `context_compaction` with a fresh
`refresh_event_id` and make an ordinary complete Whole-Index Overview request,
not `check_only` and not a cognition probe. Follow every exact `next_cursor`
through `completed=true`, confirm delivery, and submit one Attestation from the
newly delivered body. After that fresh complete transport, a partial or failed
Attestation still consumes the generation and permits the existing source-bound
continuation without an automatic second Overview.

Proof and the incremental anchor from before compaction are withdrawn for the
declaring Host. A fresh complete delivery and its passing Attestation restore
reliability. After a consumed capacity stop or partial or failed Attestation,
the matching check-only reply directs the Host to continue from source and
tests.

`check_only` is the inexpensive probe: it always returns compact JSON. Calling
without `check_only` asks AOCI to deliver the complete selected scope. The
AI Agent decides when it needs that view except after known Host compaction,
where the ordinary complete Overview is mandatory.

In the Volumes v1 layout, `aoci_overview` also accepts `project`,
`meta`, `code`, and `database` scopes. Scope selection changes delivery identity, not
the three-reason refresh model. Receipt v2 uses scope identity for partial
reliability and reports composite identity separately; only a complete `all`
delivery can establish full repository cognition.

The threshold cannot be lost if the Host reaches a stable checkpoint and calls
`aoci_maintain` directly. Maintain records the machine-derived reason before
Apply advances the Baseline, and the aligned Apply result returns
`refresh_ready_for_overview` plus `semantic_threshold`. That result means: do
not maintain again; complete the required alignment proof, then let the AI Agent
decide whether its next phase needs an ordinary Overview.

| Status | Meaning |
| --- | --- |
| `refresh_not_required` | Checkpoint recommends reusing current cognition; explicit Overview remains available |
| `refresh_deferred_until_stable` | Finish the nearest stable work unit before maintenance |
| `refresh_required` | Run the existing Maintain and alignment gates |
| `refresh_ready_for_overview` | Governance is ready for a reliable explicit Overview after alignment proof |

Refresh status does not change the explicit delivery mode. An ordinary call
still requests the complete selected scope even when refresh is not required
or a matching receipt already exists. Only `check_only=true` requests a compact
checkpoint. Full-body, Host-confirmation, compatibility-fallback, blocked, and
chunk-recovery semantics are defined in
[`overview-delivery.md`](overview-delivery.md).

## Receipts and repeated calls

A complete, Host-confirmed, governance-aligned Attestation attempt advances
`refresh_generation`, records the last event ID, clears merged reasons, and
starts the next cycle. A passing Attestation records a reliable receipt. A
partial or failed Attestation records an uncertain receipt and disables a
full-system claim, but it does not automatically request another Overview in
the same generation. Repeated
ordinary calls still return the complete requested scope; repeated check_only
calls stay compact. The refresh state itself is small; the Overview delivery
store keeps each delivered body in bounded process memory for its Chunk and
proof calls, never writes it to disk, and drops it on expiry or eviction.

For the legacy host assessment, `model_cognition_state=invalid` implies
context compaction only when it accompanies a previously reliable complete
receipt. Initial establishment or an uncertain post-governance receipt does not
invent a compaction event.

Pending recovery, partial cross-Volume state, damaged declared assets, or a
concurrent formal-asset change stops ordinary delivery without a mixed body.
If the body exceeds `overview_delivery.chunk_tokens`, the ordinary call starts
deterministic Entry-boundary delivery at Chunk 1. The AI Agent follows each exact
cursor automatically to completion; a partial chain never establishes reliable
cognition.

Chunk Receipt and Attestation ordinals come from one canonical 1-based formal
Entry/object sequence. Header content, comments, blank lines, markers, receipts,
and Metadata are excluded. Host truncation, missing/duplicate/reordered Chunks,
or cursor or snapshot/configuration changes stop the cognition chain.
Attestation failure stops complete-cognition acceptance and semantic retry,
not an honest answer or source-bound task. Until Attestation completes, Memory, source, Spec, direct
`aoci.txt`, historical sessions, Scope, Search, and Entry reads cannot be used
to repair or supplement cognition.

## Initial establishment versus compaction refresh

Initial cognition keeps the strict acceptance gate. Complete transport,
100-percent object coverage, a passing Challenge (at least 80 percent of
ordinals fully correct with at most one object identity miss), passing
Attestation, and aligned
governance are all required before
`model_full_cognition_reliable=true`. A partial or failed initial Attestation
cannot be repaired from source or local retrieval and cannot authorize
Root/Meta, Migration, layout-wide, or other unbound system decisions. It may,
however, be reported honestly and followed by task-bound source and test
inspection.

The additive cognition level keeps that distinction visible: `no_cognition`
means there is no valid Index, `index_loaded` means content exists without
confirmed complete delivery, `delivery_verified` means delivery is confirmed
while strict Attestation is unfinished, `cognition_verified` adds a passing
Challenge, and `cognition_governed` adds governance alignment. These labels do not
replace `model_full_cognition_reliable`, `cognition_assimilation`, or
`governance_aligned`. A confirmed delivery with failed Attestation is therefore
reported as loaded and delivery-verified, not as absence of system cognition.

After a previously accepted cognition cycle, known Host context compaction
first takes the mandatory ordinary Overview path above. It then uses the same
Overview and Attestation protocols but a slimmer post-attempt control rule. When all Chunks
arrive, the Host confirms the body, the cognition identity is unchanged,
governance is aligned, and neither Recovery nor third-party conflict is
pending, the Attestation attempt consumes that refresh generation. A passing
Challenge (8/10 or better with at most one identity miss) restores a reliable
complete-system claim; 7/10 or 0/10 leaves the receipt uncertain and returns
`delivery_guidance=full_system_claim_disabled_source_bound_task_continuation_allowed`.
The AI Agent continues the existing source-bound task without a second automatic
Overview. If repository semantics changed, it first stabilizes code and tests,
runs Maintain once, resolves governance, and proves Verify/Check/Guide aligned.

## When the index does not fit: the capacity stop

The compaction reload assumes the Whole-Index fits the Host's context after
the compaction. When it does not, the reload is compacted before it finishes,
the Host is told to reload again, and the session never starts its task (#114).
The MCP server outlives Host compactions, so it watches for exactly that: a
fresh complete delivery of the whole scope started while a declared
`context_compaction` was pending, followed by another fresh
`context_compaction` declaration before the reload was proven. That
interruption is the capacity verdict, sized at the interrupted reload's
estimated tokens. When, while that Host session's compaction reload attempt is
open, the server itself rejects a continuation request without a new refresh
declaration (non-empty `cursor`, not `check_only`, `refresh_reasons` absent)
from that Host session for a cursor or snapshot fault
(`overview_cursor_chain_mismatch`, `overview_cursor_invalid`,
`overview_snapshot_changed`, `overview_session_unavailable_restart_required`,
`overview_cursor_out_of_order`, or `overview_chunk_tokens_changed`), and no
subsequent chunk of that attempt is served afterward (serving a later chunk
clears the fault mark so a later interruption is treated as a capacity signal),
that Host session may exempt at most one damaged reload between proven
full-scope completions: the first such interruption closes the damaged attempt
with that fault as its Ledger `result` instead of setting or strengthening the
capacity verdict, records that Host session's exemption as spent in session
memory, and lets the new reload deliver normally. Until that Host session's
exemption is reset — only by proving a complete full-scope delivery (Host
confirmation or passing attestation on the open attempt, or a confirmed
complete full-scope delivery when no attempt is open) at least as large as any
active capacity verdict — any subsequent interrupted reload for that Host
session sets or strengthens the capacity verdict even when damaged (recording
`result=host_context_capacity_exceeded` and the fault in `fallback_reason`),
enforcing the bound of at most one exempt damaged reload per Host session
between proven full-scope completions before reaching `capacity_stop`. A
failed or partial attestation without Host confirmation closes the attempt
without resetting the exemption, and a confirmed smaller scope never resets the
exemption whether an attempt is open or not. Exemption state is tracked per
Host session in memory only, never persisted, and never affects another Host
session. Known limitation: when a request carries both a new refresh
declaration and a rejected cursor and is evaluated under the declaration path,
no `overview_delivery_interrupted` Ledger row is written — only
`overview_continuation_rejected` (matching the previous release).

From then on, until the Host confirms a complete delivery of a scope that
large, a fresh request for a scope at least that large, made while a
compaction refresh is pending, answers
`delivery_mode=capacity_stop` with
`fallback_reason=host_context_capacity_exceeded`. When the server's concurrent
online Host tracking table is saturated, an overflow Host declaring
`context_compaction` receives `delivery_mode=capacity_stop` with
`fallback_reason=server_capacity_tracking_saturated` (not a Host context
verdict) so tracked online hosts are never evicted; pre-compaction proofs are
still invalidated and the refresh generation is still consumed. In both cases
the stop carries no body, advances the refresh generation with an uncertain
receipt and
`delivery_guidance=full_system_claim_disabled_source_bound_task_continuation_allowed`,
so the AI Agent continues the business task source-bound without an
unqualified complete-system claim and does not ask again. Lowering
`chunk_tokens` does not help: it bounds one response, not the cumulative
context.

Nothing the Host can hold is withheld. An explicit Overview requested while no
compaction refresh is pending still delivers the complete scope, a smaller
scope (`code`, `database`, `meta`, or `project`) still delivers, and a chain
the Host already holds a cursor for continues. When multiple conversations
share one MCP stdio session, a compaction declaration from another conversation
can interrupt an active chain and trigger `capacity_stop` without superseding
that chain; if the blamed chain subsequently advances in order past its
interrupted chunk index (as accepted by transport accounting — skipped chunks
never count), its holder is still alive, so that false interruption is
retracted back to any prior verdict. The compaction attempt stays armed
(including on the final chunk) until an accepted post-compaction proof closes
it, so an unproved chain cannot restart compaction reloads in a loop. Because
that old chain began before the compaction declaration, its transport remains
pre-compaction (`stale_pre_compaction_delivery`); once a living conversation
finishes reading it and needs a reliable receipt, it starts a fresh ordinary
full Overview in the current generation — which takes over the armed compaction
attempt so later interruptions and proofs bind to the new chain — proves that
complete delivery, and closes the attempt so later compaction reloads deliver
normally. Scoped reads never count toward
the verdict. The verdict is never written to disk; a fresh Host session starts
without it, and a Host that stopped a reload for its own reasons (a user
interrupt, a cost cap, an unreachable model) clears it the first time it
confirms a complete delivery of a scope that large, so a long-lived Host is
not kept source-bound for the rest of the server process. To restore complete
cognition on a Host that really cannot hold the index, shrink the index
with Managed Scope (`aoci scope rule add --action observe` for directories the
model never needs, then `aoci scope activate`) or give the Host a larger
context.

`check_only` reports the cost before any transfer: `delivery_plan` carries the
scope's estimated tokens, framed-body bytes, `chunk_tokens`, and `chunk_count`,
and `host_capacity` carries the verdict and whether a compaction reload of the
requested scope would deliver or stop. Every Overview Ledger event carries a
`delivery_chain_id` shared by one chain's chunks and proof calls, with
`chunk_index`, `chunk_count`, `delivery_completed`, the refresh reasons it
answered, and any `refresh_event_id` declared on that request, so an auditor
joins a chain by ID instead of by time adjacency; the interruption and the stop
are their own events. The normative rule is section
12 of [`aoci-cognition-refresh-v1.txt`](../spec/public/aoci-cognition-refresh-v1.txt).

## Long-running Host continuity

A question about progress, design, architecture, timing, or an error is a
non-control message. The AI Agent answers concisely, preserves the current Plan,
Run, candidate, commit, Push, and CI identities, and resumes the existing
`next_action`; the user does not need to say “continue.” Only an explicit stop,
pause, cancel, rollback, scope change, or prohibition on commit or Push changes
the task. This is a Host-Agent interpretation rule, not a persistent Task
Session.

`repair_required` is an automatic bounded candidate correction. A `stopped`
write attempt is classified using the existing Draft Run, Intent, Receipt,
Ledger, Archive, CAS, and Recovery evidence: proven zero-write closes and
replans; a provable postimage resumes; an exact preimage rolls back when policy
selects it. Unprovable state, third-party formal bytes, non-converging CAS,
missing semantic evidence, approval, or external action remains a real stop.

## Auto interruption audit

This table is documentation and test traceability, not runtime state.

| Trigger | Previous auto behavior | Real risk | Current behavior | Authority or fix | Test evidence |
| --- | --- | --- | --- | --- | --- |
| User progress, timing, explanation, or architecture question | Host could end the turn and lose the task | None | continue; answer then resume `next_action` | Runtime Rules and AGENTS Host contract | textasset/cross-layer contract tests; longrun black box |
| Explicit stop, pause, cancel, rollback, or scope change | Inconsistent Host inference | User changed authority | user action or replan | Runtime Rules and AGENTS Host contract | contract anchors and black-box scenario |
| Context compaction, Challenge passing (8/10 or better) | Full refresh then continue | Lost framework recall | continue with reliable receipt | Existing refresh session | Overview refresh tests |
| Context compaction, Challenge 7/10 or 0/10 | Absolute task stop and repeated ready status | Only complete-system claim is unproven | continue source-bound; uncertain receipt; consume generation | `recordAttestedDelivery` and delivery guidance | `TestOverviewPartialAttestationDisablesFullClaimButConsumesRefreshAttempt` |
| Host truncation, missing/reordered Chunk, cursor, Index, or config change | Stop | Incomplete or mixed formal body | hard block cognition chain | Existing Chunk and snapshot validation | Overview delivery and cursor tests |
| Compaction reload interrupted by another compaction | Unbounded reload loop (#114) | Whole-Index does not fit the Host's context | capacity stop: no body, generation consumed, source-bound continuation | Host-capacity verdict in the server session | `TestCompactionReloadInterruptedByCompactionAnswersTheCapacityStop`; scenario A6 |
| Dirty repository during refresh | Could refresh repeatedly before stable work | Formal cognition is stale | finish work, Maintain once, Verify/Check/Guide, then optional refresh | Existing semantic facts and Guide | refresh threshold tests; longrun black box |
| `repair_required` | Sometimes surfaced as user stop | Candidate semantics or shape is repairable; zero formal writes | bounded auto repair of failed candidates only | Existing findings and full-batch resubmission | `aoci_update_entry` repair tests; longrun black box repair injection |
| Candidate binding drifts before the formal write | `stopped` surfaced directly | Candidate binding changed | zero-write closure and a fresh Maintain batch, reusing only unchanged SHA-bound semantics | Existing candidate binding and Change Envelope | `aoci_update_entry` source-drift and zero-write tests |
| Ledger growth, Overview reads, mtime, or runtime excludes change | Risk of self-invalidating Plan | None; operation-created runtime facts | excluded from formal identity | Existing Plan/Envelope digest inputs | plan-identity tests and source audit |
| Observe review plus indexed Stale/Missing | Could appear mutually blocked | Observe fingerprint must not absorb production Baseline | acknowledge only observe evidence, then continue authoring | Existing Managed Scope acknowledge path | `TestScopeAcknowledgePreservesIndexAuthoringDebt` and clean-room smoke |
| Write failure before formal bytes | Generic stop | None after zero-write proof | auto close and replan | Existing zero-write closure | cross-Volume guard zero-write tests |
| Partial formal write with complete Intent and postimage | Generic stop | Duplicate write if replayed blindly | auto Resume same transaction | Existing Recovery/CAS | atomic recovery fault tests |
| Policy-selected Rollback with exact preimage | Generic stop | Must restore exact bytes | auto Rollback, verify, replan | Existing Recovery/Archive | rollback fault tests |
| Unprovable Recovery or broken Receipt chain | Generic stop | Formal state cannot be established | hard blocked | Existing Recovery validation | negative recovery tests |
| Third-party formal byte or persistent CAS conflict | Generic stop | Overwriting another writer | hard blocked | Existing CAS and snapshot confirmation | concurrency and snapshot tests |
| Approval or TTY required | Generic stop | Human authority boundary | user action required | Existing interaction contract | Migration/approval tests |
| Secret, unsafe path, device object, P0/P1, or missing model semantics | Generic stop | Security or unsupported cognition | hard blocked | Safe Inventory, validation, candidate binding | safety and authoring negative tests |
| Database Evidence or credential configuration required | Generic stop | External evidence/authority absent | user action required; no connection | Existing Database Evidence boundary | database evidence tests |
| Expected governance exit code under `set -e` | Shell exited before assertion | None if the status is contractually expected | capture and assert exit before restoring `set -e` | clean-room smoke | release smoke fixture |
| Installed tool omitted from non-login PATH | Reported as product failure | Environment discovery only | bind trusted absolute toolchain and retry once | Makefile, smoke, Host runtime contract | Make and release tests |
| CI cancelled for runner/network infrastructure | Could become product block or noisy polling | External transient fault | retry same SHA once; never retry compile/test/race/security failures | Development/release Host contract | workflow policy review |
| Response stream or Host disconnect | Could replay writes, commit, Push, or gates | Need identity proof | re-read formal state/Receipt and continue same transaction or SHA | Existing Receipt, Git, and CI identity | longrun and recovery tests |
| Root/Meta/Volume destructive lifecycle, public Tag or release | Could be inferred from auto mode | High-impact authority boundary | user action required | Existing lifecycle and release contracts | approval and capability tests |

There is no production Taskrun package or persistent conversation file. The
`scripts/blackbox/longrun-refresh` program remains an isolated test harness;
onboarding and refresh continue to reuse their existing state and transaction
systems.

## Host boundary

The ordinary Codex, Claude Code, and Cursor integrations configure AOCI as an
MCP stdio server. For Codex, `aoci init --agent codex --hooks` additionally
installs a project `compact_prompt` and a `SessionStart` hook for the `compact`
source. The compact prompt limits the handoff to receipt identity, unfinished
write or Recovery state, and the immediate reload instruction; the session hook
reasserts that instruction when Codex resumes. Project hooks run only after the
user reviews and trusts them through Codex `/hooks`.

A `PreCompact` hook cannot inject text into, or delete history from, the Host's
compaction input. It therefore cannot enforce this boundary by itself and is
not a substitute for the installed `compact_prompt` plus `SessionStart(compact)`
pair. Where a Host does not expose a deterministic compaction event, the AI
Agent must explicitly declare that it knows the complete repository view was
lost. Test harnesses may simulate that declaration, but their reports must
label it as a simulation.

The exact additive schema and compatibility rules are in
[`spec/aoci-cognition-refresh-v1.txt`](../spec/public/aoci-cognition-refresh-v1.txt).
The isolated end-to-end runner and its evidence fields are documented in
[`scripts/blackbox/longrun-refresh`](../scripts/blackbox/longrun-refresh/README.md).

## Session line and probe

Volumes read tools (`aoci_search`, `aoci_get_entries`, `aoci_header`) end with
one advisory line such as `cognition: refresh_status=refresh_not_required
generation=1`, built from in-process session facts at zero scan cost. Its
default is a license *not* to recall; it escalates only on real signals, and
when the index has moved past everything the session assessed it recommends a
cheap `check_only` checkpoint instead of fabricating a verdict.

`check_only` additionally accepts `probe=true` — a deterministic two-question
sample of the current Entry sequence — and `probe_answers` for memory-only
answers graded with the Attestation's criteria. Passing proves retained
cognition without re-reading ~50k tokens; failing is the machine evidence for
declaring `context_compaction`. The probe never advances the refresh
generation and never records a reason. It is available only when no Host
compaction event is known. After known compaction, do not issue or answer it;
answers reconstructed from a compacted handoff or summary are not retained
cognition.

A probe pass is also what makes an incremental Overview eligible: a Host
that holds the last attested body and passes the probe over the current
identity can ask with `delta_since` for only the objects changed since that
body. If only the Baseline changes and governance stays aligned, an empty
delta can carry the existing incremental anchor forward. It sends no body or
new Attestation and leaves the checkpoint's Baseline binding as it was. The
v2 checkpoint withholds reliability until a proof matches the current
Baseline. See
[`overview-delivery.md`](overview-delivery.md).

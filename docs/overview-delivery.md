# Overview Delivery Integrity

An ordinary `aoci_overview` call delivers one complete formal Whole-Index. The
body is only the start marker, the exact `aoci.txt` bytes, and the end marker;
the former generated directory inventory and explanatory wrapper are absent.
Repository root, counts, token estimate, Index SHA, body bytes/SHA, and delivery
state remain in Metadata. `check_only=true` remains a compact checkpoint with
no body.

`overview_delivery.chunk_tokens` is the only delivery-size setting. It defaults
to 7,000 tokens and accepts 4,000 through 24,000. Missing configuration also
uses 7,000; `init --agent claude` and `init --agent antigravity` write 12,000
when they create the configuration. An invalid value fails
instead of being adjusted. This setting affects transport only; it does not
change formal cognition or any governance identity.

The `aoci_overview` tool declares a per-tool result-size allowance in its
`_meta`. A Host that persists a tool result larger than its own limit to disk,
placing only a preview in the model's context, would turn cognition delivery
into a silent failure: the body never reaches the model, and no receipt can
observe that. The declaration raises that threshold for this tool alone. It is
not Host capability detection — nothing is probed, the value is static, and a
Host that does not recognize the key ignores it, as the MCP specification
requires. Measured on Claude Code, it makes the full 24,000 chunk_tokens
usable.

If the framed body fits, the tool returns it once. Otherwise the first ordinary
call immediately returns Chunk 1. Each Chunk preserves UTF-8 and complete Entry
boundaries, every Entry appears once in formal order, the Header appears only
in Chunk 1, and only the final Chunk has the end marker. A single Entry larger
than the configured budget fails without truncation.

The existing `overview-chunk-receipt/v1` proves Chunk order, Entry ordinals,
bytes, token estimate, SHA, cursor, and completion. The final Chunk also
repeats `body_sha256`, `body_utf8_bytes`, `entry_count`, and `estimated_tokens`
alongside the Challenge so the Host has every confirmation and attestation
input in one place, and full-delivery Chunks include optional additive
`section_ordinals` ranges (directory or database namespace to contiguous
`first_ordinal`..`last_ordinal`, up to 64 sections per Chunk, omitted on
deltas) without altering formal body bytes. A reconstructable v1 cursor
carries the Index, Chunk budget, next Entry ordinal, and prior Chunk SHA; an
opaque v2 cursor binds the same chain state through the server's retained
delivery. Invalid, skipped,
reordered, cross-Index, or cross-configuration chains fail closed; an exact
replay of a genuine cursor idempotently re-serves the identical Chunk. A Host
confirmation counts only for a body the server has sent to its end, to that
Host session, since its last fresh request: a fresh request supersedes the
earlier deliveries of the same scope, so an earlier proof never vouches for a
reload that was not read to its end. A delivery that started before the latest
compaction declaration may still continue by its held cursor so an active
conversation can finish reading it, but it remains pre-compaction and cannot
confirm or attest current post-compaction cognition
(`stale_pre_compaction_delivery`); establishing a reliable receipt requires a
complete in-order delivery started in the current post-compaction generation.
No persistent delivery Session or transaction is created.

A Volumes v1 delivery whose governance is aligned is prepared once and reused
for continuation (#132). The first request runs the complete governance
assessment, frames the body, and records a guard over its inputs: the
effective configuration and the raw config, Baseline, and Curation bytes, the
composite CognitionSet identity, Safe Inventory membership and Git status, the
rules identity and blockers, and the raw SHA-256 and size of every index and
observe source. Each continuation re-checks that guard, which costs an
inventory listing and, per governed source, one stat against the fingerprint
cache that scan and Maintain already trust (a changed size or mtime is hashed
again), instead of repeating the policy evaluation and rebuilding the body, so
a continuation that took over a minute on a large repository takes seconds,
and one that reread every source on Windows no longer does. The cursor of such a delivery is a compact opaque token starting with `v2:`
and bound to the MCP Host session (the server resolves scope identity, Chunk
budget, and prior Chunk SHA from its retained delivery rather than embedding
them in the token): a changed input answers `overview_snapshot_changed`, and
expiry (15 idle minutes or 60 minutes in all), eviction, a foreign Host, or a
process restart answers `overview_session_unavailable_restart_required`. In
every such case the Host starts again at Chunk 1; nothing is reconstructed from
a `v2:` token. The
proof halves submitted after the chain reuse the same delivery, so the
Attestation call no longer repeats the assessment either. A repository with
an enabled Database Volume reuses deliveries too: the guard binds the
accepted Database Baseline and every Evidence file, the only things Database
governance reads. A pending scope change or source warnings keep the live
path, as does a delivery the server cannot retain within its 32
deliveries and 64 MiB; those chains carry the reconstructable v1 cursor,
which an unchanged Index and Chunk budget still accept across process
restarts. Successful Volumes responses carry `_meta.aoci_work` with
`governance_evals` and `body_builds`, counters that let a suite prove which
path served a call.

For Volumes v1, Overview reads live governance from the same read-only facts
calculator as Verify, Check, Guide, and Maintain. It does not reuse a prior
Ledger conclusion or require Verify History. A clean Code-only repository has a
legal Database-absent state, while an enabled Database Volume must have current
Evidence and cognition. Missing/orphan/stale/unbaselined objects, pending
Curation or observe review, ownership conflict, budget failure, pending
transaction/Recovery, third-party conflict, or invalid structure keep
`governance_aligned=false`.

The first body or Chunk binds that assessment to its scope/body identity and
the current formal composite and Baseline bytes in small in-memory MCP session
state. Continuation and Attestation compare the current snapshot to the bound
one, so a changed source, formal Volume, Baseline, transaction, Recovery, or
conflict cannot be combined with the old body for Level 4. Git HEAD alone is
not part of this binding; commit-only changes do not invalidate otherwise
identical cognition. Ledger and Verify History remain optional audit side
effects, not alignment prerequisites or formal identity inputs.

There is one ordinal sequence. For Legacy Whole-Index,
`formal_entry_ordinal` is the 1-based position among formal Entries; Header
content, comments, blank lines, Section/Overview/Chunk markers, receipts, and
Metadata do not count. Volumes uses the existing canonical object order within
the requested scope. Chunk first/last ordinals, Challenge ordinals,
Attestation answers, and coverage all consume this exact shared sequence; there
is no display or implicit-offset ordinal.

When `continuation_required=true`, an AI Agent must submit the exact returned
cursor and continue automatically. It must not ask the user to continue,
start the business task, or state a partial system conclusion. Search, scoped
reads, and Entry lookup can answer local questions only after acceptance; they
cannot repair an incomplete Whole-Index chain or failed Attestation. Host
truncation, missing/duplicate/reordered Chunks, or cursor or
Index/configuration changes stop the cognition chain. Attestation failure
stops complete-cognition acceptance and semantic retry, not honest answers or
source-bound work. Before Attestation completes,
Memory, source, Spec, direct `aoci.txt`, historical sessions, and local AOCI
reads are prohibited as cognition supplements. Each Chunk is requested in its own
tool call: several Chunks fetched in one script and printed together are the
usual cause of a truncated Chunk, and a smaller `chunk_tokens` does not cure
that. When a Host collapses inline tool output for display while saving that call's
complete output to a per-call file, reading that file through its end
(with the body-end marker on the final Chunk) counts as received rather than truncated: do
not stop, lower `chunk_tokens`, or ask the model to hash the spilled file
itself (a pseudoterminal may normalize line endings). Integrity is still proved
by `host_delivery_confirmation` and Attestation. Only when bytes are genuinely
missing with no complete carrier is the same cursor requested once more; the
server returns the identical bytes and `chunk_sha256` proves it. Only when
that single Chunk is truncated again does the Agent stop, and the user may set
a smaller valid `overview_delivery.chunk_tokens` value and restart. AOCI does
not detect Host capacity or shrink Chunks automatically.

After the final Chunk, the Host verifies the aggregate
`overview-delivery-receipt/v1` and submits the existing ten-ordinal
`model-cognition-attestation/v1`. Delivery integrity, machine Entry coverage,
Challenge binding, and model-reported mastery remain separate. Only a complete,
continuous, Host-confirmed, aligned chain with a passing Attestation can set
complete cognition reliable.

Initial establishment keeps that strict standard and also blocks unbound
Root/Meta, Migration, layout-wide, and other system decisions after a partial
or failed Attestation. A context-compaction refresh with complete transport,
unchanged cognition identity, aligned governance, and no pending Recovery or
third-party conflict consumes its refresh generation even when Attestation is
partial or failed. It records an uncertain receipt, returns
`full_system_claim_disabled_source_bound_task_continuation_allowed`, and lets
the Host continue the existing source-bound task without another automatic
Overview. Local or historical evidence still cannot repair the Attestation.

The model submits semantic Challenge answers once from the delivered index. It
may correct one same-response JSON Schema or field-format error without
changing answers; a result short of the pass share (at least 80 percent of
the ordinals fully correct, at most one object identity miss) is final and
records an uncertain receipt. Challenge Metadata includes only ordinals and binding data, never target
identities, Tags, F, or answer summaries.

Each Challenge and Attestation explicitly binds the current `index_sha256`, the
SHA-256 of the current ordered formal Entry/object sequence, and the current
Entry count. The digest covers all three facts plus the selected current
ordinals. Selection is recomputed only from the current sequence: one object is
chosen from every current stratum, the most important one there (highest C),
ties broken by a key salted with the delivered scope identity, then reported at
its current ordinal. A changed index draws afresh, and no prior ordinal, prior
Entry set, or old Attestation can validate against the new Index.

For a Code object, the Attestation accepts either the exact delivered
repository-relative path or its one-to-one `code:<path>` canonical identity.
It performs no path cleaning, case folding, basename lookup, or fuzzy
resolution. Database objects still require the exact `database://` identity
and Tag matching remains exact. Core F is judged as a semantic match (a
paraphrase or dropped clause of the delivered F still counts; another Entry's F
does not), and the Challenge passes at 80 percent or better with at most one
object identity miss — the Challenge measures assimilation, while the Host
receipt already proves the bytes arrived. Below the pass share the Attestation
grades partial; fail is reserved for a foreign envelope or no correct answer.

`host_delivery_confirmation` and `model_cognition_attestation` bind the same
delivered body and may be submitted together or in separate calls in either
order; the server remembers each half for the delivery until both are present,
and a fresh complete delivery attempt resets that memory.

`system_mastery_percent` is a self-assessment of system-framework knowledge:
architecture, module responsibilities, strong relationships, stable external
contracts, and high-entropy safety and maintenance constraints. It is not
complete source, branch, identifier, test, or runtime knowledge, and does not
remove the need to read source before modifying an object. Report it separately
from machine Index coverage.

Overview also reports an additive human status without changing the existing
reliability fields: Level 0 `no_cognition`, Level 1 `index_loaded`, Level 2
`delivery_verified`, Level 3 `cognition_verified`, and Level 4
`cognition_governed`. Level 2 explicitly means that project cognition was
loaded and Host delivery was verified while strict complete-cognition
verification is unfinished. It must not be described as no cognition or as a
failure to understand the system. `model_full_cognition_reliable`,
`cognition_assimilation`, and `governance_aligned` retain their existing
meanings.

Successful ordinary user feedback is one short sentence with actual Entry,
token, Chunk, Challenge, coverage, and mastery results. A delivery failure is
one short sentence with received/total Chunks, approximate coverage, the
reason, and an explicit statement that complete system cognition cannot be
claimed. Confirmed delivery with an absent, partial, or failed Attestation is
reported instead as loaded and delivery-verified with complete cognition
verification unfinished. Detailed cursors, SHA values, Metadata, and
Attestation JSON remain machine evidence.

A Host whose context cannot hold the Whole-Index after a compaction gets the
capacity stop instead of an endless reload: once the server has watched a
compaction reload be interrupted by another compaction, a fresh request for a
scope at least that large, made while a compaction refresh is pending, answers
`delivery_mode=capacity_stop` with `fallback_reason=host_context_capacity_exceeded`
and no body, consumes the refresh generation, and leaves the task to continue
source-bound. When the server's concurrent online Host tracking table is full,
an overflow Host declaring `context_compaction` likewise stops conservatively
with `delivery_mode=capacity_stop` and
`fallback_reason=server_capacity_tracking_saturated` (distinguished from a Host
capacity verdict in both `fallback_reason` and `host_capacity.compaction_reload_reason`).
`check_only` shows the whole chain's cost first: `delivery_plan`
carries the estimated tokens, framed-body bytes, `chunk_tokens`, and
`chunk_count`, and `host_capacity` says whether a compaction reload of that
scope would deliver or stop (and why). Ledger events of one chain share a
`delivery_chain_id`. See [`cognition-refresh.md`](cognition-refresh.md).

Incremental delivery (the contract's section "Incremental delivery (L5)",
since 0.2.0-rc1) spares a long task the complete re-read. After a
passing Attestation, a later ordinary call carrying
`delta_since=<scope_identity>`, made after a probe pass over the current
identity, delivers only the objects changed, added, or removed since that
body, in the same framing and Chunk rules, and is attested over exactly that
delta; a pass re-anchors the base, a partial or failed Attestation drops it so
the next request is complete. Without a base in this process, without the
probe pass, while a compaction reload is pending, past half the objects, or
when the delivery cannot be retained for its proof, the call answers the
complete scope with a `fallback_reason`. It never establishes initial
cognition and never answers a compaction reload. The capability manifest
lists `overview_delta`, and `delta` and `chunked_delta` join the delivery
modes.

With a normal AOCI MCP, use Rules, the automatic Chunk chain, then Attestation.
Direct segmented reading of `aoci.txt` is only a no-MCP fallback or diagnostic;
it lacks equivalent Chunk-chain integrity, governance and Baseline state,
pending-transaction protection, and Attestation proof. No second file-read
protocol is defined.

The normative contract is
[`aoci-overview-delivery-v1.txt`](../spec/public/aoci-overview-delivery-v1.txt).

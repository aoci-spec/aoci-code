# Cognition Volumes v1

The runtime exposes derived Lineage, database-to-code Impact, Evolution, and a narrow
relation projection. None is a Volume or fact source, and none has a write or
recovery lifecycle. Scope Change now preserves and guards existing formal
Volume fingerprints when it advances its owned business-source Baseline
projection. See
[`aoci-system-cognition-runtime-v1.txt`](../spec/public/aoci-system-cognition-runtime-v1.txt).

Cognition Volumes v1 is additive. Fresh initialization now creates a semantic-
free Code-only Volumes repository. Existing Legacy monolithic repositories
remain supported and are not migrated automatically. Reads cover Root, Meta,
Code, and model-authored Database table FRAS. The current contract lets the model submit deterministic
multi-object Code, Database, or mixed Code+Database batches within an already
declared layout, using current source or accepted saved Evidence and the same
existing governance transaction. Existing single-object inputs remain
compatible. The CLI exposes read-only Bootstrap/Migration planning,
new-repository approval-bound Root-last Bootstrap Apply, and a
separate, Snapshot- and Mapping-bound Legacy Migration with exact pending
Rollback and a strictly eligible completed Reversal. Neither path edits an
existing normally used layout; general Root/Meta editing, Volume deletion, and
multi-Volume lifecycle updates remain unavailable.

The narrow Database Cognition Bootstrap is a separate lifecycle exception: an
aligned Code-only layout with explicitly accepted Schema Evidence may add only
the Database descriptor, marker-only Database Volume, and Baseline fingerprints.
When the active Baseline already contains the Root, Bootstrap requires that
binding to match the exact Root preimage and advances it to the descriptor-bearing
Root postimage in the same transaction without changing its Managed Scope role.
An unmanaged Root is not enrolled by Bootstrap. A later Scope Change may reconcile
the one canonical historical Root/Baseline state produced by older Bootstrap
versions, but arbitrary Root drift remains a stopped conflict.
It does not provide general Root/Meta editing or Volume Apply.

## Lifecycle command routing

Fresh and existing Volumes repositories use the current Guide and ordinary
no-argument `aoci_maintain`. The model authors the complete current
machine-issued batch and submits it through `aoci_update_entry`; a successful
non-final batch returns to Maintain, and the final batch (remaining=0)
closes the task: its `terminal_proof` carries the verdict Verify, the
aggregate Check, and Guide would compute, so none of them needs to run
afterwards. They stay available to CI and to a person.

`status --deep` remains a Legacy-only read command. `index score` reads both
layouts: on a Volumes repository its nine dimensions are projected from the
governance facts Verify and Check report (coverage and freshness from the Code
drift, token from the Whole-Index budget, escale from the E scale audit), and
its JSON adds `layout`, `volumes`, and `budget`. Neither is a maintenance
command for a Volumes repository. Existing Legacy repositories keep those reads
and the migration route and are otherwise read-only since 0.2.0; this
compatibility does not make Legacy the Fresh default.

The four responsibilities are deliberately singular:

| Asset | Sole authority | Excludes |
| --- | --- | --- |
| `aoci.txt` | Repository identity, project overview, cross-domain boundaries, explicit layout and dependencies | Business Entries, dictionaries, live hashes/counts/status |
| `aoci.meta.txt` | Shared object/FRAS protocol, S discipline, code/database dictionaries and calibration | Business Entries and execution state machines |
| `aoci.code.txt` | Code sections and model-authored file Entries | Project overview and copied Meta rules |
| `aoci.database.txt` | Database namespace sections and one model-authored Entry per table | Schema/column/constraint sub-Entries and copied Meta rules |

## Historical Code roots and clones

An absolute path in an `aoci.code.txt` directory section header is the
historical structural coordinate captured when that section family was
created. It is not the active repository location, a path used to read source,
or part of a Code object's semantic identity. The runtime repository root is
resolved for each invocation; an explicit `--repo` binds it directly and takes
precedence over repository discovery.

On a clone or move, AOCI maps the consistent historical section root to the
current runtime root and resolves each object to a repository-relative path.
The canonical Code identity remains `code:<repository-relative-path>`, so the
same Entry order and object identities remain valid without rewriting the
index. Ordinary reads preserve the historical section text. New sections in an
established index reuse its safely resolved historical root rather than
injecting the current clone path; an ambiguous or inconsistent mapping fails
closed.

Since 0.2.0 a new index records the neutral root `/<repository>` instead of
a machine path, and its starter Meta says so in one comment line, so a reader
that has nothing but the index file still knows that `===/<repository>/docs/===`
means the `docs` directory of whatever checkout holds it. An index created
earlier keeps the root it records until `aoci index relocate` rewrites its
headers to the neutral root and adds that Meta line, one receipted transaction
over Meta, Code Volume, and Baseline that running the command again resumes
after a crash.

This section-header rule is separate from the Root Manifest's `#Volume path=`
field. A declared Volume asset path such as `aoci.code.txt` must be normalized
and repository-relative. The absolute historical coordinate inside that Code
Volume is neither a Volume asset path nor the runtime root.

Historical roots are committed text and can disclose creation context even
though they are not runtime dependencies. Before publishing a repository,
review them for hostnames, user names, secrets, and private directory topology.
Do not hand-edit `aoci.txt`, `aoci.code.txt`, or the Baseline to change that
context; use only a formally supported cognition lifecycle when a rewrite is
actually required.

Code and Database are optional. Root+Meta is valid. An undeclared Volume is
`absent`; a declared valid file is `present`; a declared missing or damaged
file is `invalid`. An undeclared fixed-name file is only an unmanaged candidate
and is not read. Empty-present and absent are distinct identity states.

The runtime makes those four authorities an explicit, mutually exclusive
ownership classification shared by Migration, Bootstrap, Verify, Check, and
Guide. `aoci.txt` is always Root-owned, so it must never also appear as a Code
Entry. A conflict is reported with its cause, expected and actual owner,
affected path, and safe repair action.

## FRAS density calibration

The starting Legacy index contained 875 formal code Entries (Header examples
excluded). Unicode-character and comma-item distributions were:

| Measure | p50 | p75 | p90 | p95 | p99 | max |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| F characters | 78 | 91 | 109 | 118 | 130 | 142 |
| R characters | 138 | 176 | 214 | 243 | 315 | 434 |
| R items | 4 | 5 | 6 | 7 | 8 | 12 |
| A characters | 34 | 50 | 111 | 157 | 358 | 1366 |
| A items | 1 | 1 | 1 | 1 | 2 | 9 |
| S characters | 168 | 220 | 301 | 336 | 421 | 599 |

The Volumes v1 candidate sets F at 160 Unicode characters, R at 360 characters
and 8 items, and A at 400 characters and 6 items. Those thresholds sit above
the existing F maximum and near/above the p99 code distributions while
rejecting dependency dumps and the extreme A outlier pattern. Database
fixtures cover lookup, ordinary business, 20+ and 50+ column evidence,
multi-foreign-key, transaction-core, append-only audit, and pure junction
tables. Their manually authored Entries remain within the same limits because
physical breadth does not increase cognition allowance.

Across the eight table fixtures, F is 38-75 characters, R is 1-50 characters
with 0-4 items, A is 11-54 characters with 1-4 items, and S is 1-130
characters. The 24-column and 56-column evidence tables therefore need no
larger allowance than the small lookup or junction tables.

If the new limits were hypothetically applied to the 875 Legacy Entries, 15
distinct Entries would receive a density finding: 0 for F characters, 4 for R
characters, 8 for R item count, 6 for A characters, and 1 for A item count
(categories overlap). They are deliberately not applied: Legacy v1 is
read-only since 0.2.0, so its Entries are never rewritten under the new limits.

The numbers above are a calibration record, not a second executable authority.
`internal/machinecontract.ObjectFRASV2Limits` owns the values consumed by the
validator. Legacy v1 is not checked against the new F/R/A limits. Findings ask
the model to regenerate the complete Entry and preserve the original evidence;
the program performs no truncation, semantic compression, or generation.

## Overview and identities

`aoci_overview` retains the nine-tool MCP surface and accepts `all`, `project`,
`meta`, `code`, or `database`. The explicit `meta` scope contains Root and Meta
without object Volumes. Root and Meta form every Volumes scope dependency
closure. Scope identity changes only when that closure changes; composite
identity always describes the whole layout. Both use typed, length-framed
encoding over raw-byte SHA-256 values, fixed order, descriptors, format
versions, and absent/present state.

Receipt v2 reports the requested/effective scope, Root/Meta hashes, delivered
Volume facts, scope availability/state, object counts, scope/composite
identities, reliability flags, and refresh facts. `delivered_volumes` is empty
when no Volume bytes were delivered. A partial, token-fallback, or absent
delivery is never marked reliable. Every ordinary explicit call returns the
complete selected dependency closure when a coherent snapshot is available;
only `check_only=true` returns compact checkpoint facts. Dirty or Stale formal
cognition is delivered with unreliable flags. Pending recovery, damaged
participants, and concurrent formal-asset changes fail closed without a mixed
body. Legacy keeps its no-argument call shape and Receipt v1.

`aoci_header` returns Meta in Volume mode. `aoci_search` filters object Volumes
by scope. `aoci_get_entries` keeps Legacy/Code paths and adds Volume object
references, including `database://source/namespace/table`.

The Meta created by Volume-first `init` is the complete formal generic
authoring authority (scheme A), not a structural placeholder that needs a
project-specific Root/Meta authoring phase. Here “ready” means its protocol,
compact Tag grammar, A/B/C/optional-D/E dictionaries, S quota authority,
canonical relation rules, and a legal Code Entry example are complete and
machine-parseable. Project semantics are still absent until the model authors
Code objects; Root may remain the structural repository entry.

For a new Volume-first `init`, the starter Meta supplies fixed, general-purpose
expanded A and B vocabularies for both Code and Database, every C importance
digit from 1 through 9, no D dictionary, and the unchanged E L/M/S/T scale. D
remains available in the compact grammar when a repository's formal Meta
declares it. In the starter B vocabulary, `G` means genuinely cross-domain;
`Z` in starter A or B means the evidence is understood but no named category
fits. Neither unknown nor insufficient evidence may be hidden as `Z`, and a
classification gap is not an S constraint. These defaults affect only new
initializations. Existing repositories retain their formal Meta and Entries
without automatic migration or retagging.

New Tags have one canonical physical form: compact `A+B+C+[D]+E`; `EG7T` is a
legal example under the starter Code dictionary. Dotted Tags remain Legacy read
compatibility only. `ParseTags`, the scoped Meta dictionary parser, normal Entry
validation, loaded object validation, candidate validation, and projected
Volume validation share this decision. A valid Meta plus an invalid candidate
returns a complete candidate `RepairFinding`. An unavailable or conflicting
Meta returns an asset-level `stopped` result for `aoci.meta.txt` and never a
zero-index candidate Finding.

For every affected authoring domain, Guide and ordinary no-argument Maintain
use one shared assembler. They return the exact formal Meta bytes also returned
by `aoci_header` plus compact Tag, FRAS, S-quota, canonical-R rules, and a
complete parser/validator-proven Entry example. `authoring_meta` is never
modified or supplemented. Consequently an older valid formal Meta remains
usable with a newer runtime without a Meta rewrite. Code-only returns Code;
Database-only returns Database; mixed authoring returns Code then Database.
`R` uses comma-separated managed identities such as `code:path/to/file.go` or
`database://source/namespace/table`, uses `-` for no strong relation, and does
not accept prose or mechanically copied import lists. A repeated unchanged Meta
failure routes to `repair_meta_tag_dictionary`, not generic replan or candidate
resubmission.

Since 0.2.0 the contract travels once per server process and refresh
generation: the first candidate-carrying Maintain of a generation carries
`instructions` and `authoring_meta`, the next ones carry `instructions_ref`
(the contract's SHA-256, the generation it was delivered in, and
`recall_input: include_instructions`). If the text is gone from your context,
call `aoci_maintain` with `include_instructions: true`; after a
context-compaction reload that completes an Overview the contract comes back by
itself, because the generation advanced. Those later rounds have the contract's
bytes for candidates, so they issue more of the same ordered targets than the
first; the Guide shows the first round's number. A Code candidate no longer
repeats `batch_id`: the batch is `code_plan.batch_id`, which
`aoci_update_entry.code_batch_id` names; Database candidates keep theirs.
A batch item needs only its `path` (a Database item its `object_ref`) and its
`new_entry`: the server takes `source_sha256` and `candidate_id` from the issued
batch and checks them as it checks copied ones, so a source that moved after
Maintain is still refused before any write.

`ParseTags` and formal object loading retain dotted Tag and bare-R read
compatibility. New Volume Entries, and updates that actually change the
corresponding field, require compact Tags and exact canonical R identities.
Rejected dotted or bare authoring is a candidate `repair_required` result with
complete Repair Finding identity and zero formal writes; AOCI never silently
turns `main.go` into `code:main.go`.

For each complete current machine-issued candidate set, AOCI runs the deterministic Impact Resolver
first. Only explicit candidates enter Write: `[code]`, `[database]`, or
`[code,database]`. Canonical forward/reverse relations may add objects to
Review and their Volumes to Guard, but never synthesize another candidate. Root
and Meta always guard a Volume update. A relation-crossing single-Volume update
also guards the related object Volume. Relations that name a missing, unmanaged,
later-batch, or ambiguous target simply contribute no edge: they are accepted
and persisted exactly as written, produce no Finding, and never trigger a replan.
The machine never compares one Entry's relations against another Entry — that
graph is what the model builds by reading the Whole-Index. All Code and Database
candidates are applied in memory before Code, Database, and the combined
Baseline/Binding are each written at most once. The model-authored R is never
dropped or rewritten to fit transport.

Machine maintenance watches source bytes, so an Entry whose file did not change
can still go semantically stale when the system around it moves — a removed
mechanism its S still cites, a renamed contract its F still describes. After a
system-level semantic change lands, run one explicit `cognition_optimization`
pass (or read the Whole-Index and update the affected Entries directly) so that
class of drift gets a model review instead of rotting silently.

The pass orders its review candidates deterministically: Entries over their
C-band maximum first, then Entries over their target, then Entries at C7 or
above whose S is `-`, then Entries whose E scale letter contradicts the
source line count, then the rest by C and size. Each candidate names its
`selection_reason` (`c_band_target_overage`, `s_absent_high_importance`,
`e_scale_mismatch`, `explicit_object_ref`, or `c_importance_and_entry_cost`). An empty S on a
high-importance Entry is a review signal read off the Entry, not a verdict:
the model looks at where the object's behaviour is decided and either authors
the constraint or returns the Entry unchanged, and an all-unchanged batch is a
valid result. `aoci verify` and `aoci check` report S coverage per C band and
suggest this pass when more than a quarter of the C7+ Entries carry `S:-`.

If an Update response is lost, retry the same batch and entries. An exact
retry of the last completed batch returns success without writing again.
To resume an open pass across restarts, use `intent=cognition_optimization`
without `object_refs`. Once a pass completes, opening another pass issues a
new batch ID even if a revert restored the original Entry. This lets a
review apply the same change again (A → B → A → B).

Existing open batches can finish after upgrading. If an older build already
stopped on that cycle with `cognition_optimization_transaction_postimage_invalid`,
check for pending Recovery and verify ordinary alignment first. Once aligned
with no pending write, request the affected `object_refs` explicitly and
review the newly issued batch. Keep the transaction history intact.
Older builds reject the new `optimization_id` field when reading a bound
batch receipt. Finish the pass and any pending Recovery with the writing
version before downgrading.

If an optimization batch commits its writes and archives its `entries-*.json`
receipt, but post-commit inspection finds ordinary governance drift outside the
batch (for example an outside file edited mid-batch, with no snapshot-lock
failure or attached Observe review stop), `aoci_update_entry` stops with
`next_action: call_no_argument_aoci_maintain_for_current_machine_batch` so the
caller aligns ordinary governance first and then resumes the same pass with
`intent=cognition_optimization`; recovery-cleanup, snapshot-lock, and
checkpoint-advance failures keep `next_action: retry_same_cognition_optimization_batch`.

The projected CognitionSet must pass the same loader, FRAS-v2, Volume boundary,
Meta dictionary, identity, and single-Entry relation form checks before the existing Diff/P-23,
write lock, CAS, AtomicWrite, Baseline, Ledger, governance receipt, and Recovery
pipeline is entered. Target files require their exact planned preimages. A
second-Volume failure never reports success: the existing Entries recovery
receipt records typed preimage/postimage transitions and the same complete
candidate safely rolls the batch forward. Successful recovery is idempotent.
The same receipt retains bounded exact Volume preimages and the Baseline
preimage identity. Before Baseline advancement, a policy-selected rollback
restores only proven transaction postimages in reverse order through the same
CAS and archives the receipt; changed guards, Evidence, Baseline, or
third-party bytes hard-block.

The AI Agent supplies only complete model-authored Entries and machine receipt
identities. Code uses the source-file SHA-256. The compatible direct Database
path still uses the current raw Database Volume SHA-256 from Receipt v2. The
Database Cognition candidate-receipt path uses a machine-owned `batch_id` and
per-table `candidate_id` to bind the raw Volume preimage and target
`table_evidence_sha256` separately, without overloading `source_sha256` or
asking the model to copy both hashes.
The AI Agent does not supply the Change Envelope, Write Set, Guard Set, write
order, or recovery state. Normal results identify the affected Volume or
Volumes while internal consistency details remain hidden. The Legacy
governance path is unchanged and no parallel system exists.

## Daily governance

Verify, Check, Guide, and no-argument Maintain consume one private deterministic
facts assessment. Root+Meta, Code-only, Database-only, and Code+Database are
all complete legal layouts; an undeclared domain is `not_applicable` and adds
no debt. Verify distinguishes structural validity from governance alignment.
Check is successful for aligned Volumes instead of returning a read-only
placeholder. Guide returns one of `aligned`, `authoring_required`,
`evidence_required`, or `blocked`. Every surface projecting those facts
(`verify`, `check`, `status`, `scope status`, Guide, Maintain, and the
embedded engine) reports `code_drift_status` (`evaluated`,
`not_evaluated_due_to_blocker`, or `not_applicable`) and
`code_drift_status_reason` (`scope_change_required`, `managed_scope_invalid`,
or `code_drift_unavailable`) so unevaluated Code drift is never confused with
zero drift; both fields are omitted when no active Baseline exists, and pending
Observe review (`observed_pending`) does not block Code drift evaluation and
reports `evaluated`.

When concurrent sessions collide on `aoci_update_entry`, stopped
`write_conflict` answers separate retryable concurrency from conservative
stops: stale plans, candidate source changes between Maintain and Update, and
normal index lock timeouts guide callers to wait briefly and call no-argument
`aoci_maintain`, whereas a directory lock that cannot auto-reclaim points to
inspecting `.aoci/lock` and formal-asset restoration blockers keep
`restore_formal_assets_from_one_commit` consistent across `next_action` and
`findings[].safe_repair_action`. When `aoci_maintain` itself times out waiting
for the index lock, it returns an MCP tool error prefixed with
`[write_conflict]` and `Next step:` guidance. Lock reclaim rules are unchanged;
the timeout text says when the holder's PID is not running in this process's
view (it exited or runs in another container or PID namespace) and roughly
when the stale rule will reclaim the lock, advises ending a long-held holder
only when its recorded process identity matches, and otherwise asks for
`.aoci/lock` to be inspected.

No-argument Maintain selects the affected domain automatically and emits one
current machine batch of exact model authoring targets:
at most 50 exact model authoring targets by default, never more than
200 exact model authoring targets (the wire ceiling), and cut earlier where the
response would exceed the transport budget `maintain_transport_budget_bytes`
(default 24 KiB), so a batch of new Entries carries more candidates than a
batch of long existing ones. Maintain uses trusted cached line counts to cut
at 20,000 lines of reading. A file known to exceed that limit travels alone.
`authoring_batch.source_lines` says how much the batch asks the model to read.
The team cap and the budget move it (`aoci config
set code_cognition_batch_entries N`, `aoci config set
maintain_transport_budget_bytes B`). The batch comes with Review/Write/Guard
closure and the affected-domain authoring contract. With candidates present,
the review and write lists hold up to five items. Maintain reduces those
samples and the governance samples when the serialized response needs more
room, then cuts the batch further if needed. Their complete counts travel with
any shortened list. If one object with its required fields still exceeds the
budget with empty samples, Maintain delivers it alone with
`authoring_batch.transport_budget_exceeded: true`. An already delivered sibling
or optimization batch also travels whole with this marker when it exceeds a
lowered budget. Maintain recuts undelivered work under the new budget. The
host opens the full tool result or its attachment, then submits the complete
batch with its required review or removals. The combined ceiling for candidates
and Code removals is 200. `orphan_remove_candidates_total` gives the full orphan
count, and `authoring_batch.remaining` includes Code removals left for later
batches. A pure Database response without Observe review or orphan
removals uses its independent Evidence limit. Adding required Observe review
puts the whole response under the team transport budget. Use the
[terminal review path](managed-scope-and-budget.md#approving-a-change) when
the Observe list exceeds the MCP listing limit.
Verify and Check report the complete governance lists. The response separates the
logical plan from the complete current machine batch with `total_targets`,
`max_entries`, `included`, `remaining`, batch and Composite/Scope identities,
and a continuation action. The limit is per request and atomic Apply, never per
Whole-Index or Managed Scope. After a successful non-final batch, call Maintain
again against the new preimage; Guide cannot report complete while debt remains.

`init`, `scan --dry-run`, and `scan` estimate rounds for the first Code build
using Maintain's batch limits and the paths remaining in each round. With the
fingerprint cache enabled by default, the estimate assumes a normal `scan`
will save the measured line counts for Maintain. The estimate may be high when
a recently written file is still in the cache trust window. When caching is
disabled, file reads still contribute to the displayed source-line total, and
the estimator and Maintain reserve the widest scale evidence.

Database authoring, an orphan-only cleanup batch, and a separate Observe
review under a human approval posture can add rounds. The estimate assumes
one lead MCP session reuses its authoring contract. Restarting the MCP service
mid-build resends that contract and can add rounds.

Parallel current batches (the Volumes contract's section "Parallel current
batches (L4)") are implemented since 0.2.0-rc1. Under the team key
`code_cognition_parallel_batches` (absent is 3, 1 keeps one current batch per
Maintain, the ceiling is 4; work that fits one batch is always that one
batch, byte for byte) one logical plan keeps up to N
sibling batches outstanding: Maintain delivers the first as the current batch
and lists the others under `code_plan.siblings` with their state, and
`aoci_maintain` with a sibling's `batch_id` delivers that sibling whole. The
siblings apply in any order: a sibling's Apply is accepted when the plan
preimage plus the applied siblings, replayed through the editor, reproduce
the current Code Volume byte for byte, and two Applies at once serialize on
the governed-batch lock. A change that is not a sibling's Apply invalidates
every outstanding sibling and the next no-argument Maintain plans afresh; one
target's source drift invalidates only the sibling holding it. `remaining`
counts the targets no sibling holds, and the plan completes when every
sibling has applied.

Parallel batches are the lever on the first build, the hours a user waits
longest for. `aoci scan` says what they make of its estimate: under the team
setting, the rounds each session takes, measured with the cut Maintain makes
for that many siblings (fewer Entries per session and round, more in total);
on a repository pinned to one batch, what four would take and the
`config set` that turns it on. A Maintain that lists siblings carries one
instruction line telling the Agent to hand each to its own session (a
subagent that calls `aoci_maintain {batch_id}`, authors, and applies) and to
call Maintain again once every sibling is applied. A Host working in one
session authors the batch it was given and calls Maintain again. The first
batch reserves space for the sibling listing. Siblings nobody fetched are
released when the first applies, and from then until the work is done Maintain
issues single batches at full size. A sibling listing names each batch, its size, and its
state, never its paths. Since 2026-11 three siblings are the default for work beyond one
batch; `aoci config set code_cognition_parallel_batches 1` keeps one batch
per Maintain.

Code candidates in ordinary Maintain and `cognition_optimization` include
`file_lines` when the counted source bytes match `source_sha256`. They include
`expected_e` when the Code section of Meta assigns those lines to numeric bands;
overlapping boundaries can return several symbols. Missing or unreadable
sources and digest mismatches omit both facts; absent or unparseable thresholds
and gaps omit `expected_e`. Zero lines is an explicit value, not missing evidence.
These are advisory facts, not a generated Tag or Entry. The host still reads the
source and authors the complete Entry. Existing source/CAS/recovery checks and
warning-only E-scale validation are unchanged.

The batch is sized so the model authors it inline as the arguments of one
`aoci_update_entry` call: no intermediate files, helper scripts, or shell
staging are needed, and a lost context is recovered by calling Maintain again,
which reproduces the same batch and candidate identities from the unchanged
repository. Candidates, plans, and receipts travel complete for the machine
batch. Per-item governance enumerations (`governance.findings`,
`governance.code_drift.*`, `sets.review`, `sets.write`) keep a leading sample
of at most 20 items, or at most five while the response carries candidates,
and report complete counts under `governance.list_truncation`,
`sets.review_total`, and `sets.write_total`; `aoci verify --json` and
`aoci check --json` still list
every item. Raise the batch only when both the Host window and the model can
carry it — a 1,400-file repository at 200 per batch answered its first Maintain
with roughly 330 KB, which no Host displays inline.
Database candidates include accepted Evidence identities
and a complete legal Database example without requiring a preliminary explicit
scope call. Maintain creates no semantic candidate and performs no formal
write. Code orphans appear as `orphan_remove_candidates` beside the batch and
are dropped through the batch's `removals` in the same transaction (with
nothing to author, Maintain answers `remove_orphans_in_update_batch` and
removals alone close them); a removal that is not a reported orphan is a
`repair_required` finding with zero writes. `aoci_remove_entry` still removes
one orphan on its own and re-proves the orphan and relation/guard state before
using the existing transaction authorities; a Database orphan goes through it. Database assessment remains offline and
requires accepted saved Evidence.

The Apply that brings the last batch to `aligned` carries `terminal_proof`:
the governance result, `check_passed`, `guide_complete`, `guide_next_action`,
and the actionable findings, computed once from the facts Verify, Check, and
Guide share. None of the three needs to run after it; the task's cognition
closing ends with that result, and `aoci check` stays the CI gate. A proof
that still sees a blocker answers `aligned=false` and names the remediation.

When a result hands the next step to the CLI, it names the command. A
`blocked` or `evidence_required` Maintain returns the remediation a Host can
run itself: `scan` for a missing Baseline, `scope status` and `scope
acknowledge` for pending observations, both budget levers for an exceeded
budget, or a database snapshot and its acceptance. The spellings are the ones
the CLI Guide prints, composed from one machine-owned source, and each is
prefixed by the running server's own absolute executable path and by `--repo`
naming its repository root, because the MCP binary need not be on `PATH` and
the session's shell need not stand in the repository. Placeholders such as `{agent}`, `{policy_file}`,
`{source}`, and `{snapshot_sha}` (the `source_snapshot_sha256` the snapshot
returned) are the Host's to fill. The field is optional and advisory:
`next_action` stays the machine decision, and a blocked result names its
blocker there: `explicit_orphan_remove_or_resolve_blocker` only when
`orphan_remove_candidates` lists a Database orphan, otherwise
`close_pending_recovery`, `scan_to_establish_baseline`,
`restore_formal_assets_from_one_commit`, `activate_scope_change`,
`resolve_cognition_budget`, or `resolve_blocker`, in that precedence. The restore action is what a merge leaves; see
[After merging two branches that both maintained the index](troubleshooting.md#after-merging-two-branches-that-both-maintained-the-index). Observe-only blocking uses the review action described below;
it supersedes the earlier `acknowledge_observed_evidence` spelling.

Once the index is aligned and the Root still carries no overview (its
`#Global-Invariants:` line is `-`, as init wrote it), the aligned Maintain
and the final Apply carry `root_overview`: an invitation to author the Root's
two lines from what the model now knows of the whole system. `project` says
what the system is and does; `global_invariants` names the few constraints a
change anywhere must respect, or `none`. The model submits both, with the
`root_sha256` the invitation gave, as `aoci_update_entry` `root_overview`,
on its own. Every later Overview then opens with them. The invitation is
optional and never affects alignment; it stops once the line is authored.

When pending observations are the only blocker, the Guide returns
`next_action=review_observed_evidence`, and so does a Maintain that has no
batch to issue or whose posture needs a person: the Agent reads
`scope status --json`, reviews every reported observation and its affected
production, Spec, or Header evidence, and only then acknowledges the exact set
under the existing authorization policy. When the posture lets the model
acknowledge and there is a batch to issue, the review rides with the batch:
Maintain answers `authoring_required` with the candidates and the
`observe_review` listing, and the batch confirms it through its own
`observe_review: {review_digest, reviewed_by}`, recorded before the Entries
are written and reported beside the outcome. A stale digest is a zero-write
`repair_required` finding with the current listing. Required approval, drift,
CAS, Recovery, or another safety boundary still stops the affected action;
`blocked` alone does not finish the user task.

The action, ordered instructions, commands, and stop facts appear before large
diagnostic lists. Ordinary Maintain's batch action matches its top-level action even
when no candidate was issued or the index is already aligned. Other blocking
findings, including unknown ones, take precedence over the observe-review
action and suppress its acknowledgement shortcut.

Pending observations also have an MCP route. A Maintain that lists them
carries `observe_review`: the new, changed, or removed Observe paths with the
SHA-256 of their current bytes, the `review_digest` binding the complete list,
and `confirm_request`, the call that confirms it: the batch's own
`observe_review` when the review rides with the batch, otherwise
`aoci_maintain` with `intent=observe_review`. Either runs the `scope
acknowledge` transaction over exactly the listed bytes; a digest the current list no
longer has writes nothing and returns the current listing: the Maintain intent
answers `stale`, and the batch answers `repair_required`
(`observe_review_stale`) with `observe_review_current`. A
list too long to show in full carries no confirmation and goes through the
terminal route. See `managed-scope-and-budget.md`.

The current repair path closes an ownership-conflicting Entry,
which is one of those governed orphans. Ordinary
orphan removal never checks R references from other Entries; any dangling
relation it leaves stays model-owned. Ownership-conflict repair applies only
to an exact machine ownership-conflict finding whose expected and actual owners
differ and whose expected formal owner exists, with valid structure and no
Recovery or third-party conflict. Repair removes only the incorrect Volume
Entry through the existing transaction, guards every formal owner, and reports
that Root ownership was preserved and source and Database bytes were not
changed.

## Explicitly not implemented

- automatic or unapproved Legacy-to-Volume migration;
- general rollback after migrated Volumes have received a cognition write;
- Root or Meta updates after Bootstrap, Volume deletion, or identity changes;
- a parallel multi-Volume transaction or separate recovery system;
- Database Volume declaration or creation by Entry Apply, or by Maintain outside the auto-mode Database Cognition Bootstrap;
- automatic database FRAS generation.

PostgreSQL/MySQL/openGauss connections, read-only SQLite files, Canonical
Schema Evidence, an
independent evidence Baseline, and drift detection remain in the explicit CLI
Database Evidence Layer. The initial openGauss profile is limited to 6.0.5 LTS
in A/PG compatibility mode and ordinary non-partitioned base tables; unsupported
catalog features fail closed. Database Cognition authoring consumes only saved
local Evidence and never connects during Maintain/Apply. See
[`database-evidence.md`](database-evidence.md) and
[`database-cognition-authoring.md`](database-cognition-authoring.md).

The public consistency boundary is defined by the runtime contracts in
[`aoci-cognition-volumes-v1.txt`](../spec/public/aoci-cognition-volumes-v1.txt),
[`aoci-object-fras-v2.txt`](../spec/public/aoci-object-fras-v2.txt), and
[`aoci-database-table-fras-v1.txt`](../spec/public/aoci-database-table-fras-v1.txt),
plus [`aoci-database-evidence-v1.txt`](../spec/public/aoci-database-evidence-v1.txt)
and [`aoci-database-cognition-authoring-v1.txt`](../spec/public/aoci-database-cognition-authoring-v1.txt).
The public command, exit, and write classes are defined by the
[`AOCI-CODE CLI Runtime Contract`](../spec/public/aoci-code-cli-runtime-v1.txt).
Planner derivation and internal lifecycle design are outside the public
contract set.

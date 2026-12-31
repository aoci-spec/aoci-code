# Changelog

All notable public changes to AOCI-CODE will be documented in this file.

## v0.2.7

- Updated dependencies and resolved a reachable vulnerability in the MongoDB driver closure:
  - Bumped `go.mongodb.org/mongo-driver/v2` to `v2.11.0` and `golang.org/x/net` to `v0.64.0` (#283), addressing `GO-2026-7051` and updating `THIRD-PARTY-NOTICES`, `docs/supply-chain.md`, and `examples/engine-embed`.
- Fixed MCP batch recovery, CLI flag parsing, and error-formatting edge cases:
  - Unified `cognition_optimization` completion checks through `resolveBatchRecovery` so reapplying an optimization after a completed revert succeeds instead of returning `write_conflict`, and prioritized active hashed recovery keys ahead of archived v4 Code receipts so an older archive never shadows a newer interrupted write (#286, #287).
  - Updated command-group preflight checks to parse effective boolean `--help` flags read-only via `pflag` without mutating Cobra state (#284), and avoided double-quoting unknown command names in localized Cobra parse errors (#285).
- Improved authoring/CLI UX, host documentation, and delivery benchmark tooling:
  - Added localized CLI parse error messages (`en-US`/`zh-CN`), embedded the compact `probe_answers` JSON template in `probe.answer_instructions`, added bare-filename repair guidance for Code Entries containing a directory prefix, preserved `--agent qoder` / `--agent pi` in `init` Guide hints, and clarified Qoder/WSL integration, `database verify` exit codes, post-maintenance `cognition_state=uncertain`, and parallel subagent `include_instructions` usage.
  - Added native `--host=qoder`, full-chain vs L5 delta chunk accounting, `--scenario=control`, read-only `git_diff` and task-level DORA delivery metrics, and `compare-ab` to `scripts/blackbox/hosttest.py`, along with the bilingual DORA delivery baseline and A/B benchmark documentation (`docs/dora-delivery-benchmark.md`, `docs/dora-delivery-benchmark.zh-CN.md`).

## v0.2.6

- Decoupled the embeddable `engine` library from online database drivers and process-wide Locale mutation:
  - Moved live PostgreSQL, MySQL, openGauss, SQLite, and MongoDB catalog collectors and `database/sql` driver registrations into the CLI-only `internal/dbevidence/collect` package, and extracted pure BSON Canonical Extended JSON helpers into `internal/dbevidence/mongocatalog/extjson` so external callers importing `github.com/aoci-spec/aoci-code/engine` (including `examples/engine-embed`) require neither online database drivers nor the local openGauss `replace` directive; enforced via `scripts/check-deps.sh`.
  - Added read-only `textassets.ValidateLocale` and FIFO per-call `mcpLocaleLease` coordination (`mcptools.NewServerIsolated`), allowing one process to open and serve concurrent repositories with different Locales safely without mutating global `ActiveLocale`.
- Added operational retention, performance, onboarding, cross-platform UI discovery, and verified installer improvements:
  - Added symlink-safe `.aoci/verify_history` retention pruning (`internal/fs/retention.go`, keeping recent 30 days / max 200 `.txt` reports without touching `.aoci/ledger.jsonl`), fingerprint-cache line-count reuse in `internal/volumegovernance/escale.go`, and 5-engine database onboarding proposals (including MongoDB and SQLite) in `internal/onboarding/workflow.go`.
  - Added a private per-user MCP server registry (`internal/mcptools/service_registry.go`) merged into `aoci ui` discovery across Linux, macOS, and Windows with PID-reuse pruning.
  - Added verified official release installers (`scripts/install.sh` for Linux/macOS and `scripts/install.ps1` for Windows) enforcing TLS 1.2+, HTTPS-only no-downgrade redirects, fail-closed `SHA256SUMS` verification before extraction, Zip Slip protection, and optional Cosign bundle verification.
  - Merged community improvements: rejected MongoDB catalog values that collapse BSON types in Canonical Extended JSON (#280), dropped duplicate unframed body retention for full Overview deliveries (#281), and accounted for retained full Overview memory by component (#282).
- Hardened security, concurrency, recovery, database collector, and supply-chain boundaries across the repository:
  - Added component-level `O_NOFOLLOW|O_NONBLOCK` / Windows reparse-point regular-file opens across `safe_path`, `ledger`, `curation`, `scopechange`, `onboarding`, and `ui`; fixed stale `.claim` reclaim deadlocks, Linux `hidepid=2` liveness fallback, platform-aware Windows private directory mode checks (`privateDirModeSafe`), cross-platform atomic exchange artifact checks, `cognition_optimization` hashed recovery-generation lookup, `overview_session_v2` proof retention on overflow, and read-only side-effect suppression under unmet `min_aoci_version`.
  - Closed MongoDB URI `#`/`?` TLS-policy parser discrepancies, rejected mixed-slash UNC and `/??/` SQLite paths, hardened the vendored `openGauss-connector-go-pq` v1.0.8 patch set (RFC 3986 scheme detection, expanded password redaction, TLS cancel socket draining), and embedded Sigstore Public Good Fulcio root and intermediate CA certificates in `scripts/release/manifest` for offline X.509 chain verification with `--require-signed`.
  - Added an optional deterministic MongoDB lifecycle black-box suite (`scripts/blackbox/mcp_lifecycle.py --suites mongodb`), aligned `scripts/blackbox/hosttest.py` with native `aoci init --agent antigravity`, and upgraded this repository's cognition index to the expanded Meta dictionary and `cognition-budget-policy/v2`.

## v0.2.5

- Added end-to-end read-only MongoDB Collection Evidence and Database Cognition support (`database-collection-evidence/v1`, #135, #222):
  - Added the read-only catalog collector under `internal/dbevidence/mongocatalog` (contributed in #222) pinned to `go.mongodb.org/mongo-driver/v2 v2.10.1`, enforcing `mongodb://`/`mongodb+srv://` TLS validation, official MongoDB `buildInfo` verification (rejecting DocumentDB, Cosmos DB, and FerretDB), `include_tables`/`exclude_tables` collection filtering before `listIndexes` and two-pass stability checks, time-series backing bucket UUID guards, and redacted error classification without raw driver unwrapping.
  - Wired MongoDB collections, time-series collections, and views into `internal/dbevidence`, `internal/dbcognition`, CLI (`source access`/`inspect`/`snapshot`/`inventory`/`verify`/`baseline accept`/`evidence bundle`), governance, Database Bootstrap, and `capability-manifest/v1` (`mongodb_collection_evidence`), using Canonical Extended JSON so BSON scalar types (`$numberLong`, `$numberDecimal`, etc.) and nested key/pipeline order stay exact without inventing SQL columns or constraints, with independent component drift (`options`, `validator`, `indexes`, `view`) and fail-closed rejection on older binaries.
  - Updated supply-chain and license gates (`scripts/check-licenses.sh`, `THIRD-PARTY-NOTICES`, `docs/supply-chain.md`, `scripts/check-deps.sh`) for the 31-module release closure and added MongoDB 7.0/8.0 `-race` integration coverage in `full-confidence.yml`.
- Clarified `guide.recovery_pending.entries` in both `en-US` and `zh-CN` to limit replay to one attempt with the original complete batch and direct agents to stop retrying on `write_conflict` or missing payload (#257, #278).

## v0.2.4

- Hardened cross-process locking, CAS recovery, and forward-compatibility guards:
  - Passed `DefaultLockStale` across all `AtomicWriteCAS`/`AtomicCreateCAS`/`AtomicMoveCAS` lock acquisitions (preventing premature stale-lock takeover under cross-PID-namespace or `hidepid=2` environments), serialized stale `.reclaim` cleanup per inode, and avoided degrading transient Windows `os.Link` sharing violations to non-reclaimable directory locks.
  - Verified both Volume and Baseline preimages and re-proved orphan/ownership-repair status under `.aoci/lock` in `commitVolumeRemove` before discarding stale receipts or persisting new recovery receipts; fixed `index.Parse` warning handling in parallel-sibling recovery and zero-write replay; strengthened post-Apply alignment reuse with a pure-filesystem tree/ignore/Git-metadata digest so newly created files or ignore changes between commit and alignment always trigger a live scan without spawning extra `git` subprocesses.
  - Hardened `scopechange.Rollback` (refusing rollback after `result-applied.json`, idempotent retry reuse of `result-rolled_back.json`, separate rolled-back archive path, and publish-order prefix checks in `inspectIntent`), `migrationapply` reversal (`ledger_enabled=false` completion and archived terminal status without false conflicts), `onboarding.Abort` (moving aborted session artifact directories and binding post-rollback abort to the active session's transaction ID), cross-locale `.aoci/.gitignore` acceptance in Bootstrap/Migration `Prepare`, and `databasebootstrap.AutoBootstrap` (checking `Pending` before skipping an existing Database Volume).
  - Hardened `min_aoci_version` forward-compatibility guards: `checkGenerationGuardBeforeConfigWrite` now extracts `min_aoci_version` directly from raw JSON without decoding known fields and fails closed on non-ENOENT read/decode errors; `parseReleaseMatch` rejects `rc == math.MaxInt`; `aoci cognition onboard preview` is classified as mutating; `verify` and `check` skip `.aoci/verify_history`, Ledger, and fingerprint-cache writes when `generation_notice` is active.
- Hardened core governance, MCP delivery/approval protocols, and host integrations:
  - Unified `parseDatabaseVolume` to accept canonical percent-escaped and digit-leading schema/table segments (`isCanonicalDatabaseSegment`), matching `IsCanonicalDatabaseRef` and `dbevidence`.
  - Gated `DatabaseStructuralFRASRefs` budget violations on `enforce` mode so `v2 observe` stays aligned with `verify`/`check`; set `ManagedScope.Aligned=false` when `managed == nil`; tightened `CodeReadyForDatabaseBootstrap()` (`RecoveryPending`, blocked `CodeDriftStatus`, `root_locale_mismatch`, `cognition_budget_exceeded`); excluded informational findings from `AffectedDomains` and `BlockingRemediation` fallback; emitted blocking `cognition_budget_policy_invalid` regardless of budget mode; cloned `Rules`/`Exceptions` in `managedscope.Normalize`; saved fingerprint cache in `managedscope.SnapshotReusing` only on full walk success; fixed `ApplyStrictPolicyJSON` v1 version normalization and `ValidateProjected` entry matching.
  - Recomputed `framed`/`estimatedTokens`/`governanceKey` on L5 delta retention fallback; allowed zero-entry header-only deltas to pass attestation cleanly; upgraded MCP `2026-07-28` `human_approval` `RequestState` to single-use, TTL-bounded, session- and repository-bound HMAC tokens consumed atomically on first reply.
  - Made `EnsureAgentsBlockWithBackup` fail closed on unpaired/inverted markers and preserve CRLF blocks idempotently; made `InstallClaudeHook` skip rewriting unchanged executable scripts and write atomically with mode `0755`; added multiline TOML string tracking (`"""`/`'''`) in Codex config inspection; required non-empty `command` in `mcpServersFileHasAOCI`; wired `Pi MCP` into `aoci doctor` and `aoci ui`; made `capability.detectLayout` respect `config.IndexPath`.
- Polished `aoci ui`, CLI/Ledger edge cases, release verification, and CI gates:
  - Supported Database-only repositories in `measureCoverage`, guarded zero-file/tiny-source ratios and error-snapshot KPIs, fixed rapid double-click copy button label locking, reset stale state when switching away from an exited discovered repo, kept **Copy full index** resilient to background refreshes, added a 2s `/proc` discovery cache, canonicalized discovered roots, pruned idle `repoCache` slots, serialized concurrent `aoci ui --detach` with a cross-process lock, and ensured `buildSnapshotWithStats` and `Serve` disable fingerprint-cache writes via idempotent `sync.Once` restore closures.
  - Added symlink/regular-file guards to `ledger.Recent`, trimmed `--object` and checked `--source` conflicts in `database evidence bundle`, fixed `BatchEditor.ReplaceForPath` when replacing with a non-Entry line, added cross-platform exchange-artifact refusal on Darwin/other platforms, and added `EnsureLedgerForRecovery` fallback in `remove` and `root_overview`.
  - Added stdlib ECDSA/RSA/Ed25519 leaf-signature verification and Fulcio OID v2 (`.1.8`) issuer support to `scripts/release/manifest/signed_bundle.go`; expanded `.github/workflows/full-confidence.yml` `push.paths` to cover `cmd/**`, `engine/**`, `internal/**`, `textassets/**`, and `scripts/**` with a safety contract test; added 8 previously ungated core packages to `scripts/coverage-floors.txt`.
- Hardened the vendored `openGauss-connector-go-pq` v1.0.8 patch set:
  - Validated backend column format codes in `parsePortalRowDescribe`, replaced `encode.go`'s `panic("not reached")` with `errorf`, and converted non-`error` panics in `conn.errRecover` into driver errors; closed `*url.Error`, `sslpassword`, and unterminated-quote password redaction bypasses; armed `watchCancel(ctx)` before `cn.begin(mode)` in `BeginTx` and cleared `cn.txnFinish` in `closeTxn`.

## v0.2.3

- Upgraded the read-only local status page (`aoci ui`) for accurate showcase metrics and faster refreshes:
  - Added language-aware BPE token approximation (`ASCII ÷ 4 + non-ASCII × 1.1`) alongside the preserved AOCI governance budget estimate (`UTF-8 ÷ 3`) and split pure Code-to-Code **Token compression ratio** (primary) and **Line compression ratio** (secondary, plus average source lines per Entry) so cross-language indexes and enabled Database Volumes no longer distort code compression figures.
  - Added full formal-asset line and byte totals (`Root + Meta + Code + Database`), `observe` file count context, per-repository read-only in-memory `sourceStats` caching (avoiding full source re-reads on unchanged files during periodic refreshes), and dynamic discovery of newly started `aoci mcp` repositories when `Discover` is enabled.
  - Redesigned the page around four KPI cards, light/dark/auto theme switching, a prominent **Copy full index** button (copying the complete Overview body from any tab), line wrapping, debounced search, `Managed Scope` and `C9–C1` S-coverage bars, and always-expanded **Recommended input** cards including a one-click bilingual prompt to upgrade AOCI CLI and MCP to the latest official release.
- Improved database evidence CLI usability and PostgreSQL verify diagnostics:
  - `aoci database evidence bundle --object database://<source>/<namespace>/<table>` now infers `--source` automatically from a canonical `database://` reference when `--source` is omitted while preserving `database_source_required` for non-canonical inputs.
  - Clarified PostgreSQL `database verify` guidance in both `en-US` and `zh-CN` to retry the drop when a failed `DROP INDEX CONCURRENTLY` leaves an invalid index behind (#275).

## v0.2.2

- Hardened symlink, path, and shell boundaries across host integration,
  initialization, runtime assets, cognition loading, E-scale line counting, and
  Windows command quoting:
  - `aoci init` and host installers now reject symlinked or non-regular
    `AGENTS.md`, `.gitignore`, `.codex/config.toml`, Antigravity workspace
    plugin targets, and other host targets before reading or writing; malformed
    or `null`-typed `mcpServers`/`hooks` JSON and non-ENOENT read errors fail
    closed instead of panicking or silently overwriting.
  - `.aoci/` runtime directories and files (`ledger.jsonl`, `verify-history.jsonl`,
    `curation.json`, `config.json`, `baseline.json`, and index lock creation)
    are verified inside the repository root without following symlinks; curation
    backups are written mode `0600`; per-user atomic CAS lock directories verify
    ownership and fall back to the user cache directory when squatted.
  - Formal cognition loading, E-scale source line counting, and `ui` coverage
    counting open files through component-level no-follow regular-file checks
    (`OpenRegularFileInRoot` / `CountFileLinesInRoot`), refusing FIFOs, device
    nodes, and out-of-repository symlinks; `parseCodeVolume` rejects unsafe code
    object paths and `ParseProjectedRoot` validates the line-1 layout marker.
  - Windows shell quoting in volume governance and `aoci doctor` now uses
    PowerShell single-quoted verbatim escaping covering all single-quote
    codepoints; `hostInteractionCommand` rejects control characters (`\r`, `\n`,
    `\x00`), and POSIX literal backslashes are preserved in Guide paths.
- Hardened concurrency, lock-reclaim, batch editing, snapshot reuse, and
  read-only side-effect boundaries:
  - Stale index-lock reclamation in `internal/fs/lock.go` now serializes through
    an exclusive `.reclaim` coordinator gate to close the cross-process reclaim
    TOCTOU race.
  - `index.BatchEditor` now re-resolves relative paths and rebuilds lookup maps
    after empty-section pruning, rolls back in-memory state on failed mutating
    operations, and keeps duplicate `#`-named and new-section inserts synchronized.
  - Post-Apply alignment snapshot reuse now verifies every business source file
    in the committed snapshot against disk (regular file, unchanged digest/size)
    without running Git, forcing a fresh live scan if any concurrent external
    source edit occurred between commit and alignment.
  - `baseline.FingerprintCache` write suppression is now atomic and re-entrant,
    and read-only `engine.Repository.Governance()` and `aoci status` keep cache
    writes disabled.
- Fixed transaction recovery deadlocks, cross-surface recovery, and protocol
  state-machine edge cases:
  - Archived Entries batch recovery receipts under `history/` are now bound only
    for idempotent postimage replay and never mistaken for active in-flight
    recovery after a revert.
  - `databasebootstrap` and `bootstrapapply`/`migrationapply` rollbacks are now
    idempotent when rollback artifacts already exist, and `Resume` refuses to
    republish over a recorded rollback.
  - `aoci config set locale` no longer treats no-op participants as publish-order
    violations when repairing `root_locale_mismatch`.
  - Cross-surface recovery ledger matching (`EnsureLedgerForRecovery`) handles
    `agent` vs `human` source differences without wedging recovery; failed
    zero-write `onboarding.Apply` restores session state so `Abort` succeeds.
  - `aoci_rules` and Maintain authoring contracts now honor the repository's
    live configured `cfg.Locale` rather than stale startup process locale;
    v2 `entry_field_budget_exceeded` findings are deduplicated when already
    covered by a structural `fras_*_too_long` finding; `aoci init --agent
    antigravity` prints `--agent antigravity --json` for the Guide command.
  - Fixed mixed zero-write Code + Database parallel sibling guard refresh,
    `scope=database` Maintain inclusion of v2 `database://` budget violations,
    Overview capacity-tracking eviction of active delivery chains, delta
    delivery fallback when retention fails, `.git` gitfile target verification,
    SQLite path traversal/UNC/symlink checks, canonical database ref encoding
    for escaped segments, the 1 MiB single-table Evidence ceiling, Legacy
    `curation_exclude` matching, `scope rule` pattern-kind normalization,
    release manifest dirty/downgrade guards, UTF-8 BOM handling in `DetectLocale`
    and `RelocateSectionRoots`, `foo[bar]:baz.go` / bare-`\r` entry validation,
    multi-digit `S10:` quota parsing, `config.local.json` `index_path`
    protection, and `internal/ui` registry/cmdline bounds.
- Hardened the carried `openGauss-connector-go-pq` v1.0.8 patch: `errRecover`
  converts `runtime.Error` panics into driver errors, password redaction covers
  query strings / `opengauss://` URLs / spaced `=`, failed cancellation applies
  a grace deadline even without a context deadline, and `recvMessage` reads
  incrementally instead of pre-allocating up to 1 GiB. Updated canonical patch
  and provenance hashes.
- Added Antigravity to the host integration tables and examples in `README.md`
  and `README.zh-CN.md`.

## v0.2.1

- Added first-class Antigravity host integration (`aoci init --agent antigravity`):
  writes a workspace plugin under `.agents/plugins/aoci/{plugin.json,mcp_config.json}`
  with short plugin/server names (`aoci`/`aoci`) respecting Antigravity's 64-char
  qualified MCP tool-name limit, guards against symlinked targets, keeps the
  plugin files out of Git and Managed Scope before the first scan, sets
  `overview_delivery.chunk_tokens=12000` on new configurations, and wires
  detection, `aoci doctor` binary-binding checks, and the local status page.
- Added additive Overview chunk-receipt ergonomics without changing formal body
  bytes or `overview-chunk-receipt/v1`: the final Chunk (`completed=true`) now
  repeats `body_sha256`, `body_utf8_bytes`, `entry_count`, and
  `estimated_tokens` alongside the Challenge metadata so Hosts need not scroll
  back to Chunk 1 before confirming and attesting, and full-delivery Chunks now
  carry optional bounded `section_ordinals` (`section`, `first_ordinal`,
  `last_ordinal`, up to 64 sections per Chunk, omitted on deltas) derived from
  the exact formal Entry sequence.
- Added a single-parse `index.BatchEditor` for Code batch planning, parallel
  sibling reprojection, and parallel replay (`codebatch.Replay`), replacing
  per-entry full-document re-parses and re-joins with one parse and one
  assembly per batch (byte-for-byte identical output). On a 24,000-entry Code
  Volume with 47 edits this cuts batch editing from ~4.3 s / 2.45 GB allocated
  to ~61 ms / 36 MB (~70x faster; Refs #224).
- Reduced `aoci_update_entry` to a single locked inventory pass across create,
  update, mixed create+update, and Baseline-only Code batches (including
  parallel siblings and final aligned batches carrying `terminal_proof`):
  pre-lock inventory is now deferred to the locked prewrite check for update
  batches as well, post-baseline verification no longer repeats the inventory
  scan on Baseline-only reconciliations, and post-write alignment and
  `terminal_proof` reuse the locked commit's validated managed state whenever
  Root, Meta, Volume, Baseline, configuration, and Curation digests remain
  unchanged under the alignment lock (falling back to a fresh scan on any
  concurrent change). On a 50-child-repository container this cuts Git
  subprocess starts per aligned update batch by 75% (from four inventory passes
  to one; Refs #224).
- Safe Inventory and the Git ignore probe no longer follow symbolic-link (or
  unsafe platform-object) `.git` entries into external directories: root
  repositories, non-Git container children, and recursed submodules now require
  `.git` to be a real directory or a regular gitfile (preserving `git worktree`
  and `git submodule` support) and fail closed with
  `safe_inventory_git_boundary_unavailable` without invoking Git.
- Untracked files written into policy-excluded directories (even when not
  ignored by Git) between a Scope Change preview and `Apply` no longer
  invalidate the approved replay envelope with `managed_scope_replay_mismatch`.
- `aoci doctor` now reports stray or reversed `<!-- aoci:end -->` markers in
  `AGENTS.md` using the same pairing rule as `aoci init`, and the expanded
  child-repository `.git` identity check primes `os.SameFile` before running
  Git queries so directory-form `.git` replacements on Windows are caught.
- Clarified the spilled-output guidance in `aoci_rules`, `aoci_overview`,
  `AGENTS.md`, and `docs/overview-delivery.md` so it states that only the final
  Chunk carries the body-end marker and that `next_cursor` is submitted as
  `cursor`.
- With `recurse_submodules` on, an issued Code batch no longer publishes files
  from a submodule that lost its `.git` while its sources stayed on disk.
  Before writing, the batch checks that every target still holds the Index
  role, using the assessment it already runs, so no extra inventory scan is
  added; otherwise it stops with zero writes and asks for a fresh
  `aoci_maintain`.
- With `recurse_submodules` on, a single-Entry update that does not come from
  an issued batch (`aoci_update_entry` with `path`, `new_entry`, and
  `source_sha256`, or `aoci update-entry`) no longer writes a file whose
  submodule lost its `.git`. It now makes the same check under the write lock
  as an issued batch and stops with zero writes, asking for a fresh
  `aoci_maintain`; an update that would only move the Baseline is refused
  before the Baseline is touched. The inventory also checks, before it
  returns, that each child repository's `.git` is still the same file it
  expanded, so a `.git` that disappears or is swapped for another during the
  scan stops the write instead of being trusted.
- A Code batch that only creates new Entries (including create-only parallel
  sibling batches) no longer walks every child repository before taking the
  write lock; the inventory is deferred to the locked check that runs before
  anything is written. On a container of 50 child repositories this removed about a third
  of the git processes a write started (#263, thanks @dayebishouji). Updates,
  removals, mixed batches, previews, and recovery keep the earlier check.
- Two sessions that submitted the same parallel sibling batch at once with
  different Entry text no longer overwrite each other. The second used to
  replace the first one's Entries and then stop, leaving a recovery intent
  behind. Each sibling now checks under the write lock whether it was already
  applied: different text is refused with zero writes and a hint to run
  `aoci_maintain` again, and an identical resubmission returns without
  writing. Crash recovery of a sibling is stricter too: it records the batch
  as applied only after replaying the plan proves it, refuses to finish over a
  damaged applied record, and still closes when the plan was replaced, so the
  remaining siblings can be replanned.
- New repositories get one length table for Entry fields, chosen by the
  Entry's C level and counted in both characters and UTF-8 bytes: `F` C9-8
  160/320, C7-5 120/240, C4-1 80/160; `R` C9 360/542, C8 360/422, C7-5
  272/272, C4-1 152/152; `S` C9-8 600/1200, C7-4 200/400, C3-1 50/100; `A`
  stays at 400 characters and 6 items. It is stored as
  `cognition-budget-policy/v2` in `.aoci/config.json`, the starter Meta no
  longer carries an `#S quota:` line, and the authoring contract shows the
  table. Existing repositories keep their saved policy and identity, so
  upgrading asks for no Scope Change. A repository created with v2 needs this
  version or newer on every machine that works on it. Moving an existing
  repository to v2 while some Entries are too long: `scope activate` suggests
  switching to `observe`, shortening them with `cognition_optimization`, then
  turning `enforce` back on.
- An Entry longer than its repository's limits (in an existing repository,
  `F` over 160 characters, `R` over 360, or `S` over the Meta quota) no longer
  stops the whole index from loading. `verify` and `check` now report it as
  `fras_f_too_long`, `fras_r_too_long`, or `fras_s_too_long` and fail with
  exit code 1 instead of 3, and `aoci_maintain` hands out that Entry for
  rewriting instead of answering `index_invalid`; this works for Database
  Entries too, including `aoci_maintain` with `scope=database`. Repositories
  without such Entries behave exactly as in 0.2.0. Bootstrap and migration
  plans are checked against the same limits.
- SQLite now collects a table whose name only looks like the reserved
  `sqlite_` prefix, such as `SQLİTE_orders` with a dotted capital I. SQLite
  reserves the prefix in ASCII letters only, but AOCI compared it with Unicode
  lowercasing and dropped the table from the snapshot (#265, thanks
  @dayebishouji). The first capture after the upgrade adds that table as drift.
- SQLite index names keep their catalog spelling, including leading and
  trailing spaces. AOCI used to trim them, so `"ix "` was saved as `ix`, and a
  table with both `"ix"` and `"ix "` could not be captured at all (#267,
  thanks @dayebishouji). Saved Evidence still loads with the same digest; a
  fresh capture of an affected index reports drift once.
- PostgreSQL keeps CRLF inside the literals of index predicates, index
  expressions, partition keys, partition bounds, and generated column
  expressions, as it already did for column defaults and CHECK constraints;
  openGauss does the same for index predicates and generated column
  expressions (#262, #264, thanks @dayebishouji). Saved Evidence still loads with the same digest; the first
  capture of an affected object reports drift once.
- MySQL keeps internal CRLF bytes in generated column expressions, CHECK
  clauses, index expressions, partition expressions, and partition
  descriptions, as it already did for `COLUMN_DEFAULT`. Saved Evidence still
  loads with the same digest; the first capture of an affected object reports
  drift once, and a 0.2.0 binary rejects newly saved Evidence carrying newly
  preserved CRLF in those fields.
- PostgreSQL Evidence no longer depends on the reader's session settings for
  time zone, date style, and interval style. Every capture now runs with
  `TimeZone` `UTC`, `DateStyle` `ISO, MDY`, and `IntervalStyle` `postgres`,
  so two readers with different role settings save the same bytes for
  temporal defaults (#266, thanks @dayebishouji). If an earlier snapshot was
  taken under other settings, the first capture reports drift once.
- PostgreSQL Evidence also pins `bytea_output` (`hex`), `extra_float_digits`
  (`1`), `standard_conforming_strings` (`on`), `quote_all_identifiers`
  (`off`), and `lc_monetary` (`C`) locally for the read-only catalog
  transaction, and openGauss pins the same nine settings (with
  `extra_float_digits` at openGauss's default `0`) in both A and PG
  compatibility modes (Refs #271). Two readers with different role or database
  defaults now save the same bytes for binary, floating-point, escaped-string,
  monetary, and identifier-heavy catalog expressions; if an earlier snapshot
  was captured under other settings, the first capture reports drift once.
- PostgreSQL index Evidence records two settings it used to miss, so changing
  either one now shows up as index drift: `nulls_not_distinct: true` for a
  unique index or constraint declared `NULLS NOT DISTINCT` (PostgreSQL 15 and
  later, #268), and `nulls_first` on an index key whose NULL order differs
  from the default for its direction (#269, thanks @dayebishouji for both).
  Both fields are optional and omitted in the default case, so Evidence without
  them keeps its digest; Evidence v1 keeps its version.
- PostgreSQL `database snapshot` and `database verify` now stop when an index
  on a selected table is invalid, not yet ready, or being dropped, instead of
  saving it as if it were a working index. This happens while a concurrent
  `CREATE`, `REINDEX`, or `DROP INDEX` is running, after one of them fails, or
  while a partitioned index is missing partition attachments. The command
  reports `database_unsupported_catalog_feature`, keeps the saved snapshot and
  baseline unchanged, and the human `database verify` output names the table
  and index and says how to clear it (#270, thanks @dayebishouji).
- A 0.2.0 binary rejects newly saved Evidence that carries SQLite index names
  with leading or trailing spaces (#267), newly preserved CRLF in PostgreSQL,
  openGauss, or MySQL expressions (#262, #264), or PostgreSQL's
  `nulls_not_distinct` and `nulls_first` fields (#268, #269); upgrade every
  machine that reads an affected source before capturing it again. Snapshots
  that only add newly admitted non-ASCII `sqlite_`-like SQLite tables (#265) or
  reflect pinned reader session settings (#266, #271) remain readable by 0.2.0.
- Several conversations sharing one `aoci mcp` process no longer lock each
  other out of Overview. When one conversation declared `context_compaction`
  while another was reading chunks, AOCI blamed the reader as a Host that had
  run out of room, answered every later reload with `capacity_stop`, and never
  cleared the verdict. Now each conversation keeps its own reload state,
  verdict, and cognition receipt: what one conversation does no longer stops,
  clears, or vouches for another, and a closed conversation's state is freed
  without handing its receipt to anyone else. A blamed conversation that keeps
  reading in order past the chunk it was blamed at gets the verdict withdrawn.
  A chain that started before the compaction still cannot confirm or attest
  cognition; reading a fresh ordinary Overview gives a reliable receipt. A Host
  that really runs out of room is still stopped after a bounded number of
  tries. Ordinary `overview` Ledger rows also record `refresh_event_id`.
- An incremental Overview (`delta_since`) now looks only at the calling
  conversation's own cognition receipt. Before, when several conversations
  shared one `aoci mcp` process, one conversation whose cognition was no longer
  reliable could borrow another's reliable receipt and be sent only the changes,
  and a failed attestation in one conversation could push another back to a
  full delivery. A failed full attestation also now marks that conversation's
  delta base unreliable until a full attestation passes again; a passing
  attestation of only part of the index (for example `scope=database`) no
  longer restores it.
- One server tracks reload state for up to 64 conversations at once and never
  drops a live one to make room. A further conversation that declares
  `context_compaction` while all 64 are live gets a conservative stop with the
  new reason `server_capacity_tracking_saturated` instead of
  `host_context_capacity_exceeded`, and its task continues from source the same
  way. Once a slot is free, that conversation's next compaction reload is
  tracked normally, and a complete Overview it proves clears the stop. `aoci_rules`, the `aoci_overview` description, and the Codex
  compaction hook now tell the two reasons apart. The `AGENTS.md` block and the
  Codex compaction prompt that `aoci init` writes into repositories still
  describe the stop only as running out of room; they are left unchanged so
  installed blocks do not drift, and the instruction they give is the same for
  both reasons.

## v0.2.0

AOCI-CODE 0.2.0 promotes `v0.2.0-rc16` to the stable release and sums up the
sixteen candidates since 0.1.x. Cognition Volumes becomes the only layout you
can write, first builds and everyday maintenance take fewer and faster rounds,
SQLite joins the database engines, approvals can run in the host's own dialog,
and the kernel can be imported as a Go library. The release is built with Go
1.26.12 and carries every security fix of the candidates.

### Upgrading from 0.1.x

An upgrade replaces the binary and does not rewrite your index. Finish pending
0.1.x work before you switch, upgrade every machine that works on a repository
together, restart or refresh the MCP server in each host that still runs the
old binary, then run `verify` and `check`.
[Upgrading](https://github.com/aoci-spec/aoci-code/blob/v0.2.0/docs/upgrading.md)
has the full checklist.

- **The Legacy single-file layout is read-only.** If `aoci.txt` has no
  `#AOCI-ROOT-MANIFEST` line, reads keep working and every write stops with
  `legacy_read_only_migrate_required`. Migrate with
  `aoci cognition onboard start --json`. Close a pending `header-*.json`
  receipt with your 0.1.x binary first; 0.2.0 has no command for it, and it
  blocks the migration too.
- **Retired commands.** `ai`, `index build`, `index update`, `index entries`,
  `index header draft|diff|apply`, `index agent plan|stage|header|curation`,
  `doctor --net`, and `baseline scope` are gone; `aoci scope` replaces
  `baseline scope`. Finish a pending `baseline scope` transaction before you
  upgrade.
- **`logs` and `run` are no longer built-in exclusions.** Tracked directories
  with those names become missing entries until you author them, or add them
  to `exclude_dirs` and run `aoci scope activate`.
- **Database sources now count before their Volume exists.** A declared,
  enabled source that 0.1.x left without Evidence now answers
  `evidence_required` until you snapshot and accept it. Collection is stricter
  on every engine, so the first `aoci database verify` after the upgrade may
  report a one-time drift; accept the new snapshot. MySQL tables with
  subpartitions or a `NOT ENFORCED` CHECK constraint are refused, so leave
  them out of the source.
- **Non-Git containers honour each child repository's `.gitignore`.** Files a
  child repository ignores leave the inventory at the next `scan`.
- **Repositories initialized by 0.2.0 need 0.2.0 everywhere.** They persist
  `sensitive_name_rules: "v2"` and may declare SQLite sources; an older binary
  answers `scope_change_required` or refuses the declaration, and an older
  server rejects `aoci_update_entry` batches that omit `source_sha256` and
  `candidate_id`.
- **A stale 0.1.x optimization receipt.** If writes stop with
  `close_pending_recovery` on a leftover `.aoci/transactions/entries-*.json`
  receipt, follow `docs/troubleshooting.md`.

### Highlights

- **Parallel batches and faster governance.** When Code work spans more than
  one batch, as a first build does, Maintain issues up to
  `code_cognition_parallel_batches` sibling batches (default `3`, ceiling
  `4`); a single session falls back to one batch at a time. On a 13,850-file
  tree, Maintain, verify, and the guide run two and a half to three times
  faster than in 0.1.x. Each round carries more candidates within the default 24 KiB
  transport budget, a Code batch is cut before 20,000 source lines (a larger
  file travels alone), and Overview reads the Volumes in one linear pass.
- **Fewer closing round trips.** The final `aoci_update_entry` carries
  `terminal_proof`, so you no longer run `verify`, `check`, and the guide to
  close. Code orphan `removals` and a pending `observe_review` ride inside the
  batch, items may omit `source_sha256` and `candidate_id`, and an aligned
  repository can author its `root_overview` lines.
- **Incremental Overview and safe compaction reloads.** `delta_since` delivers
  only what changed after a passing attestation and probe, guarded deliveries
  are reused across chunks (database repositories included), `v2:` cursors
  shrink to about 55 bytes from about 240, and `delivery_mode=capacity_stop`
  ends compaction reload loops. `aoci_rules` is roughly half its 0.1.x size,
  and `tools/list` is slimmer.
- **Approvals in the host dialog.** `aoci_maintain` with
  `intent=human_approval` shows a Scope Change or onboarding approval in the
  host's dialog: MCP elicitation on earlier protocol revisions, an input
  request on sessionless MCP `2026-07-28`. Terminal prompts take a plain
  `yes` instead of a 64-character phrase.
- **SQLite and smoother database onboarding.** Constrained, explicit SQLite
  file sources join PostgreSQL, MySQL 5.7.6+ (not MariaDB), and constrained
  openGauss 6.0.5 LTS for read-only catalog Evidence, in pure Go. Under
  `automation.mode=auto`, Maintain creates the Database Volume once Code is
  aligned. `aoci database source access --json` returns a
  `connection_string_example` when the credential variable is unset, and the
  closing rules tell an assistant to run `aoci database verify` and to stop,
  not claim alignment, when it cannot.
- **More hosts, layouts, and locales.** `init --agent pi`, a Locale switch on
  Volumes repositories that rewrites no Entry, checkout-neutral
  `/<repository>` section roots (`aoci index relocate` converts older
  indexes), child repositories inside non-Git containers, optional
  `recurse_submodules`, and thirteen more starter `observe` rules for newly
  initialized repositories (existing ones keep theirs).
- **Clearer diagnostics and crash safety.** `verify` and `check` list drift by
  path with the next command, and `status` adds a governance line; `doctor`
  checks host binary bindings and `AGENTS.md` drift; leftovers of an
  interrupted atomic write are settled and never indexed; `.aoci/config.json`
  keeps keys it does not know and enforces `min_aoci_version`.
- **An importable engine.** `github.com/aoci-spec/aoci-code/engine` loads a
  repository, frames the Overview, reports governance, and hosts the nine
  tools in process or over stdio (`examples/engine-embed`).

### Known limitations

- Windows ReFS, Dev Drive included, refuses the atomic exchange; governed
  writes stop with `atomic_exchange_unsupported_filesystem[ReFS]` and write
  nothing. Keep repositories on NTFS.
- MongoDB sources can be declared but not collected
  (`database_engine_not_implemented`).
- A non-Git root still prints a `git -C` restore hint for an unreadable formal
  asset; restore it from your own copy.
- Without `cognition-state/v2`, `check_only` can report
  `refresh_ready_for_overview` while unaligned. An MCP restart can re-register
  a consumed compaction event, and two hosts on one server share one pending
  reload.
- If an optimization batch is interrupted by an Observe review and you reopen
  the pass instead of retrying the batch, the checkpoint loses that batch's
  `replaced` count.
- CLI writes check `min_aoci_version` before taking the lock; a custom
  `.aoci/.gitignore` without `backups/` lets `git add` stage `AGENTS.md`
  backups; write-path and inventory scaling from #224 follows after 0.2.0.

## v0.2.0-rc16

The sixteenth 0.2.0 candidate fixes a misleading hint reported in #257 and
moves to Go 1.26.12 for three new standard-library advisories.

- During a `cognition_optimization` pass, if a file outside the batch changed
  before the batch was written, `aoci_update_entry` used to answer
  `retry_same_cognition_optimization_batch`. Retrying only produced the same
  stop, so an assistant could loop on it. The batch's writes are already
  committed at that point, so the answer is now
  `call_no_argument_aoci_maintain_for_current_machine_batch`: run no-argument
  `aoci_maintain`, apply what it issues, then continue the pass with
  `intent=cognition_optimization`. Lock timeouts, Observe review stops, and
  other failures where retrying the same batch is correct keep their old
  answer.
- `docs/troubleshooting.md` explains how to clear an optimization receipt that
  0.1.x left in `.aoci/transactions/`, which makes every governance write stop
  with `close_pending_recovery` after the upgrade. It covers only the two cases
  that were tested: resubmitting the original batch, and moving aside a
  receipt that a later archived write proves superseded. In any other state,
  leave the files alone and open an issue.
- Built with Go 1.26.12, which fixes three `net/http` advisories that
  govulncheck reports as reachable: GO-2026-7052, GO-2026-7051, and
  GO-2026-7049. AOCI's only HTTP client checks its own loopback status page.

## v0.2.0-rc15

The fifteenth 0.2.0 candidate takes three fixes that real-host tests of rc14
on Claude Code and Google Antigravity turned up.

- When `aoci database verify` cannot run because the credential environment
  variable is missing, the assistant is now told to stop and tell the user
  that the database part has not been checked, and not to report the task as
  aligned. Before, a careful assistant would skip the database step and the
  final proof (which only compares against the last accepted Evidence) still
  read aligned, so a changed schema went unnoticed. Credentials are still
  provided only by the user, in the host environment; the READMEs now say to
  set the variable before starting the coding assistant.
- `aoci update-entry` on the command line now refuses a `database://` object
  straight away and says that Database Entries are written through
  `aoci_update_entry`, instead of treating it as a file path and failing with
  a misleading dictionary error.
- Every hint that suggests `aoci index agent guide` now includes the required
  `--agent <host>`, so a copied command no longer fails.

## v0.2.0-rc14

The fourteenth 0.2.0 candidate makes Overview continuation cursors short
enough for a model to copy back reliably (#237), and takes the two wording
gaps a real-host day-2 test of rc13 turned up. It also carries one more
openGauss Database Evidence fix from a contributor.

- Overview continuation cursors for a retained Volumes delivery are now short
  opaque tokens of about 55 bytes (`v2:<delivery id>:<ordinal>:<MAC>`, down
  from about 240), so a model copying `next_cursor` back has far less to get
  wrong (#237). The server restores the scope, Chunk budget and prior Chunk
  digest from the delivery it retained, and checks the chain exactly as
  before. The older seven-part `v2:` tokens, any mis-cased or mis-copied
  token, and a malformed live cursor are answered `overview_cursor_invalid`
  before any governance work, instead of being run through the live path and
  reported as `overview_snapshot_changed`.
- Clarify closing guidance in `aoci_rules` and the `AGENTS.md` template so they
  say to wait until the task's final stable state before calling `aoci_maintain`
  to start closing (rather than maintaining file by file), then follow the
  returned next steps until aligned and stop once aligned—avoiding the
  contradiction where a single-call phrasing clashed with multi-batch closing
  or database orphan removal. Both READMEs also note that
  `aoci database source access --source <id> --json` returns
  `connection_string_example` for the engine when the credential environment
  variable is unset, so binary-release users do not need separate repository
  docs to see the DSN format.
- openGauss CHECK expressions now keep the bytes inside the catalog
  expression, as PostgreSQL ones already do, so a CRLF/LF-only change
  registers as drift and a literal containing `\r\r\n` no longer makes the
  snapshot fail to save (#256, thanks @dayebishouji). Saved Evidence still
  loads with the same digest; the first corrected capture can show the table
  as changed once, and an older binary rejects the whole saved Snapshot of a
  source whose new Evidence keeps such a CRLF.

## v0.2.0-rc13

The thirteenth 0.2.0 candidate carries the defect fixes found while rc12 was
under observation: four Database Evidence fixes from contributors, the
remaining 0.1.x remove-receipt case from #255, and the one defect a real-host
day-2 test of rc12 turned up. It also takes the wording that test showed
was steering models wrong, so a database-backed project is not told it is
done before its schema has been checked.

- PostgreSQL column defaults keep the bytes inside the catalog expression
  instead of folding CRLF to LF, so changing a text default between CRLF and LF
  now registers as drift (#250, thanks @dayebishouji). Saved Evidence still
  loads with the same digest; the first corrected capture can show the column
  as changed once. An older binary rejects newly captured Evidence whose
  default keeps a CRLF, so update every host that reads the source.
- The SQLite collector no longer refuses a table with an ordinary column named
  `conflict`; only `ON` followed by `CONFLICT`, with whitespace or comments
  between them, is treated as the unsupported clause (#251, thanks
  @dayebishouji). Evidence for previously supported schemas is unchanged.
- openGauss column defaults (#252) and PostgreSQL CHECK expressions (#253)
  get the same treatment as PostgreSQL defaults: the bytes inside the catalog
  expression are kept, so a CRLF/LF-only change registers as drift, and a
  literal containing `\r\r\n` no longer makes the snapshot fail to save (thanks
  @dayebishouji). Saved Evidence still loads with the same digest; the first
  corrected capture can show the table as changed once. An older binary rejects
  the whole saved Snapshot of a source whose new Evidence keeps such a CRLF, so
  update every host that reads the source. openGauss CHECK expressions still
  fold CRLF.
- A remove receipt that 0.1.x left behind after removing the same object twice
  (#255) now closes with one `aoci_remove_entry` for that object, also when the
  index bytes before both removals were identical and when an earlier 0.2.0
  candidate already retried it once. The Ledger identity is reused only when
  the receipt's own terminal event is the first one recorded under it, judged
  exactly as the Ledger write judges it; otherwise the removal gets its own id.
- When a database source holds an orphan table Entry, or a disabled source
  still holds Entries, next to missing or stale tables, the Database cognition
  `next_action` (in `governance.database_cognition` and an explicit
  `scope=database` Maintain) now says to review those findings, matching the
  stop Maintain reports, instead of telling the host to call Maintain again.
  Found by a real-host test of rc12.
- Wording from the rc12 real-host test, before 0.2.0 final. With a database
  source configured, the final Apply no longer reads as if nothing is left:
  it says alignment covers the accepted Evidence only and gives the read-only
  `aoci database verify --source <id>` check, then snapshot, accept, and
  Maintain on drift; the AGENTS template and database docs say the same. The
  aligned replies no longer claim `cognition_state=uncertain` only means the
  index was not read. A Maintain stopped on a `database://` orphan names
  `aoci_remove_entry`. The README flowchart no longer says a person accepts
  the Evidence hash. A Host that saves a call's complete output to a file
  while folding it inline has not truncated it: reading that file to the end
  counts as received.

## v0.2.0-rc12

The twelfth 0.2.0 candidate takes the one read-path fix from the large-index
investigation (#224) into 0.2.0 final; the write-path and inventory work from
that investigation follows in the first release after final.

- Whole-Index Overview locates every Entry line from one linear pass over each
  volume instead of rescanning from the start of the volume for each Entry, so
  `aoci_overview` (including `check_only`) on an index with tens of thousands
  of Entries no longer spends time quadratic in the Entry count. Delivered
  bytes, chunk boundaries, cursors, Challenge ordinals and digests, and error
  codes are unchanged.

## v0.2.0-rc11

The eleventh 0.2.0 candidate makes the team configuration forward compatible
before 0.2.0 final (#242): a save keeps keys this binary does not know, and a
repository can name the oldest binary allowed to write it. It also lands
contributor PR #233, so a failed index write reports bounded machine facts
instead of native text and paths, and the parallel-sibling lock fix held out of
rc10, whose Windows-only test failure turned out to be the test comparing two
fixtures that had cut their batches differently.

- Strict JSON readers (`.aoci/curation.json`, receipts, plans, and the team
  configuration) refuse nesting deeper than 10000 levels before scanning, as
  `encoding/json` does, so a deeply nested file is rejected at once instead of
  exhausting memory; duplicate-key checks are unchanged below that depth.
- Forward-compatible team configuration passthrough and repository generation
  guard (`min_aoci_version`, #242): `.aoci/config.json` now preserves
  unrecognized keys verbatim (in deterministic sorted UTF-8 key order after
  known fields) at the top level and inside every nested object-typed
  configuration struct (`ai`, `overview_delivery`, `automation`,
  `locale_migration`, `managed_scope`, `managed_scope.approval_thresholds`,
  `cognition_budget`, `cognition_budget.whole_index`) across `Save`,
  `MarshalBase`, `config set`, and CAS transactions, while leaving existing
  configurations without unknown keys byte-identical. When an explicit known
  edit removes or clears an optional parent object (such as
  `aoci config set automation_mode manual`/`legacy` clearing `automation`, or a
  locale switch clearing `locale_migration`), unknown keys nested inside that
  removed object are deleted with it rather than retaining an empty object.
  Team configuration parsing and saving now strictly reject duplicate keys and
  case-colliding keys at any nesting level, JSON nesting deeper than 10000
  levels, and payloads exceeding 4 MiB (on both read and write, with zero
  writes on refusal), and detect the `locale` key case-insensitively to match
  struct decoding. Optional team-owned `min_aoci_version` (never written by
  0.2.0, excluded from all identities; behavior is unchanged when absent) stops
  every mutating and transaction-recovery CLI command and write-capable MCP
  tool with `repository_generation_unsupported` and zero writes when the
  running binary (including `git describe` development builds compared by base
  tag, or unparseable version strings) does not satisfy the required release or
  when the value is malformed. Read-only entry points (`aoci_overview`,
  `status`, `verify`, `doctor`, `config get/list`, `scope show`,
  `index header show`) continue to work (skipping legacy `locale`
  materialization when blocked); `status`, `verify`, and `aoci_overview` also
  surface the low-version notice, and `aoci doctor` reports an error-level
  finding with absolute-path upgrade guidance and exits non-zero.
- When a guarded filesystem operation inside `AtomicWriteCAS` fails (resolving
  the target, taking the CAS lock, settling recovery, reading the target,
  writing the intent, staging the swap, or the exchange itself), prewrite
  `aoci_update_entry` batch writes and `aoci_remove_entry` index writes now
  report bounded machine facts (`operation`, enumerated `reason`, `os_error`,
  and a validated unsupported filesystem name) instead of raw native error
  text or local paths. In `zh-CN` this intentionally drops the previously
  visible native Chinese error text and paths. A preimage CAS conflict (another
  writer changed the index first) is not one of these operations and keeps its
  existing message (Refs #224; thanks to `@enqiang` for PR #233).
- Parallel sibling batches of one logical plan serialize on the index lock
  (L4). A sibling whose pre-lock check found the plan or Volume preimage
  stale, because another sibling of the same plan had written its Volume but
  not yet its applied record, used to stop with
  `code_candidate_volume_preimage_stale` without taking the lock. It now
  re-plans and commits under the same lock hold, proving the latest state by
  replay; a genuine external change still fails closed with the same answer.
  Single, optimization and database batches, and previews, are unchanged.
  (Held out of rc10 after a Windows-only test mismatch, since traced to the
  test comparing two fixtures whose batches were cut differently.)

## v0.2.0-rc10

The tenth 0.2.0 candidate answers nine upstream reports from a production
repository running rc4 (#235 to #243). Every fix here was reproduced on rc9
first. The largest is crash recovery: a write killed mid-exchange could leave
AOCI's own staging files in the repository, where the next Maintain read them
as sources; recovery now settles them and the inventory never lists them. The
Overview no longer turns a rejected continuation cursor into a lasting
capacity stop, concurrent write conflicts tell the caller to call Maintain
again instead of resubmitting, unevaluated Code drift is marked as such, and
`aoci doctor` checks the host binary binding and the AGENTS.md block.

- A compaction reload whose Host session had a continuation request without a
  new refresh declaration (non-empty `cursor`, not `check_only`,
  `refresh_reasons` absent) rejected by the server for a cursor or snapshot
  fault (`overview_cursor_chain_mismatch`, `overview_cursor_invalid`,
  `overview_snapshot_changed`, `overview_session_unavailable_restart_required`,
  `overview_cursor_out_of_order`, or `overview_chunk_tokens_changed`) while
  that attempt was open — with no subsequent chunk of that attempt served
  afterward — is now exempt from setting or strengthening the Host capacity
  verdict at most once per Host session between proven full-scope completions
  (#236). Serving a subsequent chunk of the open attempt clears its fault mark
  so a later interruption is treated as a capacity signal. The first damaged
  interruption records `overview_delivery_interrupted` with the rejection
  reason instead of `host_context_capacity_exceeded`, marks that Host
  session's in-memory exemption spent, and lets the new reload deliver
  normally; until reset by a proven complete full-scope delivery (Host
  confirmation or passing attestation on the open attempt, or a confirmed
  complete full-scope delivery without an open attempt) at least as large as
  any active capacity verdict, any later interrupted reload for that Host
  session sets or strengthens the capacity verdict regardless of continuation
  faults (recording `result=host_context_capacity_exceeded` with the rejection
  reason in `fallback_reason`), so a Host session exempts at most one damaged
  reload between proven full-scope completions before reaching `capacity_stop`.
  Failed or partial attestations without Host confirmation close an open
  attempt without resetting the exemption, confirmed smaller scopes never reset
  it, requests from another Host session never mark an attempt, and one Host
  session's spent exemption does not affect another.
- Overview Ledger diagnostics now record `overview_continuation_rejected`
  (`fail_code`, `index_sha256`, and when the delivery is identified
  `delivery_chain_id`, `chunk_index` as the number of chunks already served
  for that delivery, `chunk_count`, and a path-free `fallback_reason` change
  category for `overview_snapshot_changed`; when the delivery cannot be
  identified, at least `fail_code` and the current `index_sha256`, with
  live-path snapshot rejections also carrying the change category in
  `fallback_reason` — never cursor bytes, file paths, or bodies) when a
  continuation request is rejected, and `overview_capacity_stop` now starts its
  `result` with `capacity_stop` followed by the triggering
  `failed_estimated_tokens` threshold and interruption counts (previously the
  bare `capacity_stop` token) without bumping Ledger schema v9 (#235).
- Single-response non-empty incremental Overview deliveries
  (`delivery_mode=delta`) now report `full_text_included: false` to match
  empty delta responses, since only changed and added objects are sent (#243).
- Concurrent write conflicts and index lock timeouts (#241): stale-plan,
  receipt, and preimage conflicts (`code_candidate_plan_stale`,
  `code_candidate_volume_preimage_stale`, `code_candidate_receipt_stale`,
  `database_candidate_volume_stale`, `database_candidate_volume_preimage_stale`,
  `database_candidate_receipt_stale`),
  candidate source changes between Maintain and Update, and normal lock
  timeouts now guide `aoci_update_entry` (including `root_overview`) callers to
  wait briefly and call no-argument `aoci_maintain` rather than resubmitting a
  stale batch, while formal-asset restoration blockers keep
  `restore_formal_assets_from_one_commit` consistent across `next_action` and
  `findings[].safe_repair_action`. When `aoci_maintain` itself times out
  waiting for the index lock, it returns an MCP tool error (`isError=true`)
  prefixed with `[write_conflict]` and `Next step:` guidance. Lock reclaim
  rules and the lock file format are unchanged; lock timeout diagnostics
  distinguish a PID not running in this process's view (exited or in another
  container/PID namespace, with estimated remaining seconds until stale
  reclaim), a PID-reused dead holder, a verified long-held live holder
  (advising termination only when recorded process identity matches), an
  unverified long-held holder (advising `.aoci/lock` inspection), and a
  directory lock that cannot auto-reclaim (returning conservative `.aoci/lock`
  inspection guidance on both MCP and CLI rather than looping). On the CLI,
  `scan` (including `scan --force`) classifies lock timeouts as
  `error_code=index_lock_timeout` (keeping exit code 10); `config set locale`,
  `index relocate`, `update-entry`, `remove-entry`, and `init` keep their
  existing exit codes and `error_code` values, render localized holder
  diagnostics, and advise retrying the CLI command on
  `update-entry`/`remove-entry`; `scope acknowledge` and `scope activate`
  continue to return `managed_scope_lock_failed`.
- `observe_review` actor contract (#239): MCP JSON Schema on `aoci_maintain`
  and `aoci_update_entry` enforces the `AuditActor` format
  (`^[A-Za-z0-9][A-Za-z0-9._@-]{1,127}$`, 2–128 ASCII characters, for example
  `codex-agent`) via `pattern`, `minLength`, and `maxLength`, and tool
  descriptions declare the rule. Leading or trailing whitespace in
  `reviewed_by` (for example `" ab"` or `"ab\n"`) is now rejected at the MCP
  schema boundary before the handler runs. `aoci_rules` is unchanged, and CLI
  `scope acknowledge` and `scope activate` continue accepting flexible human
  `--reviewed-by` names.
- Blocked code-drift reporting (#240): shared governance facts and every
  surface projecting them (`verify`, `check`, `status`, `scope status`,
  `index agent guide`, `aoci_maintain`, and `engine.Repository.Governance`)
  now carry `code_drift_status` (`evaluated`, `not_evaluated_due_to_blocker`,
  or `not_applicable`) and `code_drift_status_reason` (`scope_change_required`,
  `managed_scope_invalid`, or `code_drift_unavailable`, unified across all
  surfaces while `scope status` keeps its finer-grained `stage`), omitting both
  fields when no active Baseline exists, and human
  verify, status, and Guide outputs print an explicit caveat when code drift
  was not evaluated. Pending Observe review (`observed_pending`) does not
  block Code drift evaluation and continues to report
  `code_drift_status=evaluated`.
- Read-only integration drift checks in `aoci doctor` (#242): on Volumes v1
  repositories, `doctor` warns when a configured `aoci`/`aoci.exe` host MCP
  command differs from the running binary (ignoring wrapper commands such as
  `wsl.exe` and never executing configured commands), emits a dedicated warning
  for bare or relative commands that depend on `PATH`, skips symlinked or
  non-regular host configuration files with remediation guidance (without also
  reporting them as unconfigured), checks `AGENTS.md` managed-block drift and
  diagnoses a missing `<!-- aoci:end -->` closing marker (leaving `aoci init`
  non-destructive so bytes outside a complete marker pair are never deleted),
  and flags legacy root-level `AGENTS.md.backup.*` files. `doctor` also checks
  desired Managed Scope policy and cognition budget identities against the
  active Baseline without walking the tree (pointing to the running binary's
  quoted `verify` command and distinguishing budget-only drift from policy
  identity drift), escapes terminal control and Unicode bidirectional control
  characters in human-readable diagnostics while keeping raw quoted paths in
  remediation commands.
- A hard kill (`SIGKILL` or power loss) while `aoci_update_entry` staged a
  governed write could leave `.aoci-tmp-<digits>` files in the repository root
  that `aoci_maintain` and `aoci verify` subsequently reported as missing and
  unbaselined source files. `AtomicWriteCAS` now binds its staging filenames to
  the target (`.aoci-tmp-<12hex>-<digits>`) and recovery removes content-proven
  staging leftovers (empty file, strict target-matching CAS intent JSON, or
  digest matching a pending intent's `new_sha256`) on a best-effort basis via a
  once-per-target per-process sweep on recovery (including delete-only entry in
  `AtomicWriteCAS`) so steady-state writes perform no directory listing. Safe
  Inventory now hard-excludes AOCI's exact lowercase reserved
  atomic staging and CAS exchange filenames at any depth
  (`.aoci-tmp-<digits>[.bak]`, `.aoci-tmp-<12hex>-<digits>[.bak]`,
  `.aoci-create-<digits>`, `<name>.aoci-cas.intent`, `<name>.aoci-cas.swap`,
  `<name>.aoci-cas.swap.capture`, and `<name>.aoci-cas.swap.exchange-backup`,
  leaving `<name>.aoci-cas-conflict.*` visible) without moving existing
  repositories' scope identity. After upgrading, any repository that already
  authored an Entry for one of these reserved names (such as an older binary's
  crash leftover or a tracked file of that exact shape) will surface it once as
  an Orphan for normal batch removal (`remove_orphans_in_update_batch`), which
  also clears its index-role Baseline record. Deleting a managed file, removing
  its Entry, and later recreating the same path with identical bytes now
  surfaces as both `missing` and `unbaselined` until the next Maintain batch
  re-authors it. Resuming a cut `aoci_remove_entry` or `aoci remove-entry` now
  settles pending `AtomicWriteCAS` exchanges on both the target Volume and
  `.aoci/baseline.json` before reading their preimages or postimages, so a
  hard kill mid-exchange no longer leaves orphaned `.aoci-cas.{intent,swap}`
  files behind. Read-only governance surfaces (`aoci verify`, `aoci check`,
  `aoci status`, and `aoci index agent guide`) now report `recovery_pending`
  (`pending_atomic_write`) when an unsettled `.aoci-cas.intent`,
  `.aoci-cas.swap`, `.aoci-cas.swap.capture`, or `.aoci-cas.swap.exchange-backup`
  sits beside a formal asset or `.aoci/baseline.json`;
  ordinary `aoci_maintain` (no arguments, or `scope=code`/`scope=all`) settles
  content-proven receiptless leftovers under the repository index lock—only
  deleting exchange files and never modifying any guarded asset's bytes—while
  explicit `scope=database`, `intent=cognition_optimization`, and `batch_id`
  requests never settle them. Non-receipted write paths (`aoci_update_entry`,
  `aoci_remove_entry`, CLI `remove-entry`, `config set locale`, `index relocate`,
  and fresh transactional applies) likewise use delete-only settlement and
  refuse with `pending_atomic_write` (or earlier contract stop codes on
  `scope activate`, `database baseline accept`, and `root overview`) and zero
  formal writes whenever a leftover cannot be proven safe to delete. On
  receipt-less paths, exchange reads bound intents to `4 KiB` and swaps to
  `max(16 MiB, 4 * target_size + 1 MiB)` (receipted resumes impose no size cap);
  oversize and unprovable or content-changing leftovers stay `blocked` with
  per-file guidance in Guide.

## v0.2.0-rc9

The ninth 0.2.0 candidate follows the rc8 real-host rebuild of RuoYi-Vue-Plus
with its MySQL schema. That run confirmed that auto-mode Maintain builds the
Database Volume on its own once Code is aligned. Two places still pointed at
the manual Bootstrap command, and both are fixed here. The rest of the release
is contributor work: stricter Database Evidence on all three server engines,
submodule recursion for Git superprojects, a section-root fact in the Overview,
and dependency updates.

- Under `automation.mode=auto`, every pointer past the last Code batch now
  names no-argument `aoci_maintain`, which runs the Bootstrap itself. That
  covers the last Code Apply's `next_commands`,
  `terminal_proof.guide_next_action`, the Guide, the status page, and the
  `database.bootstrap.deferred_code` message that `database baseline accept`
  prints while Code is still aligning. Non-auto modes still name
  `database cognition bootstrap`.
- PostgreSQL Evidence refuses a connection whose `current_database()` is not
  the declared database (#225). Catalog fact queries pin `search_path` to
  `pg_catalog`, so the Evidence no longer depends on the reading role's search
  path (#227). An existing PostgreSQL Evidence Baseline may report its tables
  as changed once after the upgrade. Take a new snapshot and accept it.
- MySQL Evidence fails closed on a selected table with a `NOT ENFORCED` CHECK
  constraint instead of recording it as enforced (#228).
- SQLite Evidence keeps the bytes of a quoted default literal, line endings
  included. CRLF is folded only outside quotes (#230).
- `recurse_submodules` (#107): a team-owned switch that reads each
  initialized git submodule below a Git root through its own Git, with the
  hardened command and boundary checks a container child gets (#54). Its
  paths join the superproject's inventory under the gitlink path, its
  `.gitignore` holds, its `.git` stays excluded, and nested submodules are
  read the same way; an uninitialized submodule, or one reached through a
  symbolic link, stays a `git_submodule` boundary. The key enters the rules
  identity only when true, so existing repositories keep their identity and
  enabling it is a governed Scope Change. Discovery runs path-only
  `git ls-files` queries, so no tracked file is read to list it; a nested
  uninitialized gitlink stays a boundary; a submodule below a hard exclusion
  never has its Git started; a submodule whose checkout is missing locally
  (after `git submodule deinit`) keeps its Entries instead of offering them
  as orphans; and a submodule a user `exclude` directory rule removes whole
  is one exclusion line instead of a listing of every file (a workspace with
  25 of 26 submodules deferred: `aoci status` 6.3 s to 0.9 s).
- A complete Volumes Overview with at least one Code directory section reports
  `section_root` in the single response or the first Chunk: `neutral` when
  every Code section heading uses `/<repository>`, `recorded` otherwise. Delta,
  attestation, continuation, and meta-only responses omit it (#219, #168 item
  6).
- Documentation: a Codex MCP setup for a Git workspace with nested
  repositories (#231), how to hand the first Code build's sibling batches to
  subagents (#232), and a troubleshooting example that lowers the Overview
  chunk budget to the 4000 minimum instead of raising it (#221).
- Dependencies: `github.com/go-sql-driver/mysql` 1.10.2 (#216),
  `github.com/ncruces/go-sqlite3` 0.38.0 with its Wasm translation v6.7.35401
  (#218), and `actions/setup-go` 7.1.0 in every workflow (#217). The release
  matrix stays at 26 modules.

Upgrading from rc8 needs no step: no format, receipt, or Baseline shape
changed, and `recurse_submodules` is absent, so the rules identity is
unchanged. Before downgrading to rc8, set `recurse_submodules` back to false
through the governed Scope Change, because rc8 does not read the key. The rc7
known limitations still apply.

## v0.2.0-rc8

The eighth 0.2.0 candidate follows a fourth real-host first build: a Claude
Code session rebuilt RuoYi-Vue-Plus with its MySQL schema on rc7, accepting the
database Evidence before any Code Entry, and finished without the rc6 deadlock.
What it still found confusing is fixed here. Once Code is aligned, auto-mode
Maintain bootstraps the Database Volume itself and hands out the first Database
batch in the same call, so there is no manual command between the last Code
batch and the first table. Evidence that is accepted but waiting on Bootstrap
reads as current, and `database baseline accept` names the real cause of a
failure instead of reporting every one as a snapshot mismatch.

- With Evidence accepted and the Database Volume not yet bootstrapped,
  `database_evidence` now reports `state=cognition_current` and
  `baseline_current=true` instead of `evidence_required` beside
  `accepted_sources=1`. The governance verdict and next action are unchanged.
- A symlinked or otherwise non-regular `.aoci/database-baseline.json` is
  invalid for assessment as it already was for Bootstrap, so governance no
  longer routes to a Bootstrap that then refuses it.
- `aoci database baseline accept` reports an unreadable Evidence Baseline as
  `database_evidence_baseline_invalid` with the restore-or-remove step, and a
  lock or write failure as `database_evidence_write_failed`; only a real
  `--snapshot-sha` mismatch is `database_snapshot_binding_mismatch`.
- Under `automation.mode=auto`, when accepted Database Evidence is waiting on
  Bootstrap after Code aligns, `aoci_maintain` (with no scope or
  `scope="all"`) now runs the shared Database Cognition Bootstrap automatically,
  reloads the new Database Volume, attaches `database_bootstrap`, and returns
  the first Database authoring batch directly. If Bootstrap cannot complete,
  Maintain stops with the redacted `database_bootstrap_stopped` diagnostic and
  keeps the manual `database cognition bootstrap` command in `next_commands`.
  When two Maintain calls race, the one that finds the Volume already landed
  reloads and returns the same Database batch with no `database_bootstrap` of
  its own; a reload that fails after this call's own Bootstrap still reports
  `database_bootstrap` and `formal_writes_started=true`.
  Non-auto modes (`review`, `off`, Legacy) and an explicit `scope="database"`
  request remain read-only.
- The Guide no longer says acceptance always bootstraps the Database Volume
  under auto: it does once Code is aligned, otherwise Bootstrap waits until
  Code finishes aligning (auto-mode `aoci_maintain` then runs Bootstrap and
  issues the Database batch directly; non-auto modes name the manual command).
  README and the delivery doc state that `init --agent claude` writes
  `chunk_tokens` 12000 when it creates the configuration.

Upgrading from rc7 needs no step: no format, receipt, or Baseline shape
changed. After downgrading to rc7, auto-mode Maintain again stops at
`bootstrap_database_cognition`; run the `database cognition bootstrap` command
it names. The rc7 known limitations below still apply.

## v0.2.0-rc7

The seventh 0.2.0 candidate fixes what a third real-host first build exposed:
a Claude Code session acting as a new user rebuilt RuoYi-Vue-Plus with its
MySQL schema on rc6 and, having accepted the database Evidence before writing
any Code Entry, found Maintain and Bootstrap pointing at each other. Code work
now comes first and Bootstrap follows once Code is aligned. Reviews of these
fixes also closed write-path gaps that predate rc6: a refused batch no longer
acknowledges its Observe review or lets one domain of an explicit batch land
without the other, and a mixed batch that leaves one Volume byte-identical
keeps a readable, replayable recovery receipt. Incomplete batches name their
missing candidates, Database Maintain applies the transport budget and flags
replies that still exceed it, and a multi-batch build no longer asks for a
refresh after every Apply.

- Accepting Database Evidence before Code is aligned preserves the accepted
  Evidence and lets Maintain issue Code work. Auto-mode acceptance reports
  when Bootstrap is deferred. Once Code and required Observe review are
  complete, Guide, Maintain, Check, Verify, the status page, and the Apply
  terminal proof direct the Host to Bootstrap the Database Volume.
- Database Cognition status and auto acceptance follow the shared next action.
  Auto acceptance identifies sources still owing Evidence or prompts for `scan`
  when the Code Baseline is absent. Both Bootstrap entry points stop before
  formal writes if Code Volume bytes conflict with their Baseline. Disabled
  sources without formal table Entries remain visible and carry no authoring
  blocker.
- With `automation.mode=auto`, `database baseline accept` keeps an accepted
  Evidence a success when the Code Baseline cannot be read but can be
  restored, deferring Bootstrap to `restore_formal_assets_from_one_commit`;
  when Bootstrap stops on any other error, the failure's details name the
  accepted source, snapshot digest, table count, and Evidence Baseline.
- Submitting an incomplete authoring batch against a valid, still-current
  machine-issued receipt now returns zero-write `repair_required` with
  localized findings naming the missing candidate(s) (omitting
  `candidate_index` since omitted targets have no submitted position, and
  summarizing count plus the leading 10 targets when more than 10 are
  missing), `retry_scope`, `preserve_other_candidates`, and a localized
  completion action. Ordinary Code, parallel sibling, and Database incomplete
  batches previously returned `stopped` with an unlocalized fallback;
  cognition optimization incomplete batches previously returned
  `repair_required` with only a generic `candidate_invalid` finding and an
  empty `retry_scope`. On incomplete Code batches, locatable binding errors
  on submitted candidates (`candidate_id` or `source_sha256` mismatches) are
  reported in the same round alongside the missing targets. When only missing
  targets are reported, Hosts preserve already-authored Entries, add every
  missing candidate from the same issued batch's candidate list, and resubmit
  the complete batch. Over-submitted or unissued targets return `stopped` for
  Code and Database batches, while cognition optimization batches carrying
  unissued targets continue returning `repair_required` with
  `cognition_optimization_batch_mismatch`. A wrong batch identity that cannot
  prove one current receipt, or a drifted source file (including a symlink
  replacing a managed regular file), Evidence, Composite, Scope, or Volume
  preimage, returns `stopped` across all domains.
- Database Maintain (both no-argument / `scope="all"` Volumes Maintain and
  explicit `scope="database"`, including aligned or blocked responses with zero
  candidates) now folds `cognition_current` items out of
  `database_cognition.items`, caps advisory lists with `list_truncation` totals
  while preserving `summary` counts and complete current-page Evidence, and
  caps its complete serialized response (including its trailing newline) to the
  team transport budget `maintain_transport_budget_bytes` while keeping
  `database_cognition_batch_evidence_bytes` as the multi-table Evidence-byte
  upper bound. A single table whose Evidence exceeds
  `database_cognition_batch_evidence_bytes` is still delivered alone without
  truncation, and any single-table (or sample-free) response that still exceeds
  `maintain_transport_budget_bytes` ships complete with
  `transport_budget_exceeded: true` (omitted when within budget).
- Maintain now records `semantic_threshold` from the same deduplicated
  semantic-change count as `aoci_overview(check_only=true)` before Baseline
  advances so transport-budget batch splitting never loses a reached threshold.
  `aoci_update_entry` Apply passes its live post-Apply governance alignment and
  remaining semantic-change count (excluding orphans) to the same pending
  refresh status decision as `check_only`: unaligned Apply with remaining
  semantic work reports `refresh_deferred_until_stable`, unaligned Apply with
  zero remaining semantic work (such as orphan-only debt) reports
  `refresh_required`, and aligned Apply reports `refresh_ready_for_overview`.
- Mixed Code+Database Apply batches where one Volume's bytes stay identical
  (advancing only its Baseline source fingerprint or Database Evidence binding)
  now guard the unchanged Volume in the version-4 recovery receipt, validate the
  receipt before any formal write, verify every Volume fingerprint against its
  planned postimage or Guard before saving `.aoci/baseline.json` (preserving
  the active receipt and original Baseline if third-party bytes appear),
  recognize the sibling Volume's postimage during Baseline verification and
  replay, and report `formal_writes_started: true` with non-zero-write
  completion wording whenever a Volume write or Baseline publication actually
  lands (including crash-recovery replays and fingerprint-only Applies, while
  true zero-change resubmissions keep `formal_writes_started: false`). Active
  version-4 receipts left behind by `v0.2.0-rc6` or earlier in this state
  remain readable on upgrade: resubmit the same complete batch through
  `aoci_update_entry` to resume and archive the recovery receipt. Complete
  any active recovery with the current version before downgrading to
  `v0.2.0-rc6` or earlier, because older binaries reject the guarded
  version-4 receipt shape; after downgrading, continue from a batch the older
  version's Maintain issues, since an archived rc7 batch cannot be replayed
  there.
- An attached Observe review is recorded after Entries Apply succeeds (and for
  cognition optimization batches, after archiving the completed Entries
  recovery receipt so the Scope transaction is never blocked). Rejected
  submissions preserve the Baseline and the pending review; mid-Apply Observe
  drift keeps the structured `observe_review_stale` finding outside alignment
  truncation alongside `observe_review_current` with
  `review_current_observe_evidence`; and a Scope failure that leaves an active
  Scope receipt preserves the failure reason and routes to Scope recovery
  (`close_pending_recovery` with `scope status`, `scope resume --transaction`,
  and Agent Guide). Retrying the same batch after an interruption between
  Entries Apply and Observe acknowledgement recovers cleanly, and an ordinary
  replay whose Observe acknowledgement updates the Baseline no longer claims
  zero formal writes. Known limitation: if a cognition optimization batch is
  interrupted after archiving its Entries receipt and before Observe
  acknowledgement, and the caller acknowledges Observe separately and calls
  `aoci_maintain(intent="cognition_optimization")` instead of retrying the
  original batch directly, the newly issued batch completes formally aligned
  but loses the earlier batch's `replaced` count in the draft checkpoint.
- Each explicit Code or Database batch ID requires all its issued Entries.
  Omitting a domain refuses the whole request, including any removals or
  updates in the other domain. Standalone removals remain available by path.
- When confirming an attached Observe review fails after its Scope
  transaction published the Baseline (an archive or CAS clean-up failure),
  Apply reports `formal_writes_started: true` from that transaction's own
  record and routes to Scope recovery; a concurrent session's write is never
  counted as this request's.

### Known limitations

The following cases are deferred until after 0.2.0:

- In a repository root that is not a Git checkout, the restore advice for an
  unreadable formal asset still names a `git -C` command that cannot run
  there; restore the files from your own copy instead.
- After an authenticated session, the default (non-v2) `check_only` can report
  `refresh_ready_for_overview` while governance is not yet aligned; the
  `cognition-state/v2` checkpoint and Apply agree. An early Overview is
  delivered and marked unreliable, so no stale cognition is claimed.
- A program other than AOCI that rewrites an unchanged formal Volume in the
  instant between the final fingerprint check and the Baseline save can still
  have that Volume's planned fingerprint recorded; AOCI assumes no concurrent
  writer of the same privilege edits formal assets during an Apply.
- When `.aoci/baseline.json` is a symbolic link (unsupported), a zero-change
  resubmission reports `formal_writes_started: true` because the Baseline
  digest cannot be read; nothing is written.

## v0.2.0-rc6

The sixth 0.2.0 candidate fixes what two real-host first builds exposed, each
run by a Claude Code session acting as a new user with only the binary and
README: a frontend repository (RuoYi-Vue3, on rc5) and a Java backend with a
MySQL schema (RuoYi-Vue-Plus, on the post-rc5 build at 32e2ab4: 976 Code
Entries and 82 Database Entries). An ordinary Volumes Apply bounds its
alignment findings sample while keeping complete counts and fixed response
fields, the parallel `remaining` count means the same in Maintain and Apply,
the authoring contract states the field ceilings the write gate enforces, a
`cognition-state/v2` checkpoint reports the proof the session already holds,
and database onboarding documents the connection-string format of each server
engine.

- An ordinary Volumes Apply samples alignment findings under both
  the 20-item limit and the team's Maintain byte budget.
  `finding_count` reports the complete count, and `findings_truncated` gives
  both limits and totals by kind. An entire kind can fall outside the sample.
  Use Maintain to obtain the next candidates, or Verify or Check to see the
  complete diagnostic list. Known limitation: when fixed committed or confirmed
  fields (such as confirming many very long Observe review paths in the same
  batch) exceed the transport budget even with an empty findings sample, Apply
  keeps those facts complete and sets `transport_budget_exceeded: true`
  (omitted when within budget), so the response may exceed the host tool-result
  window.
- Overview checkpoints that opt in to `cognition-state/v2` project the same
  Host- and scope-bound delivery and Attestation proof as their assessment,
  with reliability gated by the current Baseline and governance.
- Successful Apply reports only work outside the issued sibling batches in
  `remaining`. An Apply can report `remaining=0` while siblings still need
  to be applied. Follow `next_action` and close the parallel wave only when
  `aligned` and `terminal_proof.aligned` are true.
- When an Apply has committed but cannot take the closing snapshot, it
  reports `[alignment_snapshot_unavailable]` and leaves `remaining` out: a
  missing `remaining` means unknown, not zero. A host that reads a missing
  field as 0 must not stop on it; call no-argument `aoci_maintain` as the
  `next_action` says.
- `governance.budget.s[].max_tokens` reports the effective S token limit
  after applying the Meta rune quota floor. A configured importance band
  can split where the effective limits differ.
- The authoring contract states each importance band's effective R ceiling
  in both runes and UTF-8 bytes, computed by the function the write gate uses;
  a very large configured R budget saturates instead of overflowing. It also
  says that A counts every ASCII comma, including commas inside a parameter
  list.
- A too-long `root_overview` line is refused with its limit and actual
  character count, and the input-schema descriptions state the 200 and 600
  character limits.
- An Attestation for a body delivered before the Host's current compaction is
  refused unscored (`model_attestation=fail`,
  `stale_pre_compaction_delivery`); that Host's earlier delta base is
  withdrawn, so an old anchor falls back to a complete delivery. After a
  consumed capacity stop or a consumed partial or failed Attestation, a
  matching, governance-aligned `check_only` directs the Host to continue from
  source and tests.
- `docs/database-evidence.md` lists the connection-string format of
  PostgreSQL, MySQL, and openGauss. `aoci database source access` adds that
  format and an `action_hint` when the credential variable is unset or blank;
  `status=ready` means the variable is set and non-empty after trimming
  whitespace, not that its format is valid.
- `aoci init` writes the backup of a rewritten `AGENTS.md` under
  `.aoci/backups/` and names it in its output; a `.aoci` or `.aoci/backups`
  that is already a link or a non-directory when `init` checks it stops `init`
  before `AGENTS.md` is touched.
- Wording from the first-build test: the AGENTS template and the Maintain
  description say `repair_required` with `result=authoring_required` is the
  normal authoring pickup, `aoci_report` is no longer a recommended entry
  point, the READMEs say Claude Code needs `init --agent claude` without
  `--hooks`, the authoring contract states S quota units and the ` | ` field
  separator rule, and the evolution-narrative warning reads only the S field
  and no longer matches a bare 改为.

Upgrading with a parallel wave in flight may produce a reply with the old
`remaining` count until the first sibling is redelivered by the new version.
When downgrading with only parallel drafts in flight, use no-argument
`aoci_maintain` to reissue the pending work. If a Recovery receipt already
records an Intent, finish Recovery with the version that wrote it before
downgrading. See [Rollback](docs/rollback.md).

### Known limitations

The following cases are deferred until after 0.2.0:

- After an MCP server restart, a `cognition-state/v2` checkpoint can register
  an already consumed compaction event again when the Host resubmits it with
  its previous valid receipt. The Host can see an extra full reload request.
- When two Hosts on the same MCP server are both awaiting a compaction reload,
  the server tracks a single pending owner. The later Host can replace the
  earlier owner and consume its pending event. The earlier Host's checkpoint
  still reports cognition as unreliable.
- If a repository already contains a custom `.aoci/.gitignore` that does not
  ignore `backups/` (or `*`), `AGENTS.md` backups written under
  `.aoci/backups/` by `aoci init` can be staged by `git add`; keep the default
  `.aoci/.gitignore` generated by AOCI (or ignore `backups/` inside it) to
  prevent staging backups.

## v0.2.0-rc5

The fifth 0.2.0 candidate closes three known limitations of rc4 and the
audit items it deferred. The first-build forecast in `init` and `scan`
follows the batch cut Maintain uses, a Code Maintain response is cut to
the transport budget at any path length, and a build that fell back to single
batches returns to sibling batches once that work ends. Maintain also checks
under the index lock that what it assessed is still current before it issues
a batch. Database Evidence refusals name their object, partition Evidence
is filtered to the selected tables, and four contributor changes land: `scope
status --fail-on-untracked`, multi-ID `scope rule remove`, PowerShell-safe
`$` in paths, and the ADR section of Getting Started.

Upgrading: a repository governed by v0.2.0-rc4 needs no migration. A
selected MySQL table with subpartitions, which used to snapshot without them,
is now refused by name; exclude it from the source to keep the rest. Rolling
back follows docs/rollback.md: an older binary still honours a single-batch
hint written in the new form while it matches the remaining work, so it may
keep issuing single batches until that work ends, and nothing else needs
undoing.

Changes:

- Database Evidence names the object a refusal is about: an unsupported
  openGauss feature reports `schema.table`, or `schema.table (index)` for an
  index or key; a name holding a line
  break or other control character is escaped and quoted, so the error stays
  on one line, and a known empty name shows as `object=""`. A name in Chinese
  is kept in English output instead of being replaced by a generic message.
- Partition Evidence is filtered to the selected tables: an unusual partition on
  a table outside the selection no longer stops a PostgreSQL snapshot. A
  selected MySQL table with subpartitions is refused as
  `catalog_query_partitions_mysql_subpartition`, naming the table, instead of
  failing as `evidence_invalid`. Upgrading: a table whose partitions each
  held a single subpartition used to snapshot without its subpartitions and
  is now refused; exclude it from the source to keep the rest. Existing
  Evidence is not rewritten.
- `aoci scope explain` agrees with scan for a path under a nested
  `exclude_root_dirs` directory and for a future path Git will ignore,
  including a file name Git would otherwise read as a pathspec.
  `aoci ui --detach` reports why the panel failed to start (a non-loopback
  host, a port in use) instead of `unexpected readiness line`. The status
  page suggests `database cognition bootstrap` once Evidence is accepted but
  the Database Volume is missing, lists snapshot commands only for sources
  whose Evidence is missing or invalid, and keeps the repository path in
  them intact.
- `aoci init` and `aoci scan` forecast the first build's Maintain rounds from
  the same batch cut Maintain uses, recomputed each round over the targets
  left; with the default line cache on they count the line evidence the
  formal scan saves. The forecast was low at batch boundaries and with long
  paths (78 files reported 2 rounds for 3; a long-path tree 6 for 10). It
  covers the Code first build only, and can run high for files written
  moments before the scan.
- A Code Maintain response is cut to the team transport budget at any path
  length: auxiliary samples shrink first, then the batch carries fewer
  candidates. What must travel together and still does not fit is delivered
  whole and marked `transport_budget_exceeded`: an object that cannot fit
  alone with its Observe evidence or orphan removals, a batch of orphan
  removals, or a batch already delivered, which keeps its binding when the
  budget is lowered. A Database-only response keeps its own Evidence limit.
  Undelivered sibling batches are recut.
  Candidates and orphan removals in one batch share Apply's 200-item limit,
  the rest following in the next round. A delivery is recorded only after
  its response has been checked.
- A first build that fell back to single batches (the solo hint) returns to
  sibling batches once that work ends, however it ended. An older hint is
  migrated rather than dropped, so a single batch still out when upgrading
  is not reissued, and a hint that cannot be rewritten is kept as it was.
  A rejected Scope Apply no longer clears it.
- Maintain checks, under the index lock, that the Code Volume, plan markers,
  and Baseline it assessed are still current before it issues a batch or
  advises restoring formal assets, and reassesses when one has moved; a
  normal Apply from another session no longer produces a restore advice.
  When repeated concurrent writes exhaust the reassessments, it answers
  `maintain_snapshot_changed` with a next action and writes nothing.
- `aoci scope status --fail-on-untracked` exits 1 when Git-untracked sources
  are referenced by the index or Baseline, printing the same JSON status, so
  a pre-commit hook can enforce what the advisory warning reports; combined
  with `--transaction` it is refused as invalid input, exit 2 (#204, by
  caokai674).
- `aoci scope rule remove` takes several rule IDs and saves the policy once:
  an unknown or duplicate ID leaves every rule in place. One ID keeps the
  `rule_id` JSON field; several return `rule_ids` (#212, by caokai674).
- On Windows, Guide and onboarding commands escape a literal `$` in the
  executable and repository paths for PowerShell instead of refusing them
  (#211, by dayebishouji), and a single-quoted onboarding argument doubles a
  typographic single quote as well as the ASCII one, so a path holding `’`
  no longer splits the plan and snapshot arguments.
- Getting Started shows how to keep a design decision as an ADR next to the
  code and reach it from the code Entry's `R` (#214, by dayebishouji).

## v0.2.0-rc4

The fourth 0.2.0 candidate is the pre-release audit: a whole-system review of
persistence, recovery, the write path, scope and inventory, the CLI and Host
integrations, team configuration, the Database group, and the public text,
each finding verified against the code, the fixes carrying targeted
regression tests. Concurrent sessions that build one repository now finish without
duplicated or lost orphan removals, a removal is judged again under the write
lock, and a candidate receipt holds its batch rather than the whole plan, so a
large first build no longer writes hundreds of megabytes of receipts. Pi joins
the Agent integrations.

Upgrading: a repository governed by v0.2.0-rc3 needs no migration. With a
Database Volume, Maintain and `aoci_update_entry` now read only a snapshot
`database baseline accept` recorded: a snapshot captured but never accepted
holds its Database work until it is accepted. `init --agent claude --hooks`
rewrites an earlier Claude Code hook with quoted paths; one that worked
keeps working until then. A new Codex MCP configuration quotes its paths,
but `init --agent codex` keeps an existing `[mcp_servers.aoci]` table as it
is: one that a quote in the repository path already broke has to be
removed by hand before `init` writes it again. Rolling back follows docs/rollback.md: an
older binary reissues a batch whose receipt this version wrote under the new
name, and nothing else needs undoing.

Changes:

- A candidate receipt holds its batch, not the whole plan. Every
  `.aoci/drafts/code-cognition/candidate-*.json` stored the complete target
  list of its plan: megabytes per twenty-file batch on a large repository,
  400 MiB over one first build in the report. A receipt is now
  `batch-<id>.json` and sized by its batch; a `candidate-*.json` written
  earlier still works. The new name keeps a downgrade working: an older
  binary sees no receipt for a batch this version issued and issues it again.
  Archived Managed Scope transactions, which hold a complete preview each,
  are pruned after 30 days when the next one is archived; candidate receipts
  and archived Entries transactions are kept, since they prove the replay of
  an applied batch. Once the repository is aligned with nothing pending, old
  `candidate-*.json` files can be deleted by hand (#208).

- A Scope Change completes when the team has disabled the Ledger. The
  terminal Ledger event was required after the formal writes, so `scope
  activate` changed the Baseline, then stopped with
  `cognition_transaction_ledger_required` and left the change pending;
  `scope resume` and `scope rollback` refused for the same reason, and
  `config set ledger_enabled true` was blocked by the pending change, so no
  command could close it. Like an Entries write, a Scope Change now records
  its terminal event only when the Ledger is enabled. A repository already
  stuck this way closes with `aoci scope resume --transaction <id>`. Found by
  the pre-release audit.

- Fixes from the pre-release audit, persistence and recovery group:
  a CAS write records its recovery intent before its staging copy, so a
  process stopped between the two no longer leaves a staging file recovery
  refuses forever; on macOS and the BSDs a lock holder's identity no longer
  depends on the caller's time zone or locale, which let a waiter take a live
  holder's lock; a CAS lock directory in the shared temporary directory that
  belongs to another user no longer makes every write fail; a database
  onboarding rollback proves the Root can be restored before it restores the
  Baseline, and restores a Root without a final line break; and a sensitive
  file admitted by an exact high-risk opt-in is no longer reported missing
  after its Entry is written. A Scope Change on a Volumes repository measures
  the cognition budget the way `scope status` does, on the Code Volume and
  over every declared asset: it measured the Root alone, so its R and S
  bands checked no Entry and its plan recorded zero Entries.
- Fixes from the pre-release audit, write path group: the final Apply's
  alignment check agrees with governance on a Volume that differs from its
  Baseline only by line endings (a zero-write batch on a CRLF checkout never
  closed) and on a declared-only database source such as MongoDB (the last
  batch never carried `terminal_proof`); a Volumes removal's post-write check
  loads the cognition set from the Root instead of reading nothing; and a
  removal whose Volume write landed but reported an error keeps its receipt,
  so the next call finishes the Baseline instead of leaving the Volume ahead
  of it.
- An Overview of a partial scope (`code`, `meta`, `project`, `database`)
  whose Attestation passed no longer prints
  `model_full_cognition_reliable: true` in its metadata while its own
  receipt says false; a scope proves only itself (pre-release audit).
- Fixes from the pre-release audit, scope and inventory group: `index_path`
  must be a plain path inside the repository (`config set index_path
  ../outside.txt` used to be saved, and only a later layout check kept it
  from being read); a path Git still lists under a directory that became a
  symbolic link is a filesystem boundary instead of a candidate whose
  content was read from outside the repository; and the budget `scope
  status` and a Scope Change report under Volumes applies the Meta's declared
  S quota and checks Database Volume Entries, as governance does.
- A curation `exclude` decision whose file left the Baseline is matched
  only against a regular file inside the repository, hashed as it is read: a
  link to an outside file is not followed, a FIFO no longer blocks `scope
  status`, and a large file no longer runs it out of memory.
- A curation `exclude` decision for a file the Baseline already recorded
  stays in effect after the Scope Change that applies it. The decision was
  matched against the Baseline record that change removes, so it was dropped
  the moment it took effect and the repository asked for the same Scope
  Change again; activating it turned the file back to index, and so on. A
  path the Baseline no longer records is now matched against the file on
  disk, in the one implementation the CLI, governance and Scope Change share
  (pre-release audit).
- Fixes from the pre-release audit, CLI and host integration group: an
  interrupted Database onboarding can be inspected, resumed and rolled back
  again, since its `status`, `resume` and `rollback` commands were blocked by
  the recovery gate they close; `init` refuses a host configuration target
  reached through a symbolic link for every host, Claude Code hooks and Codex
  included, before reading it; `aoci mcp` and `aoci ui` no longer record the
  legacy Locale in a configuration written before that field, as the MCP
  contract says the server never writes configuration (an ordinary command
  still records it); a repeated `init` keeps the Managed Scope role of a file
  it rewrites and no longer adds a path the Baseline never recorded; `aoci ui`
  and `aoci ui --stop` run while a recovery is pending, since the page shows
  that state itself; and a damaged help text asset fails `--help` instead of
  printing its marker with exit 0.
- Fixes from the pre-release audit, team configuration: `exclude_dirs`,
  `exclude_files`, `exclude_exts`, `curation_exclude` and `installed_agents`
  in `.aoci/config.local.json` no longer override the team file, as the
  configuration contract says these are team-owned; a local copy made one
  machine compute a different inventory and Scope state. `config set
  curation_exclude` refuses a directory, an absolute path, or a path leaving
  the repository: an entry names one file, and an invalid entry used to stop
  `scope status` and `verify` with `managed_scope_curation_path_invalid`.
- Fixes from the pre-release audit, Database group: with a Database Volume,
  assessment and `aoci_update_entry` read only the snapshot `database
  baseline accept` recorded, as they already did before the Volume existed;
  a snapshot captured but not accepted was issued and written. A Legacy
  migration or Fresh Bootstrap that creates the Database Volume now refuses
  unaccepted Evidence before writing, naming `aoci database baseline accept`,
  instead of failing its own verification after the writes. Without a
  Volume, a disabled source no longer hides a due Database bootstrap. An
  openGauss index whose table, schema, or name starts with `local` or
  `global` (a table named `locale`, say) no longer refuses the whole source as
  a partition index, and an explicit `ASC NULLS LAST` is accepted. When an
  openGauss query times out and the cancel request cannot reach the server,
  the stuck read on the main connection now ends at once instead of waiting
  for TCP keepalive.
- Fixes from the pre-release audit, contracts and text assets: the Claude
  Code hook script and the Codex MCP configuration quote the binary and
  repository paths, so a path holding `$`, a backtick, or a quote is passed
  as written instead of expanded by the shell or breaking the TOML (a
  previously installed hook keeps working; `init` again rewrites it); and a
  message whose argument contains `%!`, such as a file named `100%!.go`, no
  longer fails as a formatting error, which stopped an Entry write as an
  internal error.
- Fixes from the pre-release audit, recovery group, second pass: every
  resume and rollback first settles an atomic write a crash cut after its
  exchange, so such a write is no longer taken as done while its leftover
  files block `aoci_overview` for good, and third-party bytes it captured are
  restored instead of overwritten; a status reports the state that settling
  will leave and writes nothing; a Bootstrap whose Root went missing reads as
  a conflict instead of rolled back; a Fresh
  Bootstrap rollback reverses the exact write order, so a rollback stopped
  after the Root no longer leaves a conflict neither resume nor rollback can
  close; a rolled-back Database bootstrap no longer reads as
  `already_applied`, and one whose applied result is written is resumed, not
  rolled back, as a Migration now is too; an Entries rollback no longer files
  its receipt with the replay archive, which let a resubmitted batch write
  without a recovery receipt; and a move on a filesystem without native
  no-replace rename reports a source it could not remove instead of leaving
  the formal asset in place, while a create there no longer reports its own
  published file as a conflict.
- Fixes from the pre-release audit, write path, delivery and scope, second
  pass: while parallel Code sibling batches are out, Maintain holds Database
  work back, an explicit `scope=database` Maintain included, and still
  counts it in `remaining`, since a Database batch
  applied beside them staled every sibling still being authored; a sibling
  fetched by `batch_id` while the repository is blocked (a pending recovery,
  a budget or Locale stop, owed Evidence) returns the stop instead of a batch
  every Apply refuses; a Bootstrap or Migration Plan under Managed Scope no
  longer asks for Entries on empty, binary, oversized, or curation-excluded
  files that governance holds out; an Overview chain finished after a newer
  one no longer moves the refresh generation back; a chunked delta reports
  formal Entry ordinals, the ones its Challenge asks for; an empty delta
  under Dirty or Stale governance keeps its base, and its
  `cognition_state_v2` agrees with its other fields; a cognition
  optimization batch whose source changed only its line endings is planned
  again instead of replayed until every update is refused, and a replayed
  batch keeps its transport budget; a configuration written before the
  Locale field keeps zh-CN through a Scope Change, and invalid
  `sensitive_name_rules` or `human_approval_channel` values are refused on
  every team-file write; and `scope activate` reports `already_aligned`
  under a review posture instead of asking for approval, while an observe
  file edited where it stands is no longer read as aligned. A Plan that
  moves nothing keeps the Baseline's `updated_at`, as a Baseline save does,
  so that answer holds more than a second after the last Apply.
- Fixes from the pre-release audit's lower-priority findings: under a
  review posture `scope acknowledge` pauses with a saved preview and the
  approve and apply commands, as `scope activate` does, instead of failing;
  the approval commands MCP hands out no longer carry `--actor <id>`, which a
  shell reads as a redirection (`--actor` has a default), and their
  guidance says to answer `yes`; the Claude Code hook command is quoted when
  the repository path holds a space or a shell character, and an entry
  installed unquoted on such a path is rewritten in place; `scope status`
  reports an orphan or unbaselined Entry as authoring work instead of
  `aligned`; the cognition probe grades `core_f` with the same paraphrase
  tolerance as the full Attestation; and the capability manifest lists the
  `capacity_stop` delivery mode.
- More of the audit's lower-priority findings: `verify` and `check` name an
  orphan's removal only when authoring is the verdict, not over a blocker or
  owed Evidence that Maintain would refuse on; the Codex compaction snippet
  is recognized after a checkout turned it into CRLF instead of reported as
  a conflict; `scope safety remove ./path` matches the stored path; the
  Guide answered when the Meta tag dictionary is unusable hands a command
  bound to this binary and repository; the onboarding approval command
  names its envelope by absolute path, so it runs from any directory; a
  Migration refuses a header atom resolved into a Code or Database Volume;
  a Database batch reads each source's snapshot once instead of once per
  target; and the openGauss driver refuses a backend message whose length
  is impossible instead of panicking.
- Database Evidence: an openGauss index or key whose column vector names a
  column twice fails closed instead of losing the repeat; a SQLite table's
  foreign key into a parent excluded from the selection resolves even when
  the parent has a generated column, and a refused SQLite feature names its
  table; `verify`'s `database_evidence` no longer reads current for Evidence
  taken under another source selection; and the Ledger records a Host
  delivery confirmation as accepted only when the delivery settled on it.
- The Guide's closing instruction says what the final batch already proves:
  its `terminal_proof` carries the Verify, aggregate Check, and Guide verdict,
  so none of them needs to run after remaining=0. Code orphan removals ride
  only the response that issues a parallel plan, so sibling batches no longer
  carry the same removals and every sibling applies. A removal is judged
  again under the write lock: a file re-created while the batch waited keeps
  its Entry and the batch writes nothing. A repository without its own `.git`
  inside another Git repository is no longer judged by the enclosing
  repository's ignore rules. Every command flag's help is localized; a
  hand-kept list had left fifteen of them in English under zh-CN.
- Public text caught up with 0.2.0 behavior (pre-release audit): Database
  deliveries are reused under the Database Baseline and Evidence guard; the
  delivery store keeps bodies in bounded process memory, never on disk;
  the Database specifications and guides drop 0.1.x rules (writable Legacy,
  a cross-Volume R pre-check, no Volume creation) and name SQLite; Maintain
  never advances the Baseline itself, even for format-only drift; hints no
  longer point at `aoci_report` or retired `index agent` commands; an
  expired `observe_review` in a batch answers `repair_required`; the `index`,
  `check`, and `scan` help describe Volumes behavior; and the optimization
  ranking lists `e_scale_mismatch`.

- On Windows, a governed write on a volume that cannot do the atomic file
  replacement stops as `atomic_exchange_unsupported_filesystem[ReFS]` and
  says to keep the repository on NTFS. ReFS, a Dev Drive included, refuses
  `ReplaceFileW`, and the failure read as an internal CAS error
  (`ReplaceFileW失败: Access is denied`). Nothing is written when it stops;
  troubleshooting documents the NTFS worktree route. ReFS itself is not yet
  supported (#210).

- `aoci scan` rejects positional arguments with exit 2 before scanning.
  `aoci scan svc-a` ignored the argument and wrote the whole repository into
  the Baseline (PR #200 by @dayebishouji).

- `aoci scope budget set` refuses a policy file with a second JSON value or
  stray text after the policy, and refuses `--policy-file` combined with
  `--mode` or a token flag; both used to succeed and save something other
  than what was asked (PR #202, PR #207 by @dayebishouji).

- `aoci init` in a non-Git container warns when index-role files sit in a
  directory outside every child Git repository, where no ignore file applies,
  and hands the exclude command. A container whose sources all live in its
  child repositories gets no warning (#184, PR #203 by @dayebishouji).

- `aoci init --agent pi` integrates Pi: it merges the `aoci` server into the
  project-level `.pi/mcp.json`, keeps that file out of Git and Managed Scope,
  and writes the managed `AGENTS.md` block. No Pi extension or hook is
  installed; verified with `pi mcp list` on Pi 1.6.0 (#209). The shared
  writer behind `.mcp.json` and `.pi/mcp.json` refuses a path that runs
  through a symbolic link instead of rewriting a file outside the
  repository, and in a directory no Git repository governs, `init` excludes
  the host configuration it wrote from Managed Scope by rule before the first
  scan; it used to enter the index role there.

- Documentation and tests: the container guide states when narrowing before
  the first Entry needs approval (PR #199); the Windows lifecycle suite
  compares paths by file identity and the Git root alias test uses a
  junction (PR #205, PR #206), all by @dayebishouji.

## v0.2.0-rc3

The third 0.2.0 candidate makes the first build faster and folds in a week of
contributor fixes. A first build now issues three sibling batches by default
and falls back to one batch by itself when only one session takes them, so a
single Host loses nothing; on a 798-file real repository three sessions
finish in half the rounds. Ten contributor pull requests landed, among them
Database Evidence fixes, a Git-untracked source diagnostic, and a repair
Finding for a Code object sent as `object_ref`; init also warns in a
directory without Git.

Upgrading: a repository governed by v0.2.0-rc2 needs no migration. Three
Database Evidence fixes change the fingerprint of an affected table once
(PostgreSQL index direction, MySQL defaults kept verbatim, SQLite non-ASCII
identifiers): the first `database verify` after upgrading reports that table
as drifted, and the normal accept flow clears it. Use this binary on every
host that reads such a source: v0.2.0-rc2 refuses newly saved MySQL Evidence
that keeps a default it would have trimmed. Rolling back follows
docs/rollback.md; for such a source, also check out the formal assets
committed before that accept.

Changes:

- `aoci_update_entry` names a Code candidate sent as `object_ref:
  "code:<path>"` as a repairable `code_object_ref_requires_path` finding that
  points to `path`, instead of routing it to Database binding and reporting a
  misleading Database batch or SHA error. Nothing is written and an attached
  Observe review is not recorded (#192, PR #197 by @dayebishouji).

- `aoci init` in a directory with no Git repository warns that no ignore file
  applies (`.dvignore`, `.hgignore` and similar are not read), so build output
  is an index candidate, and hands the command that excludes directories
  before the first scan. `docs/install.md` states the consequence (#184).

- pgx 5.13.0 (dependabot #195). It returns an error instead of panicking when
  a PostgreSQL server sends fewer row values than declared fields
  (GHSA-w9rp-vfrh-q8vv). No new modules; the license text is unchanged.

- `update-entry --preview` no longer requires `--source-sha256`. The help
  text has always said the binding is required unless `--preview` is used,
  but the volume plan refused a binding-less preview with
  `source_binding_required` and then compared the source fingerprint against
  the empty binding. A preview without a binding now renders the proposed
  entry and writes nothing; a binding that is given is still checked, and a
  formal write without one is still refused (#191).
  Contributed by @cklxx in PR #194.

- `aoci scope status` warns about Git-untracked sources that the index or
  Baseline already references, so a checkout does not publish an Entry its
  teammates' clones cannot see. `--json` adds `git_untracked_paths` when
  nonempty; the warning is advisory and the query writes nothing (#183, PR
  #186 by @dayebishouji).

- A negated Git ignore rule such as `!AGENTS.md` keeps the path visible.
  `git check-ignore -v` reports the matching negative rule with success, and
  the path was treated as ignored, so `init` dropped its postimage for an
  unignored `AGENTS.md` (PR #187 by @Afloat16).

- The fast Git HEAD reader defers to Git when an existing loose ref or
  `commondir` cannot be read as a plain file, instead of falling through to an
  older packed ref and binding the wrong commit (PR #189 by @Afloat16).

- `ledger.Recent` keeps only the requested number of events in memory while it
  still counts corrupt lines across the whole file (PR #188 by @Afloat16).

- Database Evidence fixes. PostgreSQL index keys record their direction, so an
  `ASC` to `DESC` change is drift (PR #190). MySQL column defaults are kept
  byte for byte, so `' active '` and `'active'` no longer share a fingerprint
  (PR #193). SQLite identifiers that start with a non-ASCII character, or
  contain the dotless `ı`, are no longer read as keywords (PR #185). A new
  snapshot of an affected table changes its fingerprint once and follows the
  normal drift and accept flow. All three by @Afloat16.

- A repository with a Database Volume reuses Overview deliveries. Such a
  repository took the live path on every chunk and proof call, re-running
  governance each time, because Database Evidence was thought to change
  without its bytes changing. Database governance reads only the accepted
  Database Baseline and the Evidence files, so the reuse guard now binds
  their digests; a changed file stops the reuse as a changed source does.
  Incremental (delta) Overviews become available to these repositories too.
- A MongoDB source can be declared (contributed by @dayebishouji, PR #172,
  the declaration step of #135). `database source add --engine mongodb
  --database-name app --credential-env AOCI_DB_APP_URI` saves the source;
  its namespace is the database. Access, inspect, snapshot, and verify answer
  `database_engine_not_implemented` before any credential lookup or
  connection, and an enabled MongoDB declaration owes no Evidence or Database
  Volume, nor does a disabled one or a repository with only such
  declarations. A source id whose tables already carry Database Entries
  cannot be switched to MongoDB until they are removed. No driver is added.
  Earlier binaries refuse the engine, so every machine sharing such a
  repository needs this release.
- The Attestation Challenge asks about important Entries and changes with the
  index. Each stratum drew by a fixed per-object key, so two deliveries of a
  slightly changed index asked nearly the same ordinals, mostly
  low-information files. Each stratum now draws its highest-C Entry, the tie
  broken by a key salted with the delivered identity; a delivery and its
  proof still draw the same targets.
- A new Entry is written in path order inside its section. It was appended
  after the section's last Entry, so a new `_a_test.py` landed after
  `sampling.py`, moving the ordinal a reader cites. A section that was never
  in order is left as it is around the insert; new sections still go last.
- The scope proposal init shows no longer lists directories Git ignores. A
  build or install tree under `.gitignore` crowded the five largest
  directories a person reads to decide the first scope, though nothing in it
  can enter the index.
- Narrowing the scope before the first Entry is written no longer asks for
  approval. Every unauthored source leaving the Index role counted as a
  coverage reduction, so focusing a fresh repository on one directory went
  through a preview and a person's approval although nothing had been
  authored that could be lost. While the index holds no Entry such a change
  applies under the posture's ordinary rules; once one Entry exists a
  narrowing that drops an unauthored source waits for a person again.
- An open cognition optimization pass can be replaced and is visible. A
  request with `object_refs` while a pass was open was refused as
  `cognition_optimization_object_refs_only_allowed_on_initial_request`, and
  the only way to close an unwanted pass was to submit its Entries as
  unchanged, which vouches for Entries nobody read. Now such a request
  replaces the open pass, changing no Entry, and reports `dropped_open_pass`;
  the dropped pass's issued batch is retired, so submitting it writes nothing;
  `aoci status` shows an open pass as `open_optimization_pass`.
- The authoring contract states the R limit the write enforces. Under an
  enforced cognition budget, the default for new repositories, R is also
  limited by importance in UTF-8 bytes (C9 542, C8 422, C7-5 272, C4-1 152
  by default), tighter than the 360-rune FRAS limit the contract stated; a
  model learnt it only from a refused batch, half the batches of a first
  build in one report. The contract now carries the bands, so the first
  batch states every limit the write checks.
- `aoci_get_entries` no longer answers with another file's Entry. A request
  was normalized before the lookup (trailing space trimmed, backslash read
  as a separator), so asking for a real file whose name ends in a space or
  holds a backslash returned the Entry of the file the normalized name
  denotes, with nothing in the answer to show it. The path as sent is now
  looked up first, and normalization serves only a path that names no other
  file. An answer line whose identity holds `]`, a quote, a backslash, or a
  control character writes it as a JSON string, so a reader can always find
  where the identity ends; every other line is unchanged. Reported by an
  embedding host.
- A first build issues three sibling batches by default. Users reported the
  first build as the slow part, and the parallel batches that shorten it were
  off unless a team found the setting. `code_cognition_parallel_batches` now
  defaults to 3 (ceiling 4, `1` keeps one batch per Maintain), and under any
  value siblings are issued only for work one batch cannot hold: work that
  fits one batch, which is everyday maintenance, is the single batch it was,
  byte for byte. A Host that runs no subagents needs no setting and loses no
  speed: when a sibling has applied and the others were never handed to any
  session they are released, so one session alone gets a full first batch
  from then on and reaches aligned in the rounds it took before. The response
  that lists siblings says so, and its instruction line is now counted in
  the transport budget, which it was not. A sibling listing no longer carries
  target paths (`batch_id`, `included`, `state` only): they took a quarter of
  every batch. A repository that set the key keeps its value.
- Parallel batches hold under real concurrency. Running three sessions at
  once on a real repository, which no suite did, found defects present since
  0.2.0-rc1 behind the off-by-default setting: a sibling that planned while
  another applied was refused as `code_candidate_volume_preimage_stale`
  (two sessions usually got through, three did not); two siblings taken at
  the same moment could lose one delivery record; a sibling that dropped an
  orphan left its transaction pending (`code_parallel_applied_persist_failed`);
  an update wave whose Entries stood unchanged never completed its plan; and
  a Maintain that failed to issue a batch answered aligned. Plan records are
  now read and written under the index lock, planning accepts any state the
  plan has been in while the write is still proven under the lock, a
  zero-write sibling and a delete are recorded, and an issuance failure is
  reported as one. The server that was handed a sibling answers the same one
  when asked again, as a single batch always was.
- A batch that drops an orphan beside its Entries closes after an interrupted
  write. Cut between the Volume write and the Baseline, the same batch
  submitted again was refused as `removal_target_missing`, because the Entry
  it removes was already gone, and its transaction stayed pending with no
  request that could close it. The removal that landed is now recognised by
  the receipt of that write, and a batch that carried only removals closes
  the same way instead of answering `cross_volume_write_not_supported`, as
  does one that dropped a Code orphan beside Database Entries. While such a
  cut write is pending, another batch is refused with zero writes
  (`entries_other_transaction_pending`) instead of writing over the Volume
  the pending one must close on.
  Present since removals ride the batch (0.2.0-rc1), with or without
  parallel batches.
- A batch no longer has to copy hashes back. An `aoci_update_entry` batch item
  may carry only its `path` (a Database item its `object_ref`) and its
  `new_entry`; the server completes `source_sha256` and `candidate_id` from the
  issued batch that `code_batch_id` (or `batch_id`) names and checks them as
  before, so a source that changed after Maintain is still refused with zero
  writes. Copying them remains accepted and a wrong copy still answers its
  binding finding. On a first build this removes two 64-character values per
  candidate from every submission, and the copying mistakes that came with
  them. The runtime rules, the tool description, and the AGENTS block say so;
  run `aoci init --agent <host>` to refresh an existing AGENTS block. Only a
  field left out is completed, an empty value that was sent is refused as
  before; a batch nothing can be completed for records no Observe review
  either. An older server refuses the short form at its input schema.
- A compaction reload can no longer be proven without being read. The Host
  confirmation echoes a SHA-256 that the first Chunk prints, and an unchanged
  index has the SHA-256 it had before: fetch Chunk 1 of the reload, submit the
  previous delivery's proof again, and the answer was confirmed, complete, and
  reliable. On a Legacy layout a session that requested no delivery at all
  got the same. A confirmation now counts only for a body the serving process
  has sent to its end as the current delivery of that Host session and
  requested scope; anything else is `host_delivery_incomplete` with
  `server_delivery_complete: false`, and the Host finishes the chain and
  confirms again. There is one current delivery per Host session and scope:
  a fresh request that is answered with a body replaces it, superseding every
  delivery the session held for that scope (their v2 cursors ask for a
  restart) with the proof halves remembered for it, so neither an earlier
  confirmation nor an earlier Attestation latches onto a reload or closes its
  attempt; a capacity stop, an empty delta, and a refused request send
  nothing and change no delivery (a refresh reason a refused request declared
  stays declared), and a proof or a continuation that was on its
  way when its delivery was replaced asks for a restart. Two MCP sessions of one server no longer prove each other's
  delivery. After a server restart a v1 cursor still returns its Chunk, but a
  confirmation needs a fresh request in the new process. Present since the chunked
  delivery was introduced; found by the project's own reviewers.
- The Root overview can be authored. An index built by init, scan, and
  Maintain delivered `#Global-Invariants: -` with every Overview and had no
  way to write it: only the onboarding planner authored the Root. Once the
  index is aligned, Maintain and the final Apply now carry `root_overview`,
  an optional invitation, and `aoci_update_entry` takes
  `root_overview {project, global_invariants, root_sha256}`: two single lines
  (200 and 600 characters), written with the Baseline record of the Root as
  one receipted transaction that the next Maintain rolls forward if it was
  cut short. Alignment never depends on it; `none` is a valid answer. The
  tool surface stays nine tools; the input schema gains one optional object.
  Finish a pending `root-overview.json` receipt before rolling back to an
  earlier binary, which does not know its kind.
- A merge of two branches that each maintained the index now has a named way
  out. Taking one side's `.aoci/baseline.json` alone left
  `code_volume_unbaselined`, and the blocked Maintain answered
  `resolve_blocker` with no command, naming an authoring finding as the
  blocker. It now answers `restore_formal_assets_from_one_commit`, the finding
  carries `cause=changed_after_baseline`, and `next_commands` holds the one
  `git checkout {commit} -- <Root> <Meta> <Volumes> .aoci/baseline.json` for
  this repository; after it, Maintain returns what the other side changed.
  The Guide's stop names the same, a pending Scope Change no longer hides
  the drifted Volume, and a Baseline still holding conflict markers answers
  with the same command instead of a bare internal code. No new command; troubleshooting documents the merge.
  Reported by aoci-agent.
- Maintain on a Volumes v1 repository whose assets do not load (a Volume
  holding merge conflict markers, a missing Meta) answered the Legacy
  read-only stop and pointed at the migration. It now answers the load
  failure.
- The delta base and the probe pass are each Host session's own. Two MCP
  sessions of one server shared them, so a session that had received no body
  could be answered an empty delta marked reliable on the strength of the
  other session's delivery and probe; it now gets the complete scope with
  `delta_base_unknown`. A stdio server has one session and is unaffected.
  Found by the project's own reviewers.
- The runtime rules and the AGENTS block said that one object, Tag, or F
  mismatch fails the Attestation. The rule has long been the pass share: at
  least 80 percent of the ordinals fully correct with at most one object
  identity miss. Both now say so, in both locales.
- The model's other self-reported numbers decide nothing either:
  `coverage_percent`, `reported_entry_count`, and `reported_estimated_tokens`.
  Coverage was a self-assessment with a threshold of 95 behind it; the Entry
  count and token estimate are printed in the delivered metadata, so matching
  them proved only that the model copied them. A passing Attestation now needs
  the current identity envelope, the Challenge, and no reported truncation;
  usable cognition needs confirmed delivery, that envelope, and no reported
  truncation. `truncation_detected` keeps its weight, as an admission against
  the reporter. The three numbers stay required, recorded, and shown, and
  their failure-reason tokens stay in the vocabulary but are no longer
  emitted. A report that passed before still passes.
- `system_mastery_percent` decides nothing. It was a self-assessment with a
  threshold behind it: a model that answered the whole Challenge correctly
  and honestly reported less than 80 was graded `cognition_assimilation:
  partial` and `model_cognition_usable: false`, with no reason given, so the
  reliable way to pass was to report 80. The number is still required,
  recorded, and shown; complete assimilation and usable cognition now follow
  from confirmed delivery, the Challenge, and aligned governance alone (see
  the entry above for the other self-reported numbers). A person reading the number judges whether it is
  enough. No input or output field changes shape; a report that passed before
  still passes. Reported by a host that built scipy's index (A3).
- A batch is sized by what it asks a model to read, not only by what fits the
  response. One batch used to name two ten-thousand-line files, and on five
  real trees the largest batch read 28,000 to 153,000 source lines against a
  median of 4,000 to 8,500. A Code batch is now also cut before its source
  passes 20,000 lines, and a larger file travels alone; first builds on those
  trees take 0 to 19 percent more rounds. `authoring_batch` reports
  `source_lines` and `source_lines_budget`, and `scan` and `init` print the
  total reading of the first build beside the round count (`source_lines`,
  `source_lines_per_round` in `--json`). The two wordings of how deeply to
  read, in the runtime rules and in the batch instructions, are now one
  sentence. Reported by a host that built scipy's index (A2); the machine
  reports the volume and does not judge the reading.
- Dependency updates, none of which changes the release module set (26) or a
  license text: `golang.org/x/sys` 0.50.0, `github.com/spf13/pflag` 1.1.0,
  `github.com/ncruces/go-sqlite3` 0.37.0 with its `go-sqlite3-wasm/v6`
  6.5.35401 translation, and the `sigstore/cosign-installer` Action 4.1.3
  (Cosign 3.1.4). The SQLite driver now begins `IMMEDIATE` transactions by
  default; the catalog collector opens a read-only transaction, which stays
  `DEFERRED`, so collection is unchanged. The license gate's MIT-0
  recognition moves to the new translation version, same LICENSE bytes.

## v0.2.0-rc2

The second 0.2.0 candidate: fixes and host-side findings from two weeks of
v0.2.0-rc1 in use, with no new subsystem. Three of the fixes close loops that
cost a Host rounds without end: an Entry for a file named `#...` that was
written but never read back, a repeated orphan removal that wedged or was
refused, and handed-back commands that only ran from the repository root.
A repository governed by v0.2.0-rc1 needs no migration. One recovery receipt
changed shape: finish an in-flight `aoci_remove_entry` with this binary before
going back to an older one.

Changes:

- An orphan that was removed, recreated, and removed again no longer wedges
  the repository. `aoci_remove_entry` used the object's own hash as the Ledger
  transaction identity, so the second removal wrote its Volume and Baseline,
  then conflicted with the first removal's Ledger event and left a pending
  receipt that no retry could close, blocking every other governance write
  (#176, present since 0.1.x; fix by yunshihang, #177). Each removal now
  records its own identity in a version-2 receipt; version-1 receipts stay
  readable, and an older binary must not be used to recover a version-2 one.
  The batch route had the same collision in another place: a batch of
  `removals` alone is identified by its paths, so the earlier removal's
  archived receipt answered the later one with a postimage conflict and no
  write, and Maintain kept listing the orphan. Such a batch now gets its own
  receipt and Ledger identity whenever one of its paths carries an Entry
  again. Scenario B6 walks both routes.
- A file whose name begins with `#` (`#hash.txt`, an editor's `#draft#`) is
  indexed like any other. Its Entry line begins with `#`, which every reader
  took for a comment while the writer accepted it: the write was reported
  applied, the Entry was never read back, and every Maintain round issued the
  same candidate again and appended one more copy to the Volume, for as long
  as the Host kept running rounds. Present since 0.1.x; reported by the
  aoci-agent project. Inside a directory section a `#` line is now a comment
  only when it lacks the Entry shape. A Volume already carrying those copies
  reads as aligned after the upgrade (the last copy is the Entry) and the next
  write removes the rest. A batch whose Entry would not read back from the
  Volume it publishes is refused before any write, naming the object.
- Built with Go 1.26.11, which fixes GO-2026-6859 (an HTTP/1 server crash in
  `net/http`). In AOCI only the loopback status page serves HTTP.
- A host dialog that comes back as `decline` is `status=dismissed`, not
  `rejected`: a Host that cannot show the dialog, or times it out, answers
  decline without the person seeing it, and that used to be recorded as the
  person's refusal. Only the form's own Reject choice is a rejection.
- `aoci check` concludes "governance aligned" instead of "ready to commit":
  it proves bookkeeping, not what the Entries say. The aligned line of verify,
  check, and status now adds how many index-role sources carry no Entry by
  rule and why, where "369 Entries cover 379 sources" read as ten uncovered.
- Docs: a `.mcp.json` example for Claude Code on Windows with the repository
  in WSL.
- Saving a Baseline whose content did not change leaves the file untouched,
  `updated_at` included. The timestamp was re-stamped on every save, so two
  branches holding the same managed set conflicted on that one line when
  merged and a scan that found nothing dirtied the tree (#173).
- `aoci init` under a custom `index_path` no longer writes a Legacy skeleton,
  a layout that has been read-only since 0.2.0 and whose only next step was to
  migrate an empty index. It refuses, writes nothing, and names the fix
  (`aoci config set index_path aoci.txt`).
- Harness: the upgrade axis retries transient release downloads (#169), and
  `ledger_timings.py` skips malformed Ledger rows and exits 0 on `--help`
  (#170, #171, dayebishouji). `internal/cognitionbaseline` has package tests
  and a real coverage floor; a reflection test keeps every Guide command field
  in the bound list.
- Overview delivery rules say what a Host must do about a truncated Chunk:
  request each Chunk in its own tool call, and when the Host truncates one,
  request the same cursor once more and check `chunk_sha256` before anything
  else. Lowering `overview_delivery.chunk_tokens` and restarting is left for a
  single Chunk that is truncated twice. The old rule sent every truncation
  there, which does not cure Chunks merged into one script output and walked
  one repository's team setting down to the 4000 floor (50 round trips per
  read). The attestation prompt now spells the four answer keys.
- Six host-side findings from the v0.2.0-rc1 adaptation (#168): a cognition
  optimization batch delivered again keeps the `explicit_object_ref` reason
  it was opened with; one `repair_required` now carries each candidate's
  field token budget overruns beside its form and length findings, as the
  tool description always said; every Maintain and Apply receipt names its
  Volumes with their paths in `delivered_volumes`, as Overview did; the Host
  capacity verdict is cleared by a later confirmed complete delivery of a
  scope that large, so a reload the Host itself stopped no longer keeps a
  long-lived server session source-bound; the delivery contract names the
  two cursor-failure tokens (`overview_snapshot_changed`,
  `overview_session_unavailable_restart_required`).
- `aoci scope rule add` accepts repeated `--pattern` flags before the first
  scan, for `--action exclude --pattern-kind directory` only: a project that
  defers several modules adds every exclusion in one validated edit instead of
  one command per directory. The rule ID argument prefixes a stable per-directory
  ID, the batch shares the first scan's lock, and an existing Baseline refuses
  it, so scanned repositories keep the Scope Change workflow. The Locale upgrade
  that rewrites team configuration now saves through CAS, so it cannot
  overwrite a concurrent policy edit. (dayebishouji, #167, refs #54)
- Every command AOCI hands a Host to run names its repository: `next_commands`
  from Maintain and Apply, the Guide's commands, onboarding's continuation,
  and the exact command an `interaction_required` answer prints all carry
  `--repo <root>` beside the absolute binary. A session that starts above or
  beside the repository, as a multi-repository Host session does, used to get
  commands that resolved the wrong tree, or none, when run from its own shell.
- Overview continuation checks every governed source through the fingerprint
  cache that scan and Maintain already trust, one stat per unchanged file
  instead of one read, and the Safe Inventory it rebuilds takes untracked
  paths from the status listing it already runs, one git process fewer on
  every governance call. Both matter most on Windows, where a 12-Chunk session
  start spent most of its server time rereading sources (#127, #150). A
  same-size rewrite that also restores the mtime is now unseen by the guard
  exactly as governance would miss it.
- The starter Meta names the neutral section root: one comment line says that
  `/<repository>` stands for the checkout holding the index, so a reader that
  has only the index file knows where `===/<repository>/docs/===` points.
- `aoci index relocate` gives an older index the same shape: it rewrites the
  recorded section roots to `/<repository>` and adds that Meta line, as one
  receipted transaction over Meta, Code Volume, and Baseline that running the
  command again resumes after a crash. This repository's own index now reads
  that way.
- `init --agent` on a clone no longer rewrites the committed Baseline for a
  host configuration Git ignores; init records only what scan would.
- `scope activate --reviewed-by <identity>` records the Observe review the
  activation would otherwise refuse on, over the paths the planner names, so a
  merge that changed both the rules and Observe files no longer waits on two
  commands that each wait for the other.
- Every governance call resolves the commit it binds from the files git keeps
  (a loose or packed ref, a detached HEAD, a linked worktree) and asks git only
  for a shape it does not understand: one process fewer per call.
- The capability manifest advertises `sqlite_schema_evidence` and lists
  Migration rollback and Bootstrap rollback among the terminal-only actions the
  interaction contract already reserved.
- `scripts/blackbox/ledger_timings.py` takes the index source count from any
  Ledger event that carries one, not only `check`.
- `docs/getting-started.md` says what a teammate does on a repository that
  already has an index, and `docs/mongodb-collection-evidence-profile.md`
  records the proposed MongoDB collection profile from #135 (#166).

## v0.2.0-rc1

The first 0.2.0 candidate: the speed work, the one-call closing, and
host-dialog approval, with the Legacy single-file write path retired. An entry
that changes a persisted preimage names the binary every machine then needs.

Upgrading from 0.1.x:

- A Legacy single-file index, an `aoci.txt` that carries its own Header and
  Entries, is read-only apart from a Managed Scope transaction;
  `aoci cognition onboard` migrates it.
- A tracked module named `logs` or `run` becomes a Missing Entry, because
  neither name is a built-in exclusion any more.
- The `aoci baseline scope` commands are gone; `aoci scope` covers them. A
  `baseline scope` transaction 0.1.x left pending is resumed with 0.1.x
  before the upgrade; this release reads its intent as an invalid scope
  receipt, which blocks the repository until it is moved out of
  `.aoci/transactions`.
- A repository initialized by this release uses `sensitive_name_rules` v2 and
  may declare a SQLite source. A 0.1.x binary answers such a repository with
  `scope_change_required` or refuses the declaration, so every machine that
  maintains it needs this release.

Changes:

- The Whole-Index maximum no longer refuses anything. An index may be read
  outside an Agent's context window, so its total size only names the budget
  status (`healthy`, `near_budget`, `warning`, `exceeded`): an Entry Apply, a
  Scope Change, `check`, the Guide, and `cognition_optimization` no longer
  stop when the Whole-Index passes `max_tokens`, and `scope status` no longer
  reports `cognition_compression_required`. In enforce mode the R and S limits
  still return an Entry over its limit to the model, and the Guide and
  `next_commands` for that stop now name the band
  (`scope budget set --policy-file {policy_file}`) instead of `--max-tokens`.
  No configuration or Baseline byte changes, so no repository needs a Scope
  Change; a 0.1.x binary still enforces the maximum on the same configuration.
- After a merge, a Code or Database Volume whose bytes no longer match the
  Baseline is restored together with the Root, every other Volume, and
  `.aoci/baseline.json` from one commit. The repair action of
  `code_volume_unbaselined` and `database_volume_unbaselined` used to say
  "restore them": restoring a Code Volume alone matched its own Baseline
  record while the Baseline still bound the other branch's sources, so an
  Entry that branch had re-authored went back to its older text and Maintain
  reported the repository aligned. Restored as one set, Maintain returns every
  source or table the restored Entries do not describe, after any Scope
  Change, Locale switch, or Observe review it names first. These two findings
  and `meta_volume_baseline_drift` no longer suggest re-establishing cognition
  through a Scope Change, because a Scope Change cannot rebaseline a formal
  Volume; `root_volume_baseline_drift` names it only for the Root an older
  Database Bootstrap left, the one Root drift a Scope Change reconciles.
  v0.1.x prints the old wording for every Volume; follow this one.
- Every batch of a `cognition_optimization` pass reports the floored S
  maximum. Since #146 only the batch that starts a pass carried an
  `s_max_tokens` floored by the Meta's S quota; the current batch delivered
  again and every later batch fell back to the machine default, under-reporting
  the limit Apply enforces wherever the Meta declares a looser quota. No
  identity or batch cut changes.
- `aoci config set locale` works on a Volumes v1 repository. It used to be
  refused once the index existed, so a repository created in one Locale
  could not move to the other without being rebuilt. The switch is one
  resumable transaction over the Root's `#Locale` line, the team
  configuration, and the Baseline record of the Root; the Meta, Code, and
  Database Volumes are guards and keep their bytes, so no Entry is rewritten.
  Locale is prospective: existing Entries keep their language, Entries
  created or updated afterwards use the new one, and the Maintain contract
  says so. A crash leaves `locale-<id>.json` under `.aoci/transactions`,
  which the same command resumes while every other command waits; a Root
  whose `#Locale` disagrees with the configured `locale` is the governance
  finding `root_locale_mismatch`, repaired by the same command; an absent
  team file takes the Root's explicit marker as the project Locale.
  `init --locale` on an existing Volumes repository points to this command.
  Ported from dignfei's Locale-switch transaction in #28 (tracked in #34)
  onto the Volumes layout.
- The managed AGENTS block says what to do once cognition is reliable: use
  it as the repository-level system context by default, read only the
  source, tests, configuration, and contracts the task directly needs, and
  widen that evidence only when a specific missing fact could change the
  answer; AOCI never replaces direct source evidence for the objects being
  changed. One sentence in both locales, under "Establishing, generating,
  and restoring cognition"; the rendered `AGENTS.md` and its golden follow.
  Condensed from dignfei's AOCI-first reading wording in #28 (tracked in
  #34); the runtime rules are unchanged.
- `verify`, `check`, and `status` on a Volumes repository tell a person
  what is misaligned and what to do next. `verify` opens with the verdict
  (`Governance: aligned — 6 Entries cover 6 index-role sources`, or the
  result and its finding count), then lists Missing, Stale, Orphan,
  Unbaselined, and review-pending Observe paths one per line, any other
  actionable finding, and a `Next:` line naming the command or Agent action
  that clears it; `check` prints the same lists under its verdict; `status`
  adds one `Governance:` line with the result and the drift counts, computed
  from the same governance facts through the fingerprint cache without
  saving it, and `status --json` carries them under `governance`. Until now
  the Volumes branch of `verify` printed "candidate structure is valid" and
  three hashes before exiting 1, `check` printed a token and a count, and
  `status` said nothing about alignment, so the paths behind a finding were
  reachable only through `--json`. The `init` Scope Proposal line renders its
  largest directories as text (`./ (index 2, observe 0, exclude 0)`) instead
  of Go struct syntax, `scan` says "one Maintain round" when it means one,
  and `docs/getting-started.md` says that `init`'s own files count among the
  index files `scan` reports and which formal assets to commit.
- A declared, enabled database source counts in governance before its
  Database Volume exists. The absent-Volume branch of the shared governance
  facts assessed no sources at all, so a repository could run `database
  source add`, never snapshot it, and stay aligned: verify, check, Maintain,
  and Guide all said so while `database cognition status` alone said
  `snapshot_or_repair_evidence`. Now that source is an `evidence_unavailable`
  finding, the verdict is `evidence_required` with
  `snapshot_or_repair_evidence` as the next action (Maintain stops with the
  snapshot and accept commands), and accepted Evidence with the Volume still
  absent routes to `bootstrap_database_cognition`, which `baseline accept`
  runs itself under `automation.mode=auto`. Bootstrap needs only Code
  governance, so the verdict never blocks the command that clears it; a
  disabled source and an engine without a collector stay informational.
  Found on the SQLite walk-through, which also fixed what a person sees on
  that path: the `unsupported_catalog_feature` error names the operation and
  the table (`operation=catalog_query_sqlite_check, object=t`), `database
  source --help` names SQLite, and the aligned verdict counts Database
  Entries (`6 Code Entries cover 6 index-role sources; 2 Database Entries
  are bound to accepted Evidence`).
- The Legacy-to-Volumes migration walk-through, step by step from
  `docs/upgrading.md`, now reads right for a person. `verify`, `check`, and
  `status` on a Legacy repository say that the layout is read-only since
  0.2.0 and name `aoci cognition onboard start --json`; until now they said
  aligned and ready to commit, and verify's S-coverage note sent the reader
  to `cognition_optimization`, which refuses on that layout (the Legacy
  variant of the note now points past the migration). `cognition onboard
  start` and `next` print the next command under their human output instead
  of a next-action token alone, and `onboard prepare` prints what will be
  written, the terminal command with its phrase, the MCP-dialog route, and
  the apply command instead of the session JSON. The guide itself was wrong
  about one spelling: a completed mapping record's `review_status` and an
  authoring task's `status` are `reviewed` (the template starts them at
  `pending`), not `semantic_reviewed`; a host that followed the guide
  literally stopped at `migration_authoring_task_status_invalid`.
- A Managed Scope change that takes a file out of the Index now says what
  it leaves behind. The walk-through of 2026-11-01 approved "1 files losing
  Index coverage" in the host dialog, `scope apply` said applied, and
  verify, check, and Maintain then stood blocked on the file's Entry, which
  the change had turned into an orphan without a word; retiring cognition
  takes a reviewed candidate set, so the Entry is not removed, but `scope
  apply` (and `activate`, `resume`, `rollback`) now prints the orphaned
  Entries and the `aoci remove-entry --path` or `aoci_remove_entry` step
  that clears them. The approval summary reads "1 file losing Index
  coverage" for one file, the orphan heading verify prints covers a file
  that left the Index role, and `scope rule add`, `update`, `remove`,
  `reset`, and `scope explain` without their argument say which argument
  is missing instead of cobra's "accepts 1 arg(s), received 0".
- A person approves in a terminal by reading what the change does and
  answering `yes`. Every terminal confirmation (`scope approve`, `scope
  safety approve`, `cognition bootstrap approve` and `rollback`, `cognition
  migration approve`, `rollback`, and `reversal approve`) used to demand a
  phrase such as `APPROVE MIGRATION <64-hex digest>` typed exactly, which
  proved nothing the digest-bound approval record does not and was
  incomprehensible to anyone new to a terminal. The prompt now says in plain
  words what approving writes or restores, `yes` in any case approves,
  Enter or anything else rejects with "nothing was changed" and the next
  step, and `--actor` defaults to `human-operator`, so the approve and apply
  commands a paused `scope activate` or `onboard prepare` prints run as
  printed with no `<id>` to replace. The human output puts the host dialog
  first, when the team admits it, and the terminal second. The
  `aoci-host-interaction/v1` contract keeps its shape; `confirmation_phrase`
  is now the word `yes`. Non-TTY callers, piped input, and `--yes` are
  refused as before.
- The final `aoci_update_entry` batch carries its own terminal proof. The
  Apply that brought the last batch to aligned used to prescribe Verify,
  Aggregate Check, and Guide as three more calls whose only purpose was to
  re-derive what that Apply had just computed. It now returns
  `terminal_proof` (`terminal-proof/v1`): the governance result, `aligned`,
  `structure_valid`, `check_passed` (Aggregate Check's verdict),
  `guide_complete` and `guide_next_action` (the Guide's), the composite
  identity, and the actionable findings, computed once from the governance
  fact set all three commands share. The next_action says the cognition
  closing is complete; `next_commands` no longer lists the three commands,
  and `aoci check` stays the CI gate. The shared facts rule over the
  write-side inspector: an Apply whose repository still holds a blocker,
  such as a Database Volume without accepted Evidence, answers
  `aligned=false` with the finding instead of the aligned the inspector
  alone used to claim. The runtime rules, the Maintain tool description, the
  init automation hint, the refresh-ready and observe-review messages, the
  Volumes and refresh specs, and the docs say the same; scenario N1 now pins
  the proof and checks that it agrees with the three CLI commands.
- Orphan Entries are dropped in the update batch. A Code orphan, an Entry
  whose file is gone or left the Index role, used to stop Maintain
  (`explicit_orphan_remove_or_resolve_blocker`) until the Agent removed each
  one with its own `aoci_remove_entry` call and called Maintain again: a
  rename of N files cost N+1 extra calls. Maintain now issues the batch with
  the orphans listed under `orphan_remove_candidates`, and `aoci_update_entry`
  takes an additive `removals` array (each item the path as listed) that
  drops them in the same transaction as the Entries it writes; with nothing
  to author, Maintain answers `remove_orphans_in_update_batch` and one call
  with removals alone closes them. A removal that is not a reported orphan
  is the `repair_required` finding `removal_target_not_orphan` (an unindexed
  path `removal_target_missing`) with zero writes. Verify, Check, and Guide
  report a Code orphan as `authoring_required`; a parallel sibling's applied
  record replays the removal; `aoci_remove_entry` still removes one orphan on
  its own, and a Database orphan still goes through it. Scenario B5 now
  removes the orphan in the batch and refuses a live Entry.
- The Observe review rides with the update batch. When Observe evidence
  (tests, lockfiles, fixtures) moved since the Baseline, Maintain used to
  stop with `review_observed_evidence` until the Agent called
  `intent=observe_review` and then Maintain again: two extra calls on the
  most common iteration, a source change with its test. Under a posture that
  lets the model acknowledge, and when there is a batch to issue, Maintain
  now answers `authoring_required` with the batch and the `observe_review`
  listing, whose `confirm_request` names the batch itself, and
  `aoci_update_entry` takes an additive `observe_review: {review_digest,
  reviewed_by}` that records the review through the same Scope transaction
  before the Entries are written, reported beside the outcome. A digest the
  current list no longer has is the zero-write `repair_required` finding
  `observe_review_stale` with the current listing in
  `observe_review_current`; nothing pending is a no-op. A review posture, a
  listing too long for the transport, a pending Scope Change, and a
  test-only change with nothing to author keep the stop and the
  `intent=observe_review` route, which stays. Scenario N2 now drives the
  batch with the review.
- The real-repository harness reports the two numbers a user waits on:
  `first_build.rounds` and `calls_to_closing`, every MCP call from the first
  Maintain to the Apply whose `terminal_proof` reports aligned, for the first
  build and for the update wave; it drops orphans through `removals` and
  confirms a pending Observe review through the batch, and it stops at that
  Apply instead of calling Maintain once more. On RuoYi (512 Entries) a
  first build is 15 rounds and 30 calls, a 60-file update wave 3 rounds and
  6 calls, with no command to run afterwards.
- Parallel batches are offered as the first-build lever. `aoci scan` says
  what parallel Agent sessions make of its estimate: under the team setting
  `code_cognition_parallel_batches`, the rounds each session takes, measured
  with the cut Maintain makes for that many siblings (`parallel_batches` and
  `parallel_rounds` under `--json`); at the default of one session, what
  four would take and the `config set` that turns it on. A Maintain that
  lists siblings carries one instruction line: hand each to its own Agent
  session, which fetches it by `batch_id`, authors, and applies it, and call
  Maintain again once every sibling is applied. Under a host whose
  subagents share the session's MCP server, a sibling fetched by `batch_id`
  alone carries only the contract's reference, so the line asks each
  subagent for `include_instructions: true`, which returns the complete
  authoring contract with its batch.
- A change to Observe evidence alone closes in two calls. When the
  `observe_review` acknowledgement leaves the repository aligned, its result
  carries the same `terminal_proof` a final Apply does and `next_action`
  `none`, instead of asking for one more Maintain that would only say
  aligned.
- A second `aoci cognition onboard apply` of a completed onboarding answers
  with the result it recorded. It used to record the approval again, set the
  session back to `apply_pending`, and then fail on the recorded
  `apply-result.json` with `onboarding_artifact_conflict`, leaving a completed
  session that claimed an apply was still pending; a session an older binary
  left that way is put back to applied.
- The database acceptance command Maintain returns for `evidence_required`
  runs as printed once filled: it now reads `database baseline accept
  --source {source} --snapshot-sha {snapshot_sha} --json`, where it used to
  lack the required `--snapshot-sha` and was refused. `aoci database
  snapshot` prints the accept command with its digest filled in, the Guide at
  `evidence_required` carries the snapshot and accept commands and names the
  sources that owe Evidence, the status page suggests the snapshot, and the
  `Next:` line of verify and check names `--source` instead of a positional
  argument. A database command without `--source` names the declared
  sources instead of cobra's English `required flag(s) "source" not set`.
- `aoci cognition onboard apply` carries its terminal proof when it leaves the
  repository aligned: it returns `terminal_proof` (the same
  `terminal-proof/v1` the final update batch carries) and no `next_commands`,
  and `onboard status` of a completed session names nothing to run. A session
  that still has governance work names the Guide. Every Legacy repository that
  moves to 0.2 passes this step once. The Legacy migration drill checks the
  proof and cross-checks it against the three CLI readers.
- `aoci init` on a fresh repository says what the first build costs
  before the first scan, the moment a narrower scope is still free: how
  many index files need an Entry, about how many Maintain rounds that takes,
  and what four parallel Agent sessions would make of it; from 20 rounds up
  it prints the exclusion example `scan --dry-run` prints. After the first
  scan, excluding a file that has no Entry yet is a coverage reduction a
  person approves, so the cost is worth reading before roles freeze. A
  one-file estimate reads "1 index file needs an Entry".
- `aoci --help` lists the five everyday commands first (`init`, `scan`,
  `mcp`, `verify`, `check`) under Everyday Commands and the rest under
  Additional Commands, and `aoci scope --help` sorts its seventeen
  subcommands into Policy, Inspect, and Transactions; the group titles are
  locale text assets like every other help string. `docs/getting-started.md`
  is rewritten as the first week in three steps: install and initialize,
  connect the Agent and build the index, keep it aligned.
- A non-Git container root reads each child Git repository through its own
  Git (#54): a directory below the root that holds a `.git` entry is no longer
  walked; its tracked, non-ignored untracked, and ignored paths come from
  `git ls-files` under the same hardened command and boundary checks as a root
  repository, so the child's `.gitignore` holds and a submodule inside it
  stays a boundary. Paths outside any child keep the name-only traversal, the
  container stays a non-Git root, and the Safe Inventory gains the additive
  `child_repositories` and `child_repository_roots` facts. A container indexed
  before this version sees its child-ignored files leave the inventory at the
  next `scan`.
- Incremental Overview delivery (L5) is implemented. `aoci_overview` takes
  `delta_since`, the `scope_identity` of the delivery the Host holds: after a
  passing Attestation and a probe pass over the current identity, the server
  answers `delivery_mode=delta` (or `chunked_delta`) with only the objects
  changed or added since that body, at their current ordinals, the removed
  identities in Metadata, and a Challenge drawn from the delivered objects
  that still echoes the complete identity facts; a passing delta Attestation
  re-anchors the base and a partial or failed one drops it; an unchanged base
  answers an empty delta without a proof. Without a base in the process, an
  unreliable base, a pending `context_compaction`, no probe pass, a delta
  past half the objects, or a delivery the server cannot retain, the call
  answers the complete scope with a named `fallback_reason`. The capability
  manifest lists `overview_delta`; scenario group M (six scenarios) drives it
  through the binary, and two conformance checks pin that `delta_since` is
  refused with `check_only` or a cursor.
- Spec: incremental Overview delivery (L5) was specified in the delivery
  contract first: an ordinary `aoci_overview` carrying
  `delta_since=<scope_identity>`, after a passing Attestation and a probe
  pass over the current identity, delivers only the objects changed, added,
  or removed since that body under the same framing and Chunk rules, is
  attested over exactly that delta, re-anchors on a pass and drops the base
  on a partial or failed Attestation, and answers the complete scope with a
  named `fallback_reason` without a base in the process, without the probe
  pass, during a compaction reload, or past half the objects; the
  conformance checks the implementation must ship are listed.
- Parallel current batches (L4) are implemented. Under the new team key
  `code_cognition_parallel_batches` (absent or 1 is the one-batch flow, byte
  for byte; ceiling 4; `config set` validates it; the capability manifest
  lists `parallel_batches`) one logical plan keeps up to N sibling batches
  outstanding: Maintain delivers the first as the current batch and lists the
  others under `code_plan.siblings`, `aoci_maintain` takes a sibling's
  `batch_id` and delivers it whole, and `aoci_update_entry` accepts the
  siblings in any order. A sibling's Apply is accepted when the plan preimage
  plus the applied siblings, replayed through the editor from the records
  each Apply leaves under `.aoci/drafts/code-cognition`, reproduce the
  current Code Volume; a second Apply arriving under the lock reprojects its
  Entries onto the first's postimage and succeeds. Any other change to the
  Volume, or to the Root, Meta, Database Volume or Scope identity, invalidates
  every outstanding sibling, and one target's source drift invalidates only
  the sibling holding it. `remaining` counts the targets no sibling holds.
  Scenario group L (six scenarios) and two conformance checks pin the
  contract's conformance list.
- The Legacy `baseline scope` refresh is gone: `aoci baseline scope plan`,
  `preview`, `approve`, `apply`, `status`, and `resume`, the
  `internal/scoperefresh` package, and the six `baseline-scope-*/v1` artifact
  versions, which the capability manifest and the release manifest no longer
  list (`baseline_scope_refresh` leaves the planner, apply, and lifecycle
  capabilities; `ordinary_legacy_scope_reduction` leaves the terminal-approval
  lists). Every repository with a Managed Scope Baseline has answered
  `baseline_scope_managed_scope_unsupported` since rc20 and `scope activate`
  establishes Managed Scope for one without it, so no working route is lost.
  A `scope-<id>.json` intent of the retired family left under
  `.aoci/transactions` reads as an invalid scope receipt; move it out.
- The repository's own index has quality floors. `scripts/check-index-quality.sh`
  takes `aoci --json index score` and holds it to
  `scripts/index-quality-floors.txt`: no violation in any of the nine
  dimensions, at most 8 percent of C7+ Entries without an S, a healthy
  Whole-Index budget. CI runs it on every push (`contracts-and-safety`), a
  closure runs it after governance, and the ladder records it as
  `index-quality`. A floor only tightens without a reason in the commit
  message.
- `index score` reads a Cognition Volumes repository. Its nine dimensions
  keep their names and JSON shape; on Volumes they are projected from the
  governance facts `verify` and `check` report, so coverage and freshness
  count the Code drift (a held source is reported, never counted), token is
  the Whole-Index budget, escale is the E scale audit, and Code and Database
  objects are judged under their own Meta dictionaries. The JSON adds
  `layout`, `volumes`, and `budget`; a Legacy score is byte for byte what it
  was. `status --deep` stays Legacy-only.
- A quarterly dependency review joins the run-by-name ladder
  (`dependency-review`, the new `quarterly` cadence, overdue after 92 days).
  `scripts/dependency-review.sh` is a read-only report: the go directive
  against go.dev, every direct Go module against the module proxy, the
  openGauss connector pin against the tags upstream publishes, every GitHub
  Action pin against its newest release and the commit its comment claims,
  and the open dependabot proposals. It upgrades nothing; a bump stays a
  decision taken with its gate.
- A Maintain round issues more candidates on the same transport budget
  (L3; #127 in part). Measured on real trees under the default 24 KiB budget,
  candidates a round before and after: RuoYi 22 to 28 on a process's first
  round and 41 after it, excalidraw 24 to 34 and 47, a 13,850-file tree 20 to
  26 and 39; a first build of RuoYi (512 targets) takes 15 rounds where it
  took 29, excalidraw (798 targets) 19 where it took 34, no round over the
  budget. Four changes to the response and none to what a batch
  binds: a Code candidate no longer repeats `batch_id` (the batch is
  `code_plan.batch_id`, which `aoci_update_entry.code_batch_id` already
  names; Database candidates keep theirs, and a reader of
  `candidates[].batch_id` for Code reads `code_plan.batch_id`); the authoring
  contract (`instructions`, `authoring_meta`) travels once per server process
  and refresh generation and later rounds carry `instructions_ref`, with the
  additive `aoci_maintain` input `include_instructions: true` bringing it
  back and a completed context-compaction reload bringing it back by itself;
  the governance block leaves the four per-asset records off the wire, which
  `cognition_receipt` and `code_plan` already carry; and the budget reserves
  `file_lines` and `expected_e` at the width they will have, taken from the
  fingerprint cache, instead of the widest form. A candidate now binds the
  digest the governance verdict's own snapshot holds instead of reading every
  target again each round. The Guide and the `scan` estimate project the
  first round's shape, so a later round in the same process may issue more
  than the Guide showed.
- Every governance call on a large repository is about three times faster
  (#127 in part; measured by the new `perf-track` contract, 13,850 files: a
  Maintain 3.8 s to 1.3 s, `verify` 3.6 s to 1.1 s, the Guide 3.8 s to 1.5 s;
  1,297 files: a Maintain 0.80 s to 0.59 s, `verify` 0.79 s to 0.42 s). Three causes, none of them the file reads
  everyone assumed: the Managed Scope policy was evaluated over the whole
  tree twice per call, once for the verdict and once more inside the
  business-source manifest, which now takes the state the verdict already
  loaded; glob rules were matched through the regular-expression engine, whose
  backtracking took half of every call on a starter policy (20 rules times
  every path), and are now matched by a token program judged against the
  regexp definition by a differential test over 100,000 pattern-path pairs
  and a fuzz target; and the curation profile re-read every candidate to
  classify it, and now takes the binary verdict and the line count from the
  fingerprint it already had. A stat cache under `.aoci/fingerprints.json`,
  git-ignored and outside every identity, answers an unchanged file by size
  and mtime under git's racily-clean rule; `AOCI_FINGERPRINT_CACHE=off`
  disables it, and the status page and `scan --dry-run` never write it.
- Spec: parallel current batches (L4) are specified in the Cognition Volumes
  contract: a team key
  `code_cognition_parallel_batches` (absent or 1 is today's flow, ceiling 4),
  sibling batches cut from one logical plan against one plan preimage and
  delivered whole by `batch_id`, an Apply preimage rule relaxed exactly to
  "the plan preimage or an applied sibling's postimage" and proven by
  replaying the applied receipts onto the preimage bytes, invalidation of
  every outstanding sibling by any non-sibling change, and the conformance
  checks the implementation must ship.
- Code drift of a Volumes repository is computed in one place,
  `volumegovernance.CodeDrift`, and every reader consumes it: Verify, Check,
  the Guide, Maintain, Overview, the post-Apply inspector that each
  `aoci_update_entry` result reads, and `scope status`. Before, `scope status`
  detected on its own with a trimmed set of walk options and counted held
  sources (empty, binary, oversize, unreadable, curation-excluded) as
  authoring targets, so a tree whose only Entry-less index files were images
  read `authoring_required` there and `aligned` everywhere else. Its `drift`
  now lists them as `skipped` and `curation_excluded`, its `authoring_targets`
  counts what Verify counts, and `drift_warnings` carries the detector's
  warnings. A contract test lists the files allowed to call the detector
  directly, each with its reason (the Legacy readers, the writer that binds
  the active business Baseline), so a new private reader fails the suite;
  two more pin `scope status` and the inspector to the projection on a tree
  with stale, missing, orphan, and held sources.
- Within one server process, a governance call over an unchanged tree no
  longer evaluates the Managed Scope policy or decodes the Baseline and the
  fingerprint cache again: the evaluation is remembered by a digest of every
  input (policy, walk options, curation exclusions, root layout, the walked
  paths), the two documents by the digest of their bytes, so a stale answer
  is impossible and the memo is bounded by the roots a process serves.
  13,850 files: a Maintain 1.09 s on a process's first call, 0.50 s once the
  process has seen the tree; an Overview check 0.27 s. `AOCI_PROCESS_MEMO=off` switches it
  off; `perf_calls.py` now times a third, steady Maintain, since the first
  one creates `.aoci/drafts` and the second therefore sees a new path.
- Black-box: `scripts/blackbox/perf_calls.py` times every governance call a
  user waits on (scan, cold and warm Maintain, Overview check, verify, check,
  Guide, status) against a tree's file count, and `realrepo.py` reports the
  wall time of each tool inside its authoring rounds and of the terminal
  proof; the `perf-track` ladder contract runs the former over five local
  clones from 700 to 13,850 files, so a performance change is read against
  the previous release's numbers rather than claimed.
- Black-box and CI: the conformance suite reports the four receipt-bound
  attestation checks as SKIP, counted but not failing, when the host
  repository is not governance-aligned, instead of four false reds on every
  dirty tree; the scenarios page probe retries a timed-out connection once;
  the PostgreSQL integration job binds a free loopback port instead of 5432;
  `fast-ci` runs on pushes to `v*-line` branches; `full-confidence` splits
  the 55-minute `linux-full` job into `linux-full` (the gate and coverage),
  `linux-blackbox` (suites, upgrade axis, migration drill), `linux-nightly`
  (longrun, fuzz) and `linux-bench`.
- `logs` and `run` are no longer built-in runtime exclusions (#158, the
  second finding). The built-in rule keeps only names that never denote
  source (#100), and both do: `internal/logs` is a package, `cmd/run` a
  command, yet through v0.1.1 every path component of either name was hard
  excluded with no door. Log, PID and socket files stay excluded by suffix,
  `pids` and the PM2 and database runtime names stay built in. New
  repositories exclude a root `logs/` or `run/` through `exclude_root_dirs`,
  which `init` writes; an existing repository keeps its lists and its scope
  identity, and a tracked module of either name becomes a Missing Entry after
  the upgrade, authored like any new source or kept out by adding the name
  to `exclude_dirs` and running `aoci scope activate`. A git-ignored `logs/`
  stays excluded as before.
- SQLite's explicit file source can collect read-only catalog Evidence for
  ordinary rowid tables, columns, primary/foreign keys, and basic indexes
  (Refs #83). Inspect, snapshot, verify, Baseline acceptance, and onboarding
  use the existing Evidence lifecycle, and an enabled SQLite source requires
  Evidence. Unsupported schema features fail closed. No MCP tool or Evidence
  JSON version changes. All hosts using SQLite need this release; 0.1.x
  releases reject the source declaration. The ncruces driver adds three
  release-linked modules without CGO. Read-only WAL collection may update
  SQLite's shared-memory coordination file.

- Built-in sensitive-name rules are a selectable set (#148). `v1` is the rule
  every release through v0.1.1 applied: `.env` and `.env.<name>`, named
  credential files, private keys, `secrets.*`. `v2` adds the shapes
  operational repositories use for credentials: a file name with an `env`
  component after the first (`prod.env`, `manager-login.env`,
  `api.env.local`) and a credential word (`credential`, `secret`,
  `password`, `passwd`, `apikey`, `token`, `api-key`, and their plurals) as a
  whole word of a data or configuration file name (`api-credentials.yaml`,
  `token.txt`, `passwords.json`). Under `v2` a name ending in `.example`,
  `.sample`, `.template`, or `.dist` is a template whatever precedes the
  suffix, a source file such as `tokenizer.go` is never
  matched, and a directory keeps the `v1` classification. The set is the
  team configuration key `sensitive_name_rules`: `init` persists `v2` for a
  new repository; an absent key is `v1` and keeps every existing
  repository's scope identity; `aoci config set sensitive_name_rules v2` on
  an initialized repository is a governed Scope Change whose coverage
  reduction `scope activate` pauses for approval; `aoci doctor` lists the
  indexed paths `v2` would take out. A repository that carries the key needs
  this release on every machine: an older binary evaluates it under `v1`
  and answers `scope_change_required`. The Safe Inventory summary gains
  `sensitive_name_rules`; no MCP tool name, input schema, or formal-asset
  format changes.
- Overview continuation reuses a guarded immutable delivery (#132, whloong).
  The first Volumes request runs the full governance assessment once, frames
  the body, and records a guard over its inputs: configuration, Baseline and
  Curation bytes, the composite CognitionSet identity, Safe Inventory
  membership and Git status, the rules identity and blockers, and every
  index and observe source's raw digest and size. Continuation re-checks the
  guard instead of repeating policy evaluation and rebuilding the body, and
  the proof halves reuse the same delivery. Such cursors start with `v2:`
  and are bound to the MCP Host session: drift answers
  `overview_snapshot_changed`; expiry, eviction, a foreign Host, or a process
  restart answers `overview_session_unavailable_restart_required`, and the
  Host starts again at Chunk 1. Database-enabled repositories, a pending
  scope change, source warnings, and a delivery the server cannot retain
  keep the live path with the reconstructable v1 cursor. The chunk receipt
  stays `overview-chunk-receipt/v1`; Volumes responses gain
  `_meta.aoci_work`; an attestation whose answers use `object` or
  `object_ref` is refused by schema with a message naming `object_identity`;
  the Ledger records the delivery and proof events.
- The Legacy single-file layout is read-only. Its authoring surfaces are
  retired: the `ai` command group and the model endpoint client (the `ai`
  configuration block is still read for compatibility and used by nothing),
  `index build`, `index update`, `index entries`, `index header
  draft|diff|apply`, `index agent plan|stage|header|curation`, `doctor --net`,
  and the Legacy drafting, prompt, workflow, and run-manifest packages. On a
  Legacy repository `aoci_maintain` stops with one finding whose cause starts
  with `legacy_read_only_migrate_required`,
  `next_action=migrate_legacy_repository`, and `next_commands` carrying
  `cognition onboard start --json` and the Guide; `aoci_update_entry`,
  `aoci_remove_entry`, `aoci_report`, `update-entry`, and `remove-entry`
  answer that token and write nothing; `index agent guide` returns a blocked
  guide at that stage, naming any pending transaction receipt and its
  closure; `config set locale` and `init --locale` refuse to change the
  Locale a Legacy index was written in. Reads (`verify`, `check`,
  `status --deep`, `index score`, `index inventory`, `index header show`,
  Overview, search, get_entries, header) and the Legacy-to-Volumes migration
  keep their contracts, and a Managed Scope transaction still retires an
  Entry by disposition or carries the source-bound Entry candidate a stale
  Legacy source needs. A pending `header-*.json` receipt from a Legacy Header
  write is closed with the 0.1.x binary that wrote it; unfinished Legacy
  draft runs are inert. The nine-tool MCP surface, input schemas, and
  formal-asset formats are unchanged; `docs/upgrading.md` has the operator
  notes.
- The engine kernel is importable: `github.com/aoci-spec/aoci-code/engine`.
  `Open` resolves a repository the way the CLI does; `Cognition`,
  `Overview`, `Governance`, and `Identity` project the loader, the delivery
  framer, and the shared governance facts, so a Host's confirmed
  `body_sha256` and the library's digest are one computation; `Connect`
  hosts the nine MCP tools in process over an in-memory transport and
  `ServeStdio` serves them as `aoci mcp` does. `Version` reports the
  build-injected or module version, which now lives in `internal/buildinfo`,
  the ldflags target of every build. `examples/engine-embed` shows the
  embedding, including the openGauss connector replace an importer must
  carry until that connector is published as a module. Contract:
  `spec/public/aoci-engine-library-v1.txt`. No tool, schema, or asset
  format changes.
- A context-compaction reload that cannot fit no longer loops (#114). The MCP
  server watches for a fresh complete delivery started under a pending
  `context_compaction` that is followed by another `context_compaction`
  before it was proven; that interruption is the Host-capacity verdict.
  From then on, in that server session, a fresh request for a scope at least
  that large, made while a compaction refresh is pending, answers
  `delivery_mode=capacity_stop` with
  `fallback_reason=host_context_capacity_exceeded`: no body, the refresh
  generation consumed with an uncertain receipt and the source-bound delivery
  guidance, so the task continues without an unqualified complete-system
  claim. Explicit requests with no compaction pending, smaller scopes, and
  chains the Host already holds still deliver; scoped reads never count; the
  verdict is never persisted. `check_only` gains `delivery_plan` (the whole
  chain's estimated tokens, framed-body bytes, and chunk count) and
  `host_capacity`. Overview Ledger events gain `delivery_chain_id`,
  `chunk_index`, `chunk_count`, `delivery_completed`, `refresh_reasons`, and
  `host_delivery_status`, plus `overview_delivery_interrupted` and
  `overview_capacity_stop` events. The runtime rules, the AGENTS block, the
  Codex post-compaction instruction, and the Overview description state the
  stop; no tool, input schema, or receipt format changes.
- `tools/list` is smaller, a cost every session pays on Hosts that load tool
  schemas up front.
  Descriptions keep what a tool does, when to call it, its write boundary, and
  every contract phrase the tests lock; the procedure they repeated stays in
  `aoci_rules`, the Guide, and the final Chunk's `attestation_prompt`. The
  Overview members `cognition_receipt` and `probe_answers` are listed as plain
  objects while calls are still validated against their closed shapes, so a
  malformed receipt or probe answer is refused exactly as before; the nested
  attestation field descriptions moved to the prompt they duplicated, and the
  single-Entry compatibility fields of `aoci_update_entry` share the `entries`
  item descriptions. The remove-entry description no longer sends a
  non-orphan decision to `aoci_report`, which records nothing since 0.2.0. No
  tool, field, type, or validation rule changes.
- The session contract `aoci_rules` returns is 55% smaller (en-US about
  18.4 KB to 8.3 KB, zh-CN 15.7 KB to 7.7 KB), the other text every session
  reads before its task. Each rule keeps its effect and every phrase and token
  the tests and the manifest lock; what goes is repetition (the ordinal
  definition, the per-reason compaction narrative, the semantic-count
  breakdown, the projection's compatibility notes) whose authority already sits
  in the attestation prompt, the Overview responses, and the specs. The items
  are renumbered 1 to 11. The prescribed success and failure sentences, the
  capacity stop, and every stop condition of a stopped write stay.
- A new production repository starts with thirteen more starter `observe`
  rules, so its first build stops authoring Entries for material that gives no
  system cognition: `third_party/` and `third-party/` trees, `*.svg`, public
  certificates (`*.crt`, `*.cer`; private keys were already a built-in
  sensitive exclusion), and the lockfiles `package-lock.json`, `yarn.lock`,
  `pnpm-lock.yaml`, `Cargo.lock`, `poetry.lock`, `Gemfile.lock`,
  `composer.lock`, and `go.sum`, whose manifests keep the index role. Like the
  first seven, `aoci init` persists them only when no config exists, so an
  existing repository's rules, roles, and scope identity do not change; the
  first seven keep their ids and orders. The lifecycle suite's lockfile
  characterization becomes an assertion that `package-lock.json` is observed
  and never an authoring candidate.
- Migrating a large Legacy index no longer takes hours. Since the Legacy layout
  is read-only, migration to Volumes is how every Legacy repository continues,
  and its mapping template compared each Entry's field atoms by rescanning every
  range, so its cost grew with the cube of the Entry count: one
  prepare-apply-status pass took 47 s at 1,000 Entries, and a 10,000-Entry run
  was still in the template after seven and a half hours. One indexed pass with
  the same attribution rules takes 2.6 s and 28 s; no mapping, receipt, or
  result changes. The nightly benchmark comparison now covers the 10,000-Entry
  migration too.
- A new index no longer publishes the machine it was written on (#76, first
  proposed in #81 by dayebishouji). The first
  directory section of a Code Volume (or Legacy index) recorded the author's
  absolute repository path, often with a user name, and every later section
  continued it into the committed file. A writer creating that first section
  now records the neutral root `/<repository>`; every other section continues
  under it. Readers need no change: no checkout can sit under that root, so it
  resolves the way a clone at another path resolves its author's root, and the
  readers of rc22 through v0.1.1 resolve it and their writers append under it
  the same way. A repository whose path the header grammar could not spell
  back is no longer refused for that reason. An existing index keeps the root
  it records; the format spec and troubleshooting notes say which indexes
  carry which root.
- A person can approve a protected change in the agent's window. Approvals
  used to need a terminal: people did not know they had to open one and type
  a phrase ending in a 64-character digest, and saying no left them with an
  error and no next step. `aoci_maintain` with `intent=human_approval` and
  `approval_request`
  (`kind=scope_change` with the preview a paused `scope activate` saved, or
  `kind=onboarding` for the prepared Bootstrap or Legacy Migration review)
  shows the change through MCP form elicitation, described by AOCI from the
  saved preview or envelope, and records the person's Approve or Reject with
  an optional note for the agent. Approve writes an approval bound exactly as
  a terminal approval is, under the new mechanism
  `host_elicitation_confirmation`, where `scope apply` or `onboard apply`
  reads it, and returns that command; nothing is applied. Reject writes
  nothing and says what to do next. A stale preview is never shown; a host
  without dialogs, a dismissed dialog, and a terminal-only repository get the
  terminal commands. `scope activate`, a non-terminal `scope approve`, and
  `onboard prepare` now carry the call as `host_dialog_request`. The terminal
  prompt says Enter rejects and, on a rejection, what to do next;
  `cognition migration approve` and `cognition bootstrap approve` gain
  `--out-file`. The team key `human_approval_channel` (`tty_or_host_dialog`
  by default, or `tty_only`) decides whether a dialog answer counts, judged
  when Apply starts a transaction and never on Resume; it enters no scope or
  authorization identity. A repository with `safe_inventory_high_risk_opt_in`
  keeps Scope Change approvals in the terminal, and Migration reversal, the
  Migration and Bootstrap rollbacks, and the high-risk pre-read approval stay
  terminal-only. The `aoci_maintain` input schema gains the
  `human_approval` intent and the optional `approval_request` object; the
  capability manifest gains `host_dialog`. An approval recorded in a dialog
  needs this release to apply.

- The Ledger says why a governed call ended where it did (#150). Maintain
  events wrote only `repair_required` or `error`, so waiting for authoring,
  waiting for an observe review, a refused candidate, and a recovery stop
  could not be told apart after the fact, and a failing `check` read as
  `result=ok` beside `exit_code=1`. Ledger schema 9 adds `governance_result`,
  `blocker`, `next_action`, `formal_writes_started`, and `batch_id` to
  Maintain, `update_entries_batch` (and `update_entries_batch_recover`, which
  reconciles Entries already in place), and `human_approval` events, and
  `check_passed` with the verdict to `check` and `verify`, whose `result` now
  only says the command ran. A refused candidate is recorded as
  `repair_required`. The fields are machine tokens; no source, Entry text, or
  connection detail is recorded, and no MCP response changes.
- A Host reviews changed Observe evidence without leaving MCP (#151). A
  Maintain blocked by `observed_pending` carries `observe_review`: each new,
  changed, or removed Observe path with the SHA-256 of its current bytes, a
  `review_digest` binding the complete list, and `confirm_request`, the exact
  `aoci_maintain` call that confirms it. After reading the files the Host
  calls `aoci_maintain` with `intent=observe_review` and
  `observe_review: {review_digest, reviewed_by}`. AOCI recomputes the list;
  when a listed file's bytes moved or the list changed, the call answers
  `status=stale` with the current listing and writes nothing. A current
  confirmation runs the transaction `scope acknowledge` runs, with the same
  Baseline, Ledger, CAS, Recovery, and approval rules, and answers
  `acknowledged` with the confirmed `review_digest`, the count, and
  `acknowledged_paths`; a posture that needs a person saves the preview under
  `.aoci/scope-change/` and answers `human_approval_required` with the dialog
  request and the terminal commands. A list longer than Maintain shows in full
  lists its leading items with `total` and `truncated` and has no MCP
  confirmation, since nothing may be confirmed unseen and the transaction
  acknowledges only the complete set; it keeps the `scope status` and
  `scope acknowledge` route. `scope acknowledge` is unchanged. The
  `aoci_maintain` input schema gains the `observe_review` intent and object;
  no tool is added and no formal-asset format changes.
- A final Volumes Apply whose Entries were already in place no longer calls
  the batch repeated. Resubmitting a stale Entry's identical text is a first
  submission that writes no formal bytes and advances the Baseline, yet
  `aoci update-entry` printed "Repeated batch" and the `aoci_update_entry`
  result's `next_action` named "the repeated final Volumes batch". Both now
  say the Entries were already in place; the `next_action` adds that they
  come from an earlier Apply or an unchanged resubmission and that the
  Baseline binds the current sources. Status, counts, `duplicate_applies`,
  and Ledger events are unchanged.
- The MCP server no longer writes the team configuration. Started on a
  repository whose configuration predates the Locale field, or that has a
  Legacy index and no configuration, it wrote `"locale": "zh-CN"` into
  `.aoci/config.json`, which drifted the bytes a migration envelope or Scope
  Change preview prepared before the server started is bound to, so that
  approval or Apply answered stale. The server now resolves the same `zh-CN`
  without writing it, and an ordinary CLI command still records it. A
  repository that already has its configuration, which `init` writes, sees
  no change.
- A compaction reload that the Host failed to confirm still reaches the
  capacity stop (#154, dayebishouji). A Host delivery confirmation with a
  wrong body hash, a wrong byte count, or no end marker answers
  `host_delivery_incomplete`, and that call also closed the open reload
  attempt, so the compaction that followed restarted the reload at Chunk 1
  instead of answering `capacity_stop`. An incomplete confirmation without a
  model proof half now leaves the attempt open; a model proof half, passing
  or failing, and a complete confirmation close it as before.
- `aoci status` reports an unreadable Baseline instead of a missing one
  (#153, dayebishouji). A corrupt `.aoci/baseline.json`, or a directory in
  its place, read as `baseline_exists=false` with exit 0 and a hint to create
  a Baseline. It now exits 2 with the error envelope under `--json` and a
  message, in the repository's Locale, that names the file, says it was left
  unchanged, and asks for it to be inspected before it is rebuilt. A missing
  Baseline is still a successful status result.
- A SQLite source can be declared (#109, dayebishouji; first slice of #83).
  `aoci database source add --engine sqlite --path data/app.db` saves one
  explicit file, relative to the repository root or absolute, in the `main`
  namespace, with no database name and no credential environment variable;
  URI filenames, `:memory:`, and server-only fields are refused; the
  read-only collector above opens the file. Governance, Database Cognition
  Bootstrap, the policy-bound auto check, Database Entry removal, and
  onboarding collection wait for Evidence only from sources a collector
  exists for, and Verify, Check, and Guide report a source whose engine has
  no collector as the informational `database_source_engine_not_implemented`. The
  team configuration's `database` and `credential_env` fields become
  `omitempty`: a SQLite declaration writes neither, and a server declaration
  is written exactly as before.
- The MCP server runs on go-sdk 1.8.0 (#66). The SDK's newer `2026-07-28`
  revision removes the `initialize` handshake and blocks the server-initiated
  elicitation the host-dialog approval uses, so a client offering it in
  `initialize` is answered with `2025-11-25`. On the wire, `tools/list` adds
  `ttlMs: 0` and `cacheScope: public`, an unknown
  method answers `-32601` instead of code 0, and one inbound frame is bounded
  at 16 MiB. The release binary gains one module, `golang.org/x/time` v0.15.0
  (BSD-3-Clause, from the Go project); `THIRD-PARTY-NOTICES` lists it.
- The MCP server serves the sessionless `2026-07-28` revision (#66). A client
  on it sends its revision, client information, and capabilities in every
  request's `_meta` and may start with `server/discover`; the `initialize`
  handshake still answers at most `2025-11-25`, and older clients are served
  as before. That revision forbids a server's own requests, so the host-dialog
  approval travels as an input request there: the first
  `aoci_maintain intent=human_approval` call returns the form and a
  `requestState` and writes nothing, and the client calls again with the
  person's answer beside that state. An answer beside any other state is
  `stale` and records nothing, and an accepted form without approve or reject
  is `dismissed`; earlier revisions keep the server's own elicitation request.
  The capability manifest's `mcp_protocol` becomes `2026-07-28` and the new
  `mcp_protocols` lists the five negotiated revisions. The conformance suite
  gains a sessionless lane and the scenarios a sessionless dialog.
- `aoci init` under an existing configuration with no index starts the
  Volume-first layout. It used to write the Legacy minimal skeleton there, for
  example after the aoci files were deleted to start over or under a
  configuration written before `init`, and with the Legacy layout read-only
  the Guide could only route that empty index to a migration. The
  configuration's own settings stay as they were. Only a custom `index_path`,
  which cannot hold a Volumes Root, still gets the Legacy skeleton.
- The Legacy-to-Volumes migration is drilled end to end. `make
  legacy-migration` has the v0.1.0-rc22 release build and align a Legacy
  repository in en-US and one in zh-CN; the binary under test then migrates
  each through onboarding, running only the commands each result names, with
  the approval given in the host dialog, and Verify, Check, and the Guide must
  report the result aligned with every Code Entry carried byte for byte. The
  full-confidence line runs it on every trigger, and `mcp_upgrade.py --fetch
  <tag>` caches one checksum-verified release binary for it.
- A Legacy migration can be followed from its own output. Under `--json` each
  `cognition onboard` result names its continuation in `next_commands`, bound
  to the running binary: the batch command, the receipt command, for a
  Migration the mapping template over the session's own Plan and Snapshot and
  then Preview, then Prepare, and after an Apply that leaves governance work,
  the Guide. A batch with tasks carries `completion_template`, the receipt
  that completes it. A Migration's v1 receipt was refused for carrying the
  `batch_id` that `next` printed; it may now name the batch it completes, and
  a receipt that does not fit is refused as
  `onboarding_completion_contract_mismatch field=<field>`. `cognition
  migration mapping template` gains `--out-file`, which writes the template to
  a new file instead of through a shell redirect that could re-encode it, and
  `docs/upgrading.md` walks through the migration, the candidate and mapping
  files included. Existing fields keep their shape.
- A deletion-only incremental Overview proves itself (#164, dayebishouji).
  A delta that only removes Entries, with Root and Meta unchanged, delivers
  no Entry, so its Challenge has no ordinal; the empty answer list graded as
  zero correct, failed, dropped the retained base, and sent the next
  Overview back to a complete delivery. It now passes on an empty answer
  list with zero reported Entries once delivery is confirmed and governance
  is aligned, and the next delta starts from the new base.
- `database inventory`, `database evidence bundle`, and `database baseline
  accept` refuse a snapshot saved for a replaced source selection (#165,
  dayebishouji). After `database source add --replace` changed what a
  source selects, the old snapshot still answered inventory and the bundle,
  and accept wrote it as the Baseline under the current source ID. The three
  commands now answer `database_snapshot_selection_mismatch` and ask for a
  new snapshot; a refused accept writes no Baseline.
- Update `golang.org/x/sys` to 0.49.0 and the pinned `setup-node` 7.1.0,
  `upload-artifact` 7.0.2, and `goreleaser-action` 7.3.0 Actions (#128,
  #129, #130, #131). The release module set is the same 26 modules and the
  `x/sys` license text is byte-identical. `setup-node` crosses three major
  versions whose breaking changes concern automatic package-manager caching,
  which a repository without a root `package.json` never triggers.
- Update the PostgreSQL driver `github.com/jackc/pgx/v5` to 5.12.0 and the
  SQLite collector's `github.com/ncruces/go-sqlite3` to 0.36.0 (SQLite
  3.54.1). They move `puddle` to 2.2.3, `go-sqlite3-wasm` to 6.4.35401, and
  `golang.org/x/crypto`, `x/sync`, and `x/text` to 0.58.0, 0.24.0, and
  0.43.0; the pinned `download-artifact` moves to 8.0.2. pgx 5.12.0 fixes
  GHSA-95fj-3fxw-g62g: from 5.9.0, a server could skip the authentication
  that `require_auth` or `channel_binding=require` demanded, so a PostgreSQL
  source relying on those without `sslmode=verify-full` could be answered by
  an impersonating server. AOCI sends only fixed catalog queries, so the
  exposure was a forged snapshot, not business data. GHSA-j38q-h3ph-jjpq
  does not reach AOCI, which never sends simple-protocol batches. The release
  module set is the same 26 modules, every license text is byte-identical,
  and the license gate binds the SQLite translation's MIT-0 text to
  6.4.35401.

## v0.1.1

A security update of the PostgreSQL driver. Nothing else changes: the Go
toolchain, the other dependencies, the MCP tool surface, input schemas,
formal-asset formats, and scope identities are those of v0.1.0, and a
repository aligned under v0.1.0 stays aligned. Upgrade if a PostgreSQL
source's connection string uses `require_auth` or `channel_binding=require`
without `sslmode=verify-full`; MySQL and openGauss sources do not use this
driver.

- Update the PostgreSQL driver `github.com/jackc/pgx/v5` to 5.12.0, which
  moves `github.com/jackc/puddle/v2` to 2.2.3. pgx 5.12.0 fixes
  GHSA-95fj-3fxw-g62g: from 5.9.0, a server could skip the authentication that
  `require_auth` or `channel_binding=require` demanded, so a PostgreSQL source
  relying on those without `sslmode=verify-full` could be answered by an
  impersonating server. AOCI sends only fixed catalog queries, so the exposure
  was a forged snapshot, not business data. GHSA-j38q-h3ph-jjpq does not reach
  AOCI, which never sends simple-protocol batches. The release module set is
  the same 22 modules, and both license texts are byte-identical.
- Known issue, unchanged from v0.1.0: running `aoci cognition onboard apply`
  again on an onboarding that already completed writes the session back to
  `apply_pending`, then answers `onboarding_artifact_conflict`. The formal
  assets and the Baseline are untouched, and Verify, Check, and the Guide
  still report aligned; only the transaction and approval states that
  `cognition onboard status` reads from `.aoci/onboarding/active.json`
  disagree. Run Apply once. The v0.2.0 line returns the recorded result
  instead and repairs a session left this way.

## v0.1.0

The first release. It promotes v0.1.0-rc23 unchanged: the product code,
dependencies, Go toolchain, MCP tool surface, input schemas, formal-asset
formats, and scope identities are those of `592e90c`, released as rc23 on
2026-10-29 and soaked since then. The soak found one defect, listed below as
a known issue. It is not fixed here, so the release stays the build that was
soaked. The 23 candidate sections below record how it got here.

- The release is no longer a candidate. The GitHub Release is published as the
  latest release rather than a pre-release; the version pointers in the
  READMEs, `docs/install.md`, `docs/supply-chain.md`, and NOTICE name `v0.1.0`;
  and the release workflow's dispatch default moves with them.
- No behavior change. A repository aligned under rc23 stays aligned, and the
  upgrade axis orders v0.1.0 after every candidate.
- Known issue: running `aoci cognition onboard apply` again on an onboarding
  that already completed writes the session back to `apply_pending`, then
  answers `onboarding_artifact_conflict`. The formal assets and the Baseline
  are untouched, and Verify, Check, and the Guide still report aligned; only
  the transaction and approval states that `cognition onboard status` reads
  from `.aoci/onboarding/active.json` disagree. Run Apply once. The v0.2.0
  line returns the recorded result instead and repairs a session left this
  way.

## v0.1.0-rc23

The rc22 soak's one finding: a Managed Scope rule could reach a formal
Volume and leave the repository with no command that moved it. Formal assets
are now outside policy. No MCP tool name, input schema, formal-asset format,
or scope identity changes.

- A scope rule that reached a formal Volume no longer deadlocks Managed Scope
  (#158, Loren-0101). A rule could give `aoci.code.txt` the observe role, and
  the Baseline then carried the Volume as Observe evidence that status, the
  Guide, and a Scope Change Plan each read differently: the Guide reported it
  `observed_removed`, `scope acknowledge` answered
  `observed_evidence_review_not_pending`, and every `scope preview` answered
  `observed_evidence_review_required`, with no command that moved the
  repository. Formal assets are now outside policy: evaluation gives the Root
  and its declared Volumes the index role whatever rules match them (a
  git-hidden one still stops `scan`), the three readers strip them through one
  projection, a Volume's Baseline record carries the index role however it was
  recorded, and `scope rule add` or `update` refuses an exact file rule naming
  one as `managed_scope_rule_targets_formal_asset` (switching such a rule
  off is allowed). A repository already in that state is aligned again on
  upgrade, and its next Scope Change writes the role back. No identity, tool,
  schema, or format changes.
- The pre-tag audit of that fix caught two readers it had missed. The pin is
  decided by the Root marker, so it never reaches a Legacy index file: there
  `aoci.txt` is an ordinary rule-governed candidate whose Entry Maintain never
  plans, and pinning it left an rc22-aligned Legacy repository with a custom
  profile or a `*.txt` rule answering `managed_scope_authoring_candidate_required`
  for its own index with no command that cleared it. The post-Apply alignment
  inspector that every `aoci_update_entry` result reads now takes the same
  projection as status and the Guide, so a Root or Meta record a rule once
  observed no longer makes each batch report `observed_removed` while
  governance says aligned.

## v0.1.0-rc22

The rc21 soak's findings and nine contributed fixes: the S hard limit is the
Meta rune quota, a blocked Maintain names its blocker, `scope acknowledge`
retires an excluded Observe fingerprint, Maintain candidates carry source-bound
scale evidence, hooks fail open on configuration errors, a symlinked `--repo`
is its own Git root, and the base toolchain moves to Go 1.26.10. No MCP tool
name, input schema, or formal-asset format changes; two additive candidate
fields and one wider `next_action` vocabulary.

- Toolchain: Go 1.26.10. govulncheck reported GO-2026-6809 (crypto/x509
  trust in compromised intermediate certificates, reached through the status
  page's HTTP server) against 1.26.9 from 2026-10-21 on; the nightly Full
  gate was red on the released tree until the base toolchain moved. No
  source, contract, or asset change.
- The S hard limit is the Meta rune quota (#146). The per-C S token band is
  floored by the effective rune quota, so an S within the quota the authoring
  contract states is never `entry_field_budget_exceeded`; a CJK Entry at C7
  was being refused at 80 of its declared 200 characters. The S maximum
  reported in Maintain and optimization candidates is the floored value. R
  bands are unchanged. Public contract: Managed Scope and Budget v1, section 8.
- A blocked Volumes Maintain names its blocker in `next_action` (#147):
  `explicit_orphan_remove_or_resolve_blocker` only when
  `orphan_remove_candidates` lists something, otherwise
  `close_pending_recovery`, `scan_to_establish_baseline`,
  `activate_scope_change`, `acknowledge_observed_evidence`,
  `resolve_cognition_budget`, or `resolve_blocker`. `next_commands` is
  unchanged. Public contract: Cognition Volumes v1, next_commands section.
- `scope acknowledge` retires an Observe fingerprint that an aligned policy
  now excludes, instead of refusing the whole review set with
  `observed_evidence_review_required` once another Observe path changes
  (#137, reported in #134).
- Volumes Maintain and `cognition_optimization` Code candidates carry
  advisory `file_lines` and `expected_e`, counted and hashed from one byte
  stream and emitted only when the digest equals the issued `source_sha256`
  (#143, #142). Public contract: Cognition Volumes v1.
- Hooks fail open on configuration errors: a truncated config or unsupported
  locale no longer makes `aoci hook pretool` or `aoci hook codex-compact`
  exit 3 before running, and pretool no longer migrates a legacy config
  (#144). Public contract: CLI Runtime v1, hook configuration failures.
- A `--repo` spelled through a symlinked component (`/tmp` on macOS) is the
  same Git root as its resolved spelling (#145).
- The optional model client classifies a non-2xx answer before reading its
  body, and a timeout while reading a body is a timeout, not a network
  failure (#139, #138).
- `aoci ui --also <relative> --stop` and a second `--detach` find the page
  registered under the absolute root (#140).
- The index parser strips every leading UTF-8 BOM, not one: a doubled BOM
  left `RawText` starting with the second, so a Document re-parsed from its
  own `RawText` changed (found by `make fuzz-smoke`; the input is a seed).
- Managed manifests no longer build an unused standalone Safe Inventory
  (#133, refs #127); one Windows-only test assertion decodes the Guide JSON
  before searching it (#141).

## v0.1.0-rc21

Eight user reports, four contributed pull requests, and a test-system
upgrade: Volume removal keyed on the object's path, a Ledger that survives a
damaged line, activation that answers `already_aligned`, governed writes on
WSL DrvFs, MySQL 5.7.6 and later, localized refusals, private host-config
backups with a guarded status page, and a command tree that starts in
milliseconds instead of half a second.

- Backups written beside host configuration and formal assets are owner-only.
  The optional model client refuses redirects and credential-bearing base
  URLs, keeps a caller-owned HTTP client's own redirect policy, and reports
  the status, the category, and a sanitized cause class (dns, refused, tls,
  timeout, redirect) without the endpoint's error body or the transport
  cause. No MCP or formal-asset schema changes.
- The loopback status page protects repository data with a per-process
  capability carried in the readiness URL fragment and sent by the browser
  in Authorization headers. The static shell contains no capability or
  repository data, and a page opened without the fragment says which link
  to open instead of rendering empty. Registrations keep their existing
  shape; a tokenless page from an older binary can be stopped but is refused
  by a new start, foreground or detached, until `aoci ui --stop` ends it.
- An out-of-band edit to a formal Volume under Managed Scope still fails
  closed with `managed_scope_formal_volume_baseline_drift`, and the refusal
  now says how to recover: preserve the state, check pending Recovery through
  the Guide, restore a verified matching snapshot when there is none, and
  never edit Baseline hashes. The Legacy `baseline scope` refusal names the
  same route, and `docs/troubleshooting.md` gains the section (#123).
- A Codex config declaring `[mcp_servers."aoci"]` or `[mcp_servers.'aoci']`
  was reported as not installed and then given a duplicate bare table. The
  installer and the status predicate recognize the quoted spellings, optional
  whitespace, and a trailing comment, and leave such a config byte-for-byte
  unchanged.
- Every `aoci` invocation built its command tree by decoding the embedded
  localization manifest once per localized flag, several hundred times, about
  half a second before the first byte of output. The decoded manifest is now
  memoized once per process and the message reverse index is built once, so a
  `config get` answers in a few milliseconds; human output is byte-identical,
  pinned by the init, Guide, and help goldens.
- Fuzzing the parsers that consume external bytes found and fixed four
  defects: an index warning could carry invalid UTF-8 into Findings and JSON;
  a line whose name is only Unicode whitespace lexed as an Entry with an empty
  name; an Attestation that repeated a challenge ordinal was scored every time
  it appeared; and `./C:/x` passed the drive-letter refusal of path
  normalization. The carried openGauss connector panicked on a quoted
  connection-string value ending in a backslash, from every parser entry
  point; the canonical patch now refuses it and `internal/dbevidence` also
  recovers at its boundary.
- Tests: `internal/cli` tests run through the per-invocation executor instead
  of package globals, so the package is order-independent (`-shuffle`) and
  runs in seconds; `internal/testkit` holds the shared fixture, git, locale
  and stdout helpers. Fault-injection tests cover the CAS rollback and
  recovery states, the directory lock fallback, immutable archives, zero-write
  closures, receipt storage, the Migration and Bootstrap codecs, replay
  mismatches and safety approvals; `make coverage-floors` enforces per-package
  statement-coverage floors for the safety core in full-confidence. Eleven
  native fuzz targets with seed corpora run under `make fuzz-smoke` nightly.
- Black box: conformance repeats its locale-dependent checks under zh-CN (53
  checks); scenarios gain group H for the pre-write hook and `--group`/`--list`
  (75 scenarios); lifecycle bring-up covers git submodules, the
  `exclude_root_dirs` roles, `remove-entry`, the machine documents, and a
  zh-CN twin lane. The upgrade axis gains a `downgrade` shape, in which every
  earlier release reads a repository the binary under test wrote (80 checks
  per release over ten shapes), `--self` runs the candidate as both the
  released and the under-test binary before a tag exists (`make axis-self`,
  also in `make verify` and the release rehearsal), and `--recent N` layers
  CI: a push runs the newest three releases, the nightly run every release.
  The real-repository harness is tracked as `scripts/blackbox/realrepo.py`.
- `scripts/blackbox/ladder.json` registers every test contract that must be
  run by name, with cadence, preconditions, and the last verification on
  record; `make verify` ends by listing what is overdue and `make ladder`
  prints it on demand.
- Nightly gates: the long-running cognition refresh harness runs again
  (`make longrun-refresh`; it had drifted from the Attestation schema and the
  repair finding shape since August), the seven first-party benchmarks are
  compared against an advisory baseline (`scripts/bench-compare.py`, a
  warning annotation above 30 percent, results uploaded as an artifact), the
  carried connector's own test suite runs against the openGauss container as
  an advisory step (300 pass, one server-behaviour difference on year-zero
  dates), and the page JavaScript tests get an explicit Node 22.
- Removing a Code Entry keys on the object's path, so an orphan whose Entry
  line is byte-identical to a line in another directory section (a staged
  copy of the same file) goes while its live twin stays; the line-keyed
  remover refused both as duplicates, and three such orphans held a
  1,400-target authoring debt behind `write_conflict` (#117). A plain
  repository-relative path under Volumes v1 names `code:<path>` and reaches
  the Volume pipeline instead of the Legacy loader's `volume_read_only`
  (#112); while a Managed Scope edit is pending, the orphan refusal says
  `scope_change_required` and names `aoci scope activate --json`, since
  orphan proof follows the active Baseline. The remove-entry help states that
  Volumes removal is orphan-only on both surfaces.
- A Volumes removal that had written the Volume and the Baseline but could
  not complete its Ledger event left a receipt nothing could close and
  `remove_ledger_completion_failed` carried no reason (#121). A Ledger line
  that does not decode is now skipped by the terminal-event check, a line
  over 1 MiB counts as one corrupt line instead of ending the read, the
  failure names its cause, and a disabled Ledger is refused before anything
  is written.
- `aoci scope activate` reports `already_aligned` with exit status 0 and
  records no transaction when the desired policy, budget, and authorization
  posture already equal the active receipt and nothing would move; it used
  to file a zero-change transaction and report it as "applied" (#113).
  `scope status` and `scope show` carry `repository_root`.
- When a Volumes v1 policy edit blocks `aoci_maintain`, `next_commands` and
  the Volumes Guide name `scope activate --json` beside `scope status --json`
  instead of looping between status and Maintain (#118; contributed by
  dayebishouji in PR #119).
- Twenty-six CLI commands rendered their English short description under
  every locale because the hand-kept localization map had no entry for them
  (`scope budget` and its subcommands, `observe-policy`, `approval-mode`,
  `authorize`, `source`, `capabilities`, `cognition onboard`, `baseline
  scope`); all are mapped, and a test walks the visible tree under zh-CN.
  The PreToolUse hook injected hardcoded Chinese text into every host; its
  six texts now come from the UI catalog in both locales, byte-identical
  under zh-CN.
- `repair_required` findings about an object that does not exist, or already
  exists, rendered "Repair only the reported  of this candidate"; each now
  has its own action naming the identity and the create/update alternative,
  and no field-less finding renders a blank.
- Governed CAS writes work on filesystems that refuse `RENAME_EXCHANGE`,
  such as WSL DrvFs (`/mnt/*`, 9p), where every Entry batch and Managed Scope
  write failed with "原子交换目标失败: invalid argument" while `init` and
  `scan` worked (#116). The primitive is probed and, when refused, emulated
  with a hard link and two renames that end in the primitive's exact
  post-state; crash states converge through the existing recovery. On such
  a filesystem the replacement window is link-to-rename rather than zero: a
  writer outside aoci that replaces the target by rename in that instant is
  overwritten rather than detected, while in-place modification is still
  caught; every aoci writer is serialized by the CAS lock. Verified on a real
  DrvFs mount.
- Strict decoders of governance and protocol artifacts (receipts, run
  manifests, previews, checkpoints, onboarding sessions, Curation documents,
  Host-Agent stage requests) reject two keys that differ only by letter case:
  `encoding/json` matches struct fields case-insensitively, so
  `{"path":"a","Path":"b"}` passed the exact duplicate-key check and decoded
  last-wins without an error. Callers that decode user-owned maps, such as
  the OpenCode configuration, keep the exact check, where differently cased
  keys are distinct by design. The new scanner has its own fuzz target under
  `make fuzz-smoke`.
- Database Evidence collects MySQL 5.7.6 and later (#111). The collector
  reads the server version and runs only the catalog queries that release can
  answer: CHECK constraints from 8.0.16, index expressions from 8.0.13, index
  visibility from 8.0.0; a 5.7 server records an empty check list, since 5.7
  parses CHECK syntax and stores nothing, and canonical Evidence keeps one
  shape on every supported release. A server below 5.7.6, an unreadable
  version, or MariaDB fails closed with `unsupported_catalog_feature` before
  any table query. The full-confidence MySQL job runs both `mysql:5.7` and
  `mysql:8.4`, each followed by the black-box database lifecycle, and
  `mcp_lifecycle.py --mysql-image mysql:5.7` maps the two 8.0-only statements
  of the frozen fixture to their 5.7 shape in memory.
- A refused repository path (empty, absolute, drive, UNC, no target, or a
  `..` escape) is reported in the active locale on the hook, the remove,
  update, report, and read faces instead of as a Chinese sentence that the
  en-US filter reduced to "non-localized diagnostic"; the refusals are
  sentinel errors with machine-token text, and a UNC path is named as such
  rather than as an absolute path. On a 9p mount (WSL DrvFs) an owner file
  that vanished between open and fstat failed lock acquisition under
  contention with "读取锁owner身份失败"; it now reads as a release and the
  acquisition retries, verified on a real DrvFs mount. The MySQL index
  projections for 8.0.0–8.0.12 and 8.0.13–8.0.15 were exercised against
  `mysql:8.0.12` and `mysql:8.0.15` through the database lifecycle suite.

## v0.1.0-rc20

Five user reports and two contributed pull requests: an E scale audit,
submodule boundaries, refusals that name the working path, root-anchored
artifact names for new repositories, and a benchmark.

- `verify` and `check` audit each Code Entry's E scale letter against the
  source line count under the Meta's bands and report the mismatches, as
  information that never changes the exit code (`e_scale` in `--json`);
  `aoci_maintain` with `intent=cognition_optimization` ranks such Entries for
  review after high-importance Entries without an S, with selection reason
  `e_scale_mismatch` (#103, reported by @Rosenls). Through rc19 the letter was
  checked only in the Legacy layout.
- A git submodule is reported as a `git_submodule` boundary instead of an
  `unsafe_filesystem_object`: `scan` says how many submodules it left alone,
  and `scope explain` on a path beneath one names the boundary (#107, reported
  by @zsjlfb). Indexing a submodule's code still means initializing the
  submodule itself.
- The refusals a stale Managed Scope Baseline meets now name the path that
  works: `scan --force` points at `aoci_maintain`, `aoci_remove_entry`, and
  `aoci scope activate`, and `baseline scope plan`/`preview` say they are the
  Legacy refresh (#102, reported by @Lixiang9716).
- Docs: the index format contract states that an Entry's leading name is the
  bare file name within its directory section (#103); the README's execution
  mode table marks endpoint-native drafting as Legacy-only and says what the
  `ai` configuration block serves in a Volumes v1 repository.
- New repositories get `exclude_root_dirs` (#104, PR #105 by @dayebishouji):
  `init` persists `backup`, `backups`, `build`, `cache`, `coverage`, `dist`,
  `target`, `tmp`, `uploads`, `artifacts`, and `vendor` there instead of in
  `exclude_dirs`, so those names exclude a directory at the repository root
  or wherever git ignores it, while a tracked nested `src/build/tool.go` or
  `views/monitor/cache/index.vue` is source. A git-ignored nested directory of
  such a name stays one inventory line (#97). Existing repositories keep
  their any-depth `exclude_dirs` and their identity; opting in is a config
  change plus `aoci scope activate`. `config get`/`set`, `doctor`, and
  `scope explain` know the field; the upgrade axis gains a `legacydirs` shape
  and publishes 72 checks per released version over nine shapes. A repository
  that carries the field needs rc20 or later on every machine: an older
  binary demands a Scope Change over it and drops the field when it saves the
  team configuration. The Baseline reads Entry paths through the same lists
  as the inventory, so an Entry under a root-excluded directory is skipped
  rather than reported as an orphan; `config set` on either directory list
  takes `build/` as `build`, drops duplicates, and refuses `app/build`, which
  could never match.
- Toolchain: Go 1.26.9. govulncheck reports nine standard-library advisories
  against 1.26.6 (GO-2026-6603, 6605, 6607, 6608, 6610, 6611, 6612, 6613,
  6617 in `net/http`, `net/textproto`, and `crypto/tls`, which the status
  page and the database drivers link), all fixed in 1.26.9; release binaries
  are built with it and `go.mod` requires it.
- Tests: the 1,000-object governance timing moved from a five-second
  wall-clock assertion to a benchmark that full-confidence runs (PR #108 by
  @dayebishouji).

## v0.1.0-rc19

Two fixes from user reports: Scope Change replay, and directory names that
hid source from the index.

- Scope Change replay no longer depends on files other tools write (#101).
  A Git-ignored path that no rule governs and that the active Baseline does
  not hold leaves the transaction envelope, and the candidate count and
  selection identity the envelope carries are recomputed from the paths kept,
  so a lock or cache file appearing between `scope preview` and `scope apply`
  (CodeGraph's watcher, for one) no longer ends in `deterministic_replay_failed`
  or `managed_scope_replay_mismatch`. A preview minted by rc18 or older fails
  replay once after the upgrade; run `scope preview` again. `.codegraph` is a
  built-in runtime directory like `.aoci`. Found and diagnosed by @Zedthm and
  @mahirhir.
- Directory names that can denote source are no longer a built-in safety rule
  (#100). Through rc18 `backup`, `backups`, `build`, `cache`, `coverage`,
  `dist`, `target`, `temp`, `tmp`, `uploads`, `artifacts`, and `vendor` were
  matched against every path component and hard excluded with no way back:
  `src/backup`, `views/monitor/cache`, and `tests/api/coverage` were dropped
  from the index silently. The built-in rule now keeps only names that never
  denote source (`node_modules`, `__pycache__`, `.next`, `.nuxt`, `.output`,
  `.cache`, the third-party distribution names); the rest are governed by
  `exclude_dirs`, which `init` already writes into `.aoci/config.json`, so an
  existing repository changes no role on upgrade and now has a door: remove
  the name with `aoci config set exclude_dirs ...` and run
  `aoci scope activate`. `scope explain` reports a configured exclusion as
  `exclude_dirs:<name>` or `exclude_files:<pattern>` instead of
  `project_config`. Two names were never in the default list: a tracked module
  under a nested `cache/` or `temp/` becomes a Missing Entry after the upgrade
  and is authored like any new source; a git-ignored one stays excluded but is
  listed per file rather than collapsed unless `exclude_dirs` names it.
- Black-box: a scenario plants a file in a git-ignored directory between
  preview and apply; the upgrade-axis fixture carries a tracked module named
  `backup` that every release must keep out across the upgrade.
- Dependencies: `golang.org/x/text` 0.41.0 (GO-2026-6629, a panic on crafted
  input in `x/text/secure/precis`, reachable through the database drivers'
  SASL preparation) and `golang.org/x/sync` 0.22.0 with it.

## v0.1.0-rc18

Inventory speed on large ignored trees, and a few host and CLI fixes.

- Safe Inventory no longer has git list ignored directories whose every file
  was a hard exclusion anyway (#97). The ignored listing now uses
  `git status --ignored=matching`: a git-ignored `node_modules`, `dist`,
  `target`, or other built-in generated, runtime, or VCS directory, and any
  directory named in `exclude_dirs`, is one inventory line instead of one entry
  per file on every `scan`, `verify`, and Maintain, and a pnpm workspace whose
  package links form a cycle no longer runs forever on Windows. Every other
  ignored path is listed one by one as before (an ignored `gen/` or `out/`, and
  ignored files inside untracked directories), so no candidate, rule outcome,
  opt-in, role, or persisted identity changes on upgrade; a test pins the
  candidate set and identities against the full listing. git before 2.16 falls
  back to the full listing.
- When the inventory's git query fails, `init`, `scan`, `scope`, and
  `source manifest` keep the machine code (`safe_inventory_git_query_failed`)
  and print git's own stderr, verbatim and bounded to its last 2 KiB, on the
  next line of stderr, in human and `--json` modes alike; the localization
  notes record this as the one verbatim exception. `verify`, `check`, and
  Maintain report the failure as a business-source finding, so run
  `aoci scan` to see git's message. `scope explain` reports a path under an
  `exclude_dirs` directory as a configured exclusion.
- `config list`, `config get`, and `config set` honour the global `--json`
  flag (#94, PR #95 by @dakjdakd): typed JSON values for `get`, and an
  `{ok, key, value}` result for `set` whose `value` is what the next
  `config get` returns (local overrides included); setting `locale` adds
  `restart_mcp_required` and, when a migration is pending, a
  `locale_migration` summary with the numbers human mode prints. Output goes
  through the command writer; human-mode output is byte-for-byte unchanged.
- `init --agent qoder` writes the project-level `.mcp.json` that Qoder CLI
  reads (verified with `qoder mcp list`), the managed `AGENTS.md` block, and
  no hook; `doctor` and the `aoci ui` status page gain a Qoder row (backed by
  that shared file), and `Detect` recognises a project `.qoder` directory or a
  user-level `~/.qoder`. The Qoder IDE takes the same `mcpServers` block
  through its settings.
- The Maintain authoring instructions now say that batches are not user
  decisions: after a successful write the model calls Maintain again until
  `remaining` is 0 without asking the user to continue. A Qoder session had
  stopped after the first of 53 batches to ask.
- `github.com/spf13/pflag` 1.0.9 to 1.0.10 (PR #93); module set unchanged.
- Black-box: lifecycle bringup plants an ignored `node_modules` tree with a
  symlink cycle and asserts the inventory collapses it; the upgrade axis gains
  shapes for a rule-pulled file inside an ignored directory and for an ignored
  `node_modules` tree; a Windows test builds a junction cycle inside an ignored
  `node_modules`.

- Fix the repair guidance for a mistyped or self-computed Code binding. Since
  rc16 the Maintain response no longer repeats `code_plan.candidates`, but the
  `code_candidate_source_sha256_mismatch`, `code_candidate_id_mismatch`, and
  `code_candidate_path_mismatch` repair actions still told the model to copy
  the value from there, so a first build whose model had hashed a file itself
  was refused with zero writes (correct) and then could not recover. The
  actions now name the Maintain response's `candidates` list and the finding's
  own `expected` value, the source_sha256 action says never to compute the
  hash, and the cause states the fact the server has already checked: the file
  on disk still matches the issued binding, so the submitted value came from
  other bytes. Black-box B4 requires the finding to be recoverable from the
  response alone.

## v0.1.0-rc17

S coverage on high-importance Entries. A real-repository build under Codex
came back with `S:-` on 78 percent of its Entries and on two thirds of its
C7-C9 ones, and a source audit found most of those were misses. The authoring
contract, the Guide field rules, and the public S discipline now say where to
look before writing `S:-` on a C6+ object: the implementation behind an
interface, the aspect or interceptor that wraps it, the SQL, templates, or
scripts it executes or feeds, the configuration that overrides it, and the
cache, transaction, soft-delete, and uniqueness rules on its persistence path;
a C7+ `S:-` written without that look is as wrong as an invented S. The
starter Meta example is now a C7 Entry with every field filled and an S one
sentence long inside the C7 band, where the previous starter showed
`R:- | A:- | S:-`. Existing repositories keep their Meta bytes.

- `aoci verify`, `aoci check`, `aoci scope status`, and the Maintain
  `governance.budget` carry `s_coverage`: Entries and Entries with S per C
  band, plus the count and share of C7+ Entries without S. `check` prints one
  line and, at or above the machine hint threshold of 25 percent, suggests one
  `cognition_optimization` pass. A hint, never a gate.
- `cognition_optimization` reviews C7+ Entries without S right after budget
  overage and before plain C order. Each candidate carries `selection_reason`
  (new value `s_absent_high_importance`), and the batch instructions say that
  returning such an Entry unchanged is a valid result.
- `aoci init` with the production profile persists seven starter `observe`
  rules (`starter-vendored-*`, source `builtin`) for vendored static assets
  and generated bundles: `libs`, `lib`, and `plugins` under `static/`,
  `*.min.js`, `*.min.css`, `*.map`, and `fonts/`. A first build no longer
  authors Entries for jQuery or Bootstrap. Written only when no config
  exists; `DefaultPolicy`, the built-in profile rules, and existing
  repositories are untouched, a user rule overrides a starter rule at any
  order, and `aoci scope rule remove` drops one before the first scan
  without approval. (`vendor`, `dist`, and `build` directories were already
  refused by the safety boundary.)
- `make update-goldens` also regenerates the prompt snapshot digests.
- Black-box: 64 fault-injection scenarios (O2 checks the optimization review
  order, reason, and unchanged-batch completion); the lifecycle suite asserts
  the starter rules after `init` and `scan`.

## v0.1.0-rc16

First-build speed and two recovery fixes. A Maintain response no longer
repeats the issued batch inside `code_plan`, trims its governance samples to
five while it carries candidates, and is cut by a byte budget rather than a
fixed count: `maintain_transport_budget_bytes` (team-owned, default 24 KiB,
16 KiB through 192 KiB) bounds the response of a Code batch (a Database batch
keeps its own `database_cognition_batch_evidence_bytes` limit),
`code_cognition_batch_entries`
becomes the cap with a default of 50, and a batch always carries at least one
candidate. At the default a create batch carries about 20 to 30 candidates
depending on path depth and an update batch of long Entries about a dozen,
where v0.1.0-rc15 sent 20 of either and overflowed Codex's tool-result cap on
the update side (49 KB on this repository). `aoci init --agent
claude` starts a repository at 40 KiB and 12,000 chunk tokens, the window
Claude Code was measured to carry; other hosts keep the defaults. Existing
indexes are not rewritten and every machine-written index that aligned under
v0.1.0-rc15 aligns here.

- Cut the Code authoring batch by transport bytes. The plan reports
  `transport_budget_bytes`; `authoring_batch` carries it too. The wire
  `code_plan` no longer carries `candidates` (the top-level `candidates` list
  is the batch, once); the disk receipt keeps the complete plan. A team that
  raised `code_cognition_batch_entries` above 50 for larger batches must raise
  `maintain_transport_budget_bytes` as well, since the budget is the operative
  bound.
- Trim the Maintain response while it carries candidates: governance lists,
  the review closure, and the write set keep a five-item sample plus complete
  counts (`list_truncation.limit` is 5 there; `sets.write_total` joins
  `sets.review_total`), and the authoring instruction is shorter and asks the model to read
  the batch's sources first, in parallel where the host allows, before writing
  the batch in one call.
- `aoci scan` reports what the first build costs: how many index files need an
  Entry and about how many Maintain rounds they take at the current settings
  (`authoring_estimate` in `--json`); a dry run adds the exclude-rule recipe
  that still narrows the scope for free before the first scan.
- Lower the default `overview_delivery.chunk_tokens` from 8000 to 7000 for
  margin under Codex's per-result cap. Repositories with an explicit value keep
  it.
- Fix `cognition_optimization` stopping with `checkpoint_recovery_required`
  beside a held source (#90). The post-Apply alignment inspector classified
  empty, binary, oversize, and curation-excluded index files as pending debt
  while Verify no longer did, so every optimization batch in a repository
  holding an image failed at finalization, left its entries receipt pending,
  and the documented same-batch retry failed the same way. Both now share one
  classification (`volumegovernance.ClassifyCodeDrift`), and the optimization
  error names the alignment findings it saw. A v0.1.0-rc15 repository stuck
  this way finalizes by resubmitting the identical batch with this release.
- Fix the Claude Code `PreToolUse` hook producing no Entry under Volumes v1
  (#85). The hook parsed `aoci.txt` as a Legacy index; it now loads the layout
  and reads the Code Volume, keeps the Legacy path, and still fails open.
- Suppress the visible console window every `git.exe` probe opened on Windows
  when aoci runs console-less as an MCP child (#79, #80 by @DaisyHunter).
- Keep the Baseline fault-injection fixture effective on Windows so the
  recovery tests exercise the failure they describe (#82 by @dayebishouji).

## v0.1.0-rc15

Five fixes for the first index and for recovery, plus three contributor
changes. A repository that holds an image, an empty file, or a file above
1 MiB now reaches aligned in auto mode: such files are held out of authoring
and reported, never handed to a decision Volumes v1 cannot make, which is
where the first scan of a project holding one stopped under v0.1.0-rc14. A stale
receipt under `.aoci/transactions` is seen by every surface and closed by the
tool that wrote it (#74). Contributor changes: catalog transaction options per
engine (#72), `aoci scope activate` (#73), and a nested-worktree index read
from the primary checkout (#78, fixes #77). Existing indexes are not
rewritten, every machine-written index that aligned under v0.1.0-rc14 aligns
here, and the nine tools accept the same inputs. `aoci verify --json` gains
`code_drift.skipped`, `code_drift.curation_excluded`, and
`governance.pending_transaction_files`; `aoci scan --json` gains
`skipped_sources`.

- Read an index authored in a nested git worktree from the primary checkout
  (#78, fixes #77). When the recorded root lies below the invocation root and
  every section belongs to that family, the reader now resolves the family
  against its recorded root instead of filing each Entry under the worktree
  path, so the primary checkout, the worktree, and an unrelated clone read one
  index. A single-section index stays ambiguous and keeps its direct reading.
  The upgrade axis gains a fifth shape that authors a fixture inside
  `.worktrees/wt` with each released binary, merges it, and reads it from the
  primary checkout with the binary under test: 40 checks per released version.
- Hold empty, binary, and oversize sources out of authoring instead of stopping
  the first Maintain on them. An index-role file whose bytes carry nothing a
  model can read (empty, a NUL byte in its first 8000 bytes, or above 1 MiB)
  is reported as `code_skipped` with its cause, listed under
  `code_drift.skipped`, never planned, and never blocks; an index-role file
  kept out by a valid curation decision is reported as
  `code_curation_excluded`. Verify, Check,
  Guide, and Maintain read one classification, so none of them counts a file
  another never plans. Releases up to v0.1.0-rc14 stopped the first Maintain of
  any repository holding an image with `pending_curation:` markers in
  `orphan_remove_candidates`, and Volumes v1 has no decision path that could
  have cleared them. `scan` announces the counts (`skipped_sources` under
  `--json`), a held file can still be authored directly, and a Maintain that
  names candidates always carries `authoring_meta` and `instructions`. The
  lifecycle governance walk now asserts the held-out probes reach aligned in
  auto mode, and scenario F11 covers a fresh repository with all three kinds:
  61 scenarios.
- Detect pending recovery receipts in one place (#74). Every receipt kind
  written directly under `.aoci/transactions/` (bootstrap, migration, reversal,
  scope, database bootstrap, remove, entries, header) and any foreign `.json`
  file there is pending for Overview, Verify, Check, Guide, Maintain, the CLI
  gate, every transaction start, and the remove and update commit paths alike,
  which refuse to write over any receipt that is not their own. Releases up to
  v0.1.0-rc14 refused
  full cognition delivery on a stale `remove-*.json` while Verify reported the
  repository aligned and nothing named the file. Verify lists
  `pending_transaction_files`, each receipt is its own `recovery_pending`
  finding with its kind as the cause, and the Guide stops on the file with the
  closure that fits it. `aoci_remove_entry` closes a receipt the Volume has
  moved past: with the object absent the receipt completes as superseded and
  neither the Volume nor the Baseline is touched; with the object still present
  and unchanged the receipt is discarded and the removal re-planned, both under
  the index lock and on the Ledger; an object that came back changed still
  refuses with `recovery_entry_reappeared`. A Legacy index closes its receipts
  the same way; a receipt the tool cannot load or resume, and a layout receipt
  pending beside an MCP receipt, have their documented order of closure.
  `verify`, `check`, `status`, `scope status`, `remove-entry`, and the Guide
  stay available while an MCP write receipt is pending.
- Report every repairable candidate of a batch in one `repair_required`
  response instead of stopping at the first; `retry_scope` names them all.
- Keep every fingerprint's index role when a batch advances the Baseline under
  Managed Scope; the batch path wrote roleless fingerprints over the ones scan
  had stamped.
- Add `aoci scope activate` (#73, #54). After editing rules, a budget, or the
  approval mode, one command builds the empty candidate set and runs the
  existing Scope Change preview and Apply. When the preview needs a human, it
  stops with exit 2, keeps the preview in a fresh directory under
  `.aoci/scope-change/`, and prints the `scope approve` and `scope apply`
  commands bound to this executable and repository; `--json` carries them
  under `details`. It edits no rules and authors no Entries, and every
  existing refusal stands. The four-line candidate-set recipes in the
  documentation are replaced by the command; the spec gains a section, and
  a fault-injection scenario (F10) covers activation over retained source
  drift and the approval pause.
- Select catalog transaction options per database engine (#72). PostgreSQL,
  MySQL, and openGauss keep their repeatable-read, read-only transaction; an
  engine without a policy fails closed before any connection is used, and the
  collector test now asserts the isolation level as well as the read-only flag.
  Groundwork for further engines; no behaviour change for the three supported.

## v0.1.0-rc14

One format-level fix: directory and file names the index grammar could not
spell (#58, #60, #48), which wedged any repository with a spaced directory or a
bracketed dynamic-route file. Plus three contributor changes: tool schemas that
Gemini-style function declarations accept (#63), per-repository status
snapshots (#64), and a native build suffix (#65). Existing indexes are not
rewritten, every machine-written index that aligned under v0.1.0-rc13 aligns
here, and the nine tools accept the same inputs. v0.1.0-rc13 still reads an
index this release creates, but not the new names themselves, so a repository
that uses one needs this release or newer on every host.

- Spell directory and file names the index grammar could not (#58, #60, #48).
  The directory path in a section header stopped at the first whitespace, `=`,
  `(`, or `（`, and a file name could not hold `[`. Three things followed. A
  repository under a root with a space wrote that root in full once and then
  appended every later section under the truncated root the parser read back. A
  directory with a space made its Entry resolve to a path that does not exist,
  so the same file was reported orphan and missing and the repository could
  never align. And a file such as `pages/docs/[...id].jsx`, the dynamic-route
  form of Next.js, Nuxt, and SvelteKit, could not be written at all, which
  failed its whole atomic batch on every attempt. The original readings stay
  first: an Entry line that parsed before parses identically, and a directory
  header changes only when its remainder ends in `/`, which is how a
  machine-written header for such a directory looks. A machine-written header
  is now read to its final `/`, a bracketed file name up to the tag that
  precedes `: F:`, and the dictionary, E-scale, S-quota, name-normalization,
  and migration consumers locate the tag through that same reading instead of
  the first `[`. Names are stored as they are, never escaped. An index already
  written with a truncated root keeps resolving in place and in a checkout at
  another path, without a rewrite, and a repository wedged by a directory name
  with a space reads as aligned on upgrade; every machine-written index that
  aligned under v0.1.0-rc13 aligns under this release. The origin and every
  checkout read the shape every release has written under such a root (the root
  section in full, later sections under the root as the original reading reads
  it back) the same way, because it is recognised from the text alone, before
  the runtime root is consulted: the first directory section reads as the
  common prefix under the original reading, whether the full root lies beside
  that prefix or, when the character begins a path segment (`/w/(x)/repo`),
  under it. This release writes that same shape, so one shape exists in the
  wild and v0.1.0-rc13 still reads an index created here. A new index now
  begins with its root section (written empty ahead of a first Entry that lives
  in a directory) and an empty section is kept while every other section lies
  below it, because it anchors relocation. Where an older writer spelled a
  directory in its first section (a dot-directory that sorted before every root
  file, or a directory whose first segment begins with `(`, such as a top-level
  `(home)/` under a clean root), that section keeps the old reading everywhere,
  so both sides report the same orphans and the ordinary repair aligns both;
  the same file name under it and under the section the repair adds is no
  longer taken for a duplicate, which refused every later write to such an
  index. A directory whose header would not read back to the same path (a
  segment that begins or ends with whitespace), or whose section would resolve
  somewhere else, is refused instead of being recorded there: `aoci_maintain`
  withholds the batch and answers `stopped` with `stop` facts that quote the
  directory and give the operator's way out, and `aoci_update_entry` gives the
  same answer to a caller that submits anyway, with a
  `code_directory_unspellable` finding and no retry scope, because no Entry
  edit clears it. A repository root that no header can carry (its first segment
  begins with `(`, `（`, or `=`, or a segment has edge whitespace) is not
  refused: the index records the part of it a header reads back, as every
  earlier release effectively did; only a root with no such part (a repository
  directly under `/` or a drive root whose name begins with one of those
  characters or with whitespace) is stopped, as `code_root_unspellable`. File
  and directory scope patterns accept `[`, so a dynamic route can be named in a
  rule, and a refused rule pattern now says why. v0.1.0-rc13 and earlier cannot
  read the new names themselves (they refuse an index holding a bracketed file
  name and resolve such a directory somewhere else), so a repository that uses
  one needs this release or newer on every host (`docs/upgrading.md`). The rule
  is in `spec/public/aoci-index-format-v1.txt`. Unit tests cover the readings,
  the healing, relocation before and after an insert, roots that cut at a
  segment boundary or cannot be spelled, and the root anchor; MCP tests walk
  authoring, healing, the directory-first index, relocated checkouts, and the
  withheld batch through to the rename that clears it; black-box scenario P1
  authors all four kinds under a root with a space and verifies a copy at
  another path, and P2 walks the withheld batch, the refused direct update, and
  the rename on the shipped binary (59 scenarios); and the upgrade axis gains
  two repository shapes, under a path with a space and under a directory whose
  name begins with `(`, plus a check that what the binary under test authors
  keeps a checkout aligned (32 checks per released version, over four shapes).
- Declare nullable tool inputs without JSON Schema type arrays (#61, #63). Five
  inputs across `aoci_get_entries`, `aoci_update_entry`, and `aoci_overview`
  used `"type": ["null", ...]`, which Gemini's function-declaration endpoint
  refuses, so a host forwarding the MCP schemas there could not register the
  tools at all. They are now `anyOf` with an explicit null branch. The accepted
  instances are identical; the published schema bytes change, and the golden
  moves with them. Checked against a live endpoint: the rc13 declarations
  answer HTTP 400 on gemini-3.8-flash and gemini-2.5-flash, these answer 200.
- Build status-page snapshots for different repositories concurrently (#64).
  One global mutex was held while a snapshot was built, so a slow repository
  blocked every other one; each root now has its own lock.
- Give `make build` the native executable suffix (#59, #65). Windows gets
  `build/aoci.exe` directly, `make verify` uses the same path, and the README
  drops the copy step. Linux and macOS are unchanged.

The first public availability date for v0.1.0-rc14 is 2026-09-19.

## v0.1.0-rc13

One fix for a path that stayed closed after a cognition optimization (#57),
three status-page fixes from the contributor who found the rc10 and rc11
ones (#49, #51, #52), one harness improvement (#53), and one documentation
addition. Nothing in the nine-tool surface or any governance identity
changes.

- Keep the direct update path open after a cognition optimization. The
  update classifier counted an item as part of the current optimization
  batch when its batch id equalled the checkpoint's current or
  last-completed batch id, and one of those two is empty while the first
  batch is pending, between two batches, and after the optimization
  completes, when the checkpoint stays on disk for good. An item without a
  batch id, which is the documented compatibility path for a Code source
  and for an existing Database object, matched the empty id and was refused
  as `cognition_optimization_batch_mixed` with zero writes; Maintain-issued
  batches carry ids and never saw it. Present since the feature shipped
  (v0.1.0-rc3). A batch-less item now never counts as an optimization
  item, so it takes the ordinary path; three regression tests cover the
  three windows, and black-box scenario O1 walks the sequence on the
  shipped binary. (#57)
- Serve raw Volumes from the cached snapshot on the status page. `/api/raw`
  reopened the Code and Database Volume paths on every request while
  `/api/state` reused a two-second snapshot, so a Volume replaced with the
  same size and modification time let the two routes describe different
  bytes, with a validate-then-open window in between. The snapshot keeps the
  bytes the loader validated and the raw route serves those. (#49)
- List only the current user's servers in Linux discovery. The `/proc` scan
  parsed every process's command line without checking ownership, so another
  user's `aoci mcp` could appear on the status page with its repository path.
  Each process directory's owner is now compared with the effective UID
  before its command line is read. (#51)
- Reject an unexpected `Host` on the status page. Any `Host` value was
  accepted, so a browser reaching the loopback page through DNS rebinding
  could read responses carrying absolute repository paths. Every request is
  bound to the listener's exact address; the URL `aoci ui` prints is built
  from that address and keeps working, and on port 80 the form browsers send
  without the port is accepted as well. (#52)
- Keep the server's stderr tail when a black-box RPC times out. The three
  harness clients drained stderr continuously but their timeout error
  dropped the bounded tail. Test infrastructure only. (#53)
- Record the Codex host prerequisites. `docs/agent-integrations.md` gains
  the settings an unattended run through Codex 0.149 had to make before AOCI
  could be used: the Responses API for custom providers, the approval mode
  and standard-input redirection for headless `codex exec`, and the
  per-model tool-result ceiling, which is met by raising it in
  `model_catalog_json` or by lowering the team `overview_delivery.chunk_tokens`
  (floor 4000) beneath it.

The first public availability date for v0.1.0-rc13 is 2026-09-17.

## v0.1.0-rc12

Seven fixes for repositories governed without a human in the loop, surfaced by
the first agent that drives the MCP end to end (aoci-agent) and by a
contributor governing a Volumes repository on Windows (#46, #47), plus one
test-only guard for the driver audit table. Two fixes close a Volumes v1
deadlock in the Managed Scope transaction; five correct counts, warnings, and
refusals. Each fix carries a test that fails without it, and the real-repository
harness now walks the deadlock path itself (56 scenarios and a new lifecycle
governance walk). Nothing in the nine-tool surface or any governance identity
changes.

- Let a Volumes v1 repository with a changed source activate a policy change.
  A policy edit (a scope rule, a budget) makes desired differ from active, and
  every authoring path refuses to write until one governed Apply activates it.
  That Apply refused to plan while any index-role source had changed since the
  Baseline (`managed_scope_index_source_stale`), and the Entry candidate that
  clears the block under Legacy was projected into the Root manifest under
  Volumes, where `aoci.txt` holds no Entries. A repository with one changed
  file and one pending rule had no legal move (#47). A policy-only Scope
  Change now plans over a changed source in Volumes: the postimage Baseline
  keeps the fingerprint the Entry was bound to, the plan reports the path
  under `source_stale_retained`, and the next `aoci_maintain` plans the source
  as it always did. A Volumes candidate set that carries `entries`,
  `dispositions`, or a `header` is refused before projection with
  `managed_scope_volumes_entry_candidates_unsupported`. Legacy keeps failing
  closed, and a plan without retention serializes as before, so no in-flight
  `plan_id` changes.
- Name the field in a refused candidate set. `managed_scope_entry_candidate_invalid`
  and `scope_entry_disposition_invalid` named only the path, so the operator
  read the validator to learn that `candidate_id`, `review_status`, and
  `current_entry_sha256` were required (#46). The refusal now names the
  position and the field (`entries[1]: candidate_id is empty`), the digest
  mismatches say which digest they compare, and the candidate set is
  documented field by field in `docs/managed-scope-and-budget.md`.
- Count a fresh file once. A source created after the last scan has no Entry
  and no Baseline fingerprint, so drift classification files it under both
  Missing and Unbaselined, and Maintain's `authoring_batch` and Guide's batch
  added the lists: two new files promised `total_targets` 4 and `remaining` 2
  with `continuation_required` true while the plan held exactly two
  candidates, and a curation-excluded file was counted although no candidate
  would ever carry it, so remaining never reached zero. Maintain and Guide now
  derive the total from the one authoring-work set Maintain plans from, so the
  batch, the plan, and Guide agree; verify's unresolved-path counts stop
  double-counting the same file. Candidates were never duplicated; only the
  counts were.
- Warn about an E tag that contradicts the file length in Volumes v1. The
  write path read the E-scale thresholds from the Code Volume's own header,
  which in Volumes v1 is one marker line; the dictionary lives in Meta, so no
  threshold was ever found and a four-line file tagged L applied without a
  word. Volumes writes now read the thresholds from Meta's code dictionary
  alone (each Meta section declares its own E Scale line) and answer the
  advisory warning Legacy answers, now localized in both layouts, under
  `audit.warnings`; the S-quota advisory reads the same dictionary. Nothing
  is rejected.
- Name the candidate and field in a batch binding defect. An empty
  `candidate_id` or a malformed `source_sha256` answered a bare bad_args that
  named nothing, and a model that had mistyped one field received the same
  rejection for every resubmission. The rejection now carries a Repair Finding
  with the candidate's position, path, field, and repair action, in the
  vocabulary of the candidate's own domain, with no formal write started.
- Refuse brace alternation in a scope rule. The glob compiler treats `{` as a
  literal, so `assets/*.{png,jpg}` was accepted and matched nothing; adding or
  editing such a rule now fails with the spellings that work. A persisted rule
  is not touched, so no repository stops loading.
- Skip a discovered server whose working directory was deleted. `/proc`
  reports such a directory as `<dir> (deleted)`, and the status page joined
  that text into a root that does not exist.
- Guard the driver audit table in `docs/supply-chain.md` against `go.mod`.
  The pre-tag adversarial review had to move that tag-pinned table's pgx and
  mysql rows by hand after the rc11 driver bumps, because nothing read it. A
  contract test now fails when a listed module's pinned version differs from
  the version `go.mod` requires, and requires the openGauss row to keep
  resolving through the local `replace` to the patched tree under
  `third_party/`. Tests and documentation only; the nine-tool MCP surface and
  every governance identity are unchanged.

The first public availability date for v0.1.0-rc12 is 2026-09-15.

## v0.1.0-rc11

Five more status-panel fixes from the contributor who found the rc10 three,
three dependency updates, and a README that opens with what AOCI-CODE does.

- Recover the raw asset pane after a failed request. A transient `/api/raw`
  error was cached as an empty string, so later unchanged (304) polls never
  fetched it again: the index pane stayed empty and Copy All reported success
  after copying nothing. A failed read is no longer cached, the pane shows the
  disconnected message, Copy All reports failure and leaves the clipboard
  alone, and an unchanged poll retries an uncached asset without holding up
  the next poll. (#41)
- Preserve a replacement registration during `aoci ui --stop`. Stop read the
  registration, probed the old page, and then removed the record
  unconditionally, so a page that registered during the probe kept running
  but could no longer be found by a later `--detach` or `--stop`. Stop now
  removes only the record of the PID it captured, and Register and Unregister
  share a lock under the user cache directory so a replacement cannot land
  between the owner check and the removal. (#42)
- Validate the repository list before the page uses it. A malformed
  `/api/repos` answer replaced the list before any check, the next render
  threw, and startup ended before polling was scheduled. The page now accepts
  only an array whose rows carry a nonempty root, a name, and a nonnegative
  running count, the exact shape the server emits, and otherwise keeps the
  last valid list and selection. (#43)
- Filter the index in one pass. Every matching line walked backward to find
  its section and asset banner, and a standalone Code Volume has no banner, so
  each match scanned to the top: about a second for 16,000 matches. One
  forward pass now remembers the last section and banner; output, matching,
  and counts are unchanged. (#44)
- Resolve a discovered server's relative `--repo` against that server's own
  working directory. On Linux the page resolved it against its own, so
  `aoci --repo project mcp` started elsewhere could show the wrong repository.
  Discovery now reads `/proc/<pid>/cwd` and skips a server whose directory it
  cannot read rather than attach it to a wrong root. (#45)
- Update `github.com/jackc/pgx/v5` to 5.11.0, `golang.org/x/sys` to 0.48.0,
  and `github.com/go-sql-driver/mysql` to 1.10.1 (#38, #39, #40). The release
  module set is the same 22 modules and every license text is byte-identical;
  catalog-only collection was re-verified against PostgreSQL 18 and MySQL 8.4
  with the new drivers.
- Open the README with what AOCI-CODE does and the notes to read before
  starting: the supported system scale, which the index size bounds rather
  than the line count, the time a first index takes, the database index, and
  the read-only, offline, credential-free boundary, all ahead of the one-step
  setup.

Each panel fix carries a regression that fails against the previous page or
registry; the nine-tool MCP surface and every governance identity are
unchanged.

The first public availability date for v0.1.0-rc11 is 2026-09-13.

## v0.1.0-rc10

Three fixes to the status panel, all found by a contributor using it in the
day after rc9 shipped.

- Refresh the page's cached state after an indexed source changes. The cache
  fingerprinted only the formal assets, configuration, Baseline, and
  .git/HEAD, so editing an indexed source moved no watched file and the page
  kept showing the repository aligned while Verify would have called it
  stale. A bounded full recheck now rebuilds the snapshot after two seconds
  or on a manual refresh; an unchanged rebuild keeps its ETag, so 304 still
  works. (#35)
- Recover polling after an invalid state response. An HTTP error with a JSON
  body replaced the last good snapshot, and a body that failed to parse threw
  out of the refresh before the next poll was scheduled, so automatic refresh
  stopped for good with no visible sign. Responses are now checked and parsed
  before being accepted, a failure keeps the last good state, and the poll
  always reschedules. (#36)
- Ignore stale repository and asset responses. Switching repositories or tabs
  while a request was in flight let the late response overwrite the new
  selection, and the raw cache was keyed by asset name alone, so one
  repository's Volume could appear under another's name. State and raw
  responses are now bound to the repository, the request order, and the
  cache generation. (#37)

Each fix carries a regression that fails against the previous page; two of
them execute the embedded page script under node:vm and skip where Node is
absent. The nine-tool MCP surface and every governance identity are
unchanged.

The first public availability date for v0.1.0-rc10 is 2026-09-08.

## v0.1.0-rc9

- Declare a per-tool result-size allowance on `aoci_overview`. A Host that
  persists a large tool result to disk and puts only a preview in the model's
  context turns cognition delivery into a silent failure: the body never
  reaches the model, and no receipt can observe that. The tool now carries a
  static `_meta` declaration raising that threshold for itself alone. Measured
  on Claude Code, the full `24000` chunk_tokens becomes usable and a
  480-object index delivers in three chunks instead of five. It is a
  declaration, not Host capability detection: nothing is probed, and a Host
  that does not recognize the key ignores it, as the MCP specification
  requires. The nine-tool surface, the input schemas, and every governance
  identity are unchanged.
- Add `aoci ui`, a local read-only status page. It shows, for one or more
  repositories at once, the identity, index header, Code and Database Volumes
  with object, line, byte, and token counts against the budget, the exact
  Overview chunk plan at the configured `chunk_tokens`, governance drift and
  Managed Scope counts, host integrations, and the next step the Guide
  recommends — with the prompts a user sends to an agent and the commands that
  clear a block ready to copy. On Linux and WSL it also lists the running
  `aoci mcp` processes of the current user and marks a server whose binary was
  replaced on disk. The page binds loopback addresses only, answers GET and
  HEAD only, takes no lock, appends nothing to the Ledger, and reads the same
  facts Verify, Check, Guide, and Maintain consume through the one Guide
  builder the CLI uses; `aoci mcp` still opens no socket and the nine-tool
  surface is unchanged.
- `aoci ui --detach` starts the panel in the background, detached from the
  shell that asked for it, and prints its link — so an agent can hand a user a
  panel link that still works after the agent's command has returned. A panel
  already running for the repository is reused rather than duplicated;
  `aoci ui --stop` ends it. Registrations live in the user's cache directory,
  never in the repository. The panel also reports how much source the index
  covers (files, lines, tokens) and the compression ratio between source and
  index, shows every Volume verbatim with a copy button, switches language on
  the page, and lets the reader choose the refresh interval.
- Lead the README with the one-step setup. The release-candidate notice moves
  down to the section that obtains the package, and the setup now carries two
  more prompts a user sends verbatim: one that builds the database index once
  the source is declared and its credential variable provisioned, and one that
  re-establishes framework cognition after a context compaction, which is the
  only thing that restores reliability after one.
- Deprecate the Legacy layout. Volumes v1 has been the only layout `aoci init`
  creates since the first candidate, every Legacy-only command is labeled as
  such, and the governed migration exists, so the remaining Legacy code is
  scheduled for removal in v0.2.0. This release only says so; nothing changes
  behavior.

The first public availability date for v0.1.0-rc9 is 2026-09-08.

## v0.1.0-rc8

- Probe the atomic no-replace primitive instead of assuming it. Publishing a
  staged file into a name that must not already exist used `renameat2` with
  `RENAME_NOREPLACE` unconditionally on Linux, but the flag is a filesystem
  capability rather than a kernel one: WSL's DrvFs answers `EINVAL`, so every
  `aoci init` against a path under `/mnt/c` failed with
  `init_volume_create_failed aoci.meta.txt` while the identical repository
  initialized on ext4. A Windows checkout was reachable from WSL for every other
  purpose and not for this one. The flag is now tried first and, where a
  filesystem refuses it outright, the same guarantee is built from `link` plus
  `unlink`: `link` reports `EEXIST` for an occupied name and never replaces it,
  so a refusal still leaves the existing bytes untouched. Being over-broad about
  which errors select the fallback is safe by construction — the fallback
  carries the identical guarantee — while `EEXIST` and the other real answers
  are always propagated. Verified on DrvFs and ext4, and an opt-in test takes a
  directory so a filesystem no CI runner can reach is still checkable.
- Publish a staged file on exFAT under macOS. The Darwin no-replace primitive,
  `renamex_np` with `RENAME_EXCL`, was assumed to answer on every filesystem,
  and a probe run on two macOS runners showed it does not: exFAT returns
  `ENOTSUP`, so `aoci init` could not create a Volume on the one filesystem
  macOS and Windows share on an external drive. It is the shape DrvFs produced
  on Linux, found this time by measuring rather than by a report. The Linux
  repair does not port — its fallback is `link` plus `unlink`, and the
  filesystems that refuse the flag are the msdos family, which has no hard
  links — so Darwin reserves the name with `O_CREAT|O_EXCL`, which the kernel
  either grants or answers `EEXIST`, and then fills it. Every failure after
  the create removes the target, and both callers verify the published digest
  instead of trusting the write. One trap is recorded in the source: on Darwin
  `ENOTSUP` and `EOPNOTSUPP` are distinct errnos, unlike Linux, and
  classifying only the second would have left the fix inert while looking
  complete. The probe now measures exFAT, FAT32, and HFS+ as separate subtests
  on disk images it creates itself, and a filesystem it cannot measure fails
  instead of passing quietly.
- Prove the upgrade axis. All three black-box suites build every fixture with
  the binary under test, so a persisted preimage that changed *between*
  releases is invisible to them by construction — two such defects reached
  rc6 and rc7 and were caught by hand. `scripts/blackbox/mcp_upgrade.py`
  downloads every release in this changelog, verifies it against its own
  `SHA256SUMS`, builds and authors a repository to `aligned` with it, and then
  requires the binary under test to govern that repository without moving an
  identity, demanding a Scope Change, or rewriting a formal asset: 14 checks
  per released version over two configuration shapes. The second shape is the
  point. Every released `aoci init` writes an explicit `cognition_budget`
  block, so a fixture built only by `init` never resolves the frozen
  `LegacyPolicy` at all, and the suite stayed green against a deliberately
  broken freeze; `nobudget` strips the block before `scan`, reproducing every
  repository created before the block existed, and only that shape turns red.
  The suite runs on the nightly Full Confidence line because it needs Release
  assets, and a download failure fails the run rather than skipping the
  matrix. One exemption is deliberate: the newest changelog section may
  precede its release by the one commit the cut takes, so a 404 for that
  version alone is characterized rather than failed — the gate that must pass
  is the one that creates the release. Any older missing release, any other
  fetch error, and a matrix the exemption would empty still fail.
- Fold current database items out of Maintain transport. Every Database
  Cognition item in the `current` state carried its complete Entry text plus
  evidence and binding hashes while feeding no decision: candidates are built
  from the unbounded facts before the transport projection runs. A repository
  with a 52-table domain that needed nothing paid twenty full Entries per
  Maintain, and one 53 KB response was spilled to disk by its host. The
  summary keeps the count, and `aoci verify --json` and `aoci check --json`
  keep the full enumeration. The suites' host window drops with it from an
  assumed 64 KiB to a measured 48 KiB: bisected on a real host, 49,429-byte
  responses enter the model context and 51,916-byte responses arrive as a
  2 KB preview of a file. The response above had passed the old gate and
  died in production, which is the exact gap between assumption and
  measurement.
- Stop demoting delivered cognition to `invalid` over a pending refresh. The
  read path defaulted `cognition_state` to `invalid` and upgraded it only once
  `refresh_status` settled, so a receipt that had just passed a 10/10
  Attestation read `invalid` the moment the working tree carried in-flight
  edits — inviting a pointless Whole-Index redelivery instead of the Maintain
  cycle the state was pointing at. `invalid` is now reserved for identity
  breaks: no delivery in the session, or a receipt whose repository, service,
  or index no longer matches. A reliable identity-matching receipt under a
  pending refresh reads `uncertain`, which is what the refresh contract says
  drift is.
- Carry runnable `next_commands` on terminal, blocked, and evidence-required
  MCP results. The final Volumes Apply prescribed "Verify, Aggregate Check,
  Guide" in prose — names that exist nowhere on the nine-tool surface — and a
  blocked Maintain carried the bare token
  `explicit_orphan_remove_or_resolve_blocker` while the command that clears
  the block lived only in the CLI Guide; two hosts on two repositories stalled
  on exactly that gap. The command suffixes now live once in the machine
  contract, and the CLI Guide and MCP compose the identical spelling from
  them. The prefix is the running server's own absolute, quoted executable,
  because `aoci` is whatever path the host's MCP configuration names and need
  not be on `PATH`; when it cannot be resolved the field is omitted, since an
  absent advisory beats a wrong command. Placeholders such as `{agent}` are
  the Host's to fill. The field is additive and optional, and the scenario
  suite executes every returned command as returned: Verify, Check, and Guide
  exit 0 after the final Apply, and the acknowledge command clears the block
  it was returned for.
- Say what a raised budget does not buy, and why there is no staleness bypass.
  The scale boundary stated a token ceiling and left the reader to infer that
  raising it removes the limit. It does not: the budget bounds what may be
  written, never what a model can receive, and a Whole-Index is delivered as a
  chunk chain in which every round trip is a place a host compaction can void
  the chain. A repository whose plan estimate runs to several hundred thousand
  tokens has a role problem before it has a budget problem. The same guide now
  records why a content-volatile file whose cognition never changes gets a
  role change or a same-text resubmit rather than a per-file exemption from
  staleness: the source binding is the property the write chain protects.
- Make the release rehearsal run the release's own tooling. `release.yml` had
  moved to newer `checkout`, `upload-artifact`, `download-artifact`,
  `setup-go`, and `goreleaser-action` versions while `ci.yml`,
  `full-confidence.yml`, and `release-rehearsal.yml` stayed on older ones;
  every reference was correctly SHA-pinned with its version comment, so both
  existing contract tests passed and nothing reported the divergence. The
  rehearsal is the one that matters: it was packaging with older tooling than
  the release it rehearsed, so a packaging difference between those versions
  would clear the rehearsal and appear only in the tag-triggered signed run,
  the one that cannot be cheaply retried. All three now match `release.yml`
  exactly, and a new contract test requires an action referenced by more than
  one workflow to be pinned to one SHA, with no exceptions list.
- Run the black-box gate when a black-box suite changes. Full Confidence's
  push filter listed every internal package the suites exercise but not the
  suites themselves, so a fix to `mcp_scenarios.py` for a Windows-only
  attestation failure — section roots are written with forward slashes on
  every platform while the fixture path arrives backslashed — shipped without
  the gate that would prove it. `scripts/blackbox/**` joins the filter, and
  the Windows run it triggered is the proof for the platform that failed.

The first public availability date for v0.1.0-rc8 is 2026-09-03.

## v0.1.0-rc7

- Stop refusing to initialize a repository over files the rules already
  excluded. `aoci init` keyed its initial-scope approval on a counter that
  incremented for every tracked path a built-in rule excluded, so one tracked
  file under `vendor/`, `dist/`, `build/`, `coverage/`, `target/` or any other
  built-in generated directory refused initialization outright — and an excluded
  path is never opened, so its presence could not make initialization unsafe.
  Every remediation the refusal offered was wrong for that category: removing
  the files from Git or adding them to `.gitignore` both mean deleting them from
  the repository, `.gitignore` does not untrack an already tracked file, and the
  opt-in it named accepts only `sensitive` paths and reads the configuration
  file that only `init` creates. A repository that vendors its own framework
  source could not be initialized at all. Approval now keys on the counter
  `internal/fs` already maintained for it, which counts only paths whose content
  an explicit opt-in will actually read. Those still require a human, and every
  excluded file keeps its role and stays unread.
- Explain an initialization refusal with the reason that actually stopped it.
  Approval moved to the counter of paths an opt-in will read, but the message
  still branched on the retired one, so a repository blocked because its profile
  assigns no path to the index role was told instead that a tracked file needed
  an explicit decision. Following that advice deleted the file and reached the
  same refusal — the wrong-remediation shape this release exists to remove, left
  one function over.
- Stop letting one approval ratify past a safety boundary. A Managed Scope
  change reports `interaction_required` when a human reviewer may ratify its
  blockers, and the published partition names the blockers that carry no
  reviewer at all, `transport_constraint` among them. The derivation set
  `interaction_required` whenever *any* blocker was ratifiable, and the
  transport-constraint risk is only ever raised inside the coverage-reduction
  branch, which always contributes a ratifiable blocker — so the mixed set was
  the only reachable one, the unratifiable classification could never decide
  anything, and a change the previous release held closed on apply, authorize
  and approve alike could be landed with a single confirmation. The derivation
  now refuses the reviewer route as soon as one blocker is a safety boundary,
  which is what the contract says: the operator resolves the condition instead.
- Deliver the dimension-name diagnostic in the locale it was written for. A
  diagnostic that does not match the active locale is discarded whole and
  replaced by a generic message, and the canonical spelling of every dimension
  is Chinese — so quoting the accepted spellings inside an English refusal made
  the refusal collapse and point the operator at `.aoci/config.json`, which was
  not the problem. The previous release, which offered no hint at all, produced
  a better message on that path. A message now quotes only the spellings its own
  locale can carry, and the test asserts the rendered hint survives the guard
  rather than merely containing the right words.
- Keep the answer `aoci status --deep` gives a repository with no index. The
  Legacy-layout precondition was placed ahead of the absent-index branch and
  shadowed it, replacing "the index does not exist, so --deep cannot run; run
  aoci init first" with a raw filesystem error that also leaked an absolute host
  path into the machine-readable message.
- Hand back a budget remediation that runs. The remediation named `aoci scope
  preview`, and run literally that returns a status document with no preview
  artifact, after which `scope authorize` and `scope apply` both refuse for a
  missing `--preview-file`. `scope preview` emits that artifact only when it is
  given a candidate set, and a configuration-only change still needs one, empty.
  The sequence also has to keep its artifacts out of the worktree: a plan binds
  the repository state, so writing `preview.json` beside the sources changes the
  state the plan was minted against and apply refuses with
  `managed_scope_replay_mismatch` — the first attempt at a runnable remediation
  prescribed the repository root and therefore still did not run. `.aoci` is
  excluded from the Safe Inventory unconditionally, so the finding, the Guide
  instruction in both locales, and `docs/managed-scope-and-budget.md` now put
  every artifact under `.aoci/scope-change/`, and a test pins that the
  prescribed location leaves the plan identity untouched while the worktree
  does not.
- Say in `docs/upgrading.md` that an in-flight Scope Change approval does not
  survive the upgrade. An approval binds the preview envelope digest, and the
  host-independent path change removed two fields from that envelope, so a
  preview and approval minted by v0.1.0-rc5 are refused by v0.1.0-rc6 and the
  reverse is refused too. Nothing is written and no state is damaged, but the
  operator has to finish or discard the pair before replacing the binary. The
  v0.1.0-rc6 note claimed no in-flight approval was stranded; that was true of
  `plan_id` and not of the envelope.
- Ignore the machine-bound backup a host-integration installer writes. The
  installer backs a host config up before rewriting it, and the backup carries a
  timestamp, so it could not be listed as an exact path: the config was ignored
  and its backup, holding the same absolute host paths, was not.
- Fail the Actions version-comment gate when it inspects nothing. Its sibling
  has carried that guard since both were written; this one passed vacuously over
  an empty set, which is the same false green the pair exists to prevent.
- Corrections to the v0.1.0-rc6 notes, which were less accurate than the code.
  `aoci init` installs the Codex compaction prompt and reload hook only when
  both `--agent codex` and `--hooks` are given, not on `init` alone. The bounded
  standard input is two bounds, not one: the hook reads 64 KiB and fails open,
  while `update-entry` reads the Entries request limit and refuses; the command
  is `aoci update-entry`, not `aoci index update-entry`. The unconditional
  `.aoci` and `.git` exclusion lives in `internal/fs/safe_inventory.go`, not in
  `walk.go`.

The first public availability date for v0.1.0-rc7 is 2026-08-31.

## v0.1.0-rc6

- Keep a repository that never chose a cognition budget on the one it has. A
  `config.json` with no `cognition_budget` block resolves the machine default at
  runtime, and that resolved policy's identity is stamped in the Baseline and
  compared on every load — so raising the default would have moved the identity
  of every such repository, flipped budget alignment to false, and demanded a
  human-approved Scope Change the repository did nothing to earn. That
  population is reachable through fully supported commands, because `aoci scope
  rule`, `profile`, and `observe-policy` all write a scope policy and never
  materialize a budget. The legacy policy is now a frozen preimage with its
  identity pinned by a test that says, in the failure message, to revert the
  change rather than update the literal. The new-project default is a separate
  function that may move, and the two must never be collapsed back together.
- Raise the budget a new project starts with to 200000 target / 300000 warning /
  400000 max tokens. Only `aoci init` writes it, and only after proving
  `config.json` did not already exist, so no existing repository is touched:
  every repository created by rc1 through rc5 carries an explicit block and
  keeps it. At this repository's measured density of about 122 tokens per
  object, the previous 240000 covered roughly two thousand objects and the
  warning fired at about fifteen hundred, which put an ordinary large service in
  warning at its first authoring.
- Hand back the remediation a repository over its budget can actually run. The
  refusal reported a bare `cognition_budget_exceeded`, the Guide offered `aoci
  scope status` and an instruction to compress cognition, and `aoci scope budget
  set` — which has existed all along — was named in exactly one line of one
  document. Compression is the wrong answer for an index that grew because the
  repository did, and it was the only answer offered. The finding now carries
  the numbers that produced it and both levers, the blocked Guide carries Stop
  facts and the command that raises the budget, and the instructions state that
  a raise is a governed change requiring `aoci scope preview`, human approval,
  and `aoci scope apply`. `docs/managed-scope-and-budget.md` states that the
  published numbers are the new-project default rather than a system limit, and
  a test holds those numbers to the code that produces them.
- Report the Whole-Index that `aoci scope status` is actually governing. Under
  Volumes v1 it measured `aoci.txt` alone — the Root pointer, a few hundred
  bytes naming the other assets — and announced 101 tokens and zero Entries for
  a repository whose index is 58166 tokens over 476 objects. That is the command
  every blocked budget path hands the operator, so it told them their index was
  empty at the moment they were being refused for its size. Per-field costs and
  per-Entry violations now come from the object Volume, and the Whole-Index
  total is rebound to the complete declared asset set. Legacy repositories keep
  the single-asset measurement unchanged.
- Let a repository's own S quota declaration govern the gate that refuses its
  Entries. `internal/cognition` held a fourth, private copy of the quota rule
  that read the machine default directly and never looked at the Meta
  declaration, while the authoring contract handed to the model is built from
  that declaration: a repository declaring a wider band was told the wider
  number, authored to it, and was refused at the machine default by a message
  naming a limit the operator had already changed. No edit to the declaration
  could clear it. Resolution now runs through one place, and that place only
  ever loosens — a declaration wider than the machine default governs, a
  narrower one does not tighten. The asymmetry is deliberate: an error-level
  gate that honoured a tightening would make an already-persisted Volume
  unloadable the moment an operator narrowed their own Header, taking Verify,
  Check, Guide, Maintain and Overview down together. With the floor, nothing
  that loads today can fail after this upgrade, and a repository that could not
  load its own authored Entries now can. The declaration is read before any
  object Volume is judged rather than only for Volumes the Root happens to
  declare after it, on both the load path and the volume-commit path.
- Correct the published claim about that gate. `spec/public/s-field-discipline`
  stated that an over-quota S "emits warning-level violations that pass through
  without blocking persistence", which is what the curation check does and the
  opposite of what the Volumes v1 object gate does. The two gates, their
  different levels, and the reason they resolve a declaration differently are
  now stated. This repository already enforces that published numbers match the
  code; the divergence survived because a published behavioural claim had no
  such gate, so one was added.
- Name a dimension the header declared in a spelling the parser does not accept.
  Writing `#S-quota` where `#S quota` is expected was indistinguishable from
  declaring nothing: the operator's numbers silently became the machine
  defaults. For the E scale dimension it was worse — the declaration was
  discarded, the fallback dictionary substituted, and the operator's own
  declared symbol then reported as illegal against "the E scale line in the
  header", the line that had just been thrown away, which `aoci_update_entry`
  treats as a hard refusal. The accepted spellings did not change, because
  accepting more of them would turn a currently dark gate on for repositories
  whose header uses hyphens and break writes that succeed today. A rejected
  spelling is now reported as a declaration that is present and unreadable,
  quoted as written and alongside the accepted forms. It is reported only for a
  dimension that received no acceptable line, so a stray line beside a correct
  declaration stays silent.
- Stop paying for a formatter on every file on every call. `managedscope`
  recompiled a glob pattern for each rule and path pair — 171745 compilations
  over 48 distinct patterns for one `aoci check` — and `baseline.HashFile` ran
  `go/format.Source` over every Go file, which profiled at 94.7% of that
  function against 1.5% for the SHA-256 it supplements. A formatted digest is
  only ever consulted when the raw digest changed, so computing it for a file
  whose bytes are unchanged is work no judgement can use. Patterns are memoized
  on their exact bytes, and a caller holding the Baseline may supply it so an
  unchanged file skips the reparse. Every digest is byte-identical to a cold
  hash: reuse requires the raw digest, the size, and the normalized digest to
  agree before any stored value is carried over. `aoci check` on this repository
  went from 2.52s to 0.78s with `check --json` output unchanged byte for byte.
- Stop deciding Managed Scope path matching by asking the host filesystem.
  `filesystemCaseSensitive` probed the running machine and folded the answer
  into the applied scope identity, so one repository carried two different
  governance identities depending on whether it was checked out on Linux or on
  Windows. The equivalence bridge built over that re-evaluated every path under
  the opposite semantics and published an alternate identity when the roles
  provably coincided, which hid the difference without removing it: where a rule
  and a path genuinely differ in case, two platforms could not both be aligned,
  and one of them received a `scope_change_required` with no real cause.
  Matching now uses Git semantics — exact and case-sensitive — on every host,
  and the probe and the bridge are gone. The identity preimage deliberately
  keeps its case-sensitive form, so every receipt established on a
  case-sensitive filesystem stays valid unchanged. Only a receipt recorded under
  the historical case-insensitive semantics migrates, and where both semantics
  assigned the same roles its plan is identity-only — no role change, no Entry
  change, `aoci.txt` byte-identical — and policy-bound auto authorizes it
  without a human. Where they genuinely diverge it is a real role change and is
  authorized as one. `docs/upgrading.md` states the boundary and the command.

- Show a vanished Observe file in the plan the operator has to acknowledge.
  `scope status` keys an Observe removal on the source snapshot while the plan
  keyed it on the role map, and a file deleted from the worktree but still
  tracked by Git is evaluated as an unsafe filesystem object, so it stayed in
  the role map and read as reclassified by policy rather than gone. `status`
  listed it, the plan did not, and the review set `aoci scope acknowledge`
  submits could never match — the refusal named neither the extra path nor the
  missing one. The role map remains the key, because it is what separates a
  deliberate Observe-to-Exclude transition from a path that simply vanished;
  only the vanished set is added to what the plan reports.

- Close a staged host-agent Entries run that a later transaction has already
  superseded. Such a run could stay pending forever once a legitimate governance
  transaction had advanced the formal Index from the same preimage: the recovery
  path read every changed Index as unknown drift, even when a complete
  content-addressed receipt chain proved the staged run itself had written
  nothing, and nothing the operator did cleared the pending state. Closing one
  now requires a pristine stage-only run, no apply Ledger evidence, locked and
  stable Index, Baseline, and repository state, no pending transaction or CAS
  asset, and a unique gap-free, fork-free, time-ordered chain whose first
  receipt belongs to a transaction other than the staged batch. A stored closure
  is revalidated on every later pending check, so a deleted or tampered receipt
  reopens the run rather than leaving a Manifest flag to be trusted.

- Reload the cognition contract after a Codex compaction, and state why a probe
  cannot survive one. `aoci init` installs a compaction prompt and a reload
  hook, and the hidden `aoci hook codex-compact` emits developer context
  carrying a fresh refresh event id. The runtime contract and the public refresh
  spec now state the rule the hook serves: a compacted handoff carries no
  Whole-Index, Overview, Challenge, or Attestation body; an index receipt copied
  into a handoff cannot prove the resumed model's cognition; and a cognition
  probe is valid only when no compaction is known. A probe answered after a
  known compaction passes while proving nothing.

- Pin every GitHub Actions reference to a commit SHA, and stop letting an
  absent gate script report success. `release.yml` has been pinned from the
  start because it signs, attests, and publishes artifacts, but `ci.yml`,
  `full-confidence.yml`, and `release-rehearsal.yml` kept movable tags — and
  those three check out the source, run the gates, and decide whether the
  repository is green, so an upstream retag could change this repository's
  verdict with nothing visible in its own history. All 35 references in those
  three workflows now carry a 40-hex commit SHA and a comment naming the version
  it stands for, because a bare SHA can be diffed but not reviewed;
  `internal/safety` enforces both properties and fails if it inspects nothing,
  so it cannot pass while covering an empty set. The pins are the versions
  already in use resolved to their current commits, since pinning and upgrading
  are separate decisions. The `safety` and `check-deps` Makefile gates each ran
  their script only when the file existed and otherwise printed a skip notice
  and succeeded; a missing gate script is now a failure, because a broken gate
  that reports success is the same false green one layer down.

- Bound the standard input the CLI will read. The pretool hook runtime and
  `aoci index update-entry` both read stdin through an unbounded `io.ReadAll`,
  while the same repository already read `LimitReader(max+1)` on the Agent stage
  and curation protocols — the discipline existed and two entry points missed
  it. Both now read through one bound, and the two callers answer an oversize
  payload differently on purpose. Hook infrastructure must never block a
  workflow, and its input carries only a tool name and a path, so the hook fails
  open on either an oversize input or a read error and discards the payload
  rather than buffering it. `update-entry` refuses as a configuration error
  before any formal write, and also refuses `--entry` together with `--stdin`,
  because silently preferring one would write content the operator did not
  intend. A refused oversize input leaves the Index untouched.

- Make `aoci status --deep` behave the way it is documented. It is a
  Legacy-only command, but it ran against a Volumes repository and reported a
  drift set the Volumes governance path owns, so the public documents and the
  binary disagreed about one command. The existing write-path precondition is
  now reachable under a neutral name and answers both callers, because a second
  copy of a guard is how it silently stops covering one of them. The public CLI
  runtime contract states both this routing and the standard-input bound.

- Give every refused Managed Scope change a reviewer, or a stated reason there
  is none. A cognition coverage reduction planned under `inherit` with effective
  `auto` reported `interaction_required=false`, so `scope approve` answered
  `managed_scope_approval_not_required` while `scope apply` and `scope
  authorize` stayed blocked by `managed_scope_auto_authorization_blocked`: the
  change had no approver at all and the repository was stuck. The auto branch
  derived its answer from a single risk field, so exactly one of the twelve
  reasons `autoAuthorizationBlockers` can refuse was ever routed to a person.
  The answer is now derived from that same blocker set rather than a second
  hand-kept copy of it, and the reasons are partitioned once. Ratifiable, and
  therefore routed to independent review: posture and budget relaxations,
  high-risk content, P0 and P1 findings, cognition coverage reductions, and an
  already-decided explicit drop. Safety boundaries, which carry no reviewer
  because the operator must resolve the condition instead of approving past it:
  a transport-constraint basis, an incomplete retention review, an exceeded
  enforce-mode budget, an absent recovery direction, and any business-source
  write or postimage. An unclassified reason fails the build instead of
  defaulting, because both defaults are wrong — one recreates the dead end and
  the other would let an approval wave a safety boundary through. The public
  Managed Scope contract states the partition and the rule that both sets come
  from one enumeration.

- Stop refusing a Scope Change over a line ending. `internal/scopechange`
  compared sources by raw SHA-256 and so became the last consumer bypassing
  `baseline.EquivalentFingerprints` — the function whose own contract calls
  itself the single entry point for that judgement. An earlier release closed
  the same class in `internal/volumegovernance` and declared that package the
  only bypasser; nothing enforced the claim. `core.autocrlf` is the Git for
  Windows default, so one ordinary checkout left Verify, Check, and Guide
  calling a file aligned with no work to do while every Scope Change hard-failed
  on it with `managed_scope_index_source_stale`. Neither side offered a move
  that cleared the block, the operator concluded their Entries were unreadable,
  and upgrading could not help because the earlier fix never reached this
  package. No Entry was ever lost: the blocker fires only when the file is
  already an index-role object in the Baseline. Every comparison in the package
  is now classified rather than swept. Source equivalence runs through
  `EquivalentFingerprints` — the stale blocker, the coverage-reduction grading,
  the formal Volume and Root Baseline guards, and observed evidence drift —
  while identity bindings stay raw, because candidate source digests, Entry
  preimages, and the historical Root reconstruction must recover the stored SHA
  exactly. Tolerance is not silence: the Plan carries `source_line_ending_only`
  so the operator sees which sources were accepted as equivalent before the
  postimage Baseline records their new bytes. That field is omitted when empty,
  so a plan without such drift serializes exactly as before, its `plan_id` is
  unchanged, and no in-flight approval is stranded.

- Say in `docs/troubleshooting.md` that a committed tree-wide digest must
  exclude `.aoci`. A release process that hashes the whole tree and commits the
  result back covers `.aoci/baseline.json`, which is tracked by design, and the
  two form a fixed point: the digest depends on the Baseline, and the Baseline
  records the fingerprint of the file holding the digest. No pair of contents
  satisfies both, so the repository keeps one permanently stale Entry. This is a
  foreseeable interaction rather than a defect, and AOCI already makes the same
  decision internally — `internal/fs/walk.go` excludes `.aoci` and `.git`
  unconditionally to prevent self-swallowing, so the Business Source manifest
  never contains a governance asset. Nothing under `.aoci` participates in a
  build or in the source a review covers, so the exclusion makes such a digest
  answer its intended question rather than weakening it.
- Report one blocker per root cause. A Managed Scope policy that no longer
  matches its receipt already reports `scope_change_required`, but the business
  source manifest refuses to build in that state, and every manifest failure
  collapsed into one generic `business_source_manifest_invalid` whichever cause
  produced it. A reported project received both codes, and the second one named
  a subsystem that was working — so the operator investigated it and found
  nothing, because there was nothing to find. The derived report is dropped, and
  every other cause now carries its exact machine token instead of being erased.
  The cause is recognised through a sentinel rather than message text, so the
  rule survives a wording change.
- Hand back a remediation the repository can actually run. The Volumes Guide
  reaches its scope-change instruction only after the baseline-missing branch has
  returned, so a Baseline always exists there and `scan` always refuses — yet the
  instruction ended by offering `scan` anyway. It now states that a Baseline is
  present and names the governed Scope Change as the path.

The first public availability date for v0.1.0-rc6 is 2026-08-30.

## v0.1.0-rc5

- Stop treating a line-ending rewrite as a reason to stop governing a
  repository. `internal/volumegovernance` compared formal Volumes by raw
  SHA-256, making it the one consumer in the repository that bypassed
  `baseline.EquivalentFingerprints` — the function whose own contract declares
  it the single entry point for that judgement — and therefore the one place
  that ignored `line_ending_tolerance`, which defaults to true. `core.autocrlf`
  is the Git for Windows default, so an ordinary Windows checkout rewrote every
  Volume and hard-blocked the Guide over a difference the team policy already
  calls equivalent, while identical rewrites of business sources stayed
  authorable. Such a difference is now reported as
  `code_volume_line_ending_only` (with `root_`, `meta_`, and `database_`
  siblings) carrying the repair, and does not block.
- Refuse a `scan` that would publish a Baseline without the Volumes it governs.
  Scan takes its inventory from Git, so a formal cognition asset covered by
  `.gitignore`, `.git/info/exclude`, or `core.excludesFile` was silently absent
  from the Baseline; the repository then failed far away on a blocked Guide that
  named neither the rule nor the file. The refusal names both, and `--dry-run`
  reports it rather than promising a scan that would fail.
- Report Root and Meta drift. Nothing checked them, so a repository was aligned
  according to Verify and Guide while every Scope Change refused over the same
  bytes, and only one of those authorities named a file. Both now use the
  vocabulary the Code and Database Volumes already use, under the same condition
  a Scope Change refuses on.
- Give new repositories the line-ending protection AOCI applies to itself.
  `init` writes a `.gitattributes` normalizing text to LF, and never rewrites an
  existing one.
- Say when the base Go toolchain is older than `go.mod` requires, instead of
  reporting it as a supply-chain fault. The `licenses` and
  `opengauss-connector` gates pin `GOTOOLCHAIN=local` so the audit reports one
  Go identity, and under that pin an older base install stops them — but
  `check-opengauss-connector.sh` wraps every `go mod download` failure into
  "could not download the pinned upstream module", so a base install one patch
  behind read as a compromised or unreachable upstream. `make full` now
  compares the base toolchain against the `go` directive first and, when it is
  older, names both versions, explains why a plain `go version` can disagree,
  and offers either installing the newer Go or pointing `GO_BIN` at one already
  on the machine. The comparison is `>=`, so a newer base install is never
  blocked.
- Show the confirmation prompt before the phrase is read, not after the command
  has exited. The library entry point buffers both writers into memory and
  flushes them once Execute returns, so every TTY digest confirmation wrote its
  prompt into a buffer and then blocked on stdin with nothing on screen. The
  prompt carries the exact phrase the operator has to type, so the one thing
  they needed was the one thing they could not see: they typed blind or gave up,
  and the phrase appeared only alongside the failure. The prompt now goes
  straight to the process stderr the confirmed branch has already proven is a
  terminal. Every `scope approve`, `scope safety approve`, `baseline scope
  approve`, `cognition bootstrap`, and `cognition migration` confirmation is
  affected.
- Let an approval land in a file instead of being carried by hand. `scope
  approve`, `scope safety approve`, and `baseline scope approve` take
  `--out-file`, so the artifact `scope apply --approval-file` needs is written
  where it is wanted rather than printed to stdout for the operator to
  redirect. Forgetting that redirect silently discarded a confirmation that
  cannot be reused. The path is checked before the human is asked, so a bad
  path never costs a confirmation; the file is created only when nothing is
  already there, and is readable by its owner alone, because until the change is
  applied anything that can read it can stand in for the human who typed the
  phrase.
- Give a Managed Scope posture relaxation the reviewer it always needed. Auto
  authorization correctly refuses to let a posture ratify its own weakening, but
  refusing was only half the contract: `interaction_required` was derived from
  the weaker desired mode, so desiring `auto` also decided that no reviewer was
  needed and the blocked change had no approver at all. Once left, `auto` could
  not be re-entered by any governed path. A relaxation now reports
  `interaction_required` and is authorized under the posture the current
  Baseline receipt proves, so exactly one `scope approve` ratifies it while
  `policy_bound_auto` still refuses it and ordinary auto plans stay fully
  automatic.
- Stop counting a deleted file's stale Baseline record as a cognition coverage
  reduction. A path the current Safe Inventory no longer sees has neither an
  Entry nor source bytes left to lose, so retiring its record is bookkeeping;
  excluded paths remain in the evaluation, so an existing source that still owes
  an Entry is unaffected and keeps raising P1. Previously one such record — a
  file deleted three weeks earlier — forced a pure policy change to high risk and
  demanded a human approval that protected nothing.
- Say what a Managed Scope confirmation actually approves. The prompt now leads
  with the effects that matter — cognition Entries removed, files losing Index
  coverage, a weakened posture, a relaxed budget, high-risk content admitted —
  and states plainly when a change carries none of them. A confirmation phrase
  binds the approval to one exact plan; it was never meant to be the only thing
  the approver could read.
- Index the three MCP black-box harnesses. They are executable contracts run by
  name with their own preconditions, which is exactly what the admission rule
  admits, and each Entry now carries the precondition a reader needs: conformance
  expects an established repository and zero formal writes, scenarios writes only
  disposable fixtures, and lifecycle needs Docker for the database suite while
  `repo-c` reaches aligned without drift. The earlier exclusion rested on a wrong
  cost model — an Entry is about 110 tokens of FRAS, never the Python body — so
  its recorded reason is corrected rather than deleted. Three Entries cost about
  700 tokens against a 120k target.
- Managed Scope approval mode is now `review`: applying the harness change
  required independent human review, because any Scope Change re-evaluates every
  role and a Baseline record for a file deleted in `82120db` therefore appears as
  a coverage reduction. Policy-bound auto authorization correctly refused it.
- State the repository's verification obligations and its Whole-Index admission
  rule in `AGENTS.md`, where every Agent session reads them. The gate table maps
  a kind of change to the gate that actually covers it, and it records the fact
  no gate output carries: `clean-room-smoke`, `licenses`, `race`, `vuln`, and
  `database-integration` run only under `make full`, so a green `make fast`
  proves nothing about them. The admission rule states that a test earns an
  Entry only when it is an executable contract run by name with its own
  preconditions; ordinary package tests stay `observe`, and a test that locks a
  fact is recorded in the locked object's `S`. A cross-layer test now fails when
  any `*_test.go` acquires an Entry and when either rule is dropped from
  `AGENTS.md`.
- Have `aoci init` add the agent host configuration it just wrote to the
  repository's `.gitignore`. Those files carry machine-bound absolute paths, and
  a committed copy silently no-ops another machine's `init` because every
  installer detects an existing entry by key presence. The timing is what made
  this worth fixing in `init` rather than in prose: Managed Scope roles are fixed
  by the first `scan`, `scan --force` cannot advance them, and removing a path
  afterwards is a coverage reduction that needs an approved Scope Change — so a
  default `init` then `scan` used to leave a machine-bound file as a permanent
  authoring target. `init` appends under its own marked block, never rewrites
  maintainer content, skips any path Git already tracks, and does nothing when no
  host configuration was written.
- Split the one-step setup instruction in both public READMEs into the two turns
  it always was. The index is authored through AOCI's MCP tools, and the server
  `init` writes is not loaded in the session that wrote it, so the old single
  prompt asked the Agent to finish work it could not reach. The first
  instruction now runs `init` and `scan`, asks for any configuration a host does
  not write itself, and stops with an explicit restart hand-off; the second
  confirms the MCP server and builds the index. `scan`, which establishes the
  Baseline every later step needs, was missing from the one-step path entirely.
- Say in both READMEs how to tell which AOCI a host is actually connected to:
  `cognition_receipt.mcp_service_version` and `runtime_repository_root` from any
  Overview `check_only` response or any Maintain response, and the `command` in
  the project's `.mcp.json` or the equivalent host configuration for the binary
  path. Replacing bytes on disk does not change a running MCP process.
- Carry the `aoci scope acknowledge` remediation in a blocked Volumes Guide whose
  Observe evidence is pending review. `observe_change_policy` defaults to
  `review_required`, so an ordinary edit to any Observe-role file blocks
  authoring; the Legacy Plan already routed that state to acknowledgement, while
  the Volumes Guide reported a bare `observed_pending` finding with no command.
  The response now adds the scope status and acknowledge commands, an
  `observed_pending` stop with cause and safe next action, and the instruction to
  review the reported evidence before acknowledging.
- Show the index header both public READMEs previously only described: the Root
  manifest that declares each participating Volume with its kind, path, format,
  dependency, and activation state, and the Meta header that carries the object
  protocol, the FRAS discipline, the machine limits authority, S admission, and
  the S quota. Each locale quotes what its own `aoci init` writes, and a
  cross-layer test binds every quoted line to the rendered template and the
  machine S quota, so a template or limits change cannot leave the published
  example describing a header the binary no longer produces.
- Correct published facts in the release-facing READMEs: the status badge named
  the superseded `v0.1.0-rc3`, the black-box suites were advertised as 44
  conformance checks, 22 fault-injection scenarios, and two lifecycle fixtures
  when they are 46, 30, and three, the English documentation map linked the
  Chinese Windows host-agent original instead of its English rendering, and the
  one worked FRAS example separated `A` items with semicolons where the public
  contract and every shipped Entry use commas.
- Make the conformance check count a property of the suite rather than of the
  repository it is pointed at. The Overview chain is tallied as two aggregate
  checks instead of two per chunk, and the probe pair is graded unconditionally,
  so the published number no longer moves when an index crosses a chunk boundary
  or a probe is not issued, and `AOCI_REPO` runs against a foreign target no
  longer look for this repository's documents.
- Carry the issue #8 `aoci cognition bootstrap` correction into the Chinese
  README, which had kept the pre-fix wording: bootstrap never targets an
  initialized Volumes v1 repository, and a Volumes skeleton with zero Entries is
  established through `aoci scan`, then Guide and no-argument `aoci_maintain`.
- Make the black-box suites enforce their own published numbers. Conformance and
  scenarios now fail when the count printed by the run disagrees with any
  document that advertises it, and the lifecycle suite fails when a committed
  fixture is not named where the suites are advertised, so these counts cannot
  drift silently again.

The first public availability date for v0.1.0-rc5 is 2026-08-17.

## v0.1.0-rc4

- Add a narrow openGauss 6.0.5 LTS A/PG Schema Evidence collector, backed by a
  reproducibly patched official Connector v1.0.8, strict remote `verify-full`
  TLS, fail-closed unsupported catalog handling, and disposable real-engine
  acceptance without changing Evidence v1 or the nine-tool MCP surface.
- Expand the fixed general-purpose Code and Database starter A/B dictionaries,
  make all C importance digits from 1 through 9 available, retain optional D
  grammar and the existing E scale, and use `EG7T` as the starter Code example.
- Reserve starter `G` for genuinely cross-domain objects and `Z` for understood
  objects that fit no named category; evidence gaps do not become `Z` or S
  constraints. The new defaults affect only fresh initialization and do not
  migrate or retag repositories with an existing formal Meta.
- Report exact Code candidate binding mismatches and distinguish
  `code_plan.batch_id` from the cross-domain `authoring_batch.batch_identity`
  without changing the nine-tool MCP surface or request Schema; actual source
  drift remains a stopped replan condition instead of a copied-field repair.
- Expose the aggregate Check command in an authoring-required Volumes Guide and
  close the final successful batch through Verify, Aggregate Check, and Guide
  while preserving intermediate-batch and Legacy Entries Stage behavior.
- Return the same Verify, Aggregate Check, and Guide closure directly from a
  successful final Volumes Apply, while leaving paged, Legacy, and Cognition
  Optimization actions unchanged.
- Advance an already-managed Root fingerprint in the same Database Cognition
  Bootstrap Baseline postimage as the Root descriptor update, and narrowly
  reconcile the canonical historical state left by earlier Bootstrap versions.
- Add a session cognition line to `aoci_search`, `aoci_get_entries`, and
  `aoci_header`, and an optional two-question cognition probe on a
  `check_only` Overview, so a Host can tell whether it still holds the
  delivered Whole-Index instead of re-requesting it. The line is computed from
  session facts with no repository scan, receipt identity drift never raises
  it, and the probe measures recall without advancing the refresh generation.
- Grade the Whole-Index Attestation as assimilation rather than verbatim
  recall: the Challenge passes at 80 percent or better with at most one object
  identity miss, core F is judged by normalized token similarity that splits
  Han, Kana, and Hangul into character bigrams so every Locale meets the same
  floor, and object identity and Tag stay exact. `fail` is reserved for a
  foreign envelope or no correct ordinal; every other shortfall records
  `partial`, so an honest complete-coverage claim can no longer grade below
  the same answers submitted with a hedged one.
- Accept `host_delivery_confirmation` and `model_cognition_attestation` in one
  call or in separate calls in either order. Both halves bind the same
  delivered body, so the session remembers each half per body and grades the
  merged evidence; an explicitly carried half supersedes the remembered one,
  and a fresh complete delivery resets that memory.
- Size one authoring batch for the Host tool-result window. The team key
  `code_cognition_batch_entries` (machine default 20, wire ceiling 200) sets
  how many candidates one Maintain asks the model to author inline, and
  Maintain keeps per-item governance enumerations to a leading sample with
  complete counts under `governance.list_truncation` and `sets.review_total`.
  Candidates, plans, and receipts stay complete, `aoci verify` and `aoci check`
  still list every item, and the Database Evidence byte gate defaults to
  64 KiB.
- Return structured repair findings instead of an internal error when an
  enforce-mode cognition budget rejects an Entry: every violated field carries
  `candidate_index`, `field`, `actual_tokens`, and `max_tokens`, whole-index
  excess and violations outside the batch stay a batch-level stop, and a CJK
  `S` field that crosses its token band is now a locatable repair.
- Accept model-authored `R` exactly as written: AOCI never checks one Entry's
  relations against another Entry, so a relation whose target is missing,
  unmanaged, scheduled for a later batch, or ambiguous by bare name is
  persisted unchanged and produces no Finding. `aoci_update_entry` no longer
  returns `impact_relation_unresolved`, `impact_relation_ambiguous`, or
  `impact_relation_invalid`; per-Entry FRAS structure, the tag dictionary, the
  C-driven S quota, source binding, and the projected budget stay enforced,
  and a newly authored or changed relation must still use a canonical `code:`
  or `database://` identity.
- Stop letting `R` reschedule a Code authoring batch: a submitted batch is no
  longer answered with a zero-write `code_candidate_relation_replan_required`
  replacement plan, so a repository whose Entries reference each other across
  batches, including a mutually-referencing cluster larger than the machine
  Code batch size, now reaches `aligned` in the ordinary rolling batches
  instead of replanning. Receipts issued before this change still load, so a
  plan already in flight survives the upgrade.
- Keep `R` references from other Entries from blocking ordinary
  `aoci_remove_entry` orphan removal, which no longer fails with
  `remove_orphan_relation_still_valid`, and from making a legacy `aoci.txt`
  Index `ineligible` in `aoci cognition migration snapshot` when one relation
  names a path that is gone. Any dangling annotation left behind stays
  model-owned until the model's next Whole-Index read; orphan proof, Guard,
  exact preimages, and the existing Entries recovery path are unchanged.
- Report `R` problems only from the Entry line itself: `aoci index entries
  check` still warns about that line's own form, such as an empty item, a
  placeholder mixed with real targets, or a full-width comma, and those
  warnings still never reject an Entry; it no longer resolves targets on disk
  to warn that one is missing, duplicated, self-referencing, or not a regular
  file, and `aoci cognition system relations` reports no relation `findings`.
  The hard safety gate on the actual write `path` is unchanged.
- Carry the `aoci scan` remediation in a blocked Volumes Guide that has no
  Baseline: the response adds the `scan` command, a `baseline_missing` stop
  with cause and safe next action, and the instruction to author nothing
  before a Baseline exists. An initialized Volumes repository with zero
  Entries is completed through scan, Guide, and no-argument Maintain;
  `aoci cognition bootstrap` governs only an uninitialized repository or the
  exact zero-Entry Legacy minimal skeleton.
- Roll a partially written `[code,database]` receipt batch forward when the
  identical evidence-bound candidates are resubmitted, so an interruption
  between the Code and Database writes finishes the remaining Volume instead
  of stopping at `code_candidate_plan_stale` behind a pending
  `.aoci/transactions` receipt; the roll-forward still requires a version-4
  recovery receipt proving that Volume's own postimage, and the fixed
  Code-then-Database order, `[code]`, and `[database]` batches are unchanged.
- Carry the plan-time Curation exclusions in the managed-scope-change envelope
  as `curation_exclusions` and replay them when verifying after publication,
  so a reviewed `curation.json` exclude decision for an already baselined path
  applies and archives as one transaction instead of leaving a complete
  transaction that can never be archived; envelopes without the field keep
  recomputing exclusions from the current Baseline, and `envelope_version` is
  unchanged.
- Keep the partition facts of mid-level tables when linking multi-level
  PostgreSQL partitioning: a table that is both a partition and a partition
  parent now records `parent_object` and `bound` while retaining
  `partitioned`, `method`, `expression`, and any `child_objects` already
  linked to it, instead of being rewritten as a non-partitioned leaf; the
  narrow non-partitioned openGauss profile and Evidence v1 are unchanged.
- Name the cause when `aoci init` stops with
  `managed_scope_auto_authorization_blocked`: the bilingual message now
  separates tracked paths excluded by a built-in safety rule (up to five
  named, the rest as a +N remainder) from a profile that assigns no path to
  the index role and from configured exact high-risk opt-ins, pointing the
  first two at `aoci scope safety` and `--scope-profile production`; `--json`
  reports `error_code` as that machine code instead of the generic `config`,
  and the exit code is unchanged.
- Record the effective apply authorization mode in the Managed Scope Baseline
  receipt as `apply_authorization_mode`, and raise
  `approval_policy_relaxation` when a Scope Change runs under a mode weaker
  than the one that receipt records; that risk is `high`, blocks
  `policy_bound_auto`, and forces interaction under `legacy`, so a team's
  review posture can no longer be lowered and self-ratified inside the same
  transaction. A receipt written before this field is not retroactively
  blocked, so the guarantee starts at the first receipt that records a mode;
  an unrecognized recorded mode fails closed.
- Accept a Managed Scope Baseline receipt recorded under the opposite
  filesystem case semantics when every managed path provably takes the same
  role and the same fingerprint participation under both, so a Baseline
  established on a case-sensitive checkout no longer stops a case-insensitive
  one with `scope_change_required`. The receipted value becomes the reported
  `desired_policy_identity`; any real case divergence leaves
  `alternate_policy_identity` empty and keeps the stop.
- Route every read-only Git query against a scanned repository through one
  hardened invocation that disables `core.fsmonitor`, `core.hooksPath`, and
  `core.pager` on the command line, so a target repository's own `.git/config`
  can no longer point those reads at a program for Git to run while it walks
  the working tree. Safe Inventory collection and business-source manifest
  building both use it; file listing still passes `core.quotepath=false`,
  every call still sets `GIT_OPTIONAL_LOCKS=0`, and the reported tracked,
  untracked, and ignored facts are unchanged.
- Stop the Windows-only non-atomic overwrite fallback of `AtomicWrite` from
  destroying the previous content by renaming the target to a same-directory
  backup before the retry, restoring that backup when the retry fails, and
  keeping both copies with both paths named in the error only when even the
  restore fails; the fallback still runs only after a normal atomic rename
  has failed and never on other platforms.
- Pin `* text=auto eol=lf` in `.gitattributes` so a source checkout is
  byte-identical on every platform: the Windows default `core.autocrlf=true`
  can no longer rewrite tracked text to CRLF, so a Windows checkout still
  matches the raw-byte Baseline instead of leaving `aoci_maintain` blocked on
  the whole tree. Every tracked text file is already LF, so the
  repository-wide renormalization changes no committed bytes.
- Report `service_binary_replaced_on_disk: true` in the Volumes
  `aoci_maintain` result, `aoci_rules`, and the final Overview metadata when
  the service binary's on-disk size or mtime no longer matches what the
  running process started from, so restarting the host MCP integration
  becomes a machine fact instead of manual diagnosis. The fact is advisory:
  it blocks nothing, is absent when there is no drift, counts a vanished
  binary as replaced, stays off when the startup probe records no identity,
  and does not change the nine-tool MCP surface.
- State where the running version and binary path come from in the Runtime
  Rules and the AGENTS integration block: the service version is
  `cognition_receipt.mcp_service_version` in any `check_only` Overview or
  Maintain response, the binary path is the `command` in the project's
  `.mcp.json`, and the CLI need not be on `PATH`, so a missing shell command
  never means AOCI is absent.
- Add three standalone black-box suites under `scripts/blackbox/` that drive a
  built `aoci` binary as a real stdio MCP client and never import internal
  packages: `mcp_conformance.py` makes 58 read-only checks of the handshake,
  the nine-tool registry, input Schemas, response shapes, and malformed input;
  `mcp_scenarios.py` runs 30 fault-injection scenarios for cursor replay and
  tampering, write-lifecycle rejection, crash injection, and racing writers
  over disposable fixtures; and `mcp_lifecycle.py` takes three frozen fixture
  projects, including a 453-object one, from `init` through incremental
  maintenance, Database Evidence acceptance, schema drift, multi-batch
  authoring, and re-alignment, with an optional real-agent model track. Every
  suite now also asserts that no non-Overview tool response exceeds 64 KB
  under default configuration, so a response can never grow past what an
  ordinary Host displays inline. All three need only Python 3, git, and a
  binary, honor `AOCI_BIN`, and ship with a repository clone rather than with
  Release archives.
- Correct the public delivery contract in
  `spec/public/aoci-overview-delivery-v1.txt` and `docs/overview-delivery.md`:
  an exact replay of a genuine cursor idempotently re-serves the identical
  Chunk bytes, and because a cursor is re-derivable from its bound facts
  alone, an unchanged Index and `chunk_tokens` accept the same cursor across
  MCP process restarts. Invalid, missing, reordered, and cross-chain use
  still fails closed, `overview_snapshot_changed` and
  `overview_chunk_tokens_changed` still require a restart at Chunk 1, no
  delivery Session or transaction is persisted, and the Volumes governance
  binding remains in-memory session state that does not carry across
  processes.
- Correct the `aoci_remove_entry` description and the Volumes and system
  cognition Specs to state the behavior the machine actually has: an R
  reference from another Entry never blocks orphan removal, a dangling
  annotation left behind is model-owned semantics handled on the next
  Whole-Index read, and relation content produces no Finding, so `findings`
  stays in the public shape and stays empty. Removal and projection behavior
  is unchanged.
- Document the shipped `meta` scope of `aoci_overview` and the additive
  `aoci_maintain` input `intent=cognition_optimization` with its optional
  `object_refs` filter of canonical `code:` references in
  `aoci-cognition-volumes-v1.txt`, and cross-reference that intent from
  `aoci-database-cognition-authoring-v1.txt`, where it never applies to
  Database assessment. `project` and `meta` each deliver Root + Meta, no MCP
  tool is added, and ordinary no-argument Maintain is unchanged.
- Renumber the first-section items of the `aoci_rules` runtime-rules contract
  from `5.`-`8.` to `4a.`-`4d.` and prefix the `en-US` section headings with
  `Section `, so an item number no longer collides with the deliberate global
  `5.`-`18.` sequence of the later sections or with a section number. Item
  bodies stay byte-identical in both official locales.
- Stop the `aoci cognition` and `aoci database` group help from claiming
  read-only behavior neither group has: `cli.short.cognition` now names
  governed Apply workflows next to layout planning, since the group carries
  `aoci cognition bootstrap apply` and `aoci cognition onboard apply`, and
  `cli.short.database` scopes its read-only claim to database access, since
  those workflows write local Schema Evidence and advance the evidence
  Baseline. Both official locales change together; no command, flag, or
  runtime behavior changes.
- Correct the Git claim in `docs/install.md` and `docs/supply-chain.md`: the
  binary starts and non-Git directories are scanned without it, but Safe
  Inventory invokes the host `git` executable in any root holding `.git` for
  tracked and ignored authority and fails closed with
  `safe_inventory_git_unavailable` when that executable is absent. GitHub CLI,
  Cosign, Go, and SBOM readers remain verification-only with no runtime
  dependency.
- Document that the host configuration written by `aoci init --agent <name>`
  (`.mcp.json`, `.claude/settings.json`, `.codex/config.toml`,
  `opencode.json`) embeds machine-bound absolute paths and belongs in
  `.gitignore`, and add a moved-binary-or-repository troubleshooting entry:
  the Claude and Codex installers detect an existing entry by key presence,
  so re-running `init` keeps the stale paths and `aoci doctor` still reports
  those integrations as installed while the server fails to start, whereas
  OpenCode fails closed on an `mcp.aoci` conflict; recovery is to remove the
  stale `mcpServers.aoci`, `[mcp_servers.aoci]`, `mcp.aoci`, and `PreToolUse`
  entries and re-run `init` from the new location.
- Scope the Windows Host-Agent guide to the layout it describes, marking its
  Entries/Header/Curation Stage sections Legacy, routing Volume-first
  repositories to the live Guide with ordinary no-argument `aoci_maintain` and
  `aoci_update_entry`, replacing the old `aoci_overview` size-threshold
  fallback with the current `continuation_required` chunked delivery, and
  recording the evidence-driven automatic replan, Resume, and Rollback
  closures for a `stopped` write. The "F length is never machine-blocked" rule
  now covers Legacy v1 Entries only, because FRAS v2 hard-limits a Volumes v1
  object's `F` to 160 runes.
- Add English renderings of three Chinese-only documents:
  `docs/contract-authority.md`, `spec/public/s-field-discipline.en.txt`, and
  `docs/windows-host-agent.en.md`, reachable from `AGENTS.md`,
  `spec/public/README.md`, `docs/troubleshooting.md`, and a new pointer in
  `docs/windows-host-agent.md`. The Chinese files remain the normative
  originals; the renderings carry no machine-scanned declaration and open no
  second rule authority.
- Expand both public READMEs with the Volume-first layout, the three-stage
  workflow, cross-Agent and cross-session reuse of one Whole-Index, and a
  verbatim excerpt of the starter tag dictionary with a worked reading of one
  compact tag; each repository's formal Meta remains authoritative.
- Build every gate and the signed release from the single `go.mod` toolchain
  directive, now `go1.26.6`, so release archives carry the same patched
  standard library that fast CI, full confidence, and the rehearsal verify.
- Preserve the nine MCP tool names and their stable identity, FRAS v2, and the
  existing Index and Baseline formats; every response change in this release
  is an additive field.

The first public availability date for v0.1.0-rc4 is 2026-08-15.

## v0.1.0-rc3

- Add an explicit `cognition_optimization` intent to `aoci_maintain` so a user
  can ask the model to review already-aligned Code Entries without source
  drift, while keeping ordinary maintenance behavior unchanged.
- Select optimization candidates deterministically from current Entry cost and
  C-band budget facts, require complete Entry submissions, and preserve the
  rule that AOCI itself does not generate, truncate, or compress semantics.
- Keep unchanged optimization submissions free of formal Index or Baseline
  writes, and reuse the existing atomic update, Baseline, Managed Scope,
  Recovery, and checkpoint paths for replacements and retries.
- Fix explicit Volumes Code and all-scope maintenance routing without changing
  Legacy or Database Cognition boundaries.
- Improve the bilingual public README, release-first one-step installation
  guidance, and self-contained Release archive branding.
- Preserve the nine MCP tool names and their stable identity, FRAS v2, and the
  existing Index and Baseline formats.

The first public availability date for v0.1.0-rc3 is 2026-08-10.

## v0.1.0-rc2

- Improve evidence-backed S-field authoring guidance for high-importance
  cognition objects while preserving `S:-` when no qualifying constraint exists.
- Prevent neighboring Entries from determining the current object's S field,
  and add bilingual authoring-contract and compatibility coverage.
- Make signed-package installation and verification links usable from Release
  archives, and clarify source-build versus signed-binary version identity.
- Preserve the existing public Specs, FRAS v2 machine contract, and nine-tool
  MCP surface.

The first public availability date for v0.1.0-rc2 is 2026-08-10.

## v0.1.0-rc1

- Establish the public AOCI-CODE CLI and MCP runtime under the canonical Go
  module `github.com/aoci-spec/aoci-code`.
- Preserve the `aoci` binary and the reviewed nine-tool MCP contract.
- Publish the public runtime contracts under `spec/public/`.
- Add public build, test, security, integration, and supply-chain guidance.
- Prepare the FSL-1.1-MIT legal assets for authorized public distribution.

v0.1.0-rc1 was first made publicly available on 2026-08-08.

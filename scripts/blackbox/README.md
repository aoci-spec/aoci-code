# Black-box verification suites

Four standalone Python suites exercise a built `aoci` binary strictly from
outside the process: they speak the public stdio MCP protocol and the public
CLI, never import internal packages, and use only the Python standard library.
Two runners written in Go take the same outside stance. They ship with
the repository clone (binary Release archives do not include `scripts/`).

| Suite | Proves | Needs | Typical time |
| --- | --- | --- | --- |
| `mcp_conformance.py` | The MCP wire surface honors its contract: handshake, the nine-tool registry, input schemas, response shapes, error behavior, clean handling of malformed input, and a locale twin lane that repeats the locale-dependent checks on two throwaway fixtures initialized with `--locale en-US` and `--locale zh-CN` (human sentences follow the locale; keys, machine fields, error codes, and digests do not). Read-only on the host repository. | python3, git, a built binary | seconds |
| `mcp_scenarios.py` | Safety under hostile handling: cursor replay/tampering, write-lifecycle rejections, crash injection during Apply, racing writers, and the pre-write hook (`aoci hook pretool`) under the Claude Code stdin-JSON and Codex flag shapes: fail-open on bad input, Entry injection, and the strict stale block with each agent's exit code. Disposable fixture repositories; the host repository is only read. | same as above | minutes |
| `mcp_lifecycle.py` | Complete lifecycles on three frozen realistic projects: `repo-a` (a TypeScript service) and `repo-b` (a Python + MySQL service) run from `init` through incremental maintenance, database Evidence, drift, re-alignment, the governance walks (curation probes, post-scan exclusion, a pending policy edit over a changed source, and accepting SQLite Evidence before Code authoring), and the bring-up lanes (a git submodule boundary, `exclude_root_dirs` roles with `config set` normalization, `remove-entry --preview` and the real removal of an orphan, the `source manifest` and `capabilities` machine documents, a zh-CN run compared with an en-US run of the same commands: no en-US sentence fragment in the human output, identical `--json` machine fields, and a Locale switch of an aligned repository: Root marker, configuration, and Baseline in one transaction, Meta and Code bytes unchanged, the re-rendered AGENTS block as the only new work, and a byte-exact round trip), while `repo-c` (a 453-file layered service) additionally exercises multi-batch authoring at the real machine batch limit, including a relation cycle that spans every batch. An optional model track drives a real AI agent through the small repositories. | above + Docker for the `database` suite; OpenCode + a model subscription for the model track | minutes; model track depends on the model |
| `mcp_upgrade.py` | The upgrade axis: a repository built and authored by a *previously released* binary stays governable by the binary under test — no identity moves, no Scope Change is demanded, no formal asset is rewritten. Every release in the CHANGELOG is downloaded, checksum-verified, and probed in ten repository shapes; the tenth turns the axis around, so each release also has to read a repository the binary under test wrote. `--self` runs the same shapes with the binary under test in both roles, before a tag exists. | above + network access on the first run (binaries are cached; `--self` needs none) | minutes |
| `longrun-refresh/` (Go; `make longrun-refresh`) | The long-running cognition refresh contract against a real stdio MCP server over two disposable Git repositories: the 29-versus-30 semantic threshold, compact `check_only`, Dirty delivery marked unreliable, a simulated Host compaction with a partial Attestation, three-reason merging, one injected `repair_required` correction, and final Verify/Check/Guide alignment. Writes a JSON report; see its own README. | go, git, a built binary | seconds |
| `legacy-migration/` (Go; `make legacy-migration`) | The one exit from the read-only Legacy layout: a repository a Legacy-authoring release built and aligned migrates through onboarding and a host-dialog approval to aligned Volumes v1, every Code Entry carried byte for byte, by running only the commands each result names. | go, git, python3, a POSIX shell, a built binary, network once for the release binary (cached) | seconds |

## Running

Build or obtain a binary first, from the repository root:

```bash
make build          # or: export AOCI_BIN=/path/to/downloaded/aoci
```

Protocol conformance (62 checks, read-only): the host repository is only read;
the locale twin lane mints its two fixtures in a temp dir and removes them. When the host repository is not governance-aligned, the four checks that need a reliable receipt are reported as SKIP with the reason and still counted in the total, and the run exits 0; a ladder record still needs an aligned run.

```bash
python3 scripts/blackbox/mcp_conformance.py
```

Fault-injection scenarios (124 scenarios, disposable fixtures in a temp dir).
Without arguments every group runs in the published order and the published
count is enforced; `--group` runs only the named letters (repeatable) and skips
that binding, and `--list` prints the letters with what each group runs:

```bash
python3 scripts/blackbox/mcp_scenarios.py
python3 scripts/blackbox/mcp_scenarios.py --group H --group O
python3 scripts/blackbox/mcp_scenarios.py --list
```

Upgrade axis (80 checks per released version, over ten repository shapes;
downloads and checksum-verifies each release once into a gitignored cache):

Each file download makes at most three attempts for HTTP 408, 500, 502, 503,
and 504, timeouts, or connection failures, waiting one then two seconds.
Exhausted retries fail the gate. Checksum failures also fail the gate before
the binary enters the cache. Offline retry regressions run in Linux and
Windows CI through `test_upgrade_download.py`.

```bash
python3 scripts/blackbox/mcp_upgrade.py
python3 scripts/blackbox/mcp_upgrade.py --versions v0.1.0-rc6,v0.1.0-rc7
python3 scripts/blackbox/mcp_upgrade.py --recent 3      # the newest three releases
python3 scripts/blackbox/mcp_upgrade.py --self          # the binary under test in both roles, no download
make axis-self                                          # the same, over BUILD_BIN; part of make verify
```

The other three suites mint every fixture with the binary under test, so a
preimage that changed *between* versions is invisible to them by construction —
this suite exists for exactly that class. Its shapes are not
decoration: `init` is `.aoci/config.json` as the released `aoci init` wrote it,
which always carries an explicit `cognition_budget` block, while `nobudget`
removes that block before `scan`. Only the second shape resolves
`cognitionbudget.LegacyPolicy`, which is the frozen preimage every repository
created before that block existed still depends on. Verified against a
deliberately un-frozen binary: the `init` shape stays green, and only `nobudget`
reports `scope_change_required=true` from the upgrade alone. The third shape,
`spacedroot`, is the `init` shape under a path that holds a space: every release
up to v0.1.0-rc13 read a section header back only up to its first space, so the
index it wrote there mixes one full-spelled root with a truncated one. The last
check of every shape has the binary under test author a new file in a directory
whose name holds a space and then verifies a copy of the repository at another
path; a writer that does not continue the spelling the index already uses turns
it red for `spacedroot` alone. The fourth shape, `cutsegment`, puts the
repository under a directory whose name begins with `(`, where the truncated
root is an ancestor of the full one: a reader that recognises the old writer
only by a section outside the truncated root misreads every checkout there
while the origin stays aligned. `legacydirs` plants tracked root and nested
artifact names and pins what the released policy made of them, any-depth
exclusions before rc20 and the root list from rc20 on, so a new repository
default cannot silently change an existing repository's scope. The last two shapes put git-ignored directories
under the released index. In `ignoredpull` a user rule indexes `gen/**` while
`.gitignore` hides `gen/`, so the release authors an Entry for `gen/api.go`; the
binary under test must read it aligned with no orphan, and its own MCP Maintain
and update must then re-author a changed file beside it. In `ignoredtree` a
`node_modules/` of 300 files and an `out/` whose one file a user rule observes
are both ignored; the composite identity must not move and the observed file
must stay observed. The tenth shape, `downgrade`, turns the axis around: the
binary under test initializes and authors the fixture, and the released binary
runs the read-only surface over it (`verify`, `check`, `scope status`, `scope
explain` on a planted path, `status`), then an MCP Overview and one Maintain.
Every command must exit with an ordinary code and answer JSON where `--json`
was asked, the released binary must read the stamped active identity, budget,
layout and composite identity back unchanged, its Maintain must either reach
`aligned` or stop on a named machine state (`scope_change_required`, a
`cognition_*` refusal, or an unsupported layout) and never crash, no formal
byte may move, and the binary under test must afterwards still verify aligned
and grow. Which answer a release owes is a floor in the suite: a release from
the first 0.2.0 candidate (v0.2.0-rc1) on shares every preimage the binary
under test writes and must read the fixture aligned, while every earlier
release computes its desired policy identity without `sensitive_name_rules`
(and, before rc20, without `exclude_root_dirs`) and must answer
`scope_change_required`, which is what `docs/upgrading.md` promises. A
candidate that adds a persisted preimage moves that floor, and its release
notes must say which binary every machine then needs. A run that cannot
fetch a release fails; pass `--allow-offline` to downgrade that to a skip. One
exemption is deliberate: the newest CHANGELOG section may precede its GitHub
release by the one commit the release cut takes, so a 404 for that version
alone is reported as `CHAR` and left out of the matrix — the gate that must
pass is the one that creates the release. A 404 for any older version, or any
other fetch error, still fails, and a matrix the exemption would leave empty
fails too.

`--self` is the pre-tag step. The moment a candidate is tagged it becomes an
"old version" for this suite, and a shape premise that was written for the
releases before it goes stale with no run in between: rc20 moved the artifact
names to a root list, and `legacydirs` turned red on the first nightly after
its tag because nothing had run the rc20 binary as a released version before
the tag existed. Under `--self` the binary under test plays both roles of
every shape, labelled with the newest `## v...` heading of `CHANGELOG.md` (or
`candidate` while the top section is Unreleased), and downloads nothing. `make
axis-self` runs it over `BUILD_BIN`; `make verify` runs it after the three
other suites, and the release rehearsal runs it over the packaged Linux
binary. It cannot replace the released matrix: a real older binary is the only
thing that proves what an older binary does.

`--recent N` runs the newest N releases only. CI layers the matrix by event:
a push to `main` runs `--recent 3`, so the releases a change can realistically
meet are proved on every push, and the nightly schedule and a manual dispatch
run the whole list, which grows with every release and is what keeps the oldest
preimages honest.

Legacy migration drill (a disposable repository in a temp dir). Since 0.2.0
the Legacy layout is read-only and migration is its one exit, so this runner
proves that exit end to end. A release that authors Legacy indexes
(`LEGACY_RELEASE`, default v0.1.0-rc22, taken checksum-verified from the
upgrade axis's cache through `mcp_upgrade.py --fetch`) builds a small Legacy
repository in each Locale, en-US and zh-CN, the way its users did, since the
two Headers differ in every line, and proves each aligned with its own Verify
and Check. The binary under test must then route it to onboarding, refuse a write,
and carry it through the migration: the authoring batches, the mapping
template, Preview, Prepare, an approval the runner gives as the person in the
host dialog, and Apply. After the Guide's onboard command the runner spells no
command itself: it runs what each result names in `next_commands`, in a POSIX
shell from the repository root, so a step a host could not find in the output
fails here. Verify, Check, and the Guide must report the result aligned, and
the Code Volume must hold every Legacy business Entry byte for byte and not
the Root-owned self-Entry. The runner plays the host and its model; plans,
templates, Previews, approval records, and Apply decisions are the binary's,
and the result is judged from the published files as text. `--keep` retains
the repositories and `--locale` runs one Locale. Any release that authored
Legacy indexes can be the author; v0.1.0-rc8 through rc22 all migrate:

```bash
make legacy-migration BUILD_BIN=build/aoci-<label>
go run ./scripts/blackbox/legacy-migration --binary build/aoci-<label> \
  --legacy-binary "$(python3 scripts/blackbox/mcp_upgrade.py --fetch v0.1.0-rc22)" --keep
```

Lifecycle, deterministic track only (no AI involved; `database` pulls
`mysql:8.4` and needs a working Docker daemon — drop it via `--suites`):

```bash
python3 scripts/blackbox/mcp_lifecycle.py
python3 scripts/blackbox/mcp_lifecycle.py --suites bringup,incremental,governance
python3 scripts/blackbox/mcp_lifecycle.py --suites scale     # 453 objects, no Docker needed
python3 scripts/blackbox/mcp_lifecycle.py --suites database --mysql-image mysql:5.7
python3 scripts/blackbox/mcp_lifecycle.py --suites mongodb   # optional MongoDB 7.0/8.0 Collection Evidence suite
```

`--suites mongodb` is an optional deterministic suite (not included in the
default no-flag run so `make verify` and hosts without a MongoDB image stay
unchanged). It exercises the full MongoDB Collection Evidence CLI and MCP
lifecycle (`database-collection-evidence/v1`, catalog-only role, Canonical
Extended JSON round-trip, view and timeseries collections, offline `inventory`
vs live `verify` drift, `evidence_required` refresh commands, re-authoring and
orphan removal, and redacted `tlsInsecure=true` refusal). When
`--mongodb-admin-uri` or `AOCI_TEST_MONGODB_ADMIN_URI` is set it creates and
drops an isolated database on that server (used by `full-confidence.yml`'s
`mongodb-catalog` job across MongoDB 7.0 and 8.0); otherwise it starts and
removes a disposable `--mongodb-image` Docker container.

`--mysql-image mysql:5.7` runs the `database` suite against MySQL 5.7 with the
same assertions. The frozen `repo-b` schema carries two statements 5.7 cannot
parse, an `INVISIBLE` index and the `ALTER INDEX ... VISIBLE` that follows it
in v2; the harness maps them in memory to their 5.7 shape (no index in v1, the
index added in v2), so the fixture files stay frozen and the drift arithmetic
is the same on both releases. The report records the server version the
container reported next to the `snapshot` check.

The `scale` suite first authors the 454 objects under the machine-default team
batch (20 per Maintain, about 23 rolling rounds) and asserts every Maintain
response stays under 64 KB — the first Maintain of a fresh 453-file repository
used to weigh 212 KB, which no Host displays inline. It then pins the team batch
at the 200 wire ceiling (`code_cognition_batch_entries`) and is the only suite
that reaches it: 454 objects in three rolling batches, repeated twice more with
relations the model would realistically write — a layered dependency DAG, and a
210-object ring whose members reference each other across every batch. All three
must reach `aligned` in the same three batches: relations are model-authored
semantics and never constrain how the machine schedules a batch.

Lifecycle model track (legacy) — its OpenCode driver is retired, so the
`lifecycle-model` entry has been removed from `ladder.json` while
`mcp_lifecycle.py --model` remains available in the script for ad-hoc runs.
Install [OpenCode](https://opencode.ai), authenticate once
(`opencode auth login`), pick any id from `opencode models`:

```bash
python3 scripts/blackbox/mcp_lifecycle.py --model opencode/claude-sonnet-5
python3 scripts/blackbox/mcp_lifecycle.py --model opencode/deepseek-v4-pro --suites establish
python3 scripts/blackbox/mcp_lifecycle.py --compare results/A.json results/B.json
```

Environment overrides for every suite: `AOCI_REPO` (repository root),
`AOCI_BIN` (binary path), and for the lifecycle suite `AOCI_OPENCODE`
(OpenCode binary path).

## Reading results

- `PASS` / `FAIL` are binary contract judgments; any `FAIL` makes the process
  exit nonzero.
- `CHAR` records a characterization: the contract permits more than one
  outcome and the line documents which one this machine produced. It is not a
  failure.
- The lifecycle suite writes a JSON report per run under
  `scripts/blackbox/results/` (gitignored) plus per-run artifacts, and
  `--compare` aligns two reports — across models or across binary versions.
- Model-track judgments come from public end-state surfaces (`aoci verify`,
  `aoci check`, entry counts, local Ledger operation counts), not from parsing
  the agent transcript; agent session output is retained as an artifact.

## Scope and platform notes

- The frozen fixture masters under `fixtures/` are never written; every run
  copies them to a temporary directory, so "reset to a clean repository" is
  implicit. Do not edit the masters casually — scenario expectations (file
  counts, curation probes, schema drift sets) are frozen with them.
- `fixtures/repo-c` was produced once by `generate_repo_c.py` and frozen. The
  generator exists for deliberate rebuilds only: regenerating changes the fixture
  identity, and the `scale` suite asserts the frozen file count before it runs.
- Primary platform is Linux (including WSL2). macOS works for all suites; the
  model track enforces its timeout in-process, so GNU coreutils is not
  required. CI runs conformance and scenarios on Windows; `make build` writes
  `build/aoci.exe` there, so point `AOCI_BIN` at it, because the runners default
  to `build/aoci`.
- Conformance and scenarios also serve as an executable compatibility check
  for alternative implementations: point `AOCI_BIN` at any binary that claims
  the public contracts in `spec/public/` and run them unchanged.
- Group L (parallel current batches, the L4 section of the Volumes contract,
  since 0.2.0-rc1) drives two `Session`s against one fixture under
  `code_cognition_parallel_batches=2` and checks that N=2 issues disjoint
  siblings under one plan preimage, that a sibling delivered by `batch_id`
  carries its issued targets and nothing else, that A-then-B and B-then-A end
  in aligned with the same Entry set, that a foreign edit between siblings
  replans the outstanding ones and keeps the applied one formal, that two
  Applies at once serialize and both succeed, and that one target's source
  drift invalidates one sibling only. A large first Apply also checks the
  transport bound and full counts behind the findings sample. Conformance
  checks that the default configuration's Maintain output carries no sibling
  field and that a server configured for one current batch refuses `batch_id`.
- Group M (incremental delivery, the L5 section of the delivery contract,
  since 0.2.0-rc1) establishes a passing complete Attestation in one
  `Session`, revises one Entry and adds another, passes the probe, and checks
  that `delta_since` delivers exactly those two Entries at their current
  ordinals, that a passing delta Attestation re-anchors so a second delta
  covers only the newer write, that no probe pass answers the complete scope
  with `delta_probe_required`, that a partial delta Attestation drops the
  base, that an unchanged base answers an empty delta without a proof, and
  that a new session has no base. The pending-compaction, share, and
  combination rules are locked by the package tests; conformance checks that
  `delta_since` with `check_only` or a cursor is refused before any read.
- Group G (container directories, #54, since 0.2.0-rc1) builds a non-Git
  container holding two child Git repositories and a plain tools directory,
  runs `init` and `scan`, and checks through `scope status` and `scope
  explain` that the container stays a non-Git root counting two child
  repositories, that a file the child's `.gitignore` names is excluded as
  `git_ignored`, that a tracked child source is `index`/`tracked`, and that a
  file outside any child still enters by traversal.
  A second fixture defers two directories before scan, activates one later,
  and checks that the other stays excluded while tests and fixtures retain
  their production roles.

## Run-by-name ladder

`ladder.json` is the registry of every test contract that someone must run by
name because no gate runs it for them: the release-time axis run with the
published binary, the real-repository track, the Docker-only database suite,
and the nightly-only gates (the retired OpenCode model-track entry was removed). Each entry records its command,
cadence (`change`, `closure`, `release`, `nightly`, `quarterly`, `manual`),
preconditions, and the last verification on record. `make verify` ends by
printing the overdue entries, and `make ladder` prints them on demand:

```bash
python3 scripts/blackbox/ladder.py --check            # what is overdue or never recorded
python3 scripts/blackbox/ladder.py --list             # the whole registry
python3 scripts/blackbox/ladder.py --mark realrepo --version v0.1.0-rc21 --evidence "RuoYi 26 rounds"
```

The registry is kept by hand, so a stale record means nobody wrote the run
down; that is the fact worth seeing. A new suite or harness is registered here
in the same change that adds it, and the AOCI index Entry of the registry is
how an agent finds the list at all.

The `quarterly` cadence is for a review no gate runs: `dependency-review`
runs `scripts/dependency-review.sh`, a read-only report that compares the
go directive, every direct Go module, the openGauss connector pin, and every
GitHub Action pin against what upstream publishes, and lists the open
dependabot proposals. It is overdue after 92 days. The report decides
nothing: a bump is a supply-chain decision a person takes with its own gate
(`make licenses`, `make opengauss-connector`, the workflow pins), and the
review's output file is the evidence the record names.

`index-quality` is the one `change`-cadence contract with a floor of its own:
`scripts/check-index-quality.sh` takes `aoci --json index score` on this
repository and holds it to `scripts/index-quality-floors.txt` (no violation
in any dimension, a bounded share of C7+ Entries without an S, a healthy
Whole-Index budget). Coverage and freshness are governance state, so the
check reads zero only on an aligned tree: CI runs it on the committed tree,
and a closure runs it after governance. A floor moves toward stricter;
loosening one says why in the commit message.

## Real-repository track

`perf_calls.py` is the per-call latency track behind the performance work:
it clones each named repository, initializes it, and times scan, a cold, a
warm and a steady Maintain in one server process, an Overview check, verify,
check, the Guide and status, one JSON line per call with the tree's file count. Nothing
is authored; the rounds of a first build are timed per tool by `realrepo.py`
(`call_seconds`, `proof_seconds`). The clone's files are dated ten seconds
back and git's index refreshed once before the first call, so the calls see a
tree as a user's is, not one inside the fingerprint cache's two-second racy
window where every file is hashed again on every call (`--no-age` keeps that
shape). Each Maintain line also records its bytes and `included`, the
candidates a round carried. The ladder's `perf-track` contract runs it
over five local clones from 700 to 13,850 files, and a performance claim is
read against the previous release's record.

`ledger_timings.py [<repository>]` is the read-only counterpart for a
repository someone already uses: every governance call appends its
`duration_ms` to `.aoci/ledger.jsonl`, and the script summarizes those per
operation (count, median, p90, max) with the index source count as one JSON
line, so a user on another host or operating system can report what their
machine measured without cloning anything or running a new call.
Malformed JSON, non-object rows, and invalid types or negative values in the
fields used for timing are skipped and counted in `unreadable_lines`.
Events with omitted optional metrics remain usable for the facts they carry.

`realrepo.py` clones a real third-party repository locally, initializes it,
authors template Entries through Maintain and `aoci_update_entry` until
aligned (`--parallel=N` sets `code_cognition_parallel_batches` on the clone,
without it the clone keeps the binary's default; `--play` chooses who authors
the siblings a round lists: `fetch`, the default, has the one agent deliver
each by `batch_id` and apply them in turn, `alone` is a Host with no subagent
that authors the batch it was given and calls Maintain again, and
`concurrent` gives every sibling its own MCP session applying at the same
moment, which is what found the three-session defects of 2026-11;
`--author-delay=S` simulates S seconds of authoring per Entry so the modes
compare by wall clock, `--bare` submits only path and Entry; `rounds` counts
no-argument Maintains and `sibling_deliveries` the rest), runs the Overview
delivery phase (enabled by default; `--no-overview` skips it), touches a wave
of files and re-aligns, runs one cognition optimization batch, and probes the
PreToolUse hook on an indexed file, with every Maintain response measured
against the clone's effective `maintain_transport_budget_bytes` (read from
`aoci config get`). Options are parsed with `argparse` (both `--opt=value` and
`--opt value` work; unknown options fail instead of becoming positional
arguments). Template Entries carry no semantics, so the track proves transport,
batching, alignment, Overview delivery/attestation, and timing on real trees,
never cognition quality. It is a release-cadence ladder entry, not a CI gate:
it needs local clones and a few minutes per repository.

The Overview phase opens one persistent MCP session after `first_build` aligns
and keeps it across `update_wave`:

1. Complete `aoci_overview` (`scope="all"`, `cognition_state_version="cognition-state/v2"`),
   following `next_cursor` one chunk per call through `completed=true`, then
   submitting `host_delivery_confirmation` and `model_cognition_attestation`
   answered strictly from the delivered Overview body (never reading
   `aoci.code.txt` on disk).
2. After `update_wave` aligns, on the same session: the two-question cognition
   probe (`check_only=true, probe=true`) answered strictly from the remembered
   step-1 body, followed by `delta_since=<step-1 scope_identity>`, attesting if
   a Challenge is present.
3. On the same session: a compaction reload (`refresh_reasons=["context_compaction"]`
   with a fresh `refresh_event_id` on the initial call only), following the full
   chain and attesting strictly from the newly delivered body.

Each report records an `overview` object containing `full`, `probe`, `delta`,
and `compaction_reload` (with `delivery_mode`, `chunk_count`,
`chunk_bytes_max`, `chunk_bytes_avg`, `chunk_seconds_max`, `total_seconds`,
`body_utf8_bytes`, `attest_seconds`, `model_attestation`, `challenge_passed`,
`cognition_level_state`, `cognition_state_v2`, plus `delta_object_count` and
`fallback_reason` on `delta`). An incomplete chain, duplicate/missing chunk, or
non-`pass` attestation on `full`, `compaction_reload`, or a `delta` carrying a
Challenge fails the run. In the release matrix, `RuoYi`'s update wave changes
Entry text on several files (exercising a non-empty `delta_since` delivery)
while `excalidraw`'s update wave leaves Entry text unchanged (exercising an
empty `delta_since` delivery), so both delta paths are covered in every matrix
run.

Passing `--database=mysql [--mysql-image=mysql:8.4]
--database-order=evidence-first|code-first [--database-sql=<glob>]` enables the
real-schema database phase (requires Docker; when Docker is unavailable, single
runs record `"status": "skipped"` and `"database": {"skipped": true, "reason":
"docker unavailable"}` and exit with code `3` rather than passing). The harness
starts a disposable MySQL container on a free loopback port (`docker rm -fv` on
normal exit, errors, and handled `SIGTERM`/`SIGHUP` signals so neither containers
nor anonymous volumes leak; `SIGKILL` cannot run cleanup hooks, so stale
`aoci-realrepo-mysql-*` containers with their volumes and `aoci-mysql-sec-*`
directories owned by the current user are swept at startup) with random
passwords kept solely in process memory, a short-lived owner-only
`MYSQL_ROOT_PASSWORD_FILE` unlinked immediately on readiness and handled teardown,
stdin SQL, and child environment variables (never in argv, `docker inspect`,
logs, reports, or files), loads the matched SQL schema files (defaulting to
`sql/*.sql`), creates a read-only `SELECT`-only catalog user, and drives both
onboarding orders (`evidence-first`: `source add -> snapshot -> baseline accept`
before any Code Entry exists, asserting deferral on `accept` and automatic
`database_bootstrap` inside no-argument `aoci_maintain`; `code-first`: Code
first-build first, then evidence setup without deferral, then no-argument
`aoci_maintain`), followed by a schema drift wave (`ALTER TABLE` add column,
`CREATE TABLE`, `DROP TABLE` -> `snapshot` -> `baseline accept` -> no-argument
`aoci_maintain` including explicit orphan table removal, recording any
`explicit_orphan_remove_or_resolve_blocker` stop handoffs in
`orphan_remove_stops`). Any unexpected `stopped` response, interlock, or
request to run `database cognition bootstrap` manually fails the run with the
redacted raw response saved in `report["database"]`.

Source repositories are pinned in `scripts/blackbox/realrepo-sources.json`
(`name -> {url, commit}`). Both `realrepo.py` and `perf_calls.py` record
`source_commit`, `pinned_commit`, and `unpinned` in every report, and fail when
a pinned repository's `HEAD` differs from the manifest unless `--allow-unpinned`
is passed (which sets `unpinned: true`). Passing `--fetch` shallow-clones and
checks out the pinned commit into `--sources` when the clone directory is
absent (honoring ambient `https_proxy`).

`--matrix=release` runs the four core release legs (`RuoYi` fetch, `excalidraw`
fetch, `excalidraw` `--play=alone --author-delay=0.1`, and `excalidraw`
`--play=concurrent --author-delay=0.1`) and, when Docker is available, appends
`ruoyi-db-evidence-first` and `ruoyi-db-code-first`, writing every per-run
report JSON and one `summary.json` into `--evidence=DIR`. Summary status is
tri-state: `"status": "pass"` (`"passed": true`, exit `0`) only when every leg
including both database legs ran and passed; `"status": "fail"` (`"passed":
false`, exit `1`) when any executed leg failed; and `"status": "incomplete"`
(`"passed": null`, exit `3`) when Docker is unavailable so the two database legs
are recorded under `database_legs_skipped` (neither pass nor fail). Matrix option semantics are strict (no option is silently ignored):
per-leg options (`--play`, `--author-delay`, `--database`, `--database-order`,
`--database-sql`) fail with exit `2` when combined with `--matrix=release`,
while shared options are forwarded to every leg (`--label` as the base prefix
for each leg's suffix, `--wave`, `--ignored-tree`, `--parallel`, `--bare`,
`--sources`, `--work`, `--evidence`, `--compare`, `--accept-regression`,
`--no-overview`, `--fetch`, `--allow-unpinned`, and `--mysql-image` for the
database legs). In single-repository mode, `--database-order`,
`--database-sql`, and `--mysql-image` require `--database`. `--compare=<report.json or evidence-dir>` compares deterministic
`first_build` and `update_wave` counts (`rounds`, `mcp_calls`,
`sibling_deliveries`, `over_budget_rounds`, `entries_written`), strict
`overview.full.chunk_count` and `overview.compaction_reload.chunk_count`, and
strict `database.{initial_build,drift_wave}` counts (`rounds`,
`entries_written`, `entries_removed`, `over_budget_rounds`) against a previous
release and fails on regression unless `--accept-regression="<reason>"` records
the reason in the report; `maintain_bytes_max` and `maintain_bytes_avg` (where
`over_budget_rounds` is the hard transport-budget gate), timings (`seconds`,
`call_seconds`), Overview byte/timing stats, `overview.delta` mode/fallback
changes, and database byte/timing stats are advisory only and print deltas
without failing, and fields or sections absent from an older baseline (such as
`overview` or `database` in rc9 records) are skipped with a note.

```bash
export AOCI_REALREPO_SOURCES=~/aoci-demo-cand        # directory holding the clones
python3 scripts/blackbox/realrepo.py --matrix=release build/aoci-<label> --label=<label> \
  --evidence=.aoci/dev-tools/gates-<label>/realrepo \
  --compare=.aoci/dev-tools/gates-<prev>/realrepo
python3 scripts/blackbox/realrepo.py RuoYi build/aoci --label=rc10 --database=mysql --database-order=evidence-first --evidence=/tmp/ev
python3 scripts/blackbox/realrepo.py RuoYi build/aoci --label=rc10 --fetch --evidence=/tmp/ev --compare=/path/to/RuoYi-rc9.json
python3 scripts/blackbox/realrepo.py /path/to/any/clone build/aoci --label=rc10 --allow-unpinned
```

## Scale performance track

`perf_scale.py` is the synthetic scale and multi-subrepo container performance
harness (report schema `perf-scale/v1`, registered as `perf-scale` in
`ladder.json` at `release` cadence). It builds deterministic non-Git container
directories holding `N` child Git repositories (`--repos=1,10,50` by default)
with `F` total Go source files (`--files=6000` by default; `--files=24000` for
manual deep stress runs). Directory structure, file bytes, commit metadata, and
file mtimes (pinned to `2025-01-01T00:00:00Z`, outside the 2-second fingerprint
cache racy window) are fully deterministic from `(files, repos)` with no
randomness or wall-clock dependence. Fixtures and reports default to a
disk-backed directory (`--work`, default `~/.cache/aoci-perf-scale` or
`$AOCI_PERF_SCALE_WORK`) rather than `/tmp`, because `/tmp` is often RAM-backed
(`tmpfs`).

**Checkpoint methodology:** rather than authoring every file continuously from
0, `perf_scale.py` reaches each Entry checkpoint `E` (`--checkpoints`, default
`1000,5000,10000,20000,all`, filtered to `E <= F`) by writing `E` canonical
template Entries into `aoci.code.txt` and rebuilding `.aoci/baseline.json` via
real `aoci scan --json`. Every report records `"methodology":
"checkpoint_fast_forward"` and this disclosure. At each checkpoint it measures
`aoci_overview` (`check_only=true`), `aoci verify --json`, `aoci status`,
no-argument `aoci_maintain` (aligned idle at `all`), and two consecutive real
`aoci_maintain` -> `aoci_update_entry` rounds (authoring missing candidates
below `all`, and two deterministic 50-file stale waves at `all`), recording
two repetitions per read probe, batch sizes, 1-minute load average, and on-disk
asset sizes (`aoci.code.txt`, `.aoci/baseline.json`, `.aoci/fingerprints.json`).

Passing `--count-git` executes a separate PATH-prepended `git` wrapper pass
*after* the clean timing pass so wrapper spawn overhead (~25 ms per spawn) never
pollutes measured wall-clock latencies. `--compare=<prev.json>` prints per-cell
percentage deltas for timings and asset byte sizes as **advisory hints only**
(never failing on machine load jitter), while **strictly** comparing
deterministic counts (`git` subprocess counts per call and, when emitted by the
binary, per-batch full-volume parse counts) and exiting non-zero on any
increase unless `--accept-regression="<reason>"` records an explicit reason.

**Known `v0.2.0-rc9` baseline (Linux `tmpfs` investigation for issue #224):**
at `E = 24,000` Entries across `N = 50` child Git repositories,
`aoci_update_entry` takes ~10–12 s (at `n = 47` missing entries; ~5.8 s for
`n = 16` stale entries under the 24 KiB transport budget),
`aoci_overview check_only` takes ~4–6 s, and each `aoci_update_entry` spawns
600–800 sequential `git` subprocesses (`602` non-final, `803` final aligned).

```bash
# Release-cadence 6,000-file run (ladder contract: perf-scale)
python3 scripts/blackbox/perf_scale.py --binary=build/aoci-<label> --label=<label> --files=6000 --repos=1,10,50 --count-git

# Compare against a previous release report
python3 scripts/blackbox/perf_scale.py --binary=build/aoci-<label> --label=<label> --count-git \
  --compare=~/.cache/aoci-perf-scale/perf-scale-<prev>-f6000.json

# Manual 24,000-file deep stress test
python3 scripts/blackbox/perf_scale.py --binary=build/aoci-<label> --label=<label> \
  --files=24000 --repos=50 --checkpoints=1000,5000,10000,20000,all --count-git
```

## Real-host testing

`hosttest.py` automates the setup and result collection around a real coding
assistant session that acts as a regular user holding only the published `aoci`
binary and its accompanying README. It is a `manual` on-demand ladder contract
(`hosttest` in `ladder.json`) because a person still opens a fresh host session
in the prepared directory and performs any host-level approvals. Run it when
changing Prompt templates, `AGENTS.md`, Guide output, the MCP protocol, host
integrations, or budget policy, and on major/minor releases; it is optional for
pure backend patches.

1. **Prepare** an isolated repository copy, release kit (`<work>/<label>-kit/`),
   and bilingual task sheet (`--locale=en-US` or `zh-CN`) with the required
   `hosttest-result/v1` fenced JSON block. The task sheet intentionally states
   only goals and never prescribes AOCI commands, tool names, or step ordering,
   so each run tests whether the assistant can follow the README, `AGENTS.md`,
   and AOCI's own output unaided:

```bash
python3 scripts/blackbox/hosttest.py prepare \
  --source=/path/to/real-repo \
  --label=rc9-ruoyi \
  --binary=/path/to/release/aoci \
  --readme=/path/to/release/README.md \
  --scenario=first-build \
  --work=~/aoci-hosttest \
  --locale=en-US \
  --host=claude \
  --focus="Check first-run onboarding guidance"
```

- `--host=claude` (default) prepares a standard isolated copy where the host
  restarts or reloads after `aoci init` writes `.mcp.json`.
- `--host=agy` tailors the human-step instructions to opening a fresh Google
  Antigravity (AGY) conversation in the isolated directory. For `v0.2.1+`
  binaries that support `aoci init --agent antigravity`, `--scenario=first-build`
  leaves plugin setup to the tested session (avoiding duplicate server entries
  in `mcp_config.json`) and `--scenario=day2` cleans any stale
  `.agents/plugins/aoci` before rebinding via `aoci init --agent antigravity`
  and verifying `mcpServers.aoci`. Passing `--prestage-agy` (or running `day2`
  against a pre-`v0.2.1` binary that rejects `--agent antigravity`) stages a
  test-harness workspace plugin under
  `.agents/plugins/aoci/{plugin.json,mcp_config.json}` with a short
  collision-resistant server name `aoci-ht-<6hex>` (14 characters), keeping all
  nine qualified `mcp_<server>_<tool>` names within Antigravity's 64-character
  limit and refusing preparation if any exceeds it.
- `--dir-name=<name>` places the isolated repository copy at `<work>/<name>`
  instead of `<work>/<label>`, while keeping `<work>/<label>-kit/`,
  `task-<label>.md`, and `report-<label>.md` named after `--label` (useful when
  reusing a fixed host project slot such as `--dir-name=active`). Both `--label`
  and `--dir-name` must match `[A-Za-z0-9._-]+`, must not end with `-kit`
  (case-insensitive) or `.`, must not match `task-*.md` / `report-*.md`, and
  must not collide (casefolded) with the kit, task, or report paths. `prepare`
  records `<work>/<label>-kit/hosttest-owner.json`; if any target already
  exists, `prepare` fails unless `--replace` is passed. With `--replace`,
  own-label targets (`<label>-kit`, `task-<label>.md`, `report-<label>.md`)
  must be listed in `<label>-kit/hosttest-owner.json`, and an existing copy
  directory must be claimed by at least one ownership manifest under `--work`
  (any unowned directory, symlink, `--work` itself, or path outside `--work` is
  refused). A stale manifest is refused if another label's manifest claims the
  same copy directory with a newer `prepared_at_epoch`; a new label may reuse an
  owned slot with `--replace`, which invalidates `repo_dir` in the superseded
  manifest after the new preparation succeeds. Replacement stages the new copy
  and kit inside `--work` and rolls back all previous targets intact if cloning,
  copying, rebinding, or self-checks fail; on success it archives any prior
  `report-<label>.md` to `report-<label>.md.prev-<UTC-timestamp>` and clears
  read-only bits on Windows git objects.
- `--scenario=first-build` creates a detached `git clone --no-hardlinks`,
  asserts git top-level equals the copy, removes all git remotes, clears any
  pre-existing AOCI assets and tracked host integration configs (including
  `mcpServers.aoci` in `.cursor/mcp.json` and `servers.aoci` in
  `.vscode/mcp.json`, without following symlinks and unlinking tracked symlinked
  host directories), runs the negative path-leak self-check across known host
  configs, and writes a zero-offset `ledger-baseline.json`.
- `--scenario=day2` requires a standalone Git repository (top-level equal to
  `--source`; `--source` may live in the same `--work` directory as long as it
  does not overlap any of the four prepare targets). The copy contains strictly
  `.git` (with `.git/worktrees` removed) + git-visible files (`git ls-files -co
  --exclude-standard -z`, symlinks preserved, failing closed if any listed path
  other than a worktree-deleted tracked file cannot be copied) + `.aoci/`;
  git-ignored files are never copied, while files the repository itself exposes
  to Git enter the copy verbatim (so `verify`/`check` conclusions never change,
  and any sensitive-shaped filenames among them are listed as warnings without
  opening their contents). After stripping remotes (and warning on any
  credential-bearing local git config key names without printing their
  values), `.aoci/hooks/`, `.aoci/backups/`, and AOCI entries from any
  git-tracked host configs (`.mcp.json`, `.pi/mcp.json`, `opencode.json`,
  `.cursor/mcp.json`, `.vscode/mcp.json`, `.claude/settings.json`,
  `.codex/config.toml`, preserving unrelated user hooks and MCP servers),
  `prepare` rebinds ONLY the requested `--host` (`init --agent claude [--hooks]`,
  `init --agent qoder`, or `init --agent antigravity` with automatic legacy
  fallback for pre-`v0.2.1` binaries), prints the list of files
  added/modified/removed by rebinding,
  removes `*.backup.*` files, runs structured positive and negative path-leak
  self-checks across all known host config locations, and writes
  `<work>/<label>-kit/ledger-baseline.json` (with `byte_offset`, `line_count`,
  `prefix_sha256`, `git_head`, `prepared_dirty_digests`, `repo_realpath`,
  `label`, and `prepared_at`). Any failure
  cleans up newly created staging/targets and preserves prior replaced targets.
- `--scenario=control` prepares a no-AOCI A/B control group from the same
  `--source` repository: it clones with `--no-hardlinks`, removes remotes,
  cleans all AOCI assets and host integration configs, omits `--binary` and
  `--readme` from `<label>-kit/`, records `scenario=control` and `git_head` in
  `ledger-baseline.json`, and renders a control task sheet with the same
  business task and `hosttest-result/v1` delivery reporting schema.
- `--database-note-file` embeds the caller's plain-text note verbatim and
  automatically adds the rule forbidding printing or writing credentials.
  `--timeout=<seconds>` controls per-command timeouts (default `120`s).

2. **Collect** objective facts and model-reported results into
   `hosttest-summary/v1` after the host session finishes writing its report:

```bash
python3 scripts/blackbox/hosttest.py collect \
  --repo=~/aoci-hosttest/rc9-ruoyi \
  --report=~/aoci-hosttest/report-rc9-ruoyi.md \
  --kit=~/aoci-hosttest/rc9-ruoyi-kit \
  --binary=/path/to/release/aoci \
  --previous=~/aoci-hosttest/summary-rc8-ruoyi.json \
  --out=~/aoci-hosttest/summary-rc9-ruoyi.json
```

`collect` first verifies there are no symlinks under `.aoci/` or AOCI index
files (unless running in control mode) and that `--out`, `--tmp-dir`, and the
effective temp directory
(`TMPDIR`/`TEMP`/`TMP` when `--tmp-dir` is omitted) lie outside `--repo`. Unless
`--no-baseline` is explicitly passed, `collect` requires and validates
`ledger-baseline.json` (from `--kit`, `--baseline`, or inferred `<label>-kit`):
missing baseline, negative/invalid offset, invalid or mismatched `repo_realpath`,
missing or non-numeric `prepared_at_epoch`, missing or mismatched `label`,
ledger shorter than baseline, prefix SHA-256 mismatch, or a report whose mtime
predates `prepared_at` by more than 2 seconds all fail closed. On Git
repositories, `collect` also measures read-only `measured.git_diff` against the
recorded `git_head` (separating changed business files/lines from AOCI assets
and excluding pre-existing unchanged dirty files from `prepared_dirty_digests`)
and rolls up deterministic task-level delivery metrics (`measured.delivery`:
`lead_time_seconds`, `aoci_overhead_seconds`, `first_pass_succeeded`,
`build_test_attempts`, `build_test_failures`, `change_fail_rate`,
`rework_rounds`, and business blast-radius counts). For control runs
(auto-detected from `ledger-baseline.json` `scenario=control` or passed via
`--control`), `--binary` is omitted and Ledger/`verify`/`check` are marked
skipped. For AOCI runs, `collect` copies
`--repo` using the same git-visible + `.aoci/` rule into a disposable temporary
directory before invoking `aoci verify --json` and `aoci check --json`, deleting
the temporary copy afterwards (on CLI timeout, partial results are still written
and marked `timed_out: true`). From `verify --json`, it also records the
deterministic budget summary already returned (`budget_mode`, `budget_status`,
`budget_violations_count`, `high_importance_s_absent_percent`, and
`e_scale_mismatched`) into `measured.verify` and `diff_from_previous` as
observational facts without adding extra subprocesses or `--strict` gates. It
stores `measured` and `reported` separately,
records any conflict in `mismatches` (including contradictory delivery counters
or reversed timestamps), prints metric deltas when `--previous` is
supplied, and supports `--strict` to exit non-zero on parse errors, mismatches,
timeouts, or (in AOCI mode) unaligned verification.

3. **Compare A/B** (`With AOCI` vs `Without AOCI`) objective delivery summaries
   into `hosttest-ab-comparison/v1` JSON and an optional Markdown table:

```bash
python3 scripts/blackbox/hosttest.py compare-ab \
  --treatment=~/aoci-hosttest/summary-with-aoci.json \
  --control=~/aoci-hosttest/summary-without-aoci.json \
  --out=~/aoci-hosttest/ab-comparison.json \
  --markdown-out=~/aoci-hosttest/ab-comparison.md
```

`compare-ab` checks fairness metadata (flagging host/model differences or
unresolved mismatches), computes numeric deltas (`Treatment - Control`) across
lead time, AOCI overhead, build/test attempts, failures, change fail rate,
rework rounds, interventions, and Git diff blast radius, and partitions changed
business file paths into `shared`, `treatment_only`, and `control_only`.

### Known limitations

- `.aoci/` is copied whole, including its git-ignored runtime files (Ledger,
  fingerprints, drafts, transactions, database evidence); "ignored files are
  never copied" applies to everything outside `.aoci/`.
- The copy's `.git` is a byte copy with only remotes and `.git/worktrees`
  removed: local branches, stashes, reflogs, git hooks, submodule URLs, and
  non-remote config come with it, and submodule working trees arrive empty.
- Rebinding edits the copy: tracked host configs are rewritten,
  `.aoci/config.json` records the selected host integration (Claude or
  Antigravity), and a source never integrated with that host also gets the
  `.gitignore` block and a moved Baseline.
- The self-check resolves literal paths in the listed host-config files only;
  `~`/`$VAR` forms, colon-separated path lists, and other tools' config files
  are not covered.
- `strip_codex_aoci_config` removes AOCI's `# aoci:codex-compact-hook:v1` block
  by consuming subsequent `[[hooks.SessionStart]]` and
  `[[hooks.SessionStart.hooks]]` tables until the next unrelated TOML table
  header, so a user's own `[[hooks.SessionStart]]` tables placed directly after
  the AOCI hook block are also consumed.
- Ownership manifest path matching uses `os.path.abspath` + `casefold`:
  invoking `--replace` through a symlinked alias of `--work` is refused, and on
  case-sensitive filesystems two directory names differing only in letter case
  compare equal in manifest checks.


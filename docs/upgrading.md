# Upgrading

An AOCI upgrade is a binary replacement, not an index rewrite.

1. Record the current binary path, `aoci --version`, and SHA-256.
2. Ensure the target repository has no pending Guide recovery or unresolved governance transaction.
3. Back up the current binary without deleting it.
4. Verify the new artifact at the required assurance level. At minimum verify
   the selected archive against `SHA256SUMS` and run `aoci --version`; publisher
   signature, provenance, SBOM, and manifest checks are additional assurance
   layers described in [`install.md`](install.md).
5. Place the new binary beside the old one and run `--version` plus `doctor` against a disposable repository.
6. Update the stable path atomically where the host permits it.
7. Check whether each active host has loaded the replacement. Refresh or restart
   the AOCI MCP integration only when the current host still exposes the old
   server; a running server process retains the old binary identity even though
   the file on disk has changed.
8. After any required refresh, compare `serverInfo.version` with the exact
   binary's `--version`, and inspect the host process's actual executable and
   `--repo` command line. A `volume_read_only` response by itself identifies an
   unsupported command path, not a proven CLI/MCP version mismatch.
9. Run `verify`, `check`, and the current Guide on representative Volumes
   repositories. Run `status --deep` only on a Legacy repository.

## Managed Scope path semantics became host-independent

Path matching now uses Git semantics -- exact and case-sensitive -- on every host. Earlier versions probed the filesystem and folded the result into the applied scope identity, so the same repository could carry different governance identities on Linux and Windows.

Nothing to do if your Baseline was established on a case-sensitive filesystem: the identity preimage is unchanged and your receipt stays valid.

If it was established under the case-insensitive semantics, `aoci scope status` reports `scope_change_required`. Run the ordinary governed flow:

```bash
aoci scope activate
```

Where both semantics assigned the same roles the plan is identity-only: no role changes, no Entry changes, `aoci.txt` byte-identical, and policy-bound auto can authorize it without a human. Where a rule and a path genuinely differ only in case, the plan carries that real role change and is authorized as one.

## Directory and file names the index could not spell

From v0.1.0-rc14 a section header carries a directory whose name holds a space,
`=`, `(`, or `（`, and an Entry carries a file name that holds `[`. Upgrading
needs no action: an index is never rewritten, one that aligned before aligns
now, and a repository that was wedged by a directory name with a space reads as
aligned. An index that has a root section, which is every index this release
creates, reads the same at the origin and in every checkout; one without (an
earlier release could leave an index whose sections all live under one
directory) may still resolve differently in a copy, as it always could. (An
index that never aligned because an earlier release filed root files under a
directory section, the first file it met having lived in a directory whose name
begins with `(`, keeps that release's reading until the ordinary orphan repair
runs, which now completes.) Under a root whose own path holds one of those
characters, the root section spells the root in full and every later section
continues it as the original reading reads it back. Every release before 0.2.0
started an index in that shape and 0.2.0 continues one that has it, so the two
spellings of the root are deliberate; do not edit the headers to make them
match.

The reverse direction is not supported for a repository that *uses* such a
name. Checked with the released v0.1.0-rc13 binary, at the origin and in a copy:

- an index that holds a bracketed file name is refused as an invalid cognition
  layout (`code_parse_warning`);
- a directory whose name holds a space, `=`, `(`, or `（` resolves somewhere else, so
  its Entries are reported orphan and missing, and an agent that acts on that
  report removes and re-authors them under the wrong path;
- a scope rule that holds `[` invalidates the policy.

Everything else an index created by v0.1.0-rc14 carries, under such a root
too, v0.1.0-rc13 reads aligned and can keep writing to. So
once a repository uses one of those names, move every host and teammate that
works on it to v0.1.0-rc14 or later together, and do not roll one of them back.

## An in-flight Scope Change approval does not survive an upgrade

A `scope approve` artifact binds the preview envelope digest, not the plan. The
host-independent path change removed two fields from that envelope, so a preview
and approval produced by v0.1.0-rc5 are rejected by v0.1.0-rc6 with
`managed_scope_preview_invalid`, and a preview produced by rc6 is rejected by rc5
with `managed_scope_preview_identity_invalid`. This is a refusal, not a
corruption: nothing is written and no state is damaged.

Finish or discard any pending preview/approval pair before replacing the binary.
After the upgrade, regenerate the preview and re-approve; the plan itself is
unchanged where `interaction_required` did not move.

## A repository initialized by rc20 or later needs rc20 on every machine

`init` now persists `exclude_root_dirs` in the team configuration. A binary
older than rc20 does not know the field: it evaluates the repository without
it, so its policy identity differs from the active one and every governance
surface answers `scope_change_required`; and because the configuration writer
keeps only the fields it knows, one `aoci config set` from that binary drops
the field from `.aoci/config.json`. Upgrade every machine that works on such
a repository before touching the team configuration. Repositories initialized
before rc20 carry no such field and are read identically by rc19 and rc20.

## A repository initialized by the 0.2.0 line needs that binary on every machine

`init` now persists `sensitive_name_rules: "v2"` in the team configuration
(#148). The rule set enters the Safe Inventory rules identity, so a binary
older than this release evaluates such a repository under the `v1` rules it
knows, computes a different policy identity, and answers
`scope_change_required` on every governance surface; one `aoci config set`
from that binary drops the key from `.aoci/config.json`. Upgrade every
machine that works on such a repository before touching the team
configuration. Repositories initialized earlier carry no key, are read as
`v1` by every binary, and keep their identity; a team opts in with
`aoci config set sensitive_name_rules v2` followed by `aoci scope activate`,
which previews the paths the new rule takes out of the index and pauses for
approval because that is a coverage reduction. `aoci doctor` lists those
paths beforehand without changing anything.

## A batch without copied bindings needs the binary that completes them

From this release an `aoci_update_entry` batch item may leave out
`source_sha256` and `candidate_id`, and the refreshed `AGENTS.md` block says
so. An older server still requires both on a Code item and the `candidate_id`
on a Database item: it refuses a batch without them at its input schema with
zero writes, and the same batch with the values copied from the Maintain
response applies. A team that mixes binaries either keeps copying or
upgrades every machine first.

## Parallel siblings in flight across this upgrade are replanned

This release writes a new Entry in path order inside its section; earlier
binaries appended it at the section's end. A parallel plan whose siblings
were partly applied by an earlier binary records those writes in the old
order, so this binary's replay no longer reproduces the Code Volume: the
siblings still out answer `invalidated` or
`code_candidate_volume_preimage_stale` with zero writes, and the next
no-argument `aoci_maintain` issues the remaining work afresh. Nothing is lost;
the Entries already applied stay. Parallel batches were off by default before
this release, so only teams that set `code_cognition_parallel_batches` can
meet this.

## The Legacy single-file layout is read-only from 0.2.0

A repository whose `aoci.txt` carries its own Header and Entries, with no
`#AOCI-ROOT-MANIFEST` line, is the Legacy layout that `init` wrote before
Cognition Volumes. From 0.2.0 it can be read but not authored. `verify`,
`check`, `status --deep`, `index score`, `index inventory`, `index header
show`, `aoci_overview`, `aoci_get_entries`, `aoci_search`, and `aoci_header`
keep working. `aoci_maintain` stops with `legacy_read_only_migrate_required`
and `next_action=migrate_legacy_repository`; `aoci_update_entry`,
`aoci_remove_entry`, `aoci_report`, `update-entry`, and `remove-entry` refuse
with that token and write nothing; `index agent guide` returns a blocked
guide whose commands carry the migration; `config set locale` and
`init --locale` cannot change the Locale the index was written in. The
retired commands are `ai` (the `ai` configuration block is still read for
compatibility and used by nothing), `index build`, `index update`,
`index entries`, `index header draft|diff|apply`,
`index agent plan|stage|header|curation`, and `doctor --net`.

The exit is the existing migration: `aoci cognition onboard start --json`
plans the Legacy-to-Volumes migration, approval and application follow its
next steps (the next section walks through them), and the migrated repository
is maintained like any Volumes v1 repository. The approval is a person's:
`onboard prepare` returns an `interaction` object whose `host_dialog_request`
asks them in the MCP host's dialog, and whose exact command (with
`--out-file`) is the terminal route; `onboard apply` then takes the recorded
approval. One Legacy write remains: a Managed Scope transaction can still
retire an Entry by disposition or carry a source-bound Entry candidate for a
stale Index source, so a Legacy repository can reach the active policy the
migration requires.

Close pending Legacy work before upgrading. A `header-*.json` receipt under
`.aoci/transactions`, left by a Legacy Header write, gates every write and
the migration until it is closed, and 0.2.0 has no command that closes it:
finish it with the 0.1.x binary that wrote it (`aoci index header diff`, then
`apply`, for that run). Entries, Header, and Curation draft runs that a
Legacy Stage left under `.aoci` are inert in 0.2.0; nothing applies them.

## Migrating a Legacy repository, step by step

The migration is model-authored: AOCI plans it, checks every file the host
writes, and applies only what a person approved. Under `--json` each
`cognition onboard` result names its continuation in `next_commands`, spelled
with the running binary (Prepare names it in `interaction`);
`{completion_file}`, `{candidate_file}`, `{mapping_file}`, and `{agent}` are
the paths and the name the host chooses. Each command names the repository
with `--repo`, so it runs from any working directory.
`scripts/blackbox/legacy-migration` in the source tree
performs every step below for a small repository.

1. `aoci cognition onboard start --json` creates the session. Its
   `plan_artifact` and `snapshot_artifact` are the Migration Plan and the
   Legacy Snapshot under `.aoci/onboarding/<session>/artifacts/`.
2. `aoci cognition onboard next --json` returns a batch of authoring tasks:
   the Root's project fields (`root:project`), the Meta (`meta:governance`),
   each Code file (`code:<path>`), and one decision per Legacy Header atom or
   Entry (`mapping:<unit>`), each with its evidence. Author that part of the
   candidate, write the batch's `completion_template` to `{completion_file}`
   unchanged, and run the command `next_commands` gives. Repeat until a batch
   has no tasks. A Migration takes `cognition-onboarding-completion/v1`; a
   receipt that does not fit is refused as
   `onboarding_completion_contract_mismatch field=<field>`.
3. Write the candidate, one `cognition-layout-candidate/v1` file:

   ```json
   {"version": "cognition-layout-candidate/v1", "plan_id": "<the plan's plan_id>",
    "assets": [{"asset_id": "root", "path": "aoci.txt", "content": "..."},
               {"asset_id": "meta", "path": "aoci.meta.txt", "content": "..."},
               {"asset_id": "code", "path": "aoci.code.txt", "content": "..."}],
    "mapping_resolutions": [{"unit_id": "<unit>", "target_asset": "code",
      "target_ref": "code:src/main.go", "reviewer": "<agent>", "semantic_reviewed": true}]}
   ```

   Start each asset from the Plan's `candidate_frameworks` item with the same
   `asset_id` and replace every `MODEL_AUTHORING_REQUIRED` line: the Root's
   `#Project:` and `#Global-Invariants:`, the Meta's tag dictionaries, which
   must admit every tag the migrated Entries keep, and the Code Volume's
   sections and Entries. Every Index-role file has exactly one Entry. An Entry
   carried over unchanged is its Legacy line byte for byte under its Legacy
   section header. The index's own Entry (`aoci.txt[...]`) stays out of Code:
   the Root owns it. `mapping_resolutions` holds one item for each record of
   the Plan's `semantic_mapping.records` whose `mode` is not
   `structural_only`, sorted by `unit_id`: a Legacy Entry resolves to `code`
   and its `code:<path>`, the index's own Entry to `root` with an empty
   `target_ref`, and a Header atom to `root` or `meta`.
4. Run the mapping template command from `next_commands`. It writes the
   `cognition-migration-mapping/v2` template to `{mapping_file}`, which must
   not exist yet. Its `target_ranges` are the candidate's lines: every Entry
   and each of its fields, and every Root or Meta line written in place of a
   placeholder. Structural records come filled in. Complete every other record with a `semantic_role`, `review_status`
   `reviewed` (the template starts every record and task at `pending`), a
   `reviewer`, the `target_asset`, `target_object`, and
   `target_semantic_range_identity` of one target range, and a `mapping_mode`:
   - `preserved` when that range holds the record's exact bytes, as a
     carried-over Entry and its fields do. Drop the record's `author:` task:
     every task left in `authoring_tasks` must be reviewed.
   - `model_regenerated` otherwise. Its `authoring_task_id` names a task that
     lists the record in `source_identities` and the range in
     `candidate_range_identities`, with `status` `reviewed` and a
     `reviewer`. A regenerated Entry also names a `mapping_groups` item that
     holds the record, the range, and that task.

   Header atoms are always `model_regenerated`, into Root or Meta lines. The
   index's own Entry and its fields go to one Root line together, in one
   group. Each target range takes one record or one group, so give the Meta
   enough reviewed lines to receive the Header, or group the atoms that one
   line covers. A field targets the same object as its Entry. An Entry that
   keeps only some fields may use `field_preserved` instead: the same task and
   group, plus a reviewed `entry_preservation` that starts from its task's
   `entry_preservation_proposal`.
5. Run the preview command from `next_commands` with the candidate and the
   mapping. A ready Preview names `onboard prepare` next.
6. `aoci cognition onboard prepare --json` freezes the write set and returns
   `interaction`: `host_dialog_request` asks the person in the MCP host's
   dialog, and its exact command is the terminal route. The model never
   approves.
7. `aoci cognition onboard apply --approval-file <approval_file> --json`
   applies the approved migration. When governance is aligned it carries
   `terminal_proof`, the verdict Verify, Check, and the Guide would print, and
   no `next_commands`: the migration is done. While governance still has work
   it names the Guide.
   From there the repository is maintained like any Volumes v1 repository.

## Forward compatibility: unknown team-config keys and `min_aoci_version`

When saving `.aoci/config.json`, AOCI preserves unrecognized keys verbatim (in
sorted UTF-8 key order after known fields) at the top level and inside every
nested object-typed configuration struct (`ai`, `overview_delivery`,
`automation`, `locale_migration`, `managed_scope`,
`managed_scope.approval_thresholds`, `cognition_budget`,
`cognition_budget.whole_index`) so a slightly older binary does not strip a
newer release's team configuration keys on an unrelated write. Unrecognized keys
do not enter any policy, scope, budget, or overview identity, and configurations
without them keep the exact bytes written by prior releases. When an explicit
known edit removes or clears an optional parent object (for example
`aoci config set automation_mode manual`/`legacy` clearing `automation`, or a
locale switch clearing `locale_migration`), unknown keys nested inside that
removed object are deleted with it rather than retaining an empty object.

Team configuration validation is stricter on both reads and writes:
`.aoci/config.json` rejects duplicate keys and case-colliding keys at any
nesting level, rejects nesting deeper than 10000 levels, rejects payloads
exceeding 4 MiB (never writing a file that cannot be read back), and detects the `locale` key case-insensitively to match Go
struct decoding.

Future releases may also set an optional top-level `min_aoci_version` string
(for example `"0.3.0"` or `"v0.2.0-rc10"`) in `.aoci/config.json` when a
repository adopts a format or rule that older binaries must not mutate. This
release never writes `min_aoci_version`, and when the field is absent behavior
is unchanged. When present, if the running binary is older than
`min_aoci_version` (development builds like `v0.2.0-rcN-K-g<hash>` compare
strictly by their base tag with no bypass; unparseable version strings and
malformed values fail closed), every mutating and transaction-recovery CLI
command and every write-capable MCP tool stops before modifying any file and
reports `repository_generation_unsupported` along with the required version, the
running version, absolute-path upgrade guidance, and links to `docs/install.md`
and this guide. Read-only commands (`status`, `verify`, `doctor`, `config get`,
`config list`, `scope show`, `index header show`) and read-only MCP tools
(`aoci_overview`, etc.) continue to work without backfilling legacy `locale`
while surfacing a low-version notice, and `aoci doctor` reports an error-level
finding with its standard non-zero exit code. Known limitation: CLI write
commands evaluate `min_aoci_version` once before taking repository locks (direct
team-config saves re-check before replacing `.aoci/config.json`), rather than
re-checking inside every CLI command's lock hold.

Do not regenerate `aoci.txt`, delete `.aoci`, or force a Baseline update merely because the executable changed. If a future version requires persistent-data migration, its release notes must state the schema boundary, automatic and manual steps, rollback constraints, and tests. In the absence of such notes, treat an unexplained migration request as a stop condition.

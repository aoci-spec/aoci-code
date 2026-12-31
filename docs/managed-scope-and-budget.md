# Managed Scope and cognition budgets

Managed Scope assigns every Safe Inventory object one role: `index`, `observe`,
or `exclude`. It reduces low-value index density without losing deterministic
change awareness for test evidence.

Use `aoci scope show`, `aoci scope explain <path>`, and `aoci scope rule list`
to inspect policy. Add, update, remove, or reset rules with `aoci scope rule`.
`aoci scope budget show` and `aoci scope budget set` manage the project budget;
`aoci scope observe-policy` selects `review_required` or `informational`.
`aoci scope approval-mode` selects `inherit`, `auto`, or `review`; `inherit`
follows the team-owned `automation.mode`.

Configuration edits are proposals. They never silently delete Entries or
advance the
Baseline. The desired configuration is a CAS guard while the Baseline receipt
owns the active policy identity. `aoci scope status` reports
`scope_change_required`; run `aoci scope activate` to activate a configuration-only
change. It uses an empty Candidate Set through the existing preview/apply flow
and does not edit rules or author Entries. When the desired policy, budget,
and authorization posture already equal the active receipt and nothing would
move, it reports `already_aligned` and records no transaction, so an
`applied` result always names a change. Changes needing model-authored
candidates still use explicit `scope preview` and `scope apply`.

With `automation.mode=auto` and inherited or explicit Auto approval, run
`aoci scope authorize --preview-file preview.json` to inspect or persist the
immutable `policy_bound_auto` Receipt, then run `scope apply` with that Receipt.
`scope apply` can also generate the Receipt internally. No TTY confirmation
is used. The Receipt binds the exact policy, Envelope, current formal preimages,
projected index and budget facts, Retention Review, guards, writes, and recovery
direction. It is stored in the transaction Intent, so Resume does not approve
again. `review` needs a person's approval, in the MCP host's dialog or with
`scope approve` in a real TTY (see "Approving a change" below), `legacy` retains
its compatibility boundary, and `off` produces Plan/Preview only and writes
nothing.
Resume or roll back an interrupted transaction with the matching scope commands.

Tightening the posture needs nothing special, but **lowering** it — for example
`review` back to `auto` — is an `approval_policy_relaxation`. A posture may not
ratify its own weakening, so `policy_bound_auto` refuses it and the transition
is authorized under the posture the current Baseline receipt proves: the plan
reports `interaction_required`, and one approval by a person, in the host's
dialog or with `scope approve` in a real TTY, ratifies it. From the next transaction onward the receipt reads the relaxed posture and
ordinary changes are automatic again. A posture is therefore reversible through
the same governed path that tightened it, at the cost of exactly one review.

Pass `--out-file` to `scope approve` so the approval it mints lands in a file
that `scope apply --approval-file` can read. Without it the artifact goes to
stdout and has to be redirected by hand; forgetting the redirect discards a
confirmation that cannot be reused. The file is created only if nothing is
already there, and is written readable by its owner alone, because until the
change is applied anything that can read it can stand in for the person who
answered yes. `scope safety approve` takes the same flag.

Before sharing AOCI assets, `aoci scope status` warns about Git-untracked source
paths already referenced by the index or Baseline, including Observe paths.
`--json` adds the sorted `git_untracked_paths` array when it is nonempty.
Track sources intended for teammates, or review their Scope rules if they should
stay local. By default, the warning is advisory and does not change the exit
code. The check does not change governance or eligibility for work before
`git add`. Missing files and files outside Git
repositories are not reported as untracked. Git-tracked files can still be only
staged, so an empty diagnostic does not prove reproducibility. The query writes
no repository files or Ledger events.

To enforce this check before a commit, run
`aoci scope status --fail-on-untracked --json` from the repository root. If
`git_untracked_paths` is nonempty, the command prints the same status object and
exits 1. Use `aoci verify` separately to check alignment and missing sources.

## Approving a change

When a change needs a person, activation saves the preview and stops with
`managed_scope_human_approval_required`. The person can answer in either of
two places, and both record the same approval:

- **In the agent's window.** If the MCP host shows dialogs (MCP form
  elicitation), the agent calls `aoci_maintain` with the `host_dialog_request`
  arguments from the error's details. The person sees what the change does, as
  AOCI reads it from the preview, and chooses Approve or Reject; they may leave
  a note for the agent. Approve records the approval next to the preview and
  nothing else: the agent then runs the `scope apply` command the result
  returns. Reject writes nothing, and the result tells the agent what the
  person can do next.
- **In a terminal.** The person runs the printed `scope approve` command as
  printed, reads what the change does, and answers `yes`. Pressing Enter
  without typing rejects. `--actor` defaults to `human-operator` and may name
  the reviewer.

After a merge that changed both the rules and Observe files, `scope activate`
refuses with `observed_evidence_review_required` while `scope acknowledge`
waits for the policy to align. Read the paths `scope status --json` lists,
then run `aoci scope activate --reviewed-by <identity>`: the activation records
that review over exactly those paths, the record `scope acknowledge` writes.

After a rejection nothing has changed, but the desired policy still differs
from the active one, so Maintain keeps answering `scope_change_required`. To
drop the change, undo the rule edit (`aoci scope rule remove <rule-id>`, or
restore `.aoci/config.json`) and run `aoci scope activate`; it answers
`already_aligned`. To change it, edit the rules and activate again for a new
preview.

The team setting `human_approval_channel` decides whether a dialog answer
counts. The default, `tty_or_host_dialog`, accepts both;
`aoci config set human_approval_channel tty_only` accepts the terminal alone,
and `scope apply` then refuses an approval recorded in a dialog. A repository
that lists high-risk content in `safe_inventory_high_risk_opt_in` approves in
the terminal only, because that content may be credentials.

The Candidate Set may include a reviewed Curation postimage. A Scope Preview
is also the single versioned Apply Envelope; its digest binds candidates,
policy and budget identities, exact formal pre/postimages, risks, guards, and
recovery direction.

Risk separates `budget_policy_change` from `budget_relaxation`; a Legacy
observe-to-stricter-enforce transition is tightening and may proceed in Auto.
Raising a maximum, returning enforce to observe, weakening safety, including
sensitive content, incomplete Retention Review, P0/P1, source writes,
third-party bytes, or missing recovery is blocked rather than converted into a
routine approval prompt. Reduction size alone does not block Auto.

Automatic workflows never silently delete source files or ungoverned Entries.
When Scope Policy, complete model-owned Retention Review, exact Envelope, CAS,
budget gates, and recovery all agree, Auto may atomically retire Entries as a
role transition. It never deletes the corresponding business source.

Observe changes do not create Entries. Review their impact on production,
Spec, platform, or Header cognition, update formal Entries when needed, then
record the review. From a terminal that is
`aoci scope acknowledge --reviewed-by <identity>` (CLI `scope acknowledge` and
`scope activate` accept flexible human names). Excluded content is never
opened and produces no drift.

A Host on MCP records the same review without a terminal, supplying an
ASCII actor identifier matching `^[A-Za-z0-9][A-Za-z0-9._@-]{1,127}$` (2–128
characters, for example `codex-agent`; leading or trailing whitespace is
rejected by the MCP input schema). A Maintain that
lists pending observations carries `observe_review`: each new, changed, or
removed Observe path with the SHA-256 of its current bytes, a `review_digest`
binding the complete list, and `confirm_request`, the exact call that confirms
it. Under a posture that lets the model acknowledge, and with a batch to
issue, the review rides with the batch: the Host reads those files and passes
`observe_review: {review_digest, reviewed_by}` in the same `aoci_update_entry`
call as the Entries, and the review is recorded before they are written.
Otherwise the Host calls `aoci_maintain` with `intent=observe_review` and the
same `observe_review` object.
AOCI recomputes the list first. If a listed file's bytes moved, or a file
joined or left the list, the call answers `status=stale` with the current
listing and writes nothing, so nothing is acknowledged unread. Otherwise it
runs the transaction `scope acknowledge` runs, with the same Baseline, Ledger,
CAS, Recovery, and approval rules, and answers `acknowledged` with the
confirmed `review_digest`, the count, and the `acknowledged_paths`; when that
leaves the repository aligned, as a change to tests alone does, it also
carries `terminal_proof` and `next_action=none`, and the closing is done. A list longer than one MCP page (20 items) lists its leading page with
`total`, `truncated=true`, `offset=0`, `has_more=true`, `next_offset`, and
`next_page_request` (no `confirm_request` yet). The Host can fetch each
remaining page read-only with `aoci_maintain` (`intent=observe_review`,
`observe_review: {review_digest, offset}`); once every item `[0, total)` of
that `review_digest` has been shown to that MCP session, the final page carries
`confirm_request` and the Host confirms the complete list atomically over MCP
(or confirms directly from a terminal with `scope status --json` and
`scope acknowledge`). Confirming before every page is viewed fails closed as
`observe_review_list_exceeds_mcp_listing`. When the governance posture needs a person, it saves the
preview under
`.aoci/scope-change/` and answers `human_approval_required` with the dialog
request (when the team channel admits the dialog) and the terminal approve and
apply commands. A pending Scope Change is refused until `scope activate` has
applied it.

### Verify a completed Observe review

Use the `transaction_id` from a successful `scope acknowledge --json` result
to open `.aoci/transactions/history/scope-<transaction_id>.json`.

- To see which paths were reviewed, read
  `preview.candidate_set.observe_review.paths`. This includes changed Observe
  files whose role stayed the same. Those files can be absent from the list of
  role changes.
- To see which formal files changed, compare `preimage_sha256` and
  `postimage_sha256` on each image in `preview`, starting with
  `baseline_postimage`. Matching hashes mean the transaction checked the
  file as a guard and left its bytes alone. The `applied_count` in the
  `managed_scope_change_apply` Ledger event counts formal images with
  different hashes. The Ledger file itself has no preimage or postimage hash.
- To compare the recorded images with the files on disk, run
  `aoci scope status --transaction <transaction_id> --json` from the repository
  root. It reports each formal target's current hash and whether it matches
  the recorded image. A later transaction can change those hashes. Use
  `aoci scope status --json` for the current pending review and drift.

Reading the history file and running either status command leaves the
repository files and the Ledger untouched.

## Container directories and progressive onboarding

AOCI can use a directory that is not itself a Git repository as its repository
root. Safe Inventory walks that directory, and each child Git repository below
it (a directory holding a `.git` entry, such as `svc-a/` and `svc-b/` under
`/work`) is read through its own Git: its tracked and non-ignored untracked
files enter one container-relative namespace, its `.gitignore` holds, and a
submodule inside it stays a boundary. Each child `.git` remains excluded by the
hard safety boundary. `aoci scope status --json` counts them as
`child_repositories` in the Safe Inventory summary. This is a practical
bridge, not a workspace identity
model: the resulting Baseline does not retain the child repository boundaries,
and a container indexed before 0.2.0-rc1 drops the child-ignored files from its
inventory at the next `scan`.

Two limits matter:

- Paths outside any child repository (a `tools/` directory, a top-level
  README) have no `.gitignore`; use project `exclude_dirs` / `exclude_files`
  settings or Managed Scope rules for those that must stay out. `aoci config
  set exclude_dirs` replaces the whole list, so keep the defaults in the value
  you set.
- `init` keeps the host configuration it writes (`.mcp.json`,
  `.codex/config.toml`, or `opencode.json`) out of Managed Scope through a Git
  ignore rule, and a non-Git root has none. Left alone, that machine-bound file
  takes the `index` role at the first `scan`, so exclude it with a rule first.
- If the selected root is itself a Git repository, Git is the inventory
  authority. Git does not enumerate the contents of submodules: set
  `recurse_submodules` (below) to read them from the superproject, or
  initialize each submodule separately. For a Git workspace with ignored
  child repositories, see
  [the Codex multi-repository example](agent-integrations.md#codex-with-a-git-workspace-and-nested-repositories).

To start with only part of a large container, add one `exclude` rule per
deferred module, and one for the host configuration, before the first `scan`:

```text
aoci --repo /work init --agent <name>
aoci --repo /work scope rule add later-svc-b --action exclude --pattern svc-b --pattern-kind directory --reason "defer initial indexing"
aoci --repo /work scope rule add host-config --action exclude --pattern .mcp.json --pattern-kind file --reason "machine-bound host configuration"
aoci --repo /work scan
```

Once the first `scan` has created a Baseline, edit the rules and run
`aoci scope activate` to adopt the narrower scope.

Starting with v0.2.0-rc3, excluding an Index source that is still waiting
for its first Entry follows the ordinary approval policy while both the Code
and Database Volumes are empty. An eligible change can apply automatically
in `auto` mode. Once either Volume has an Entry, dropping such a source
counts as a coverage reduction and requires human approval.

To defer several directories in one edit, repeat `--pattern` before the first
scan. The rules share a reason and each has its own ID in the result.

```text
aoci --repo /work scope rule add later --action exclude --pattern-kind directory --pattern svc-b --pattern svc-c --reason "defer initial indexing" --json
```

All directories must be valid before the batch is saved. Keep the returned IDs
so you can remove the corresponding exclusions later.

Do not build this policy as `exclude **` followed by `index svc-a`. A user
`index` rule overrides the production profile and would pull tests and fixtures
into the Whole-Index instead of preserving their ordinary `observe` or
`exclude` roles.

To add deferred modules later, remove their rules together and activate the
resulting Scope Change. Use the IDs returned by the add command:

```text
aoci --repo /work scope rule remove "$svc_b_rule_id" "$svc_c_rule_id"
aoci --repo /work scope activate
```

The removal validates every ID before saving the desired policy once. A missing
or duplicate rule ID leaves all rules in place. Before the first scan, the
remaining policy takes effect at that scan. Once a Baseline exists, removal
changes only the desired policy; the active scope, Entries and Baseline remain
unchanged until a separate Scope Change applies it.

Removing an `exclude` rule can widen coverage, while removing an `index` rule
can narrow it: the remaining ordered rules and profile determine each path's
new role. `scope activate` previews the combined effect. Safe expansions may
apply under the existing Auto policy; a coverage reduction requiring human
approval stops at the normal approval boundary. A batch does not bypass the
existing coverage-reduction, safety, or budget guards.

With effective approval mode `auto`, an ordinary safe expansion can use
policy-bound Auto. When the preview requires human approval, activation stops,
saves the preview under `.aoci/scope-change/`, and prints the approve and apply
commands to run in order. Approval asks a person for `yes` in a real TTY, or
in the MCP host's dialog. Existing safety refusals remain refusals. After Apply, the next ordinary
`aoci_maintain` batch plans the newly admitted files. Until then, excluded
modules are absent from the formal index and cannot support a complete
cross-module conclusion.

## Starter rules for vendored static assets

A repository initialized with the production profile starts with twenty `observe`
rules for material that a first build would otherwise author Entries for
without gaining system cognition. The first seven cover the third-party bundles
that live inside a project's own tree. They
come from a real Java repository, where the profile put 141 files under
`static/ajax/libs/`, 52 minified bundles, and 17 fonts into the index role and
the model spent a third of the first build authoring Entries for jQuery and
Bootstrap. `aoci init` writes them into `.aoci/config.json` exactly once, only
when no config exists yet. An existing repository never receives them, and the
profile's built-in rules and `DefaultPolicy` are unchanged, so no identity
moves at an upgrade. The rules are named `starter-vendored-<slug>`:

| Rule | Pattern |
| --- | --- |
| `starter-vendored-static-libs` | `**/static/**/libs/**` |
| `starter-vendored-static-lib` | `**/static/**/lib/**` |
| `starter-vendored-static-plugins` | `**/static/**/plugins/**` |
| `starter-vendored-min-js` | `**/*.min.js` |
| `starter-vendored-min-css` | `**/*.min.css` |
| `starter-vendored-source-map` | `**/*.map` |
| `starter-vendored-fonts` | `**/fonts/**` |
| `starter-vendored-third-party` | `**/third_party/**` |
| `starter-vendored-third-party-dash` | `**/third-party/**` |
| `starter-vendored-svg` | `**/*.svg` |
| `starter-vendored-certificate-crt` | `**/*.crt` |
| `starter-vendored-certificate-cer` | `**/*.cer` |
| `starter-vendored-npm-lock` | `**/package-lock.json` |
| `starter-vendored-yarn-lock` | `**/yarn.lock` |
| `starter-vendored-pnpm-lock` | `**/pnpm-lock.yaml` |
| `starter-vendored-cargo-lock` | `**/Cargo.lock` |
| `starter-vendored-poetry-lock` | `**/poetry.lock` |
| `starter-vendored-gemfile-lock` | `**/Gemfile.lock` |
| `starter-vendored-composer-lock` | `**/composer.lock` |
| `starter-vendored-go-sum` | `**/go.sum` |

The last thirteen arrived in 0.2.0: a vendored `third_party` or `third-party`
tree (this repository's own carried connector is 57 Entries, an eighth of its
index), SVG markup, public certificates, and the generated lockfiles of the
common package managers. A private key is never in this list because the
built-in sensitive-name rules already exclude it, and each lockfile's manifest,
such as `package.json` or `go.mod`, keeps the index role. A repository
initialized before 0.2.0 keeps the seven rules it was born with.

A `lib` or `plugins` directory outside `static/` is not matched: `src/lib` is
ordinary code and keeps the index role. No rule names a `vendor`, `dist`, or
`build` directory, because the safety boundary already refuses any path with
one of those segments before rules run. The rules carry source `builtin`, the
lowest rule priority, so the profile's own test and fixture rules still win on
an overlapping path, and any rule added with `aoci scope rule add` overrides
them whatever its `--order`. `aoci scope rule reset production` restores the
bare profile and drops them as well.

Check the roles before the first `scan` with `aoci scope rule list` and
`aoci scope explain <path>`. If one of these paths holds your own code, remove
the rule before that scan; nothing needs approval yet:

```text
aoci --repo . scope rule remove starter-vendored-static-lib
```

After the first `scan` the same removal widens the index and is an ordinary
Scope Change: run `aoci scope activate` afterwards, as for a deferred module.

## Files that never need an Entry

Managed Scope decides which files are in the index role; it does not decide
whether a model can read them. An index-role file that is empty, binary (a NUL
byte in its first 8000 bytes), or above 1 MiB carries nothing a model can turn
into semantics, so it is held out of authoring rather than
handed to a decision: `aoci scan` announces the count, Verify lists each one
under `code_drift.skipped` with a `code_skipped` finding and its cause,
Maintain never issues it, Guide never counts it, and a repository whose only
findings are these is aligned. `curation_exclude` is different: a path it
names never enters the index role from the first scan on, and editing it later
is a policy change that needs a Scope Change. An index-role file that carries a
valid `exclude` decision in `curation.json` is the other held kind, reported as
`code_curation_excluded`. Held files stay in the Baseline and in Managed Scope,
so no Scope Change is needed to reach aligned over a tree that holds images or
dumps, and a held file can still receive an Entry through a direct
`aoci_update_entry` with its `source_sha256`, after which it is governed like
any other object. Held files are not the lever for size: excluding a
directory of generated assets is still a Managed Scope rule, and a rule added
after the first scan is a coverage reduction that needs approval.

Configured directory lists and built-in names keep files out before any rule
runs. A built-in name is one that never denotes source: `node_modules`,
`__pycache__`, `.next`,
`.nuxt`, `.output`, `.cache`, the `.git`, `.aoci`, and `.codegraph` runtime
trees, and the runtime and database data directories. A configured name comes
from `exclude_dirs` and `exclude_root_dirs` in `.aoci/config.json`. For a new
repository, `init` puts `backup`, `backups`, `build`, `cache`, `coverage`,
`dist`, `target`, `tmp`, `uploads`, `artifacts`, `vendor`, `logs`, and `run`
in `exclude_root_dirs` (`logs` and `run` were built-in runtime names through
v0.1.1; log, PID and socket files stay excluded by suffix). A tracked
`src/build/tool.go` or `views/monitor/cache/index.vue` is therefore source;
`build/output.js` or `cache/data` at the repository root is excluded, and so
is a git-ignored `packages/web/dist/` at any depth: a name in this list counts
as an artifact at the root or wherever git ignores it, and such a directory is
one inventory line that no rule reaches (#104, #97). Other configured names
remain in `exclude_dirs` and match at any depth. Every
other nested git-ignored path keeps the usual `exclude` role, and an explicit
Managed Scope rule can still include it. A configured exclusion of either kind
is changed in the configuration, not by a rule. `scope explain` names the
matching entry.

Repositories initialized before rc20 keep their persisted `exclude_dirs`
list and its any-depth behavior; the binary upgrade alone changes neither
their scope nor their policy identity. To opt in, move the names from
`exclude_dirs` to `exclude_root_dirs` with `aoci config set` for each field
(`cache` and `temp` were never in the default `exclude_dirs`, so a tracked
module under one of those names became a Missing Entry in rc19 already), then
run `aoci scope activate` and review the preview: newly included nested
source paths need Entries. Through v0.1.0-rc18 all of these names were
built-in exclusions with no way back (#100); rc19 left them to `exclude_dirs`;
rc20 added `exclude_root_dirs` for new repositories (#104). A repository that
carries `exclude_root_dirs` needs rc20 or later on every machine: an older
binary neither honours the field nor preserves it when it saves the team
configuration.

The built-in sensitive-name rule is likewise a persisted choice, the team key
`sensitive_name_rules` (#148). `v1` is the rule every release through v0.1.1
applied: `.env` and `.env.<name>`, named credential files, private keys, and
`secrets.*`. `v2` adds the shapes operational repositories use: a file name
with an `env` component after the first (`prod.env`, `manager-login.env`,
`api.env.local`) and a credential word (`credential`, `secret`, `password`,
`passwd`, `apikey`, `token`, `api-key`, and their plurals) as a whole word of
a data or configuration file name (`api-credentials.yaml`, `token.txt`,
`passwords.json`). Under `v2` a name ending in `.example`, `.sample`, `.template`, or
`.dist` is a template whatever precedes the suffix (`v1` exempts only
`.env.<name>` templates, so `secrets.yaml.example` is sensitive under `v1`
and a template under `v2`), a source file such as `tokenizer.go`
or `password_hasher.go` is never matched because the rule reads names and
never content, and a directory keeps the `v1` classification. `init`
persists `v2` for a new repository. An initialized repository keeps `v1`
until its team runs `aoci config set sensitive_name_rules v2` and then
`aoci scope activate`: the preview lists every indexed path the new rule
excludes, and because that is a coverage reduction the activation pauses for
approval. `aoci doctor` lists the same paths beforehand, and `scope explain`
reads `builtin_sensitive_name:sensitive` for one of them afterwards. A path
the team still wants indexed goes in `safe_inventory_high_risk_opt_in` as an
exact path. A repository that carries the key needs this release on every
machine, as with `exclude_root_dirs`.

A git submodule is its own repository. The superproject tracks only its
commit, so `scan` lists none of its files, reports the gitlink as one
`git_submodule` boundary, and says how many submodules it left alone;
`scope explain` on a path beneath one names the boundary. To index
first-party submodules from the superproject, enable the team switch before
the first `scan` (or as a governed Scope Change afterwards):

```bash
aoci config set recurse_submodules true
aoci scope preview
```

Each initialized submodule is then read through its own Git, exactly as a
container child is: its `.gitignore` holds, its `.git` stays excluded, and
its Entries live in the superproject's Volume under the submodule path.
Discovery asks Git for paths only (`ls-files`), so no tracked file is read
to list it, including one Safe Inventory excludes.

Two boundaries apply, and they are checked separately. The working-tree
boundary: the submodule's work tree, and every directory leading to it, must
be a real directory inside the root, never a symbolic link. The Git-metadata
boundary: Git must report that work tree as its own top level. Where the
metadata lives is Git's business; the usual `.git` file pointing into the
superproject's `.git/modules/` is accepted, as is any other gitdir Git
resolves for that work tree.

A submodule whose checkout is unavailable locally (never initialized, or
after `git submodule deinit`) stays a `git_submodule` boundary, at any
nesting depth; run `git submodule update --init --recursive` to read it. Its
existing Entries and Baseline records are kept meanwhile: Maintain does not
offer them as orphans, because the gitlink and the team configuration are
unchanged. Moving a submodule to another commit changes its files, which the
next Maintain reports as drift like any other change.

A submodule whose every path is excluded anyway is not listed through its
Git at all, so a workspace that defers most of its submodules stays fast:
one under a hard exclusion (a built-in directory, `exclude_root_dirs`,
`exclude_dirs`), or one an enabled user `exclude` directory rule without
exceptions covers while no user rule of another action reaches into it.
Each is one exclusion line instead of one per file (#107).

A git-ignored directory whose every file is a hard exclusion anyway, because
its name is built in or a component listed in `exclude_dirs` or in
`exclude_root_dirs`, is one line in the inventory with that category, and git
does not list what is beneath it. Through v0.1.0-rc17 the inventory
had git list every one of those files on every `scan`, `verify`, and Maintain,
only to exclude them; a
`node_modules` with tens of thousands of files cost tens of seconds per call,
and a pnpm workspace whose package links form a cycle never finished on
Windows (#97). Every other git-ignored path is listed one by one as before: an
ignored directory such as `gen/` or `out/`, and ignored files inside untracked
directories. Those files keep the `exclude` role with rule source
`git_ignored` unless a rule gives them another role, so a rule or an exact
high-risk opt-in reaches them exactly as it did, and no candidate, role, or
identity changes on upgrade.

## Scale boundary

A **new** project's Whole-Index budget defaults to 200000 target / 300000
warning / 400000 max tokens. These numbers are the default written into
`.aoci/config.json` by `aoci init`; they are not a system limit. They name the
budget status that Overview, `verify` and `scope status` report, and nothing
refuses a write because of the index's total size: an index may be read outside
an Agent, so how much of it a Host can read at once is the Host's limit. An
existing repository's effective budget is whatever its own `.aoci/config.json`
records, and a repository whose config carries no `cognition_budget` block
keeps the original 120000 / 180000 / 240000 permanently, because that policy's
identity is stamped in its Baseline and moving it would force a Scope Change
the repository did not earn.

The field limits are the budget gates that remain. New repositories initialize
with `cognition-budget-policy/v2` (a single C-banded Unicode rune and UTF-8
byte table in `.aoci/config.json`):

- **F**: `C9-8` ≤ 160 runes / 320 bytes, `C7-5` ≤ 120 / 240, `C4-1` ≤ 80 / 160
- **R** (≤ 8 items): `C9` ≤ 360 / 542, `C8` ≤ 360 / 422, `C7-5` ≤ 272 / 272, `C4-1` ≤ 152 / 152
- **S**: `C9-8` ≤ 600 / 1200, `C7-4` ≤ 200 / 400, `C3-1` ≤ 50 / 100
- **A**: ≤ 400 runes / 6 items (fixed structural limit)

Existing v1 repositories keep `cognition-budget-policy/v1` (or `LegacyPolicy`
when no `cognition_budget` block is present) with identical `budget_policy_identity`
and behavior: in enforce mode an Entry whose R exceeds its C band, or whose S
exceeds its hard limit (the band floored by the S quota, below), comes back to
the model to re-author. Loading an existing index (`cognition.Load`) never
rejects older entries for v2 per-C tightening; only writes and budget
assessments enforce it. A repository that wants a smaller index can spend the
reduction levers — Scope roles that keep non-cognition files out of Index,
tighter field bands, and an explicit `cognition_optimization` review pass.
Splitting the Code Volume itself into partitions is deliberately not supported
in v1.

The thresholds change through the budget command. Field bands change through a
complete `cognition-budget-policy/v2` (or v1) file: save what `aoci scope
budget show` prints, edit the band limits in it, and pass it back. If an older
repository switches to `v2` in `enforce` mode while existing entries exceed the
tighter bands, `scope activate` refuses and guides you to activate `observe`
first, run `cognition_optimization` to compress oversized entries, and then
re-enable `enforce`:

```
aoci scope budget set --max-tokens <n> --warning-tokens <n> --target-tokens <n>
aoci scope budget show > .aoci/budget-policy.json
aoci scope budget set --policy-file .aoci/budget-policy.json
```

In Windows PowerShell 5, `>` writes UTF-16, which `--policy-file` refuses;
write the file as UTF-8 without a BOM, as section 9 of the
[Windows host-agent guide](windows-host-agent.en.md) shows.

That edits the desired policy. Activate it through the governed Scope Change
transaction:

```
aoci scope activate
```

Raising a budget is a policy relaxation, so activation stops with exit 2 and
prints the approve and apply commands. The preview is retained under
`.aoci/scope-change/`; a person approves it in the MCP host's dialog or with
`scope approve` in a real TTY ("Approving a change" above). With `--json`, the error details contain `preview_file`,
`approve_command`, `apply_command`, and, when the dialog route is open,
`host_dialog_request`. Successful activation returns the existing Scope Change
result.

For explicit candidate workflows, also keep artifacts under `.aoci/scope-change/`.
A new worktree file between preview and apply can change the bound inventory
and cause `managed_scope_replay_mismatch`; `.aoci` is always excluded.

### The candidate set

`scope preview` and `scope plan` read one JSON document,
`managed-scope-candidate-set/v1`. Every field it may carry is listed here; an
unknown field is refused, and a refused entry or disposition names its position
and the field that disqualified it (`entries[1]: candidate_id is empty`).

| Field | Required | Content |
| --- | --- | --- |
| `version` | yes | `managed-scope-candidate-set/v1` |
| `entries` | no (defaults to empty) | Entry candidates: sources whose Entry this transaction writes or rewrites. Each carries `candidate_id` (non-empty, unique within the set), `path` (normalized repository-relative, forward slashes), `source_sha256` (SHA-256 of the live source bytes), `new_entry` (one complete Entry line), `review_status` (`reviewed`), and `current_entry_sha256` (SHA-256 of the Entry line the index holds now; required when the path already has an Entry, omitted when it does not). |
| `dispositions` | no (defaults to empty) | One `scope-entry-disposition/v1` per Entry that leaves the index role: `version`, `source_path`, `current_entry_sha256`, `target_role`, `unique_semantics` (present, may be an empty list), `disposition` (`no_unique_semantics`, `transfer_to_existing_entry`, `transfer_to_spec`, `transfer_to_header`, `explicit_drop_approved`), `target_entry` (the receiving path, for transfers), `review_status` (`reviewed`), `reviewer`. `retain_as_index` is not a disposition but a request to revise the policy. |
| `header` | no | A header candidate: `candidate_id`, `current_header_sha256`, `new_header`, `review_status`. |
| `curation` | no | A curation document to activate with the policy. |
| `observe_review` | no | Acknowledgement of changed Observe evidence: `paths`, `review_status`, `reviewer`. `scope acknowledge` writes this for you. |
| `safety_approval` | no | A recorded approval for high-risk opt-ins; `scope safety approve` produces it. |

A configuration-only change uses an empty set: `version` alone, or `entries`
and `dispositions` empty, nothing else. `scope activate` supplies it for you.

### What each layout lets the candidate set carry

Under the Legacy layout, one `aoci.txt` holds every Entry and the transaction
edits that document. An index source whose bytes changed since the Baseline
therefore needs an Entry candidate, and a plan without one fails closed with
`managed_scope_index_source_stale: <path>`. This transaction is the one Legacy
index write 0.2.0 retains: every other Legacy authoring surface is retired,
and the layout migrates first.

Under Volumes v1, `aoci.txt` is the Root manifest and holds no Entries. Entries
live in the Code Volume and are written only through `aoci_maintain` and
`aoci_update_entry`. So a Volumes candidate set carries policy only: `entries`
and `dispositions` must be empty and `header` absent, and a set that carries
any of them is refused with `managed_scope_volumes_entry_candidates_unsupported`
before anything is projected. A changed index source does not block a Volumes
Scope Change. The plan keeps that source's old fingerprint in the postimage
Baseline and lists the path under `source_stale_retained`; every plan object
for that path carries the retained digest, and the live digest the plan was
minted against is in the preview's `source_guard`. After Apply the source is
still Stale, so the next `aoci_maintain` plans it and one ordinary batch
aligns it.

### Leaving `scope_change_required`

While desired policy differs from active, Verify, Check, Status, Maintain, and
Guide report `scope_change_required` and every authoring path refuses to
write. To show what diverged without guessing, `scope status`, Verify, Check,
Status, Guide, and Maintain include a structured desired-vs-active
`policy_diff` covering exact persisted Baseline fields (such as budget fields
and `observe_change_policy`) plus single-field SHA-256 counterfactual proofs
for policy toggles (such as `sensitive_name_rules`, `recurse_submodules`,
exclusions, and rules). Two exits exist, in either layout:

1. Activate the edit with `aoci scope activate`.
   Under Volumes this works over changed sources (previous section); under
   Legacy, use explicit preview/apply with an Entry candidate for each path
   named as stale. Activation does not supply those semantics.
2. Revert the edit (`scope rule remove <rule-id>`, or `scope budget set` back
   to the active values) so desired equals active again.

Aligning the sources first is not an option: Maintain will not write until the
policy is active. Before 0.1.0-rc12 that ordering, combined with the stale
guard, left a Volumes repository with one changed file and one pending rule
with no legal move.

### What the Whole-Index size costs

The Whole-Index thresholds only name the budget status: they neither refuse a
write nor govern what a model can receive.

A Whole-Index is delivered as a chunk chain, `overview_delivery.chunk_tokens`
per chunk with a default of 7000, so the index size decides how many round trips
a complete delivery takes: about 9 chunks at 58000 tokens, about 58 at 400000,
about 105 at 733000. Every chunk is a place where a host context compaction can
void the chain, and only the closing attestation detects that it happened. There
is no partial-repository delivery to fall back on — `aoci_overview` scopes by
domain (`code`, `database`, `all`), never by subset.

So a repository whose estimate runs to several hundred thousand tokens has a
role question to settle early. The Scope Proposal `aoci init` prints reports
`estimated_whole_index_tokens` as `1800 + index_count * 110` before any Entry is
authored; read it early. If most of the tracked tree is entering the index role,
move test fixtures, generated samples and vendored sources to `observe` or
`exclude` first. A Whole-Index far larger than a Host's context window is one a
model cannot assimilate in a single delivery, so role reduction is the answer.

### The S band and the S quota

Under `cognition-budget-policy/v2` (new repositories), `.aoci/config.json`'s
`cognition_budget.fields` is the single authority for F, R, and S ceilings in
both Unicode runes and UTF-8 bytes; starter Meta templates omit `#S quota:`,
and any legacy `#S quota:` line is ignored by v2 budget enforcement. The load
gate guarantees readability only (config-independent structural ceilings); per-policy
structural FRAS length limits (v1 `F<=160`, `R<=360`, `S<=LimitForC(Meta)`; v2
C-band limits) are enforced on candidate writes and reported by governance
assessment (`verify`, `check`, `guide`, `aoci_maintain`, `aoci_overview`, and
`terminal_proof`).

Under `cognition-budget-policy/v1` (existing repositories), two declarations
describe how long an S may be: the Meta's `#S quota` line in
runes, which the authoring contract quotes to the model, and the budget
policy's per-C S band in tokens (UTF-8 bytes / 3). One CJK character is three
bytes, so a band below the quota would refuse what the contract permitted: a
C7 Entry at 80 of its declared 200 characters. The S hard limit is therefore
the greater of the band maximum and the effective rune quota, exactly as the
error-level rune gate resolves it. An S inside its declared quota is never
`entry_field_budget_exceeded`, the `s_max_tokens` a candidate carries is that
floored value, and the band only binds when a policy raises it above the
quota. R has no rune quota and keeps its band.

### S coverage

The budget report also measures how many Entries carry an S at all. `aoci
verify --json` (`cognition_budget.s_coverage`), `aoci check`, `aoci scope
status`, and the Maintain response (`governance.budget.s_coverage`) list one
row per S band of the effective policy with `min_c`, `max_c`, `entries`, and
`s_present`; an S is present when it is neither empty nor the explicit `S:-`.
Three headline fields follow: `high_importance_entries` (Entries at or above
the machine constant `HighImportanceMinC`, currently C7),
`high_importance_s_absent`, and `high_importance_s_absent_percent`. Under
Volumes v1 the tally covers the Code Volume, which is the population a
`cognition_optimization` pass reviews.

When at least one high-importance Entry exists and the absent share reaches the
machine constant `HighImportanceSAbsentHintPercent` (currently 25), `check` and
`verify` print one hint: run `aoci_maintain` with
`intent=cognition_optimization` so a model re-reads those Entries. It is a
hint, not a gate. It adds no issue and changes no exit code, and a repository
whose model looked and found nothing worth recording stays green.

### Content-volatile files whose cognition never changes

Some generated files change bytes on every build while their Entry text never
moves — a compatibility matrix, a rendered report, a checksum listing. Every
such change makes the Entry stale, and stale means the model is asked to
re-confirm.

There is deliberately no per-file bypass for this. An Entry's binding to its
source SHA is the property the whole write chain protects: a file exempted from
staleness is a file whose real semantic change would never reach review again,
and nothing in the machine can tell a harmless regeneration from a meaningful
one. That judgement is exactly what the binding exists to force.

Two governed levers cover the case instead:

- **Change the role once.** If the file's cognition is generic, it does not
  need an Entry: move it to `observe` (drift becomes an acknowledgement, not an
  authoring round) or `exclude` through the ordinary Scope Change flow. One
  approval, and the per-build cost is gone.
- **Resubmit the same text.** If the Entry is worth keeping, answer the stale
  candidate with the identical Entry text. A byte-identical resubmission is
  recognized, applies zero formal writes, and advances the Baseline —
  `duplicate_applies` in the result is that path confirming itself. The cost is
  one maintain/update round, and current-state enumeration is already folded
  out of that round's transport.

For the normative lifecycle, retention dispositions, safety boundaries,
transaction order, and token gates, see
[`aoci-managed-scope-and-budget-v1.txt`](../spec/public/aoci-managed-scope-and-budget-v1.txt).

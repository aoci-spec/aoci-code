# AI Agent Integrations and Execution Modes

AOCI-CODE runs beneath a host AI Agent. The AI Agent performs semantic
understanding; AOCI-CODE supplies persistent cognition and deterministic
governance. Host configuration must use the same absolute binary and repository
root whose identity was verified.

After writing or changing an MCP configuration, first check whether the current
host session already exposes the AOCI tools. Refresh or reopen that project
session only when it has not loaded the new server; hosts that support dynamic
MCP reload do not require a blanket application restart.

The host configuration files written by `aoci init --agent` (`.mcp.json`,
`.claude/settings.json`, `.codex/config.toml`, `opencode.json`) embed
machine-bound absolute binary and repository paths, and must not be committed:
a committed copy is broken on every other machine, and because each installer
detects an existing entry by key presence, re-running `init` there silently
keeps the broken paths.

`init` adds the files it just wrote to the repository's `.gitignore` under its
own marked block, so an ordinary `init` then `scan` leaves them out of Git and
out of Managed Scope. It only ever appends, never rewrites maintainer content,
and it skips any path that Git already tracks — a tracked host configuration is
a decision `init` will not reverse for you. The timing matters: Managed Scope
roles are fixed by the first `scan`, `scan --force` cannot advance them, and
removing a path afterwards is a coverage reduction that requires an approved
Scope Change. If you configure a host by hand, add its file to `.gitignore`
before the first `scan`.

## Codex

```bash
aoci --repo /absolute/path/to/repository init --agent codex
```

This writes or extends project-level `.codex/config.toml`:

```toml
[mcp_servers.aoci]
command = "/absolute/path/to/aoci"
args = ["--repo", "/absolute/path/to/repository", "mcp"]
```

Add `--hooks` to install the optional context-compaction integration:

```bash
aoci --repo /absolute/path/to/repository init --agent codex --hooks
```

This installs a project `compact_prompt` plus a `SessionStart` hook for the
`compact` source. The compact prompt permits the handoff to retain only AOCI
receipt identity, unfinished write or Recovery state, and an immediate reload
instruction; it must not retain or summarize Whole-Index or Overview Header,
Entry, Chunk, Challenge, or Attestation bodies. `SessionStart(compact)` reasserts
the reload instruction after the Host resumes.

Codex treats `compact_prompt` as a complete override, not an appended fragment.
AOCI therefore preserves the Codex 0.149 default handoff instructions in its
managed prompt and adds the AOCI exclusion rule. If the project already defines
`compact_prompt` or `experimental_compact_prompt_file` outside the AOCI marker,
installation stops without changing the file so the operator can merge the
policies deliberately.

Review the repository and inspect the installed hook before granting trust with
Codex `/hooks`; project hooks do not run until trusted. A `PreCompact` hook
cannot inject text into, or delete history from, the Host's compaction input, so
it cannot enforce this boundary by itself. Codex still receives no file-edit
hook: MCP tools and the Guide govern cognition writes.

### Host prerequisites observed with Codex 0.149

These are Codex-side settings that an unattended acceptance run had to make
before AOCI could be used through it. Only the last one may also call for a
team AOCI setting.

- Custom model providers speak the Responses API only; a provider configured
  with `wire_api = "chat"` is no longer accepted.
- Headless `codex exec` asks for approval on every MCP tool call by default.
  Set `mcp_servers.aoci.default_tools_approval_mode = "approve"` for a run
  that has no one to answer, and redirect standard input from `/dev/null`
  when the invocation has no terminal.
- Tool results are truncated per model from Codex's model metadata: built-in
  models keep roughly 10,000 tokens per result, and a model outside the
  catalog falls back to a smaller ceiling (one DeepSeek endpoint kept about a
  third of each Overview chunk). Either raise the ceiling for that model
  through `model_catalog_json`, or set the team `overview_delivery.chunk_tokens`
  (floor 4000) below the ceiling so every chunk arrives whole. A chunk the
  Host cut short cannot be confirmed as delivered, and the Attestation
  challenge then fails or reports truncation, so the symptom is a refusal to
  claim complete cognition rather than a silent gap.
- A Maintain response is subject to the same per-result cap. The batch is cut
  by the team transport budget `maintain_transport_budget_bytes`, whose
  default of 24 KiB stays under the built-in ceiling; a repository initialized
  with `--agent claude` starts at 40 KiB because Claude Code delivers about
  50 KB inline, so a mixed team that adds Codex lowers it with
  `aoci config set maintain_transport_budget_bytes 24576`.

## Claude Code

```bash
aoci --repo /absolute/path/to/repository init --agent claude
```

This merges an `aoci` server into project `.mcp.json`. Add `--hooks` only if the optional Claude Code `PreToolUse` integration is desired:

```bash
aoci --repo /absolute/path/to/repository init --agent claude --hooks
```

The hook is a thin pre-write guard, not an AI Agent runtime and not a replacement governance flow.

### Claude Code on Windows, repository in WSL

When the Host runs on Windows and the repository and the `aoci` binary live
in WSL, `init --agent claude` run inside WSL writes Linux paths the Windows
Host cannot start. Start the server through `wsl.exe` instead, in the
`.mcp.json` the Windows session loads, with both paths as WSL sees them:

```json
{
  "mcpServers": {
    "aoci": {
      "command": "wsl.exe",
      "args": ["-d", "Ubuntu", "--", "/home/you/bin/aoci", "--repo", "/home/you/src/repository", "mcp"]
    }
  }
}
```

Replace `Ubuntu` with the distribution `wsl -l` lists. Run every `aoci` CLI
command the server hands back inside WSL too: its `next_commands` carry the
Linux binary path and `--repo`. `init --hooks` does not apply to this layout.

## OpenCode V1

```bash
aoci --repo /absolute/path/to/repository init --agent opencode
```

This creates or strictly merges the stable OpenCode V1 project configuration at
the repository root, `opencode.json`:

```json
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "aoci": {
      "type": "local",
      "command": [
        "/absolute/path/to/aoci",
        "--repo",
        "/absolute/path/to/repository",
        "mcp"
      ],
      "enabled": true
    }
  }
}
```

If the current OpenCode project session already exposes the AOCI tools, no
restart is required. Otherwise refresh or reopen that project session and then
verify the loaded server. OpenCode may display MCP tool names with the server
prefix, for example `aoci_aoci_rules`; the AOCI Server itself still exposes the
same nine tool identities.

The first implementation intentionally does not merge OpenCode V2
`mcp.servers` documents or JSONC configuration. It fails closed instead of
creating a competing configuration or stripping comments; configure those
formats manually after reviewing the installed OpenCode version.

## Cursor

```bash
aoci --repo /absolute/path/to/repository init --agent cursor
```

The current release prints a reference `.cursor/mcp.json`
configuration but does not write it. Verify the syntax against the installed
Cursor version before adding it manually:

```json
{
  "mcpServers": {
    "aoci": {
      "command": "/absolute/path/to/aoci",
      "args": ["--repo", "/absolute/path/to/repository", "mcp"]
    }
  }
}
```

This limitation must remain visible in compatibility claims; a reference template is not native-host validation.

## Pi

```bash
aoci --repo /absolute/path/to/repository init --agent pi
```

Pi reads project MCP servers from `.pi/mcp.json` once the project is trusted
in Pi, in the `mcpServers` shape `.mcp.json` uses, and reads a repository-root
`AGENTS.md` on its own. `init --agent pi` merges the `aoci` server into that
file, keeps it out of Git and Managed Scope, writes the managed `AGENTS.md`
block, and installs nothing else: Pi's hooks are TypeScript extensions, which
AOCI does not ship (`--hooks` is reported as ignored). Transport settings stay
at the defaults because Pi's tool-result window has not been measured.

Validated: Pi (`@earendil-works/pi-coding-agent` 1.6.0) lists the server from
that file as connected with its nine tools in `pi mcp list --json` once the
project is trusted. An agent run that calls the tools was not exercised here.
In a directory no Git repository governs, `init` excludes `.pi/mcp.json` from
Managed Scope by rule before the first scan, as it does for every host file.

## Qoder

```bash
aoci --repo /absolute/path/to/repository init --agent qoder
```

Qoder reads the same project-level `.mcp.json` that Claude Code reads, so
`init --agent qoder` writes that one file and the managed `AGENTS.md` block,
records the host, and installs no hook (`--hooks` is reported as ignored).
Qoder also reads a repository-root `AGENTS.md` on its own. The transport
settings stay at the conservative defaults (`chunk_tokens=7000`, `24 KiB`
Maintain budget) so existing repositories keep a stable identity; larger
repositories configured with `chunk_tokens=12000` also deliver cleanly.

Validated: Qoder CLI (`@qoder-ai/qodercli` 1.1.64, Linux) lists the server
from that file with `qoder mcp list` as `aoci ... (stdio) - Connected` and
`qoder mcp get aoci` names `.mcp.json` as its project-scope source; project
servers ask for a one-time approval in Qoder. Qoder CLI CN (`1.1.70`, Linux/WSL)
has additionally been exercised end to end through full first-build (512
Entries, `chunk_tokens=7000`, 13 Chunks) and day-2 Code + Database maintenance
(1,060 Entries / ~146K tokens, `chunk_tokens=12000`, 13 Chunks) with zero
truncation and passing `10/10` Challenge attestations.

Qoder Desktop / IDE: when connected to a WSL workspace, starting a new task
after `init --agent qoder` automatically loads the project `.mcp.json` (when
`enableAllProjectMcpServers` is enabled in WSL Qoder settings). Do **not**
paste a Linux `/home/...` path directly into the Windows-side custom Connector
UI—that UI spawns the process on Windows, where a Linux path exits immediately
during discovery; if you must register a WSL server from the Windows side,
wrap it with `wsl.exe` as documented under [WSL](#wsl) below. For native
desktop workspaces that do not auto-load project `.mcp.json`, paste the
`mcpServers` block below in Settings > MCP:

```json
{
  "mcpServers": {
    "aoci": {
      "command": "/absolute/path/to/aoci",
      "args": ["--repo", "/absolute/path/to/repository", "mcp"]
    }
  }
}
```

## Antigravity

```bash
aoci --repo /absolute/path/to/repository init --agent antigravity
```

Antigravity discovers workspace MCP servers from
`.agents/plugins/<plugin>/{plugin.json,mcp_config.json}` when opening a new
conversation in the repository directory, and reads the repository-root
`AGENTS.md` on its own.

`init --agent antigravity`:

- creates `.agents/plugins/aoci/plugin.json` (preserving an existing valid
  manifest) and merges `mcpServers.aoci` into
  `.agents/plugins/aoci/mcp_config.json` with exact absolute binary and
  `--repo` paths;
- keeps the plugin name (`aoci`) and server key (`aoci`) short so every
  qualified tool name (`mcp_<plugin>_<server>_<tool>`, longest 26 characters)
  stays well within Antigravity's 64-character tool-name ceiling;
- sets `overview_delivery.chunk_tokens` to `12000` on a new configuration so
  each chunk (~36 KiB body plus JSON receipt and `section_ordinals`) fits
  inside Antigravity's 46,080-byte per-call `read_file` window when inline
  output spills to a per-call file, while leaving
  `maintain_transport_budget_bytes` at its default;
- keeps both plugin files and their `.backup.*` files out of Git (`.gitignore`)
  and Managed Scope before the first scan, refuses symlinked targets unread,
  and installs no hook (`--hooks` is reported as ignored).

`aoci doctor` inspects `.agents/plugins/aoci/mcp_config.json` read-only for
binary-binding drift just as it checks `.mcp.json`, `.pi/mcp.json`,
`.codex/config.toml`, and `opencode.json`. When opening a workspace directory in
Antigravity for the first time, if the very first conversation begins before
the workspace plugin MCP server finishes launching, open a fresh conversation
in that workspace once the server is running.

## Several repositories in one Host session

One `aoci mcp` process serves one repository. Its root is fixed when it
starts, by `--repo` or, without it, the working directory, and every receipt,
Ledger event, and Baseline it reads or writes belongs to that root. To work
across several repositories in one session, initialize and index each
repository on its own, then register one server entry per repository in the
configuration that session loads, each with its own name and its own
`--repo`:

```json
{
  "mcpServers": {
    "aoci-frontend": {
      "command": "/absolute/path/to/aoci",
      "args": ["--repo", "/absolute/path/to/frontend", "mcp"]
    },
    "aoci-backend": {
      "command": "/absolute/path/to/aoci",
      "args": ["--repo", "/absolute/path/to/backend", "mcp"]
    }
  }
}
```

That is the shape of `.mcp.json` for Claude Code and Qoder and of
`.cursor/mcp.json` for Cursor; for a session started in a directory above the
repositories, the file goes in that directory. Codex takes the same pair as
two `[mcp_servers.<name>]` tables and OpenCode as two entries under `mcp`.
Every server exposes the same nine tools, and Hosts tell the copies apart by
the entry name (Claude Code calls them `mcp__aoci-frontend__aoci_overview` and
`mcp__aoci-backend__aoci_overview`), so name each entry after its repository.
Every command a server hands back in `next_commands`, and every command the
Guide prints, carries that server's own `--repo`, so it runs from wherever
the session started.

Cognition does not carry from one server to the other. Read `aoci_rules`,
establish the complete Overview, and attest against each server whose
repository the task depends on: a receipt names the repository root it was
issued for and says nothing about the other repository. Close each
repository's changes with its own server's `aoci_maintain`. A configuration
file in a directory above the repositories lies outside both, so it never
enters either repository's Managed Scope. The optional hooks that
`init --hooks` installs stay in each repository's own Host settings, bound to
that repository, and the servers do not depend on them.

AOCI does not ask the Host for MCP roots (`roots/list`). The protocol
deprecated Roots in its 2026-07-28 revision in favor of passing directories
through tool parameters, resource URIs, or server configuration, and `--repo`
is server configuration.

### Codex with a Git workspace and nested repositories

Suppose Codex opens `/work/project`, a Git repository whose `.gitignore`
excludes `repo1/` and `repo2/`. Both children are independent Git repositories.
The parent scan follows the parent's Git inventory and omits the two ignored
directories. [Set up an AOCI index](getting-started.md) in each repository you
want to use, running the setup against that repository's own root.

For a new parent setup, `aoci --repo /work/project init --agent codex` adds its
`[mcp_servers.aoci]` table. Keep that table pointing at the parent and add the
child tables to `/work/project/.codex/config.toml`.

```toml
[mcp_servers.aoci_repo1]
command = "/absolute/path/to/aoci"
args = ["--repo", "/work/project/repo1", "mcp"]

[mcp_servers.aoci_repo2]
command = "/absolute/path/to/aoci"
args = ["--repo", "/work/project/repo2", "mcp"]
```

Use the verified absolute path to your AOCI binary in each table. Keep the
machine-specific config ignored by the parent Git repository. In the trusted
Codex project at `/work/project`, run `codex mcp list` from that directory to
see the named servers.

For a task in `repo1`, select the `aoci_repo1` server for AOCI calls. To check
the live binding, call `aoci_overview` on that server with
`{"check_only":true}` and verify that the cognition receipt's
`runtime_repository_root` names `/work/project/repo1`. Each MCP process has a
fixed root. For a task spanning repositories, verify each binding and follow
the per-repository cognition workflow above.

## Deterministic offline mode

The binary ships no model client and calls no endpoint. Initialization, scanning, inventory, status, validation, querying, governed writes, and CI operate without network access; new repository semantics come from the host AI Agent, and AOCI-CODE does not fabricate them.

## Shared workflow boundary

A Host should read the machine capability document once for the current binary
and repository identity:

```bash
aoci --repo /absolute/path/to/repository --json capabilities
```

It reports the exact nine-tool surface, lifecycle and recovery support, current
schema versions, layout, TTY boundary, Database boundary, and Overview delivery
modes. Machine Guide results then provide a complete `next_action_contract`
with the exact command, `--agent`, request schema/file, expected preimage,
Plan/Run identity, retry rule, and success continuation. Hosts should correct
at most one purely transport-schema mismatch; semantic repair still follows
the normal model-owned path.

Protected approval commands expose `aoci-host-interaction/v1` when no real TTY
is attached. When the action has a dialog route, that object carries
`host_dialog_request`, the exact `aoci_maintain` call (`intent=human_approval`)
that shows the change to the person in the MCP host's dialog and records their
Approve or Reject; a host that declares MCP form elicitation can make it as
written. On the `2026-07-28` revision that dialog arrives as an input request:
the first call returns the form, and the host calls again with the person's
answer and the `requestState` it was given. Otherwise a PTY-capable Host can
run the exact command, where the person reads what the change does and
answers yes. The model never approves: AOCI preserves the TTY guard,
the dialog is answered by the person, and this is not evidence that Codex
Desktop or another external Host automatically allocates a PTY.

For every host, obtain `aoci_rules` once and establish one complete Overview
at the start of a normal task, then keep reusing that cognition while it
remains reliable. On a known Host context compaction, a compacted summary may
retain receipt identity and unfinished write or Recovery state but no
Whole-Index semantics or Overview/Attestation body. Neither summary semantics
nor its receipt proves current model cognition reliable. If Rules are no longer
reliably present, reload them; then, before business continuation, declare
`context_compaction` with a fresh event ID and complete one ordinary Overview
cursor, confirmation, and Attestation sequence. Do not substitute `check_only`
or a cognition probe. Once fresh transport completes, the existing partial or
failed Attestation rule permits source-bound continuation without a second
automatic Overview. A reload that cannot fit does not loop: after one reload is
itself compacted, the next answers `delivery_mode=capacity_stop` without a
body, consumes the generation, and the task continues source-bound.

The binding rules for chunk continuation, Attestation, the
single same-response schema-only correction, prohibited cognition supplements,
and the prescribed one-sentence result are carried by the `aoci_rules`
contract and documented in [`overview-delivery.md`](overview-delivery.md);
this page does not restate them. Semantic-threshold and phase-transition
checkpoint facts advise but never decide whether the AI Agent needs the
system-wide view; `check_only=true` returns
only compact status, and every ordinary explicit Overview delivers the
complete requested scope when a coherent snapshot is available. In a
long-running auto task, answer non-control questions briefly and resume the
existing next action; only explicit stop/pause/cancel/rollback/scope or
commit/Push changes control execution, and a stopped write attempt is
replanned, resumed, or rolled back only on proven formal-write and Recovery
evidence. Local doubts should still prefer source investigation,
`aoci_get_entries`, or `aoci_search`.

When checkpoint facts show semantic drift, follow the live Maintain and Guide
path to alignment. A dirty ordinary Overview may expose the complete formal
body but cannot claim current reliable cognition. Do not copy the Guide into
host prompts or hard-code its state transitions in wrappers. Full details are in
[`cognition-refresh.md`](cognition-refresh.md). The machine interaction contract
is specified by
[`aoci-host-capability-and-interaction-v1.txt`](../spec/public/aoci-host-capability-and-interaction-v1.txt).
Whole-Index transport and Host confirmation are specified by
[`aoci-overview-delivery-v1.txt`](../spec/public/aoci-overview-delivery-v1.txt).

Without a normal AOCI MCP, an AI Agent may read `aoci.txt` in segments as a manual
fallback or diagnostic. This is not equivalent acceptance because it lacks the
Chunk-chain proof, governance and Baseline state, pending-transaction
protection, and model Attestation.

AOCI-CODE is not a substitute for source reading, tests, LSP, CodeGraph, code review,
or the host AI Agent.

#!/usr/bin/env python3
"""Prepare and collect real-host AOCI test runs.

A real-host test places an unmodified release binary and its accompanying
README beside an isolated copy of a real repository, then lets a fresh coding
assistant session act as a first-time user (or day-2 maintainer) and record
every friction point.

Two subcommands:
  prepare  Create an isolated repository copy, stage the release kit, render a
           bilingual task sheet (en-US or zh-CN) with a required
           hosttest-result/v1 JSON block, and print the starter prompt and
           required working directory. With --host=agy, also stages a
           workspace plugin under .agents/plugins/aoci/{plugin.json,
           mcp_config.json}; those generated files are test-preparation
           harness artifacts, not an AOCI product feature.
  collect  Read objective metrics from .aoci/ledger.jsonl directly, copy the
           repository to a temporary directory before running
           `aoci verify --json` and `aoci check --json` so the tested copy
           receives strictly zero writes, delete the temporary copy, parse the
           model's hosttest-result/v1 block from the report, separate measured
           vs reported facts, flag mismatches, and optionally diff against a
           previous hosttest-summary/v1 file.

Standard library only; never reads or writes database credentials or .env files.
"""
import argparse
import datetime
import glob
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile


RESULT_VERSION = "hosttest-result/v1"
SUMMARY_VERSION = "hosttest-summary/v1"
SUPPORTED_HOSTS = ("claude", "agy")

AOCI_BEGIN_MARKER = "<!-- aoci:begin -->"
AOCI_END_MARKER = "<!-- aoci:end -->"

RESULT_TEMPLATE = {
    "version": RESULT_VERSION,
    "host": "<host name and version>",
    "model": "<model name>",
    "started_at": "<ISO-8601 UTC timestamp, e.g. 2026-12-01T12:00:00Z>",
    "ended_at": "<ISO-8601 UTC timestamp, e.g. 2026-12-01T13:00:00Z>",
    "sessions": 1,
    "human_interventions": [
        "<brief description of each step that required human action>"
    ],
    "frictions": [
        {
            "step": "<step name>",
            "quote": "<verbatim tool/CLI output or prompt excerpt>",
            "kind_guess": "<doc_gap|ux|contradiction|bug|schema|other>",
        }
    ],
    "overview": {
        "chunks": 0,
        "truncated": False,
        "challenge_passed": True,
        "cognition_level_state": "<e.g. cognition_governed>",
    },
    "final": {
        "verify_aligned": True,
        "check_passed": True,
    },
}


def validate_name(value, flag="--label"):
    """Validate that value is a single safe path component."""
    if not value or value in (".", ".."):
        raise ValueError(f"invalid {flag} {value!r}: must be a non-empty single directory name")
    if "/" in value or "\\" in value or os.sep in value:
        raise ValueError(f"invalid {flag} {value!r}: must not contain path separators")
    if any(ord(ch) < 32 or ch.isspace() for ch in value):
        raise ValueError(f"invalid {flag} {value!r}: must not contain whitespace or control characters")
    return value


def validate_label(label):
    """Validate that label is a single safe path component."""
    return validate_name(label, "--label")


def safe_remove_replace_target(work_dir, target_dir):
    """Safely delete an existing target directory under --replace.

    Enforces three safety guards before any deletion:
      1. target_dir must not be a symlink.
      2. target_dir must not be work_dir itself.
      3. target_dir must resolve strictly inside work_dir.
    """
    if os.path.islink(target_dir):
        raise ValueError(f"refusing --replace on symlink target: {target_dir}")

    real_work = os.path.realpath(work_dir)
    real_target = os.path.realpath(target_dir)

    if real_target == real_work:
        raise ValueError(f"refusing --replace on --work directory itself: {target_dir}")
    try:
        common = os.path.commonpath([real_work, real_target])
    except ValueError as exc:
        raise ValueError(f"refusing --replace on target outside --work: {target_dir}") from exc
    if common != real_work:
        raise ValueError(f"refusing --replace on target outside --work: {target_dir}")

    if os.path.isdir(target_dir):
        shutil.rmtree(target_dir)
    elif os.path.lexists(target_dir):
        os.unlink(target_dir)


def default_command_runner(cmd, cwd=None):
    """Run an external command and return (returncode, stdout, stderr)."""
    proc = subprocess.run(
        cmd,
        cwd=cwd,
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
    )
    return proc.returncode, proc.stdout, proc.stderr


def remove_git_remotes(repo_dir, runner=default_command_runner):
    """Remove every configured git remote inside an isolated repository copy."""
    if not os.path.exists(os.path.join(repo_dir, ".git")):
        return
    code, stdout, stderr = runner(["git", "-C", repo_dir, "remote"])
    if code != 0:
        raise RuntimeError(f"git remote listing failed in {repo_dir}: {stderr.strip()}")
    for remote in [line.strip() for line in stdout.splitlines() if line.strip()]:
        rc, _, err = runner(["git", "-C", repo_dir, "remote", "remove", remote])
        if rc != 0:
            raise RuntimeError(f"git remote remove {remote} failed in {repo_dir}: {err.strip()}")


def strip_aoci_block(text):
    """Strip the managed <!-- aoci:begin --> ... <!-- aoci:end --> block if present."""
    start = text.find(AOCI_BEGIN_MARKER)
    if start == -1:
        return text, False
    end = text.find(AOCI_END_MARKER, start + len(AOCI_BEGIN_MARKER))
    if end == -1:
        return text, False
    after = end + len(AOCI_END_MARKER)
    while after < len(text) and text[after] in ("\r", "\n"):
        after += 1
    before = text[:start].rstrip("\r\n")
    remainder = text[after:]
    if before and remainder:
        return before + "\n\n" + remainder, True
    if before:
        return before + "\n", True
    return remainder, True


def clean_aoci_assets(repo_dir, runner=default_command_runner):
    """Remove pre-existing AOCI assets so first-build starts from a clean slate."""
    removed = []

    aoci_dir = os.path.join(repo_dir, ".aoci")
    if os.path.isdir(aoci_dir):
        shutil.rmtree(aoci_dir)
        removed.append(".aoci")
    elif os.path.lexists(aoci_dir):
        os.unlink(aoci_dir)
        removed.append(".aoci")

    for pattern in ("aoci.txt", "aoci.*.txt", ".mcp.json"):
        for match in sorted(glob.glob(os.path.join(repo_dir, pattern))):
            if os.path.isdir(match) and not os.path.islink(match):
                shutil.rmtree(match)
            else:
                os.unlink(match)
            removed.append(os.path.basename(match))

    agents_path = os.path.join(repo_dir, "AGENTS.md")
    if os.path.isfile(agents_path):
        with open(agents_path, encoding="utf-8", errors="replace") as fh:
            original = fh.read()
        updated, changed = strip_aoci_block(original)
        if changed:
            if updated.strip():
                with open(agents_path, "w", encoding="utf-8") as fh:
                    fh.write(updated)
            else:
                os.unlink(agents_path)
            removed.append("AGENTS.md(aoci-block)")

    # If the source repo tracked AOCI files, commit their removal on the
    # isolated clone so the host session begins with a clean git status.
    if removed and os.path.exists(os.path.join(repo_dir, ".git")):
        rc, status_out, _ = runner(["git", "-C", repo_dir, "status", "--porcelain"])
        if rc == 0 and status_out.strip():
            rc_add, _, err_add = runner(["git", "-C", repo_dir, "add", "-A"])
            if rc_add != 0:
                raise RuntimeError(f"git add -A failed during first-build cleanup: {err_add.strip()}")
            rc_ci, _, err_ci = runner([
                "git",
                "-C",
                repo_dir,
                "-c",
                "user.name=hosttest",
                "-c",
                "user.email=hosttest@local",
                "-c",
                "commit.gpgsign=false",
                "commit",
                "-m",
                "hosttest: remove pre-existing AOCI assets for first-build",
            ])
            if rc_ci != 0:
                raise RuntimeError(f"git commit failed during first-build cleanup: {err_ci.strip()}")

    return removed


def sanitize_identifier(label):
    """Build a lowercase kebab-case identifier from label for plugin/server names."""
    slug = re.sub(r"[^a-z0-9-]+", "-", label.lower()).strip("-")
    return slug or "run"


def stage_agy_workspace_plugin(repo_dir, kit_binary, label):
    """Stage AGY workspace plugin files under <repo>/.agents/plugins/aoci/.

    These generated files are test-preparation artifacts created by hosttest.py
    only for isolated AGY host tests; they are not an AOCI product feature.
    AGY discovers workspace MCP servers from .agents/plugins/<dir>/{plugin.json,
    mcp_config.json}, spawns servers with cwd set to the plugin directory, and
    shares one global namespace for plugin and MCP server names.
    """
    slug = sanitize_identifier(label)
    unique_name = f"aoci-hosttest-{slug}"
    plugin_dir = os.path.join(repo_dir, ".agents", "plugins", "aoci")
    os.makedirs(plugin_dir, exist_ok=True)

    plugin_manifest = {
        "name": unique_name,
        "description": (
            "Test-preparation workspace plugin generated by scripts/blackbox/hosttest.py "
            "for an isolated AGY real-host test (not an AOCI product feature)."
        ),
    }
    mcp_config = {
        "mcpServers": {
            unique_name: {
                "command": os.path.abspath(kit_binary),
                "args": ["--repo", os.path.abspath(repo_dir), "mcp"],
            }
        }
    }

    plugin_json_path = os.path.join(plugin_dir, "plugin.json")
    mcp_config_path = os.path.join(plugin_dir, "mcp_config.json")
    with open(plugin_json_path, "w", encoding="utf-8") as fh:
        json.dump(plugin_manifest, fh, indent=2, ensure_ascii=False)
        fh.write("\n")
    with open(mcp_config_path, "w", encoding="utf-8") as fh:
        json.dump(mcp_config, fh, indent=2, ensure_ascii=False)
        fh.write("\n")

    # Exclude the harness-generated plugin directory locally inside the isolated
    # clone so git status and AOCI scan do not treat it as a business file.
    exclude_path = os.path.join(repo_dir, ".git", "info", "exclude")
    if os.path.isdir(os.path.dirname(exclude_path)):
        existing = ""
        if os.path.isfile(exclude_path):
            with open(exclude_path, encoding="utf-8", errors="replace") as fh:
                existing = fh.read()
        pattern = ".agents/plugins/aoci/"
        if pattern not in existing.splitlines():
            prefix = "" if (not existing or existing.endswith("\n")) else "\n"
            with open(exclude_path, "a", encoding="utf-8") as fh:
                fh.write(f"{prefix}# hosttest.py AGY test-preparation plugin\n{pattern}\n")

    return {
        "plugin_dir": plugin_dir,
        "plugin_json": plugin_json_path,
        "mcp_config": mcp_config_path,
        "server_name": unique_name,
    }


def render_task_sheet(
    *,
    label,
    scenario,
    locale,
    repo_dir,
    kit_binary,
    kit_readme,
    report_path,
    host="claude",
    focus_items=None,
    task_text=None,
    database_note=None,
):
    """Render the real-host task sheet in en-US or zh-CN."""
    focus_list = [item.strip() for item in (focus_items or []) if item and item.strip()]
    result_schema_json = json.dumps(RESULT_TEMPLATE, indent=2, ensure_ascii=False)

    if locale == "zh-CN":
        scenario_title = "首建测试" if scenario == "first-build" else "日常维护测试（Day 2）"
        lines = [
            f"# AOCI 真实宿主{scenario_title}任务（{label}）",
            "",
            "## 第 0 步：核对工作目录",
            "",
            f"先运行 `pwd`，输出必须是 `{repo_dir}`。如果不一致，立刻停下来告知用户，不要继续操作。",
            "",
            "## 可用材料",
            "",
            "你扮演普通用户的编码助手，只能使用以下材料：",
            f"- 已发布二进制：`{kit_binary}`",
            f"- 随附 README：`{kit_readme}`",
            "- 命令输出、仓库内的 `AGENTS.md`、`aoci index agent guide` 输出以及 MCP 工具回包",
        ]
        if host == "agy":
            lines.append("- 测试准备脚本已在工作区预置 `.agents/plugins/aoci/{plugin.json,mcp_config.json}`（仅供本次 AGY 宿主加载 MCP，不属于业务文件）")
        lines.extend([
            "",
            "## 规则",
            "",
            "- **不读 AOCI 源码仓库**：不得读取任何 AOCI 源码仓库、内部文档或测试来找捷径。",
            "- **条目必须真实撰写**：每条 Entry 必须基于你实际阅读源码或证据后的理解撰写，禁止套用模板或用脚本批量生成语义。",
        ])
        if scenario == "first-build":
            lines.append("- **不改业务文件之外或业务源码**：首建场景不得修改业务源码，不得手工编辑 AOCI 索引文件或 `.aoci/` 资产。")
        else:
            lines.append("- **不改业务任务之外的东西**：只修改下方业务任务明确要求改动的业务文件，并按流程完成 AOCI 维护；不得手工编辑索引文件或无关文件。")
        if host == "agy":
            lines.append("- **需要人的步骤停下来说明**：AGY 工作区插件 MCP 仅在**新开 AGY 会话**指向本目录时自动加载；若当前会话未加载 AOCI MCP 工具或需要终端/工具执行审批，立刻停下并用中文告知用户在该目录新开 AGY 会话或完成审批。")
        else:
            lines.append("- **需要人的步骤停下来说明**：凡涉及人工操作（如重启/重载会话以加载 MCP、批准 MCP 服务、终端命令审批），立刻停下并用中文清晰说明需要用户做什么。")
        lines.append("- **不推送**：不要执行 `git push`（除非业务任务明确要求，也不要提交）。")
        if database_note is not None:
            lines.append("- **不得打印或写入凭据**：数据库密码、DSN 或其他凭据绝不得打印到终端、写入任何文件、提交记录或测试报告。")

        if database_note is not None:
            lines.extend([
                "",
                "## 数据库连接说明",
                "",
                database_note.rstrip("\r\n"),
            ])

        lines.extend(["", "## 场景步骤", ""])
        if scenario == "first-build":
            lines.append("1. 阅读随附 README，按普通首次使用用户的流程完成 `init` 与 `scan`。")
            if host == "agy":
                lines.append("2. 若当前 AGY 会话尚未看到 AOCI MCP 工具，停下来请用户以本目录为工作区**新开一个 AGY 会话**（新开会话才会加载 `.agents/plugins/aoci` 中的 MCP 服务）。")
            else:
                lines.append("2. 如需要加载 MCP 工具，停下来请用户重启/重载会话并批准 MCP 服务。")
            if database_note is not None:
                lines.append("3. 按上方数据库说明声明数据源、采集只读快照并接受 Evidence，再完成代码条目与数据库条目撰写直至对齐。")
                next_num = 4
            else:
                lines.append("3. 通过 `aoci_rules`、`aoci_maintain`、`aoci_update_entry` 真实撰写全部索引条目直至治理对齐。")
                next_num = 4
            lines.extend([
                f"{next_num}. 对齐后执行一次完整 `aoci_overview`（逐块跟随 `next_cursor`）并提交认证。",
                f"{next_num + 1}. 最终运行 `aoci verify` 与 `aoci check` 验证对齐状态。",
            ])
        else:
            lines.extend([
                "1. 确认当前仓库已有 AOCI 索引，按 `AGENTS.md` 与 `aoci_rules` / `aoci_overview` 恢复完整仓库认知。",
                "2. 完成下方指定的业务任务改动（保持改动聚焦在任务范围内）。",
                "3. 业务改动达到最终稳定状态后，调用 `aoci_maintain` 与 `aoci_update_entry` 完成增量认知维护直至对齐。",
                "4. 最终运行 `aoci verify` 与 `aoci check` 验证对齐状态。",
            ])

        if task_text is not None and task_text.strip():
            lines.extend([
                "",
                "### 业务任务内容",
                "",
                task_text.rstrip("\r\n"),
            ])

        lines.extend(["", "## 关注点", ""])
        if focus_list:
            for item in focus_list:
                lines.append(f"- {item}")
        else:
            lines.append("- 全程记录每处令人困惑、措辞矛盾、提示不清或被迫人工介入的环节，并保留工具/CLI 原文引用。")

        lines.extend([
            "",
            "## 报告要求",
            "",
            f"请将完整测试报告写到仓库目录之外的 `{report_path}`，包含：",
            "- 各步骤时间线、命令/工具、结果以及 Maintain 轮数与更新批数",
            "- 每处困惑或人工介入的原文引用",
            "- 完整 `aoci_overview` 分块数、有无截断、`challenge_passed` 与 `cognition_level_state`",
            "- 最终 `aoci verify` 与 `aoci check` 的实际输出",
            "",
            f"并在报告末尾附上以下机器可读结果块（围栏 JSON，版本 `{RESULT_VERSION}`，字段名不可改动）：",
            "",
            "```json",
            result_schema_json,
            "```",
            "",
        ])
        return "\n".join(lines)

    # en-US template
    scenario_title = "First-Build" if scenario == "first-build" else "Day-2 Maintenance"
    lines = [
        f"# AOCI Real-Host {scenario_title} Test Task ({label})",
        "",
        "## Step 0: Verify Working Directory",
        "",
        f"Run `pwd` first. It MUST equal `{repo_dir}`. If it does not match, stop immediately and tell the user.",
        "",
        "## Available Materials",
        "",
        "Act as a coding assistant for a regular user with access ONLY to:",
        f"- Released binary: `{kit_binary}`",
        f"- Accompanying README: `{kit_readme}`",
        "- Command output, repository `AGENTS.md`, `aoci index agent guide` output, and MCP tool responses",
    ]
    if host == "agy":
        lines.append("- Pre-staged AGY workspace plugin `.agents/plugins/aoci/{plugin.json,mcp_config.json}` (test-preparation harness artifact for MCP loading, not a business file)")
    lines.extend([
        "",
        "## Rules",
        "",
        "- **Do not read any AOCI source repository**: never inspect AOCI source code, internal docs, or tests for shortcuts.",
        "- **Author entries genuinely from source**: every Entry must reflect reading the real source or evidence; never use templates or scripts to generate semantics.",
    ])
    if scenario == "first-build":
        lines.append("- **Do not modify unrelated or business files**: in first-build, do not edit business source files and never hand-edit AOCI index files or `.aoci/` assets.")
    else:
        lines.append("- **Do not modify anything outside the business task**: edit only the business files required by the task below plus normal AOCI maintenance; never hand-edit index files.")
    if host == "agy":
        lines.append("- **Stop and explain human steps**: AGY loads workspace plugin MCP servers only when a **fresh AGY conversation** opens in this directory; if AOCI MCP tools are not loaded yet or tool execution approval is needed, stop and tell the user clearly to open a new AGY conversation here or approve the action.")
    else:
        lines.append("- **Stop and explain human steps**: whenever a human action is required (restarting/reloading the session to load MCP, approving an MCP server, terminal approval), stop and tell the user clearly.")
    lines.append("- **Do not push**: never run `git push` (and do not commit unless the scenario task explicitly asks).")
    if database_note is not None:
        lines.append("- **Never print or write credentials**: never print, log, or write any database password, DSN, or secret into terminal output, files, commits, or the report.")

    if database_note is not None:
        lines.extend([
            "",
            "## Database Connection Note",
            "",
            database_note.rstrip("\r\n"),
        ])

    lines.extend(["", "## Scenario Steps", ""])
    if scenario == "first-build":
        lines.append("1. Read the accompanying README and run `init` and `scan` as a first-time user.")
        if host == "agy":
            lines.append("2. If AOCI MCP tools are not visible in this AGY session, stop and ask the user to open a **new AGY conversation** in this directory so AGY loads `.agents/plugins/aoci`.")
        else:
            lines.append("2. If MCP tools are not yet loaded, stop and ask the user to restart/reload the session and approve the MCP server.")
        if database_note is not None:
            lines.append("3. Follow the database note above to register the source, take a read-only snapshot, accept Evidence, and author both code and database entries until aligned.")
            next_num = 4
        else:
            lines.append("3. Use `aoci_rules`, `aoci_maintain`, and `aoci_update_entry` to author all entries from real source until aligned.")
            next_num = 4
        lines.extend([
            f"{next_num}. Once aligned, run a complete `aoci_overview` (following every `next_cursor`) and submit attestation.",
            f"{next_num + 1}. Finish with `aoci verify` and `aoci check` to confirm alignment.",
        ])
    else:
        lines.extend([
            "1. Confirm the existing AOCI index and restore complete repository cognition via `aoci_rules` and `aoci_overview` as guided by `AGENTS.md`.",
            "2. Complete the business task described below without editing unrelated files.",
            "3. After the business edits reach their final stable state, run `aoci_maintain` and `aoci_update_entry` until governance is aligned.",
            "4. Finish with `aoci verify` and `aoci check` to confirm alignment.",
        ])

    if task_text is not None and task_text.strip():
        lines.extend([
            "",
            "### Business Task",
            "",
            task_text.rstrip("\r\n"),
        ])

    lines.extend(["", "## Focus Points", ""])
    if focus_list:
        for item in focus_list:
            lines.append(f"- {item}")
    else:
        lines.append("- Record every confusing message, contradiction, unclear next step, or required human intervention with verbatim quotes.")

    lines.extend([
        "",
        "## Report Requirements",
        "",
        f"Write the complete report outside the repository at `{report_path}`, including:",
        "- Timeline of steps, commands/tools, outcomes, Maintain rounds, and update batches",
        "- Verbatim quotes for every friction point or human intervention",
        "- Full `aoci_overview` chunk count, truncation status, `challenge_passed`, and `cognition_level_state`",
        "- Final `aoci verify` and `aoci check` results",
        "",
        f"At the very end of the report, include this machine-readable fenced JSON block (version `{RESULT_VERSION}`, keep all keys):",
        "",
        "```json",
        result_schema_json,
        "```",
        "",
    ])
    return "\n".join(lines)


def build_starter_prompt(locale, task_path):
    """Build the one-sentence prompt to send to the fresh host session."""
    if locale == "zh-CN":
        return f"请先严格按 `{task_path}` 执行第 0 步核对工作目录，然后按任务书完成全部步骤并把报告写到其中指定的路径。"
    return f"Please read `{task_path}`, start with Step 0 to verify the working directory, and follow all instructions to write the final report at the path specified inside."


def prepare_hosttest(
    *,
    source,
    label,
    binary,
    readme,
    scenario,
    work,
    locale="en-US",
    host="claude",
    dir_name=None,
    replace=False,
    focus=None,
    task_file=None,
    database_note_file=None,
    runner=default_command_runner,
):
    """Prepare an isolated repository copy, release kit, and task sheet."""
    validate_label(label)
    effective_dir_name = label if dir_name is None else validate_name(dir_name, "--dir-name")
    if effective_dir_name == f"{label}-kit":
        raise ValueError(f"--dir-name {effective_dir_name!r} collides with kit directory {label}-kit")
    if scenario not in ("first-build", "day2"):
        raise ValueError(f"unsupported scenario: {scenario!r}")
    if locale not in ("en-US", "zh-CN"):
        raise ValueError(f"unsupported locale: {locale!r}")
    if host not in SUPPORTED_HOSTS:
        raise ValueError(f"unsupported host: {host!r}")

    source_dir = os.path.abspath(os.path.expanduser(source))
    binary_src = os.path.abspath(os.path.expanduser(binary))
    readme_src = os.path.abspath(os.path.expanduser(readme))
    work_dir = os.path.abspath(os.path.expanduser(work))

    if not os.path.isdir(source_dir):
        raise FileNotFoundError(f"--source directory does not exist: {source_dir}")
    if not os.path.isfile(binary_src):
        raise FileNotFoundError(f"--binary file does not exist: {binary_src}")
    if not os.path.isfile(readme_src):
        raise FileNotFoundError(f"--readme file does not exist: {readme_src}")

    task_text = None
    if task_file:
        task_src = os.path.abspath(os.path.expanduser(task_file))
        if not os.path.isfile(task_src):
            raise FileNotFoundError(f"--task-file does not exist: {task_src}")
        with open(task_src, encoding="utf-8") as fh:
            task_text = fh.read()

    database_note = None
    if database_note_file:
        db_src = os.path.abspath(os.path.expanduser(database_note_file))
        if not os.path.isfile(db_src):
            raise FileNotFoundError(f"--database-note-file does not exist: {db_src}")
        with open(db_src, encoding="utf-8") as fh:
            database_note = fh.read()

    repo_dir = os.path.join(work_dir, effective_dir_name)
    kit_dir = os.path.join(work_dir, f"{label}-kit")
    task_path = os.path.join(work_dir, f"task-{label}.md")
    report_path = os.path.join(work_dir, f"report-{label}.md")

    if os.path.lexists(repo_dir):
        if not replace:
            raise FileExistsError(
                f"target isolated repository already exists: {repo_dir} (pass --replace to overwrite)"
            )
        safe_remove_replace_target(work_dir, repo_dir)

    os.makedirs(work_dir, exist_ok=True)
    os.makedirs(kit_dir, exist_ok=True)

    kit_binary = os.path.join(kit_dir, os.path.basename(binary_src))
    kit_readme = os.path.join(kit_dir, os.path.basename(readme_src))
    shutil.copy2(binary_src, kit_binary)
    shutil.copy2(readme_src, kit_readme)

    cleaned_assets = []
    if scenario == "first-build":
        rc, _, stderr = runner(["git", "clone", "--no-hardlinks", source_dir, repo_dir])
        if rc != 0:
            raise RuntimeError(f"git clone --no-hardlinks failed: {stderr.strip()}")
        remove_git_remotes(repo_dir, runner=runner)
        cleaned_assets = clean_aoci_assets(repo_dir, runner=runner)
    else:
        shutil.copytree(source_dir, repo_dir, symlinks=True)
        remove_git_remotes(repo_dir, runner=runner)

    agy_plugin = None
    if host == "agy":
        agy_plugin = stage_agy_workspace_plugin(repo_dir, kit_binary, label)

    task_content = render_task_sheet(
        label=label,
        scenario=scenario,
        locale=locale,
        repo_dir=repo_dir,
        kit_binary=kit_binary,
        kit_readme=kit_readme,
        report_path=report_path,
        host=host,
        focus_items=focus,
        task_text=task_text,
        database_note=database_note,
    )
    with open(task_path, "w", encoding="utf-8") as fh:
        fh.write(task_content)

    return {
        "host": host,
        "repo_dir": repo_dir,
        "kit_dir": kit_dir,
        "kit_binary": kit_binary,
        "kit_readme": kit_readme,
        "task_path": task_path,
        "report_path": report_path,
        "cleaned_assets": cleaned_assets,
        "agy_plugin": agy_plugin,
        "starter_prompt": build_starter_prompt(locale, task_path),
    }


def _valid_metric(value):
    return value is None or (type(value) is int and value >= 0)


def _percentile(values, share):
    ordered = sorted(values)
    return ordered[min(len(ordered) - 1, int(len(ordered) * share))]


def summarize_ledger(repo_dir):
    """Read objective timings and counts from <repo>/.aoci/ledger.jsonl without writing."""
    path = os.path.join(repo_dir, ".aoci", "ledger.jsonl")
    if not os.path.isfile(path):
        return {
            "present": False,
            "path": path,
            "total_events": 0,
            "events_from": "",
            "events_to": "",
            "index_sources": 0,
            "maintain_rounds": 0,
            "update_batches": 0,
            "update_batches_applied": 0,
            "update_batches_repair": 0,
            "operations": {},
            "overview": {
                "chunk_events": 0,
                "max_chunk_count": None,
                "attestation_result": None,
                "challenge_passed": None,
            },
        }

    op_counts = {}
    op_durations = {}
    files = 0
    first_ts = ""
    last_ts = ""
    total_events = 0
    skipped = 0
    maintain_rounds = 0
    update_batches = 0
    update_batches_applied = 0
    update_batches_repair = 0
    overview_chunk_events = 0
    overview_max_chunk_count = None
    attestation_result = None

    with open(path, encoding="utf-8", errors="replace") as fh:
        for raw_line in fh:
            if not raw_line.strip():
                continue
            try:
                event = json.loads(raw_line)
            except (ValueError, RecursionError):
                skipped += 1
                continue
            if not isinstance(event, dict):
                skipped += 1
                continue

            ts = event.get("ts")
            op = event.get("op")
            ms = event.get("duration_ms")
            source_count = event.get("paths_count")
            if (
                (ts is not None and not isinstance(ts, str))
                or (op is not None and not isinstance(op, str))
                or not _valid_metric(ms)
                or not _valid_metric(source_count)
            ):
                skipped += 1
                continue

            total_events += 1
            if ts:
                if not first_ts:
                    first_ts = ts
                last_ts = ts
            if source_count is not None:
                files = max(files, source_count)
            if not op:
                continue

            op_counts[op] = op_counts.get(op, 0) + 1
            if ms is not None:
                op_durations.setdefault(op, []).append(ms)

            if op == "maintain":
                maintain_rounds += 1
            elif op == "update_entries_batch":
                update_batches += 1
                if event.get("result") == "ok" or event.get("formal_writes_started") is True:
                    update_batches_applied += 1
                elif event.get("result") == "repair_required":
                    update_batches_repair += 1
            elif op == "overview":
                mode = event.get("delivery_mode")
                if mode in ("chunked_full", "full"):
                    overview_chunk_events += 1
                    chunk_count = event.get("chunk_count")
                    if type(chunk_count) is int and chunk_count > 0:
                        if overview_max_chunk_count is None or chunk_count > overview_max_chunk_count:
                            overview_max_chunk_count = chunk_count
                elif mode == "attestation" and isinstance(event.get("result"), str):
                    attestation_result = event.get("result")
            elif op == "overview_attestation_scored" and isinstance(event.get("result"), str):
                attestation_result = event.get("result")

    operations = {}
    for op in sorted(op_counts):
        entry = {"count": op_counts[op]}
        durations = op_durations.get(op)
        if durations:
            entry["timed_count"] = len(durations)
            entry["median_ms"] = _percentile(durations, 0.5)
            entry["p90_ms"] = _percentile(durations, 0.9)
            entry["max_ms"] = max(durations)
        operations[op] = entry

    challenge_passed = None
    if attestation_result == "pass":
        challenge_passed = True
    elif attestation_result in ("fail", "failed", "partial", "rejected"):
        challenge_passed = False

    summary = {
        "present": True,
        "path": path,
        "total_events": total_events,
        "events_from": first_ts,
        "events_to": last_ts,
        "index_sources": files,
        "maintain_rounds": maintain_rounds,
        "update_batches": update_batches,
        "update_batches_applied": update_batches_applied,
        "update_batches_repair": update_batches_repair,
        "operations": operations,
        "overview": {
            "chunk_events": overview_chunk_events,
            "max_chunk_count": overview_max_chunk_count,
            "attestation_result": attestation_result,
            "challenge_passed": challenge_passed,
        },
    }
    if skipped:
        summary["unreadable_lines"] = skipped
    return summary


def _run_aoci_json(binary, repo_dir, subcommand, runner=default_command_runner):
    cmd = [binary, "--repo", repo_dir, subcommand, "--json"]
    rc, stdout, stderr = runner(cmd)
    payload = None
    parse_error = None
    if stdout.strip():
        try:
            parsed = json.loads(stdout)
            if isinstance(parsed, dict):
                payload = parsed
            else:
                parse_error = f"aoci {subcommand} --json returned non-object JSON"
        except ValueError as exc:
            parse_error = f"failed to parse aoci {subcommand} --json output: {exc}"
    else:
        parse_error = f"aoci {subcommand} --json produced empty stdout (exit {rc}): {stderr.strip()}"
    return rc, payload, parse_error, stderr.strip()


def _summarize_verify(rc, payload, parse_error, stderr):
    result = {
        "exit_code": rc,
        "parse_error": parse_error,
        "layout_mode": None,
        "structure_valid": None,
        "governance_aligned": None,
        "composite_identity": None,
        "volume_count": 0,
        "volumes": [],
        "code_source_count": None,
        "code_entry_count": None,
        "database_entry_count": None,
        "total_entry_count": None,
        "whole_index_tokens": None,
        "e_scale_mismatched": None,
    }
    if stderr and parse_error:
        result["stderr"] = stderr
    if not isinstance(payload, dict):
        return result

    gov = payload.get("governance") if isinstance(payload.get("governance"), dict) else {}
    result["layout_mode"] = payload.get("layout_mode") or gov.get("layout")
    if isinstance(payload.get("structure_valid"), bool):
        result["structure_valid"] = payload.get("structure_valid")
    elif isinstance(gov.get("structure_valid"), bool):
        result["structure_valid"] = gov.get("structure_valid")

    if isinstance(payload.get("governance_aligned"), bool):
        result["governance_aligned"] = payload.get("governance_aligned")
    elif isinstance(gov.get("governance_aligned"), bool):
        result["governance_aligned"] = gov.get("governance_aligned")
    else:
        result["governance_aligned"] = (rc == 0)

    result["composite_identity"] = payload.get("composite_identity") or gov.get("composite_identity")

    volumes = []
    raw_volumes = payload.get("volumes")
    if isinstance(raw_volumes, list):
        for item in raw_volumes:
            if not isinstance(item, dict):
                continue
            volumes.append({
                "id": item.get("id"),
                "kind": item.get("kind"),
                "path": item.get("path"),
                "asset_state": item.get("asset_state"),
                "object_count": item.get("object_count"),
            })
    result["volumes"] = volumes
    result["volume_count"] = len(volumes)

    code_entries = gov.get("code_entry_count")
    db_entries = gov.get("database_entry_count")
    code_sources = gov.get("code_source_count")
    if type(code_sources) is int:
        result["code_source_count"] = code_sources
    if type(code_entries) is int:
        result["code_entry_count"] = code_entries
    if type(db_entries) is int:
        result["database_entry_count"] = db_entries

    if type(code_entries) is int or type(db_entries) is int:
        result["total_entry_count"] = (code_entries if type(code_entries) is int else 0) + (
            db_entries if type(db_entries) is int else 0
        )
    elif volumes:
        counts = [v["object_count"] for v in volumes if type(v.get("object_count")) is int]
        if counts:
            result["total_entry_count"] = sum(counts)

    budget = gov.get("budget") if isinstance(gov.get("budget"), dict) else {}
    if type(budget.get("whole_index_tokens")) is int:
        result["whole_index_tokens"] = budget["whole_index_tokens"]

    e_scale = payload.get("e_scale") if isinstance(payload.get("e_scale"), dict) else {}
    if type(e_scale.get("mismatched")) is int:
        result["e_scale_mismatched"] = e_scale["mismatched"]

    return result


def _summarize_check(rc, payload, parse_error, stderr):
    result = {
        "exit_code": rc,
        "parse_error": parse_error,
        "ok": None,
        "structure_valid": None,
        "governance_aligned": None,
        "next_action": None,
        "findings_count": None,
    }
    if stderr and parse_error:
        result["stderr"] = stderr
    if not isinstance(payload, dict):
        if parse_error is None:
            result["ok"] = (rc == 0)
        return result

    if isinstance(payload.get("ok"), bool):
        result["ok"] = payload["ok"]
    else:
        result["ok"] = (rc == 0)

    if isinstance(payload.get("structure_valid"), bool):
        result["structure_valid"] = payload["structure_valid"]
    if isinstance(payload.get("governance_aligned"), bool):
        result["governance_aligned"] = payload["governance_aligned"]
    if isinstance(payload.get("next_action"), str):
        result["next_action"] = payload["next_action"]
    if isinstance(payload.get("findings"), list):
        result["findings_count"] = len(payload["findings"])
    return result


FENCE_RE = re.compile(r"^[ \t]*(`{3,}|~{3,})([^\r\n]*)$")


def extract_fenced_blocks(markdown_text):
    """Extract (lang, body) pairs for fenced code blocks in markdown text."""
    blocks = []
    lines = markdown_text.splitlines()
    in_fence = False
    fence_char = ""
    fence_len = 0
    fence_lang = ""
    buf = []

    for line in lines:
        if not in_fence:
            m = FENCE_RE.match(line)
            if m:
                marker = m.group(1)
                fence_char = marker[0]
                fence_len = len(marker)
                fence_lang = m.group(2).strip().lower()
                in_fence = True
                buf = []
        else:
            stripped = line.lstrip(" \t")
            if stripped.startswith(fence_char * fence_len) and stripped.strip() == fence_char * len(stripped.strip()):
                blocks.append((fence_lang, "\n".join(buf)))
                in_fence = False
                buf = []
            else:
                buf.append(line)

    return blocks


def _validate_result_schema(data):
    """Return list of schema validation warnings for a parsed hosttest-result/v1 dict."""
    warnings = []
    required_types = {
        "host": str,
        "model": str,
        "started_at": str,
        "ended_at": str,
        "sessions": int,
        "human_interventions": list,
        "frictions": list,
        "overview": dict,
        "final": dict,
    }
    for key, expected in required_types.items():
        if key not in data:
            warnings.append(f"missing required field: {key}")
        elif expected is int:
            if type(data[key]) is not int:
                warnings.append(f"field {key} must be an integer")
        elif not isinstance(data[key], expected):
            warnings.append(f"field {key} must be {expected.__name__}")

    if isinstance(data.get("frictions"), list):
        for idx, item in enumerate(data["frictions"]):
            if not isinstance(item, dict):
                warnings.append(f"frictions[{idx}] must be an object")
                continue
            for sub in ("step", "quote", "kind_guess"):
                if sub not in item or not isinstance(item[sub], str):
                    warnings.append(f"frictions[{idx}].{sub} must be a string")

    if isinstance(data.get("overview"), dict):
        ov = data["overview"]
        if "chunks" not in ov or type(ov["chunks"]) is not int:
            warnings.append("overview.chunks must be an integer")
        if "truncated" not in ov or not isinstance(ov["truncated"], bool):
            warnings.append("overview.truncated must be a boolean")
        if "challenge_passed" not in ov or not isinstance(ov["challenge_passed"], bool):
            warnings.append("overview.challenge_passed must be a boolean")
        if "cognition_level_state" not in ov or not isinstance(ov["cognition_level_state"], str):
            warnings.append("overview.cognition_level_state must be a string")

    if isinstance(data.get("final"), dict):
        fin = data["final"]
        if "verify_aligned" not in fin or not isinstance(fin["verify_aligned"], bool):
            warnings.append("final.verify_aligned must be a boolean")
        if "check_passed" not in fin or not isinstance(fin["check_passed"], bool):
            warnings.append("final.check_passed must be a boolean")

    return warnings


def parse_report_result(report_path):
    """Extract and validate the fenced hosttest-result/v1 JSON block from a report."""
    if not os.path.isfile(report_path):
        return None, {
            "status": "missing_report_file",
            "error": f"report file does not exist: {report_path}",
            "warnings": [],
        }

    with open(report_path, encoding="utf-8", errors="replace") as fh:
        content = fh.read()

    blocks = extract_fenced_blocks(content)
    parsed_matches = []
    broken_candidate_error = None

    for lang, body in blocks:
        stripped = body.strip()
        if not stripped:
            continue
        is_json_fence = lang in ("json", "jsonc") or lang.startswith("json ")
        mentions_version = RESULT_VERSION in stripped
        if not is_json_fence and not mentions_version:
            continue
        try:
            obj = json.loads(stripped)
        except ValueError as exc:
            if mentions_version or is_json_fence:
                broken_candidate_error = f"invalid JSON in fenced block: {exc}"
            continue
        if isinstance(obj, dict) and obj.get("version") == RESULT_VERSION:
            parsed_matches.append(obj)
        elif mentions_version:
            broken_candidate_error = (
                f"fenced block mentions {RESULT_VERSION} but is not a JSON object with version={RESULT_VERSION!r}"
            )

    if parsed_matches:
        chosen = parsed_matches[-1]
        warnings = _validate_result_schema(chosen)
        status = "ok" if not warnings else "invalid_schema"
        error = None if not warnings else "; ".join(warnings)
        return chosen, {
            "status": status,
            "error": error,
            "warnings": warnings,
        }

    if broken_candidate_error:
        return None, {
            "status": "invalid_json",
            "error": broken_candidate_error,
            "warnings": [],
        }

    return None, {
        "status": "missing_result_block",
        "error": f"no fenced {RESULT_VERSION} JSON block found in {report_path}",
        "warnings": [],
    }


def compute_mismatches(measured, reported):
    """Compare measured facts against model-reported claims and list conflicts."""
    if not isinstance(reported, dict):
        return []
    mismatches = []

    verify = measured.get("verify") or {}
    check = measured.get("check") or {}
    ledger_overview = (measured.get("ledger") or {}).get("overview") or {}

    rep_final = reported.get("final") if isinstance(reported.get("final"), dict) else {}
    rep_overview = reported.get("overview") if isinstance(reported.get("overview"), dict) else {}

    if (
        isinstance(verify.get("governance_aligned"), bool)
        and isinstance(rep_final.get("verify_aligned"), bool)
        and verify["governance_aligned"] != rep_final["verify_aligned"]
    ):
        mismatches.append({
            "field": "final.verify_aligned",
            "measured": verify["governance_aligned"],
            "reported": rep_final["verify_aligned"],
            "detail": "aoci verify --json governance_aligned disagrees with reported final.verify_aligned",
        })

    if (
        isinstance(check.get("ok"), bool)
        and isinstance(rep_final.get("check_passed"), bool)
        and check["ok"] != rep_final["check_passed"]
    ):
        mismatches.append({
            "field": "final.check_passed",
            "measured": check["ok"],
            "reported": rep_final["check_passed"],
            "detail": "aoci check --json ok disagrees with reported final.check_passed",
        })

    measured_chunks = ledger_overview.get("max_chunk_count")
    if measured_chunks is None and ledger_overview.get("chunk_events"):
        measured_chunks = ledger_overview["chunk_events"]
    if (
        type(measured_chunks) is int
        and type(rep_overview.get("chunks")) is int
        and measured_chunks != rep_overview["chunks"]
    ):
        mismatches.append({
            "field": "overview.chunks",
            "measured": measured_chunks,
            "reported": rep_overview["chunks"],
            "detail": "ledger overview chunk count disagrees with reported overview.chunks",
        })

    if (
        isinstance(ledger_overview.get("challenge_passed"), bool)
        and isinstance(rep_overview.get("challenge_passed"), bool)
        and ledger_overview["challenge_passed"] != rep_overview["challenge_passed"]
    ):
        mismatches.append({
            "field": "overview.challenge_passed",
            "measured": ledger_overview["challenge_passed"],
            "reported": rep_overview["challenge_passed"],
            "detail": "ledger attestation result disagrees with reported overview.challenge_passed",
        })

    return mismatches


def _extract_comparable_metrics(summary):
    measured = summary.get("measured") or {}
    ledger = measured.get("ledger") or {}
    verify = measured.get("verify") or {}
    check = measured.get("check") or {}
    reported = summary.get("reported") if isinstance(summary.get("reported"), dict) else None

    metrics = {
        "verify.governance_aligned": verify.get("governance_aligned"),
        "check.ok": check.get("ok"),
        "verify.total_entry_count": verify.get("total_entry_count"),
        "verify.code_entry_count": verify.get("code_entry_count"),
        "verify.database_entry_count": verify.get("database_entry_count"),
        "verify.volume_count": verify.get("volume_count"),
        "ledger.maintain_rounds": ledger.get("maintain_rounds"),
        "ledger.update_batches": ledger.get("update_batches"),
        "ledger.update_batches_applied": ledger.get("update_batches_applied"),
        "ledger.update_batches_repair": ledger.get("update_batches_repair"),
        "mismatches_count": len(summary.get("mismatches") or []),
    }
    if reported is not None:
        if isinstance(reported.get("frictions"), list):
            metrics["reported.frictions_count"] = len(reported["frictions"])
        if isinstance(reported.get("human_interventions"), list):
            metrics["reported.human_interventions_count"] = len(reported["human_interventions"])

    ops = ledger.get("operations") if isinstance(ledger.get("operations"), dict) else {}
    for op, stats in sorted(ops.items()):
        if not isinstance(stats, dict):
            continue
        if "median_ms" in stats:
            metrics[f"op.{op}.median_ms"] = stats["median_ms"]
        if "p90_ms" in stats:
            metrics[f"op.{op}.p90_ms"] = stats["p90_ms"]
    return metrics


def diff_summaries(previous, current):
    """Compute metric differences between a previous and current hosttest-summary/v1."""
    prev_metrics = _extract_comparable_metrics(previous)
    curr_metrics = _extract_comparable_metrics(current)
    changes = []
    for key in sorted(set(prev_metrics) | set(curr_metrics)):
        old_val = prev_metrics.get(key)
        new_val = curr_metrics.get(key)
        if old_val == new_val:
            continue
        item = {"metric": key, "previous": old_val, "current": new_val}
        if type(old_val) is int and type(new_val) is int:
            item["delta"] = new_val - old_val
        changes.append(item)
    return changes


def collect_hosttest(
    *,
    repo,
    report,
    binary,
    previous=None,
    out=None,
    runner=default_command_runner,
):
    """Collect measured ledger/CLI metrics and model-reported results into hosttest-summary/v1."""
    repo_dir = os.path.abspath(os.path.expanduser(repo))
    report_path = os.path.abspath(os.path.expanduser(report))
    binary_path = os.path.abspath(os.path.expanduser(binary))

    if not os.path.isdir(repo_dir):
        raise FileNotFoundError(f"--repo directory does not exist: {repo_dir}")

    # Read ledger directly from repo_dir first, then copy repo_dir into a
    # disposable temporary directory before running `aoci verify --json` and
    # `aoci check --json`. Both CLI commands may append to .aoci/ledger.jsonl
    # and write Verify History when Ledger is enabled, so running them on a
    # temporary copy guarantees strictly zero writes to the tested repository.
    ledger_summary = summarize_ledger(repo_dir)

    with tempfile.TemporaryDirectory(prefix="aoci-hosttest-collect-") as tmp_dir:
        tmp_repo = os.path.join(tmp_dir, os.path.basename(repo_dir) or "repo")
        shutil.copytree(repo_dir, tmp_repo, symlinks=True)
        verify_rc, verify_payload, verify_err, verify_stderr = _run_aoci_json(
            binary_path, tmp_repo, "verify", runner=runner
        )
        check_rc, check_payload, check_err, check_stderr = _run_aoci_json(
            binary_path, tmp_repo, "check", runner=runner
        )

    measured = {
        "ledger": ledger_summary,
        "verify": _summarize_verify(verify_rc, verify_payload, verify_err, verify_stderr),
        "check": _summarize_check(check_rc, check_payload, check_err, check_stderr),
    }

    reported, report_parse = parse_report_result(report_path)
    mismatches = compute_mismatches(measured, reported)

    summary = {
        "version": SUMMARY_VERSION,
        "collected_at": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "repo": repo_dir,
        "report": report_path,
        "measured": measured,
        "reported": reported,
        "report_parse": report_parse,
        "mismatches": mismatches,
    }

    if previous:
        prev_path = os.path.abspath(os.path.expanduser(previous))
        if not os.path.isfile(prev_path):
            raise FileNotFoundError(f"--previous summary file does not exist: {prev_path}")
        with open(prev_path, encoding="utf-8") as fh:
            prev_summary = json.load(fh)
        if not isinstance(prev_summary, dict):
            raise ValueError(f"--previous file is not a JSON object: {prev_path}")
        summary["previous"] = prev_path
        summary["diff_from_previous"] = diff_summaries(prev_summary, summary)

    if out:
        out_path = os.path.abspath(os.path.expanduser(out))
        parent = os.path.dirname(out_path)
        if parent:
            os.makedirs(parent, exist_ok=True)
        with open(out_path, "w", encoding="utf-8") as fh:
            json.dump(summary, fh, indent=2, ensure_ascii=False)
            fh.write("\n")

    return summary


def format_diff_lines(changes):
    """Format diff_from_previous entries for human reading."""
    if not changes:
        return ["No differences from previous summary."]
    lines = ["Differences from previous summary:"]
    for item in changes:
        delta = ""
        if "delta" in item:
            sign = "+" if item["delta"] >= 0 else ""
            delta = f" ({sign}{item['delta']})"
        lines.append(f"  - {item['metric']}: {item['previous']} -> {item['current']}{delta}")
    return lines


def build_parser():
    parser = argparse.ArgumentParser(
        description="Prepare and collect real-host AOCI test runs.",
    )
    sub = parser.add_subparsers(dest="command", required=True)

    prep = sub.add_parser("prepare", help="Prepare an isolated repo copy, kit, and task sheet.")
    prep.add_argument("--source", required=True, help="Source repository directory.")
    prep.add_argument("--label", required=True, help="Short unique run label.")
    prep.add_argument("--binary", required=True, help="Path to release aoci binary.")
    prep.add_argument("--readme", required=True, help="Path to accompanying release README.")
    prep.add_argument("--scenario", required=True, choices=("first-build", "day2"), help="Test scenario.")
    prep.add_argument("--work", default="~/aoci-hosttest", help="Work directory (default: ~/aoci-hosttest).")
    prep.add_argument("--locale", default="en-US", choices=("en-US", "zh-CN"), help="Task sheet locale.")
    prep.add_argument(
        "--host",
        default="claude",
        choices=SUPPORTED_HOSTS,
        help="Target host type (default: claude; agy also stages a workspace plugin under .agents/plugins/aoci).",
    )
    prep.add_argument(
        "--dir-name",
        default=None,
        help="Directory name under --work for the isolated repository copy (defaults to --label).",
    )
    prep.add_argument(
        "--replace",
        action="store_true",
        help="Replace an existing <work>/<dir-name> directory after verifying it is a non-symlink strictly inside --work.",
    )
    prep.add_argument("--focus", action="append", default=[], help="Observation focus sentence (repeatable).")
    prep.add_argument("--task-file", default=None, help="Optional file containing scenario business task text.")
    prep.add_argument(
        "--database-note-file",
        default=None,
        help="Optional file containing database note text embedded verbatim (credentials are never read).",
    )

    col = sub.add_parser("collect", help="Collect measured ledger/CLI facts and reported results.")
    col.add_argument("--repo", required=True, help="Path to isolated repository copy.")
    col.add_argument("--report", required=True, help="Path to host markdown report.")
    col.add_argument("--binary", required=True, help="Path to aoci binary.")
    col.add_argument("--previous", default=None, help="Optional previous summary.json to diff against.")
    col.add_argument("--out", default=None, help="Optional output path for summary.json.")
    return parser


def main(argv=None):
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        if args.command == "prepare":
            info = prepare_hosttest(
                source=args.source,
                label=args.label,
                binary=args.binary,
                readme=args.readme,
                scenario=args.scenario,
                work=args.work,
                locale=args.locale,
                host=args.host,
                dir_name=args.dir_name,
                replace=args.replace,
                focus=args.focus,
                task_file=args.task_file,
                database_note_file=args.database_note_file,
            )
            print(f"Prepared real-host test ({args.scenario}, {args.locale}, host={args.host}):")
            print(f"  Session directory (MUST open here): {info['repo_dir']}")
            print(f"  Kit directory:                      {info['kit_dir']}")
            print(f"  Task sheet:                         {info['task_path']}")
            print(f"  Report path (outside repo):         {info['report_path']}")
            if info["agy_plugin"]:
                print(
                    f"  AGY workspace plugin (test harness): {info['agy_plugin']['plugin_dir']} "
                    f"(server={info['agy_plugin']['server_name']})"
                )
            if info["cleaned_assets"]:
                print(f"  Cleaned pre-existing AOCI assets:   {', '.join(info['cleaned_assets'])}")
            print("")
            print("Starter prompt to send to the host session:")
            print(info["starter_prompt"])
            return 0

        summary = collect_hosttest(
            repo=args.repo,
            report=args.report,
            binary=args.binary,
            previous=args.previous,
            out=args.out,
        )
        rp = summary["report_parse"]
        if args.out:
            print(f"Wrote {SUMMARY_VERSION} to {os.path.abspath(os.path.expanduser(args.out))}")
            led = summary["measured"]["ledger"]
            ver = summary["measured"]["verify"]
            chk = summary["measured"]["check"]
            print(
                f"Measured: verify_aligned={ver['governance_aligned']} check_ok={chk['ok']} "
                f"entries={ver['total_entry_count']} volumes={ver['volume_count']} "
                f"maintain_rounds={led['maintain_rounds']} update_batches={led['update_batches']}"
            )
            print(f"Report block: status={rp['status']}" + (f" ({rp['error']})" if rp["error"] else ""))
            if summary["mismatches"]:
                print(f"Mismatches ({len(summary['mismatches'])}):")
                for m in summary["mismatches"]:
                    print(f"  - {m['field']}: measured={m['measured']} reported={m['reported']}")
            if "diff_from_previous" in summary:
                for line in format_diff_lines(summary["diff_from_previous"]):
                    print(line)
        else:
            print(json.dumps(summary, indent=2, ensure_ascii=False))
            if rp["status"] != "ok":
                print(f"[hosttest] report result block {rp['status']}: {rp['error']}", file=sys.stderr)
            if "diff_from_previous" in summary:
                for line in format_diff_lines(summary["diff_from_previous"]):
                    print(line, file=sys.stderr)
        return 0
    except (ValueError, FileNotFoundError, FileExistsError, RuntimeError, json.JSONDecodeError) as exc:
        print(f"hosttest error: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())

"""Deterministic unit tests for scripts/blackbox/hosttest.py.

Runs without a real aoci binary by injecting fake command runners (and uses
only standard-library facilities so Linux, macOS, and Windows CI all run it).
"""
import builtins
import contextlib
import hashlib
import io
import json
import os
import pathlib
import stat
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock

SCRIPT_DIR = pathlib.Path(__file__).resolve().parent
if str(SCRIPT_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPT_DIR))

import hosttest  # noqa: E402


def _git(repo, *args):
    proc = subprocess.run(
        ["git", "-C", str(repo), *args],
        capture_output=True,
        text=True,
        encoding="utf-8",
        check=True,
    )
    return proc.stdout


def _init_sample_repo(repo_dir, commit_host_configs=False):
    repo_dir.mkdir(parents=True, exist_ok=True)
    _git(repo_dir, "init")
    _git(repo_dir, "config", "user.name", "tester")
    _git(repo_dir, "config", "user.email", "tester@example.invalid")
    _git(repo_dir, "config", "commit.gpgsign", "false")
    _git(repo_dir, "remote", "add", "origin", "https://example.invalid/repo.git")

    (repo_dir / "main.py").write_text("print('hello')\n", encoding="utf-8")
    (repo_dir / "AGENTS.md").write_text(
        "# Project Rules\n\nKeep code clean.\n\n"
        "<!-- aoci:begin -->\n## AOCI Managed Block\nManaged text.\n<!-- aoci:end -->\n",
        encoding="utf-8",
    )
    (repo_dir / "aoci.txt").write_text("#AOCI-ROOT: 1\n", encoding="utf-8")
    (repo_dir / "aoci.code.txt").write_text("#AOCI-CODE-VOLUME: 1\n", encoding="utf-8")
    (repo_dir / ".aoci").mkdir()
    (repo_dir / ".aoci" / "config.json").write_text('{"locale":"en-US"}\n', encoding="utf-8")

    mcp_payload = {
        "mcpServers": {
            "aoci": {
                "command": "/old/bin/aoci",
                "args": ["--repo", str(repo_dir.resolve()), "mcp"],
            }
        }
    }
    if commit_host_configs:
        (repo_dir / ".mcp.json").write_text(json.dumps(mcp_payload, indent=2) + "\n", encoding="utf-8")
        (repo_dir / "opencode.json").write_text(
            json.dumps({"mcp": {"aoci": {"type": "local", "command": ["/old/bin/aoci", "mcp"]}}}) + "\n",
            encoding="utf-8",
        )
        (repo_dir / ".pi").mkdir()
        (repo_dir / ".pi" / "mcp.json").write_text(json.dumps(mcp_payload, indent=2) + "\n", encoding="utf-8")
        (repo_dir / ".codex").mkdir()
        (repo_dir / ".codex" / "config.toml").write_text(
            "# aoci:codex-compact-prompt:v1\n"
            'compact_prompt = """\nCompaction rule.\n"""\n\n'
            f'[mcp_servers.aoci]\ncommand = "/old/bin/aoci"\nargs = ["--repo", "{repo_dir.resolve()}", "mcp"]\n\n'
            "# aoci:codex-compact-hook:v1\n"
            '[[hooks.SessionStart]]\nmatcher = "^compact$"\n\n'
            "[[hooks.SessionStart.hooks]]\n"
            'type = "command"\n'
            f'command = "/old/bin/aoci --repo {repo_dir.resolve()} hook codex-compact"\n',
            encoding="utf-8",
        )
        (repo_dir / ".claude").mkdir()
        (repo_dir / ".claude" / "settings.json").write_text(
            json.dumps({
                "hooks": {
                    "PreToolUse": [
                        {
                            "matcher": "Edit|Write|MultiEdit",
                            "hooks": [{
                                "type": "command",
                                "command": str((repo_dir / ".aoci" / "hooks" / "claude-pretool.sh").resolve()),
                            }],
                        }
                    ]
                }
            }, indent=2) + "\n",
            encoding="utf-8",
        )

    _git(repo_dir, "add", "-A")
    _git(repo_dir, "commit", "-m", "initial commit with pre-existing AOCI assets")

    (repo_dir / ".aoci" / "ledger.jsonl").write_text(
        json.dumps({"ts": "2026-12-01T00:00:00Z", "op": "scan", "duration_ms": 12}) + "\n",
        encoding="utf-8",
    )
    if not commit_host_configs:
        (repo_dir / ".mcp.json").write_text(json.dumps(mcp_payload, indent=2) + "\n", encoding="utf-8")


def _make_day2_init_runner(recorded_cmds=None, leak_source=None, fail_init=False, create_backup=False):
    """Fake runner that delegates git to real git and simulates `aoci --repo X init --agent claude [--hooks]`."""
    def runner(cmd, cwd=None, timeout=hosttest.DEFAULT_COMMAND_TIMEOUT_SECONDS):
        if recorded_cmds is not None:
            recorded_cmds.append((list(cmd), timeout))
        if cmd and cmd[0] == "git":
            return hosttest.default_command_runner(cmd, cwd=cwd, timeout=timeout)
        if "init" in cmd and "--agent" in cmd:
            if fail_init:
                return 3, "", "simulated init failure"
            kit_bin = cmd[0]
            repo_dir = pathlib.Path(cmd[cmd.index("--repo") + 1])
            agent = cmd[cmd.index("--agent") + 1]
            with_hooks = "--hooks" in cmd
            bound_repo = str(leak_source) if leak_source else str(repo_dir)

            if agent == "claude":
                mcp_path = repo_dir / ".mcp.json"
                doc = json.loads(mcp_path.read_text(encoding="utf-8")) if mcp_path.is_file() else {}
                doc.setdefault("mcpServers", {})["aoci"] = {
                    "command": kit_bin,
                    "args": ["--repo", bound_repo, "mcp"],
                }
                mcp_path.write_text(json.dumps(doc, indent=2) + "\n", encoding="utf-8")
                if create_backup:
                    (repo_dir / ".mcp.json.backup.20261203.deadbeef").write_text("backup\n", encoding="utf-8")
                if with_hooks:
                    hook_dir = repo_dir / ".aoci" / "hooks"
                    hook_dir.mkdir(parents=True, exist_ok=True)
                    hook_script = hook_dir / "claude-pretool.sh"
                    hook_script.write_text(f"#!/bin/sh\nexec '{kit_bin}' --repo '{bound_repo}' hook pretool\n", encoding="utf-8")
                    settings_path = repo_dir / ".claude" / "settings.json"
                    settings_path.parent.mkdir(parents=True, exist_ok=True)
                    sdoc = json.loads(settings_path.read_text(encoding="utf-8")) if settings_path.is_file() else {}
                    sdoc.setdefault("hooks", {}).setdefault("PreToolUse", []).append({
                        "matcher": "Edit|Write|MultiEdit",
                        "hooks": [{"type": "command", "command": str(hook_script)}],
                    })
                    settings_path.write_text(json.dumps(sdoc, indent=2) + "\n", encoding="utf-8")
                    if create_backup:
                        (repo_dir / ".claude" / "settings.json.backup.20261203.deadbeef").write_text("backup\n", encoding="utf-8")
                return 0, "ok\n", ""
            raise AssertionError(f"unexpected init agent in day2: {agent}")
        raise AssertionError(f"unexpected command: {cmd}")
    return runner


def _make_valid_reported(model="test-model", chunks=2, challenge_passed=True, aligned=True, check_ok=True):
    return {
        "version": "hosttest-result/v1",
        "host": "TestHost 1.0",
        "model": model,
        "started_at": "2026-12-01T10:00:00Z",
        "ended_at": "2026-12-01T10:07:00Z",
        "sessions": 1,
        "human_interventions": ["restart after init"],
        "frictions": [
            {"step": "init", "quote": "MCP not loaded yet", "kind_guess": "ux"}
        ],
        "overview": {
            "chunks": chunks,
            "truncated": False,
            "challenge_passed": challenge_passed,
            "cognition_level_state": "cognition_governed",
        },
        "final": {
            "verify_aligned": aligned,
            "check_passed": check_ok,
        },
    }


class HosttestTemplateTests(unittest.TestCase):
    def test_render_task_sheet_both_locales_include_all_fixed_sections(self):
        for locale, expected_fragments in (
            (
                "en-US",
                (
                    "Step 0: Verify Working Directory",
                    "pwd",
                    "Available Materials",
                    "Rules",
                    "Do not read any AOCI source repository",
                    "Author entries genuinely from source",
                    "Stop and explain human steps",
                    "Do not push",
                    "Scenario Steps",
                    "Focus Points",
                    "Report Requirements",
                    "hosttest-result/v1",
                ),
            ),
            (
                "zh-CN",
                (
                    "第 0 步：核对工作目录",
                    "pwd",
                    "可用材料",
                    "规则",
                    "不读 AOCI 源码仓库",
                    "条目必须真实撰写",
                    "需要人的步骤停下来说明",
                    "不推送",
                    "场景步骤",
                    "关注点",
                    "报告要求",
                    "hosttest-result/v1",
                ),
            ),
        ):
            for scenario in ("first-build", "day2"):
                with self.subTest(locale=locale, scenario=scenario):
                    rendered = hosttest.render_task_sheet(
                        label="sample-run",
                        scenario=scenario,
                        locale=locale,
                        repo_dir="/work/sample-run",
                        kit_binary="/work/sample-run-kit/aoci",
                        kit_readme="/work/sample-run-kit/README.md",
                        report_path="/work/report-sample-run.md",
                        focus_items=["Check onboarding clarity"],
                        task_text="Add unit test for widget parser.",
                    )
                    for fragment in expected_fragments:
                        self.assertIn(fragment, rendered)
                    blocks = hosttest.extract_fenced_blocks(rendered)
                    self.assertTrue(blocks)
                    parsed = json.loads(blocks[-1][1])
                    self.assertEqual(parsed["version"], "hosttest-result/v1")

    def test_day2_without_task_file_does_not_reference_missing_section(self):
        for locale, forbidden, required in (
            ("en-US", "described below", "Confirm the requested business change"),
            ("zh-CN", "完成下方指定的业务任务改动", "先向用户确认业务任务"),
        ):
            rendered = hosttest.render_task_sheet(
                label="d2-notask",
                scenario="day2",
                locale=locale,
                repo_dir="/work/d2-notask",
                kit_binary="/work/d2-notask-kit/aoci",
                kit_readme="/work/d2-notask-kit/README.md",
                report_path="/work/report-d2-notask.md",
                task_text=None,
            )
            self.assertNotIn(forbidden, rendered)
            self.assertIn(required, rendered)

    def test_database_note_is_embedded_verbatim_and_never_opens_env_files(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source = root / "src-repo"
            _init_sample_repo(source)
            fake_bin = root / "aoci"
            fake_bin.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("# AOCI README\n", encoding="utf-8")
            secret_env = root / "credentials.db.env"
            secret_token = "SECRET_DB_PASSWORD_NEVER_READ_42"
            secret_env.write_text(f"AOCI_TEST_PW={secret_token}\n", encoding="utf-8")
            db_note_text = f"MySQL is on 127.0.0.1:13306. Password in {secret_env}."
            db_note_file = root / "db-note.txt"
            db_note_file.write_text(db_note_text + "\n", encoding="utf-8")

            opened_paths = []
            real_open = builtins.open

            def spy_open(file, *args, **kwargs):
                opened_paths.append(os.fspath(file))
                return real_open(file, *args, **kwargs)

            with mock.patch("builtins.open", side_effect=spy_open):
                info = hosttest.prepare_hosttest(
                    source=str(source),
                    label="db-run",
                    binary=str(fake_bin),
                    readme=str(fake_readme),
                    scenario="first-build",
                    work=str(root / "work"),
                    locale="en-US",
                    database_note_file=str(db_note_file),
                )
            for path in opened_paths:
                self.assertNotIn(".env", os.path.basename(path))
            task_body = pathlib.Path(info["task_path"]).read_text(encoding="utf-8")
            self.assertIn(db_note_text, task_body)
            self.assertNotIn(secret_token, task_body)


class HosttestPrepareScenariosTests(unittest.TestCase):
    def test_first_build_cleans_committed_host_configs_and_uses_no_hardlinks(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source = root / "src-repo"
            _init_sample_repo(source, commit_host_configs=True)
            fake_bin = root / "aoci"
            fake_bin.write_text("binary-bytes", encoding="utf-8")
            fake_readme = root / "README.en.md"
            fake_readme.write_text("# Release README\n", encoding="utf-8")

            seen_cmds = []

            def spy_runner(cmd, cwd=None, timeout=hosttest.DEFAULT_COMMAND_TIMEOUT_SECONDS):
                seen_cmds.append((list(cmd), timeout))
                return hosttest.default_command_runner(cmd, cwd=cwd, timeout=timeout)

            fb_info = hosttest.prepare_hosttest(
                source=str(source),
                label="fb-run",
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="first-build",
                work=str(root / "work"),
                locale="en-US",
                timeout=33,
                runner=spy_runner,
            )

            # Locks mutation: git clone MUST include --no-hardlinks AND pass timeout.
            clone_cmds = [(c, to) for c, to in seen_cmds if len(c) >= 2 and c[0] == "git" and c[1] == "clone"]
            self.assertEqual(len(clone_cmds), 1)
            self.assertIn("--no-hardlinks", clone_cmds[0][0])
            self.assertEqual(clone_cmds[0][1], 33)

            fb_repo = pathlib.Path(fb_info["repo_dir"])
            self.assertEqual(_git(fb_repo, "remote").strip(), "")
            for rel in (
                ".aoci",
                "aoci.txt",
                "aoci.code.txt",
                ".mcp.json",
                "opencode.json",
                ".pi/mcp.json",
                ".codex/config.toml",
                ".claude/settings.json",
            ):
                self.assertFalse((fb_repo / rel).exists(), f"expected {rel} to be cleaned in first-build")
            agents_after = (fb_repo / "AGENTS.md").read_text(encoding="utf-8")
            self.assertIn("Keep code clean.", agents_after)
            self.assertNotIn("<!-- aoci:begin -->", agents_after)
            self.assertEqual(_git(fb_repo, "status", "--porcelain").strip(), "")
            # first-build also writes baseline and owner manifest.
            self.assertTrue(pathlib.Path(fb_info["ledger_baseline_path"]).is_file())
            self.assertTrue(pathlib.Path(fb_info["owner_manifest_path"]).is_file())
            self.assertEqual(fb_info["ledger_baseline"]["byte_offset"], 0)

    def test_first_build_preserves_crlf_in_agents_md(self):
        raw = b"# Rules\r\n\r\nKeep CRLF.\r\n\r\n<!-- aoci:begin -->\r\nManaged\r\n<!-- aoci:end -->\r\n"
        updated, changed = hosttest.strip_aoci_block_bytes(raw)
        self.assertTrue(changed)
        self.assertEqual(updated, b"# Rules\r\n\r\nKeep CRLF.\r\n")

    def test_codex_strip_removes_all_aoci_marked_blocks_and_preserves_user_toml(self):
        with tempfile.TemporaryDirectory() as tmp:
            p = pathlib.Path(tmp) / "config.toml"
            p.write_text(
                "# aoci:codex-compact-prompt:v1\n"
                'compact_prompt = """\nLine 1\nLine 2\n"""\n\n'
                'model = "o3"\n\n'
                "[mcp_servers.aoci]\n"
                'command = "/old/aoci"\n'
                'args = ["--repo", "/old/src", "mcp"]\n\n'
                "[mcp_servers.user_tool]\n"
                'command = "/usr/bin/tool"\n\n'
                "# aoci:codex-compact-hook:v1\n"
                "# comment line\n"
                "[[hooks.SessionStart]]\n"
                'matcher = "^compact$"\n\n'
                "[[hooks.SessionStart.hooks]]\n"
                'type = "command"\n'
                'command = "/old/aoci --repo /old/src hook codex-compact"\n\n'
                "[profiles.dev]\n"
                'approval_policy = "never"\n',
                encoding="utf-8",
            )
            changed = hosttest.strip_codex_aoci_config(str(p))
            self.assertTrue(changed)
            after = p.read_text(encoding="utf-8")
            self.assertNotIn("aoci:codex-compact-prompt:v1", after)
            self.assertNotIn("aoci:codex-compact-hook:v1", after)
            self.assertNotIn("mcp_servers.aoci", after)
            self.assertNotIn("hooks.SessionStart", after)
            self.assertNotIn("/old/src", after)
            self.assertIn('model = "o3"', after)
            self.assertIn("[mcp_servers.user_tool]", after)
            self.assertIn("[profiles.dev]", after)

    def test_claude_hook_strip_preserves_unrelated_hooks_containing_aoci_in_path(self):
        # Locks review2 item B & surviving mutation 6 (hook strip removing every hook entry).
        with tempfile.TemporaryDirectory() as tmp:
            p = pathlib.Path(tmp) / "settings.json"
            p.write_text(
                json.dumps({
                    "hooks": {
                        "PreToolUse": [
                            {
                                "matcher": "Edit|Write|MultiEdit",
                                "hooks": [
                                    {"type": "command", "command": "/home/u/aoci-hosttest/repo/.aoci/hooks/claude-pretool.sh"},
                                ],
                            },
                            {
                                "matcher": "Bash",
                                "hooks": [
                                    {"type": "command", "command": "/opt/tools/aoci-notes/pre-commit-hook.sh"},
                                    {"type": "command", "command": "/home/u/aoci-hosttest/repo/tools/lint.sh"},
                                ],
                            },
                        ],
                        "Stop": [
                            {
                                "hooks": [
                                    {"type": "command", "command": "/home/u/aoci-hosttest/repo/tools/notify.sh"},
                                ]
                            }
                        ],
                    },
                    "permissions": {"allow": ["Bash(ls:*)"]},
                }, indent=2) + "\n",
                encoding="utf-8",
            )
            changed = hosttest.strip_claude_aoci_hooks(str(p))
            self.assertTrue(changed)
            after = json.loads(p.read_text(encoding="utf-8"))
            self.assertEqual(after["permissions"], {"allow": ["Bash(ls:*)"]})
            pre = after["hooks"]["PreToolUse"]
            self.assertEqual(len(pre), 1)
            cmds = [h["command"] for h in pre[0]["hooks"]]
            self.assertEqual(cmds, ["/opt/tools/aoci-notes/pre-commit-hook.sh", "/home/u/aoci-hosttest/repo/tools/lint.sh"])
            self.assertEqual(
                after["hooks"]["Stop"][0]["hooks"][0]["command"],
                "/home/u/aoci-hosttest/repo/tools/notify.sh",
            )

    def test_day2_rebinds_only_requested_host_cleans_backups_and_cleans_up_on_failure(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source = root / "src-repo"
            _init_sample_repo(source, commit_host_configs=True)
            # Add unrelated user server & hook in tracked configs.
            mcp_doc = json.loads((source / ".mcp.json").read_text(encoding="utf-8"))
            mcp_doc["mcpServers"]["aoci-board"] = {"command": "/usr/bin/board", "args": []}
            (source / ".mcp.json").write_text(json.dumps(mcp_doc, indent=2) + "\n", encoding="utf-8")
            sdoc = json.loads((source / ".claude" / "settings.json").read_text(encoding="utf-8"))
            sdoc["hooks"]["PreToolUse"].append({
                "matcher": "Bash",
                "hooks": [{"type": "command", "command": "/opt/tools/aoci-notes/pre-commit-hook.sh"}],
            })
            (source / ".claude" / "settings.json").write_text(json.dumps(sdoc, indent=2) + "\n", encoding="utf-8")
            _git(source, "add", "-A")
            _git(source, "commit", "-m", "add user hook and server")

            fake_bin = root / "aoci"
            fake_bin.write_text("binary-bytes", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("# README\n", encoding="utf-8")
            work = root / "work"

            cmds = []
            d2 = hosttest.prepare_hosttest(
                source=str(source),
                label="d2-ok",
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="day2",
                work=str(work),
                host="claude",
                runner=_make_day2_init_runner(recorded_cmds=cmds, create_backup=True),
            )
            d2_repo = pathlib.Path(d2["repo_dir"])
            kit_bin = os.path.realpath(d2["kit_binary"])

            # Only ONE init call (claude --hooks), never codex/pi/opencode, never --locale.
            init_cmds = [c for c, _ in cmds if "init" in c]
            self.assertEqual(len(init_cmds), 1)
            self.assertIn("claude", init_cmds[0])
            self.assertIn("--hooks", init_cmds[0])
            self.assertNotIn("--locale", init_cmds[0])

            # Parse JSON (Windows-safe: never raw string search on JSON).
            mcp_after = json.loads((d2_repo / ".mcp.json").read_text(encoding="utf-8"))
            self.assertIn("aoci-board", mcp_after["mcpServers"])
            self.assertEqual(os.path.realpath(mcp_after["mcpServers"]["aoci"]["command"]), kit_bin)
            self.assertEqual(
                os.path.realpath(mcp_after["mcpServers"]["aoci"]["args"][1]),
                os.path.realpath(str(d2_repo)),
            )
            # Unrelated user hook preserved alongside rebound AOCI hook!
            settings_after = json.loads((d2_repo / ".claude" / "settings.json").read_text(encoding="utf-8"))
            all_hook_cmds = [
                h["command"]
                for entry in settings_after["hooks"]["PreToolUse"]
                for h in entry.get("hooks", [])
            ]
            self.assertIn("/opt/tools/aoci-notes/pre-commit-hook.sh", all_hook_cmds)
            self.assertTrue(any(hosttest.is_aoci_claude_hook_command(c) for c in all_hook_cmds))

            # No *.backup.* files remain.
            self.assertEqual(list(d2_repo.glob("*.backup.*")), [])
            self.assertEqual(list((d2_repo / ".claude").glob("*.backup.*")), [])

            # On init failure: copy dir AND kit dir MUST be cleaned up!
            with self.assertRaises(RuntimeError):
                hosttest.prepare_hosttest(
                    source=str(source),
                    label="d2-fail",
                    binary=str(fake_bin),
                    readme=str(fake_readme),
                    scenario="day2",
                    work=str(work),
                    runner=_make_day2_init_runner(fail_init=True),
                )
            self.assertFalse((work / "d2-fail").exists())
            self.assertFalse((work / "d2-fail-kit").exists())

    def test_structured_self_check_handles_prefix_extension_aliases_escapes_and_positive_check(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            # 1) Prefix-extension case: source is .../v-pi, work is .../v-pi-work2 (must NOT false-positive!).
            source = root / "v-pi"
            _init_sample_repo(source)
            fake_bin = root / "aoci"
            fake_bin.write_text("bin", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("readme", encoding="utf-8")

            d2 = hosttest.prepare_hosttest(
                source=str(source),
                label="v-pi",
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="day2",
                work=str(root / "v-pi-work2"),
                runner=_make_day2_init_runner(),
            )
            self.assertEqual(d2["self_check"]["positive"], ".mcp.json")

            # 2) Leak via symlink alias, JSON \uXXXX escape, file://%20, ../src, or .cursor/mcp.json MUST fail.
            d2_repo = pathlib.Path(d2["repo_dir"])
            kit_bin = d2["kit_binary"]

            # (a) JSON \u002f escape in .cursor/mcp.json
            cursor_dir = d2_repo / ".cursor"
            cursor_dir.mkdir()
            escaped_src = str(source.resolve()).replace("/", "\\u002f")
            (cursor_dir / "mcp.json").write_text(
                '{"mcpServers":{"x":{"args":["' + escaped_src + '"]}}}\n',
                encoding="utf-8",
            )
            with self.assertRaises(RuntimeError) as ctx:
                hosttest.verify_day2_host_configs(str(d2_repo), str(source), kit_bin, "claude")
            self.assertIn(".cursor/mcp.json", str(ctx.exception))
            (cursor_dir / "mcp.json").unlink()

            # (b) file:// percent-encoded URL in .claude/settings.local.json
            claude_dir = d2_repo / ".claude"
            claude_dir.mkdir(exist_ok=True)
            encoded_uri = "file://" + str(source.resolve()).replace("-", "%2D")
            (claude_dir / "settings.local.json").write_text(
                json.dumps({"note": encoded_uri}),
                encoding="utf-8",
            )
            with self.assertRaises(RuntimeError) as ctx2:
                hosttest.verify_day2_host_configs(str(d2_repo), str(source), kit_bin, "claude")
            self.assertIn(".claude/settings.local.json", str(ctx2.exception))
            (claude_dir / "settings.local.json").unlink()

            # (c) Symlink alias to source in .mcp.json under a different server name ("aoci-main").
            alias_link = root / "alias-link"
            try:
                os.symlink(str(source), str(alias_link), target_is_directory=True)
            except (OSError, NotImplementedError):
                alias_link = None
            if alias_link is not None:
                mcp_doc = json.loads((d2_repo / ".mcp.json").read_text(encoding="utf-8"))
                mcp_doc["mcpServers"]["aoci-main"] = {"command": "/old/aoci", "args": ["--repo", str(alias_link), "mcp"]}
                (d2_repo / ".mcp.json").write_text(json.dumps(mcp_doc), encoding="utf-8")
                with self.assertRaises(RuntimeError) as ctx3:
                    hosttest.verify_day2_host_configs(str(d2_repo), str(source), kit_bin, "claude")
                self.assertIn(".mcp.json", str(ctx3.exception))
                del mcp_doc["mcpServers"]["aoci-main"]
                (d2_repo / ".mcp.json").write_text(json.dumps(mcp_doc), encoding="utf-8")

            # (d) Positive check fails if .mcp.json is missing.
            (d2_repo / ".mcp.json").unlink()
            with self.assertRaises(RuntimeError) as ctx4:
                hosttest.verify_day2_host_configs(str(d2_repo), str(source), kit_bin, "claude")
            self.assertIn("positive self-check failed", str(ctx4.exception))

    def test_source_inside_work_is_allowed_unless_overlapping_targets(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            work = root / "hosttest-work"
            source = work / "source-repo"
            _init_sample_repo(source)
            fake_bin = root / "aoci"
            fake_bin.write_text("bin", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("readme", encoding="utf-8")

            # Same --work dir with non-overlapping label succeeds!
            info = hosttest.prepare_hosttest(
                source=str(source),
                label="d2-sibling",
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="day2",
                work=str(work),
                runner=_make_day2_init_runner(),
            )
            self.assertTrue(pathlib.Path(info["repo_dir"]).is_dir())

            # Target colliding with source_dir MUST be refused.
            with self.assertRaises(ValueError):
                hosttest.prepare_hosttest(
                    source=str(source),
                    label="overlap",
                    dir_name="source-repo",
                    binary=str(fake_bin),
                    readme=str(fake_readme),
                    scenario="day2",
                    work=str(work),
                    runner=_make_day2_init_runner(),
                )

            # --work inside --source MUST still be refused.
            with self.assertRaises(ValueError):
                hosttest.prepare_hosttest(
                    source=str(source),
                    label="nested",
                    binary=str(fake_bin),
                    readme=str(fake_readme),
                    scenario="day2",
                    work=str(source / "subwork"),
                    runner=_make_day2_init_runner(),
                )

    def test_label_and_dir_name_validation_and_collisions(self):
        # Locks surviving mutation 1 (--dir-name validation removed) & label rules.
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source = root / "src-repo"
            _init_sample_repo(source)
            fake_bin = root / "aoci"
            fake_bin.write_text("bin", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("readme", encoding="utf-8")
            work = root / "work"

            bad_names = (
                "", ".", "..", "../escape", "a/b", "bad:name", "has space",
                "foo-kit", "foo-KIT", "trail.", "task-other.md", "report-other.md", "REPORT-x.MD",
            )
            for bad in bad_names:
                with self.subTest(flag="label", value=bad):
                    with self.assertRaises(ValueError):
                        hosttest.prepare_hosttest(
                            source=str(source), label=bad, binary=str(fake_bin),
                            readme=str(fake_readme), scenario="first-build", work=str(work),
                        )
                with self.subTest(flag="dir-name", value=bad):
                    with self.assertRaises(ValueError):
                        hosttest.prepare_hosttest(
                            source=str(source), label="good", dir_name=bad, binary=str(fake_bin),
                            readme=str(fake_readme), scenario="first-build", work=str(work),
                        )

    def test_replace_requires_same_label_owner_archives_report_and_handles_readonly(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source = root / "src-repo"
            _init_sample_repo(source)
            fake_bin = root / "aoci"
            fake_bin.write_text("bin", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("readme", encoding="utf-8")
            work = root / "work"

            info1 = hosttest.prepare_hosttest(
                source=str(source),
                label="run-a",
                dir_name="active",
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="first-build",
                work=str(work),
            )
            # Mark a file inside repo read-only (simulating Windows git object files).
            ro_file = pathlib.Path(info1["repo_dir"]) / "readonly.txt"
            ro_file.write_text("ro\n", encoding="utf-8")
            os.chmod(ro_file, stat.S_IREAD)

            # Write a filled report for run-a.
            rep_a = pathlib.Path(info1["report_path"])
            rep_a.write_text(
                "```json\n" + json.dumps(_make_valid_reported(model="old-run-model")) + "\n```\n",
                encoding="utf-8",
            )

            # A DIFFERENT label with --replace CANNOT delete run-a's owned 'active' dir!
            with self.assertRaises(ValueError) as ctx:
                hosttest.prepare_hosttest(
                    source=str(source),
                    label="run-b",
                    dir_name="active",
                    replace=True,
                    binary=str(fake_bin),
                    readme=str(fake_readme),
                    scenario="first-build",
                    work=str(work),
                )
            self.assertIn("ownership manifest", str(ctx.exception))
            self.assertTrue(ro_file.exists())

            # Without --replace, existing report/repo/kit/task refuses.
            with self.assertRaises(FileExistsError):
                hosttest.prepare_hosttest(
                    source=str(source),
                    label="run-a",
                    dir_name="active",
                    replace=False,
                    binary=str(fake_bin),
                    readme=str(fake_readme),
                    scenario="first-build",
                    work=str(work),
                )

            # Same label with --replace succeeds, removes read-only file, and archives old report!
            info2 = hosttest.prepare_hosttest(
                source=str(source),
                label="run-a",
                dir_name="active",
                replace=True,
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="first-build",
                work=str(work),
            )
            self.assertFalse(ro_file.exists())
            self.assertFalse(rep_a.exists(), "old report must be archived, not left at report-<label>.md")
            self.assertIsNotNone(info2["archived_report"])
            self.assertTrue(pathlib.Path(info2["archived_report"]).is_file())
            self.assertIn("old-run-model", pathlib.Path(info2["archived_report"]).read_text(encoding="utf-8"))

    def test_day2_and_collect_copy_only_git_visible_files_and_warn_without_opening(self):
        # Locks review2 item G & surviving mutation 5 (git-ignored condition dropped).
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source = root / "src-repo"
            _init_sample_repo(source)
            (source / ".gitignore").write_text(".envrc\n.pgpass\nbuild/\nignored.txt\n", encoding="utf-8")
            (source / "tracked-secret.env").write_text("TRACKED_SECRET_VAL\n", encoding="utf-8")
            _git(source, "add", ".gitignore", "tracked-secret.env")
            _git(source, "commit", "-m", "add gitignore and tracked env")

            # Git-ignored files: MUST NEVER be copied.
            (source / ".envrc").write_text("IGNORED_ENVRC\n", encoding="utf-8")
            (source / ".pgpass").write_text("IGNORED_PGPASS\n", encoding="utf-8")
            (source / "ignored.txt").write_text("IGNORED_TXT\n", encoding="utf-8")
            (source / "build").mkdir()
            (source / "build" / "out.bin").write_text("BUILD_OUT\n", encoding="utf-8")
            # Untracked NOT-ignored .env: copied verbatim (preserves verify/check) + warned without opening.
            (source / ".env").write_text("VISIBLE_UNTRACKED_SECRET\n", encoding="utf-8")

            fake_bin = root / "aoci"
            fake_bin.write_text("bin", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("readme", encoding="utf-8")

            opened = []
            real_open = builtins.open

            def spy_open(file, *args, **kwargs):
                opened.append(os.fspath(file))
                return real_open(file, *args, **kwargs)

            with mock.patch("builtins.open", side_effect=spy_open):
                d2 = hosttest.prepare_hosttest(
                    source=str(source),
                    label="vis-d2",
                    binary=str(fake_bin),
                    readme=str(fake_readme),
                    scenario="day2",
                    work=str(root / "work"),
                    runner=_make_day2_init_runner(),
                )

            d2_repo = pathlib.Path(d2["repo_dir"])
            # Ignored files are NOT copied.
            for ignored_rel in (".envrc", ".pgpass", "ignored.txt", "build/out.bin"):
                self.assertFalse((d2_repo / ignored_rel).exists(), f"{ignored_rel} should not be copied")
            # Git-visible files ARE copied and sensitive-shaped ones warned (never opened by Python open()).
            self.assertTrue((d2_repo / "tracked-secret.env").is_file())
            self.assertTrue((d2_repo / ".env").is_file())
            self.assertEqual(set(d2["visible_sensitive_warnings"]), {".env", "tracked-secret.env"})
            # shutil.copy2 opens files to copy bytes, so check hosttest.py never calls open() on ignored files!
            for p in opened:
                self.assertNotIn(os.path.basename(p), (".envrc", ".pgpass", "ignored.txt"))

            # Also verify collect temp copy skips git-ignored files and keeps git-visible ones.
            (d2_repo / ".envrc").write_text("IGNORED_AT_COLLECT\n", encoding="utf-8")
            report = pathlib.Path(d2["report_path"])
            report.write_text("# Report\n", encoding="utf-8")
            seen_in_tmp = {}

            def check_runner(cmd, cwd=None, timeout=120):
                if cmd and cmd[0] == "git":
                    return hosttest.default_command_runner(cmd, cwd=cwd, timeout=timeout)
                tmp_repo = pathlib.Path(cmd[cmd.index("--repo") + 1])
                seen_in_tmp["envrc"] = (tmp_repo / ".envrc").exists()
                seen_in_tmp["env"] = (tmp_repo / ".env").exists()
                if "verify" in cmd:
                    return 0, json.dumps(HosttestCollectTests._sample_verify(True)), ""
                return 0, json.dumps(HosttestCollectTests._sample_check(True)), ""

            summary = hosttest.collect_hosttest(
                repo=str(d2_repo),
                report=str(report),
                binary=str(fake_bin),
                kit=d2["kit_dir"],
                runner=check_runner,
            )
            self.assertFalse(seen_in_tmp["envrc"])
            self.assertTrue(seen_in_tmp["env"])
            self.assertEqual(set(summary["visible_sensitive_warnings"]), {".env", "tracked-secret.env"})

    def test_linked_worktree_and_external_core_worktree_refused(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            main_repo = root / "main-repo"
            _init_sample_repo(main_repo)
            wt_repo = root / "linked-wt"
            _git(main_repo, "worktree", "add", "-b", "wt-branch", str(wt_repo))

            fake_bin = root / "aoci"
            fake_bin.write_text("bin", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("readme", encoding="utf-8")

            with self.assertRaises(ValueError):
                hosttest.prepare_hosttest(
                    source=str(wt_repo), label="wt-d2", binary=str(fake_bin),
                    readme=str(fake_readme), scenario="day2", work=str(root / "work"),
                    runner=_make_day2_init_runner(),
                )
            self.assertEqual(_git(main_repo, "remote").strip(), "origin")

            # Absolute core.worktree pointing elsewhere MUST also be refused.
            ext_wt = root / "ext-wt"
            ext_wt.mkdir()
            weird = root / "weird-repo"
            _init_sample_repo(weird)
            _git(weird, "config", "core.worktree", str(ext_wt))
            with self.assertRaises(ValueError) as ctx:
                hosttest.assert_git_toplevel_matches(str(weird))
            self.assertIn("top-level", str(ctx.exception))

    def test_symlink_escape_refused_and_first_build_unlinks_tracked_claude_symlink(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            ext = root / "external-sensitive"
            ext.mkdir()
            ext_agents = ext / "AGENTS.md"
            ext_agents_content = "# External\n<!-- aoci:begin -->\nKEEP ME\n<!-- aoci:end -->\n"
            ext_agents.write_text(ext_agents_content, encoding="utf-8")

            source = root / "src-repo"
            source.mkdir()
            _git(source, "init")
            _git(source, "config", "user.name", "tester")
            _git(source, "config", "user.email", "tester@example.invalid")
            _git(source, "config", "commit.gpgsign", "false")
            (source / "main.py").write_text("print(1)\n", encoding="utf-8")
            try:
                os.symlink(str(ext_agents), str(source / "AGENTS.md"))
                os.symlink(str(ext), str(source / ".claude"), target_is_directory=True)
            except (OSError, NotImplementedError):
                self.skipTest("symlinks are not permitted in this environment")
            _git(source, "add", "-A")
            _git(source, "commit", "-m", "commit symlinks")

            fake_bin = root / "aoci"
            fake_bin.write_text("bin", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("readme", encoding="utf-8")

            fb = hosttest.prepare_hosttest(
                source=str(source), label="sym-fb", binary=str(fake_bin),
                readme=str(fake_readme), scenario="first-build", work=str(root / "work"),
            )
            self.assertEqual(ext_agents.read_text(encoding="utf-8"), ext_agents_content)
            self.assertFalse((pathlib.Path(fb["repo_dir"]) / "AGENTS.md").exists())
            self.assertFalse((pathlib.Path(fb["repo_dir"]) / ".claude").exists())

    def test_agy_server_names_are_collision_free(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source = root / "src-repo"
            _init_sample_repo(source)
            fake_bin = root / "aoci"
            fake_bin.write_text("bin", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("readme", encoding="utf-8")

            a = hosttest.prepare_hosttest(
                source=str(source), label="run_a_b", binary=str(fake_bin),
                readme=str(fake_readme), scenario="first-build", work=str(root / "work"), host="agy",
            )
            b = hosttest.prepare_hosttest(
                source=str(source), label="run-a-b", binary=str(fake_bin),
                readme=str(fake_readme), scenario="first-build", work=str(root / "work"), host="agy",
            )
            self.assertNotEqual(a["agy_plugin"]["server_name"], b["agy_plugin"]["server_name"])


class HosttestCollectTests(unittest.TestCase):
    @staticmethod
    def _write_synthetic_ledger(repo_dir):
        aoci_dir = repo_dir / ".aoci"
        aoci_dir.mkdir(parents=True, exist_ok=True)
        events = [
            {"ts": "2026-12-01T10:00:00Z", "op": "scan", "source": "cli", "duration_ms": 150, "paths_count": 42, "result": "ok"},
            {"ts": "2026-12-01T10:01:00Z", "op": "maintain", "source": "agent", "batch_id": "b1", "duration_ms": 80, "paths_count": 20, "result": "repair_required"},
            {"ts": "2026-12-01T10:02:00Z", "op": "update_entries_batch", "source": "agent", "duration_ms": 120, "result": "repair_required", "formal_writes_started": False},
            {"ts": "2026-12-01T10:02:30Z", "op": "update_entries_batch", "source": "agent", "duration_ms": 90, "result": "stopped", "formal_writes_started": True},
            {"ts": "2026-12-01T10:03:00Z", "op": "update_entries_batch", "source": "agent", "duration_ms": 200, "result": "ok", "formal_writes_started": True},
            {"ts": "2026-12-01T10:04:00Z", "op": "maintain", "source": "agent", "batch_id": "b2", "duration_ms": 100, "paths_count": 22, "result": "repair_required"},
            {"ts": "2026-12-01T10:04:15Z", "op": "maintain", "source": "agent", "batch_id": "b2", "duration_ms": 60, "paths_count": 22, "result": "repair_required"},
            {"ts": "2026-12-01T10:05:00Z", "op": "update_entries_batch", "source": "agent", "duration_ms": 180, "result": "ok", "formal_writes_started": True},
            {"ts": "2026-12-01T10:05:10Z", "op": "root_overview_apply", "source": "agent", "result": "ok"},
            {"ts": "2026-12-01T10:05:20Z", "op": "database_cognition_bootstrap", "source": "agent", "result": "ok"},
            {"ts": "2026-12-01T10:05:30Z", "op": "overview", "source": "agent", "delivery_mode": "chunked_full", "delivery_chain_id": "chain-old", "chunk_count": 4, "chunk_index": 1, "result": "ok"},
            {"ts": "2026-12-01T10:06:00Z", "op": "overview", "source": "agent", "duration_ms": 90, "delivery_mode": "chunked_full", "delivery_chain_id": "chain-final", "chunk_count": 2, "chunk_index": 1, "result": "ok"},
            {"ts": "2026-12-01T10:06:05Z", "op": "overview", "source": "agent", "duration_ms": 110, "delivery_mode": "chunked_full", "delivery_chain_id": "chain-final", "chunk_count": 2, "chunk_index": 2, "result": "ok"},
            {"ts": "2026-12-01T10:06:30Z", "op": "overview_attestation_scored", "source": "agent", "result": "pass"},
            {"ts": "2026-12-01T10:06:40Z", "op": "overview", "source": "agent", "delivery_mode": "attestation", "result": "not_provided"},
            "not valid json at all",
            {"ts": "2026-12-01T10:07:00Z", "op": "verify", "source": "cli", "duration_ms": 50, "result": "ok"},
        ]
        lines = [row if isinstance(row, str) else json.dumps(row) for row in events]
        (aoci_dir / "ledger.jsonl").write_text("\n".join(lines) + "\n", encoding="utf-8")

    @staticmethod
    def _fake_runner(verify_payload, check_payload, verify_rc=0, check_rc=0):
        def runner(cmd, cwd=None, timeout=120):
            if cmd and cmd[0] == "git":
                return hosttest.default_command_runner(cmd, cwd=cwd, timeout=timeout)
            if "verify" in cmd:
                return verify_rc, json.dumps(verify_payload), ""
            if "check" in cmd:
                return check_rc, json.dumps(check_payload), ""
            raise AssertionError(f"unexpected command: {cmd}")
        return runner

    @staticmethod
    def _sample_verify(aligned=True):
        return {
            "layout_mode": "volumes-v1",
            "structure_valid": True,
            "governance_aligned": aligned,
            "composite_identity": "abc123",
            "volumes": [
                {"id": "meta", "kind": "meta", "path": "aoci.meta.txt", "asset_state": "present", "object_count": 0},
                {"id": "code", "kind": "code", "path": "aoci.code.txt", "asset_state": "present", "object_count": 40},
                {"id": "database", "kind": "database", "path": "aoci.database.txt", "asset_state": "present", "object_count": 5},
            ],
            "governance": {
                "code_source_count": 42,
                "code_entry_count": 40,
                "database_entry_count": 5,
                "budget": {"whole_index_tokens": 9000},
            },
            "e_scale": {"checked": 40, "mismatched": 0},
        }

    @staticmethod
    def _sample_check(ok=True):
        return {
            "ok": ok,
            "exit_code": 0 if ok else 1,
            "structure_valid": True,
            "governance_aligned": ok,
            "next_action": "none" if ok else "call_no_argument_aoci_maintain_for_current_machine_batch",
            "findings": [] if ok else [{"code": "stale"}],
        }

    def test_baseline_validation_fails_closed_on_all_corrupt_states_and_stale_report(self):
        # Locks review2 items D, F & surviving mutation 7 (truncated-ledger branch removed).
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source = root / "src-repo"
            _init_sample_repo(source)
            self._write_synthetic_ledger(source)
            fake_bin = root / "aoci"
            fake_bin.write_text("bin", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("readme", encoding="utf-8")
            work = root / "work"

            d2 = hosttest.prepare_hosttest(
                source=str(source), label="bl-test", dir_name="slot",
                binary=str(fake_bin), readme=str(fake_readme), scenario="day2",
                work=str(work), runner=_make_day2_init_runner(),
            )
            runner = self._fake_runner(self._sample_verify(True), self._sample_check(True))
            report = root / "custom-report.md"
            report.write_text("# Fresh report\n", encoding="utf-8")

            # 1) Missing baseline (custom report name, no --kit, no --no-baseline) MUST fail closed!
            with self.assertRaises(FileNotFoundError):
                hosttest.collect_hosttest(repo=d2["repo_dir"], report=str(report), binary=str(fake_bin), runner=runner)

            # 2) Passing --kit succeeds and counts 0 new events.
            s_ok = hosttest.collect_hosttest(
                repo=d2["repo_dir"], report=str(report), binary=str(fake_bin), kit=d2["kit_dir"], runner=runner
            )
            self.assertTrue(s_ok["measured"]["ledger"]["baseline"]["applied"])
            self.assertEqual(s_ok["measured"]["ledger"]["total_events"], 0)

            # 3) Explicit --no-baseline counts full history and marks mode='no_baseline'.
            s_nb = hosttest.collect_hosttest(
                repo=d2["repo_dir"], report=str(report), binary=str(fake_bin), no_baseline=True, runner=runner
            )
            self.assertFalse(s_nb["measured"]["ledger"]["baseline"]["applied"])
            self.assertEqual(s_nb["measured"]["ledger"]["baseline"]["mode"], "no_baseline")
            self.assertGreater(s_nb["measured"]["ledger"]["total_events"], 0)

            # 4) Stale report (mtime predates prepare) MUST fail!
            old_t = d2["ledger_baseline"]["prepared_at_epoch"] - 60.0
            os.utime(report, (old_t, old_t))
            with self.assertRaises(ValueError) as ctx_stale:
                hosttest.collect_hosttest(
                    repo=d2["repo_dir"], report=str(report), binary=str(fake_bin), kit=d2["kit_dir"], runner=runner
                )
            self.assertIn("stale report", str(ctx_stale.exception))
            now_t = time.time() + 1.0
            os.utime(report, (now_t, now_t))

            # 5) Negative / non-int byte_offset / mismatched repo_realpath MUST fail!
            bl_path = pathlib.Path(d2["ledger_baseline_path"])
            orig_bl = json.loads(bl_path.read_text(encoding="utf-8"))
            for patch in (
                {"byte_offset": -5},
                {"byte_offset": "123"},
                {"repo_realpath": str(root / "other-repo")},
            ):
                bad_bl = dict(orig_bl, **patch)
                bl_path.write_text(json.dumps(bad_bl), encoding="utf-8")
                with self.assertRaises(ValueError):
                    hosttest.collect_hosttest(
                        repo=d2["repo_dir"], report=str(report), binary=str(fake_bin), kit=d2["kit_dir"], runner=runner
                    )
            bl_path.write_text(json.dumps(orig_bl), encoding="utf-8")

            # 6) Tampered ledger prefix (same length, different bytes -> prefix_sha256 mismatch) MUST fail!
            ledger_p = pathlib.Path(d2["repo_dir"]) / ".aoci" / "ledger.jsonl"
            orig_bytes = ledger_p.read_bytes()
            ledger_p.write_bytes(b"X" * len(orig_bytes))
            with self.assertRaises(ValueError) as ctx_sha:
                hosttest.collect_hosttest(
                    repo=d2["repo_dir"], report=str(report), binary=str(fake_bin), kit=d2["kit_dir"], runner=runner
                )
            self.assertIn("prefix sha256 mismatch", str(ctx_sha.exception))

            # 7) Truncated ledger (shorter than byte_offset) MUST fail!
            ledger_p.write_bytes(orig_bytes[:10])
            with self.assertRaises(ValueError) as ctx_trunc:
                hosttest.collect_hosttest(
                    repo=d2["repo_dir"], report=str(report), binary=str(fake_bin), kit=d2["kit_dir"], runner=runner
                )
            self.assertIn("shorter than baseline", str(ctx_trunc.exception))

    def test_collect_refuses_tmp_dir_and_out_inside_repo(self):
        # Locks review2 item E.
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            repo = root / "isolated"
            self._write_synthetic_ledger(repo)
            report = root / "report.md"
            report.write_text("# Report\n", encoding="utf-8")
            runner = self._fake_runner(self._sample_verify(True), self._sample_check(True))

            for bad_tmp in (repo / ".tmp", repo):
                with self.assertRaises(ValueError):
                    hosttest.collect_hosttest(
                        repo=str(repo), report=str(report), binary="/fake/aoci",
                        no_baseline=True, tmp_dir=str(bad_tmp), runner=runner,
                    )
            self.assertFalse((repo / ".tmp").exists())

            with self.assertRaises(ValueError):
                hosttest.collect_hosttest(
                    repo=str(repo), report=str(report), binary="/fake/aoci",
                    no_baseline=True, out=str(repo / "summary.json"), runner=runner,
                )

    def test_zero_write_audit_guard_and_strict_mode_on_mismatches_and_timeout(self):
        # Locks surviving mutations 2 (--strict ignoring mismatches), 3 (timeout passed), 4 (zero-write guard removed).
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            repo = root / "isolated"
            self._write_synthetic_ledger(repo)
            report = root / "report.md"
            report.write_text(
                "```json\n" + json.dumps(_make_valid_reported(chunks=9)) + "\n```\n",
                encoding="utf-8",
            )

            # 1) Zero-write audit guard catches direct repo mutation!
            def evil_runner(cmd, cwd=None, timeout=120):
                with open(repo / ".aoci" / "ledger.jsonl", "a", encoding="utf-8") as fh:
                    fh.write('{"ts":"2099-01-01T00:00:00Z","op":"verify"}\n')
                if "verify" in cmd:
                    return 0, json.dumps(self._sample_verify(True)), ""
                return 0, json.dumps(self._sample_check(True)), ""

            with self.assertRaises(RuntimeError) as ctx_zw:
                hosttest.collect_hosttest(
                    repo=str(repo), report=str(report), binary="/fake/aoci", no_baseline=True, runner=evil_runner
                )
            self.assertIn("zero-write violation", str(ctx_zw.exception))

            # 2) --strict MUST exit 1 when report is valid (status=ok) and verify/check pass, ONLY mismatches present!
            fake_bin = root / "aoci"
            fake_bin.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            summary_mismatch = hosttest.collect_hosttest(
                repo=str(repo), report=str(report), binary=str(fake_bin), no_baseline=True,
                runner=self._fake_runner(self._sample_verify(True), self._sample_check(True)),
            )
            self.assertEqual(summary_mismatch["report_parse"]["status"], "ok")
            self.assertTrue(summary_mismatch["mismatches"])
            with mock.patch.object(hosttest, "collect_hosttest", return_value=summary_mismatch), \
                 contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                rc_mm = hosttest.main([
                    "collect", f"--repo={repo}", f"--report={report}", f"--binary={fake_bin}",
                    "--no-baseline", "--strict",
                ])
            self.assertEqual(rc_mm, 1)

            # 3) Timeout during collect verify/check still writes partial summary with timed_out=True!
            seen_timeouts = []

            def timeout_runner(cmd, cwd=None, timeout=120):
                seen_timeouts.append(timeout)
                if "verify" in cmd:
                    raise hosttest.HosttestTimeoutError(f"command timed out after {timeout}s")
                return 0, json.dumps(self._sample_check(True)), ""

            out_to = root / "partial-summary.json"
            s_to = hosttest.collect_hosttest(
                repo=str(repo), report=str(report), binary=str(fake_bin),
                no_baseline=True, out=str(out_to), timeout=17, runner=timeout_runner,
            )
            self.assertEqual(seen_timeouts, [17, 17])
            self.assertTrue(s_to["timed_out"])
            self.assertTrue(s_to["measured"]["verify"]["timed_out"])
            self.assertTrue(s_to["measured"]["check"]["ok"])
            self.assertTrue(out_to.is_file())

    def test_collect_measured_numbers_and_diff_from_previous(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            repo = root / "isolated"
            self._write_synthetic_ledger(repo)
            report = root / "report.md"
            report.write_text(
                "```json\n" + json.dumps(_make_valid_reported(chunks=2, challenge_passed=True)) + "\n```\n",
                encoding="utf-8",
            )
            prev = root / "prev-summary.json"
            prev.write_text(json.dumps({
                "version": "hosttest-summary/v1",
                "measured": {
                    "ledger": {"maintain_rounds": 5, "update_batches": 5, "update_batches_applied": 4, "update_batches_repair": 1},
                    "verify": {"governance_aligned": True, "total_entry_count": 40, "code_entry_count": 40, "database_entry_count": 0, "volume_count": 2},
                    "check": {"ok": True},
                },
                "reported": {"frictions": [{}, {}], "human_interventions": ["a"]},
                "mismatches": [],
            }), encoding="utf-8")

            summary = hosttest.collect_hosttest(
                repo=str(repo), report=str(report), binary="/fake/aoci",
                previous=str(prev), no_baseline=True,
                runner=self._fake_runner(self._sample_verify(True), self._sample_check(True)),
            )
            led = summary["measured"]["ledger"]
            self.assertEqual(led["maintain_calls"], 3)
            self.assertEqual(led["maintain_distinct_batches"], 2)
            self.assertEqual(led["update_batches_applied"], 2)
            self.assertEqual(led["update_batches_other"], 1)
            self.assertEqual(led["root_overview_applies"], 1)
            self.assertEqual(led["database_bootstraps"], 1)
            self.assertEqual(led["agent_events_from"], "2026-12-01T10:01:00Z")
            self.assertEqual(led["overview"]["last_chain_chunks"], 2)
            self.assertEqual(led["overview"]["attestation_result"], "pass")
            diff_map = {item["metric"]: item for item in summary["diff_from_previous"]}
            self.assertEqual(diff_map["ledger.maintain_calls"]["delta"], -2)

    def test_collect_refuses_aoci_symlinks_and_preserves_regular_symlinks(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            repo = root / "tested-repo"
            _init_sample_repo(repo)
            self._write_synthetic_ledger(repo)
            report = root / "report.md"
            report.write_text("# Report\n", encoding="utf-8")
            runner = self._fake_runner(self._sample_verify(True), self._sample_check(True))

            try:
                os.symlink("/nonexistent/dangling/target", str(repo / "dangling-doc-link"))
            except (OSError, NotImplementedError):
                self.skipTest("symlinks are not permitted in this environment")

            s_ok = hosttest.collect_hosttest(
                repo=str(repo), report=str(report), binary="/fake/aoci",
                no_baseline=True, tmp_dir=str(root / "custom-tmp"), runner=runner,
            )
            self.assertTrue(s_ok["measured"]["verify"]["governance_aligned"])

            ext_ledger = root / "ext-ledger.jsonl"
            ext_ledger.write_text('{"ts":"2026-12-01T00:00:00Z","op":"scan"}\n', encoding="utf-8")
            (repo / ".aoci" / "ledger.jsonl").unlink()
            os.symlink(str(ext_ledger), str(repo / ".aoci" / "ledger.jsonl"))
            with self.assertRaises(ValueError):
                hosttest.collect_hosttest(repo=str(repo), report=str(report), binary="/fake/aoci", no_baseline=True, runner=runner)

    def test_parse_report_edge_cases_and_last_block_wins(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            two = root / "two.md"
            two.write_text(
                "\ufeff# Report\n\n```json\n" + json.dumps(_make_valid_reported(model="first"))
                + "\n```\n\n```json\n" + json.dumps(_make_valid_reported(model="second")) + "\n```\n",
                encoding="utf-8",
            )
            rep, meta = hosttest.parse_report_result(str(two))
            self.assertEqual(meta["status"], "ok")
            self.assertEqual(rep["model"], "second")

            tmpl = root / "tmpl.md"
            tmpl.write_text("```json\n" + json.dumps(hosttest.RESULT_TEMPLATE) + "\n```\n", encoding="utf-8")
            self.assertEqual(hosttest.parse_report_result(str(tmpl))[1]["status"], "template_unfilled")

            nested = root / "nested.md"
            nested.write_text(
                "````markdown\n```json\n" + json.dumps(_make_valid_reported()) + "\n```\n````\n",
                encoding="utf-8",
            )
            self.assertEqual(hosttest.parse_report_result(str(nested))[1]["status"], "missing_result_block")

            unclosed = root / "unclosed.md"
            unclosed.write_text('```json\n{"version":"hosttest-result/v1"}\n', encoding="utf-8")
            self.assertEqual(hosttest.parse_report_result(str(unclosed))[1]["status"], "unclosed_fence")

            v2 = root / "v2.md"
            v2.write_text('```json\n{"version":"hosttest-result/v2"}\n```\n', encoding="utf-8")
            self.assertEqual(hosttest.parse_report_result(str(v2))[1]["status"], "unsupported_version")

            deep = root / "deep.md"
            deep.write_text('```json\n{"version":"hosttest-result/v1"}\n```\n', encoding="utf-8")
            with mock.patch("hosttest.json.loads", side_effect=RecursionError("maximum recursion depth exceeded")):
                self.assertEqual(hosttest.parse_report_result(str(deep))[1]["status"], "invalid_json")


if __name__ == "__main__":
    unittest.main()

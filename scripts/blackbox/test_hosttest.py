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
import subprocess
import sys
import tempfile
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
            f'[mcp_servers.aoci]\ncommand = "/old/bin/aoci"\nargs = ["--repo", "{repo_dir.resolve()}", "mcp"]\n',
            encoding="utf-8",
        )
        (repo_dir / ".claude").mkdir()
        (repo_dir / ".claude" / "settings.json").write_text(
            json.dumps({"hooks": {"PreToolUse": [{"command": f"/old/bin/aoci --repo {repo_dir.resolve()} hook pretool"}]}})
            + "\n",
            encoding="utf-8",
        )

    _git(repo_dir, "add", "-A")
    _git(repo_dir, "commit", "-m", "initial commit with pre-existing AOCI assets")

    # Add untracked runtime assets to verify day2 preserves and rebinds them.
    (repo_dir / ".aoci" / "ledger.jsonl").write_text(
        json.dumps({"ts": "2026-12-01T00:00:00Z", "op": "scan", "duration_ms": 12}) + "\n",
        encoding="utf-8",
    )
    if not commit_host_configs:
        (repo_dir / ".mcp.json").write_text(json.dumps(mcp_payload, indent=2) + "\n", encoding="utf-8")


def _make_day2_init_runner(recorded_cmds=None, leak_source=None):
    """Fake runner that delegates git to real git and simulates `aoci --repo X init --agent Y`."""
    def runner(cmd, cwd=None):
        if recorded_cmds is not None:
            recorded_cmds.append(list(cmd))
        if cmd and cmd[0] == "git":
            return hosttest.default_command_runner(cmd, cwd=cwd)
        if "init" in cmd and "--agent" in cmd:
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
                if with_hooks:
                    settings_path = repo_dir / ".claude" / "settings.json"
                    settings_path.parent.mkdir(parents=True, exist_ok=True)
                    sdoc = json.loads(settings_path.read_text(encoding="utf-8")) if settings_path.is_file() else {}
                    sdoc.setdefault("hooks", {}).setdefault("PreToolUse", []).append(
                        {"command": f"{kit_bin} --repo {bound_repo} hook pretool"}
                    )
                    settings_path.write_text(json.dumps(sdoc, indent=2) + "\n", encoding="utf-8")
            elif agent == "pi":
                pi_path = repo_dir / ".pi" / "mcp.json"
                pi_path.parent.mkdir(parents=True, exist_ok=True)
                doc = json.loads(pi_path.read_text(encoding="utf-8")) if pi_path.is_file() else {}
                doc.setdefault("mcpServers", {})["aoci"] = {
                    "command": kit_bin,
                    "args": ["--repo", bound_repo, "mcp"],
                }
                pi_path.write_text(json.dumps(doc, indent=2) + "\n", encoding="utf-8")
            elif agent == "opencode":
                oc_path = repo_dir / "opencode.json"
                doc = json.loads(oc_path.read_text(encoding="utf-8")) if oc_path.is_file() else {}
                doc.setdefault("mcp", {})["aoci"] = {
                    "type": "local",
                    "command": [kit_bin, "--repo", bound_repo, "mcp"],
                    "enabled": True,
                }
                oc_path.write_text(json.dumps(doc, indent=2) + "\n", encoding="utf-8")
            elif agent == "codex":
                cx_path = repo_dir / ".codex" / "config.toml"
                cx_path.parent.mkdir(parents=True, exist_ok=True)
                existing = cx_path.read_text(encoding="utf-8") if cx_path.is_file() else ""
                block = (
                    f'[mcp_servers.aoci]\ncommand = "{kit_bin}"\n'
                    f'args = ["--repo", "{bound_repo}", "mcp"]\n'
                )
                cx_path.write_text((existing.rstrip("\n") + "\n\n" + block).lstrip("\n"), encoding="utf-8")
            return 0, "ok\n", ""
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
                        focus_items=["Check onboarding clarity", "Verify overview chunks"],
                        task_text="Add unit test for widget parser.",
                    )
                    for fragment in expected_fragments:
                        self.assertIn(fragment, rendered)
                    self.assertIn("/work/sample-run", rendered)
                    self.assertIn("/work/sample-run-kit/aoci", rendered)
                    self.assertIn("/work/sample-run-kit/README.md", rendered)
                    self.assertIn("/work/report-sample-run.md", rendered)
                    self.assertIn("Check onboarding clarity", rendered)
                    self.assertIn("Add unit test for widget parser.", rendered)

                    blocks = hosttest.extract_fenced_blocks(rendered)
                    self.assertTrue(blocks, "expected fenced JSON schema block")
                    parsed = json.loads(blocks[-1][1])
                    self.assertEqual(parsed["version"], "hosttest-result/v1")
                    for key in (
                        "host",
                        "model",
                        "started_at",
                        "ended_at",
                        "sessions",
                        "human_interventions",
                        "frictions",
                        "overview",
                        "final",
                    ):
                        self.assertIn(key, parsed)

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

            db_note_text = (
                f"MySQL is on 127.0.0.1:13306 (db: demo). "
                f"Read-only password lives in {secret_env} (variable AOCI_TEST_PW)."
            )
            db_note_file = root / "db-note.txt"
            db_note_file.write_text(db_note_text + "\n", encoding="utf-8")

            opened_paths = []
            real_open = builtins.open

            def spy_open(file, *args, **kwargs):
                opened_paths.append(os.fspath(file))
                return real_open(file, *args, **kwargs)

            for locale, rule_phrase in (
                ("en-US", "Never print or write credentials"),
                ("zh-CN", "不得打印或写入凭据"),
            ):
                work = root / f"work-{locale}"
                opened_paths.clear()
                with mock.patch("builtins.open", side_effect=spy_open):
                    info = hosttest.prepare_hosttest(
                        source=str(source),
                        label="db-run",
                        binary=str(fake_bin),
                        readme=str(fake_readme),
                        scenario="first-build",
                        work=str(work),
                        locale=locale,
                        database_note_file=str(db_note_file),
                    )
                for path in opened_paths:
                    self.assertNotIn(".env", os.path.basename(path))
                    self.assertNotEqual(os.path.abspath(path), os.path.abspath(str(secret_env)))

                task_body = pathlib.Path(info["task_path"]).read_text(encoding="utf-8")
                self.assertIn(db_note_text, task_body)
                self.assertIn(rule_phrase, task_body)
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

            def spy_runner(cmd, cwd=None):
                seen_cmds.append(list(cmd))
                return hosttest.default_command_runner(cmd, cwd=cwd)

            fb_info = hosttest.prepare_hosttest(
                source=str(source),
                label="fb-run",
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="first-build",
                work=str(root / "work"),
                locale="en-US",
                runner=spy_runner,
            )

            # Locks mutation 6: git clone MUST include --no-hardlinks.
            clone_cmds = [c for c in seen_cmds if len(c) >= 2 and c[0] == "git" and c[1] == "clone"]
            self.assertEqual(len(clone_cmds), 1)
            self.assertIn("--no-hardlinks", clone_cmds[0])

            # Locks mutation 3: committed .mcp.json and all other host configs MUST be cleaned.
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
            self.assertNotIn(str(fb_repo) + os.sep, fb_info["report_path"])

            # Verify --no-verify was used on cleanup commit.
            commit_cmds = [c for c in seen_cmds if "commit" in c]
            self.assertTrue(commit_cmds and "--no-verify" in commit_cmds[0])

            # Source repository remains completely untouched.
            self.assertEqual(_git(source, "remote").strip(), "origin")
            self.assertTrue((source / ".mcp.json").is_file())

    def test_first_build_preserves_crlf_in_agents_md(self):
        raw = b"# Rules\r\n\r\nKeep CRLF.\r\n\r\n<!-- aoci:begin -->\r\nManaged\r\n<!-- aoci:end -->\r\n"
        updated, changed = hosttest.strip_aoci_block_bytes(raw)
        self.assertTrue(changed)
        self.assertEqual(updated, b"# Rules\r\n\r\nKeep CRLF.\r\n")

    def test_non_git_first_build_fails_before_creating_kit(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            nongit = root / "not-a-git-repo"
            nongit.mkdir()
            (nongit / "file.txt").write_text("hi\n", encoding="utf-8")
            fake_bin = root / "aoci"
            fake_bin.write_text("bin", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("readme", encoding="utf-8")
            work = root / "work"

            with self.assertRaises(ValueError):
                hosttest.prepare_hosttest(
                    source=str(nongit),
                    label="ng-run",
                    binary=str(fake_bin),
                    readme=str(fake_readme),
                    scenario="first-build",
                    work=str(work),
                )
            self.assertFalse((work / "ng-run-kit").exists())

    def test_day2_rebinds_all_host_configs_and_self_check_catches_leaks(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source = root / "src-repo"
            _init_sample_repo(source, commit_host_configs=True)
            # Also add an unrelated MCP server and unrelated Claude hook to ensure preservation.
            mcp_doc = json.loads((source / ".mcp.json").read_text(encoding="utf-8"))
            mcp_doc["mcpServers"]["other"] = {"command": "other-tool"}
            (source / ".mcp.json").write_text(json.dumps(mcp_doc, indent=2) + "\n", encoding="utf-8")
            # Add a stale AGY plugin pointing to source.
            stale_agy = source / ".agents" / "plugins" / "aoci"
            stale_agy.mkdir(parents=True)
            (stale_agy / "mcp_config.json").write_text(
                json.dumps({"mcpServers": {"old": {"args": ["--repo", str(source.resolve()), "mcp"]}}}),
                encoding="utf-8",
            )

            fake_bin = root / "aoci"
            fake_bin.write_text("binary-bytes", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("# Release README\n", encoding="utf-8")
            task_file = root / "day2-task.txt"
            task_file.write_text("Refactor hello printer.\n", encoding="utf-8")

            cmds = []
            d2_info = hosttest.prepare_hosttest(
                source=str(source),
                label="d2-rebind",
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="day2",
                work=str(root / "work"),
                locale="zh-CN",
                host="claude",
                task_file=str(task_file),
                runner=_make_day2_init_runner(recorded_cmds=cmds),
            )
            d2_repo = pathlib.Path(d2_info["repo_dir"])
            kit_bin = os.path.abspath(d2_info["kit_binary"])
            src_real = os.path.realpath(str(source))

            # Verify init calls never pass --locale and cover all four agent types.
            init_cmds = [c for c in cmds if "init" in c]
            self.assertEqual(len(init_cmds), 4)
            for c in init_cmds:
                self.assertNotIn("--locale", c)
            self.assertTrue(any("--agent" in c and "claude" in c and "--hooks" in c for c in init_cmds))

            # Verify every rebound host config points to d2_repo + kit_bin and never source.
            mcp_after = json.loads((d2_repo / ".mcp.json").read_text(encoding="utf-8"))
            self.assertIn("other", mcp_after["mcpServers"])
            self.assertEqual(mcp_after["mcpServers"]["aoci"]["command"], kit_bin)
            self.assertEqual(mcp_after["mcpServers"]["aoci"]["args"], ["--repo", str(d2_repo), "mcp"])

            for rel in (".mcp.json", ".pi/mcp.json", "opencode.json", ".codex/config.toml", ".claude/settings.json"):
                text = (d2_repo / rel).read_text(encoding="utf-8")
                self.assertNotIn(src_real, text, f"{rel} still contains source path")
                self.assertIn(str(d2_repo), text, f"{rel} missing isolated repo path")
                self.assertIn(kit_bin, text, f"{rel} missing kit binary path")

            # Stale AGY plugin removed when host=claude.
            self.assertFalse((d2_repo / ".agents" / "plugins" / "aoci").exists())
            self.assertIn(".mcp.json", d2_info["checked_host_configs"])
            self.assertTrue(pathlib.Path(d2_info["ledger_baseline_path"]).is_file())
            self.assertEqual(_git(source, "remote").strip(), "origin")

            # Self-check MUST fail if any host config still contains source_dir.
            with self.assertRaises(RuntimeError) as ctx:
                hosttest.prepare_hosttest(
                    source=str(source),
                    label="d2-leak",
                    binary=str(fake_bin),
                    readme=str(fake_readme),
                    scenario="day2",
                    work=str(root / "work"),
                    runner=_make_day2_init_runner(leak_source=source.resolve()),
                )
            self.assertIn("self-check failed", str(ctx.exception))

    def test_linked_worktree_refused_in_day2_and_main_remotes_preserved(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            main_repo = root / "main-repo"
            _init_sample_repo(main_repo)
            wt_repo = root / "linked-wt"
            _git(main_repo, "worktree", "add", "-b", "wt-branch", str(wt_repo))
            self.assertTrue((wt_repo / ".git").is_file())

            fake_bin = root / "aoci"
            fake_bin.write_text("bin", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("readme", encoding="utf-8")

            with self.assertRaises(ValueError) as ctx:
                hosttest.prepare_hosttest(
                    source=str(wt_repo),
                    label="wt-day2",
                    binary=str(fake_bin),
                    readme=str(fake_readme),
                    scenario="day2",
                    work=str(root / "work"),
                    runner=_make_day2_init_runner(),
                )
            self.assertIn("linked git worktree", str(ctx.exception))
            # Original main repository remote MUST remain untouched!
            self.assertEqual(_git(main_repo, "remote").strip(), "origin")

            # Also verify remove_git_remotes directly refuses a .git file.
            with self.assertRaises(ValueError):
                hosttest.remove_git_remotes(str(wt_repo))

    def test_symlink_escape_refused_and_external_targets_untouched(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            ext = root / "external-sensitive"
            ext.mkdir()
            ext_agents = ext / "AGENTS.md"
            ext_agents_content = "# External\n<!-- aoci:begin -->\nKEEP ME\n<!-- aoci:end -->\n"
            ext_agents.write_text(ext_agents_content, encoding="utf-8")
            ext_aoci = ext / "aoci-data"
            ext_aoci.mkdir()
            (ext_aoci / "precious.json").write_text('{"keep":true}\n', encoding="utf-8")

            source = root / "src-repo"
            source.mkdir()
            _git(source, "init")
            _git(source, "config", "user.name", "tester")
            _git(source, "config", "user.email", "tester@example.invalid")
            _git(source, "config", "commit.gpgsign", "false")
            (source / "main.py").write_text("print(1)\n", encoding="utf-8")

            try:
                os.symlink(str(ext_agents), str(source / "AGENTS.md"))
                os.symlink(str(ext_aoci), str(source / ".aoci"), target_is_directory=True)
                os.symlink(str(ext), str(source / ".agents"), target_is_directory=True)
            except (OSError, NotImplementedError):
                self.skipTest("symlinks are not permitted in this environment")

            _git(source, "add", "-A")
            _git(source, "commit", "-m", "commit symlinks")

            fake_bin = root / "aoci"
            fake_bin.write_text("bin", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("readme", encoding="utf-8")

            # 1) host=claude first-build: unlinks AGENTS.md and .aoci symlinks inside copy ONLY.
            fb = hosttest.prepare_hosttest(
                source=str(source),
                label="sym-fb",
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="first-build",
                work=str(root / "work"),
                host="claude",
            )
            self.assertEqual(ext_agents.read_text(encoding="utf-8"), ext_agents_content)
            self.assertTrue((ext_aoci / "precious.json").is_file())
            self.assertFalse((pathlib.Path(fb["repo_dir"]) / "AGENTS.md").exists())
            self.assertFalse((pathlib.Path(fb["repo_dir"]) / ".aoci").exists())

            # 2) host=agy first-build: refuses to write through symlinked .agents directory.
            with self.assertRaises(ValueError) as ctx:
                hosttest.prepare_hosttest(
                    source=str(source),
                    label="sym-agy",
                    binary=str(fake_bin),
                    readme=str(fake_readme),
                    scenario="first-build",
                    work=str(root / "work"),
                    host="agy",
                )
            self.assertIn("symlink", str(ctx.exception))
            self.assertFalse((ext / "plugins" / "aoci").exists())

    def test_work_and_source_nesting_refused(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source = root / "src-repo"
            _init_sample_repo(source)
            fake_bin = root / "aoci"
            fake_bin.write_text("bin", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("readme", encoding="utf-8")

            for bad_work in (source / "nested-work", source, root):
                with self.subTest(work=str(bad_work)):
                    with self.assertRaises(ValueError):
                        hosttest.prepare_hosttest(
                            source=str(source),
                            label="nest-test",
                            binary=str(fake_bin),
                            readme=str(fake_readme),
                            scenario="day2",
                            work=str(bad_work),
                            runner=_make_day2_init_runner(),
                        )

    def test_label_validation_collisions_and_existing_targets(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source = root / "src-repo"
            _init_sample_repo(source)
            fake_bin = root / "aoci"
            fake_bin.write_text("bin", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("readme", encoding="utf-8")
            work = root / "work"

            # Locks mutation 1: label validation rejects traversal, separators, colons, spaces, and -kit suffix.
            for bad_label in ("", ".", "..", "../escape", "a/b", "a\\b", "bad:label", "has space", "foo-kit"):
                with self.subTest(bad_label=bad_label):
                    with self.assertRaises(ValueError):
                        hosttest.prepare_hosttest(
                            source=str(source),
                            label=bad_label,
                            binary=str(fake_bin),
                            readme=str(fake_readme),
                            scenario="first-build",
                            work=str(work),
                        )

            # --dir-name colliding with kit/task/report must be refused.
            for bad_dir in ("run1-kit", "task-run1.md", "report-run1.md"):
                with self.subTest(bad_dir=bad_dir):
                    with self.assertRaises(ValueError):
                        hosttest.prepare_hosttest(
                            source=str(source),
                            label="run1",
                            dir_name=bad_dir,
                            binary=str(fake_bin),
                            readme=str(fake_readme),
                            scenario="first-build",
                            work=str(work),
                        )

            # Locks mutation 2: existing repo_dir, kit_dir, OR task_path fails without --replace.
            work.mkdir()
            (work / "existkit-kit").mkdir()
            with self.assertRaises(FileExistsError):
                hosttest.prepare_hosttest(
                    source=str(source),
                    label="existkit",
                    binary=str(fake_bin),
                    readme=str(fake_readme),
                    scenario="first-build",
                    work=str(work),
                )

            (work / "task-existtask.md").write_text("old task\n", encoding="utf-8")
            with self.assertRaises(FileExistsError):
                hosttest.prepare_hosttest(
                    source=str(source),
                    label="existtask",
                    binary=str(fake_bin),
                    readme=str(fake_readme),
                    scenario="first-build",
                    work=str(work),
                )

    def test_prepare_host_claude_vs_agy_and_server_name_collision_freedom(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source = root / "src-repo"
            _init_sample_repo(source)

            fake_bin = root / "aoci"
            fake_bin.write_text("binary-bytes", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("# Release README\n", encoding="utf-8")

            claude_info = hosttest.prepare_hosttest(
                source=str(source),
                label="run-claude",
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="first-build",
                work=str(root / "work"),
                locale="en-US",
            )
            claude_repo = pathlib.Path(claude_info["repo_dir"])
            self.assertEqual(claude_info["host"], "claude")
            self.assertIsNone(claude_info["agy_plugin"])
            self.assertFalse((claude_repo / ".agents" / "plugins" / "aoci").exists())

            agy_a = hosttest.prepare_hosttest(
                source=str(source),
                label="run_a_b",
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="first-build",
                work=str(root / "work"),
                locale="en-US",
                host="agy",
            )
            agy_b = hosttest.prepare_hosttest(
                source=str(source),
                label="run-a-b",
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="first-build",
                work=str(root / "work"),
                locale="zh-CN",
                host="agy",
            )
            # Labels that normalize to the same slug MUST still get distinct server names.
            self.assertNotEqual(agy_a["agy_plugin"]["server_name"], agy_b["agy_plugin"]["server_name"])

            for info, expected_phrase in (
                (agy_a, "fresh AGY conversation"),
                (agy_b, "新开 AGY 会话"),
            ):
                repo = pathlib.Path(info["repo_dir"])
                plugin_dir = repo / ".agents" / "plugins" / "aoci"
                plugin_json = json.loads((plugin_dir / "plugin.json").read_text(encoding="utf-8"))
                mcp_cfg = json.loads((plugin_dir / "mcp_config.json").read_text(encoding="utf-8"))
                self.assertEqual(plugin_json["name"], info["agy_plugin"]["server_name"])
                self.assertIn("not an AOCI product feature", plugin_json["description"])
                srv = mcp_cfg["mcpServers"][info["agy_plugin"]["server_name"]]
                self.assertEqual(srv["command"], os.path.abspath(info["kit_binary"]))
                self.assertEqual(srv["args"], ["--repo", os.path.abspath(info["repo_dir"]), "mcp"])
                self.assertEqual(_git(repo, "status", "--porcelain").strip(), "")
                self.assertIn(expected_phrase, pathlib.Path(info["task_path"]).read_text(encoding="utf-8"))

    def test_dir_name_default_and_split_naming_and_replace_behavior(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source = root / "src-repo"
            _init_sample_repo(source)
            fake_bin = root / "aoci"
            fake_bin.write_text("binary-bytes", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("# Release README\n", encoding="utf-8")
            work = root / "work"

            default_info = hosttest.prepare_hosttest(
                source=str(source),
                label="rc9-default",
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="first-build",
                work=str(work),
            )
            self.assertEqual(default_info["repo_dir"], os.path.abspath(str(work / "rc9-default")))

            split_info = hosttest.prepare_hosttest(
                source=str(source),
                label="rc9-ruoyi",
                dir_name="active",
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="first-build",
                work=str(work),
                host="agy",
            )
            expected_slot = os.path.abspath(str(work / "active"))
            self.assertEqual(split_info["repo_dir"], expected_slot)
            self.assertEqual(split_info["kit_dir"], os.path.abspath(str(work / "rc9-ruoyi-kit")))
            self.assertEqual(split_info["task_path"], os.path.abspath(str(work / "task-rc9-ruoyi.md")))
            self.assertEqual(split_info["report_path"], os.path.abspath(str(work / "report-rc9-ruoyi.md")))
            mcp_cfg = json.loads(
                (pathlib.Path(expected_slot) / ".agents" / "plugins" / "aoci" / "mcp_config.json").read_text(encoding="utf-8")
            )
            srv_name = split_info["agy_plugin"]["server_name"]
            self.assertTrue(srv_name.startswith("aoci-hosttest-rc9-ruoyi-"))
            self.assertEqual(mcp_cfg["mcpServers"][srv_name]["args"], ["--repo", expected_slot, "mcp"])

            sentinel = pathlib.Path(expected_slot) / "stale-marker.txt"
            sentinel.write_text("keep-me\n", encoding="utf-8")
            with self.assertRaises(FileExistsError):
                hosttest.prepare_hosttest(
                    source=str(source),
                    label="rc10-ruoyi",
                    dir_name="active",
                    binary=str(fake_bin),
                    readme=str(fake_readme),
                    scenario="first-build",
                    work=str(work),
                )
            self.assertTrue(sentinel.is_file())

            replaced = hosttest.prepare_hosttest(
                source=str(source),
                label="rc10-ruoyi",
                dir_name="active",
                replace=True,
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="first-build",
                work=str(work),
                locale="zh-CN",
            )
            self.assertEqual(replaced["repo_dir"], expected_slot)
            self.assertFalse(sentinel.exists())

            cli_proc = subprocess.run(
                [
                    sys.executable,
                    str(SCRIPT_DIR / "hosttest.py"),
                    "prepare",
                    f"--source={source}",
                    "--label=rc11-ruoyi",
                    "--dir-name=active",
                    "--replace",
                    f"--binary={fake_bin}",
                    f"--readme={fake_readme}",
                    "--scenario=first-build",
                    f"--work={work}",
                ],
                capture_output=True,
                text=True,
                encoding="utf-8",
            )
            self.assertEqual(cli_proc.returncode, 0, cli_proc.stderr)
            self.assertIn(f"Session directory (MUST open here): {expected_slot}", cli_proc.stdout)

    def test_replace_enforces_all_three_safety_guards(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source = root / "src-repo"
            _init_sample_repo(source)
            fake_bin = root / "aoci"
            fake_bin.write_text("binary-bytes", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("# Release README\n", encoding="utf-8")

            work = root / "work"
            work.mkdir()
            (work / "keep.txt").write_text("important\n", encoding="utf-8")
            outside = root / "outside-precious"
            outside.mkdir()
            (outside / "precious.txt").write_text("do-not-delete\n", encoding="utf-8")

            with self.assertRaises(ValueError):
                hosttest.safe_remove_replace_target(str(work), str(outside))
            with self.assertRaises(ValueError):
                hosttest.safe_remove_replace_target(str(work), str(work))

            link_slot = work / "symlink-slot"
            link_kit = work / "symkit-kit"
            try:
                os.symlink(str(outside), str(link_slot), target_is_directory=True)
                os.symlink(str(outside), str(link_kit), target_is_directory=True)
            except (OSError, NotImplementedError):
                self.skipTest("symlinks are not permitted in this environment")

            with self.assertRaises(ValueError):
                hosttest.prepare_hosttest(
                    source=str(source),
                    label="sym",
                    dir_name="symlink-slot",
                    replace=True,
                    binary=str(fake_bin),
                    readme=str(fake_readme),
                    scenario="first-build",
                    work=str(work),
                )
            with self.assertRaises(ValueError):
                hosttest.prepare_hosttest(
                    source=str(source),
                    label="symkit",
                    replace=True,
                    binary=str(fake_bin),
                    readme=str(fake_readme),
                    scenario="first-build",
                    work=str(work),
                )
            self.assertTrue(os.path.islink(str(link_slot)))
            self.assertTrue(os.path.islink(str(link_kit)))
            self.assertTrue((outside / "precious.txt").is_file())

    def test_day2_and_collect_exclude_gitignored_sensitive_files_without_opening(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source = root / "src-repo"
            _init_sample_repo(source)
            (source / ".gitignore").write_text(".env\n*.env\n*.pem\ncerts/\n", encoding="utf-8")
            (source / ".env.example").write_text("DB_PASS=placeholder\n", encoding="utf-8")
            _git(source, "add", ".gitignore", ".env.example")
            _git(source, "commit", "-m", "add gitignore and env example")

            secret_env = source / ".env"
            secret_db = source / "prod.db.env"
            secret_pem = source / "certs" / "private.pem"
            secret_pem.parent.mkdir()
            secret_env.write_text("TOP_SECRET_VALUE_1\n", encoding="utf-8")
            secret_db.write_text("TOP_SECRET_VALUE_2\n", encoding="utf-8")
            secret_pem.write_text("TOP_SECRET_KEY_3\n", encoding="utf-8")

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
                    label="sec-d2",
                    binary=str(fake_bin),
                    readme=str(fake_readme),
                    scenario="day2",
                    work=str(root / "work"),
                    runner=_make_day2_init_runner(),
                )

            d2_repo = pathlib.Path(d2["repo_dir"])
            self.assertEqual(set(d2["excluded_sensitive_files"]), {".env", "prod.db.env", "certs/private.pem"})
            self.assertFalse((d2_repo / ".env").exists())
            self.assertFalse((d2_repo / "prod.db.env").exists())
            self.assertFalse((d2_repo / "certs" / "private.pem").exists())
            # Tracked .env.example MUST be kept.
            self.assertTrue((d2_repo / ".env.example").is_file())
            for p in opened:
                self.assertNotIn(os.path.basename(p), (".env", "prod.db.env", "private.pem"))

            # Also test collect excludes ignored sensitive files from its temporary copy.
            (d2_repo / ".env").write_text("RUNTIME_SECRET_NEVER_COPIED\n", encoding="utf-8")
            report = root / "work" / "report-sec-d2.md"
            report.write_text("# Report\n", encoding="utf-8")
            seen_temp_env = []

            def check_runner(cmd, cwd=None):
                tmp_repo = pathlib.Path(cmd[cmd.index("--repo") + 1])
                seen_temp_env.append((tmp_repo / ".env").exists())
                if "verify" in cmd:
                    return 0, json.dumps(HosttestCollectTests._sample_verify(True)), ""
                return 0, json.dumps(HosttestCollectTests._sample_check(True)), ""

            opened.clear()
            with mock.patch("builtins.open", side_effect=spy_open):
                summary = hosttest.collect_hosttest(
                    repo=str(d2_repo),
                    report=str(report),
                    binary=str(fake_bin),
                    runner=check_runner,
                )
            self.assertEqual(seen_temp_env, [False, False])
            self.assertEqual(summary["excluded_sensitive_files"], [".env"])
            for p in opened:
                self.assertNotEqual(os.path.basename(p), ".env")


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
        def runner(cmd, cwd=None):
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

    def test_collect_measured_numbers_and_diff_from_previous(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            repo = root / "isolated"
            self._write_synthetic_ledger(repo)

            report = root / "report.md"
            report.write_text(
                "# Host Report\n\n```json\n"
                + json.dumps(_make_valid_reported(chunks=2, challenge_passed=True), indent=2)
                + "\n```\n",
                encoding="utf-8",
            )

            # Previous summary uses legacy maintain_rounds to verify backward-compatible diffing.
            prev = root / "prev-summary.json"
            prev.write_text(
                json.dumps({
                    "version": "hosttest-summary/v1",
                    "measured": {
                        "ledger": {
                            "maintain_rounds": 5,
                            "update_batches": 5,
                            "update_batches_applied": 4,
                            "update_batches_repair": 1,
                            "operations": {"maintain": {"count": 5, "median_ms": 120, "p90_ms": 150}},
                        },
                        "verify": {
                            "governance_aligned": True,
                            "total_entry_count": 40,
                            "code_entry_count": 40,
                            "database_entry_count": 0,
                            "volume_count": 2,
                        },
                        "check": {"ok": True},
                    },
                    "reported": {"frictions": [{}, {}], "human_interventions": ["a"]},
                    "mismatches": [],
                }),
                encoding="utf-8",
            )

            out_path = root / "out" / "summary.json"
            summary = hosttest.collect_hosttest(
                repo=str(repo),
                report=str(report),
                binary="/fake/aoci",
                previous=str(prev),
                out=str(out_path),
                runner=self._fake_runner(self._sample_verify(True), self._sample_check(True)),
            )

            self.assertEqual(summary["version"], "hosttest-summary/v1")
            self.assertEqual(summary["report_parse"]["status"], "ok")
            self.assertEqual(summary["mismatches"], [])

            led = summary["measured"]["ledger"]
            self.assertEqual(led["events_from"], "2026-12-01T10:00:00Z")
            self.assertEqual(led["events_to"], "2026-12-01T10:07:00Z")
            self.assertEqual(led["agent_events_from"], "2026-12-01T10:01:00Z")
            self.assertEqual(led["agent_events_to"], "2026-12-01T10:06:40Z")
            self.assertEqual(led["maintain_calls"], 3)
            self.assertEqual(led["maintain_distinct_batches"], 2)
            self.assertEqual(led["update_batches"], 4)
            # Stopped with formal_writes_started=True MUST NOT count as applied!
            self.assertEqual(led["update_batches_applied"], 2)
            self.assertEqual(led["update_batches_repair"], 1)
            self.assertEqual(led["update_batches_other"], 1)
            self.assertEqual(led["root_overview_applies"], 1)
            self.assertEqual(led["database_bootstraps"], 1)
            # last_chain_chunks is 2 (not max_chunk_count=4), and not_provided did not clobber pass!
            self.assertEqual(led["overview"]["last_chain_id"], "chain-final")
            self.assertEqual(led["overview"]["last_chain_chunks"], 2)
            self.assertEqual(led["overview"]["max_chunk_count"], 4)
            self.assertEqual(led["overview"]["attestation_result"], "pass")
            self.assertTrue(led["overview"]["challenge_passed"])

            diff_map = {item["metric"]: item for item in summary["diff_from_previous"]}
            self.assertEqual(diff_map["ledger.maintain_calls"]["delta"], -2)
            self.assertEqual(diff_map["verify.total_entry_count"]["delta"], 5)
            self.assertTrue(out_path.is_file())

    def test_day2_ledger_baseline_isolates_prior_history(self):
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
                source=str(source),
                label="d2-bl",
                dir_name="active-slot",
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="day2",
                work=str(work),
                runner=_make_day2_init_runner(),
            )
            report = pathlib.Path(d2["report_path"])
            report.write_text("# No session yet\n", encoding="utf-8")

            # Immediately collect with zero host session: MUST report 0 events after baseline.
            s0 = hosttest.collect_hosttest(
                repo=d2["repo_dir"],
                report=str(report),
                binary=d2["kit_binary"],
                runner=self._fake_runner(self._sample_verify(True), self._sample_check(True)),
            )
            led0 = s0["measured"]["ledger"]
            self.assertTrue(led0["baseline"]["applied"])
            self.assertGreater(led0["baseline"]["line_count"], 0)
            self.assertEqual(led0["total_events"], 0)
            self.assertEqual(led0["maintain_calls"], 0)

            # Now append one day2 maintain + delta overview event and collect again.
            with open(pathlib.Path(d2["repo_dir"]) / ".aoci" / "ledger.jsonl", "a", encoding="utf-8") as fh:
                fh.write(json.dumps({
                    "ts": "2026-12-02T01:00:00Z", "op": "maintain", "source": "agent", "batch_id": "d2-b1", "result": "ok",
                }) + "\n")
                fh.write(json.dumps({
                    "ts": "2026-12-02T01:01:00Z", "op": "overview", "source": "agent", "delivery_mode": "delta", "chunk_count": 1, "result": "ok",
                }) + "\n")
            s1 = hosttest.collect_hosttest(
                repo=d2["repo_dir"],
                report=str(report),
                binary=d2["kit_binary"],
                runner=self._fake_runner(self._sample_verify(True), self._sample_check(True)),
            )
            led1 = s1["measured"]["ledger"]
            self.assertEqual(led1["total_events"], 2)
            self.assertEqual(led1["maintain_calls"], 1)
            self.assertEqual(led1["maintain_distinct_batches"], 1)
            self.assertEqual(led1["overview"]["delta_events"], 1)
            self.assertEqual(led1["overview"]["last_chain_chunks"], 1)

    def test_collect_refuses_aoci_symlinks_and_preserves_regular_symlinks(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            repo = root / "tested-repo"
            _init_sample_repo(repo)
            self._write_synthetic_ledger(repo)
            report = root / "report.md"
            report.write_text("# Report\n", encoding="utf-8")
            runner = self._fake_runner(self._sample_verify(True), self._sample_check(True))

            # Locks mutation 5: regular dangling non-AOCI symlink MUST survive collect's temp copy
            # (shutil.copytree with symlinks=False fails on dangling symlinks).
            try:
                os.symlink("/nonexistent/dangling/target", str(repo / "dangling-doc-link"))
            except (OSError, NotImplementedError):
                self.skipTest("symlinks are not permitted in this environment")

            s_ok = hosttest.collect_hosttest(
                repo=str(repo),
                report=str(report),
                binary="/fake/aoci",
                runner=runner,
                tmp_dir=str(root / "custom-tmp"),
            )
            self.assertTrue(s_ok["measured"]["verify"]["governance_aligned"])

            # Item 8: symlink inside .aoci MUST be refused.
            ext_ledger = root / "ext-ledger.jsonl"
            ext_ledger.write_text('{"ts":"2026-12-01T00:00:00Z","op":"scan"}\n', encoding="utf-8")
            (repo / ".aoci" / "ledger.jsonl").unlink()
            os.symlink(str(ext_ledger), str(repo / ".aoci" / "ledger.jsonl"))
            with self.assertRaises(ValueError):
                hosttest.collect_hosttest(repo=str(repo), report=str(report), binary="/fake/aoci", runner=runner)

            # Item 8: .aoci directory itself as symlink MUST be refused.
            repo2 = root / "tested-repo-2"
            repo2.mkdir()
            ext_aoci = root / "ext-aoci"
            ext_aoci.mkdir()
            os.symlink(str(ext_aoci), str(repo2 / ".aoci"), target_is_directory=True)
            with self.assertRaises(ValueError):
                hosttest.collect_hosttest(repo=str(repo2), report=str(report), binary="/fake/aoci", runner=runner)

            # Item 8: symlink aoci.txt MUST be refused.
            repo3 = root / "tested-repo-3"
            repo3.mkdir()
            (repo3 / ".aoci").mkdir()
            os.symlink(str(ext_ledger), str(repo3 / "aoci.txt"))
            with self.assertRaises(ValueError):
                hosttest.collect_hosttest(repo=str(repo3), report=str(report), binary="/fake/aoci", runner=runner)

    def test_parse_report_edge_cases_and_last_block_wins(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)

            # Locks mutation 4: two valid blocks -> LAST one MUST win.
            two_blocks = root / "two.md"
            two_blocks.write_text(
                "\ufeff# Report\n\n```json\n"
                + json.dumps(_make_valid_reported(model="first-model"))
                + "\n```\n\n```json\n"
                + json.dumps(_make_valid_reported(model="second-model"))
                + "\n```\n",
                encoding="utf-8",
            )
            rep, meta = hosttest.parse_report_result(str(two_blocks))
            self.assertEqual(meta["status"], "ok")
            self.assertEqual(rep["model"], "second-model")

            # Unfilled template alone -> template_unfilled.
            tmpl_only = root / "tmpl.md"
            tmpl_only.write_text(
                "```json\n" + json.dumps(hosttest.RESULT_TEMPLATE) + "\n```\n",
                encoding="utf-8",
            )
            _, meta_tmpl = hosttest.parse_report_result(str(tmpl_only))
            self.assertEqual(meta_tmpl["status"], "template_unfilled")

            # Real block BEFORE quoted unfilled template -> real block still wins!
            real_then_tmpl = root / "real-then-tmpl.md"
            real_then_tmpl.write_text(
                "```json\n"
                + json.dumps(_make_valid_reported(model="real-model"))
                + "\n```\n\n````markdown\n```json\n"
                + json.dumps(hosttest.RESULT_TEMPLATE)
                + "\n```\n````\n",
                encoding="utf-8",
            )
            rep_rt, meta_rt = hosttest.parse_report_result(str(real_then_tmpl))
            self.assertEqual(meta_rt["status"], "ok")
            self.assertEqual(rep_rt["model"], "real-model")

            # Nested fence with fake JSON inside ````markdown is NOT parsed as a JSON block.
            nested_only = root / "nested.md"
            nested_only.write_text(
                "````markdown\n```json\n"
                + json.dumps(_make_valid_reported(model="quoted-only"))
                + "\n```\n````\n",
                encoding="utf-8",
            )
            rep_nested, meta_nested = hosttest.parse_report_result(str(nested_only))
            self.assertIsNone(rep_nested)
            self.assertEqual(meta_nested["status"], "missing_result_block")

            # Unclosed fence -> unclosed_fence.
            unclosed = root / "unclosed.md"
            unclosed.write_text(
                '```json\n{"version": "hosttest-result/v1", "model": "x"}\n',
                encoding="utf-8",
            )
            _, meta_unclosed = hosttest.parse_report_result(str(unclosed))
            self.assertEqual(meta_unclosed["status"], "unclosed_fence")

            # Unsupported version -> unsupported_version.
            v2 = root / "v2.md"
            v2.write_text('```json\n{"version": "hosttest-result/v2"}\n```\n', encoding="utf-8")
            _, meta_v2 = hosttest.parse_report_result(str(v2))
            self.assertEqual(meta_v2["status"], "unsupported_version")

            # Deeply nested JSON triggering RecursionError -> handled cleanly as invalid_json.
            deep = root / "deep.md"
            deep.write_text('```json\n{"version": "hosttest-result/v1"}\n```\n', encoding="utf-8")
            with mock.patch("hosttest.json.loads", side_effect=RecursionError("maximum recursion depth exceeded")):
                rep_deep, meta_deep = hosttest.parse_report_result(str(deep))
            self.assertIsNone(rep_deep)
            self.assertEqual(meta_deep["status"], "invalid_json")
            self.assertIn("recursion", meta_deep["error"].lower())

    def test_collect_validation_out_inside_repo_previous_early_and_strict_mode(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            repo = root / "isolated"
            self._write_synthetic_ledger(repo)
            report = root / "report.md"
            report.write_text("# No block\n", encoding="utf-8")
            runner = self._fake_runner(self._sample_verify(True), self._sample_check(True))

            # --out inside --repo MUST be refused.
            with self.assertRaises(ValueError):
                hosttest.collect_hosttest(
                    repo=str(repo),
                    report=str(report),
                    binary="/fake/aoci",
                    out=str(repo / "summary.json"),
                    runner=runner,
                )

            # Malformed --previous MUST fail up front BEFORE running verify/check.
            bad_prev = root / "bad-prev.json"
            bad_prev.write_text("[1, 2, 3]\n", encoding="utf-8")
            runner_called = []

            def fail_if_called(cmd, cwd=None):
                runner_called.append(cmd)
                return 0, "{}", ""

            with self.assertRaises(ValueError):
                hosttest.collect_hosttest(
                    repo=str(repo),
                    report=str(report),
                    binary="/fake/aoci",
                    previous=str(bad_prev),
                    runner=fail_if_called,
                )
            self.assertEqual(runner_called, [])

            # Non-dict shapes inside --previous MUST not crash diff_summaries.
            weird_prev = {"measured": "not-a-dict", "reported": "not-a-dict", "mismatches": "nope"}
            changes = hosttest.diff_summaries(weird_prev, {"measured": {"verify": {"volume_count": 3}}})
            self.assertTrue(any(c["metric"] == "verify.volume_count" for c in changes))

            # --strict exits 1 when report block is missing.
            fake_bin = root / "aoci"
            fake_bin.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            with mock.patch.object(hosttest, "collect_hosttest", return_value={
                "version": hosttest.SUMMARY_VERSION,
                "excluded_sensitive_files": [],
                "measured": {
                    "ledger": {"baseline": {"applied": False}, "total_events": 0, "maintain_calls": 0, "maintain_distinct_batches": 0, "update_batches": 0},
                    "verify": {"governance_aligned": True, "total_entry_count": 1, "volume_count": 1},
                    "check": {"ok": True},
                },
                "reported": None,
                "report_parse": {"status": "missing_result_block", "error": "missing", "warnings": []},
                "mismatches": [],
            }), contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                rc = hosttest.main([
                    "collect",
                    f"--repo={repo}",
                    f"--report={report}",
                    f"--binary={fake_bin}",
                    "--strict",
                ])
            self.assertEqual(rc, 1)

    def test_collect_flags_mismatches_and_leaves_repo_byte_for_byte_unchanged(self):
        def snapshot_tree(base):
            digest_map = {}
            for dirpath, dirnames, filenames in os.walk(base):
                dirnames.sort()
                for name in sorted(filenames):
                    full = pathlib.Path(dirpath) / name
                    rel = full.relative_to(base).as_posix()
                    digest_map[rel] = hashlib.sha256(full.read_bytes()).hexdigest()
            return digest_map

        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            repo = root / "tested-repo"
            _init_sample_repo(repo)
            self._write_synthetic_ledger(repo)

            report = root / "report.md"
            report.write_text(
                "```json\n"
                + json.dumps(_make_valid_reported(chunks=9, challenge_passed=False, aligned=True, check_ok=True))
                + "\n```\n",
                encoding="utf-8",
            )
            before = snapshot_tree(repo)
            seen_repo_args = []

            def mutating_runner(cmd, cwd=None):
                target_repo = pathlib.Path(cmd[cmd.index("--repo") + 1])
                seen_repo_args.append(target_repo)
                with open(target_repo / ".aoci" / "ledger.jsonl", "a", encoding="utf-8") as fh:
                    fh.write(json.dumps({"ts": "2099-01-01T00:00:00Z", "op": "verify", "duration_ms": 999}) + "\n")
                (target_repo / ".aoci" / "verify-history.jsonl").write_text('{"written":true}\n', encoding="utf-8")
                if "verify" in cmd:
                    return 1, json.dumps(self._sample_verify(False)), ""
                return 1, json.dumps(self._sample_check(False)), ""

            summary = hosttest.collect_hosttest(
                repo=str(repo),
                report=str(report),
                binary="/fake/aoci",
                runner=mutating_runner,
            )

            self.assertEqual(before, snapshot_tree(repo))
            self.assertEqual(len(seen_repo_args), 2)
            for seen in seen_repo_args:
                self.assertNotEqual(os.path.abspath(str(seen)), os.path.abspath(str(repo)))
                self.assertFalse(seen.exists())
            fields = {item["field"] for item in summary["mismatches"]}
            self.assertEqual(
                fields,
                {"final.verify_aligned", "final.check_passed", "overview.chunks", "overview.challenge_passed"},
            )


if __name__ == "__main__":
    unittest.main()

"""Deterministic unit tests for scripts/blackbox/hosttest.py.

Runs without a real aoci binary by injecting a fake command runner (and uses
only standard-library facilities so Linux, macOS, and Windows CI all run it).
"""
import builtins
import hashlib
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


def _init_sample_repo(repo_dir):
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
    _git(repo_dir, "add", "-A")
    _git(repo_dir, "commit", "-m", "initial commit with pre-existing AOCI assets")

    # Add untracked runtime assets to verify day2 preserves them too.
    (repo_dir / ".aoci" / "ledger.jsonl").write_text(
        json.dumps({"ts": "2026-12-01T00:00:00Z", "op": "scan", "duration_ms": 12}) + "\n",
        encoding="utf-8",
    )
    (repo_dir / ".mcp.json").write_text('{"mcpServers":{"aoci":{"command":"aoci"}}}\n', encoding="utf-8")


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

                    # Fenced result schema must be valid JSON containing all required keys.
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
                    self.assertEqual(
                        set(parsed["frictions"][0].keys()),
                        {"step", "quote", "kind_guess"},
                    )
                    self.assertEqual(
                        set(parsed["overview"].keys()),
                        {"chunks", "truncated", "challenge_passed", "cognition_level_state"},
                    )
                    self.assertEqual(
                        set(parsed["final"].keys()),
                        {"verify_aligned", "check_passed"},
                    )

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
    def test_first_build_cleans_aoci_assets_while_day2_preserves_them(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source = root / "src-repo"
            _init_sample_repo(source)

            fake_bin = root / "aoci"
            fake_bin.write_text("binary-bytes", encoding="utf-8")
            fake_readme = root / "README.en.md"
            fake_readme.write_text("# Release README\n", encoding="utf-8")

            # first-build: clones without hardlinks, strips remotes, cleans AOCI assets.
            fb_info = hosttest.prepare_hosttest(
                source=str(source),
                label="fb-run",
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="first-build",
                work=str(root / "work"),
                locale="en-US",
            )
            fb_repo = pathlib.Path(fb_info["repo_dir"])
            self.assertEqual(_git(fb_repo, "remote").strip(), "")
            self.assertFalse((fb_repo / ".aoci").exists())
            self.assertFalse((fb_repo / "aoci.txt").exists())
            self.assertFalse((fb_repo / "aoci.code.txt").exists())
            self.assertFalse((fb_repo / ".mcp.json").exists())
            agents_after = (fb_repo / "AGENTS.md").read_text(encoding="utf-8")
            self.assertIn("Keep code clean.", agents_after)
            self.assertNotIn("<!-- aoci:begin -->", agents_after)
            self.assertEqual(_git(fb_repo, "status", "--porcelain").strip(), "")
            self.assertTrue(pathlib.Path(fb_info["kit_binary"]).is_file())
            self.assertTrue(pathlib.Path(fb_info["kit_readme"]).is_file())
            # Report path must live outside the isolated repository directory.
            self.assertNotIn(str(fb_repo) + os.sep, fb_info["report_path"])

            # day2: copies full directory, preserves AOCI assets, strips remotes.
            task_file = root / "day2-task.txt"
            task_file.write_text("Refactor hello printer to greet by name.\n", encoding="utf-8")
            d2_info = hosttest.prepare_hosttest(
                source=str(source),
                label="d2-run",
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="day2",
                work=str(root / "work"),
                locale="zh-CN",
                task_file=str(task_file),
            )
            d2_repo = pathlib.Path(d2_info["repo_dir"])
            self.assertEqual(_git(d2_repo, "remote").strip(), "")
            self.assertTrue((d2_repo / ".aoci" / "config.json").is_file())
            self.assertTrue((d2_repo / ".aoci" / "ledger.jsonl").is_file())
            self.assertTrue((d2_repo / "aoci.txt").is_file())
            self.assertTrue((d2_repo / "aoci.code.txt").is_file())
            self.assertTrue((d2_repo / ".mcp.json").is_file())
            self.assertIn("<!-- aoci:begin -->", (d2_repo / "AGENTS.md").read_text(encoding="utf-8"))
            self.assertIn(
                "Refactor hello printer to greet by name.",
                pathlib.Path(d2_info["task_path"]).read_text(encoding="utf-8"),
            )

            # Source repository remains untouched (including its remote).
            self.assertEqual(_git(source, "remote").strip(), "origin")

    def test_prepare_host_claude_vs_agy_artifact_and_prompt_differences(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source = root / "src-repo"
            _init_sample_repo(source)

            fake_bin = root / "aoci"
            fake_bin.write_text("binary-bytes", encoding="utf-8")
            fake_readme = root / "README.md"
            fake_readme.write_text("# Release README\n", encoding="utf-8")

            # Default host=claude: no AGY plugin files staged.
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
            claude_task = pathlib.Path(claude_info["task_path"]).read_text(encoding="utf-8")
            self.assertIn("restart/reload", claude_task)
            self.assertNotIn(".agents/plugins/aoci", claude_task)

            # host=agy (en-US and zh-CN): stages workspace plugin with explicit --repo,
            # kit binary path, unique server name, clean git status, and AGY human-step text.
            agy_en = hosttest.prepare_hosttest(
                source=str(source),
                label="Run_AGY_One",
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="first-build",
                work=str(root / "work"),
                locale="en-US",
                host="agy",
            )
            agy_zh = hosttest.prepare_hosttest(
                source=str(source),
                label="Run_AGY_Two",
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="first-build",
                work=str(root / "work"),
                locale="zh-CN",
                host="agy",
            )

            for info, expected_phrase in (
                (agy_en, "fresh AGY conversation"),
                (agy_zh, "新开 AGY 会话"),
            ):
                repo = pathlib.Path(info["repo_dir"])
                plugin_dir = repo / ".agents" / "plugins" / "aoci"
                plugin_json = json.loads((plugin_dir / "plugin.json").read_text(encoding="utf-8"))
                mcp_cfg = json.loads((plugin_dir / "mcp_config.json").read_text(encoding="utf-8"))

                self.assertEqual(info["host"], "agy")
                self.assertEqual(plugin_json["name"], info["agy_plugin"]["server_name"])
                self.assertIn("not an AOCI product feature", plugin_json["description"])

                servers = mcp_cfg["mcpServers"]
                self.assertEqual(list(servers.keys()), [info["agy_plugin"]["server_name"]])
                srv = servers[info["agy_plugin"]["server_name"]]
                self.assertEqual(srv["command"], os.path.abspath(info["kit_binary"]))
                self.assertEqual(srv["args"], ["--repo", os.path.abspath(info["repo_dir"]), "mcp"])
                # Harness plugin is excluded via .git/info/exclude so git status stays clean.
                self.assertEqual(_git(repo, "status", "--porcelain").strip(), "")

                task_text = pathlib.Path(info["task_path"]).read_text(encoding="utf-8")
                self.assertIn(expected_phrase, task_text)
                self.assertIn(".agents/plugins/aoci", task_text)

            self.assertNotEqual(
                agy_en["agy_plugin"]["server_name"],
                agy_zh["agy_plugin"]["server_name"],
            )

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

            # 1) Default behavior unchanged: dir_name omitted -> repo_dir == <work>/<label>.
            default_info = hosttest.prepare_hosttest(
                source=str(source),
                label="rc9-default",
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="first-build",
                work=str(work),
                locale="en-US",
            )
            self.assertEqual(default_info["repo_dir"], os.path.abspath(str(work / "rc9-default")))
            self.assertEqual(default_info["kit_dir"], os.path.abspath(str(work / "rc9-default-kit")))
            self.assertEqual(default_info["task_path"], os.path.abspath(str(work / "task-rc9-default.md")))
            self.assertEqual(default_info["report_path"], os.path.abspath(str(work / "report-rc9-default.md")))

            # 2) Split naming: repo under <work>/<dir-name>, kit/task/report still named by --label.
            split_info = hosttest.prepare_hosttest(
                source=str(source),
                label="rc9-ruoyi",
                dir_name="active",
                binary=str(fake_bin),
                readme=str(fake_readme),
                scenario="first-build",
                work=str(work),
                locale="en-US",
                host="agy",
            )
            expected_slot = os.path.abspath(str(work / "active"))
            self.assertEqual(split_info["repo_dir"], expected_slot)
            self.assertEqual(split_info["kit_dir"], os.path.abspath(str(work / "rc9-ruoyi-kit")))
            self.assertEqual(split_info["task_path"], os.path.abspath(str(work / "task-rc9-ruoyi.md")))
            self.assertEqual(split_info["report_path"], os.path.abspath(str(work / "report-rc9-ruoyi.md")))
            task_text = pathlib.Path(split_info["task_path"]).read_text(encoding="utf-8")
            self.assertIn(f"It MUST equal `{expected_slot}`", task_text)
            mcp_cfg = json.loads(
                (pathlib.Path(expected_slot) / ".agents" / "plugins" / "aoci" / "mcp_config.json").read_text(encoding="utf-8")
            )
            self.assertEqual(
                mcp_cfg["mcpServers"]["aoci-hosttest-rc9-ruoyi"]["args"],
                ["--repo", expected_slot, "mcp"],
            )

            # 3) Existing target fails without --replace and preserves prior contents.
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
                    locale="en-US",
                )
            self.assertTrue(sentinel.is_file())

            # 4) Passing --replace removes the old slot cleanly and creates a fresh copy.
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
            self.assertTrue((pathlib.Path(expected_slot) / "main.py").is_file())
            self.assertIn(
                f"输出必须是 `{expected_slot}`",
                pathlib.Path(replaced["task_path"]).read_text(encoding="utf-8"),
            )

            # CLI stdout must also print the actual <work>/<dir-name> directory.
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

            # Guard 1: Target outside --work is refused (both via helper and --dir-name).
            with self.assertRaises(ValueError):
                hosttest.safe_remove_replace_target(str(work), str(outside))
            with self.assertRaises(ValueError):
                hosttest.prepare_hosttest(
                    source=str(source),
                    label="esc",
                    dir_name="../outside-precious",
                    replace=True,
                    binary=str(fake_bin),
                    readme=str(fake_readme),
                    scenario="first-build",
                    work=str(work),
                )
            self.assertTrue((outside / "precious.txt").is_file())

            # Guard 2: Target equal to --work itself is refused (both via helper and --dir-name=".").
            with self.assertRaises(ValueError):
                hosttest.safe_remove_replace_target(str(work), str(work))
            with self.assertRaises(ValueError):
                hosttest.prepare_hosttest(
                    source=str(source),
                    label="dot",
                    dir_name=".",
                    replace=True,
                    binary=str(fake_bin),
                    readme=str(fake_readme),
                    scenario="first-build",
                    work=str(work),
                )
            self.assertTrue((work / "keep.txt").is_file())

            # Guard 3: Target that is a symlink is refused without deleting link or target.
            link_slot = work / "symlink-slot"
            try:
                os.symlink(str(outside), str(link_slot), target_is_directory=True)
            except (OSError, NotImplementedError):
                self.skipTest("symlinks are not permitted in this environment")

            with self.assertRaises(ValueError):
                hosttest.safe_remove_replace_target(str(work), str(link_slot))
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
            self.assertTrue(os.path.islink(str(link_slot)))
            self.assertTrue((outside / "precious.txt").is_file())


class HosttestCollectTests(unittest.TestCase):
    @staticmethod
    def _write_synthetic_ledger(repo_dir):
        aoci_dir = repo_dir / ".aoci"
        aoci_dir.mkdir(parents=True, exist_ok=True)
        events = [
            {"ts": "2026-12-01T10:00:00Z", "op": "scan", "duration_ms": 150, "paths_count": 42, "result": "ok"},
            {"ts": "2026-12-01T10:01:00Z", "op": "maintain", "duration_ms": 80, "paths_count": 20, "result": "repair_required"},
            {"ts": "2026-12-01T10:02:00Z", "op": "update_entries_batch", "duration_ms": 120, "result": "repair_required", "formal_writes_started": False},
            {"ts": "2026-12-01T10:03:00Z", "op": "update_entries_batch", "duration_ms": 200, "result": "ok", "formal_writes_started": True},
            {"ts": "2026-12-01T10:04:00Z", "op": "maintain", "duration_ms": 100, "paths_count": 22, "result": "repair_required"},
            {"ts": "2026-12-01T10:05:00Z", "op": "update_entries_batch", "duration_ms": 180, "result": "ok", "formal_writes_started": True},
            {"ts": "2026-12-01T10:06:00Z", "op": "overview", "duration_ms": 90, "delivery_mode": "chunked_full", "chunk_count": 2, "chunk_index": 1, "result": "ok"},
            {"ts": "2026-12-01T10:06:05Z", "op": "overview", "duration_ms": 110, "delivery_mode": "chunked_full", "chunk_count": 2, "chunk_index": 2, "result": "ok"},
            {"ts": "2026-12-01T10:06:30Z", "op": "overview_attestation_scored", "result": "pass"},
            "not valid json at all",
            {"ts": "2026-12-01T10:07:00Z", "op": "verify", "duration_ms": 50, "result": "ok"},
        ]
        lines = [row if isinstance(row, str) else json.dumps(row) for row in events]
        (aoci_dir / "ledger.jsonl").write_text("\n".join(lines) + "\n", encoding="utf-8")

    @staticmethod
    def _fake_runner(verify_payload, check_payload, verify_rc=0, check_rc=0, mutate_ledger_repo=None):
        def runner(cmd, cwd=None):
            if "verify" in cmd:
                if mutate_ledger_repo is not None:
                    with open(mutate_ledger_repo / ".aoci" / "ledger.jsonl", "a", encoding="utf-8") as fh:
                        fh.write(json.dumps({
                            "ts": "2099-01-01T00:00:00Z",
                            "op": "verify",
                            "duration_ms": 9999,
                            "result": "ok",
                        }) + "\n")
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

    def test_collect_produces_expected_summary_and_diffs_against_previous(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            repo = root / "isolated"
            self._write_synthetic_ledger(repo)

            reported_obj = {
                "version": "hosttest-result/v1",
                "host": "TestHost 1.0",
                "model": "test-model",
                "started_at": "2026-12-01T10:00:00Z",
                "ended_at": "2026-12-01T10:07:00Z",
                "sessions": 2,
                "human_interventions": ["restart after init"],
                "frictions": [
                    {"step": "init", "quote": "MCP not loaded yet", "kind_guess": "ux"}
                ],
                "overview": {
                    "chunks": 2,
                    "truncated": False,
                    "challenge_passed": True,
                    "cognition_level_state": "cognition_governed",
                },
                "final": {
                    "verify_aligned": True,
                    "check_passed": True,
                },
            }
            report = root / "report.md"
            report.write_text(
                "# Host Report\n\nSummary text.\n\n```json\n"
                + json.dumps(reported_obj, indent=2)
                + "\n```\n",
                encoding="utf-8",
            )

            prev = root / "prev-summary.json"
            prev.write_text(
                json.dumps({
                    "version": "hosttest-summary/v1",
                    "measured": {
                        "ledger": {
                            "maintain_rounds": 4,
                            "update_batches": 5,
                            "update_batches_applied": 4,
                            "update_batches_repair": 1,
                            "operations": {"maintain": {"count": 4, "median_ms": 120, "p90_ms": 150}},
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
            # Fake runner intentionally appends a verify event to ledger.jsonl to prove
            # collect reads the ledger BEFORE running verify/check.
            summary = hosttest.collect_hosttest(
                repo=str(repo),
                report=str(report),
                binary="/fake/aoci",
                previous=str(prev),
                out=str(out_path),
                runner=self._fake_runner(
                    self._sample_verify(aligned=True),
                    self._sample_check(ok=True),
                    mutate_ledger_repo=repo,
                ),
            )

            self.assertEqual(summary["version"], "hosttest-summary/v1")
            self.assertEqual(summary["report_parse"]["status"], "ok")
            self.assertEqual(summary["mismatches"], [])
            self.assertEqual(summary["reported"]["model"], "test-model")

            led = summary["measured"]["ledger"]
            self.assertEqual(led["events_from"], "2026-12-01T10:00:00Z")
            self.assertEqual(led["events_to"], "2026-12-01T10:07:00Z")
            self.assertEqual(led["index_sources"], 42)
            self.assertEqual(led["maintain_rounds"], 2)
            self.assertEqual(led["update_batches"], 3)
            self.assertEqual(led["update_batches_applied"], 2)
            self.assertEqual(led["update_batches_repair"], 1)
            self.assertEqual(led["unreadable_lines"], 1)
            self.assertEqual(led["operations"]["verify"]["count"], 1)
            self.assertEqual(led["operations"]["maintain"]["median_ms"], 100)
            self.assertEqual(led["operations"]["maintain"]["p90_ms"], 100)

            ver = summary["measured"]["verify"]
            self.assertTrue(ver["governance_aligned"])
            self.assertEqual(ver["code_entry_count"], 40)
            self.assertEqual(ver["database_entry_count"], 5)
            self.assertEqual(ver["total_entry_count"], 45)
            self.assertEqual(ver["volume_count"], 3)
            self.assertTrue(summary["measured"]["check"]["ok"])

            diff_map = {item["metric"]: item for item in summary["diff_from_previous"]}
            self.assertEqual(diff_map["ledger.maintain_rounds"]["delta"], -2)
            self.assertEqual(diff_map["verify.total_entry_count"]["delta"], 5)
            self.assertEqual(diff_map["reported.frictions_count"]["delta"], -1)
            self.assertTrue(out_path.is_file())

    def test_collect_flags_mismatches_between_measured_and_reported(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            repo = root / "isolated"
            self._write_synthetic_ledger(repo)
            report = root / "report.md"
            report.write_text(
                "```json\n"
                + json.dumps({
                    "version": "hosttest-result/v1",
                    "host": "TestHost",
                    "model": "test-model",
                    "started_at": "2026-12-01T10:00:00Z",
                    "ended_at": "2026-12-01T10:07:00Z",
                    "sessions": 1,
                    "human_interventions": [],
                    "frictions": [],
                    "overview": {
                        "chunks": 9,
                        "truncated": False,
                        "challenge_passed": False,
                        "cognition_level_state": "cognition_governed",
                    },
                    "final": {"verify_aligned": True, "check_passed": True},
                })
                + "\n```\n",
                encoding="utf-8",
            )
            summary = hosttest.collect_hosttest(
                repo=str(repo),
                report=str(report),
                binary="/fake/aoci",
                runner=self._fake_runner(
                    self._sample_verify(aligned=False),
                    self._sample_check(ok=False),
                    verify_rc=1,
                    check_rc=1,
                ),
            )
            fields = {item["field"] for item in summary["mismatches"]}
            self.assertEqual(
                fields,
                {"final.verify_aligned", "final.check_passed", "overview.chunks", "overview.challenge_passed"},
            )

    def test_collect_reports_missing_and_broken_result_blocks_without_crashing(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            repo = root / "isolated"
            self._write_synthetic_ledger(repo)
            runner = self._fake_runner(self._sample_verify(True), self._sample_check(True))

            # 1) Legacy free-form report with no result block.
            no_block = root / "report-legacy.md"
            no_block.write_text("# Old Report\n\nAll good, no JSON block.\n", encoding="utf-8")
            s1 = hosttest.collect_hosttest(repo=str(repo), report=str(no_block), binary="/fake/aoci", runner=runner)
            self.assertIsNone(s1["reported"])
            self.assertEqual(s1["report_parse"]["status"], "missing_result_block")
            self.assertIn("hosttest-result/v1", s1["report_parse"]["error"])
            self.assertTrue(s1["measured"]["verify"]["governance_aligned"])

            # 2) Broken JSON inside fenced block mentioning hosttest-result/v1.
            broken = root / "report-broken.md"
            broken.write_text(
                '# Broken\n\n```json\n{"version": "hosttest-result/v1", "host": }\n```\n',
                encoding="utf-8",
            )
            s2 = hosttest.collect_hosttest(repo=str(repo), report=str(broken), binary="/fake/aoci", runner=runner)
            self.assertIsNone(s2["reported"])
            self.assertEqual(s2["report_parse"]["status"], "invalid_json")
            self.assertIn("invalid JSON", s2["report_parse"]["error"])
            self.assertTrue(s2["measured"]["check"]["ok"])

            # 3) Missing report file.
            s3 = hosttest.collect_hosttest(
                repo=str(repo),
                report=str(root / "does-not-exist.md"),
                binary="/fake/aoci",
                runner=runner,
            )
            self.assertIsNone(s3["reported"])
            self.assertEqual(s3["report_parse"]["status"], "missing_report_file")

    def test_collect_leaves_source_repo_byte_for_byte_unchanged(self):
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
            report.write_text("# Legacy report without result block\n", encoding="utf-8")

            before = snapshot_tree(repo)
            seen_repo_args = []

            def mutating_runner(cmd, cwd=None):
                repo_idx = cmd.index("--repo") + 1
                target_repo = pathlib.Path(cmd[repo_idx])
                seen_repo_args.append(target_repo)
                # Simulate real `aoci verify`/`check` appending to Ledger and Verify History.
                with open(target_repo / ".aoci" / "ledger.jsonl", "a", encoding="utf-8") as fh:
                    fh.write(json.dumps({
                        "ts": "2099-01-01T00:00:00Z",
                        "op": "verify" if "verify" in cmd else "check",
                        "duration_ms": 999,
                    }) + "\n")
                (target_repo / ".aoci" / "verify-history.jsonl").write_text('{"written":true}\n', encoding="utf-8")
                if "verify" in cmd:
                    return 0, json.dumps(self._sample_verify(True)), ""
                if "check" in cmd:
                    return 0, json.dumps(self._sample_check(True)), ""
                raise AssertionError(f"unexpected command: {cmd}")

            summary = hosttest.collect_hosttest(
                repo=str(repo),
                report=str(report),
                binary="/fake/aoci",
                runner=mutating_runner,
            )

            after = snapshot_tree(repo)
            self.assertEqual(before, after)
            self.assertEqual(summary["repo"], os.path.abspath(str(repo)))
            self.assertEqual(len(seen_repo_args), 2)
            for seen in seen_repo_args:
                self.assertNotEqual(os.path.abspath(str(seen)), os.path.abspath(str(repo)))
                self.assertFalse(seen.exists(), "temporary copy should be removed after collect")


if __name__ == "__main__":
    unittest.main()

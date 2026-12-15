"""Offline unit tests for scripts/blackbox/perf_scale.py.

Requires no built `aoci` binary and avoids POSIX-only primitives (symlinks,
os.kill, /proc) so the suite passes identically on Linux, macOS, and Windows.
"""
import io
import json
import os
from pathlib import Path
import sys
import tempfile
from contextlib import redirect_stderr, redirect_stdout
import unittest

HERE = str(Path(__file__).resolve().parent)
if HERE not in sys.path:
    sys.path.insert(0, HERE)

import perf_scale as PS


def _sample_checkpoint(
    cp_label="1000",
    actual_entries=1000,
    is_all=False,
    ov=(0.40, 0.38),
    ver=(0.60, 0.58),
    st=(0.50, 0.48),
    mt=(0.42, 0.40),
    upd=(2.00, 2.10),
    det_counts=None,
):
    return {
        "checkpoint_label": cp_label,
        "target_entries": actual_entries,
        "actual_entries": actual_entries,
        "is_all": is_all,
        "rescan_s": 0.5,
        "load_1m": 1.25,
        "asset_bytes": {
            "aoci.code.txt": 120000,
            ".aoci/baseline.json": 900000,
            ".aoci/fingerprints.json": 950000,
        },
        "maintain_idle_aligned": is_all,
        "timings": {
            "overview_check_only_s": list(ov),
            "verify_json_s": list(ver),
            "status_s": list(st),
            "maintain_noarg_s": list(mt),
            "update_maintain_s": [0.40, 0.41],
            "update_entry_s": list(upd),
        },
        "update_rounds": [
            {"round": 1, "mode": "missing", "batch_size": 47, "maintain_s": 0.40, "update_s": upd[0], "status": "applied", "applied": 47},
            {"round": 2, "mode": "missing", "batch_size": 47, "maintain_s": 0.41, "update_s": upd[1], "status": "applied", "applied": 47},
        ],
        "git_counts": None,
        "deterministic_counts": dict(det_counts or {}),
    }


def _sample_report(label="rc9", runs=None):
    if runs is None:
        runs = [
            {
                "num_repos": 50,
                "total_files": 6000,
                "fixture": {"total_files": 6000, "num_repos": 50, "tree_sha256": "a" * 64},
                "init_scan": {"init_s": 1.0, "scan_s": 1.2, "fingerprint_count": 6002, "load_1m": 1.25},
                "checkpoints": [
                    _sample_checkpoint(
                        cp_label="1000",
                        actual_entries=1000,
                        det_counts={
                            "git_overview_check_only": 201,
                            "git_verify_json": 201,
                            "git_status": 201,
                            "git_maintain_noarg": 201,
                            "git_update_entry": 602,
                            "update_full_volume_parses": 150,
                        },
                    ),
                    _sample_checkpoint(
                        cp_label="all",
                        actual_entries=6002,
                        is_all=True,
                        ov=(0.65, 0.60),
                        upd=(3.40, 3.50),
                        det_counts={
                            "git_overview_check_only": 201,
                            "git_verify_json": 201,
                            "git_status": 201,
                            "git_maintain_noarg": 201,
                            "git_update_entry": 602,
                            "update_full_volume_parses": 48,
                        },
                    ),
                ],
            }
        ]
    return {
        "version": PS.REPORT_VERSION,
        "methodology": PS.METHODOLOGY,
        "methodology_note": PS.METHODOLOGY_NOTE,
        "label": label,
        "binary": "/bin/aoci",
        "binary_version": f"aoci version {label}",
        "started_utc": "2025-01-01T00:00:00Z",
        "platform": {"system": "Linux", "machine": "x86_64", "python": "3.12.0", "cpu_count": 8},
        "params": {
            "files": 6000,
            "repos": [50],
            "checkpoints_requested": ["1000", "all"],
            "checkpoints_resolved": [1000, 6000],
            "repeat": 2,
            "count_git": True,
        },
        "runs": runs,
        "compare": None,
    }


class FixtureDeterminismTests(unittest.TestCase):
    def test_same_parameters_produce_identical_directory_tree_digest(self):
        with tempfile.TemporaryDirectory() as tmp:
            dir_a = os.path.join(tmp, "run_a")
            dir_b = os.path.join(tmp, "run_b")
            info_a = PS.generate_container_fixture(dir_a, total_files=37, num_repos=4, init_git=False)
            info_b = PS.generate_container_fixture(dir_b, total_files=37, num_repos=4, init_git=False)

            self.assertEqual(info_a["total_files"], 37)
            self.assertEqual(info_b["total_files"], 37)
            self.assertEqual(info_a["num_repos"], 4)
            self.assertEqual(info_a["tree_sha256"], info_b["tree_sha256"])

            # Verify every generated file's mtime is pinned outside the 2s racy window.
            go_files = PS.list_sorted_go_files(dir_a)
            self.assertEqual(len(go_files), 37)
            self.assertEqual(go_files, PS.list_sorted_go_files(dir_b))
            for rel in go_files:
                pa = Path(dir_a, rel)
                pb = Path(dir_b, rel)
                self.assertEqual(pa.read_bytes(), pb.read_bytes())
                self.assertEqual(int(pa.stat().st_mtime), PS.FIXED_MTIME)

    def test_different_repo_counts_produce_different_digests(self):
        with tempfile.TemporaryDirectory() as tmp:
            info_a = PS.generate_container_fixture(os.path.join(tmp, "a"), total_files=20, num_repos=2, init_git=False)
            info_b = PS.generate_container_fixture(os.path.join(tmp, "b"), total_files=20, num_repos=5, init_git=False)
            self.assertNotEqual(info_a["tree_sha256"], info_b["tree_sha256"])


class ArgparseAndCheckpointsTests(unittest.TestCase):
    def test_defaults_use_disk_cache_not_tmp(self):
        opts = PS.parse_args([])
        self.assertEqual(opts.files, 6000)
        self.assertEqual(opts.repos_list, [1, 10, 50])
        self.assertEqual(opts.checkpoint_tokens, ["1000", "5000", "10000", "20000", "all"])
        self.assertTrue(opts.work.endswith("aoci-perf-scale"))
        self.assertNotIn(os.path.join(os.sep, "tmp", "perf-scale"), opts.work)

    def test_resolve_checkpoints_filters_above_total_files(self):
        tokens = PS.parse_checkpoints_spec("1000,5000,10000,20000,all")
        resolved_6k = PS.resolve_checkpoints(tokens, 6000)
        self.assertEqual(resolved_6k, [(1000, False, "1000"), (5000, False, "5000"), (6000, True, "all")])
        resolved_24k = PS.resolve_checkpoints(tokens, 24000)
        self.assertEqual(
            resolved_24k,
            [
                (1000, False, "1000"),
                (5000, False, "5000"),
                (10000, False, "10000"),
                (20000, False, "20000"),
                (24000, True, "all"),
            ],
        )
        resolved_exact = PS.resolve_checkpoints(PS.parse_checkpoints_spec("24000"), 24000)
        self.assertEqual(resolved_exact, [(24000, True, "all")])

    def test_accept_regression_validation(self):
        with redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as ctx:
            PS.parse_args(["--accept-regression=reason"])
        self.assertEqual(ctx.exception.code, 2)

        with redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as ctx2:
            PS.parse_args(["--compare=base.json", "--accept-regression=   "])
        self.assertEqual(ctx2.exception.code, 2)

    def test_git_arg_classification(self):
        self.assertEqual(PS.classify_git_args(["-C", "svc_00", "rev-parse", "--show-toplevel"]), "rev-parse --show-toplevel")
        self.assertEqual(PS.classify_git_args(["-C", ".", "rev-parse", "HEAD"]), "rev-parse HEAD")
        self.assertEqual(PS.classify_git_args(["-C", "svc_00", "ls-files", "-z", "--cached", "--stage"]), "ls-files --cached")
        self.assertEqual(
            PS.classify_git_args(["-C", "svc_00", "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory"]),
            "ls-files --others --ignored",
        )
        self.assertEqual(
            PS.classify_git_args(["-C", "svc_00", "ls-files", "-z", "--others", "--exclude-standard"]),
            "ls-files --others",
        )

    def test_read_binary_version_uses_double_dash_flag(self):
        from types import SimpleNamespace
        from unittest.mock import patch

        seen = []

        def fake_run(cmd, **kw):
            seen.append(cmd)
            return SimpleNamespace(returncode=0, stdout="aoci version 0.2.0-rc9\n", stderr="")

        with patch.object(PS.subprocess, "run", side_effect=fake_run):
            self.assertEqual(PS.read_binary_version("/bin/aoci"), "aoci version 0.2.0-rc9")
        self.assertEqual(seen, [["/bin/aoci", "--version"]])

        def fake_fail(cmd, **kw):
            return SimpleNamespace(returncode=1, stdout="", stderr="Error: unknown flag")

        with patch.object(PS.subprocess, "run", side_effect=fake_fail):
            self.assertEqual(PS.read_binary_version("/bin/aoci"), "unknown")


class CountedUpdateTests(unittest.TestCase):
    def test_counted_update_with_zero_applied_entries(self):
        from unittest.mock import MagicMock, patch

        candidate = {"path": "hello.go", "source_sha256": "a" * 64, "candidate_id": "candidate"}
        maintain = json.dumps({"code_plan": {"batch_id": "batch"}, "candidates": [candidate]})
        upgrade = MagicMock()
        session = upgrade.Session.return_value.__enter__.return_value
        with tempfile.TemporaryDirectory() as work, patch.object(PS, "_prepare_checkpoint_state"), patch.object(PS, "timed_cli"):
            def count(status):
                session.call.side_effect = ["{}", maintain, json.dumps({"status": status, "applied": 0})]
                return PS._count_git_at_checkpoint(
                    upgrade, "aoci", work, [], [], 1, False, work, "git", os.path.join(work, "git.jsonl")
                )

            with self.assertRaisesRegex(RuntimeError, r"--count-git.*repair_required"):
                count("repair_required")
            self.assertEqual(count("applied")["update_entry"]["batch_size"], 1)


class ReportStructureAndCompareTests(unittest.TestCase):
    def test_report_schema_and_table_rendering(self):
        rep = _sample_report("rc9")
        self.assertEqual(rep["version"], "perf-scale/v1")
        self.assertEqual(rep["methodology"], "checkpoint_fast_forward")
        self.assertIn("aoci scan --json", rep["methodology_note"])
        table = PS.format_report_table(rep)
        self.assertIn("perf-scale/v1", table)
        self.assertIn("checkpoint_fast_forward", table)
        self.assertIn("201/602", table)

    def test_timing_slower_is_advisory_only_and_passes(self):
        base = _sample_report("rc9")
        curr = _sample_report("rc10")
        # Double every timing cell; deterministic counts stay identical.
        for cp in curr["runs"][0]["checkpoints"]:
            for k, vals in cp["timings"].items():
                cp["timings"][k] = [round(v * 2.0, 4) for v in vals]

        comp = PS.compare_reports(curr, base, "base.json")
        self.assertEqual(comp["status"], "pass")
        self.assertTrue(comp["passed"])
        self.assertEqual(comp["regressions"], [])
        cell0 = comp["cells"][0]
        self.assertEqual(cell0["advisory_timings"]["overview_check_only_s"]["delta_pct"], 100.0)
        self.assertEqual(cell0["advisory_timings"]["update_entry_s"]["delta_pct"], 100.0)
        self.assertEqual(cell0["strict_counts"]["git_update_entry"]["status"], "equal")

        curr["compare"] = comp
        rendered = PS.format_report_table(curr)
        self.assertIn("+100.0%", rendered)
        self.assertIn("Compare (pass)", rendered)

    def test_git_count_increase_fails_strictly(self):
        base = _sample_report("rc9")
        curr = _sample_report("rc10")
        curr["runs"][0]["checkpoints"][0]["deterministic_counts"]["git_update_entry"] = 605

        comp = PS.compare_reports(curr, base, "base.json")
        self.assertEqual(comp["status"], "fail")
        self.assertFalse(comp["passed"])
        self.assertEqual(len(comp["regressions"]), 1)
        self.assertIn("git_update_entry: 602 -> 605 (+3)", comp["regressions"][0])

    def test_volume_parse_count_increase_fails_and_accept_regression_overrides(self):
        base = _sample_report("rc9")
        curr = _sample_report("rc10")
        curr["runs"][0]["checkpoints"][0]["deterministic_counts"]["update_full_volume_parses"] = 160

        fail_comp = PS.compare_reports(curr, base, "base.json")
        self.assertEqual(fail_comp["status"], "fail")
        self.assertFalse(fail_comp["passed"])
        self.assertTrue(any("update_full_volume_parses: 150 -> 160 (+10)" in r for r in fail_comp["regressions"]))

        acc_comp = PS.compare_reports(curr, base, "base.json", accept_regression="temporary extra verification pass")
        self.assertEqual(acc_comp["status"], "accepted_regression")
        self.assertTrue(acc_comp["passed"])
        self.assertEqual(acc_comp["accepted_regression_reason"], "temporary extra verification pass")

    def test_deterministic_count_decrease_marks_improved_and_passes(self):
        base = _sample_report("rc9")
        curr = _sample_report("rc10")
        curr["runs"][0]["checkpoints"][0]["deterministic_counts"]["git_update_entry"] = 201
        curr["runs"][0]["checkpoints"][0]["deterministic_counts"]["update_full_volume_parses"] = 1

        comp = PS.compare_reports(curr, base, "base.json")
        self.assertEqual(comp["status"], "pass")
        self.assertTrue(comp["passed"])
        sc = comp["cells"][0]["strict_counts"]
        self.assertEqual(sc["git_update_entry"]["status"], "improved")
        self.assertEqual(sc["git_update_entry"]["delta"], -401)
        self.assertEqual(sc["update_full_volume_parses"]["status"], "improved")
        self.assertEqual(sc["update_full_volume_parses"]["delta"], -149)

    def test_absent_deterministic_counts_are_skipped_cleanly(self):
        base = _sample_report("rc9")
        curr = _sample_report("rc10")
        curr["runs"][0]["checkpoints"][0]["deterministic_counts"] = {}

        comp = PS.compare_reports(curr, base, "base.json")
        self.assertEqual(comp["status"], "pass")
        self.assertTrue(comp["passed"])
        self.assertTrue(any("git_update_entry: absent in current" in s for s in comp["skipped"]))

    def test_summarize_git_log_and_cli_strict_exit_codes(self):
        from unittest.mock import patch

        with tempfile.TemporaryDirectory() as tmp:
            log_path = os.path.join(tmp, "git.jsonl")
            Path(log_path).write_text(
                json.dumps({"category": "rev-parse --show-toplevel", "dur_ms": 1.5, "rc": 0}) + "\n"
                + json.dumps({"category": "ls-files --cached", "dur_ms": 2.5, "rc": 0}) + "\n"
                + json.dumps({"category": "ls-files --cached", "dur_ms": 3.0, "rc": 0}) + "\n",
                encoding="utf-8",
            )
            summary = PS.summarize_git_log(log_path)
            self.assertEqual(summary["total"], 3)
            self.assertEqual(summary["total_ms"], 7.0)
            self.assertEqual(summary["by_category"]["ls-files --cached"]["count"], 2)

            base_path = os.path.join(tmp, "base.json")
            out_fail = os.path.join(tmp, "out-fail.json")
            out_acc = os.path.join(tmp, "out-acc.json")
            base_doc = _sample_report("rc9")
            Path(base_path).write_text(json.dumps(base_doc), encoding="utf-8")

            reg_doc = _sample_report("rc10")
            reg_doc["runs"][0]["checkpoints"][0]["deterministic_counts"]["git_update_entry"] = 610

            with redirect_stdout(io.StringIO()), patch.object(PS, "run_benchmark", return_value=json.loads(json.dumps(reg_doc))):
                rc_fail = PS.main([
                    "--binary", os.path.join(tmp, "fake-aoci"),
                    "--work", tmp,
                    "--out", out_fail,
                    "--compare", base_path,
                ])
            self.assertEqual(rc_fail, 1)
            saved_fail = json.loads(Path(out_fail).read_text(encoding="utf-8"))
            self.assertEqual(saved_fail["compare"]["status"], "fail")

            with redirect_stdout(io.StringIO()), patch.object(PS, "run_benchmark", return_value=json.loads(json.dumps(reg_doc))):
                rc_acc = PS.main([
                    "--binary", os.path.join(tmp, "fake-aoci"),
                    "--work", tmp,
                    "--out", out_acc,
                    "--compare", base_path,
                    "--accept-regression", "intentional extra check",
                ])
            self.assertEqual(rc_acc, 0)
            saved_acc = json.loads(Path(out_acc).read_text(encoding="utf-8"))
            self.assertEqual(saved_acc["compare"]["status"], "accepted_regression")
            self.assertEqual(saved_acc["compare"]["accepted_regression_reason"], "intentional extra check")


if __name__ == "__main__":
    unittest.main()

"""Deterministic unit tests for realrepo.py CLI parsing, budget reading,
release comparison, baseline resolution, and matrix orchestration."""
import io
import json
import os
from pathlib import Path
import sys
import tempfile
from contextlib import redirect_stderr, redirect_stdout
from types import SimpleNamespace
import unittest

HERE = str(Path(__file__).resolve().parent)
if HERE not in sys.path:
    sys.path.insert(0, HERE)

import realrepo


def sample_report(
    repo="RuoYi",
    label="rc9",
    play="fetch",
    delay=0.0,
    fb_overrides=None,
    uw_overrides=None,
):
    fb = {
        "rounds": 9,
        "mcp_calls": 50,
        "sibling_deliveries": 16,
        "maintain_bytes_max": 23000,
        "over_budget_rounds": 0,
        "entries_written": 512,
        "seconds": 12.0,
        "play": play,
        "author_delay_per_entry": delay,
        "verify_aligned": True,
        "call_seconds": {
            "aoci_maintain": {"count": 25, "total": 3.0, "max": 0.4, "avg": 0.12},
            "aoci_update_entry": {"count": 25, "total": 9.0, "max": 0.7, "avg": 0.36},
        },
    }
    uw = {
        "rounds": 2,
        "mcp_calls": 8,
        "sibling_deliveries": 2,
        "maintain_bytes_max": 22500,
        "over_budget_rounds": 0,
        "entries_written": 47,
        "seconds": 2.0,
        "play": play,
        "author_delay_per_entry": delay,
        "verify_aligned": True,
        "call_seconds": {
            "aoci_maintain": {"count": 4, "total": 0.5, "max": 0.2, "avg": 0.125},
            "aoci_update_entry": {"count": 4, "total": 1.5, "max": 0.5, "avg": 0.375},
        },
    }
    if fb_overrides:
        fb.update(fb_overrides)
    if uw_overrides:
        uw.update(uw_overrides)
    return {
        "repo": repo,
        "label": label,
        "binary_version": f"aoci version {label}",
        "first_build": fb,
        "update_wave": uw,
    }


class RealRepoArgparseTests(unittest.TestCase):
    def test_accepts_both_equals_and_space_separated_options(self):
        eq = realrepo.parse_args([
            "RuoYi", "/tmp/aoci", "--play=alone", "--author-delay=0.1",
            "--wave=40", "--label=rc10", "--parallel=2", "--bare",
            "--evidence=/tmp/ev", "--compare=/tmp/base.json",
            "--accept-regression=expected extra round",
        ])
        sp = realrepo.parse_args([
            "RuoYi", "/tmp/aoci", "--play", "alone", "--author-delay", "0.1",
            "--wave", "40", "--label", "rc10", "--parallel", "2", "--bare",
            "--evidence", "/tmp/ev", "--compare", "/tmp/base.json",
            "--accept-regression", "expected extra round",
        ])
        for attr in (
            "name_or_path", "binary", "play", "author_delay", "wave", "label",
            "parallel", "bare", "evidence", "compare", "accept_regression",
        ):
            self.assertEqual(getattr(eq, attr), getattr(sp, attr), attr)

    def test_unknown_option_fails_instead_of_becoming_positional(self):
        with redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as ctx:
            realrepo.parse_args(["RuoYi", "--bogus", "value"])
        self.assertEqual(ctx.exception.code, 2)

    def test_empty_accept_regression_is_rejected(self):
        with redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as ctx:
            realrepo.parse_args(["RuoYi", "--compare=/tmp/base.json", "--accept-regression=   "])
        self.assertEqual(ctx.exception.code, 2)

    def test_matrix_mode_accepts_optional_binary_and_rejects_extra_positionals(self):
        opts = realrepo.parse_args(["--matrix=release", "/tmp/aoci", "--evidence=/tmp/ev", "--label=rc10"])
        self.assertEqual(opts.matrix, "release")
        self.assertIsNone(opts.name_or_path)
        self.assertEqual(opts.binary, "/tmp/aoci")
        self.assertEqual(opts.evidence, "/tmp/ev")
        with redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as ctx:
            realrepo.parse_args(["--matrix=release", "RuoYi", "/tmp/aoci"])
        self.assertEqual(ctx.exception.code, 2)


class RealRepoBudgetTests(unittest.TestCase):
    def test_reads_effective_transport_budget_from_clone_config(self):
        seen = []

        def fake_run(binary, work, *args, check=False):
            seen.append((binary, work, args, check))
            return SimpleNamespace(returncode=0, stdout="32768\n")

        budget = realrepo.read_transport_budget(SimpleNamespace(run=fake_run), "/tmp/aoci", "/tmp/clone")
        self.assertEqual(budget, 32768)
        self.assertEqual(seen, [("/tmp/aoci", "/tmp/clone", ("config", "get", "maintain_transport_budget_bytes", "--json"), False)])

    def test_rejects_non_positive_or_failed_budget_read(self):
        bad_zero = SimpleNamespace(run=lambda *a, **kw: SimpleNamespace(returncode=0, stdout="0\n"))
        with self.assertRaises(RuntimeError):
            realrepo.read_transport_budget(bad_zero, "/tmp/aoci", "/tmp/clone")
        bad_rc = SimpleNamespace(run=lambda *a, **kw: SimpleNamespace(returncode=1, stdout=""))
        with self.assertRaises(RuntimeError):
            realrepo.read_transport_budget(bad_rc, "/tmp/aoci", "/tmp/clone")


class RealRepoCompareTests(unittest.TestCase):
    def test_rounds_nine_to_ten_fails(self):
        base = sample_report()
        curr = sample_report(label="rc10", fb_overrides={"rounds": 10})
        comp = realrepo.compare_reports(curr, base, "/tmp/RuoYi-rc9.json")
        self.assertEqual(comp["status"], "fail")
        self.assertFalse(comp["passed"])
        self.assertTrue(any("first_build.rounds: 9 -> 10 (+1)" in r for r in comp["regressions"]))

    def test_slower_timings_alone_never_fail(self):
        base = sample_report()
        curr = sample_report(
            label="rc10",
            fb_overrides={
                "seconds": 24.0,
                "call_seconds": {
                    "aoci_maintain": {"count": 25, "total": 6.0, "max": 0.9, "avg": 0.24},
                    "aoci_update_entry": {"count": 25, "total": 18.0, "max": 1.4, "avg": 0.72},
                },
            },
            uw_overrides={"seconds": 4.0},
        )
        comp = realrepo.compare_reports(curr, base, "/tmp/RuoYi-rc9.json")
        self.assertEqual(comp["status"], "pass")
        self.assertTrue(comp["passed"])
        self.assertEqual(comp["regressions"], [])
        self.assertEqual(comp["phases"]["first_build"]["timings"]["seconds"]["pct_change"], 100.0)
        self.assertEqual(comp["phases"]["first_build"]["timings"]["call_seconds"]["aoci_maintain"]["total"]["pct_change"], 100.0)
        rendered = realrepo.format_comparison(comp)
        self.assertIn("+100.0%", rendered)

    def test_accept_regression_allows_regression_and_records_reason(self):
        base = sample_report()
        curr = sample_report(label="rc10", fb_overrides={"rounds": 10, "mcp_calls": 56})
        reason = "intentional parallel batch sizing change in #123"
        comp = realrepo.compare_reports(curr, base, "/tmp/RuoYi-rc9.json", accept_regression=reason)
        self.assertEqual(comp["status"], "accepted_regression")
        self.assertTrue(comp["passed"])
        self.assertEqual(comp["accepted_regression"], reason)
        self.assertEqual(len(comp["regressions"]), 2)
        self.assertIn(reason, realrepo.format_comparison(comp))

    def test_missing_baseline_fields_are_skipped_with_note(self):
        base = sample_report()
        del base["first_build"]["sibling_deliveries"]
        del base["update_wave"]["call_seconds"]
        curr = sample_report(label="rc10")
        comp = realrepo.compare_reports(curr, base, "/tmp/RuoYi-old.json")
        self.assertTrue(comp["passed"])
        self.assertIn("first_build.sibling_deliveries: missing in baseline", comp["skipped"])
        self.assertIn("update_wave.call_seconds: missing in baseline", comp["skipped"])

    def test_entries_written_change_is_a_regression(self):
        base = sample_report()
        curr = sample_report(label="rc10", fb_overrides={"entries_written": 510})
        comp = realrepo.compare_reports(curr, base, "/tmp/RuoYi-rc9.json")
        self.assertFalse(comp["passed"])
        self.assertTrue(any("first_build.entries_written: 512 -> 510 (-2)" in r for r in comp["regressions"]))

    def test_directory_resolution_prefers_summary_and_handles_multi_label_dir(self):
        with tempfile.TemporaryDirectory() as tmp:
            # Directory like gates-020rc9/realrepo containing multiple RuoYi labels plus unique excalidraw-rc9 legs.
            for name, doc in (
                ("RuoYi-rc8rel.json", sample_report(repo="RuoYi", label="rc8rel", fb_overrides={"rounds": 9})),
                ("RuoYi-rc9.json", sample_report(repo="RuoYi", label="rc9", fb_overrides={"rounds": 10})),
                ("excalidraw-rc9.json", sample_report(repo="excalidraw", label="rc9", play="fetch", delay=0.0)),
                ("excalidraw-rc9-alone.json", sample_report(repo="excalidraw", label="rc9-alone", play="alone", delay=0.1)),
                ("excalidraw-rc9-concurrent.json", sample_report(repo="excalidraw", label="rc9-concurrent", play="concurrent", delay=0.1)),
                ("RuoYi-rc9.perf.json", {"repo": "RuoYi", "calls": []}),
            ):
                Path(tmp, name).write_text(json.dumps(doc), encoding="utf-8")
            path, loaded = realrepo.resolve_baseline_report(tmp, "RuoYi", "fetch", 0.0)
            self.assertEqual(os.path.basename(path), "RuoYi-rc9.json")
            self.assertEqual(loaded["first_build"]["rounds"], 10)

            # With summary.json present, it selects the exact recorded report directly.
            summary = {
                "runs": [
                    {"repo": "RuoYi", "play": "fetch", "author_delay": 0.0, "report_path": "RuoYi-rc8rel.json"},
                ]
            }
            Path(tmp, "summary.json").write_text(json.dumps(summary), encoding="utf-8")
            path, loaded = realrepo.resolve_baseline_report(tmp, "RuoYi", "fetch", 0.0)
            self.assertEqual(os.path.basename(path), "RuoYi-rc8rel.json")
            self.assertEqual(loaded["first_build"]["rounds"], 9)


class RealRepoMatrixTests(unittest.TestCase):
    def test_release_matrix_runs_all_four_legs_and_writes_summary(self):
        with tempfile.TemporaryDirectory() as tmp:
            evidence = Path(tmp, "evidence")
            seen = []

            def fake_runner(**kwargs):
                seen.append((kwargs["name_or_path"], kwargs["play"], kwargs["author_delay"], kwargs["label"]))
                rep = sample_report(
                    repo=kwargs["name_or_path"],
                    label=kwargs["label"],
                    play=kwargs["play"],
                    delay=kwargs["author_delay"],
                )
                rep["transport_budget_bytes"] = 24576
                rpath = Path(kwargs["evidence_dir"], f"{kwargs['name_or_path']}-{kwargs['label']}.json")
                rpath.write_text(json.dumps(rep), encoding="utf-8")
                failures = ["regression: rounds 9 -> 10"] if kwargs["play"] == "alone" else []
                return rep, str(rpath), failures

            opts = realrepo.parse_args(["--matrix=release", sys.executable, "--label=rc10", f"--evidence={evidence}"])
            with redirect_stdout(io.StringIO()):
                summary, summary_path, code = realrepo.run_matrix(opts, runner=fake_runner)

            self.assertEqual(code, 1)
            self.assertFalse(summary["passed"])
            self.assertEqual(len(seen), 4)
            self.assertEqual(
                seen,
                [
                    ("RuoYi", "fetch", 0.0, "rc10"),
                    ("excalidraw", "fetch", 0.0, "rc10"),
                    ("excalidraw", "alone", 0.1, "rc10-alone"),
                    ("excalidraw", "concurrent", 0.1, "rc10-concurrent"),
                ],
            )
            self.assertTrue(Path(summary_path).is_file())
            written = json.loads(Path(summary_path).read_text(encoding="utf-8"))
            self.assertEqual(len(written["runs"]), 4)
            self.assertEqual(len(written["failures"]), 1)
            self.assertIn("excalidraw-alone", written["failures"][0])


if __name__ == "__main__":
    unittest.main()

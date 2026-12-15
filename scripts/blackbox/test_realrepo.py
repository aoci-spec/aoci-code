"""Deterministic unit tests for realrepo.py CLI parsing, budget reading,
overview protocol, source pinning, release comparison, baseline resolution,
and matrix orchestration."""
import hashlib
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
from contextlib import redirect_stderr, redirect_stdout
from types import SimpleNamespace
import unittest

HERE = str(Path(__file__).resolve().parent)
if HERE not in sys.path:
    sys.path.insert(0, HERE)

import overview_protocol as OV
import realrepo
import realrepo_db as DB
import realrepo_sources as SRC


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
        "maintain_bytes_avg": 16700,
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
        "maintain_bytes_avg": 18800,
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

    def test_matrix_mode_rejects_single_repo_only_flags_and_single_mode_defaults(self):
        for bad_flag in ("--play=alone", "--play=fetch", "--author-delay=0.0", "--author-delay=0.5"):
            with redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as ctx:
                realrepo.parse_args(["--matrix=release", "/tmp/aoci", bad_flag])
            self.assertEqual(ctx.exception.code, 2, bad_flag)

        single = realrepo.parse_args(["RuoYi", "/tmp/aoci"])
        self.assertEqual(single.play, "fetch")
        self.assertEqual(single.author_delay, 0.0)

        with redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as ctx2:
            realrepo.parse_args(["RuoYi", "/tmp/aoci", "--mysql-image=mysql:8.0"])
        self.assertEqual(ctx2.exception.code, 2)

        matrix_img = realrepo.parse_args(["--matrix=release", "/tmp/aoci", "--mysql-image=mysql:8.0"])
        self.assertEqual(matrix_img.mysql_image, "mysql:8.0")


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

    def test_improvements_pass_without_regression(self):
        base = sample_report(fb_overrides={"over_budget_rounds": 1})
        curr = sample_report(
            label="rc10",
            fb_overrides={"rounds": 8, "mcp_calls": 44, "sibling_deliveries": 14, "over_budget_rounds": 0},
            uw_overrides={"rounds": 1, "mcp_calls": 6, "sibling_deliveries": 1},
        )
        comp = realrepo.compare_reports(curr, base, "/tmp/RuoYi-rc9.json")
        self.assertEqual(comp["status"], "pass")
        self.assertTrue(comp["passed"])
        self.assertEqual(comp["regressions"], [])
        fb_m = comp["phases"]["first_build"]["metrics"]
        for field in ("rounds", "mcp_calls", "sibling_deliveries", "over_budget_rounds"):
            self.assertEqual(fb_m[field]["status"], "improved", field)
            self.assertLess(fb_m[field]["delta"], 0, field)
        self.assertEqual(fb_m["entries_written"]["status"], "equal")

    def test_resolve_baseline_tie_raises_ambiguous(self):
        with tempfile.TemporaryDirectory() as tmp:
            # Two RuoYi legs plus one single-match leg per label (1-to-1 tie -> ambiguous).
            for fname, doc in (
                ("RuoYi-a.json", sample_report(repo="RuoYi", label="a")),
                ("RuoYi-b.json", sample_report(repo="RuoYi", label="b")),
                ("excalidraw-a.json", sample_report(repo="excalidraw", label="a", play="fetch", delay=0.0)),
                ("excalidraw-b-alone.json", sample_report(repo="excalidraw", label="b-alone", play="alone", delay=0.1)),
            ):
                Path(tmp, fname).write_text(json.dumps(doc), encoding="utf-8")
            with self.assertRaises(RuntimeError) as ctx:
                realrepo.resolve_baseline_report(tmp, "RuoYi", "fetch", 0.0)
            self.assertIn("ambiguous baseline reports", str(ctx.exception))

    def test_end_to_end_accept_regression_cli_exit_code_and_persistence(self):
        from unittest.mock import patch

        with tempfile.TemporaryDirectory() as tmp:
            src = Path(tmp, "demo")
            src.mkdir()
            subprocess.run(["git", "-C", str(src), "init", "-q"], check=True)
            subprocess.run(["git", "-C", str(src), "config", "user.email", "t@example.invalid"], check=True)
            subprocess.run(["git", "-C", str(src), "config", "user.name", "t"], check=True)
            Path(src, "app.go").write_text("package main\n", encoding="utf-8")
            subprocess.run(["git", "-C", str(src), "add", "app.go"], check=True)
            subprocess.run(["git", "-C", str(src), "commit", "-q", "-m", "init"], check=True)

            base_path = Path(tmp, "base.json")
            base_doc = sample_report(
                repo="demo",
                label="base",
                fb_overrides={"rounds": 0, "mcp_calls": 1, "sibling_deliveries": 0, "over_budget_rounds": 0, "entries_written": 0},
                uw_overrides={"rounds": 0, "mcp_calls": 1, "sibling_deliveries": 0, "over_budget_rounds": 0, "entries_written": 0},
            )
            # Baseline expects entries_written=1 so current run (entries_written=0) regresses.
            base_doc["first_build"]["entries_written"] = 1
            base_path.write_text(json.dumps(base_doc), encoding="utf-8")

            class FakeSession:
                def __init__(self, binary, work):
                    self.work = work

                def __enter__(self):
                    return self

                def __exit__(self, *a):
                    return False

                def call(self, tool, args=None):
                    return json.dumps({"status": "applied", "aligned": True})

            def fake_run(binary, work, *args, check=False):
                if args[:2] == ("config", "get"):
                    return SimpleNamespace(returncode=0, stdout="24576\n")
                if args[:1] == ("scan",):
                    Path(work, "aoci.code.txt").write_text("#AOCI-CODE-VOLUME: 1\n", encoding="utf-8")
                    return SimpleNamespace(returncode=0, stdout='{"fingerprint_count": 1}')
                if args[:1] == ("verify",):
                    return SimpleNamespace(returncode=0, stdout='{"governance": {"code_drift": {}, "findings": []}}')
                return SimpleNamespace(returncode=0, stdout="{}")

            fake_upgrade = SimpleNamespace(
                Session=FakeSession,
                run=fake_run,
                verify_facts=lambda b, w: {"aligned": True, "code_object_count": 0},
            )

            ev = Path(tmp, "ev")
            common = [
                str(src), sys.executable, "--label=cand", "--ignored-tree=0",
                "--wave=0", "--no-overview", "--allow-unpinned",
                f"--work={tmp}/work", f"--evidence={ev}", f"--compare={base_path}",
            ]
            with patch.dict(sys.modules, mcp_upgrade=fake_upgrade), redirect_stdout(io.StringIO()):
                rc_fail = realrepo.main(common)
                doc_fail = json.loads(Path(ev, "demo-cand.json").read_text(encoding="utf-8"))
                reason = "expected fixture entry delta"
                rc_ok = realrepo.main(common + [f"--accept-regression={reason}"])
                doc_ok = json.loads(Path(ev, "demo-cand.json").read_text(encoding="utf-8"))

            self.assertEqual(rc_fail, 1)
            self.assertEqual(doc_fail["comparison"]["status"], "fail")
            self.assertEqual(rc_ok, 0)
            self.assertEqual(doc_ok["comparison"]["status"], "accepted_regression")
            self.assertEqual(doc_ok["comparison"]["accepted_regression"], reason)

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

    def test_maintain_bytes_max_and_avg_are_advisory_only(self):
        base = sample_report()
        curr = sample_report(
            label="rc10",
            fb_overrides={"maintain_bytes_max": 23850, "maintain_bytes_avg": 17500},
            uw_overrides={"maintain_bytes_max": 23900, "maintain_bytes_avg": 19500},
        )
        comp = realrepo.compare_reports(curr, base, "/tmp/RuoYi-rc9.json")
        self.assertEqual(comp["status"], "pass")
        self.assertTrue(comp["passed"])
        self.assertEqual(comp["regressions"], [])
        self.assertEqual(comp["phases"]["first_build"]["bytes"]["maintain_bytes_max"]["delta"], 850)
        self.assertEqual(comp["phases"]["first_build"]["bytes"]["maintain_bytes_avg"]["delta"], 800)
        rendered = realrepo.format_comparison(comp)
        self.assertIn("first_build bytes (advisory)", rendered)
        self.assertIn("maintain_bytes_max=23000->23850(+850", rendered)
        self.assertIn("maintain_bytes_avg=16700->17500(+800", rendered)

    def test_over_budget_rounds_increase_still_fails(self):
        base = sample_report()
        curr = sample_report(label="rc10", fb_overrides={"over_budget_rounds": 1})
        comp = realrepo.compare_reports(curr, base, "/tmp/RuoYi-rc9.json")
        self.assertEqual(comp["status"], "fail")
        self.assertFalse(comp["passed"])
        self.assertTrue(any("first_build.over_budget_rounds: 0 -> 1 (+1)" in r for r in comp["regressions"]))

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
                summary, summary_path, code = realrepo.run_matrix(opts, runner=fake_runner, docker_check=lambda: False)

            self.assertEqual(code, 1)
            self.assertFalse(summary["passed"])
            self.assertFalse(summary["docker_available"])
            self.assertEqual(summary["database_legs_skipped"], ["ruoyi-db-evidence-first", "ruoyi-db-code-first"])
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

    def test_release_matrix_appends_database_legs_when_docker_available(self):
        with tempfile.TemporaryDirectory() as tmp:
            evidence = Path(tmp, "evidence")
            seen = []

            def fake_runner(**kwargs):
                seen.append((kwargs["name_or_path"], kwargs["label"], kwargs.get("database"), kwargs.get("database_order")))
                rep = sample_report(
                    repo=kwargs["name_or_path"],
                    label=kwargs["label"],
                    play=kwargs["play"],
                    delay=kwargs["author_delay"],
                )
                rpath = Path(kwargs["evidence_dir"], f"{kwargs['name_or_path']}-{kwargs['label']}.json")
                rpath.write_text(json.dumps(rep), encoding="utf-8")
                return rep, str(rpath), []

            opts = realrepo.parse_args(["--matrix=release", sys.executable, "--label=rc10", f"--evidence={evidence}"])
            with redirect_stdout(io.StringIO()):
                summary, _, code = realrepo.run_matrix(opts, runner=fake_runner, docker_check=lambda: True)

            self.assertEqual(code, 0)
            self.assertTrue(summary["docker_available"])
            self.assertEqual(summary["database_legs_skipped"], [])
            self.assertEqual(len(seen), 6)
            self.assertEqual(
                seen[4:],
                [
                    ("RuoYi", "rc10-db-evidence-first", "mysql", "evidence-first"),
                    ("RuoYi", "rc10-db-code-first", "mysql", "code-first"),
                ],
            )

    def test_overview_and_pinning_flags_parse(self):
        defaults = realrepo.parse_args(["RuoYi", "/tmp/aoci"])
        self.assertFalse(defaults.no_overview)
        self.assertFalse(defaults.fetch)
        self.assertFalse(defaults.allow_unpinned)

        toggled = realrepo.parse_args([
            "RuoYi", "/tmp/aoci", "--no-overview", "--fetch", "--allow-unpinned",
        ])
        self.assertTrue(toggled.no_overview)
        self.assertTrue(toggled.fetch)
        self.assertTrue(toggled.allow_unpinned)


class OverviewProtocolTests(unittest.TestCase):
    def test_parse_entry_sequence_neutral_recorded_and_brackets(self):
        neutral_body = (
            "<<<AOCI_OVERVIEW_BODY_BEGIN/v1 scope=all>>>\n"
            "===/<repository>===\n"
            "README.md[CD3T]: F:Project readme | R:- | A:- | S:-\n"
            "===/<repository>/pages/users===\n"
            "[id].tsx[CG6S]: F:User detail route | R:api.ts | A:route /users/:id | S:-\n"
            "<<<AOCI_OVERVIEW_BODY_END/v1 scope=all>>>\n"
        )
        self.assertEqual(
            OV.parse_entry_sequence(neutral_body),
            [
                ("README.md", "CD3T", "Project readme"),
                ("pages/users/[id].tsx", "CG6S", "User detail route"),
            ],
        )

        recorded_body = (
            "===/tmp/work/demo===\n"
            "main.go[CG8M]: F:CLI entry | R:- | A:- | S:-\n"
            "===/tmp/work/demo/pkg/sub===\n"
            "a.go[CG5T]: F:Helper | R:- | A:- | S:-\n"
        )
        self.assertEqual(
            OV.parse_entry_sequence(recorded_body),
            [
                ("main.go", "CG8M", "CLI entry"),
                ("pkg/sub/a.go", "CG5T", "Helper"),
            ],
        )

    def test_deliver_chunked_chain_and_attest(self):
        b1 = "<<<AOCI_OVERVIEW_BODY_BEGIN/v1 scope=all>>>\n===/<repository>===\na.go[CG5T]: F:Alpha | R:- | A:- | S:-\n"
        b2 = "b.go[CG5T]: F:Beta | R:- | A:- | S:-\n<<<AOCI_OVERVIEW_BODY_END/v1 scope=all>>>\n"
        whole = b1 + b2
        whole_sha = hashlib.sha256(whole.encode("utf-8")).hexdigest()
        m1 = {
            "delivery_mode": "chunked_full",
            "index_sha256": "a" * 64,
            "entry_count": 2,
            "estimated_tokens": 50,
            "chunk_count": 2,
            "chunk_index": 1,
            "first_entry_ordinal": 1,
            "last_entry_ordinal": 1,
            "chunk_sha256": hashlib.sha256(b1.encode("utf-8")).hexdigest(),
            "body_sha256": whole_sha,
            "body_utf8_bytes": len(whole.encode("utf-8")),
            "completed": False,
            "next_cursor": "cur-2",
        }
        m2 = {
            "delivery_mode": "chunked_full",
            "index_sha256": "a" * 64,
            "entry_count": 2,
            "estimated_tokens": 50,
            "chunk_count": 2,
            "chunk_index": 2,
            "first_entry_ordinal": 2,
            "last_entry_ordinal": 2,
            "chunk_sha256": hashlib.sha256(b2.encode("utf-8")).hexdigest(),
            "completed": True,
            "completed_marker": True,
            "challenge_index_sha256": "a" * 64,
            "challenge_entry_sequence_sha256": "b" * 64,
            "challenge_entry_count": 2,
            "challenge_digest": "c" * 64,
            "challenge_ordinals": [1, 2],
        }
        seen_calls = []

        def fake_call(tool, args):
            seen_calls.append((tool, dict(args)))
            if "cursor" in args:
                return json.dumps(m2) + "\n" + OV.OVERVIEW_CHUNK_MARKER + "\n" + b2
            if "model_cognition_attestation" in args:
                v2 = {"version": "cognition-state/v2", "level": "model_cognition_usable", "strict_attestation_verified": True, "governance_aligned": True, "current_system_cognition_reliable": True}
                return (
                    "model_attestation: pass\n"
                    "cognition_level: 4\n"
                    "cognition_level_state: cognition_governed\n"
                    "model_full_cognition_reliable: true\n"
                    f"cognition_state_v2: {json.dumps(v2)}\n"
                )
            return json.dumps(m1) + "\n" + OV.OVERVIEW_CHUNK_MARKER + "\n" + b1

        delivery = OV.deliver_overview_chain(
            fake_call,
            {"scope": "all", "refresh_reasons": ["context_compaction"], "refresh_event_id": "evt-1", "cognition_state_version": OV.COGNITION_STATE_V2},
            {"cognition_state_version": OV.COGNITION_STATE_V2},
        )
        self.assertEqual(delivery["errors"], [])
        self.assertEqual(delivery["chunk_count"], 2)
        self.assertEqual(delivery["body_utf8_bytes"], len(whole.encode("utf-8")))
        # Continuation call must NOT resend refresh_reasons or refresh_event_id.
        self.assertEqual(seen_calls[1][1], {"cognition_state_version": OV.COGNITION_STATE_V2, "cursor": "cur-2"})

        seq = OV.parse_entry_sequence(delivery["body"])
        answers = OV.answers_from_sequence(delivery["meta_last"]["challenge_ordinals"], seq)
        att = OV.attest_overview(fake_call, delivery, answers)
        self.assertEqual(att["model_attestation"], "pass")
        self.assertTrue(att["challenge_passed"])
        self.assertEqual(att["cognition_level_state"], "cognition_governed")
        self.assertTrue(att["cognition_state_v2"]["current_system_cognition_reliable"])

    def test_deliver_detects_duplicate_chunk_and_incomplete_chain(self):
        b1 = "chunk-one\n"
        m_dup = {
            "delivery_mode": "chunked_full",
            "index_sha256": "a" * 64,
            "entry_count": 2,
            "chunk_count": 2,
            "chunk_index": 1,
            "chunk_sha256": hashlib.sha256(b1.encode("utf-8")).hexdigest(),
            "completed": False,
            "next_cursor": "c2",
        }
        calls = [0]

        def dup_call(tool, args):
            calls[0] += 1
            m = dict(m_dup, next_cursor=f"c{calls[0] + 1}")
            return json.dumps(m) + "\n" + OV.OVERVIEW_CHUNK_MARKER + "\n" + b1

        res = OV.deliver_overview_chain(dup_call, {"scope": "all"})
        self.assertTrue(any("duplicate chunk_index 1" in e for e in res["errors"]), res["errors"])

        def no_cursor_call(tool, args):
            m = dict(m_dup)
            del m["next_cursor"]
            return json.dumps(m) + "\n" + OV.OVERVIEW_CHUNK_MARKER + "\n" + b1

        res2 = OV.deliver_overview_chain(no_cursor_call, {"scope": "all"})
        self.assertTrue(any("without next_cursor" in e for e in res2["errors"]), res2["errors"])

    def test_probe_and_delta_answers_use_only_delivered_memory(self):
        remembered = [("a.go", "CG5T", "Alpha"), ("b.go", "CG5T", "Beta")]
        submitted = []

        def fake_probe(tool, args):
            if args.get("probe"):
                return json.dumps({"cognition_probe": {"version": "cognition-probe/v1", "digest": "d1", "ordinals": [1, 5]}})
            submitted.append(args["probe_answers"])
            return json.dumps({"probe_result": {"result": "fail"}})

        pr = OV.run_probe(fake_probe, remembered)
        self.assertTrue(pr["issued"])
        self.assertFalse(pr["passed"])
        self.assertEqual(pr["unanswered_ordinals"], [5])
        self.assertEqual(submitted[0]["answers"][0]["object_identity"], "a.go")
        self.assertEqual(submitted[0]["answers"][1]["object_identity"], "")

        delta_body = "===/<repository>===\nb.go[CG6S]: F:Beta v2 | R:- | A:- | S:-\n"
        delta_meta = {"delta_changed_ordinals": "2", "delta_added_ordinals": "-"}
        delta_ans = OV.answers_from_delta([1, 2], delta_body, delta_meta, prior_seq=remembered)
        self.assertEqual(delta_ans[0]["core_f"], "Alpha")
        self.assertEqual(delta_ans[1]["core_f"], "Beta v2")


class RealRepoOverviewCompareTests(unittest.TestCase):
    def _with_overview(self, doc, full_chunks=5, reload_chunks=5, full_bytes=120000, delta_mode="delta", fallback=None):
        doc["overview"] = {
            "skipped": False,
            "full": {
                "chunk_count": full_chunks,
                "body_utf8_bytes": full_bytes,
                "chunk_bytes_max": 25000,
                "chunk_bytes_avg": 24000,
                "total_seconds": 0.4,
                "chunk_seconds_max": 0.1,
                "attest_seconds": 0.05,
            },
            "delta": {
                "delivery_mode": delta_mode,
                "fallback_reason": fallback,
                "delta_object_count": 0 if delta_mode == "delta" else None,
                "chunk_count": 1,
                "body_utf8_bytes": 0,
                "total_seconds": 0.05,
            },
            "compaction_reload": {
                "chunk_count": reload_chunks,
                "body_utf8_bytes": full_bytes,
                "chunk_bytes_max": 25000,
                "chunk_bytes_avg": 24000,
                "total_seconds": 0.4,
                "chunk_seconds_max": 0.1,
                "attest_seconds": 0.05,
            },
        }
        return doc

    def test_missing_overview_in_baseline_is_skipped(self):
        base = sample_report(label="rc9")
        curr = self._with_overview(sample_report(label="tb2"))
        comp = realrepo.compare_reports(curr, base, "/tmp/RuoYi-rc9.json")
        self.assertTrue(comp["passed"])
        self.assertIn("overview: missing in baseline", comp["skipped"])

    def test_overview_chunk_count_increase_fails_unless_accepted(self):
        base = self._with_overview(sample_report(label="rc10"), full_chunks=5, reload_chunks=5)
        curr = self._with_overview(sample_report(label="rc11"), full_chunks=6, reload_chunks=5)
        comp = realrepo.compare_reports(curr, base, "/tmp/RuoYi-rc10.json")
        self.assertFalse(comp["passed"])
        self.assertTrue(any("overview.full.chunk_count: 5 -> 6 (+1)" in r for r in comp["regressions"]))

        accepted = realrepo.compare_reports(curr, base, "/tmp/RuoYi-rc10.json", accept_regression="expected extra chunk")
        self.assertTrue(accepted["passed"])
        self.assertEqual(accepted["status"], "accepted_regression")

        improved = realrepo.compare_reports(
            self._with_overview(sample_report(label="rc11"), full_chunks=4, reload_chunks=4),
            base,
            "/tmp/RuoYi-rc10.json",
        )
        self.assertTrue(improved["passed"])
        self.assertEqual(improved["overview"]["metrics"]["full.chunk_count"]["status"], "improved")
        self.assertEqual(improved["overview"]["metrics"]["compaction_reload.chunk_count"]["status"], "improved")

    def test_overview_bytes_timings_and_delta_mode_are_advisory_only(self):
        base = self._with_overview(sample_report(label="rc10"), full_bytes=100000, delta_mode="delta", fallback=None)
        curr = self._with_overview(sample_report(label="rc11"), full_bytes=150000, delta_mode="full", fallback="delta_probe_required")
        curr["overview"]["full"]["total_seconds"] = 1.2
        comp = realrepo.compare_reports(curr, base, "/tmp/RuoYi-rc10.json")
        self.assertTrue(comp["passed"])
        self.assertEqual(comp["overview"]["advisory"]["full"]["body_utf8_bytes"]["pct_change"], 50.0)
        self.assertTrue(any("overview.delta.delivery_mode" in n for n in comp["overview"]["notes"]))
        rendered = realrepo.format_comparison(comp)
        self.assertIn("overview.full (advisory)", rendered)
        self.assertIn("delta_probe_required", rendered)


class RealRepoSourcePinningTests(unittest.TestCase):
    def _init_git_repo(self, path):
        os.makedirs(path, exist_ok=True)
        subprocess.run(["git", "-C", path, "init", "-q"], check=True)
        subprocess.run(["git", "-C", path, "config", "user.email", "t@example.invalid"], check=True)
        subprocess.run(["git", "-C", path, "config", "user.name", "t"], check=True)
        Path(path, "a.txt").write_text("hello\n", encoding="utf-8")
        subprocess.run(["git", "-C", path, "add", "a.txt"], check=True)
        subprocess.run(["git", "-C", path, "commit", "-q", "-m", "init"], check=True)
        return SRC.git_head_commit(path)

    def test_pinned_commit_match_mismatch_allow_unpinned_and_missing_fetch(self):
        with tempfile.TemporaryDirectory() as tmp:
            sources_dir = os.path.join(tmp, "sources")
            repo_dir = os.path.join(sources_dir, "demo")
            commit1 = self._init_git_repo(repo_dir)
            manifest_path = os.path.join(tmp, "manifest.json")
            Path(manifest_path).write_text(
                json.dumps({"demo": {"url": "https://example.invalid/demo.git", "commit": commit1}}),
                encoding="utf-8",
            )

            # Match succeeds with unpinned=False.
            info = SRC.resolve_source_repo("demo", sources_dir=sources_dir, manifest_path=manifest_path)
            self.assertEqual(info["source_commit"], commit1)
            self.assertEqual(info["pinned_commit"], commit1)
            self.assertFalse(info["unpinned"])

            # Advance HEAD so it mismatches the manifest commit.
            Path(repo_dir, "a.txt").write_text("changed\n", encoding="utf-8")
            subprocess.run(["git", "-C", repo_dir, "commit", "-q", "-am", "second"], check=True)
            commit2 = SRC.git_head_commit(repo_dir)
            self.assertNotEqual(commit1, commit2)

            with self.assertRaises(RuntimeError) as ctx:
                SRC.resolve_source_repo("demo", sources_dir=sources_dir, manifest_path=manifest_path)
            self.assertIn("--allow-unpinned", str(ctx.exception))

            allowed = SRC.resolve_source_repo(
                "demo", sources_dir=sources_dir, allow_unpinned=True, manifest_path=manifest_path
            )
            self.assertEqual(allowed["source_commit"], commit2)
            self.assertEqual(allowed["pinned_commit"], commit1)
            self.assertTrue(allowed["unpinned"])

            # Missing directory without --fetch fails cleanly.
            missing_root = os.path.join(tmp, "empty-sources")
            with self.assertRaises(RuntimeError) as ctx2:
                SRC.resolve_source_repo("demo", sources_dir=missing_root, manifest_path=manifest_path)
            self.assertIn("--fetch", str(ctx2.exception))

            # Missing directory with --fetch invokes fetcher and verifies HEAD.
            fetched_calls = []

            def fake_fetcher(dest, url, commit):
                fetched_calls.append((dest, url, commit))
                subprocess.run(["git", "clone", "-q", repo_dir, dest], check=True)
                subprocess.run(["git", "-C", dest, "checkout", "-q", "--detach", commit], check=True)

            fetched = SRC.resolve_source_repo(
                "demo", sources_dir=missing_root, fetch=True, manifest_path=manifest_path, fetcher=fake_fetcher
            )
            self.assertEqual(len(fetched_calls), 1)
            self.assertEqual(fetched["source_commit"], commit1)
            self.assertFalse(fetched["unpinned"])

    def test_committed_manifest_includes_release_repos(self):
        manifest = SRC.load_sources_manifest()
        for repo in ("RuoYi", "excalidraw"):
            self.assertIn(repo, manifest)
            entry = manifest[repo]
            self.assertTrue(entry["url"].startswith("https://"))
            self.assertEqual(len(entry["commit"]), 40)


class RealRepoDatabaseTests(unittest.TestCase):
    def test_database_option_validation(self):
        with redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as ctx:
            realrepo.parse_args(["RuoYi", "/tmp/aoci", "--database-order=code-first"])
        self.assertEqual(ctx.exception.code, 2)

        with redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as ctx2:
            realrepo.parse_args(["RuoYi", "/tmp/aoci", "--database-sql=sql/*.sql"])
        self.assertEqual(ctx2.exception.code, 2)

        with redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as ctx3:
            realrepo.parse_args(["--matrix=release", "/tmp/aoci", "--database=mysql"])
        self.assertEqual(ctx3.exception.code, 2)

        defaults = realrepo.parse_args(["RuoYi", "/tmp/aoci", "--database=mysql"])
        self.assertEqual(defaults.database, "mysql")
        self.assertEqual(defaults.database_order, "evidence-first")
        self.assertEqual(defaults.database_sql, ["sql/*.sql"])
        self.assertEqual(defaults.mysql_image, "mysql:8.4")

        custom = realrepo.parse_args([
            "RuoYi", "/tmp/aoci", "--database=mysql", "--mysql-image=mysql:8.0",
            "--database-order=code-first", "--database-sql=sql/a.sql", "--database-sql=sql/b.sql",
        ])
        self.assertEqual(custom.database_order, "code-first")
        self.assertEqual(custom.mysql_image, "mysql:8.0")
        self.assertEqual(custom.database_sql, ["sql/a.sql", "sql/b.sql"])

    def test_missing_docker_skips_cleanly_with_skip_exit_code(self):
        from unittest.mock import patch
        with tempfile.TemporaryDirectory() as tmp:
            out = io.StringIO()
            with patch.object(DB, "docker_available", return_value=False), redirect_stdout(out):
                code = realrepo.main([
                    "RuoYi", sys.executable, "--label=nodocker",
                    "--database=mysql", "--database-order=evidence-first",
                    f"--work={tmp}", f"--evidence={tmp}",
                ])
            self.assertEqual(code, realrepo.SKIP_EXIT_CODE)
            self.assertIn("SKIP:", out.getvalue())
            report_path = Path(tmp, "RuoYi-nodocker.json")
            self.assertTrue(report_path.is_file())
            doc = json.loads(report_path.read_text(encoding="utf-8"))
            self.assertEqual(doc["status"], "skipped")
            self.assertTrue(doc["database"]["skipped"])
            self.assertEqual(doc["database"]["reason"], "docker unavailable")

    def test_credentials_never_appear_in_reports_or_logs(self):
        secret_pw = "super_secret_random_pw_998877"
        secret_dsn = f"aoci_reader:{secret_pw}@tcp(127.0.0.1:33060)/aoci_realrepo"
        secrets_list = [secret_pw, secret_dsn]

        class LeakySession:
            def call(self, tool, args=None):
                return json.dumps({
                    "status": "stopped",
                    "result": "blocked",
                    "next_action": "fix_db",
                    "message": f"failed using {secret_dsn} and password {secret_pw}",
                })

        res = DB.author_database_rounds(LeakySession(), "RuoYi", 24576, secret_values=secrets_list)
        blob = json.dumps(res)
        self.assertIsNotNone(res["stopped"])
        self.assertNotIn(secret_pw, blob)
        self.assertNotIn(secret_dsn, blob)
        self.assertIn("[REDACTED]", blob)

        fake_upgrade = SimpleNamespace(
            run=lambda *a, **kw: SimpleNamespace(
                returncode=1, stdout="", stderr=f"connection refused for {secret_dsn}"
            )
        )
        ev = DB.setup_database_evidence(fake_upgrade, "/tmp/aoci", "/tmp/w", "primary", "db", "ENV", secrets_list)
        ev_blob = json.dumps(ev)
        self.assertNotIn(secret_pw, ev_blob)
        self.assertNotIn(secret_dsn, ev_blob)
        self.assertIn("[REDACTED]", ev_blob)

    def test_author_database_rounds_handles_bootstrap_orphans_and_detects_manual_bootstrap(self):
        # 1. Manual bootstrap command must fail immediately.
        class ManualBootSession:
            def call(self, tool, args=None):
                return json.dumps({
                    "status": "repair_required",
                    "next_action": "database_bootstrap",
                    "next_commands": ["aoci database cognition bootstrap"],
                })

        bad = DB.author_database_rounds(ManualBootSession(), "RuoYi", 24576)
        self.assertIsNotNone(bad["stopped"])
        self.assertIn("manual database cognition bootstrap", bad["stopped"]["reason"])

        # 2. Happy path: stopped orphan handoff -> remove_entry -> auto database_bootstrap -> table batch -> aligned.
        step = [0]
        seen = []

        class HappySession:
            def call(self, tool, args=None):
                seen.append((tool, args))
                if tool == "aoci_maintain":
                    step[0] += 1
                    if step[0] == 1:
                        return json.dumps({
                            "status": "stopped",
                            "result": "blocked",
                            "next_action": "explicit_orphan_remove_or_resolve_blocker",
                            "candidates": [],
                            "orphan_remove_candidates": ["database://primary/aoci_realrepo/old_table"],
                        })
                    if step[0] == 2:
                        return json.dumps({
                            "status": "repair_required",
                            "database_bootstrap": {"status": "applied", "database_ready": True},
                            "database_plan": {"batch_id": "db-b1"},
                            "candidates": [
                                {"domain": "database", "object_ref": "database://primary/aoci_realrepo/sys_user", "candidate_id": "c1", "batch_id": "db-b1"},
                            ],
                        })
                    return json.dumps({"status": "applied", "aligned": True})
                if tool == "aoci_update_entry":
                    return json.dumps({"status": "applied", "applied": 1, "aligned": False})
                if tool == "aoci_remove_entry":
                    return json.dumps({"status": "applied", "removed": 1})
                raise AssertionError(tool)

        ok = DB.author_database_rounds(HappySession(), "RuoYi", 24576)
        self.assertIsNone(ok["stopped"])
        self.assertEqual(ok["entries_written"], 1)
        self.assertEqual(ok["entries_removed"], 1)
        self.assertEqual(ok["database_bootstrap"]["database_ready"], True)
        self.assertEqual(ok["authored_tables"], ["sys_user"])
        self.assertEqual(ok["removed_refs"], ["database://primary/aoci_realrepo/old_table"])
        # Maintain calls must be strictly no-argument.
        for tool, args in seen:
            if tool == "aoci_maintain":
                self.assertIsNone(args)

        # 3. Repeated orphan after removal must fail as an interlock.
        class StuckOrphanSession:
            def call(self, tool, args=None):
                if tool == "aoci_maintain":
                    return json.dumps({
                        "status": "stopped",
                        "result": "blocked",
                        "next_action": "explicit_orphan_remove_or_resolve_blocker",
                        "candidates": [],
                        "orphan_remove_candidates": ["database://primary/aoci_realrepo/stuck_table"],
                    })
                return json.dumps({"status": "applied", "removed": 1})

        stuck = DB.author_database_rounds(StuckOrphanSession(), "RuoYi", 24576)
        self.assertIsNotNone(stuck["stopped"])
        self.assertIn("interlock", stuck["stopped"]["reason"])

    def test_database_compare_strict_counts_and_advisory_bytes_timings(self):
        def with_db(doc, rounds=2, written=32, removed=1, bmax=20000, secs=1.2):
            doc["database"] = {
                "skipped": False,
                "engine": "mysql",
                "order": "evidence-first",
                "initial_build": {
                    "rounds": rounds, "entries_written": written, "entries_removed": 0,
                    "over_budget_rounds": 0, "maintain_bytes_max": bmax, "maintain_bytes_avg": 15000, "seconds": secs,
                },
                "drift_wave": {
                    "rounds": 1, "entries_written": 2, "entries_removed": removed,
                    "over_budget_rounds": 0, "maintain_bytes_max": 10000, "maintain_bytes_avg": 10000, "seconds": 0.4,
                },
            }
            return doc

        # Missing database in older baseline is skipped cleanly.
        comp_skip = realrepo.compare_reports(with_db(sample_report(label="tb3")), sample_report(label="rc9"), "/tmp/base.json")
        self.assertTrue(comp_skip["passed"])
        self.assertIn("database: missing in baseline", comp_skip["skipped"])

        # Higher bytes and seconds alone never fail.
        comp_adv = realrepo.compare_reports(
            with_db(sample_report(label="tb3"), bmax=24000, secs=5.0),
            with_db(sample_report(label="tb2"), bmax=20000, secs=1.2),
            "/tmp/base.json",
        )
        self.assertTrue(comp_adv["passed"])

        # Higher rounds, changed table counts, or over-budget rounds fail.
        comp_fail = realrepo.compare_reports(
            with_db(sample_report(label="tb3"), rounds=3, written=31, removed=0),
            with_db(sample_report(label="tb2"), rounds=2, written=32, removed=1),
            "/tmp/base.json",
        )
        self.assertFalse(comp_fail["passed"])
        self.assertTrue(any("database.initial_build.rounds: 2 -> 3 (+1)" in r for r in comp_fail["regressions"]))
        self.assertTrue(any("database.initial_build.entries_written: 32 -> 31 (-1)" in r for r in comp_fail["regressions"]))
        self.assertTrue(any("database.drift_wave.entries_removed: 1 -> 0 (-1)" in r for r in comp_fail["regressions"]))

        over_curr = with_db(sample_report(label="tb3"))
        over_curr["database"]["initial_build"]["over_budget_rounds"] = 1
        over_curr["database"]["drift_wave"]["over_budget_rounds"] = 1
        comp_over = realrepo.compare_reports(over_curr, with_db(sample_report(label="tb2")), "/tmp/base.json")
        self.assertFalse(comp_over["passed"])
        self.assertTrue(any("database.initial_build.over_budget_rounds: 0 -> 1 (+1)" in r for r in comp_over["regressions"]))
        self.assertTrue(any("database.drift_wave.over_budget_rounds: 0 -> 1 (+1)" in r for r in comp_over["regressions"]))

        # Lower rounds (improvement) pass and mark improved.
        comp_imp = realrepo.compare_reports(
            with_db(sample_report(label="tb3"), rounds=1, written=32),
            with_db(sample_report(label="tb2"), rounds=2, written=32),
            "/tmp/base.json",
        )
        self.assertTrue(comp_imp["passed"])
        self.assertEqual(comp_imp["database"]["sections"]["initial_build"]["metrics"]["rounds"]["status"], "improved")

    def test_overview_parser_preserves_database_canonical_identities(self):
        body = (
            "<<<AOCI_OVERVIEW_BODY_BEGIN/v1 scope=all>>>\n"
            "===/<repository>===\n"
            "README.md[CD3T]: F:Project readme | R:- | A:- | S:-\n"
            "===Primary tables/database://primary/aoci_realrepo/===\n"
            "sys_user[EB5T]: F:Stores sys user records | R:- | A:- | S:-\n"
            "===Malformed/database://primary/aoci_realrepo/ (trailing note)===\n"
            "ignored_table[EB5T]: F:Ignored | R:- | A:- | S:-\n"
            "<<<AOCI_OVERVIEW_BODY_END/v1 scope=all>>>\n"
        )
        self.assertEqual(
            OV.parse_entry_sequence(body),
            [
                ("README.md", "CD3T", "Project readme"),
                ("database://primary/aoci_realrepo/sys_user", "EB5T", "Stores sys user records"),
            ],
        )

    def test_overview_parser_duplicate_hash_annotated_header_truncated_root_and_subdir_delta(self):
        # 1. Duplicate #-prefixed entries in the same section collapse to last copy (parser.go:307-321).
        dup_body = (
            "===/<repository>/===\n"
            "#dup.txt[CG5T]: F:Stale comment copy | R:- | A:- | S:-\n"
            "#dup.txt[CG5T]: F:Active last copy | R:- | A:- | S:-\n"
            "a.go[CG5T]: F:Alpha | R:- | A:- | S:-\n"
        )
        self.assertEqual(
            OV.parse_entry_sequence(dup_body),
            [
                ("#dup.txt", "CG5T", "Active last copy"),
                ("a.go", "CG5T", "Alpha"),
            ],
        )

        # 2. Annotated directory header strips trailing note (parser.go matchDirHeader).
        ann_body = (
            "===/old/repo/===\n"
            "main.go[CG5T]: F:Main | R:- | A:- | S:-\n"
            "===/old/repo/pkg/ (pkg note)===\n"
            "u.go[CG5T]: F:Util | R:- | A:- | S:-\n"
        )
        self.assertEqual(
            OV.parse_entry_sequence(ann_body),
            [
                ("main.go", "CG5T", "Main"),
                ("pkg/u.go", "CG5T", "Util"),
            ],
        )

        # 3. Truncated legacy root (oldWriterReadings: spaced root in first section, truncated prefix in later sections).
        trunc_body = (
            "===/tmp/example project/repo/===\n"
            "root.go[CG5T]: F:Root | R:- | A:- | S:-\n"
            "===/tmp/example/pkg/===\n"
            "sub.go[CG5T]: F:Sub | R:- | A:- | S:-\n"
        )
        self.assertEqual(
            OV.parse_entry_sequence(trunc_body),
            [
                ("root.go", "CG5T", "Root"),
                ("pkg/sub.go", "CG5T", "Sub"),
            ],
        )

        # 4. Recorded-root subdir-only delta preserves pkg/sub/ when given code_root from full body.
        full_rec_body = (
            "===/old/machine/myrepo/===\n"
            "main.go[CG5T]: F:Main | R:- | A:- | S:-\n"
            "===/old/machine/myrepo/pkg/sub/===\n"
            "a.go[CG5T]: F:Orig A | R:- | A:- | S:-\n"
        )
        code_root = OV.extract_recorded_root(full_rec_body)
        self.assertEqual(code_root, "/old/machine/myrepo")
        delta_body = "===/old/machine/myrepo/pkg/sub/===\na.go[CG5T]: F:Updated A | R:- | A:- | S:-\n"
        ans = OV.answers_from_delta([2], delta_body, {"delta_changed_ordinals": "2"}, code_root=code_root)
        self.assertEqual(ans[0]["object_identity"], "pkg/sub/a.go")
        self.assertEqual(ans[0]["core_f"], "Updated A")

    def test_release_matrix_without_docker_is_incomplete_and_exits_3(self):
        with tempfile.TemporaryDirectory() as tmp:
            evidence = Path(tmp, "evidence")

            def fake_runner(**kwargs):
                rep = sample_report(
                    repo=kwargs["name_or_path"],
                    label=kwargs["label"],
                    play=kwargs["play"],
                    delay=kwargs["author_delay"],
                )
                rpath = Path(kwargs["evidence_dir"], f"{kwargs['name_or_path']}-{kwargs['label']}.json")
                rpath.write_text(json.dumps(rep), encoding="utf-8")
                return rep, str(rpath), []

            opts = realrepo.parse_args(["--matrix=release", sys.executable, "--label=rc10", f"--evidence={evidence}"])
            with redirect_stdout(io.StringIO()):
                summary, _, code = realrepo.run_matrix(opts, runner=fake_runner, docker_check=lambda: False)

            self.assertEqual(code, realrepo.SKIP_EXIT_CODE)
            self.assertEqual(summary["status"], "incomplete")
            self.assertIsNone(summary["passed"])
            self.assertEqual(summary["database_legs_skipped"], ["ruoyi-db-evidence-first", "ruoyi-db-code-first"])

    def test_mysql_box_uses_rm_fv_and_password_file_cleaned_on_readiness_and_stop(self):
        from unittest.mock import patch

        box = DB.MySQLRealRepoBox(image="mysql:8.4")
        seen_cmds = []
        seen_envs = []
        observed_secret_file = []

        def fake_run(cmd, **kwargs):
            seen_cmds.append(list(cmd))
            seen_envs.append(dict(kwargs.get("env") or {}))
            if len(cmd) >= 2 and cmd[0] == "docker" and cmd[1] == "run":
                # Secret file must exist inside temp dir; POSIX permission bits are checked off Windows.
                sf = box._secret_file
                self.assertIsNotNone(sf)
                self.assertTrue(os.path.isfile(sf))
                if os.name != "nt":
                    self.assertEqual(os.stat(sf).st_mode & 0o777, 0o600)
                    self.assertEqual(os.stat(os.path.dirname(sf)).st_mode & 0o777, 0o700)
                observed_secret_file.append(sf)
                return SimpleNamespace(returncode=0, stdout="cid\n", stderr="")
            if "SELECT VERSION()" in cmd:
                return SimpleNamespace(returncode=0, stdout="8.4.11\n", stderr="")
            return SimpleNamespace(returncode=0, stdout="", stderr="")

        with (
            tempfile.TemporaryDirectory() as sec_tmp,
            patch("tempfile.gettempdir", return_value=sec_tmp),
            patch("time.sleep"),
            patch("subprocess.run", side_effect=fake_run),
        ):
            box.start(timeout=30)
            # Secret file must be deleted immediately after readiness.
            self.assertEqual(len(observed_secret_file), 1)
            self.assertTrue(os.path.abspath(observed_secret_file[0]).startswith(os.path.abspath(sec_tmp)))
            self.assertFalse(os.path.exists(observed_secret_file[0]))
            self.assertFalse(os.path.exists(os.path.dirname(observed_secret_file[0])))
            box.stop()

        run_idx = next(i for i, c in enumerate(seen_cmds) if c[:2] == ["docker", "run"])
        run_cmd = seen_cmds[run_idx]
        run_env = seen_envs[run_idx]
        self.assertIn("MYSQL_ROOT_PASSWORD_FILE=/run/secrets/aoci_mysql_root_pw", run_cmd)
        self.assertIn(f"{DB.OWNER_LABEL_KEY}={DB.current_owner_id()}", run_cmd)
        self.assertIn(f"{DB.PID_LABEL_KEY}={os.getpid()}", run_cmd)
        self.assertNotIn("MYSQL_ROOT_PASSWORD", run_cmd)
        self.assertNotIn("MYSQL_ROOT_PASSWORD", run_env)
        self.assertNotIn(box._root_pw, " ".join(run_cmd))
        rm_cmds = [c for c in seen_cmds if c[:2] == ["docker", "rm"]]
        self.assertGreaterEqual(len(rm_cmds), 2)
        for c in rm_cmds:
            self.assertEqual(c[2], "-fv")

    def test_mysql_box_secret_mode_assertions_skipped_on_windows(self):
        import stat
        from unittest.mock import patch

        real_stat = os.stat

        def win_stat(path, *args, **kwargs):
            st = real_stat(path, *args, **kwargs)
            mode = ((st.st_mode & ~0o777) | 0o777) if stat.S_ISDIR(st.st_mode) else ((st.st_mode & ~0o777) | 0o666)
            return os.stat_result((mode,) + tuple(st)[1:])

        with patch("os.name", "nt"), patch("os.stat", side_effect=win_stat):
            self.test_mysql_box_uses_rm_fv_and_password_file_cleaned_on_readiness_and_stop()

    def test_orphan_remove_stops_recorded_and_failed_delta_attestation_fails_run(self):
        from unittest.mock import patch

        # 1. Verify orphan_remove_stops records stopped + explicit_orphan_remove_or_resolve_blocker.
        step = [0]

        class OrphanStopSession:
            def call(self, tool, args=None):
                if tool == "aoci_maintain":
                    step[0] += 1
                    if step[0] == 1:
                        return json.dumps({
                            "status": "stopped",
                            "result": "blocked",
                            "next_action": "explicit_orphan_remove_or_resolve_blocker",
                            "candidates": [],
                            "orphan_remove_candidates": ["database://primary/aoci_realrepo/old_tbl"],
                        })
                    return json.dumps({"status": "applied", "aligned": True})
                return json.dumps({"status": "applied", "removed": 1})

        res = DB.author_database_rounds(OrphanStopSession(), "RuoYi", 24576)
        self.assertIsNone(res["stopped"])
        self.assertEqual(len(res["orphan_remove_stops"]), 1)
        self.assertEqual(res["orphan_remove_stops"][0]["status"], "stopped")
        self.assertEqual(res["orphan_remove_stops"][0]["next_action"], "explicit_orphan_remove_or_resolve_blocker")
        self.assertEqual(res["orphan_remove_stops"][0]["refs"], ["database://primary/aoci_realrepo/old_tbl"])

        # 2. Verify run_single fails when overview.delta has challenge_present=True and model_attestation=partial.
        with tempfile.TemporaryDirectory() as tmp:
            src = Path(tmp, "demo")
            src.mkdir()
            subprocess.run(["git", "-C", str(src), "init", "-q"], check=True)
            subprocess.run(["git", "-C", str(src), "config", "user.email", "t@example.invalid"], check=True)
            subprocess.run(["git", "-C", str(src), "config", "user.name", "t"], check=True)
            Path(src, "a.go").write_text("package main\n", encoding="utf-8")
            subprocess.run(["git", "-C", str(src), "add", "a.go"], check=True)
            subprocess.run(["git", "-C", str(src), "commit", "-q", "-m", "init"], check=True)

            body_full = "<<<AOCI_OVERVIEW_BODY_BEGIN/v1 scope=all>>>\n===/<repository>/===\na.go[CG5T]: F:Alpha | R:- | A:- | S:-\n<<<AOCI_OVERVIEW_BODY_END/v1 scope=all>>>\n"
            sha_full = hashlib.sha256(body_full.encode("utf-8")).hexdigest()
            seq_sha_full = OV.compute_entry_sequence_sha256([("a.go", "CG5T", "Alpha")])
            delta_body = "<<<AOCI_OVERVIEW_BODY_BEGIN/v1 scope=all>>>\n===/<repository>/===\na.go[CG5T]: F:Alpha v2 | R:- | A:- | S:-\n<<<AOCI_OVERVIEW_BODY_END/v1 scope=all>>>\n"
            sha_delta = hashlib.sha256(delta_body.encode("utf-8")).hexdigest()
            seq_sha_delta = OV.compute_entry_sequence_sha256([("a.go", "CG5T", "Alpha v2")])

            class DeltaFailSession:
                def __init__(self, binary, work):
                    self.last_kind = None

                def __enter__(self):
                    return self

                def __exit__(self, *a):
                    return False

                def call(self, tool, args=None):
                    args = args or {}
                    if tool == "aoci_maintain":
                        return json.dumps({"status": "applied", "aligned": True})
                    if tool == "aoci_overview":
                        if args.get("probe"):
                            return json.dumps({"cognition_probe": {"version": "cognition-probe/v1", "digest": "p1", "ordinals": [1]}})
                        if args.get("probe_answers"):
                            return json.dumps({"probe_result": {"result": "pass"}})
                        if args.get("model_cognition_attestation"):
                            att_val = "partial" if self.last_kind == "delta" else "pass"
                            return f"model_attestation: {att_val}\ncognition_level: 4\ncognition_level_state: cognition_governed\n"
                        if args.get("delta_since"):
                            self.last_kind = "delta"
                            return (
                                "delivery_mode: delta\ncompleted: true\nindex_sha256: " + "d" * 64 + "\n"
                                f"entry_count: 1\ndelta_object_count: 1\ndelta_changed_ordinals: 1\n"
                                f"body_sha256: {sha_delta}\nbody_utf8_bytes: {len(delta_body.encode('utf-8'))}\n"
                                "challenge_index_sha256: " + "d" * 64 + f"\nchallenge_entry_sequence_sha256: {seq_sha_delta}\n"
                                "challenge_entry_count: 1\nchallenge_digest: " + "f" * 64 + "\nchallenge_ordinals: 1\n"
                                + delta_body
                            )
                        self.last_kind = "full"
                        return (
                            "delivery_mode: full\ncompleted: true\nindex_sha256: " + "a" * 64 + "\n"
                            f"entry_count: 1\nestimated_tokens: 20\n"
                            f"body_sha256: {sha_full}\nbody_utf8_bytes: {len(body_full.encode('utf-8'))}\n"
                            "challenge_index_sha256: " + "a" * 64 + f"\nchallenge_entry_sequence_sha256: {seq_sha_full}\n"
                            "challenge_entry_count: 1\nchallenge_digest: " + "c" * 64 + "\nchallenge_ordinals: 1\n"
                            + body_full
                        )
                    return json.dumps({"status": "applied"})

            def fake_run(binary, work, *args, check=False):
                if args[:2] == ("config", "get"):
                    return SimpleNamespace(returncode=0, stdout="24576\n")
                if args[:1] == ("scan",):
                    Path(work, "aoci.code.txt").write_text("#AOCI-CODE-VOLUME: 1\n", encoding="utf-8")
                    return SimpleNamespace(returncode=0, stdout='{"fingerprint_count": 1}')
                if args[:1] == ("verify",):
                    return SimpleNamespace(returncode=0, stdout='{"governance": {"code_drift": {}, "findings": []}}')
                return SimpleNamespace(returncode=0, stdout="{}")

            fake_upgrade = SimpleNamespace(
                Session=DeltaFailSession,
                run=fake_run,
                verify_facts=lambda b, w: {"aligned": True, "code_object_count": 1},
            )
            with patch.dict(sys.modules, mcp_upgrade=fake_upgrade), redirect_stdout(io.StringIO()):
                _, _, failures = realrepo.run_single(
                    str(src), sys.executable, "df", wave=0, ignored_tree=0,
                    work_root=str(Path(tmp, "w")), evidence_dir=str(Path(tmp, "ev")), allow_unpinned=True,
                )
            self.assertTrue(any("overview.delta attestation != pass" in f for f in failures), failures)

    def test_evidence_first_enforces_deferral_and_auto_bootstrap_in_run_single(self):
        from unittest.mock import patch

        with tempfile.TemporaryDirectory() as tmp:
            src = Path(tmp, "demo")
            src.mkdir()
            (src / "sql").mkdir()
            (src / "sql" / "init.sql").write_text("CREATE TABLE t1(id INT PRIMARY KEY);\n", encoding="utf-8")
            subprocess.run(["git", "-C", str(src), "init", "-q"], check=True)
            subprocess.run(["git", "-C", str(src), "config", "user.email", "t@example.invalid"], check=True)
            subprocess.run(["git", "-C", str(src), "config", "user.name", "t"], check=True)
            Path(src, "a.go").write_text("package main\n", encoding="utf-8")
            subprocess.run(["git", "-C", str(src), "add", "."], check=True)
            subprocess.run(["git", "-C", str(src), "commit", "-q", "-m", "init"], check=True)

            class FakeBox:
                def __init__(self, image="mysql:8.4"):
                    self.server_version = "8.4.11"
                    self.db = "aoci_realrepo"

                def start(self):
                    return self

                def stop(self):
                    pass

                def apply_sql_file(self, p):
                    pass

                def create_readonly_user(self):
                    pass

                def secret_values(self):
                    return []

                def reader_dsn(self):
                    return "aoci_reader:pw@tcp(127.0.0.1:3306)/aoci_realrepo"

                def choose_drift_tables(self, tables):
                    return "t1", "t2", "aoci_probe_added"

                def apply_drift_wave(self, a, d, n):
                    pass

            class FakeSession:
                def __init__(self, b, w):
                    pass

                def __enter__(self):
                    return self

                def __exit__(self, *a):
                    return False

                def call(self, tool, args=None):
                    return json.dumps({"status": "applied", "aligned": True})

            def fake_run(binary, work, *args, check=False):
                if args[:2] == ("config", "get"):
                    return SimpleNamespace(returncode=0, stdout="24576\n")
                if args[:1] == ("scan",):
                    Path(work, "aoci.code.txt").write_text("#AOCI-CODE-VOLUME: 1\n", encoding="utf-8")
                    return SimpleNamespace(returncode=0, stdout='{"fingerprint_count": 1}')
                if args[:1] == ("verify",):
                    return SimpleNamespace(returncode=0, stdout='{"governance": {"code_drift": {}, "findings": []}}')
                return SimpleNamespace(returncode=0, stdout="{}")

            fake_upgrade = SimpleNamespace(
                Session=FakeSession,
                run=fake_run,
                verify_facts=lambda b, w: {"aligned": True, "code_object_count": 1},
            )
            fake_ev_no_defer = {
                "source_add": {"exit": 0}, "snapshot": {"exit": 0, "source_snapshot_sha256": "s1"},
                "accept": {"exit": 0, "database_bootstrap_deferred": None}, "errors": [],
            }
            fake_db_no_boot = {
                "rounds": 1, "mcp_calls": 2, "entries_written": 2, "entries_removed": 0,
                "authored_tables": ["t1", "t2"], "removed_refs": [], "orphan_remove_stops": [],
                "database_bootstrap": None, "maintain_bytes_max": 1000, "maintain_bytes_avg": 1000,
                "over_budget_rounds": 0, "seconds": 0.1, "call_seconds": {}, "stopped": None,
            }
            fake_drift_ok = dict(fake_db_no_boot, entries_removed=1, removed_refs=["database://primary/aoci_realrepo/t2"])
            with (
                patch.dict(sys.modules, mcp_upgrade=fake_upgrade),
                patch.object(DB, "sweep_stale_resources"),
                patch.object(DB, "MySQLRealRepoBox", FakeBox),
                patch.object(DB, "setup_database_evidence", return_value=fake_ev_no_defer),
                patch.object(DB, "refresh_database_evidence", return_value={"errors": []}),
                patch.object(DB, "author_database_rounds", side_effect=[fake_db_no_boot, fake_drift_ok]),
                redirect_stdout(io.StringIO()),
            ):
                _, _, failures = realrepo.run_single(
                    str(src), sys.executable, "ef", wave=0, ignored_tree=0, no_overview=True,
                    database="mysql", database_order="evidence-first", database_sql=["sql/*.sql"],
                    docker_check=lambda: True, work_root=str(Path(tmp, "w")), evidence_dir=str(Path(tmp, "ev")),
                    allow_unpinned=True,
                )
            self.assertTrue(any("expected database_bootstrap_deferred" in f for f in failures), failures)
            self.assertTrue(any("did not auto-bootstrap" in f for f in failures), failures)

    def test_overview_parser_d1_mixed_recorded_roots_with_code_root(self):
        # D1: pre-move sections carry /old/repo, newly appended section carries /new/repo.
        body = (
            "===/old/repo/===\n"
            "main.go[CG5T]: F:Main | R:- | A:- | S:-\n"
            "===/new/repo/newdir/===\n"
            "n.go[CG5T]: F:New | R:- | A:- | S:-\n"
            "===/old/repo/pkg/===\n"
            "a.go[CG5T]: F:Alpha | R:- | A:- | S:-\n"
            "===/old/repo/pkg/sub/===\n"
            "b.go[CG5T]: F:Beta | R:- | A:- | S:-\n"
        )
        seq = OV.parse_entry_sequence(body, code_root="/new/repo")
        expected = [
            ("main.go", "CG5T", "Main"),
            ("newdir/n.go", "CG5T", "New"),
            ("pkg/a.go", "CG5T", "Alpha"),
            ("pkg/sub/b.go", "CG5T", "Beta"),
        ]
        self.assertEqual(seq, expected)
        want_sha = OV.compute_entry_sequence_sha256(expected)
        ok_match, _ = OV.verify_entry_sequence_sha256(
            seq, {"challenge_entry_sequence_sha256": want_sha, "challenge_entry_count": 4}
        )
        self.assertTrue(ok_match)
        # Without code_root, mixed roots diverge from the expected sequence SHA.
        seq_no_root = OV.parse_entry_sequence(body)
        ok_no_root, _ = OV.verify_entry_sequence_sha256(
            seq_no_root, {"challenge_entry_sequence_sha256": want_sha, "challenge_entry_count": 4}
        )
        self.assertFalse(ok_no_root)

    def test_overview_parser_d2_re2_ascii_and_go_trim_space(self):
        # D2: U+3000 directory names stay intact, \x1f-prefixed filenames stay intact
        # (neither dropped by regex nor stripped by go_trim_space), while \x0b/\xa0-only
        # filenames trim to empty and are rejected as in parser.go:74-86.
        body = (
            "===/<repository>/===\n"
            "main.go[CG5T]: F:Main | R:- | A:- | S:-\n"
            "\x0b[CG5T]: F:Empty vtab name | R:- | A:- | S:-\n"
            "\xa0[CG5T]: F:Empty nbsp name | R:- | A:- | S:-\n"
            "===/<repository>/资料\u3000/===\n"
            "x.go[CG5T]: F:Wide dir | R:- | A:- | S:-\n"
            "===/<repository>/a\u3000/b/===\n"
            "y.go[CG5T]: F:Wide parent | R:- | A:- | S:-\n"
            "===/<repository>/pkg/===\n"
            "\x1fus.go[CG5T]: F:Unit sep | R:- | A:- | S:-\n"
        )
        seq = OV.parse_entry_sequence(body)
        self.assertEqual(
            seq,
            [
                ("main.go", "CG5T", "Main"),
                ("资料\u3000/x.go", "CG5T", "Wide dir"),
                ("a\u3000/b/y.go", "CG5T", "Wide parent"),
                ("pkg/\x1fus.go", "CG5T", "Unit sep"),
            ],
        )
        self.assertEqual(OV.go_trim_space("\x1fus.go"), "\x1fus.go")
        self.assertEqual(OV.go_trim_space("\u3000a\u3000"), "a")
        # Verify Go encoding/json.Marshal parity for HTML and control escapes.
        self.assertEqual(OV._go_json_string("a<b&c>\x1f\b\f\u2028\u2029"), '"a\\u003cb\\u0026c\\u003e\\u001f\\u0008\\u000c\\u2028\\u2029"')
        legacy_sha = OV.compute_entry_sequence_sha256([("a.go", "CG5T", "F1")], layout_mode="legacy-monolithic")
        vol_sha = OV.compute_entry_sequence_sha256([("a.go", "CG5T", "F1")], layout_mode="volumes-v1")
        self.assertNotEqual(legacy_sha, vol_sha)

    def test_overview_parser_d3_marker_prefixed_filenames_preserved(self):
        # D3: filenames starting with <<<, ──, or "AOCI Cognition Asset:" must not be dropped,
        # while actual framing banners still reset section context.
        body = (
            "<<<AOCI_OVERVIEW_BODY_BEGIN/v1 scope=all>>>\n"
            "──────────────────────────────\n"
            "AOCI Cognition Asset: id=code kind=code path=aoci.code.txt sha256=" + "a" * 64 + " object_count=4\n"
            "──────────────────────────────\n"
            "===/<repository>/pkg/===\n"
            "<<<odd.go[CG5T]: F:Angle prefix | R:- | A:- | S:-\n"
            "──dash.go[CG5T]: F:Box prefix | R:- | A:- | S:-\n"
            "AOCI Cognition Asset: x.go[CG5T]: F:Banner prefix | R:- | A:- | S:-\n"
            "zz.go[CG5T]: F:Last | R:- | A:- | S:-\n"
            "──────────────────────────────\n"
            "AOCI Cognition Asset: id=meta kind=meta path=aoci.meta.txt sha256=" + "b" * 64 + " object_count=0\n"
            "──────────────────────────────\n"
            "example.go[CG5T]: F:Meta example outside section | R:- | A:- | S:-\n"
            "<<<AOCI_OVERVIEW_BODY_END/v1 scope=all>>>\n"
        )
        seq = OV.parse_entry_sequence(body)
        self.assertEqual(
            [ident for ident, _, _ in seq],
            ["pkg/<<<odd.go", "pkg/──dash.go", "pkg/AOCI Cognition Asset: x.go", "pkg/zz.go"],
        )

    def test_sweep_stale_containers_enforces_prefix_owner_and_liveness(self):
        removed_calls = []
        ps_out = "\n".join([
            f"aoci-realrepo-mysql-dead1111\t1000\t999999",   # own + prefix + dead -> REMOVE
            f"aoci-realrepo-mysql-nopid222\t1000\t",         # own + prefix + no pid -> REMOVE
            f"aoci-realrepo-mysql-live3333\t1000\t424242",   # own + prefix + live -> KEEP
            f"aoci-realrepo-mysql-actv4444\t1000\t999998",   # active_names -> KEEP
            f"aoci-realrepo-mysql-other555\t2000\t999997",   # other owner -> KEEP
            f"aoci-realrepo-mysql-nolbl666\t\t999996",       # missing owner label -> KEEP
            f"other-mysql-7777\t1000\t999995",               # wrong prefix -> KEEP
        ])

        def fake_run(cmd, **kwargs):
            if cmd[:2] == ["docker", "ps"]:
                return SimpleNamespace(returncode=0, stdout=ps_out + "\n", stderr="")
            if cmd[:3] == ["docker", "rm", "-fv"]:
                removed_calls.append(cmd[3])
                return SimpleNamespace(returncode=0, stdout=cmd[3] + "\n", stderr="")
            raise AssertionError(f"unexpected cmd: {cmd}")

        removed = DB.sweep_stale_containers(
            owner="1000",
            active_names=["aoci-realrepo-mysql-actv4444"],
            run_fn=fake_run,
            pid_alive_fn=lambda pid: pid == 424242,
        )
        self.assertEqual(removed, ["aoci-realrepo-mysql-dead1111", "aoci-realrepo-mysql-nopid222"])
        self.assertEqual(removed_calls, ["aoci-realrepo-mysql-dead1111", "aoci-realrepo-mysql-nopid222"])

    def test_pid_liveness_never_signals_on_windows(self):
        # os.kill(pid, 0) terminates the target on Windows, so the probe must
        # take the query-only path there.
        from unittest.mock import patch

        with patch.object(DB.os, "name", "nt"), \
                patch.object(DB.os, "kill", side_effect=AssertionError("os.kill used as a probe on Windows")), \
                patch.object(DB, "_windows_pid_is_alive", return_value=False) as probe:
            self.assertFalse(DB._pid_is_alive(424242))
            probe.assert_called_once_with(424242)
        self.assertTrue(DB._pid_is_alive(os.getpid()))
        self.assertFalse(DB._pid_is_alive(0))

    def test_sweep_stale_secret_dirs_enforces_prefix_owner_type_and_liveness(self):
        from unittest.mock import patch

        with tempfile.TemporaryDirectory() as tmp:
            dead_dir = Path(tmp, "aoci-mysql-sec-999999-aaaa")
            legacy_dir = Path(tmp, "aoci-mysql-sec-legacy1")
            live_dir = Path(tmp, "aoci-mysql-sec-424242-bbbb")
            active_dir = Path(tmp, "aoci-mysql-sec-888888-cccc")
            other_uid_dir = Path(tmp, "aoci-mysql-sec-777777-dddd")
            unrelated_dir = Path(tmp, "other-sec-999999-eeee")
            plain_file = Path(tmp, "aoci-mysql-sec-999999-file")
            for d in (dead_dir, legacy_dir, live_dir, active_dir, other_uid_dir, unrelated_dir):
                d.mkdir()
                (d / "root_pw").write_text("x", encoding="utf-8")
            plain_file.write_text("not-a-dir", encoding="utf-8")
            symlink_target = Path(tmp, "keep-target")
            symlink_target.mkdir()
            sym_path = Path(tmp, "aoci-mysql-sec-999999-link")
            try:
                os.symlink(str(symlink_target), str(sym_path))
                has_symlink = True
            except OSError:
                has_symlink = False

            real_lstat = os.lstat

            def fake_lstat(path, *args, **kwargs):
                st = real_lstat(path, *args, **kwargs)
                if not kwargs.get("dir_fd") and isinstance(path, (str, bytes, os.PathLike)):
                    if os.path.abspath(str(path)) == os.path.abspath(str(other_uid_dir)):
                        vals = list(st)
                        vals[4] = st.st_uid + 1  # st_uid != owner_uid
                        return os.stat_result(vals)
                return st

            with patch("os.lstat", side_effect=fake_lstat):
                removed = DB.sweep_stale_secret_dirs(
                    temp_root=tmp,
                    active_dirs=[str(active_dir)],
                    # The directory's own recorded owner, so the check also runs
                    # where os.getuid does not exist and st_uid is always 0.
                    owner_uid=real_lstat(tmp).st_uid,
                    pid_alive_fn=lambda pid: pid == 424242,
                )

            self.assertEqual(sorted(removed), sorted([os.path.abspath(str(dead_dir)), os.path.abspath(str(legacy_dir))]))
            self.assertFalse(dead_dir.exists())
            self.assertFalse(legacy_dir.exists())
            self.assertTrue(live_dir.exists())
            self.assertTrue(active_dir.exists())
            self.assertTrue(other_uid_dir.exists())
            self.assertTrue(unrelated_dir.exists())
            self.assertTrue(plain_file.exists())
            if has_symlink:
                self.assertTrue(sym_path.is_symlink())
                self.assertTrue(symlink_target.exists())

    def test_termination_signal_unwinds_and_aborts_matrix(self):
        from unittest.mock import patch

        with tempfile.TemporaryDirectory() as tmp:
            evidence = Path(tmp, "ev")
            calls = []

            def fake_runner(**kwargs):
                calls.append(kwargs["name_or_path"])
                raise realrepo.TerminationSignal(143)

            opts = realrepo.parse_args(["--matrix=release", sys.executable, "--label=t", f"--evidence={evidence}"])
            with patch.object(DB, "sweep_stale_resources"), redirect_stdout(io.StringIO()):
                with self.assertRaises(realrepo.TerminationSignal) as ctx:
                    realrepo.run_matrix(opts, runner=fake_runner, docker_check=lambda: True)
            self.assertEqual(ctx.exception.code, 143)
            self.assertEqual(len(calls), 1)

    def test_compare_missing_strict_fields_in_current_report_fails(self):
        # S1: strict fields present in baseline but missing/skipped in current report must fail.
        base = sample_report(label="rc10")
        base["overview"] = {
            "skipped": False,
            "full": {"chunk_count": 4},
            "compaction_reload": {"chunk_count": 4},
        }
        base["database"] = {
            "skipped": False,
            "engine": "mysql",
            "initial_build": {"rounds": 2, "entries_written": 32, "entries_removed": 0, "over_budget_rounds": 0},
            "drift_wave": {"rounds": 2, "entries_written": 2, "entries_removed": 1, "over_budget_rounds": 0},
        }

        curr_no_ov = sample_report(label="rc11")
        curr_no_ov["overview"] = {"skipped": True}
        curr_no_ov["database"] = base["database"]
        comp_ov = realrepo.compare_reports(curr_no_ov, base, "/tmp/base.json")
        self.assertFalse(comp_ov["passed"])
        self.assertEqual(comp_ov["status"], "fail")
        self.assertTrue(any("overview" in r for r in comp_ov["regressions"]), comp_ov["regressions"])

        curr_missing_metric = sample_report(label="rc11")
        del curr_missing_metric["first_build"]["rounds"]
        curr_missing_metric["overview"] = base["overview"]
        curr_missing_metric["database"] = {"skipped": True, "engine": "mysql"}
        comp_m = realrepo.compare_reports(curr_missing_metric, base, "/tmp/base.json")
        self.assertFalse(comp_m["passed"])
        self.assertTrue(any("first_build.rounds" in r for r in comp_m["regressions"]), comp_m["regressions"])
        self.assertTrue(any("database" in r for r in comp_m["regressions"]), comp_m["regressions"])

    def test_release_matrix_midrun_docker_loss_is_incomplete_not_pass(self):
        # S2: if Docker disappears midway so a DB leg returns status=skipped, matrix is incomplete (exit 3).
        from unittest.mock import patch

        with tempfile.TemporaryDirectory() as tmp:
            evidence = Path(tmp, "evidence")

            def fake_runner(**kwargs):
                if kwargs.get("database") == "mysql":
                    rep = {
                        "repo": kwargs["name_or_path"],
                        "label": kwargs["label"],
                        "status": "skipped",
                        "database": {"skipped": True, "reason": "docker unavailable", "engine": "mysql", "order": kwargs["database_order"]},
                    }
                else:
                    rep = sample_report(
                        repo=kwargs["name_or_path"],
                        label=kwargs["label"],
                        play=kwargs["play"],
                        delay=kwargs["author_delay"],
                    )
                rpath = Path(kwargs["evidence_dir"], f"{kwargs['name_or_path']}-{kwargs['label']}.json")
                rpath.write_text(json.dumps(rep), encoding="utf-8")
                return rep, str(rpath), []

            opts = realrepo.parse_args(["--matrix=release", sys.executable, "--label=rc10", f"--evidence={evidence}"])
            with patch.object(DB, "sweep_stale_resources"), redirect_stdout(io.StringIO()):
                summary, _, code = realrepo.run_matrix(opts, runner=fake_runner, docker_check=lambda: True)

            self.assertEqual(code, realrepo.SKIP_EXIT_CODE)
            self.assertEqual(summary["status"], "incomplete")
            self.assertIsNone(summary["passed"])
            self.assertEqual(summary["database_legs_skipped"], ["ruoyi-db-evidence-first", "ruoyi-db-code-first"])
            db_runs = [r for r in summary["runs"] if r["id"] in ("ruoyi-db-evidence-first", "ruoyi-db-code-first")]
            self.assertEqual(len(db_runs), 2)
            for dr in db_runs:
                self.assertEqual(dr["status"], "skipped")
                self.assertIsNone(dr["passed"])

    def test_single_repo_database_preparation_failure_writes_report_and_cleans_up(self):
        # S3: database preparation errors (bad SQL, missing image) write a redacted failure report and clean up.
        from unittest.mock import patch

        with tempfile.TemporaryDirectory() as tmp:
            src = Path(tmp, "demo")
            src.mkdir()
            (src / "sql").mkdir()
            (src / "sql" / "bad.sql").write_text("INVALID SQL;\n", encoding="utf-8")
            subprocess.run(["git", "-C", str(src), "init", "-q"], check=True)
            subprocess.run(["git", "-C", str(src), "config", "user.email", "t@example.invalid"], check=True)
            subprocess.run(["git", "-C", str(src), "config", "user.name", "t"], check=True)
            Path(src, "a.go").write_text("package main\n", encoding="utf-8")
            subprocess.run(["git", "-C", str(src), "add", "."], check=True)
            subprocess.run(["git", "-C", str(src), "commit", "-q", "-m", "init"], check=True)

            stopped_boxes = []

            class BadSQLBox:
                def __init__(self, image="mysql:8.4"):
                    self.db = "aoci_realrepo"
                    self._secret = "super-secret-value-xyz"

                def start(self):
                    return self

                def apply_sql_file(self, p):
                    raise RuntimeError(f"apply bad.sql failed near {self._secret}")

                def secret_values(self):
                    return [self._secret]

                def stop(self):
                    stopped_boxes.append(True)

            def fake_run(binary, work, *args, check=False):
                if args[:1] == ("scan",):
                    return SimpleNamespace(returncode=0, stdout='{"fingerprint_count": 1}')
                return SimpleNamespace(returncode=0, stdout="{}")

            fake_upgrade = SimpleNamespace(run=fake_run)
            ev_dir = Path(tmp, "ev")
            with (
                patch.dict(sys.modules, mcp_upgrade=fake_upgrade),
                patch.object(DB, "sweep_stale_resources"),
                patch.object(DB, "MySQLRealRepoBox", BadSQLBox),
                redirect_stdout(io.StringIO()),
            ):
                rep, rep_path, failures = realrepo.run_single(
                    str(src), sys.executable, "badsql", wave=0, ignored_tree=0, no_overview=True,
                    database="mysql", database_order="evidence-first", database_sql=["sql/*.sql"],
                    docker_check=lambda: True, work_root=str(Path(tmp, "w")), evidence_dir=str(ev_dir),
                    allow_unpinned=True,
                )

            self.assertEqual(stopped_boxes, [True])
            self.assertEqual(rep["status"], "fail")
            self.assertTrue(os.path.isfile(rep_path))
            raw_saved = Path(rep_path).read_text(encoding="utf-8")
            self.assertNotIn("super-secret-value-xyz", raw_saved)
            self.assertIn("[REDACTED]", raw_saved)
            self.assertEqual(len(failures), 1)
            self.assertIn("database preparation failed", failures[0])
            self.assertNotIn("super-secret-value-xyz", failures[0])

    def test_run_single_fails_on_entry_sequence_sha256_mismatch(self):
        from unittest.mock import patch

        with tempfile.TemporaryDirectory() as tmp:
            src = Path(tmp, "demo")
            src.mkdir()
            subprocess.run(["git", "-C", str(src), "init", "-q"], check=True)
            subprocess.run(["git", "-C", str(src), "config", "user.email", "t@example.invalid"], check=True)
            subprocess.run(["git", "-C", str(src), "config", "user.name", "t"], check=True)
            Path(src, "a.go").write_text("package main\n", encoding="utf-8")
            subprocess.run(["git", "-C", str(src), "add", "a.go"], check=True)
            subprocess.run(["git", "-C", str(src), "commit", "-q", "-m", "init"], check=True)

            body_full = "<<<AOCI_OVERVIEW_BODY_BEGIN/v1 scope=all>>>\n===/<repository>/===\na.go[CG5T]: F:Alpha | R:- | A:- | S:-\n<<<AOCI_OVERVIEW_BODY_END/v1 scope=all>>>\n"
            sha_full = hashlib.sha256(body_full.encode("utf-8")).hexdigest()

            class BadSeqSHASession:
                def __init__(self, binary, work):
                    pass

                def __enter__(self):
                    return self

                def __exit__(self, *a):
                    return False

                def call(self, tool, args=None):
                    args = args or {}
                    if tool == "aoci_maintain":
                        return json.dumps({"status": "applied", "aligned": True})
                    if tool == "aoci_overview":
                        if args.get("probe"):
                            return json.dumps({"cognition_probe": {"version": "cognition-probe/v1", "digest": "p1", "ordinals": [1]}})
                        if args.get("probe_answers"):
                            return json.dumps({"probe_result": {"result": "pass"}})
                        if args.get("model_cognition_attestation"):
                            return "model_attestation: pass\ncognition_level: 4\ncognition_level_state: cognition_governed\n"
                        return (
                            "delivery_mode: full\ncompleted: true\nindex_sha256: " + "a" * 64 + "\n"
                            f"entry_count: 1\nestimated_tokens: 20\n"
                            f"body_sha256: {sha_full}\nbody_utf8_bytes: {len(body_full.encode('utf-8'))}\n"
                            "challenge_index_sha256: " + "a" * 64 + "\nchallenge_entry_sequence_sha256: " + "0" * 64 + "\n"
                            "challenge_entry_count: 1\nchallenge_digest: " + "c" * 64 + "\nchallenge_ordinals: 1\n"
                            + body_full
                        )
                    return json.dumps({"status": "applied"})

            def fake_run(binary, work, *args, check=False):
                if args[:2] == ("config", "get"):
                    return SimpleNamespace(returncode=0, stdout="24576\n")
                if args[:1] == ("scan",):
                    Path(work, "aoci.code.txt").write_text("#AOCI-CODE-VOLUME: 1\n", encoding="utf-8")
                    return SimpleNamespace(returncode=0, stdout='{"fingerprint_count": 1}')
                if args[:1] == ("verify",):
                    return SimpleNamespace(returncode=0, stdout='{"governance": {"code_drift": {}, "findings": []}}')
                return SimpleNamespace(returncode=0, stdout="{}")

            fake_upgrade = SimpleNamespace(
                Session=BadSeqSHASession,
                run=fake_run,
                verify_facts=lambda b, w: {"aligned": True, "code_object_count": 1},
            )
            with patch.dict(sys.modules, mcp_upgrade=fake_upgrade), redirect_stdout(io.StringIO()):
                rep, _, failures = realrepo.run_single(
                    str(src), sys.executable, "badsha", wave=0, ignored_tree=0,
                    work_root=str(Path(tmp, "w")), evidence_dir=str(Path(tmp, "ev")), allow_unpinned=True,
                )
            self.assertFalse(rep["overview"]["full"]["entry_sequence_sha256_match"])
            self.assertTrue(any("entry_sequence_sha256 mismatch" in f for f in failures), failures)


if __name__ == "__main__":
    unittest.main()

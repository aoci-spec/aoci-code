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


if __name__ == "__main__":
    unittest.main()

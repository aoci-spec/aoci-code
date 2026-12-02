#!/usr/bin/env python3
"""Real-repository track: a fresh local clone of a real third-party repository
-> init -> scan -> Maintain/update_entry rounds with realistic template Entries
(C8/C9 with long S for larger files) -> aligned -> update wave (touch N authored
files, re-align) -> one cognition_optimization batch beside the held sources
(#90) -> PreToolUse hook probe on an indexed file (#85). Every Maintain
response is measured in bytes and checked against the repository's effective
maintain_transport_budget_bytes. The template Entries carry no semantics, so
this track proves transport, batching, alignment and timing on real trees,
never cognition quality.

The scan report keeps its historical `seconds` total from init through scan.
`command_seconds` times init, config (when --parallel is set), and scan individually.

It is a run-by-name contract (scripts/blackbox/ladder.json), not a CI gate: it
needs local clones of the repositories (RuoYi and excalidraw are the two the
release record compares) and takes a few minutes per repository.

usage:
  realrepo.py <name-or-path> [<binary>] [options]
  realrepo.py --matrix=release [<binary>] --evidence=DIR [options]
"""
import argparse
from collections import Counter
from contextlib import ExitStack, contextmanager
import json
import os
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time

# The suites print fixture output that may carry Chinese text; on a Windows
# runner the console codec is cp1252, so print the report as UTF-8 regardless.
for _stream in (sys.stdout, sys.stderr):
    if hasattr(_stream, "reconfigure"):
        try:
            _stream.reconfigure(encoding="utf-8", errors="replace")
        except (ValueError, OSError):
            pass

HERE = os.path.dirname(os.path.abspath(__file__))
if HERE not in sys.path:
    sys.path.insert(0, HERE)
REPO_ROOT = os.path.dirname(os.path.dirname(HERE))

import overview_protocol as OV
import realrepo_db as DB
import realrepo_sources as SRC

SKIP_EXIT_CODE = 3

NEUTRAL_ROOT = "/<repository>"


class TerminationSignal(SystemExit):
    """Raised on SIGTERM/SIGHUP so finally blocks and ExitStack unwind cleanly."""


@contextmanager
def _termination_signal_handlers():
    """Convert SIGTERM (and SIGHUP where available) into TerminationSignal."""
    saved = {}

    def _handle(signum, _frame):
        raise TerminationSignal(128 + signum)

    for sig_name in ("SIGTERM", "SIGHUP"):
        sig = getattr(signal, sig_name, None)
        if sig is not None:
            try:
                saved[sig] = signal.signal(sig, _handle)
            except (ValueError, OSError):
                pass
    try:
        yield
    finally:
        for sig, prev in saved.items():
            try:
                signal.signal(sig, prev)
            except (ValueError, OSError):
                pass

LONG_S = (
    "Callers depend on the externally visible behavior of this file staying stable across refactors; "
    "keep its public names, error texts, and ordering as they are and change them only with the tests "
    "that pin them."
)

# Deterministic metrics compared between releases for first_build and update_wave.
# Higher counts are regressions for the first four (over_budget_rounds is the
# hard transport-budget gate); any change is a regression for entries_written
# on the same frozen repository. maintain_bytes_max and maintain_bytes_avg are
# advisory only because they fluctuate near the budget ceiling with clone label
# length and batch ordering.
COMPARE_PHASES = ("first_build", "update_wave")
DETERMINISTIC_METRICS = (
    ("rounds", "max"),
    ("mcp_calls", "max"),
    ("sibling_deliveries", "max"),
    ("over_budget_rounds", "max"),
    ("entries_written", "equal"),
)
ADVISORY_BYTE_METRICS = ("maintain_bytes_max", "maintain_bytes_avg")

RELEASE_MATRIX = (
    {"id": "ruoyi-fetch", "repo": "RuoYi", "label_suffix": "", "play": "fetch", "author_delay": 0.0},
    {"id": "excalidraw-fetch", "repo": "excalidraw", "label_suffix": "", "play": "fetch", "author_delay": 0.0},
    {"id": "excalidraw-alone", "repo": "excalidraw", "label_suffix": "-alone", "play": "alone", "author_delay": 0.1},
    {"id": "excalidraw-concurrent", "repo": "excalidraw", "label_suffix": "-concurrent", "play": "concurrent", "author_delay": 0.1},
)
RELEASE_DB_MATRIX = (
    {
        "id": "ruoyi-db-evidence-first",
        "repo": "RuoYi",
        "label_suffix": "-db-evidence-first",
        "play": "fetch",
        "author_delay": 0.0,
        "database": "mysql",
        "database_order": "evidence-first",
        "database_sql": ["sql/*.sql"],
    },
    {
        "id": "ruoyi-db-code-first",
        "repo": "RuoYi",
        "label_suffix": "-db-code-first",
        "play": "fetch",
        "author_delay": 0.0,
        "database": "mysql",
        "database_order": "code-first",
        "database_sql": ["sql/*.sql"],
    },
)


def default_binary():
    return os.path.join(REPO_ROOT, "build", "aoci.exe" if os.name == "nt" else "aoci")


def build_parser():
    parser = argparse.ArgumentParser(
        prog="realrepo.py",
        description=__doc__,
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    parser.add_argument(
        "positionals",
        nargs="*",
        metavar="ARGS",
        help="single mode: <name-or-path> [<binary>]; --matrix=release mode: [<binary>]",
    )
    parser.add_argument(
        "--binary",
        default=None,
        help="path to the aoci binary (alternative to positional <binary>; defaults to $AOCI_BIN or build/aoci)",
    )
    parser.add_argument(
        "--matrix",
        choices=("release",),
        default=None,
        help="run a predefined release matrix (RuoYi fetch, excalidraw fetch/alone/concurrent) and write summary.json",
    )
    parser.add_argument(
        "--evidence",
        default=None,
        help="fixed directory for report JSONs (and summary.json in --matrix mode)",
    )
    parser.add_argument(
        "--compare",
        default=None,
        help="previous release report JSON or evidence directory to compare deterministic counts and timings against",
    )
    parser.add_argument(
        "--accept-regression",
        default=None,
        help="non-empty reason allowing a deterministic regression under --compare; recorded in the report",
    )
    parser.add_argument("--wave", type=int, default=60, help="number of authored files to touch in update_wave (default: 60)")
    parser.add_argument("--label", default=None, help="report label (default: basename of binary)")
    parser.add_argument("--ignored-tree", type=int, default=3000, help="number of ignored node_modules packages to plant (default: 3000)")
    parser.add_argument("--sources", default=None, help="directory holding local clones (default: $AOCI_REALREPO_SOURCES or ~/aoci-demo-cand)")
    parser.add_argument("--work", default=None, help="directory for working clones (default: $AOCI_REALREPO_WORK or $TMPDIR/aoci-realrepo)")
    parser.add_argument("--parallel", type=int, default=None, help="set code_cognition_parallel_batches=N on the clone")
    parser.add_argument(
        "--play",
        choices=("alone", "fetch", "concurrent"),
        default=None,
        help="sibling authoring mode for single runs: alone, fetch (default), or concurrent (not allowed with --matrix)",
    )
    parser.add_argument(
        "--author-delay",
        type=float,
        default=None,
        help="simulated authoring delay in seconds per Entry for single runs (default: 0; not allowed with --matrix)",
    )
    parser.add_argument("--bare", action="store_true", help="submit only path and new_entry so the server completes bindings")
    parser.add_argument("--no-overview", action="store_true", help="skip the Overview delivery/probe/delta/compaction phase")
    parser.add_argument("--fetch", action="store_true", help="shallow-clone missing pinned source repositories from realrepo-sources.json into --sources")
    parser.add_argument("--allow-unpinned", action="store_true", help="allow a source repository whose HEAD does not match realrepo-sources.json (marks unpinned=true)")
    parser.add_argument(
        "--database",
        choices=("mysql",),
        default=None,
        help="enable the disposable-container database phase (mysql; requires Docker; not allowed with --matrix)",
    )
    parser.add_argument(
        "--mysql-image",
        default=None,
        help=f"Docker image for --database=mysql or --matrix database legs (default: {DB.DEFAULT_MYSQL_IMAGE})",
    )
    parser.add_argument(
        "--database-order",
        choices=("evidence-first", "code-first"),
        default=None,
        help="order of database evidence acceptance vs code first_build (default when --database is set: evidence-first; not allowed with --matrix)",
    )
    parser.add_argument(
        "--database-sql",
        action="append",
        default=None,
        help="repeatable glob relative to the repo root for SQL schema files to load (default when --database is set: sql/*.sql; not allowed with --matrix)",
    )
    return parser


def parse_args(argv=None):
    parser = build_parser()
    opts = parser.parse_args(argv)
    if opts.accept_regression is not None:
        reason = opts.accept_regression.strip()
        if not reason:
            parser.error("--accept-regression requires a non-empty reason")
        if not opts.compare:
            parser.error("--accept-regression requires --compare")
        opts.accept_regression = reason

    pos = list(opts.positionals)
    if opts.matrix:
        if len(pos) > 1:
            parser.error("--matrix accepts at most one positional argument (<binary>)")
        if pos and opts.binary:
            parser.error("specify the binary either positionally or with --binary, not both")
        if opts.play is not None or opts.author_delay is not None:
            parser.error("--play and --author-delay cannot be combined with --matrix")
        if opts.database is not None or opts.database_order is not None or opts.database_sql is not None:
            parser.error("--database, --database-order, and --database-sql cannot be combined with --matrix=release")
        if opts.mysql_image is None:
            opts.mysql_image = DB.DEFAULT_MYSQL_IMAGE
        opts.name_or_path = None
        opts.binary = pos[0] if pos else (opts.binary or os.environ.get("AOCI_BIN") or default_binary())
    else:
        if not pos:
            parser.error("missing <name-or-path> (or pass --matrix=release)")
        if len(pos) > 2:
            parser.error("expected at most two positional arguments: <name-or-path> [<binary>]")
        if len(pos) == 2 and opts.binary:
            parser.error("specify the binary either positionally or with --binary, not both")
        if opts.play is None:
            opts.play = "fetch"
        if opts.author_delay is None:
            opts.author_delay = 0.0
        if opts.database is None and (
            opts.database_order is not None or opts.database_sql is not None or opts.mysql_image is not None
        ):
            parser.error("--database-order, --database-sql, and --mysql-image require --database")
        if opts.database is not None:
            if opts.database_order is None:
                opts.database_order = "evidence-first"
            if opts.database_sql is None:
                opts.database_sql = ["sql/*.sql"]
            if opts.mysql_image is None:
                opts.mysql_image = DB.DEFAULT_MYSQL_IMAGE
        else:
            opts.mysql_image = DB.DEFAULT_MYSQL_IMAGE
        opts.name_or_path = pos[0]
        opts.binary = pos[1] if len(pos) == 2 else (opts.binary or os.environ.get("AOCI_BIN") or default_binary())

    if opts.label is None:
        opts.label = os.path.basename(opts.binary)
    return opts


def escale(lines):
    return "L" if lines > 400 else "M" if lines >= 200 else "S" if lines >= 100 else "T"


def template_entry(repo_name, rel, data):
    base = os.path.basename(rel)
    lines = data.count(b"\n") + (1 if data and not data.endswith(b"\n") else 0)
    scale = escale(lines)
    if scale == "L":
        return f"{base}[CG9{scale}]: F:Provides {base}, a large unit of the {repo_name} repository with its own public surface | R:- | A:- | S:{LONG_S} {LONG_S[:220]}"
    if scale == "M":
        return f"{base}[CG8{scale}]: F:Provides {base}, a mid-sized unit of the {repo_name} repository | R:- | A:- | S:{LONG_S}"
    return f"{base}[CG5{scale}]: F:Provides {base} for the {repo_name} repository | R:- | A:- | S:-"


def read_transport_budget(upgrade_mod, binary, work):
    """Read the effective maintain_transport_budget_bytes from the cloned repo."""
    proc = upgrade_mod.run(binary, work, "config", "get", "maintain_transport_budget_bytes", "--json", check=False)
    raw = (getattr(proc, "stdout", "") or "").strip()
    if getattr(proc, "returncode", 0) != 0 or not raw:
        raise RuntimeError(
            f"failed to read maintain_transport_budget_bytes from {work} "
            f"(exit={getattr(proc, 'returncode', '?')}): {raw[:200]}"
        )
    try:
        parsed = json.loads(raw)
    except ValueError as exc:
        raise RuntimeError(f"invalid maintain_transport_budget_bytes JSON {raw!r}: {exc}") from exc
    if isinstance(parsed, dict) and "value" in parsed:
        parsed = parsed["value"]
    if isinstance(parsed, bool) or not isinstance(parsed, int) or parsed <= 0:
        raise RuntimeError(f"maintain_transport_budget_bytes must be a positive integer, got {parsed!r}")
    return parsed


def _pct_delta(base, curr):
    if base is None or curr is None:
        return None
    if base == 0:
        return 0.0 if curr == 0 else None
    return round(((curr - base) / base) * 100.0, 1)


def compare_reports(current, baseline, baseline_path, accept_regression=None):
    """Compare deterministic counts and timing deltas against a baseline report.

    Deterministic regressions fail unless accept_regression provides a non-empty
    reason. Timing metrics (seconds, call_seconds) report percentage deltas only
    and never cause a failure. Fields absent from the baseline are skipped and
    recorded in `skipped`.
    """
    regressions = []
    skipped = []
    phases_out = {}

    for phase in COMPARE_PHASES:
        curr_phase = current.get(phase)
        base_phase = baseline.get(phase)
        phase_info = {"metrics": {}, "bytes": {}, "timings": {}, "skipped": []}
        if not isinstance(base_phase, dict):
            note = f"{phase}: missing in baseline"
            skipped.append(note)
            phase_info["skipped"].append(note)
            phases_out[phase] = phase_info
            continue
        if not isinstance(curr_phase, dict):
            reg = f"{phase}: missing in current report"
            regressions.append(reg)
            phase_info["skipped"].append(reg)
            phases_out[phase] = phase_info
            continue

        for field, rule in DETERMINISTIC_METRICS:
            if field not in base_phase or base_phase.get(field) is None:
                note = f"{phase}.{field}: missing in baseline"
                skipped.append(note)
                phase_info["skipped"].append(note)
                continue
            if field not in curr_phase or curr_phase.get(field) is None:
                reg = f"{phase}.{field}: missing in current report (baseline={base_phase[field]})"
                regressions.append(reg)
                phase_info["skipped"].append(reg)
                continue
            bval = base_phase[field]
            cval = curr_phase[field]
            delta = cval - bval
            regressed = (cval > bval) if rule == "max" else (cval != bval)
            phase_info["metrics"][field] = {
                "baseline": bval,
                "current": cval,
                "delta": delta,
                "status": "regression" if regressed else ("improved" if cval < bval else "equal"),
            }
            if regressed:
                regressions.append(f"{phase}.{field}: {bval} -> {cval} ({delta:+d})")

        # Byte comparisons: advisory only, never fail (over_budget_rounds is the hard gate).
        for field in ADVISORY_BYTE_METRICS:
            if field not in base_phase or base_phase.get(field) is None:
                note = f"{phase}.{field}: missing in baseline"
                skipped.append(note)
                phase_info["skipped"].append(note)
                continue
            if field not in curr_phase or curr_phase.get(field) is None:
                note = f"{phase}.{field}: missing in current report"
                skipped.append(note)
                phase_info["skipped"].append(note)
                continue
            bval = base_phase[field]
            cval = curr_phase[field]
            phase_info["bytes"][field] = {
                "baseline": bval,
                "current": cval,
                "delta": cval - bval,
                "pct_change": _pct_delta(float(bval), float(cval)),
            }

        # Timing comparisons: advisory only, never fail.
        if "seconds" in base_phase and base_phase.get("seconds") is not None and curr_phase.get("seconds") is not None:
            bsec = float(base_phase["seconds"])
            csec = float(curr_phase["seconds"])
            phase_info["timings"]["seconds"] = {
                "baseline": bsec,
                "current": csec,
                "pct_change": _pct_delta(bsec, csec),
            }
        elif "seconds" not in base_phase or base_phase.get("seconds") is None:
            note = f"{phase}.seconds: missing in baseline"
            skipped.append(note)
            phase_info["skipped"].append(note)

        base_calls = base_phase.get("call_seconds")
        curr_calls = curr_phase.get("call_seconds")
        if isinstance(base_calls, dict) and isinstance(curr_calls, dict):
            call_deltas = {}
            for tool in sorted(set(base_calls.keys()) | set(curr_calls.keys())):
                bc = base_calls.get(tool)
                cc = curr_calls.get(tool)
                if not isinstance(bc, dict):
                    note = f"{phase}.call_seconds.{tool}: missing in baseline"
                    skipped.append(note)
                    phase_info["skipped"].append(note)
                    continue
                if not isinstance(cc, dict):
                    continue
                tool_entry = {}
                for stat in ("total", "max", "avg"):
                    if stat in bc and bc.get(stat) is not None and cc.get(stat) is not None:
                        bv = float(bc[stat])
                        cv = float(cc[stat])
                        tool_entry[stat] = {"baseline": bv, "current": cv, "pct_change": _pct_delta(bv, cv)}
                if tool_entry:
                    call_deltas[tool] = tool_entry
            if call_deltas:
                phase_info["timings"]["call_seconds"] = call_deltas
        elif base_calls is None:
            note = f"{phase}.call_seconds: missing in baseline"
            skipped.append(note)
            phase_info["skipped"].append(note)

        phases_out[phase] = phase_info

    overview_out = _compare_overview(current.get("overview"), baseline.get("overview"), regressions, skipped)
    database_out = _compare_database(current.get("database"), baseline.get("database"), regressions, skipped)

    if regressions and accept_regression:
        status = "accepted_regression"
        passed = True
    elif regressions:
        status = "fail"
        passed = False
    else:
        status = "pass"
        passed = True

    result = {
        "baseline_path": baseline_path,
        "baseline_label": baseline.get("label"),
        "baseline_binary_version": baseline.get("binary_version"),
        "status": status,
        "passed": passed,
        "regressions": regressions,
        "skipped": skipped,
        "phases": phases_out,
        "overview": overview_out,
        "database": database_out,
    }
    if accept_regression:
        result["accepted_regression"] = accept_regression
    return result


DATABASE_COMPARE_SECTIONS = ("initial_build", "drift_wave")
DATABASE_STRICT_METRICS = (
    ("rounds", "max"),
    ("entries_written", "equal"),
    ("entries_removed", "equal"),
    ("over_budget_rounds", "max"),
)
DATABASE_ADVISORY_FIELDS = ("maintain_bytes_max", "maintain_bytes_avg", "seconds")


def _compare_database(curr_db, base_db, regressions, skipped):
    """Compare database rounds/table counts strictly and bytes/timings as advisory."""
    out = {"sections": {}, "skipped": []}
    curr_active = isinstance(curr_db, dict) and not curr_db.get("skipped") and bool(curr_db.get("engine"))
    base_active = isinstance(base_db, dict) and not base_db.get("skipped") and bool(base_db.get("engine"))
    if not base_active:
        if curr_active:
            note = "database: missing in baseline"
            skipped.append(note)
            out["skipped"].append(note)
        return out
    if not curr_active:
        reg = "database: missing or skipped in current report"
        regressions.append(reg)
        out["skipped"].append(reg)
        return out

    for sec in DATABASE_COMPARE_SECTIONS:
        csec = curr_db.get(sec)
        bsec = base_db.get(sec)
        sinfo = {"metrics": {}, "advisory": {}, "skipped": []}
        if not isinstance(bsec, dict):
            note = f"database.{sec}: missing in baseline"
            skipped.append(note)
            sinfo["skipped"].append(note)
            out["sections"][sec] = sinfo
            continue
        if not isinstance(csec, dict):
            reg = f"database.{sec}: missing in current report"
            regressions.append(reg)
            sinfo["skipped"].append(reg)
            out["sections"][sec] = sinfo
            continue
        for field, rule in DATABASE_STRICT_METRICS:
            if field not in bsec or bsec.get(field) is None:
                note = f"database.{sec}.{field}: missing in baseline"
                skipped.append(note)
                sinfo["skipped"].append(note)
                continue
            if field not in csec or csec.get(field) is None:
                reg = f"database.{sec}.{field}: missing in current report (baseline={bsec[field]})"
                regressions.append(reg)
                sinfo["skipped"].append(reg)
                continue
            bval = bsec[field]
            cval = csec[field]
            delta = cval - bval
            regressed = (cval > bval) if rule == "max" else (cval != bval)
            sinfo["metrics"][field] = {
                "baseline": bval,
                "current": cval,
                "delta": delta,
                "status": "regression" if regressed else ("improved" if cval < bval else "equal"),
            }
            if regressed:
                regressions.append(f"database.{sec}.{field}: {bval} -> {cval} ({delta:+d})")
        for field in DATABASE_ADVISORY_FIELDS:
            if field in bsec and bsec.get(field) is not None and csec.get(field) is not None:
                bv = float(bsec[field])
                cv = float(csec[field])
                sinfo["advisory"][field] = {
                    "baseline": bsec[field],
                    "current": csec[field],
                    "delta": round(cv - bv, 3) if isinstance(csec[field], float) else (csec[field] - bsec[field]),
                    "pct_change": _pct_delta(bv, cv),
                }
        out["sections"][sec] = sinfo
    return out


OVERVIEW_STRICT_SECTIONS = ("full", "compaction_reload")
OVERVIEW_ADVISORY_SECTIONS = ("full", "delta", "compaction_reload")
OVERVIEW_ADVISORY_FIELDS = (
    "body_utf8_bytes",
    "chunk_bytes_max",
    "chunk_bytes_avg",
    "total_seconds",
    "chunk_seconds_max",
    "attest_seconds",
)


def _compare_overview(curr_ov, base_ov, regressions, skipped):
    """Compare Overview chunk counts (strict) and bytes/timings/delta mode (advisory)."""
    out = {"metrics": {}, "advisory": {}, "notes": [], "skipped": []}
    if not isinstance(base_ov, dict) or base_ov.get("skipped"):
        note = "overview: missing in baseline"
        skipped.append(note)
        out["skipped"].append(note)
        return out
    if not isinstance(curr_ov, dict) or curr_ov.get("skipped"):
        reg = "overview: skipped or missing in current report"
        regressions.append(reg)
        out["skipped"].append(reg)
        return out

    for sec in OVERVIEW_STRICT_SECTIONS:
        csec = curr_ov.get(sec)
        bsec = base_ov.get(sec)
        if not isinstance(bsec, dict) or bsec.get("chunk_count") is None:
            note = f"overview.{sec}.chunk_count: missing in baseline"
            skipped.append(note)
            out["skipped"].append(note)
            continue
        if not isinstance(csec, dict) or csec.get("chunk_count") is None:
            reg = f"overview.{sec}.chunk_count: missing in current report (baseline={bsec['chunk_count']})"
            regressions.append(reg)
            out["skipped"].append(reg)
            continue
        bval = bsec["chunk_count"]
        cval = csec["chunk_count"]
        delta = cval - bval
        regressed = cval > bval
        out["metrics"][f"{sec}.chunk_count"] = {
            "baseline": bval,
            "current": cval,
            "delta": delta,
            "status": "regression" if regressed else ("improved" if cval < bval else "equal"),
        }
        if regressed:
            regressions.append(f"overview.{sec}.chunk_count: {bval} -> {cval} ({delta:+d})")

    for sec in OVERVIEW_ADVISORY_SECTIONS:
        csec = curr_ov.get(sec)
        bsec = base_ov.get(sec)
        if not isinstance(csec, dict) or not isinstance(bsec, dict):
            continue
        sec_adv = {}
        for field in OVERVIEW_ADVISORY_FIELDS:
            if field in bsec and bsec.get(field) is not None and csec.get(field) is not None:
                bv = float(bsec[field])
                cv = float(csec[field])
                sec_adv[field] = {"baseline": bsec[field], "current": csec[field], "pct_change": _pct_delta(bv, cv)}
        if sec_adv:
            out["advisory"][sec] = sec_adv

    # Delta delivery_mode / fallback_reason changes are advisory notes only.
    cdelta = curr_ov.get("delta")
    bdelta = base_ov.get("delta")
    if isinstance(cdelta, dict) and isinstance(bdelta, dict):
        for field in ("delivery_mode", "fallback_reason", "delta_object_count"):
            if bdelta.get(field) != cdelta.get(field):
                out["notes"].append(f"overview.delta.{field}: {bdelta.get(field)!r} -> {cdelta.get(field)!r}")

    return out


def _report_key(doc):
    fb = doc.get("first_build") or {}
    db = doc.get("database") or {}
    db_active = isinstance(db, dict) and not db.get("skipped") and db.get("engine")
    return (
        doc.get("repo"),
        fb.get("play", "fetch"),
        round(float(fb.get("author_delay_per_entry", 0.0) or 0.0), 6),
        db.get("engine") if db_active else None,
        db.get("order") if db_active else None,
    )


def _base_label(label):
    if not isinstance(label, str):
        return ""
    for suffix in ("-alone", "-concurrent", "-db-evidence-first", "-db-code-first"):
        if label.endswith(suffix):
            return label[: -len(suffix)]
    return label


def resolve_baseline_report(compare_path, repo, play, author_delay, database=None, database_order=None):
    """Locate and load the baseline report JSON from a file or evidence directory."""
    if os.path.isfile(compare_path):
        with open(compare_path, encoding="utf-8") as fh:
            return os.path.abspath(compare_path), json.load(fh)
    if not os.path.isdir(compare_path):
        raise RuntimeError(f"--compare target not found: {compare_path}")

    wanted = (repo, play, round(float(author_delay), 6), database, database_order if database else None)

    # 1. Prefer summary.json when comparing against an evidence directory produced by --matrix.
    summary_path = os.path.join(compare_path, "summary.json")
    if os.path.isfile(summary_path):
        with open(summary_path, encoding="utf-8") as fh:
            summary = json.load(fh)
        for run in summary.get("runs") or []:
            rdb = run.get("database") or {}
            rdb_active = isinstance(rdb, dict) and not rdb.get("skipped") and rdb.get("engine")
            key = (
                run.get("repo"),
                run.get("play", "fetch"),
                round(float(run.get("author_delay", 0.0) or 0.0), 6),
                rdb.get("engine") if rdb_active else None,
                rdb.get("order") if rdb_active else None,
            )
            if key != wanted:
                continue
            cand_path = run.get("report_path") or ""
            if cand_path and not os.path.isabs(cand_path):
                cand_path = os.path.join(compare_path, cand_path)
            if not os.path.isfile(cand_path) and cand_path:
                alt = os.path.join(compare_path, os.path.basename(cand_path))
                if os.path.isfile(alt):
                    cand_path = alt
            if os.path.isfile(cand_path):
                with open(cand_path, encoding="utf-8") as rfh:
                    return os.path.abspath(cand_path), json.load(rfh)

    # 2. Scan realrepo JSON reports in the directory (ignoring summary.json and *.perf.json).
    all_reports = []
    for entry in sorted(os.listdir(compare_path)):
        if not entry.endswith(".json") or entry == "summary.json" or entry.endswith(".perf.json"):
            continue
        full = os.path.join(compare_path, entry)
        if not os.path.isfile(full):
            continue
        try:
            with open(full, encoding="utf-8") as fh:
                doc = json.load(fh)
        except ValueError:
            continue
        if isinstance(doc, dict) and doc.get("repo") and isinstance(doc.get("first_build"), dict):
            all_reports.append((os.path.abspath(full), doc))

    matches = [(p, doc) for p, doc in all_reports if _report_key(doc) == wanted]
    if not matches:
        if database:
            return None, None
        raise RuntimeError(
            f"no baseline report in {compare_path} matching repo={repo!r} play={play!r} author_delay={author_delay}"
        )
    if len(matches) == 1:
        return matches[0]

    # Multiple reports share the same (repo, play, delay) — for example a release
    # directory that also keeps historical comparison baselines alongside the
    # current release's four-leg set. Use the unique base label shared by the
    # single-match legs in the directory when unambiguous.
    grouped = {}
    for p, doc in all_reports:
        grouped.setdefault(_report_key(doc), []).append((p, doc))
    other_labels = Counter(
        _base_label(items[0][1].get("label"))
        for key, items in grouped.items()
        if key != wanted and len(items) == 1 and _base_label(items[0][1].get("label"))
    )
    if other_labels:
        top = other_labels.most_common(2)
        if len(top) == 1 or top[0][1] > top[1][1]:
            top_label = top[0][0]
            narrowed = [(p, doc) for p, doc in matches if _base_label(doc.get("label")) == top_label]
            if len(narrowed) == 1:
                return narrowed[0]

    names = ", ".join(os.path.basename(p) for p, _ in matches)
    raise RuntimeError(
        f"ambiguous baseline reports in {compare_path} for repo={repo!r} play={play!r} author_delay={author_delay}: "
        f"{names}; pass the specific report JSON file to --compare"
    )


def format_comparison(comp):
    lines = [
        f"compare ({comp['status']}): baseline={comp['baseline_path']} "
        f"(label={comp.get('baseline_label') or '-'})"
    ]
    for phase in COMPARE_PHASES:
        pinfo = (comp.get("phases") or {}).get(phase) or {}
        metrics = pinfo.get("metrics") or {}
        if metrics:
            parts = []
            for field, _ in DETERMINISTIC_METRICS:
                if field not in metrics:
                    continue
                m = metrics[field]
                tag = "!" if m["status"] == "regression" else ""
                parts.append(f"{field}={m['baseline']}->{m['current']}({m['delta']:+d}){tag}")
            lines.append(f"  {phase} counts: " + ", ".join(parts))
        byte_stats = pinfo.get("bytes") or {}
        if byte_stats:
            bparts = []
            for field in ADVISORY_BYTE_METRICS:
                if field not in byte_stats:
                    continue
                b = byte_stats[field]
                pct = f", {b['pct_change']:+.1f}%" if b["pct_change"] is not None else ""
                bparts.append(f"{field}={b['baseline']}->{b['current']}({b['delta']:+d}{pct})")
            if bparts:
                lines.append(f"  {phase} bytes (advisory): " + ", ".join(bparts))
        timings = pinfo.get("timings") or {}
        tparts = []
        if "seconds" in timings:
            s = timings["seconds"]
            pct = f"{s['pct_change']:+.1f}%" if s["pct_change"] is not None else "n/a"
            tparts.append(f"seconds={s['baseline']}s->{s['current']}s({pct})")
        for tool, stats in sorted((timings.get("call_seconds") or {}).items()):
            tot = stats.get("total")
            if tot:
                pct = f"{tot['pct_change']:+.1f}%" if tot["pct_change"] is not None else "n/a"
                tparts.append(f"{tool}.total={tot['baseline']}s->{tot['current']}s({pct})")
        if tparts:
            lines.append(f"  {phase} timings (advisory): " + ", ".join(tparts))
        for note in pinfo.get("skipped") or []:
            lines.append(f"  skipped: {note}")
    ov = comp.get("overview") or {}
    if ov.get("metrics"):
        oparts = []
        for k, m in sorted(ov["metrics"].items()):
            tag = "!" if m["status"] == "regression" else ""
            oparts.append(f"{k}={m['baseline']}->{m['current']}({m['delta']:+d}){tag}")
        lines.append("  overview counts: " + ", ".join(oparts))
    for sec, stats in sorted((ov.get("advisory") or {}).items()):
        aparts = []
        for field in OVERVIEW_ADVISORY_FIELDS:
            if field in stats:
                s = stats[field]
                pct = f"{s['pct_change']:+.1f}%" if s["pct_change"] is not None else "n/a"
                aparts.append(f"{field}={s['baseline']}->{s['current']}({pct})")
        if aparts:
            lines.append(f"  overview.{sec} (advisory): " + ", ".join(aparts))
    for note in ov.get("notes") or []:
        lines.append(f"  overview note (advisory): {note}")
    for note in ov.get("skipped") or []:
        lines.append(f"  skipped: {note}")
    db = comp.get("database") or {}
    for sec in DATABASE_COMPARE_SECTIONS:
        sinfo = (db.get("sections") or {}).get(sec) or {}
        if sinfo.get("metrics"):
            dparts = []
            for field, _ in DATABASE_STRICT_METRICS:
                if field not in sinfo["metrics"]:
                    continue
                m = sinfo["metrics"][field]
                tag = "!" if m["status"] == "regression" else ""
                dparts.append(f"{field}={m['baseline']}->{m['current']}({m['delta']:+d}){tag}")
            if dparts:
                lines.append(f"  database.{sec} counts: " + ", ".join(dparts))
        if sinfo.get("advisory"):
            aparts = []
            for field in DATABASE_ADVISORY_FIELDS:
                if field in sinfo["advisory"]:
                    s = sinfo["advisory"][field]
                    pct = f"{s['pct_change']:+.1f}%" if s["pct_change"] is not None else "n/a"
                    aparts.append(f"{field}={s['baseline']}->{s['current']}({pct})")
            if aparts:
                lines.append(f"  database.{sec} (advisory): " + ", ".join(aparts))
        for note in sinfo.get("skipped") or []:
            lines.append(f"  skipped: {note}")
    for note in db.get("skipped") or []:
        lines.append(f"  skipped: {note}")
    if comp.get("accepted_regression") and comp.get("regressions"):
        lines.append(f"  ACCEPTED REGRESSION ({comp['accepted_regression']}): " + "; ".join(comp["regressions"]))
    return "\n".join(lines)


def run_single(
    name_or_path,
    binary,
    label,
    wave=60,
    ignored_tree=3000,
    sources=None,
    work_root=None,
    evidence_dir=None,
    parallel=None,
    play="fetch",
    author_delay=0.0,
    bare=False,
    compare=None,
    accept_regression=None,
    no_overview=False,
    fetch=False,
    allow_unpinned=False,
    database=None,
    mysql_image=DB.DEFAULT_MYSQL_IMAGE,
    database_order="evidence-first",
    database_sql=None,
    docker_check=None,
):
    if not os.path.isfile(binary):
        raise SystemExit(f"binary not found: {binary}")
    os.environ["AOCI_BIN"] = binary

    work_dir_root = work_root or os.environ.get("AOCI_REALREPO_WORK") or os.path.join(tempfile.gettempdir(), "aoci-realrepo")
    os.makedirs(work_dir_root, exist_ok=True)
    report_dir = evidence_dir or work_dir_root
    os.makedirs(report_dir, exist_ok=True)

    if database == "mysql":
        has_docker = (docker_check or DB.docker_available)()
        if not has_docker:
            repo_label = os.path.basename(os.path.abspath(name_or_path).rstrip("/\\")) if os.path.isdir(os.path.join(name_or_path, ".git")) else name_or_path
            report = {
                "repo": repo_label,
                "binary": binary,
                "label": label,
                "status": "skipped",
                "started": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
                "database": {
                    "skipped": True,
                    "reason": "docker unavailable",
                    "engine": "mysql",
                    "mysql_image": mysql_image,
                    "order": database_order,
                },
            }
            report_path = os.path.join(report_dir, f"{repo_label}-{label}.json")
            with open(report_path, "w", encoding="utf-8") as fh:
                json.dump(report, fh, indent=1)
            print(f"SKIP: {repo_label}-{label} database phase skipped (docker unavailable); report={report_path}", flush=True)
            return report, report_path, []
        DB.sweep_stale_resources()

    import mcp_upgrade as U

    try:
        src_info = SRC.resolve_source_repo(
            name_or_path,
            sources_dir=sources,
            fetch=fetch,
            allow_unpinned=allow_unpinned,
        )
    except RuntimeError as exc:
        raise SystemExit(str(exc)) from exc
    name = src_info["name"]
    src = src_info["source"]

    work = os.path.join(work_dir_root, f"{name}-{label}")
    shutil.rmtree(work, ignore_errors=True)
    subprocess.run(["git", "clone", "-q", "--local", "--no-hardlinks", src, work], check=True)
    subprocess.run(["git", "-C", work, "config", "user.email", "probe@example.invalid"], check=True)
    subprocess.run(["git", "-C", work, "config", "user.name", "probe"], check=True)
    for junk in (".aoci", "aoci.txt", "aoci.meta.txt", "aoci.code.txt"):
        p = os.path.join(work, junk)
        if os.path.isdir(p):
            shutil.rmtree(p)
        elif os.path.exists(p):
            os.remove(p)

    report = {
        "repo": name,
        "source": src,
        "source_commit": src_info["source_commit"],
        "pinned_commit": src_info["pinned_commit"],
        "unpinned": src_info["unpinned"],
        "binary": binary,
        "label": label,
        "started": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
    }
    try:
        report["binary_version"] = subprocess.run(
            [binary, "--version"],
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=30,
        ).stdout.strip()
    except Exception as exc:  # noqa: BLE001 - recorded, not fatal
        report["binary_version"] = f"unavailable: {exc}"

    if ignored_tree > 0:
        # #97 stress: a git-ignored node_modules tree with a symlink back into
        # itself. git must account for it as one entry, so scan time and the
        # inventory's ignored count must not scale with ignored_tree.
        for i in range(ignored_tree):
            d = os.path.join(work, "node_modules", f"pkg{i:04d}")
            os.makedirs(d, exist_ok=True)
            with open(os.path.join(d, "index.js"), "w", encoding="utf-8") as fh:
                fh.write("module.exports = %d;\n" % i)
        try:
            os.symlink(os.path.join("..", "node_modules"), os.path.join(work, "node_modules", "loop"))
        except OSError:
            pass

        # Ask git whether the planted tree is ignored instead of searching .gitignore
        # for the word: a rule for a nested web/node_modules/ only would pass a
        # substring test and leave the root tree to be authored file by file.
        def planted_tree_ignored():
            probe = subprocess.run(["git", "-C", work, "check-ignore", "-q", "node_modules/pkg0000/index.js"])
            if probe.returncode not in (0, 1):
                raise SystemExit(f"git check-ignore failed in {work} (exit {probe.returncode})")
            return probe.returncode == 0

        if not planted_tree_ignored():
            gi = os.path.join(work, ".gitignore")
            existing = open(gi, encoding="utf-8").read() if os.path.exists(gi) else ""
            with open(gi, "a", encoding="utf-8") as fh:
                fh.write(("" if not existing or existing.endswith("\n") else "\n") + "node_modules/\n")
            subprocess.run(["git", "-C", work, "add", ".gitignore"], check=True)
            subprocess.run(["git", "-C", work, "commit", "-q", "-m", "ignore node_modules"], check=True)
            if not planted_tree_ignored():
                raise SystemExit(f"the planted node_modules tree is still not ignored in {work}; a negation rule overrides node_modules/")

    t0 = time.time()
    init_start = time.perf_counter()
    U.run(binary, work, "init", "--locale", "en-US", check=True)
    command_seconds = {"init": round(time.perf_counter() - init_start, 3)}
    if parallel is not None:
        config_start = time.perf_counter()
        U.run(binary, work, "config", "set", "code_cognition_parallel_batches", str(parallel), check=True)
        command_seconds["config"] = round(time.perf_counter() - config_start, 3)
    scan_start = time.perf_counter()
    p = U.run(binary, work, "scan", "--json", check=True)
    command_seconds["scan"] = round(time.perf_counter() - scan_start, 3)
    scan = json.loads(p.stdout)
    report["scan"] = {
        "fingerprints": scan.get("fingerprint_count"),
        "skipped_sources": scan.get("skipped_sources"),
        "authoring_estimate": scan.get("authoring_estimate"),
        "seconds": round(time.time() - t0, 1),
        "command_seconds": command_seconds,
    }
    p = U.run(binary, work, "scope", "status", "--json", check=False)
    try:
        st = json.loads(p.stdout)
        ev = st.get("evaluation") or {}
        summ = ev.get("safe_inventory") or {}
        paths = [e.get("path") for k in ("index", "observe", "exclude") for e in (ev.get(k) or [])]
        report["scan"]["ignored_tree"] = {
            "planted": ignored_tree,
            "inventory_ignored": summ.get("ignored"),
            "collapsed": "node_modules/" in paths,
            "descended": any(x.startswith("node_modules/pkg") for x in paths if x),
        }
    except ValueError:
        report["scan"]["ignored_tree"] = {"planted": ignored_tree, "error": p.stdout[:200]}
    print("scan:", json.dumps(report["scan"]), flush=True)

    def timed_cli(*cli_args):
        """Seconds one CLI command takes against the work tree; the exit code rides along."""
        t = time.time()
        proc = U.run(binary, work, *cli_args)
        return {"seconds": round(time.time() - t, 2), "exit": proc.returncode}

    def author_rounds(session, phase, budget, max_rounds=400, stop_on_database_ready=False):
        rounds, written, stopped, sizes, included, existing, deliveries = 0, 0, None, [], [], 0, 0
        # The two numbers the user waits on (2026-11-01): rounds to the first
        # aligned build, and MCP calls from the first Maintain to the proof that
        # the closing is done. The final Apply carries that proof (terminal_proof),
        # so the loop ends there instead of asking Maintain once more.
        proof, removed = None, 0
        # Per-tool wall time: how much of a round AOCI itself spends, apart from
        # the model's authoring time this harness does not have. The split between
        # Maintain and update_entry is what the performance work reads.
        calls, calls_lock = {}, threading.Lock()

        def timed(tool, tool_args=None, on=None):
            t = time.time()
            text = (on or session).call(tool, tool_args)
            spent = time.time() - t
            with calls_lock:
                c = calls.setdefault(tool, [0, 0.0, 0.0])
                c[0] += 1
                c[1] += spent
                c[2] = max(c[2], spent)
            return text

        def author_and_apply(batch, extra, on=None):
            """Authors one delivered batch and submits it on the given session."""
            cands = batch.get("candidates") or []
            entries = []
            for c in cands:
                rel = c["path"]
                with open(os.path.join(work, rel), "rb") as fh:
                    data = fh.read()
                item = {"path": rel, "new_entry": template_entry(name, rel, data)}
                if not bare:
                    item.update({"source_sha256": c["source_sha256"], "candidate_id": c["candidate_id"]})
                entries.append(item)
            if author_delay > 0:
                time.sleep(author_delay * len(cands))
            request = {"code_batch_id": (batch.get("code_plan") or {}).get("batch_id"), "entries": entries}
            request.update(extra)
            return json.loads(timed("aoci_update_entry", request, on=on))

        workers = []

        def worker(index):
            """The MCP session of subagent number index, opened on first use."""
            while len(workers) <= index:
                workers.append(U.Session(binary, work).__enter__())
            return workers[index]

        while rounds < max_rounds:
            text = timed("aoci_maintain")
            m = json.loads(text)
            rounds += 1
            sizes.append(len(text.encode("utf-8")))
            status = m.get("status")
            if status == "applied" and m.get("aligned") is True:
                rounds -= 1
                sizes.pop()
                break
            if status != "repair_required":
                stopped = {
                    "round": rounds,
                    "status": status,
                    "result": m.get("result"),
                    "next_action": m.get("next_action"),
                    "findings": [f.get("code") for f in ((m.get("governance") or {}).get("findings") or [])][:8],
                }
                break
            if stop_on_database_ready:
                raw_cands = m.get("candidates") or []
                if m.get("database_bootstrap") or (
                    raw_cands and all(
                        c.get("domain") == "database" or str(c.get("object_ref", "")).startswith("database://")
                        for c in raw_cands
                    )
                ):
                    rounds -= 1
                    sizes.pop()
                    break
            plan = m.get("code_plan") or {}
            # What rides beside the batch since 2026-11-01: the Observe review the
            # posture lets the model confirm, and the Code orphans to drop.
            extra = {}
            review = m.get("observe_review") or {}
            if ((review.get("confirm_request") or {}).get("tool") == "aoci_update_entry") and review.get("review_digest"):
                extra["observe_review"] = {"review_digest": review["review_digest"], "reviewed_by": "realrepo-harness"}
            orphans = [o for o in (m.get("orphan_remove_candidates") or []) if isinstance(o, str) and o.startswith("code:")]
            if orphans:
                extra["removals"] = [{"path": o} for o in orphans]
            if not (m.get("candidates") or []) and orphans:
                r = json.loads(timed("aoci_update_entry", dict(extra)))
                if r.get("status") != "applied":
                    stopped = {"round": rounds, "update_status": r.get("status"), "findings": (r.get("findings") or [])[:5], "message": str(r)[:300]}
                    break
                removed += r.get("applied", 0)
                proof = r.get("terminal_proof")
                if r.get("aligned") is True and (proof or {}).get("aligned") is True:
                    break
                continue
            # A round under parallel batches also lists the siblings issued ahead.
            outstanding = [x for x in (plan.get("siblings") or []) if x.get("state") in ("issued", "delivered")]
            results = []
            if play == "concurrent" and outstanding:
                # Every sibling in its own session at once, the first on this one:
                # what a Host does when it hands siblings to subagents.
                slots = [None] * (1 + len(outstanding))

                def play_first(first_extra=dict(extra)):
                    slots[0] = (m, author_and_apply(m, first_extra))

                def play_sibling(position, batch_id):
                    on = worker(position - 1)
                    sibling_text = timed("aoci_maintain", {"batch_id": batch_id, "include_instructions": True}, on=on)
                    with calls_lock:
                        sizes.append(len(sibling_text.encode("utf-8")))
                    delivered = json.loads(sibling_text)
                    slots[position] = (delivered, author_and_apply(delivered, {}, on=on))

                for position in range(len(outstanding)):
                    worker(position)
                threads = [threading.Thread(target=play_first)] + [
                    threading.Thread(target=play_sibling, args=(position + 1, sibling.get("batch_id")))
                    for position, sibling in enumerate(outstanding)
                ]
                for thread in threads:
                    thread.start()
                for thread in threads:
                    thread.join()
                deliveries += len(outstanding)
                results = [slot for slot in slots if slot is not None]
                if len(results) != len(slots):
                    stopped = {"round": rounds, "update_status": "worker_failed", "message": "a concurrent session raised before it answered"}
            else:
                batches = [m]
                if play == "fetch":
                    for sibling in plan.get("siblings") or []:
                        if sibling.get("state") == "applied":
                            continue
                        sibling_text = timed("aoci_maintain", {"batch_id": sibling.get("batch_id")})
                        sizes.append(len(sibling_text.encode("utf-8")))
                        deliveries += 1
                        batches.append(json.loads(sibling_text))
                for batch in batches:
                    results.append((batch, author_and_apply(batch, extra)))
                    extra = {}
                    if results[-1][1].get("status") != "applied":
                        break
            for batch, r in results:
                cands = batch.get("candidates") or []
                included.append((batch.get("code_plan") or {}).get("included"))
                existing += sum(1 for c in cands if c.get("existing_entry"))
                if r.get("status") != "applied":
                    stopped = stopped or {"round": rounds, "update_status": r.get("status"), "findings": (r.get("findings") or [])[:5], "message": str(r)[:300]}
                    continue
                written += r.get("applied", 0)
                if r.get("terminal_proof"):
                    proof = r.get("terminal_proof")
            r = next((x for _, x in results if x.get("aligned") is True), results[-1][1] if results else {})
            if stopped:
                break
            if proof and proof.get("aligned") is True and r.get("aligned") is True:
                # The closing is proved by the Apply itself: no further call.
                break
            if stop_on_database_ready and proof and proof.get("governance_result") == "evidence_required":
                # Code authoring finished while accepted database evidence awaits bootstrap.
                break
            if rounds % 10 == 0:
                print(f"{phase} round {rounds}: applied {written}, remaining {plan.get('remaining')}, max bytes {max(sizes)}", flush=True)
        for opened in workers:
            opened.__exit__(None, None, None)
        mcp_calls = sum(c[0] for c in calls.values())
        return {
            "rounds": rounds,
            "entries_written": written,
            "entries_removed": removed,
            "stopped": stopped,
            "parallel": parallel if parallel is not None else "default",
            "play": play,
            "sessions": 1 + len(workers),
            "author_delay_per_entry": author_delay,
            "bare_bindings": bare,
            "sibling_deliveries": deliveries,
            "included_per_batch": included[:40],
            # calls_to_closing: every MCP call from the first Maintain to the
            # proof the closing is done, with nothing to run afterwards.
            "mcp_calls": mcp_calls,
            "calls_to_closing": mcp_calls,
            "closing_proved_by_apply": bool(proof and proof.get("aligned") is True),
            "terminal_proof": {k: (proof or {}).get(k) for k in ("governance_result", "aligned", "check_passed", "guide_complete", "guide_next_action")} if proof else None,
            "maintain_bytes_max": max(sizes) if sizes else 0,
            "maintain_bytes_avg": (sum(sizes) // len(sizes)) if sizes else 0,
            "included_min": min(i for i in included if i) if included else 0,
            "included_max": max(i for i in included if i) if included else 0,
            "existing_entries_seen": existing,
            "over_budget_rounds": sum(1 for s in sizes if s > budget),
            "call_seconds": {
                tool: {"count": c[0], "total": round(c[1], 2), "max": round(c[2], 2), "avg": round(c[1] / c[0], 3)}
                for tool, c in sorted(calls.items())
            },
        }

    def _code_drift_count():
        vp = U.run(binary, work, "verify", "--json", check=False)
        try:
            vdoc = json.loads(vp.stdout)
        except ValueError:
            return None
        cd = ((vdoc.get("governance") or {}).get("code_drift") or {})
        return sum(len(cd.get(k) or []) for k in ("missing", "orphan", "stale", "unbaselined"))

    db_report = None
    db_secrets = []

    with ExitStack() as db_stack:
        db_box = None
        sql_patterns = database_sql or ["sql/*.sql"]
        sql_rel_files = []
        if database == "mysql":
            try:
                sql_paths = DB.resolve_sql_files(work, sql_patterns)
                sql_rel_files = [os.path.relpath(p, work).replace("\\", "/") for p in sql_paths]
                db_box = DB.MySQLRealRepoBox(image=mysql_image)
                db_stack.callback(db_box.stop)
                db_box.start()
                for sp in sql_paths:
                    db_box.apply_sql_file(sp)
                db_box.create_readonly_user()
                db_secrets = db_box.secret_values()
            except Exception as exc:  # noqa: BLE001 - write a redacted failure report while ExitStack tears down
                err_secrets = db_box.secret_values() if db_box is not None else ()
                err_msg = DB.redact_secrets(str(exc), err_secrets)
                report["status"] = "fail"
                report["database"] = {
                    "skipped": False,
                    "engine": "mysql",
                    "mysql_image": mysql_image,
                    "order": database_order,
                    "source_id": DB.DEFAULT_SOURCE_ID,
                    "sql_files": sql_rel_files,
                    "preparation_error": err_msg,
                }
                report["total_seconds"] = round(time.time() - t0, 1)
                failure = f"database preparation failed: {err_msg}"
                report_path = os.path.join(report_dir, f"{name}-{label}.json")
                with open(report_path, "w", encoding="utf-8") as fh:
                    fh.write(DB.redact_secrets(json.dumps(report, indent=1), err_secrets))
                print("report:", report_path, flush=True)
                print("FAIL:", failure, flush=True)
                return report, report_path, [failure]
            prev_dsn = os.environ.get(DB.DEFAULT_CREDENTIAL_ENV)

            def _restore_dsn(old=prev_dsn):
                if old is None:
                    os.environ.pop(DB.DEFAULT_CREDENTIAL_ENV, None)
                else:
                    os.environ[DB.DEFAULT_CREDENTIAL_ENV] = old

            os.environ[DB.DEFAULT_CREDENTIAL_ENV] = db_box.reader_dsn()
            db_stack.callback(_restore_dsn)
            db_report = {
                "skipped": False,
                "engine": "mysql",
                "mysql_image": mysql_image,
                "server_version": db_box.server_version,
                "order": database_order,
                "source_id": DB.DEFAULT_SOURCE_ID,
                "database_name": db_box.db,
                "credential_env": DB.DEFAULT_CREDENTIAL_ENV,
                "sql_files": sql_rel_files,
            }

            if database_order == "evidence-first":
                db_report["evidence_setup"] = DB.setup_database_evidence(
                    U, binary, work, DB.DEFAULT_SOURCE_ID, db_box.db, DB.DEFAULT_CREDENTIAL_ENV, db_secrets
                )
                print("database.evidence_setup:", json.dumps(db_report["evidence_setup"]), flush=True)

        # phase 1: first build
        # Read the effective transport budget inside the authoring phase so the
        # pre-authoring scan timing sequence stays identical to historical baselines.
        t1 = time.time()
        with U.Session(binary, work) as s:
            budget = read_transport_budget(U, binary, work)
            report["transport_budget_bytes"] = budget
            report["first_build"] = author_rounds(
                s, "build", budget, stop_on_database_ready=(database == "mysql" and database_order == "evidence-first")
            )
        report["first_build"]["seconds"] = round(time.time() - t1, 1)
        # The CLI readers as a cross-check of the terminal proof the Apply carried;
        # since 2026-11-01 they are no part of the closing a Host pays for.
        report["first_build"]["cli_crosscheck_seconds"] = {
            "verify": timed_cli("verify", "--json"),
            "check": timed_cli("check", "--json"),
            "guide": timed_cli("index", "agent", "guide", "--agent", "claude", "--json"),
        }
        v = U.verify_facts(binary, work)
        report["first_build"]["verify_aligned"] = bool(v and v.get("aligned"))
        report["first_build"]["code_objects"] = v and v.get("code_object_count")
        if database == "mysql" and database_order == "evidence-first":
            report["first_build"]["code_aligned"] = (_code_drift_count() == 0)
        print("first_build:", json.dumps(report["first_build"]), flush=True)

        if db_box is not None:
            if database_order == "code-first":
                db_report["evidence_setup"] = DB.setup_database_evidence(
                    U, binary, work, DB.DEFAULT_SOURCE_ID, db_box.db, DB.DEFAULT_CREDENTIAL_ENV, db_secrets
                )
                print("database.evidence_setup:", json.dumps(db_report["evidence_setup"]), flush=True)

            if not (db_report.get("evidence_setup") or {}).get("errors"):
                with U.Session(binary, work) as dbs:
                    db_init = DB.author_database_rounds(dbs, name, budget, secret_values=db_secrets)
                v_db = U.verify_facts(binary, work)
                db_init["verify_aligned"] = bool(v_db and v_db.get("aligned"))
                db_report["initial_build"] = db_init
                print("database.initial_build:", json.dumps(db_init), flush=True)
            else:
                db_report["initial_build"] = {"skipped": True, "reason": "evidence_setup failed", "verify_aligned": False}

        def _overview_leg(delivery, parsed_count, att=None, extra=None):
            rec = {
                "delivery_mode": delivery.get("delivery_mode"),
                "scope_identity": delivery.get("scope_identity"),
                "entry_count": delivery.get("entry_count"),
                "parsed_entry_count": parsed_count,
                "chunk_count": delivery.get("chunk_count"),
                "chunk_bytes_max": delivery.get("chunk_bytes_max"),
                "chunk_bytes_avg": delivery.get("chunk_bytes_avg"),
                "chunk_seconds_max": delivery.get("chunk_seconds_max"),
                "total_seconds": delivery.get("total_seconds"),
                "body_utf8_bytes": delivery.get("body_utf8_bytes"),
                "errors": list(delivery.get("errors") or []),
            }
            if att is not None:
                rec.update(att)
            if extra:
                rec.update(extra)
            return rec

        def _run_full_and_attest(session, initial_args, extra=None):
            delivery = OV.deliver_overview_chain(
                session.call,
                initial_args,
                {"cognition_state_version": OV.COGNITION_STATE_V2},
            )
            entries = OV.parse_entry_sequence(delivery["body"] or "", code_root=work)
            errs = list(delivery["errors"])
            att = None
            meta_last = delivery["meta_last"]
            sha_ok, sha_info = OV.verify_entry_sequence_sha256(entries, meta_last, delivery["meta0"])
            if meta_last.get("challenge_entry_sequence_sha256") and not sha_ok:
                errs.append(
                    f"entry_sequence_sha256 mismatch: got={sha_info['computed'][:12]} "
                    f"want={str(sha_info['expected'])[:12]} "
                    f"(parsed={sha_info['parsed_count']} want_count={sha_info['expected_count']})"
                )
            ords = OV.parse_ordinals(meta_last.get("challenge_ordinals"))
            if not errs and ords and meta_last.get("challenge_digest"):
                try:
                    answers = OV.answers_from_sequence(ords, entries)
                    att = OV.attest_overview(session.call, delivery, answers)
                except Exception as exc:  # noqa: BLE001
                    errs.append(f"attestation error: {exc}")
            elif not errs:
                errs.append("overview response missing challenge_ordinals or challenge_digest")
            delivery = dict(delivery, errors=errs)
            leg_extra = dict(extra or {})
            leg_extra["entry_sequence_sha256_match"] = sha_ok
            return _overview_leg(delivery, len(entries), att=att, extra=leg_extra), entries, delivery

        overview = {"skipped": True}
        full_entries = []
        full_scope_identity = None
        full_code_root = None

        with ExitStack() as ov_stack:
            ov_session = None
            if not no_overview:
                # One persistent MCP session spans full Overview (before update_wave)
                # through probe, delta_since, and compaction reload (after update_wave).
                ov_session = ov_stack.enter_context(U.Session(binary, work))
                full_rec, full_entries, full_delivery = _run_full_and_attest(
                    ov_session,
                    {"scope": "all", "cognition_state_version": OV.COGNITION_STATE_V2},
                )
                full_scope_identity = full_delivery.get("scope_identity")
                full_code_root = OV.extract_recorded_root(full_delivery["body"] or "")
                overview = {"skipped": False, "full": full_rec}
                print("overview.full:", json.dumps(full_rec), flush=True)

            # phase 2: update wave over the first wave authored files (sorted path order == batch order)
            authored = []
            with open(os.path.join(work, "aoci.code.txt"), encoding="utf-8") as fh:
                section = ""
                for line in fh:
                    line = line.rstrip("\n")
                    if line.startswith("===") and line.endswith("==="):
                        section = line.strip("=")
                    elif "[" in line and "]: F:" in line:
                        authored.append((section, line.split("[", 1)[0]))
            root_norm = work.replace("\\", "/")
            wave_paths = []
            for section, base in authored:
                # A section root is a historical coordinate: an index written since the
                # neutral root records /<repository>, an older one the authoring machine's
                # path. The wave silently touched nothing on the first neutral-root
                # binaries because only the machine path was stripped.
                if section.startswith(root_norm):
                    rel_dir = section[len(root_norm):].strip("/")
                elif section.startswith(NEUTRAL_ROOT):
                    rel_dir = section[len(NEUTRAL_ROOT):].strip("/")
                else:
                    rel_dir = section.strip("/")
                rel = f"{rel_dir}/{base}" if rel_dir else base
                if os.path.isfile(os.path.join(work, rel)) and not rel.startswith("."):
                    wave_paths.append(rel)
            if authored and not wave_paths:
                raise SystemExit(f"no authored Entry maps onto a file under {work}: section roots {sorted({s for s, _ in authored})[:3]}")
            wave_paths = sorted(set(wave_paths))[:wave]
            for rel in wave_paths:
                with open(os.path.join(work, rel), "a", encoding="utf-8") as fh:
                    fh.write("\n// harness update wave\n")
            t2 = time.time()
            with U.Session(binary, work) as s:
                report["update_wave"] = author_rounds(s, "wave", budget)
            report["update_wave"].update({"touched": len(wave_paths), "seconds": round(time.time() - t2, 1)})
            v = U.verify_facts(binary, work)
            report["update_wave"]["verify_aligned"] = bool(v and v.get("aligned"))
            print("update_wave:", json.dumps(report["update_wave"]), flush=True)

            if ov_session is not None:
                # Step 3: two-question probe answered strictly from remembered step-1
                # delivered entries (never reading disk), then delta_since.
                probe_rec = OV.run_probe(ov_session.call, full_entries)
                overview["probe"] = probe_rec

                delta_args = {"cognition_state_version": OV.COGNITION_STATE_V2}
                if full_scope_identity:
                    delta_args["delta_since"] = full_scope_identity
                else:
                    delta_args["scope"] = "all"
                delta_delivery = OV.deliver_overview_chain(
                    ov_session.call,
                    delta_args,
                    {"cognition_state_version": OV.COGNITION_STATE_V2},
                )
                d_meta0 = delta_delivery["meta0"]
                d_meta_last = delta_delivery["meta_last"]
                d_errs = list(delta_delivery["errors"])
                d_body = delta_delivery["body"] or ""
                is_full_delta = delta_delivery.get("delivery_mode") in ("full", "chunked_full")
                d_root = work if is_full_delta else (full_code_root or work)
                d_entries = OV.parse_entry_sequence(d_body, code_root=d_root) if d_body else []
                d_ords = OV.parse_ordinals(d_meta_last.get("challenge_ordinals"))
                challenge_present = bool(d_ords and d_meta_last.get("challenge_digest"))
                d_sha_match = None
                if is_full_delta and d_meta_last.get("challenge_entry_sequence_sha256"):
                    d_sha_match, d_sha_info = OV.verify_entry_sequence_sha256(d_entries, d_meta_last, d_meta0)
                    if not d_sha_match:
                        d_errs.append(
                            f"entry_sequence_sha256 mismatch: got={d_sha_info['computed'][:12]} "
                            f"want={str(d_sha_info['expected'])[:12]} "
                            f"(parsed={d_sha_info['parsed_count']} want_count={d_sha_info['expected_count']})"
                        )
                d_att = None
                if not d_errs and challenge_present:
                    try:
                        if is_full_delta:
                            d_answers = OV.answers_from_sequence(d_ords, d_entries)
                        else:
                            d_answers = OV.answers_from_delta(
                                d_ords, d_body, d_meta0, prior_seq=full_entries, code_root=d_root
                            )
                        d_att = OV.attest_overview(ov_session.call, delta_delivery, d_answers)
                    except Exception as exc:  # noqa: BLE001
                        d_errs.append(f"delta attestation error: {exc}")
                delta_extra = {
                    "delta_object_count": d_meta0.get("delta_object_count"),
                    "fallback_reason": d_meta0.get("fallback_reason"),
                    "challenge_present": challenge_present,
                    "cognition_state_v2": (
                        (d_att or {}).get("cognition_state_v2")
                        or OV.parse_cognition_state_v2(d_meta_last)
                        or OV.parse_cognition_state_v2(d_meta0)
                    ),
                }
                if d_sha_match is not None:
                    delta_extra["entry_sequence_sha256_match"] = d_sha_match
                delta_rec = _overview_leg(
                    dict(delta_delivery, errors=d_errs),
                    len(d_entries),
                    att=d_att,
                    extra=delta_extra,
                )
                overview["delta"] = delta_rec

                # Step 4: compaction reload with fresh refresh_event_id (initial call only).
                refresh_event_id = f"realrepo-compact-{int(time.time() * 1000)}"
                reload_rec, _, _ = _run_full_and_attest(
                    ov_session,
                    {
                        "scope": "all",
                        "refresh_reasons": ["context_compaction"],
                        "refresh_event_id": refresh_event_id,
                        "cognition_state_version": OV.COGNITION_STATE_V2,
                    },
                    extra={"refresh_event_id": refresh_event_id},
                )
                overview["compaction_reload"] = reload_rec
                print("overview.probe:", json.dumps(probe_rec), flush=True)
                print("overview.delta:", json.dumps(delta_rec), flush=True)
                print("overview.compaction_reload:", json.dumps(reload_rec), flush=True)

        report["overview"] = overview

        # Schema drift wave: ALTER one table (+1 col), CREATE one table, DROP one authored table.
        if db_box is not None:
            init_tables = (db_report.get("initial_build") or {}).get("authored_tables") or []
            if (db_report.get("initial_build") or {}).get("verify_aligned") and len(init_tables) >= 2:
                alter_t, drop_t, added_t = db_box.choose_drift_tables(init_tables)
                db_box.apply_drift_wave(alter_t, drop_t, added_t)
                drift_ev = DB.refresh_database_evidence(U, binary, work, DB.DEFAULT_SOURCE_ID, db_secrets)
                if not drift_ev.get("errors"):
                    with U.Session(binary, work) as dbs:
                        drift_res = DB.author_database_rounds(dbs, name, budget, secret_values=db_secrets)
                    v_dr = U.verify_facts(binary, work)
                    drift_res["verify_aligned"] = bool(v_dr and v_dr.get("aligned"))
                else:
                    drift_res = {"stopped": {"reason": "drift evidence refresh failed", "errors": drift_ev["errors"]}, "verify_aligned": False}
                drift_res.update({
                    "alter_table": alter_t,
                    "added_table": added_t,
                    "dropped_table": drop_t,
                    "evidence_refresh": drift_ev,
                })
                db_report["drift_wave"] = drift_res
                print("database.drift_wave:", json.dumps(drift_res), flush=True)
            else:
                db_report["drift_wave"] = {"skipped": True, "reason": "initial database build did not align", "verify_aligned": False}

    if db_report is not None:
        report["database"] = db_report

    # phase 3: one cognition_optimization batch beside the held sources (#90)
    opt = {"skipped": True}
    if wave_paths:
        target = "code:" + wave_paths[0]
        with U.Session(binary, work) as s:
            raw_opt = s.call("aoci_maintain", {"intent": "cognition_optimization", "object_refs": [target]})
            try:
                m = json.loads(raw_opt)
            except ValueError:
                m = {"status": "non_json", "raw": raw_opt[:200]}
            cands = m.get("candidates") or []
            if cands and m.get("code_plan"):
                entries = [
                    {"path": c["path"], "source_sha256": c["source_sha256"], "candidate_id": c["candidate_id"], "new_entry": c["existing_entry"]}
                    for c in cands
                ]
                r = json.loads(s.call("aoci_update_entry", {"code_batch_id": m["code_plan"]["batch_id"], "entries": entries}))
                opt = {
                    "skipped": False,
                    "status": r.get("status"),
                    "applied": r.get("applied"),
                    "state": (r.get("optimization") or {}).get("state"),
                    "findings": (r.get("findings") or [])[:3],
                    "next_action": str(r.get("next_action"))[:80],
                }
            else:
                opt = {"skipped": False, "status": m.get("status"), "note": "no candidates issued", "message": str(m)[:200]}
    v = U.verify_facts(binary, work)
    opt["verify_aligned_after"] = bool(v and v.get("aligned"))
    report["optimization"] = opt
    print("optimization:", json.dumps(opt), flush=True)

    # phase 4: PreToolUse hook on an indexed file (#85)
    hook = {"skipped": True}
    if wave_paths:
        payload = json.dumps({"tool_name": "Edit", "tool_input": {"file_path": os.path.join(work, wave_paths[0])}})
        proc = subprocess.run(
            [binary, "--repo", work, "hook", "pretool", "--agent", "claude", "--stdin-json"],
            input=payload,
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=120,
        )
        hook = {"skipped": False, "exit": proc.returncode, "stdout_bytes": len(proc.stdout), "has_entry": "[" in proc.stdout and "F:" in proc.stdout}
    report["hook"] = hook
    print("hook:", json.dumps(hook), flush=True)

    p = U.run(binary, work, "verify", "--json")
    try:
        doc = json.loads(p.stdout)
        gov = doc.get("governance") or {}
        drift = gov.get("code_drift") or {}
        report["drift"] = {k: len(drift.get(k) or []) for k in ("missing", "orphan", "stale", "unbaselined", "skipped", "curation_excluded")}
        report["findings_codes"] = sorted({f.get("code") for f in gov.get("findings") or []})
    except Exception as exc:  # noqa: BLE001
        report["drift_error"] = str(exc)
    report["total_seconds"] = round(time.time() - t0, 1)

    # The report is release evidence: a run that stopped, ended unaligned, sent a
    # round over the transport budget, or injected no Entry through the hook
    # exits non-zero, so it is never recorded as a pass (audit G7-10).
    failures = []
    for phase in ("first_build", "update_wave"):
        result = report.get(phase)
        if not result:
            continue
        if result.get("stopped"):
            failures.append(f"{phase} stopped: {str(result.get('stopped'))[:120]}")
        if phase == "first_build" and database == "mysql" and database_order == "evidence-first":
            if not result.get("code_aligned"):
                failures.append("first_build (evidence-first) left code drift unaligned")
        elif not result.get("verify_aligned"):
            failures.append(f"{phase} did not end aligned")
        if result.get("over_budget_rounds"):
            failures.append(f"{phase} sent {result['over_budget_rounds']} round(s) over the transport budget ({budget} bytes)")
    if db_report and not db_report.get("skipped"):
        ev_errs = (db_report.get("evidence_setup") or {}).get("errors") or []
        if ev_errs:
            failures.append(f"database.evidence_setup errors: {'; '.join(ev_errs[:2])}")
        acc_info = (db_report.get("evidence_setup") or {}).get("accept") or {}
        init_info = db_report.get("initial_build") or {}
        if database_order == "evidence-first":
            if not acc_info.get("database_bootstrap_deferred"):
                failures.append("database evidence-first expected database_bootstrap_deferred on baseline accept")
            if not (init_info.get("database_bootstrap") or {}).get("database_ready"):
                failures.append("database evidence-first did not auto-bootstrap inside no-argument aoci_maintain")
        elif database_order == "code-first":
            if acc_info.get("database_bootstrap_deferred") is not None:
                failures.append(f"database code-first unexpectedly deferred bootstrap: {acc_info.get('database_bootstrap_deferred')}")
        for dsec in ("initial_build", "drift_wave"):
            dres = db_report.get(dsec) or {}
            if dres.get("stopped"):
                failures.append(f"database.{dsec} stopped: {str(dres.get('stopped'))[:160]}")
            if not dres.get("verify_aligned"):
                failures.append(f"database.{dsec} did not end aligned")
            if dres.get("over_budget_rounds"):
                failures.append(f"database.{dsec} sent {dres['over_budget_rounds']} round(s) over transport budget ({budget} bytes)")
        if (db_report.get("drift_wave") or {}).get("entries_removed", 0) < 1:
            failures.append("database.drift_wave did not remove the dropped table orphan Entry")
    if not opt.get("skipped") and not opt.get("verify_aligned_after"):
        failures.append("the optimization batch left the repository unaligned")
    if not hook.get("skipped") and (hook.get("exit") != 0 or not hook.get("has_entry")):
        failures.append(f"the pretool hook injected no Entry: {json.dumps(hook)}")
    if not overview.get("skipped"):
        for sec in ("full", "delta", "compaction_reload"):
            srec = overview.get(sec) or {}
            if srec.get("errors"):
                failures.append(f"overview.{sec} errors: {'; '.join(srec['errors'][:3])}")
        if (overview.get("full") or {}).get("model_attestation") != "pass":
            failures.append(f"overview.full attestation != pass (got {(overview.get('full') or {}).get('model_attestation')!r})")
        delta_ov = overview.get("delta") or {}
        if delta_ov.get("challenge_present") and delta_ov.get("model_attestation") != "pass":
            failures.append(f"overview.delta attestation != pass (got {delta_ov.get('model_attestation')!r})")
        if (overview.get("compaction_reload") or {}).get("model_attestation") != "pass":
            failures.append(
                f"overview.compaction_reload attestation != pass (got {(overview.get('compaction_reload') or {}).get('model_attestation')!r})"
            )

    if compare:
        try:
            baseline_path, baseline_doc = resolve_baseline_report(
                compare, name, play, author_delay, database=database, database_order=database_order
            )
            if baseline_path is None:
                report["comparison"] = {
                    "status": "skipped",
                    "passed": True,
                    "regressions": [],
                    "skipped": [f"baseline missing in {compare} for database={database}/{database_order}"],
                }
                print(f"compare (skipped): no matching {database}/{database_order} baseline in {compare}", flush=True)
            else:
                comp = compare_reports(report, baseline_doc, baseline_path, accept_regression=accept_regression)
                report["comparison"] = comp
                print(format_comparison(comp), flush=True)
                if not comp["passed"]:
                    for reg in comp["regressions"]:
                        failures.append(f"regression vs {os.path.basename(baseline_path)}: {reg}")
        except Exception as exc:  # noqa: BLE001
            report["comparison"] = {"status": "error", "passed": False, "error": str(exc)}
            failures.append(f"compare failed: {exc}")

    report_path = os.path.join(report_dir, f"{name}-{label}.json")
    serialized = DB.redact_secrets(json.dumps(report, indent=1), db_secrets)
    with open(report_path, "w", encoding="utf-8") as fh:
        fh.write(serialized)
    print("report:", report_path, flush=True)
    summary_keys = (
        "source_commit", "unpinned", "scan", "first_build", "update_wave",
        "database", "overview", "optimization", "hook", "drift", "total_seconds",
        "transport_budget_bytes", "comparison",
    )
    print(DB.redact_secrets(json.dumps({k: report[k] for k in summary_keys if k in report}, indent=1), db_secrets))
    for failure in failures:
        print("FAIL:", DB.redact_secrets(failure, db_secrets), flush=True)
    return report, report_path, failures


def run_matrix(opts, runner=None, docker_check=None):
    """Run all legs of the requested matrix and write summary.json into --evidence."""
    if opts.matrix != "release":
        raise SystemExit(f"unsupported matrix: {opts.matrix!r}")
    if not os.path.isfile(opts.binary):
        raise SystemExit(f"binary not found: {opts.binary}")
    if opts.compare and not os.path.isdir(opts.compare):
        raise SystemExit(f"--matrix={opts.matrix} requires --compare to be an evidence directory, not {opts.compare!r}")

    work_dir_root = opts.work or os.environ.get("AOCI_REALREPO_WORK") or os.path.join(tempfile.gettempdir(), "aoci-realrepo")
    evidence_dir = os.path.abspath(opts.evidence or work_dir_root)
    os.makedirs(evidence_dir, exist_ok=True)
    run_fn = runner or run_single
    has_docker = (docker_check or DB.docker_available)()

    started = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
    t0 = time.time()
    binary_version = ""
    try:
        binary_version = subprocess.run(
            [opts.binary, "--version"],
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=30,
        ).stdout.strip()
    except Exception as exc:  # noqa: BLE001
        binary_version = f"unavailable: {exc}"

    active_legs = list(RELEASE_MATRIX)
    skipped_db_legs = []
    if has_docker:
        DB.sweep_stale_resources()
        active_legs.extend(RELEASE_DB_MATRIX)
    else:
        skipped_db_legs = [leg["id"] for leg in RELEASE_DB_MATRIX]
        print(f"SKIP: Docker unavailable; skipping database matrix legs: {', '.join(skipped_db_legs)}", flush=True)

    runs = []
    all_failures = []
    for leg in active_legs:
        leg_label = f"{opts.label}{leg['label_suffix']}"
        leg_db = leg.get("database")
        leg_db_order = leg.get("database_order")
        print(
            f"=== matrix leg {leg['id']} ({leg['repo']}, play={leg['play']}, author_delay={leg['author_delay']}"
            + (f", database={leg_db}/{leg_db_order}" if leg_db else "")
            + ") ===",
            flush=True,
        )
        try:
            call_kwargs = dict(
                name_or_path=leg["repo"],
                binary=opts.binary,
                label=leg_label,
                wave=opts.wave,
                ignored_tree=opts.ignored_tree,
                sources=opts.sources,
                work_root=opts.work,
                evidence_dir=evidence_dir,
                parallel=opts.parallel,
                play=leg["play"],
                author_delay=leg["author_delay"],
                bare=opts.bare,
                compare=opts.compare,
                accept_regression=opts.accept_regression,
                no_overview=opts.no_overview,
                fetch=opts.fetch,
                allow_unpinned=opts.allow_unpinned,
            )
            if leg_db:
                call_kwargs.update(
                    database=leg_db,
                    mysql_image=opts.mysql_image,
                    database_order=leg_db_order,
                    database_sql=leg.get("database_sql"),
                )
            report, report_path, failures = run_fn(**call_kwargs)
        except TerminationSignal:
            raise
        except (Exception, SystemExit) as exc:
            report = None
            report_path = os.path.join(evidence_dir, f"{leg['repo']}-{leg_label}.json")
            failures = [f"leg aborted: {exc}"]
            print("FAIL:", f"{leg['id']}: {failures[0]}", flush=True)

        leg_skipped = bool(report and report.get("status") == "skipped" and not failures)
        if leg_skipped and leg["id"] not in skipped_db_legs:
            skipped_db_legs.append(leg["id"])

        fb = (report or {}).get("first_build") or {}
        uw = (report or {}).get("update_wave") or {}
        ov = (report or {}).get("overview") or {}
        db_r = (report or {}).get("database")
        ov_summary = {"skipped": True} if ov.get("skipped", True) else {
            "skipped": False,
            "full": {k: (ov.get("full") or {}).get(k) for k in ("delivery_mode", "chunk_count", "chunk_bytes_max", "body_utf8_bytes", "total_seconds", "model_attestation", "cognition_level_state")},
            "probe": {k: (ov.get("probe") or {}).get(k) for k in ("issued", "passed", "result")},
            "delta": {k: (ov.get("delta") or {}).get(k) for k in ("delivery_mode", "delta_object_count", "fallback_reason", "chunk_count", "total_seconds", "model_attestation")},
            "compaction_reload": {k: (ov.get("compaction_reload") or {}).get(k) for k in ("delivery_mode", "chunk_count", "chunk_bytes_max", "total_seconds", "model_attestation", "cognition_level_state")},
        }
        entry = {
            "id": leg["id"],
            "repo": leg["repo"],
            "source_commit": (report or {}).get("source_commit"),
            "pinned_commit": (report or {}).get("pinned_commit"),
            "unpinned": (report or {}).get("unpinned"),
            "label": leg_label,
            "play": leg["play"],
            "author_delay": leg["author_delay"],
            "report_path": os.path.basename(report_path),
            "status": "skipped" if leg_skipped else ("fail" if failures else "pass"),
            "passed": None if leg_skipped else (not failures),
            "failures": failures,
            "transport_budget_bytes": (report or {}).get("transport_budget_bytes"),
            "first_build": {k: fb.get(k) for k in ("rounds", "mcp_calls", "sibling_deliveries", "maintain_bytes_max", "over_budget_rounds", "entries_written", "seconds", "verify_aligned")},
            "update_wave": {k: uw.get(k) for k in ("rounds", "mcp_calls", "sibling_deliveries", "maintain_bytes_max", "over_budget_rounds", "entries_written", "seconds", "verify_aligned")},
            "overview": ov_summary,
        }
        if isinstance(db_r, dict):
            di = db_r.get("initial_build") or {}
            dd = db_r.get("drift_wave") or {}
            entry["database"] = {
                "skipped": bool(db_r.get("skipped")),
                "engine": db_r.get("engine"),
                "order": db_r.get("order"),
                "server_version": db_r.get("server_version"),
                "initial_build": {k: di.get(k) for k in ("rounds", "entries_written", "maintain_bytes_max", "over_budget_rounds", "seconds", "verify_aligned")},
                "drift_wave": {k: dd.get(k) for k in ("rounds", "entries_written", "entries_removed", "orphan_remove_stops", "maintain_bytes_max", "over_budget_rounds", "seconds", "verify_aligned")},
            }
        if report and "comparison" in report:
            entry["comparison"] = report["comparison"]
        runs.append(entry)
        for failure in failures:
            all_failures.append(f"{leg['id']}: {failure}")

    if all_failures:
        matrix_status = "fail"
        matrix_passed = False
        exit_code = 1
    elif skipped_db_legs:
        matrix_status = "incomplete"
        matrix_passed = None
        exit_code = SKIP_EXIT_CODE
    else:
        matrix_status = "pass"
        matrix_passed = True
        exit_code = 0

    summary = {
        "matrix": opts.matrix,
        "label": opts.label,
        "binary": opts.binary,
        "binary_version": binary_version,
        "evidence_dir": evidence_dir,
        "compare": os.path.abspath(opts.compare) if opts.compare else None,
        "accept_regression": opts.accept_regression,
        "docker_available": has_docker,
        "database_legs_skipped": skipped_db_legs,
        "started": started,
        "finished": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "total_seconds": round(time.time() - t0, 1),
        "status": matrix_status,
        "passed": matrix_passed,
        "failures": all_failures,
        "runs": runs,
    }
    summary_path = os.path.join(evidence_dir, "summary.json")
    with open(summary_path, "w", encoding="utf-8") as fh:
        json.dump(summary, fh, indent=1)
        fh.write("\n")
    print("summary:", summary_path, flush=True)
    print(json.dumps(summary, indent=1), flush=True)
    return summary, summary_path, exit_code


def main(argv=None):
    opts = parse_args(argv)
    with _termination_signal_handlers():
        if opts.matrix:
            _, _, code = run_matrix(opts)
            return code
        report, _, failures = run_single(
            name_or_path=opts.name_or_path,
            binary=opts.binary,
            label=opts.label,
            wave=opts.wave,
            ignored_tree=opts.ignored_tree,
            sources=opts.sources,
            work_root=opts.work,
            evidence_dir=opts.evidence,
            parallel=opts.parallel,
            play=opts.play,
            author_delay=opts.author_delay,
            bare=opts.bare,
            compare=opts.compare,
            accept_regression=opts.accept_regression,
            no_overview=opts.no_overview,
            fetch=opts.fetch,
            allow_unpinned=opts.allow_unpinned,
            database=opts.database,
            mysql_image=opts.mysql_image,
            database_order=opts.database_order or "evidence-first",
            database_sql=opts.database_sql,
        )
    if report.get("status") == "skipped":
        return SKIP_EXIT_CODE
    return 1 if failures else 0


if __name__ in ("__main__", "<run_path>"):
    sys.exit(main())

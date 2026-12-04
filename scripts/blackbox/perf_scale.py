#!/usr/bin/env python3
"""Scale and multi-subrepo container performance harness (perf-scale/v1).

Synthesizes deterministic non-Git container directories holding N child Git
repositories with F total Go source files, then measures governance call
latencies at configurable Entry checkpoints E:
  - aoci_overview (check_only=true)
  - aoci verify --json
  - aoci status
  - no-argument aoci_maintain (idle aligned at E == all)
  - two consecutive real aoci_maintain -> aoci_update_entry rounds

Methodology note:
  Checkpoints are reached via the checkpoint fast-forward method: writing
  canonical template Entries into `aoci.code.txt` and rebuilding `.aoci/baseline.json`
  with a real `aoci scan --json`, rather than running continuous end-to-end
  authoring from 0. This keeps large-scale measurements (e.g. 6,000 or 24,000
  files) fast and reproducible while exercising the real on-disk assets and
  real MCP/CLI call paths at each checkpoint.

Optional `--count-git` runs a separate PATH-prepended git wrapper pass AFTER
the clean timing pass so wrapper spawn overhead (~25 ms/spawn) never pollutes
measured latencies.

`--compare=<prev.json>` prints percentage deltas for timings and asset sizes
(advisory only; machine load fluctuates) and enforces strict non-regression on
deterministic counters (git subprocess counts and, when available, per-batch
full-volume parse counts), failing unless `--accept-regression="<reason>"` is
provided.
"""
import argparse
from collections import defaultdict
from contextlib import contextmanager
import hashlib
import json
import os
import platform
import shutil
import stat
import subprocess
import sys
import time

for _stream in (sys.stdout, sys.stderr):
    if hasattr(_stream, "reconfigure"):
        try:
            _stream.reconfigure(encoding="utf-8", errors="replace")
        except (ValueError, OSError):
            pass

HERE = os.path.dirname(os.path.abspath(__file__))
REPO_ROOT = os.path.dirname(os.path.dirname(HERE))
if HERE not in sys.path:
    sys.path.insert(0, HERE)

REPORT_VERSION = "perf-scale/v1"
FIXTURE_SCHEMA = "perf-scale-fixture/v1"
METHODOLOGY = "checkpoint_fast_forward"
METHODOLOGY_NOTE = (
    "Checkpoints are reached by writing canonical template Entries into "
    "aoci.code.txt and rebuilding Baseline via real `aoci scan --json`, "
    "not by running continuous end-to-end authoring from 0."
)

# Fixed UTC timestamp well outside the 2-second fingerprint cache racy window.
FIXED_MTIME = 1735689600  # 2025-01-01T00:00:00Z
FIXED_GIT_DATE = "2025-01-01T00:00:00Z"

DEFAULT_FILES = 6000
DEFAULT_REPOS = "1,10,50"
DEFAULT_CHECKPOINTS = "1000,5000,10000,20000,all"
DEFAULT_REPEAT = 2
STALE_WAVE_FILES = 50

AOCI_ROOT_ARTIFACTS = (
    ".aoci",
    "aoci.txt",
    "aoci.meta.txt",
    "aoci.code.txt",
    "aoci.database.txt",
    "AGENTS.md",
    ".gitattributes",
)

TIMING_KEYS = (
    "overview_check_only_s",
    "verify_json_s",
    "status_s",
    "maintain_noarg_s",
    "update_maintain_s",
    "update_entry_s",
)

GIT_CALL_KEYS = (
    "overview_check_only",
    "verify_json",
    "status",
    "maintain_noarg",
    "update_entry",
)


def default_binary():
    env_bin = os.environ.get("AOCI_BIN")
    if env_bin:
        return env_bin
    name = "aoci.exe" if os.name == "nt" else "aoci"
    return os.path.join(REPO_ROOT, "build", name)


def default_work_dir():
    return os.environ.get("AOCI_PERF_SCALE_WORK") or os.path.expanduser("~/.cache/aoci-perf-scale")


def get_load_1m():
    if hasattr(os, "getloadavg"):
        try:
            return round(os.getloadavg()[0], 2)
        except OSError:
            return None
    return None


def _clear_readonly_and_retry(func, path, _exc_info):
    try:
        os.chmod(path, stat.S_IWRITE | stat.S_IREAD)
        func(path)
    except OSError:
        pass


def rmtree_safe(path):
    if not os.path.exists(path):
        return
    if sys.version_info >= (3, 12):
        shutil.rmtree(path, onexc=_clear_readonly_and_retry)
    else:
        shutil.rmtree(path, onerror=_clear_readonly_and_retry)


def parse_repos(spec):
    out = []
    for raw in spec.split(","):
        part = raw.strip()
        if not part:
            continue
        try:
            val = int(part)
        except ValueError as exc:
            raise argparse.ArgumentTypeError(f"invalid --repos integer: {part!r}") from exc
        if val <= 0:
            raise argparse.ArgumentTypeError(f"--repos values must be positive: {val}")
        if val not in out:
            out.append(val)
    if not out:
        raise argparse.ArgumentTypeError("--repos must contain at least one positive integer")
    return out


def parse_checkpoints_spec(spec):
    tokens = []
    for raw in spec.split(","):
        part = raw.strip().lower()
        if not part:
            continue
        if part == "all":
            if "all" not in tokens:
                tokens.append("all")
            continue
        try:
            val = int(part)
        except ValueError as exc:
            raise argparse.ArgumentTypeError(f"invalid --checkpoints item: {part!r}") from exc
        if val < 0:
            raise argparse.ArgumentTypeError(f"--checkpoints values must be non-negative: {val}")
        tok = str(val)
        if tok not in tokens:
            tokens.append(tok)
    if not tokens:
        raise argparse.ArgumentTypeError("--checkpoints must contain at least one value")
    return tokens


def resolve_checkpoints(tokens, total_files):
    """Resolve requested checkpoint tokens against total_files.

    Returns a sorted list of `(target_entries, is_all, label)` tuples.
    Numeric checkpoints strictly greater than `total_files` are omitted so
    smaller file runs (e.g. F=6000 with default 1000,5000,10000,20000,all)
    do not repeat the full-tree checkpoint.
    """
    resolved = {}
    for tok in tokens:
        if tok == "all":
            resolved[total_files] = (total_files, True, "all")
        else:
            val = int(tok)
            if val > total_files:
                continue
            if val == total_files:
                resolved[total_files] = (total_files, True, "all")
            elif val not in resolved:
                resolved[val] = (val, False, str(val))
    if not resolved:
        resolved[total_files] = (total_files, True, "all")
    return [resolved[k] for k in sorted(resolved)]


def parse_args(argv=None):
    parser = argparse.ArgumentParser(
        description="AOCI scale and multi-subrepo container performance harness (perf-scale/v1)."
    )
    parser.add_argument(
        "binary_pos",
        nargs="?",
        default=None,
        help="Optional path to aoci binary (alternative to --binary / AOCI_BIN).",
    )
    parser.add_argument(
        "--binary",
        default=None,
        help="Path to aoci binary (defaults to $AOCI_BIN, then build/aoci[.exe]).",
    )
    parser.add_argument(
        "--label",
        default=None,
        help="Label for this run (defaults to binary basename).",
    )
    parser.add_argument(
        "--files",
        type=int,
        default=DEFAULT_FILES,
        help=f"Total Go source files across all child repos (default: {DEFAULT_FILES}).",
    )
    parser.add_argument(
        "--repos",
        default=DEFAULT_REPOS,
        help=f"Comma-separated child Git repository counts (default: {DEFAULT_REPOS}).",
    )
    parser.add_argument(
        "--checkpoints",
        default=DEFAULT_CHECKPOINTS,
        help=f"Comma-separated Entry checkpoints and/or 'all' (default: {DEFAULT_CHECKPOINTS}).",
    )
    parser.add_argument(
        "--repeat",
        type=int,
        default=DEFAULT_REPEAT,
        help=f"Repetitions per read probe at each checkpoint (default: {DEFAULT_REPEAT}).",
    )
    parser.add_argument(
        "--work",
        default=None,
        help="Disk directory for fixtures and reports (default: ~/.cache/aoci-perf-scale).",
    )
    parser.add_argument(
        "--out",
        default=None,
        help="Output JSON report path (default: <work>/perf-scale-<label>-f<files>.json).",
    )
    parser.add_argument(
        "--count-git",
        action="store_true",
        help="Run a separate PATH-wrapped git subprocess counting pass after timing.",
    )
    parser.add_argument(
        "--force-fixtures",
        action="store_true",
        help="Rebuild synthetic fixtures even when matching cached fixtures exist.",
    )
    parser.add_argument(
        "--compare",
        default=None,
        help="Previous perf-scale/v1 JSON report to compare timings (advisory) and deterministic counts (strict).",
    )
    parser.add_argument(
        "--accept-regression",
        default=None,
        help="Non-empty reason allowing a strict deterministic regression under --compare.",
    )

    opts = parser.parse_args(argv)
    if opts.binary and opts.binary_pos:
        parser.error("specify binary either positionally or via --binary, not both")
    opts.binary = opts.binary or opts.binary_pos or default_binary()
    if opts.files <= 0:
        parser.error("--files must be positive")
    if opts.repeat <= 0:
        parser.error("--repeat must be positive")
    try:
        opts.repos_list = parse_repos(opts.repos)
    except argparse.ArgumentTypeError as exc:
        parser.error(str(exc))
    try:
        opts.checkpoint_tokens = parse_checkpoints_spec(opts.checkpoints)
    except argparse.ArgumentTypeError as exc:
        parser.error(str(exc))
    if opts.accept_regression is not None:
        if not opts.accept_regression.strip():
            parser.error("--accept-regression requires a non-empty reason")
        if not opts.compare:
            parser.error("--accept-regression requires --compare")
        opts.accept_regression = opts.accept_regression.strip()
    opts.work = os.path.abspath(os.path.expanduser(opts.work or default_work_dir()))
    opts.label = opts.label or os.path.basename(opts.binary)
    return opts


def deterministic_git_env(base_env=None):
    env = dict(os.environ if base_env is None else base_env)
    env["GIT_AUTHOR_NAME"] = "perf-scale"
    env["GIT_AUTHOR_EMAIL"] = "perf-scale@example.invalid"
    env["GIT_COMMITTER_NAME"] = "perf-scale"
    env["GIT_COMMITTER_EMAIL"] = "perf-scale@example.invalid"
    env["GIT_AUTHOR_DATE"] = FIXED_GIT_DATE
    env["GIT_COMMITTER_DATE"] = FIXED_GIT_DATE
    return env


def compute_tree_digest(root):
    """Compute a deterministic SHA-256 digest of all source files under root.

    Excludes `.git`, `.aoci`, and root AOCI runtime/formal files so the digest
    reflects the pure synthetic source tree across platforms.
    """
    h = hashlib.sha256()
    records = []
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames[:] = sorted(d for d in dirnames if d not in (".git", ".aoci"))
        rel_dir = os.path.relpath(dirpath, root)
        for fn in sorted(filenames):
            if rel_dir == "." and fn in AOCI_ROOT_ARTIFACTS:
                continue
            full = os.path.join(dirpath, fn)
            rel = os.path.relpath(full, root).replace("\\", "/")
            with open(full, "rb") as fh:
                file_hash = hashlib.sha256(fh.read()).hexdigest()
            records.append((rel, file_hash))
    records.sort()
    for rel, file_hash in records:
        h.update(f"{rel}\0{file_hash}\n".encode("utf-8"))
    return h.hexdigest(), len(records)


def clean_aoci_root_artifacts(root):
    for name in AOCI_ROOT_ARTIFACTS:
        p = os.path.join(root, name)
        if os.path.isdir(p):
            rmtree_safe(p)
        elif os.path.exists(p):
            os.remove(p)


def generate_container_fixture(root, total_files, num_repos, *, init_git=True):
    """Deterministically build a non-Git container with `num_repos` child Git repos.

    Produces byte-identical files, directory hierarchy, and fixed mtimes
    (`FIXED_MTIME`, outside the 2s fingerprint cache racy window) for identical
    `(total_files, num_repos)` inputs.
    """
    rmtree_safe(root)
    os.makedirs(root, exist_ok=True)

    base_per_repo = total_files // num_repos
    rem = total_files % num_repos
    repo_width = max(2, len(str(max(0, num_repos - 1))))
    git_env = deterministic_git_env()

    created = 0
    for r_idx in range(num_repos):
        repo_name = f"svc_{r_idx:0{repo_width}d}"
        repo_dir = os.path.join(root, repo_name)
        os.makedirs(repo_dir, exist_ok=True)
        count = base_per_repo + (1 if r_idx < rem else 0)
        for f_idx in range(count):
            leaf = f_idx // 8
            pkg_id = leaf // 8
            mod_id = leaf % 8
            d = os.path.join(repo_dir, f"pkg_{pkg_id:02d}", f"mod_{mod_id:02d}")
            os.makedirs(d, exist_ok=True)
            fname = f"unit_{f_idx:04d}.go"
            fpath = os.path.join(d, fname)
            body = (
                f"package mod_{mod_id:02d}\n\n"
                f"// Unit {created} in {repo_name}/pkg_{pkg_id:02d}/mod_{mod_id:02d}/{fname}\n"
                f"func Compute_{r_idx:0{repo_width}d}_{f_idx:04d}(x int) int {{\n"
                f"\treturn x*{created + 3} + {r_idx + 1}\n"
                f"}}\n"
            )
            with open(fpath, "w", encoding="utf-8", newline="\n") as fh:
                fh.write(body)
            os.utime(fpath, (FIXED_MTIME, FIXED_MTIME))
            created += 1

        if init_git:
            subprocess.run(
                ["git", "-c", "init.defaultBranch=main", "-C", repo_dir, "init", "-q"],
                check=True,
                env=git_env,
            )
            subprocess.run(
                ["git", "-C", repo_dir, "config", "user.email", "perf-scale@example.invalid"],
                check=True,
                env=git_env,
            )
            subprocess.run(
                ["git", "-C", repo_dir, "config", "user.name", "perf-scale"],
                check=True,
                env=git_env,
            )
            subprocess.run(
                ["git", "-C", repo_dir, "config", "core.autocrlf", "false"],
                check=True,
                env=git_env,
            )
            subprocess.run(["git", "-C", repo_dir, "add", "-A"], check=True, env=git_env)
            subprocess.run(
                ["git", "-C", repo_dir, "commit", "-q", "-m", f"init {repo_name}"],
                check=True,
                env=git_env,
            )

    digest, file_count = compute_tree_digest(root)
    return {
        "total_files": file_count,
        "num_repos": num_repos,
        "tree_sha256": digest,
    }


def ensure_cached_fixture(work_root, total_files, num_repos, force=False):
    fixtures_dir = os.path.join(work_root, "fixtures")
    os.makedirs(fixtures_dir, exist_ok=True)
    fx_root = os.path.join(fixtures_dir, f"fx-f{total_files}-n{num_repos}")
    meta_path = os.path.join(fixtures_dir, f"fx-f{total_files}-n{num_repos}.meta.json")
    if not force and os.path.isdir(fx_root) and os.path.isfile(meta_path):
        try:
            with open(meta_path, encoding="utf-8") as fh:
                meta = json.load(fh)
            if (
                meta.get("schema") == FIXTURE_SCHEMA
                and meta.get("total_files") == total_files
                and meta.get("num_repos") == num_repos
                and isinstance(meta.get("tree_sha256"), str)
                and len(meta["tree_sha256"]) == 64
            ):
                clean_aoci_root_artifacts(fx_root)
                return fx_root, {
                    "total_files": meta["total_files"],
                    "num_repos": meta["num_repos"],
                    "tree_sha256": meta["tree_sha256"],
                }
        except (OSError, ValueError):
            pass

    info = generate_container_fixture(fx_root, total_files, num_repos, init_git=True)
    meta = dict(info)
    meta["schema"] = FIXTURE_SCHEMA
    with open(meta_path, "w", encoding="utf-8", newline="\n") as fh:
        json.dump(meta, fh, indent=1)
        fh.write("\n")
    return fx_root, info


def list_sorted_go_files(root):
    rels = []
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames[:] = sorted(d for d in dirnames if d not in (".git", ".aoci"))
        for fn in sorted(filenames):
            if fn.endswith(".go"):
                full = os.path.join(dirpath, fn)
                rels.append(os.path.relpath(full, root).replace("\\", "/"))
    rels.sort()
    return rels


def template_entry(rel):
    base = os.path.basename(rel)
    return f"{base}[CG5T]: F:Implements {base} computation unit for {rel} | R:- | A:- | S:-"


def write_code_volume_prefix(root, rels_subset):
    by_dir = defaultdict(list)
    for rel in rels_subset:
        d = os.path.dirname(rel)
        by_dir[d].append(rel)

    lines = ["#AOCI-CODE-VOLUME: 1", "", "===/<repository>/==="]
    for rel in sorted(by_dir.pop("", [])):
        lines.append(template_entry(rel))
    for d in sorted(by_dir):
        lines.append("")
        lines.append(f"===/<repository>/{d}/===")
        for rel in sorted(by_dir[d]):
            lines.append(template_entry(rel))
    lines.append("")
    with open(os.path.join(root, "aoci.code.txt"), "w", encoding="utf-8", newline="\n") as fh:
        fh.write("\n".join(lines))


def count_code_entries(root):
    p = os.path.join(root, "aoci.code.txt")
    if not os.path.isfile(p):
        return 0
    n = 0
    with open(p, encoding="utf-8", errors="replace") as fh:
        for ln in fh:
            if "]: F:" in ln and not ln.startswith("#"):
                n += 1
    return n


def measure_asset_bytes(root):
    out = {}
    for rel in ("aoci.code.txt", ".aoci/baseline.json", ".aoci/fingerprints.json"):
        p = os.path.join(root, rel.replace("/", os.sep))
        out[rel] = os.path.getsize(p) if os.path.isfile(p) else 0
    return out


def timed_cli(upgrade_mod, binary, work, *args):
    t0 = time.perf_counter()
    proc = upgrade_mod.run(binary, work, *args, check=False)
    elapsed = round(time.perf_counter() - t0, 4)
    return elapsed, proc


def rescan_clean(upgrade_mod, binary, work):
    for rel in (".aoci/baseline.json", ".aoci/baseline.json.bak", ".aoci/batches", ".aoci/transactions"):
        p = os.path.join(work, rel.replace("/", os.sep))
        if os.path.isdir(p):
            rmtree_safe(p)
        elif os.path.exists(p):
            os.remove(p)
    return timed_cli(upgrade_mod, binary, work, "scan", "--json")


def init_and_scan(upgrade_mod, binary, work):
    clean_aoci_root_artifacts(work)
    t_init, proc_init = timed_cli(upgrade_mod, binary, work, "init", "--locale", "en-US")
    if proc_init.returncode != 0:
        raise RuntimeError(
            f"aoci init failed rc={proc_init.returncode}: {proc_init.stdout[:200]} {proc_init.stderr[:200]}"
        )
    t_scan, proc_scan = timed_cli(upgrade_mod, binary, work, "scan", "--json")
    if proc_scan.returncode != 0:
        raise RuntimeError(
            f"aoci scan failed rc={proc_scan.returncode}: {proc_scan.stdout[:200]} {proc_scan.stderr[:200]}"
        )
    scan_doc = json.loads(proc_scan.stdout)
    return {
        "init_s": t_init,
        "scan_s": t_scan,
        "fingerprint_count": scan_doc.get("fingerprint_count"),
        "load_1m": get_load_1m(),
    }


def read_binary_version(binary):
    proc = subprocess.run(
        [binary, "--version"],
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        timeout=30,
    )
    if proc.returncode != 0:
        return "unknown"
    text = (proc.stdout or proc.stderr or "").strip()
    return text.splitlines()[0] if text else "unknown"


def classify_git_args(argv):
    """Classify a git invocation's argument list into a stable category string."""
    i = 0
    subcmd = "unknown"
    rest = []
    while i < len(argv):
        tok = argv[i]
        if tok in ("-C", "-c", "--git-dir", "--work-tree", "--namespace"):
            i += 2
            continue
        if tok.startswith("-"):
            i += 1
            continue
        subcmd = tok
        rest = argv[i + 1:]
        break

    if subcmd == "rev-parse":
        if "--show-toplevel" in rest:
            return "rev-parse --show-toplevel"
        if "HEAD" in rest:
            return "rev-parse HEAD"
        return "rev-parse"
    if subcmd == "ls-files":
        if "--cached" in rest:
            return "ls-files --cached"
        if "--others" in rest and "--ignored" in rest:
            return "ls-files --others --ignored"
        if "--others" in rest:
            return "ls-files --others"
        return "ls-files"
    return subcmd


_GIT_WRAPPER_PY = """import json, os, subprocess, sys, time

def classify(argv):
    i = 0
    subcmd = "unknown"
    rest = []
    while i < len(argv):
        tok = argv[i]
        if tok in ("-C", "-c", "--git-dir", "--work-tree", "--namespace"):
            i += 2
            continue
        if tok.startswith("-"):
            i += 1
            continue
        subcmd = tok
        rest = argv[i + 1:]
        break
    if subcmd == "rev-parse":
        if "--show-toplevel" in rest:
            return "rev-parse --show-toplevel"
        if "HEAD" in rest:
            return "rev-parse HEAD"
        return "rev-parse"
    if subcmd == "ls-files":
        if "--cached" in rest:
            return "ls-files --cached"
        if "--others" in rest and "--ignored" in rest:
            return "ls-files --others --ignored"
        if "--others" in rest:
            return "ls-files --others"
        return "ls-files"
    return subcmd

real_git = os.environ["AOCI_REAL_GIT"]
log_path = os.environ.get("AOCI_GIT_WRAP_LOG", "")
args = sys.argv[1:]
t0 = time.perf_counter()
proc = subprocess.run([real_git] + args)
dur_ms = round((time.perf_counter() - t0) * 1000.0, 3)
if log_path:
    rec = {"category": classify(args), "dur_ms": dur_ms, "rc": proc.returncode}
    with open(log_path, "a", encoding="utf-8") as fh:
        fh.write(json.dumps(rec) + "\\n")
sys.exit(proc.returncode)
"""


def setup_git_wrapper(wrapper_dir):
    real_git = shutil.which("git")
    if not real_git:
        raise RuntimeError("git executable not found on PATH")
    os.makedirs(wrapper_dir, exist_ok=True)
    py_script = os.path.join(wrapper_dir, "git_wrap_impl.py")
    with open(py_script, "w", encoding="utf-8", newline="\n") as fh:
        fh.write(_GIT_WRAPPER_PY)

    if os.name == "nt":
        shim = os.path.join(wrapper_dir, "git.cmd")
        content = f'@echo off\r\n"{sys.executable}" "{py_script}" %*\r\n'
        with open(shim, "w", encoding="utf-8", newline="") as fh:
            fh.write(content)
    else:
        shim = os.path.join(wrapper_dir, "git")
        content = f'#!/bin/sh\nexec "{sys.executable}" "{py_script}" "$@"\n'
        with open(shim, "w", encoding="utf-8", newline="\n") as fh:
            fh.write(content)
        os.chmod(shim, 0o755)
    return real_git


def summarize_git_log(log_path):
    if not os.path.isfile(log_path):
        return {"total": 0, "total_ms": 0.0, "by_category": {}}
    by_cat = defaultdict(lambda: [0, 0.0])
    total = 0
    total_ms = 0.0
    with open(log_path, encoding="utf-8") as fh:
        for ln in fh:
            ln = ln.strip()
            if not ln:
                continue
            rec = json.loads(ln)
            total += 1
            dur = float(rec.get("dur_ms", 0.0))
            total_ms += dur
            entry = by_cat[rec.get("category", "unknown")]
            entry[0] += 1
            entry[1] += dur
    return {
        "total": total,
        "total_ms": round(total_ms, 2),
        "by_category": {
            cat: {"count": vals[0], "total_ms": round(vals[1], 2)}
            for cat, vals in sorted(by_cat.items())
        },
    }


@contextmanager
def temporary_env(overrides):
    saved = {k: os.environ.get(k) for k in overrides}
    try:
        for k, v in overrides.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v
        yield
    finally:
        for k, old in saved.items():
            if old is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = old


def _build_update_request(maintain_doc):
    cands = maintain_doc.get("candidates") or []
    plan = maintain_doc.get("code_plan") or {}
    entries = [
        {
            "path": c["path"],
            "source_sha256": c["source_sha256"],
            "candidate_id": c["candidate_id"],
            "new_entry": template_entry(c["path"]),
        }
        for c in cands
    ]
    req = {"code_batch_id": plan.get("batch_id"), "entries": entries}
    review = maintain_doc.get("observe_review") or {}
    if ((review.get("confirm_request") or {}).get("tool") == "aoci_update_entry") and review.get("review_digest"):
        req["observe_review"] = {
            "review_digest": review["review_digest"],
            "reviewed_by": "perf-scale",
        }
    return req, len(entries)


def _parse_applied_update(raw, context):
    doc = json.loads(raw)
    if doc.get("status") != "applied":
        raise RuntimeError(
            f"aoci_update_entry failed at {context}: "
            f"status={doc.get('status')} findings={(doc.get('findings') or [])[:2]}"
        )
    return doc


def _extract_volume_parse_count(update_doc):
    """Extract deterministic per-batch full-volume parse count if the binary reports it."""
    if not isinstance(update_doc, dict):
        return None
    for container in (
        update_doc,
        update_doc.get("diagnostics"),
        update_doc.get("metrics"),
        update_doc.get("telemetry"),
    ):
        if not isinstance(container, dict):
            continue
        for key in ("full_volume_parses", "volume_parses", "index_parse_count"):
            val = container.get(key)
            if isinstance(val, int) and not isinstance(val, bool) and val >= 0:
                return val
    return None


def _prepare_checkpoint_state(upgrade_mod, binary, work, all_go, root_extras, target_e, is_all):
    if is_all or target_e >= len(all_go):
        subset = root_extras + all_go
    elif target_e > 0:
        subset = root_extras + all_go[:max(0, target_e - len(root_extras))]
    else:
        subset = []
    write_code_volume_prefix(work, subset)
    rescan_s, proc = rescan_clean(upgrade_mod, binary, work)
    if proc.returncode != 0:
        raise RuntimeError(
            f"rescan at target={target_e} failed rc={proc.returncode}: {proc.stdout[:200]} {proc.stderr[:200]}"
        )
    return rescan_s


def _touch_stale_wave(work, rels, wave_idx):
    """Deterministically modify existing Go files outside the 2s racy window."""
    backups = []
    stale_mtime = FIXED_MTIME + 60 * wave_idx
    marker = f"// stale wave {wave_idx}\n".encode("utf-8")
    for rel in rels:
        fp = os.path.join(work, rel.replace("/", os.sep))
        with open(fp, "rb") as fh:
            orig = fh.read()
        backups.append((fp, orig))
        with open(fp, "wb") as fh:
            fh.write(orig + marker)
        os.utime(fp, (stale_mtime, stale_mtime))
    return backups


def _restore_stale_wave(backups):
    for fp, orig in backups:
        with open(fp, "wb") as fh:
            fh.write(orig)
        os.utime(fp, (FIXED_MTIME, FIXED_MTIME))


def _count_git_at_checkpoint(upgrade_mod, binary, work, all_go, root_extras, target_e, is_all, wrapper_dir, real_git, log_path):
    _prepare_checkpoint_state(upgrade_mod, binary, work, all_go, root_extras, target_e, is_all)

    def reset_log():
        if os.path.exists(log_path):
            os.remove(log_path)

    counts = {}
    env_override = {
        "PATH": wrapper_dir + os.pathsep + os.environ.get("PATH", ""),
        "AOCI_REAL_GIT": real_git,
        "AOCI_GIT_WRAP_LOG": log_path,
    }
    stale_backups = []
    try:
        with temporary_env(env_override):
            reset_log()
            timed_cli(upgrade_mod, binary, work, "verify", "--json")
            counts["verify_json"] = summarize_git_log(log_path)

            reset_log()
            timed_cli(upgrade_mod, binary, work, "status")
            counts["status"] = summarize_git_log(log_path)

            with upgrade_mod.Session(binary, work) as sess:
                reset_log()
                sess.call("aoci_overview", {"check_only": True})
                counts["overview_check_only"] = summarize_git_log(log_path)

                reset_log()
                m_raw = sess.call("aoci_maintain")
                counts["maintain_noarg"] = summarize_git_log(log_path)

                if is_all:
                    stale_backups = _touch_stale_wave(work, all_go[:STALE_WAVE_FILES], 1)
                    reset_log()
                    m_raw = sess.call("aoci_maintain")

                m_doc = json.loads(m_raw)
                req, batch_size = _build_update_request(m_doc)
                if batch_size > 0:
                    reset_log()
                    _parse_applied_update(sess.call("aoci_update_entry", req), f"--count-git checkpoint {target_e}")
                    upd_git = summarize_git_log(log_path)
                    upd_git["batch_size"] = batch_size
                    counts["update_entry"] = upd_git
                else:
                    counts["update_entry"] = {"total": 0, "total_ms": 0.0, "by_category": {}, "batch_size": 0}
    finally:
        if stale_backups:
            _restore_stale_wave(stale_backups)
        if os.path.exists(log_path):
            os.remove(log_path)
    return counts


def run_benchmark(opts, upgrade_mod):
    binary = os.path.abspath(opts.binary)
    if not os.path.isfile(binary):
        raise RuntimeError(f"binary not found: {binary}")
    os.makedirs(opts.work, exist_ok=True)
    resolved_cps = resolve_checkpoints(opts.checkpoint_tokens, opts.files)
    binary_version = read_binary_version(binary)

    wrapper_dir = os.path.join(opts.work, "_gitwrap")
    real_git = setup_git_wrapper(wrapper_dir) if opts.count_git else None
    git_log_path = os.path.join(opts.work, "_gitwrap_log.jsonl")

    runs = []
    for num_repos in opts.repos_list:
        fx_root, fx_info = ensure_cached_fixture(
            opts.work, opts.files, num_repos, force=opts.force_fixtures
        )
        init_info = init_and_scan(upgrade_mod, binary, fx_root)
        all_go = list_sorted_go_files(fx_root)
        root_extras = [
            name
            for name in (".gitattributes", "AGENTS.md")
            if os.path.isfile(os.path.join(fx_root, name))
        ]

        cp_rows = []
        for target_e, is_all, cp_label in resolved_cps:
            rescan_s = _prepare_checkpoint_state(
                upgrade_mod, binary, fx_root, all_go, root_extras, target_e, is_all
            )
            actual_e = count_code_entries(fx_root)
            asset_bytes = measure_asset_bytes(fx_root)
            load_1m = get_load_1m()

            ov_s, ver_s, st_s, mt_s = [], [], [], []
            maintain_idle_aligned = False
            rounds_meas = []
            parse_counts = []

            with upgrade_mod.Session(binary, fx_root) as sess:
                for rep_idx in range(opts.repeat):
                    t0 = time.perf_counter()
                    sess.call("aoci_overview", {"check_only": True})
                    ov_s.append(round(time.perf_counter() - t0, 4))

                    tv, _ = timed_cli(upgrade_mod, binary, fx_root, "verify", "--json")
                    ver_s.append(tv)

                    ts, _ = timed_cli(upgrade_mod, binary, fx_root, "status")
                    st_s.append(ts)

                    t0 = time.perf_counter()
                    m_idle_raw = sess.call("aoci_maintain")
                    mt_s.append(round(time.perf_counter() - t0, 4))
                    if rep_idx == 0:
                        try:
                            m_idle_doc = json.loads(m_idle_raw)
                            maintain_idle_aligned = bool(
                                m_idle_doc.get("status") == "applied" and m_idle_doc.get("aligned") is True
                            )
                        except ValueError:
                            maintain_idle_aligned = False

                # Two consecutive real maintain -> update_entry rounds.
                stale_backups = []
                mode = "stale_wave" if is_all else "missing"
                try:
                    if is_all:
                        stale_backups = _touch_stale_wave(fx_root, all_go[:STALE_WAVE_FILES], 1)

                    for r_idx in range(2):
                        if is_all and r_idx == 1:
                            # Apply second deterministic wave over the same 50 files.
                            wave2_mtime = FIXED_MTIME + 120
                            for fp, orig in stale_backups:
                                with open(fp, "wb") as fh:
                                    fh.write(orig + b"// stale wave 1\n// stale wave 2\n")
                                os.utime(fp, (wave2_mtime, wave2_mtime))

                        t_m0 = time.perf_counter()
                        m_raw = sess.call("aoci_maintain")
                        t_m = round(time.perf_counter() - t_m0, 4)
                        m_doc = json.loads(m_raw)
                        req, batch_size = _build_update_request(m_doc)
                        if batch_size == 0:
                            rounds_meas.append({
                                "round": r_idx + 1,
                                "mode": mode,
                                "batch_size": 0,
                                "maintain_s": t_m,
                                "update_s": None,
                                "status": m_doc.get("status"),
                                "applied": 0,
                            })
                            continue

                        t_u0 = time.perf_counter()
                        u_raw = sess.call("aoci_update_entry", req)
                        t_u = round(time.perf_counter() - t_u0, 4)
                        u_doc = _parse_applied_update(u_raw, f"N={num_repos} E={actual_e} round={r_idx + 1}")
                        pc = _extract_volume_parse_count(u_doc)
                        if pc is not None:
                            parse_counts.append(pc)
                        rounds_meas.append({
                            "round": r_idx + 1,
                            "mode": mode,
                            "batch_size": batch_size,
                            "maintain_s": t_m,
                            "update_s": t_u,
                            "status": u_doc.get("status"),
                            "applied": u_doc.get("applied", batch_size),
                        })
                finally:
                    if stale_backups:
                        _restore_stale_wave(stale_backups)

            det_counts = {}
            git_counts = None
            if opts.count_git:
                git_counts = _count_git_at_checkpoint(
                    upgrade_mod,
                    binary,
                    fx_root,
                    all_go,
                    root_extras,
                    target_e,
                    is_all,
                    wrapper_dir,
                    real_git,
                    git_log_path,
                )
                for call_key in GIT_CALL_KEYS:
                    if call_key in git_counts:
                        det_counts[f"git_{call_key}"] = int(git_counts[call_key]["total"])
            if parse_counts:
                det_counts["update_full_volume_parses"] = max(parse_counts)

            row = {
                "checkpoint_label": cp_label,
                "target_entries": target_e,
                "actual_entries": actual_e,
                "is_all": is_all,
                "rescan_s": rescan_s,
                "load_1m": load_1m,
                "asset_bytes": asset_bytes,
                "maintain_idle_aligned": maintain_idle_aligned,
                "timings": {
                    "overview_check_only_s": ov_s,
                    "verify_json_s": ver_s,
                    "status_s": st_s,
                    "maintain_noarg_s": mt_s,
                    "update_maintain_s": [r["maintain_s"] for r in rounds_meas],
                    "update_entry_s": [r["update_s"] for r in rounds_meas if r["update_s"] is not None],
                },
                "update_rounds": rounds_meas,
                "git_counts": git_counts,
                "deterministic_counts": det_counts,
            }
            cp_rows.append(row)
            upd_summary = [
                f"{r['update_s']}s(n={r['batch_size']})"
                for r in rounds_meas
            ]
            print(
                f"[perf-scale F={opts.files} N={num_repos} E={actual_e} ({cp_label})] "
                f"ov={ov_s} ver={ver_s} st={st_s} mt={mt_s} "
                f"upd={upd_summary} "
                f"git_upd={(git_counts or {}).get('update_entry', {}).get('total', '-')} "
                f"load={load_1m}",
                flush=True,
            )

        runs.append({
            "num_repos": num_repos,
            "total_files": opts.files,
            "fixture": fx_info,
            "init_scan": init_info,
            "checkpoints": cp_rows,
        })

    report = {
        "version": REPORT_VERSION,
        "methodology": METHODOLOGY,
        "methodology_note": METHODOLOGY_NOTE,
        "label": opts.label,
        "binary": binary,
        "binary_version": binary_version,
        "started_utc": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "platform": {
            "system": platform.system(),
            "machine": platform.machine(),
            "python": platform.python_version(),
            "cpu_count": os.cpu_count(),
        },
        "params": {
            "files": opts.files,
            "repos": opts.repos_list,
            "checkpoints_requested": opts.checkpoint_tokens,
            "checkpoints_resolved": [c[0] for c in resolved_cps],
            "repeat": opts.repeat,
            "count_git": bool(opts.count_git),
        },
        "runs": runs,
        "compare": None,
    }
    return report


def _mean(values):
    nums = [float(v) for v in (values or []) if isinstance(v, (int, float))]
    return (sum(nums) / len(nums)) if nums else None


def _pct_delta(curr, base):
    if curr is None or base is None or base == 0:
        return None
    return round(((curr - base) / base) * 100.0, 1)


def _index_checkpoints(report):
    idx = {}
    for run in report.get("runs") or []:
        n = run.get("num_repos")
        for cp in run.get("checkpoints") or []:
            key = (n, cp.get("checkpoint_label"))
            idx[key] = cp
    return idx


def compare_reports(current, baseline, baseline_path, accept_regression=None):
    """Compare a current perf-scale/v1 report against a baseline report.

    - Timings and asset byte sizes: advisory percentage deltas only (never fail).
    - Deterministic counts (`deterministic_counts`, e.g. `git_*` and
      `update_full_volume_parses`): strict non-regression (increase fails
      unless `accept_regression` supplies a non-empty reason).
    """
    if baseline.get("version") != REPORT_VERSION:
        raise RuntimeError(
            f"unsupported baseline report version: {baseline.get('version')!r} (expected {REPORT_VERSION!r})"
        )
    if current.get("version") != REPORT_VERSION:
        raise RuntimeError(
            f"unsupported current report version: {current.get('version')!r} (expected {REPORT_VERSION!r})"
        )

    curr_idx = _index_checkpoints(current)
    base_idx = _index_checkpoints(baseline)

    cells = []
    regressions = []
    skipped = []

    for key in sorted(curr_idx, key=lambda x: (x[0], 1 if x[1] == "all" else 0, str(x[1]))):
        n_repos, cp_label = key
        curr_cp = curr_idx[key]
        base_cp = base_idx.get(key)
        if base_cp is None:
            skipped.append(f"N={n_repos} cp={cp_label}: missing in baseline")
            continue

        # 1. Advisory timing percentage deltas
        advisory_timings = {}
        curr_t = curr_cp.get("timings") or {}
        base_t = base_cp.get("timings") or {}
        for tkey in TIMING_KEYS:
            c_avg = _mean(curr_t.get(tkey))
            b_avg = _mean(base_t.get(tkey))
            if c_avg is None or b_avg is None:
                continue
            advisory_timings[tkey] = {
                "baseline_avg_s": round(b_avg, 4),
                "current_avg_s": round(c_avg, 4),
                "delta_pct": _pct_delta(c_avg, b_avg),
            }

        # 2. Advisory asset size deltas
        advisory_assets = {}
        curr_a = curr_cp.get("asset_bytes") or {}
        base_a = base_cp.get("asset_bytes") or {}
        for akey in sorted(set(curr_a) & set(base_a)):
            c_val = curr_a[akey]
            b_val = base_a[akey]
            advisory_assets[akey] = {
                "baseline_bytes": b_val,
                "current_bytes": c_val,
                "delta_pct": _pct_delta(c_val, b_val),
            }

        # 3. Strict deterministic counts
        strict_counts = {}
        curr_det = curr_cp.get("deterministic_counts") or {}
        base_det = base_cp.get("deterministic_counts") or {}
        all_det_keys = sorted(set(curr_det) | set(base_det))
        for dkey in all_det_keys:
            if dkey not in curr_det or dkey not in base_det:
                skipped.append(f"N={n_repos} cp={cp_label} {dkey}: absent in {'current' if dkey not in curr_det else 'baseline'}")
                continue
            c_val = curr_det[dkey]
            b_val = base_det[dkey]
            if not (isinstance(c_val, int) and isinstance(b_val, int)):
                skipped.append(f"N={n_repos} cp={cp_label} {dkey}: non-integer value")
                continue
            delta = c_val - b_val
            if delta > 0:
                m_status = "regressed"
                regressions.append(
                    f"N={n_repos} cp={cp_label} {dkey}: {b_val} -> {c_val} (+{delta})"
                )
            elif delta < 0:
                m_status = "improved"
            else:
                m_status = "equal"
            strict_counts[dkey] = {
                "baseline": b_val,
                "current": c_val,
                "delta": delta,
                "delta_pct": _pct_delta(c_val, b_val),
                "status": m_status,
            }

        cells.append({
            "num_repos": n_repos,
            "checkpoint_label": cp_label,
            "advisory_timings": advisory_timings,
            "advisory_assets": advisory_assets,
            "strict_counts": strict_counts,
        })

    if regressions:
        if accept_regression:
            status = "accepted_regression"
            passed = True
        else:
            status = "fail"
            passed = False
    else:
        status = "pass"
        passed = True

    return {
        "baseline_path": os.path.abspath(baseline_path) if baseline_path else None,
        "baseline_label": baseline.get("label"),
        "baseline_version": baseline.get("binary_version"),
        "status": status,
        "passed": passed,
        "accepted_regression_reason": accept_regression if (regressions and accept_regression) else None,
        "regressions": regressions,
        "skipped": skipped,
        "cells": cells,
    }


def _fmt_pair(vals):
    if not vals:
        return "-"
    return "/".join(f"{v:.2f}" for v in vals)


def _fmt_pct(pct):
    if pct is None:
        return "n/a"
    sign = "+" if pct > 0 else ""
    return f"{sign}{pct:.1f}%"


def format_report_table(report):
    lines = [
        f"perf-scale report ({report.get('version')}) | binary={report.get('binary_version')} | "
        f"files={report['params']['files']} | method={report.get('methodology')}",
        f"note: {report.get('methodology_note')}",
        "",
        "| N | CP (actual E) | load | ov_check (s) | verify (s) | status (s) | maintain (s) | update_entry (s, n) | git (ov/upd) | code/base/fp (MB) |",
        "|---:|---|---:|---|---|---|---|---|---|---|",
    ]
    for run in report.get("runs") or []:
        n = run["num_repos"]
        for cp in run.get("checkpoints") or []:
            t = cp["timings"]
            rounds = cp.get("update_rounds") or []
            upd_str = ", ".join(
                f"{r['update_s']:.2f}(n={r['batch_size']})"
                for r in rounds
                if r.get("update_s") is not None
            ) or "-"
            det = cp.get("deterministic_counts") or {}
            git_str = (
                f"{det.get('git_overview_check_only', '-')}/{det.get('git_update_entry', '-')}"
                if ("git_overview_check_only" in det or "git_update_entry" in det)
                else "-"
            )
            ab = cp.get("asset_bytes") or {}
            mb = "/".join(
                f"{ab.get(k, 0) / (1024 * 1024):.2f}"
                for k in ("aoci.code.txt", ".aoci/baseline.json", ".aoci/fingerprints.json")
            )
            load_str = "-" if cp.get("load_1m") is None else f"{cp['load_1m']:.2f}"
            cp_disp = f"{cp['checkpoint_label']} ({cp['actual_entries']})"
            lines.append(
                f"| {n} | {cp_disp} | {load_str} | {_fmt_pair(t.get('overview_check_only_s'))} | "
                f"{_fmt_pair(t.get('verify_json_s'))} | {_fmt_pair(t.get('status_s'))} | "
                f"{_fmt_pair(t.get('maintain_noarg_s'))} | {upd_str} | {git_str} | {mb} |"
            )

    comp = report.get("compare")
    if comp:
        lines.append("")
        lines.append(
            f"Compare ({comp['status']}): baseline={comp.get('baseline_label')} ({comp.get('baseline_path')})"
        )
        lines.append(
            "| N | CP | ov_check % | verify % | status % | maintain % | update % | strict counts |"
        )
        lines.append("|---:|---|---|---|---|---|---|---|")
        for cell in comp.get("cells") or []:
            at = cell["advisory_timings"]
            sc = cell["strict_counts"]
            strict_parts = [
                f"{k}:{v['baseline']}->{v['current']}({v['status']})"
                for k, v in sc.items()
            ]
            strict_str = "; ".join(strict_parts) if strict_parts else "-"
            lines.append(
                f"| {cell['num_repos']} | {cell['checkpoint_label']} | "
                f"{_fmt_pct((at.get('overview_check_only_s') or {}).get('delta_pct'))} | "
                f"{_fmt_pct((at.get('verify_json_s') or {}).get('delta_pct'))} | "
                f"{_fmt_pct((at.get('status_s') or {}).get('delta_pct'))} | "
                f"{_fmt_pct((at.get('maintain_noarg_s') or {}).get('delta_pct'))} | "
                f"{_fmt_pct((at.get('update_entry_s') or {}).get('delta_pct'))} | "
                f"{strict_str} |"
            )
        if comp.get("regressions"):
            lines.append("Strict regressions:")
            for reg in comp["regressions"]:
                lines.append(f"  - {reg}")
            if comp.get("accepted_regression_reason"):
                lines.append(f"Accepted regression reason: {comp['accepted_regression_reason']}")
        if comp.get("skipped"):
            lines.append(f"Skipped comparisons: {len(comp['skipped'])}")
    return "\n".join(lines)


def main(argv=None):
    opts = parse_args(argv)
    os.environ["AOCI_BIN"] = os.path.abspath(opts.binary)
    import mcp_upgrade as upgrade_mod

    report = run_benchmark(opts, upgrade_mod)
    if opts.compare:
        if not os.path.isfile(opts.compare):
            raise SystemExit(f"--compare baseline not found: {opts.compare}")
        with open(opts.compare, encoding="utf-8") as fh:
            baseline = json.load(fh)
        report["compare"] = compare_reports(
            report, baseline, opts.compare, accept_regression=opts.accept_regression
        )

    out_path = opts.out or os.path.join(
        opts.work, f"perf-scale-{opts.label}-f{opts.files}.json"
    )
    os.makedirs(os.path.dirname(os.path.abspath(out_path)), exist_ok=True)
    with open(out_path, "w", encoding="utf-8", newline="\n") as fh:
        json.dump(report, fh, indent=1)
        fh.write("\n")

    print("")
    print(format_report_table(report), flush=True)
    print(f"\nReport written to: {out_path}", flush=True)

    if report.get("compare") and not report["compare"].get("passed"):
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())

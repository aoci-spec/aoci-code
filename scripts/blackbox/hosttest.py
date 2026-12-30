#!/usr/bin/env python3
"""Prepare and collect real-host AOCI test runs.

A real-host test places an unmodified release binary and its accompanying
README beside an isolated copy of a real repository, then lets a fresh coding
assistant session act as a first-time user (or day-2 maintainer) and record
every friction point.

Three subcommands:
  prepare     Create an isolated repository copy, stage the release kit (or
              strip AOCI completely for `--scenario=control`), write an
              ownership manifest (hosttest-owner.json) and Ledger/Git baseline
              (ledger-baseline.json), render a bilingual task sheet (en-US or
              zh-CN) with a required hosttest-result/v1 JSON block, and print
              the starter prompt and required working directory.
              - first-build: `git clone --no-hardlinks`, strip remotes, clean
                pre-existing AOCI assets and host configs.
              - day2: copy `.git` + git-visible files (`git ls-files -co
                --exclude-standard`, preserving symlinks) + `.aoci/`, strip
                remotes, rebind only the requested `--host` integration to the
                isolated copy and kit binary, and run structured positive and
                negative path-leak self-checks.
              - control: A/B control group without AOCI (`git clone
                --no-hardlinks`, strip remotes, clean all AOCI assets and host
                configs, no AOCI binary or README staged) from the same base
                commit so Treatment (With AOCI) vs Control (Without AOCI) runs
                are directly comparable.
              With --host=agy, day2 rebinds via `aoci init --agent antigravity`
              (v0.2.1+) and first-build leaves plugin setup to the tested
              session; --prestage-agy (or automatic day2 fallback) stages a
              test-harness workspace plugin under .agents/plugins/aoci/ for
              pre-v0.2.1 binaries.
  collect     Validate there are no AOCI symlinks (unless control mode), verify
              the recorded baseline (unless --no-baseline is passed) and report
              freshness, measure objective Git diff blast-radius facts against
              the prepared base commit, read objective metrics from
              .aoci/ledger.jsonl strictly after the baseline offset (skipped in
              control mode), copy the repository (using the same git-visible +
              .aoci rule for Git repos) into a disposable temporary directory
              outside --repo before running `aoci verify --json` and `aoci check
              --json` so the tested copy receives strictly zero writes (skipped
              in control mode), delete the temporary copy, parse the model's
              hosttest-result/v1 block (including optional DORA-proxy delivery
              metrics), flag mismatches, and optionally diff against a previous
              summary.
  compare-ab  Compare one Treatment (`With AOCI`) hosttest-summary/v1 against
              one Control (`Without AOCI`) hosttest-summary/v1 on objective
              task-level DORA-proxy delivery metrics (lead time, first-pass
              success, change fail rate, rework rounds, blast-radius diff,
              interventions, and AOCI governance proof) with fairness checks.

Standard library only. Credential & ignored-file handling: git-ignored files
are never copied into day2 copies or collect temporary copies; files that the
repository itself exposes to Git (tracked or untracked-not-ignored) enter the
copy as-is so verify/check conclusions never change, and any sensitive-shaped
filenames among them are listed as warnings without ever opening their contents.
"""
import argparse
import datetime
import glob
import hashlib
import json
import math
import os
import re
import shlex
import shutil
import stat
import subprocess
import sys
import tempfile
import time
import urllib.parse


RESULT_VERSION = "hosttest-result/v1"
SUMMARY_VERSION = "hosttest-summary/v1"
AB_COMPARISON_VERSION = "hosttest-ab-comparison/v1"
LEDGER_BASELINE_VERSION = "hosttest-ledger-baseline/v1"
OWNER_MANIFEST_VERSION = "hosttest-owner/v1"
SUPPORTED_HOSTS = ("claude", "agy", "qoder")
SUPPORTED_SCENARIOS = ("first-build", "day2", "control")
DEFAULT_COMMAND_TIMEOUT_SECONDS = 120
STALE_REPORT_TOLERANCE_SECONDS = 2.0

SAFE_NAME_RE = re.compile(r"^[A-Za-z0-9._-]+$")
URL_USERINFO_RE = re.compile(r"(://)([^/@\s]+)(@)")
CREDENTIAL_GIT_KEY_RE = re.compile(
    r"(^|[._-])(token|password|passwd|secret|apikey|auth|credential|credentials|privatekey|extraheader)($|[._-])"
)
AOCI_BEGIN_MARKER = b"<!-- aoci:begin -->"
AOCI_END_MARKER = b"<!-- aoci:end -->"
CODEX_MCP_HEADER_RE = re.compile(
    r"""^\[[ \t]*("mcp_servers"|'mcp_servers'|mcp_servers)[ \t]*\.[ \t]*("aoci"|'aoci'|aoci)[ \t]*\][ \t]*(#.*)?$"""
)
CODEX_COMPACT_PROMPT_MARKER = "# aoci:codex-compact-prompt:v1"
CODEX_COMPACT_HOOK_MARKER = "# aoci:codex-compact-hook:v1"

# Known host config files scanned by the negative path-leak self-check.
NEGATIVE_SCAN_FILES = (
    ".mcp.json",
    ".pi/mcp.json",
    ".codex/config.toml",
    ".codex/hooks.json",
    "opencode.json",
    ".claude/settings.json",
    ".claude/settings.local.json",
    ".cursor/mcp.json",
    ".vscode/mcp.json",
)
NEGATIVE_SCAN_DIRS = (
    ".agents/plugins",
    ".aoci/hooks",
)

# Conservative sensitive-shaped filename rules used ONLY for non-filtering
# warnings on git-visible files (never to drop files or alter verify/check).
SENSITIVE_TEMPLATE_SUFFIXES = (".example", ".sample", ".template", ".dist")
SENSITIVE_EXACT_NAMES = frozenset({
    ".env",
    ".envrc",
    ".netrc",
    ".npmrc",
    ".pypirc",
    ".pgpass",
    ".git-credentials",
    "credentials",
    "credentials.json",
    "credential.json",
    "service-account.json",
    "terraform.tfvars",
    "id_rsa",
    "id_ed25519",
    "id_ecdsa",
    "id_dsa",
})
SENSITIVE_SUFFIXES = (
    ".pem",
    ".key",
    ".p12",
    ".pfx",
    ".jks",
    ".keystore",
    ".crt",
    ".cer",
    ".kdbx",
    ".tfvars",
)
SENSITIVE_DATA_EXTENSIONS = frozenset({
    "env", "yaml", "yml", "json", "toml", "ini", "cfg", "conf", "config",
    "properties", "txt", "secret", "secrets", "xml", "csv", "list", "lst",
    "cred", "creds", "auth", "token", "tokens",
})
SENSITIVE_KEYWORDS = frozenset({
    "credential", "credentials", "secret", "secrets", "password", "passwords",
    "passwd", "apikey", "apikeys", "token", "tokens",
})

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
    "delivery": {
        "build_test_attempts": 1,
        "build_test_failures": 0,
        "first_pass_succeeded": True,
        "rework_rounds": 0,
        "verification_commands": [
            "<exact build/compile/test command(s) executed>"
        ],
    },
}

CONTROL_RESULT_TEMPLATE = {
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
    "overview": None,
    "final": None,
    "delivery": {
        "build_test_attempts": 1,
        "build_test_failures": 0,
        "first_pass_succeeded": True,
        "rework_rounds": 0,
        "verification_commands": [
            "<exact build/compile/test command(s) executed>"
        ],
    },
}


class HosttestTimeoutError(RuntimeError):
    """Raised when an external command exceeds the configured timeout."""


def validate_name(value, flag="--label"):
    """Validate that value is a safe single path component without reserved shapes."""
    if not value or value in (".", "..") or not SAFE_NAME_RE.match(value):
        raise ValueError(
            f"invalid {flag} {value!r}: must match [A-Za-z0-9._-]+ and not be '.' or '..'"
        )
    if value.endswith("."):
        raise ValueError(f"invalid {flag} {value!r}: must not end with '.'")
    cf = value.casefold()
    if cf.endswith("-kit"):
        raise ValueError(f"invalid {flag} {value!r}: must not end with '-kit'")
    if (cf.startswith("task-") or cf.startswith("report-")) and cf.endswith(".md"):
        raise ValueError(
            f"invalid {flag} {value!r}: must not match reserved task-*.md or report-*.md form"
        )
    return value


def validate_label(label):
    """Validate that label is a safe single path component."""
    return validate_name(label, "--label")


def _path_is_within(parent, child):
    real_parent = os.path.normcase(os.path.realpath(parent))
    real_child = os.path.normcase(os.path.realpath(child))
    try:
        return os.path.commonpath([real_parent, real_child]) == real_parent
    except ValueError:
        return False


def _paths_overlap(path_a, path_b):
    """Return True if path_a and path_b are equal or either contains the other."""
    real_a = os.path.normcase(os.path.realpath(path_a))
    real_b = os.path.normcase(os.path.realpath(path_b))
    if real_a == real_b:
        return True
    try:
        common = os.path.commonpath([real_a, real_b])
    except ValueError:
        return False
    return common == real_a or common == real_b


def assert_source_disjoint_from_targets(source_dir, work_dir, targets):
    """Refuse --work inside/equal to --source, or any prepare target overlapping --source.

    Allows --source to live inside --work (for example ~/aoci-hosttest/<src>
    with --work=~/aoci-hosttest) as long as none of the four prepare targets
    (repo_dir, kit_dir, task_path, report_path) overlaps --source.
    """
    real_src = os.path.realpath(source_dir)
    real_work = os.path.realpath(work_dir)
    if real_src == real_work:
        raise ValueError(f"--work and --source must not be the same directory: {real_work}")
    if _path_is_within(real_src, real_work):
        raise ValueError(f"--work ({real_work}) must not be inside --source ({real_src})")
    for name, target in targets:
        if _paths_overlap(real_src, target):
            raise ValueError(
                f"prepare target {name} ({os.path.abspath(target)}) overlaps --source ({real_src})"
            )


def assert_no_symlink_components_under(root_dir, rel_path):
    """Verify no path component from root_dir down to rel_path is a symlink."""
    real_root = os.path.realpath(root_dir)
    cur = root_dir
    parts = [p for p in rel_path.replace("\\", "/").split("/") if p and p != "."]
    for part in parts:
        cur = os.path.join(cur, part)
        if os.path.islink(cur):
            raise ValueError(f"refusing to write through symlink inside isolated copy: {cur}")
        if os.path.exists(cur) and not _path_is_within(real_root, cur):
            raise ValueError(f"refusing to write outside isolated copy: {cur}")
    target = os.path.join(root_dir, *parts) if parts else root_dir
    if not _path_is_within(real_root, target):
        raise ValueError(f"refusing to write outside isolated copy: {target}")
    return target


def _handle_readonly_remove(func, path, exc_info=None):
    """Clear read-only bits on Windows git object files before retrying removal."""
    try:
        os.chmod(path, stat.S_IWRITE | stat.S_IREAD)
    except OSError:
        pass
    try:
        parent = os.path.dirname(path)
        if parent:
            os.chmod(parent, stat.S_IWRITE | stat.S_IREAD | stat.S_IEXEC)
    except OSError:
        pass
    func(path)


def _rmtree_readonly_safe(path):
    """Remove a directory tree, clearing read-only permissions when needed (Windows git objects)."""
    if sys.version_info >= (3, 12):
        shutil.rmtree(path, onexc=_handle_readonly_remove)
    else:
        shutil.rmtree(path, onerror=_handle_readonly_remove)


def _unlink_or_rmtree(path):
    """Remove path safely: never follow a symlink to a directory."""
    if os.path.islink(path):
        os.unlink(path)
    elif os.path.isdir(path):
        _rmtree_readonly_safe(path)
    elif os.path.lexists(path):
        try:
            os.unlink(path)
        except PermissionError:
            os.chmod(path, stat.S_IWRITE | stat.S_IREAD)
            os.unlink(path)


def _assert_safe_replace_path(work_dir, target_path):
    """Enforce three safety guards on a --replace target before modifying/deleting it.

      1. target_path must not be a symlink.
      2. target_path must not be work_dir itself.
      3. target_path must resolve strictly inside work_dir.
    """
    if os.path.islink(target_path):
        raise ValueError(f"refusing --replace on symlink target: {target_path}")

    real_work = os.path.realpath(work_dir)
    real_target = os.path.realpath(target_path)

    if real_target == real_work:
        raise ValueError(f"refusing --replace on --work directory itself: {target_path}")
    try:
        common = os.path.commonpath([real_work, real_target])
    except ValueError as exc:
        raise ValueError(f"refusing --replace on target outside --work: {target_path}") from exc
    if common != real_work:
        raise ValueError(f"refusing --replace on target outside --work: {target_path}")


def safe_remove_replace_target(work_dir, target_path):
    """Safely delete an existing target under --replace after verifying safety guards."""
    _assert_safe_replace_path(work_dir, target_path)
    if os.path.isdir(target_path):
        _rmtree_readonly_safe(target_path)
    elif os.path.lexists(target_path):
        try:
            os.unlink(target_path)
        except PermissionError:
            os.chmod(target_path, stat.S_IWRITE | stat.S_IREAD)
            os.unlink(target_path)


def load_owner_manifest(kit_dir, expected_label=None):
    """Load and validate <kit_dir>/hosttest-owner.json."""
    owner_path = os.path.join(kit_dir, "hosttest-owner.json")
    if os.path.islink(owner_path):
        raise ValueError(f"refusing symlinked ownership manifest: {owner_path}")
    if not os.path.isfile(owner_path):
        raise ValueError(
            f"missing ownership manifest {owner_path}; --replace only replaces targets owned by a prior prepare of the same label"
        )
    try:
        with open(owner_path, encoding="utf-8") as fh:
            doc = json.load(fh)
    except (ValueError, RecursionError) as exc:
        raise ValueError(f"invalid ownership manifest {owner_path}: {exc}") from exc
    if not isinstance(doc, dict) or doc.get("version") != OWNER_MANIFEST_VERSION:
        raise ValueError(f"invalid ownership manifest version in {owner_path}")
    if expected_label is not None and doc.get("label") != expected_label:
        raise ValueError(
            f"ownership manifest label {doc.get('label')!r} does not match --label {expected_label!r}"
        )
    return doc


def write_owner_manifest(kit_dir, label, repo_dir, task_path, report_path, prepared_at, prepared_at_epoch):
    """Write <kit_dir>/hosttest-owner.json recording the exact paths owned by this prepare."""
    owner = {
        "version": OWNER_MANIFEST_VERSION,
        "label": label,
        "prepared_at": prepared_at,
        "prepared_at_epoch": prepared_at_epoch,
        "repo_dir": os.path.abspath(repo_dir),
        "kit_dir": os.path.abspath(kit_dir),
        "task_path": os.path.abspath(task_path),
        "report_path": os.path.abspath(report_path),
    }
    owner_path = os.path.join(kit_dir, "hosttest-owner.json")
    with open(owner_path, "w", encoding="utf-8") as fh:
        json.dump(owner, fh, indent=2, ensure_ascii=False)
        fh.write("\n")
    return owner_path, owner


def _manifest_prepared_epoch(doc):
    """Extract numeric prepared_at_epoch from an ownership manifest (0.0 if absent)."""
    val = doc.get("prepared_at_epoch") if isinstance(doc, dict) else None
    if isinstance(val, (int, float)) and not isinstance(val, bool) and math.isfinite(val):
        return float(val)
    return 0.0


def scan_work_owner_manifests(work_dir):
    """Scan all <work>/*-kit/hosttest-owner.json manifests and return (path, doc) tuples."""
    results = []
    if not os.path.isdir(work_dir):
        return results
    try:
        entries = sorted(os.listdir(work_dir))
    except OSError:
        return results
    for entry in entries:
        if not entry.casefold().endswith("-kit"):
            continue
        kit_path = os.path.join(work_dir, entry)
        if os.path.islink(kit_path) or not os.path.isdir(kit_path):
            continue
        owner_path = os.path.join(kit_path, "hosttest-owner.json")
        if os.path.islink(owner_path) or not os.path.isfile(owner_path):
            continue
        try:
            with open(owner_path, encoding="utf-8") as fh:
                doc = json.load(fh)
        except (ValueError, RecursionError, OSError):
            continue
        if isinstance(doc, dict) and doc.get("version") == OWNER_MANIFEST_VERSION:
            results.append((owner_path, doc))
    return results


def invalidate_owner_manifest_repo_dir(owner_path, new_label, reassigned_at):
    """Clear repo_dir from a superseded ownership manifest after another label reuses the slot."""
    if os.path.islink(owner_path) or not os.path.isfile(owner_path):
        return
    with open(owner_path, encoding="utf-8") as fh:
        doc = json.load(fh)
    if not isinstance(doc, dict) or doc.get("version") != OWNER_MANIFEST_VERSION:
        return
    doc["repo_dir"] = None
    doc["repo_dir_reassigned_to"] = new_label
    doc["repo_dir_reassigned_at"] = reassigned_at
    with open(owner_path, "w", encoding="utf-8") as fh:
        json.dump(doc, fh, indent=2, ensure_ascii=False)
        fh.write("\n")


def archive_previous_report(work_dir, report_path):
    """Rename an existing report-<label>.md to report-<label>.md.prev-<UTC-ts>."""
    _assert_safe_replace_path(work_dir, report_path)
    return _move_report_to_archive(report_path, report_path)


def _move_report_to_archive(src_path, canonical_report_path):
    """Rename src_path to <canonical_report_path>.prev-<UTC-ts>."""
    stamp = datetime.datetime.now(datetime.timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    dest = f"{canonical_report_path}.prev-{stamp}"
    idx = 2
    while os.path.lexists(dest):
        dest = f"{canonical_report_path}.prev-{stamp}-{idx}"
        idx += 1
    os.rename(src_path, dest)
    return dest


def default_command_runner(cmd, cwd=None, timeout=DEFAULT_COMMAND_TIMEOUT_SECONDS):
    """Run an external command and return (returncode, stdout, stderr)."""
    try:
        proc = subprocess.run(
            cmd,
            cwd=cwd,
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=timeout,
        )
    except subprocess.TimeoutExpired as exc:
        raise HosttestTimeoutError(
            f"command timed out after {timeout}s: {' '.join(cmd)}"
        ) from exc
    return proc.returncode, proc.stdout, proc.stderr


def _run_cmd(runner, cmd, cwd=None, timeout=DEFAULT_COMMAND_TIMEOUT_SECONDS):
    """Invoke runner passing timeout when supported (compatible with injected test runners)."""
    if runner is default_command_runner:
        return runner(cmd, cwd=cwd, timeout=timeout)
    try:
        if cwd is None:
            return runner(cmd, timeout=timeout)
        return runner(cmd, cwd=cwd, timeout=timeout)
    except TypeError:
        if cwd is None:
            return runner(cmd)
        return runner(cmd, cwd=cwd)


def assert_git_toplevel_matches(repo_dir, runner=default_command_runner, timeout=DEFAULT_COMMAND_TIMEOUT_SECONDS):
    """Verify .git is a standalone directory and git rev-parse --show-toplevel equals realpath(repo_dir)."""
    dot_git = os.path.join(repo_dir, ".git")
    if os.path.islink(dot_git) or not os.path.isdir(dot_git):
        raise ValueError(
            f"expected a standalone git repository directory (not a linked worktree or symlinked .git): {repo_dir}"
        )
    rc, stdout, stderr = _run_cmd(
        runner, ["git", "-C", repo_dir, "rev-parse", "--show-toplevel"], timeout=timeout
    )
    if rc != 0:
        raise RuntimeError(f"git rev-parse --show-toplevel failed in {repo_dir}: {stderr.strip()}")
    toplevel = stdout.strip()
    if not toplevel:
        raise RuntimeError(f"git rev-parse --show-toplevel returned empty output in {repo_dir}")
    real_top = os.path.realpath(toplevel)
    real_repo = os.path.realpath(repo_dir)
    if os.path.normcase(real_top) != os.path.normcase(real_repo):
        raise ValueError(
            f"git top-level ({real_top}) does not match repository directory ({real_repo}); "
            "check for external core.worktree or linked worktree configuration"
        )


def remove_git_remotes(repo_dir, runner=default_command_runner, timeout=DEFAULT_COMMAND_TIMEOUT_SECONDS):
    """Remove every configured git remote inside a standalone repository copy."""
    dot_git = os.path.join(repo_dir, ".git")
    if not os.path.lexists(dot_git):
        return
    if os.path.islink(dot_git) or not os.path.isdir(dot_git):
        raise ValueError(
            f"refusing to edit git remotes: {dot_git} is not a standalone .git directory"
        )
    if not _path_is_within(repo_dir, dot_git):
        raise ValueError(f"refusing to edit git remotes outside {repo_dir}: {dot_git}")

    code, stdout, stderr = _run_cmd(runner, ["git", "-C", repo_dir, "remote"], timeout=timeout)
    if code != 0:
        raise RuntimeError(f"git remote listing failed in {repo_dir}: {stderr.strip()}")
    for remote in [line.strip() for line in stdout.splitlines() if line.strip()]:
        rc, _, err = _run_cmd(
            runner, ["git", "-C", repo_dir, "remote", "remove", remote], timeout=timeout
        )
        if rc != 0:
            raise RuntimeError(f"git remote remove {remote} failed in {repo_dir}: {err.strip()}")


def is_sensitive_filename(rel_path):
    """Return True if a path's basename matches conservative sensitive-shaped filename rules."""
    base = os.path.basename(rel_path.replace("\\", "/")).lower()
    if not base:
        return False
    for suffix in SENSITIVE_TEMPLATE_SUFFIXES:
        if base.endswith(suffix):
            return False
    if base in SENSITIVE_EXACT_NAMES or base.startswith(".env."):
        return True
    if base.startswith("secrets.") or base.startswith("id_rsa.") or base.startswith("id_ed25519."):
        return True
    for suffix in SENSITIVE_SUFFIXES:
        if base.endswith(suffix):
            return True
    components = base.split(".")
    if any(comp == "env" for comp in components[1:]):
        return True
    ext = components[-1] if len(components) > 1 else ""
    if ext and ext not in SENSITIVE_DATA_EXTENSIONS:
        return False
    words = [w for w in re.split(r"[.\-_]+", base) if w]
    if any(w in SENSITIVE_KEYWORDS for w in words):
        return True
    for idx in range(len(words) - 1):
        if words[idx] == "api" and words[idx + 1] in ("key", "keys"):
            return True
    return False


def _sanitize_git_config_key(key):
    """Redact any embedded URL userinfo inside a git config key name."""
    return URL_USERINFO_RE.sub(r"\1<redacted>\3", key)


def is_credential_git_config_key(key):
    """Return True if a local git config key name is likely credential-bearing."""
    if not isinstance(key, str) or not key:
        return False
    kl = key.lower()
    if kl.startswith("credential."):
        return True
    if kl in (
        "http.extraheader",
        "http.proxy",
        "https.proxy",
        "http.sslkey",
        "http.cookiefile",
        "sendemail.smtppass",
        "sendemail.smtpuser",
    ):
        return True
    if kl.startswith("http.") and (
        kl.endswith(".extraheader")
        or kl.endswith(".proxy")
        or kl.endswith(".sslkey")
        or kl.endswith(".sslkeypasswordprotected")
        or kl.endswith(".cookiefile")
    ):
        return True
    if kl.startswith("url.") and (kl.endswith(".insteadof") or kl.endswith(".pushinsteadof")):
        if "://" in kl and "@" in kl.split("://", 1)[1].split("/", 1)[0]:
            return True
    return bool(CREDENTIAL_GIT_KEY_RE.search(kl))


def detect_credential_git_config_keys(
    repo_dir, runner=default_command_runner, timeout=DEFAULT_COMMAND_TIMEOUT_SECONDS
):
    """Inspect local git config key names (never values) for credential-bearing entries."""
    dot_git = os.path.join(repo_dir, ".git")
    if not os.path.isdir(dot_git) or os.path.islink(dot_git):
        return []
    rc, stdout, _ = _run_cmd(
        runner,
        ["git", "-C", repo_dir, "config", "--local", "--list", "--name-only"],
        timeout=timeout,
    )
    if rc != 0:
        return []
    found = set()
    for line in stdout.splitlines():
        key = line.strip()
        if is_credential_git_config_key(key):
            found.add(_sanitize_git_config_key(key))
    return sorted(found)


def _git_visible_relpaths(src_dir, timeout=DEFAULT_COMMAND_TIMEOUT_SECONDS):
    """List git-visible relative paths (`git ls-files -co --exclude-standard -z`).

    Git always emits `/` as the directory separator even on Windows, so any
    backslash in the output is a literal filename character and must NOT be
    rewritten. Fails closed if git fails.
    """
    try:
        proc = subprocess.run(
            ["git", "-C", src_dir, "ls-files", "-co", "--exclude-standard", "-z"],
            capture_output=True,
            timeout=timeout,
        )
    except subprocess.TimeoutExpired as exc:
        raise HosttestTimeoutError(
            f"git ls-files timed out after {timeout}s in {src_dir}"
        ) from exc
    if proc.returncode != 0:
        err = proc.stderr.decode("utf-8", errors="replace").strip()
        raise RuntimeError(
            f"git ls-files -co --exclude-standard failed in {src_dir} (exit {proc.returncode}): {err}"
        )
    seen = set()
    ordered = []
    for raw_item in proc.stdout.split(b"\0"):
        if not raw_item:
            continue
        rel = raw_item.decode("utf-8", errors="surrogateescape")
        if rel not in seen:
            seen.add(rel)
            ordered.append(rel)
    return ordered


def _git_deleted_relpaths(src_dir, timeout=DEFAULT_COMMAND_TIMEOUT_SECONDS):
    """List tracked files deleted in the working tree (`git ls-files -d -z`)."""
    try:
        proc = subprocess.run(
            ["git", "-C", src_dir, "ls-files", "-d", "-z"],
            capture_output=True,
            timeout=timeout,
        )
    except subprocess.TimeoutExpired as exc:
        raise HosttestTimeoutError(
            f"git ls-files -d timed out after {timeout}s in {src_dir}"
        ) from exc
    if proc.returncode != 0:
        err = proc.stderr.decode("utf-8", errors="replace").strip()
        raise RuntimeError(
            f"git ls-files -d failed in {src_dir} (exit {proc.returncode}): {err}"
        )
    deleted = set()
    for raw_item in proc.stdout.split(b"\0"):
        if not raw_item:
            continue
        deleted.add(raw_item.decode("utf-8", errors="surrogateescape"))
    return deleted


def copy_git_visible_repo(src_dir, dst_dir, timeout=DEFAULT_COMMAND_TIMEOUT_SECONDS, require_git=True, runner=default_command_runner):
    """Copy a repository as `.git` (without `.git/worktrees`) + git-visible files + `.aoci/`.

    Git-ignored files (local host configs, build outputs, local secrets) are
    never copied. Files exposed to Git (tracked or untracked-not-ignored) are
    copied verbatim (symlinks preserved) so verify/check conclusions never
    change; any sensitive-shaped filenames among them are returned as warnings
    without ever opening their contents. Any listed path that cannot be copied
    fails closed unless it is a tracked file deleted in the working tree.

    When require_git=False (collect on a pure non-git directory without `.git`),
    copies the directory preserving symlinks and warns on sensitive-shaped names.
    """
    dot_git = os.path.join(src_dir, ".git")
    has_dot_git = os.path.lexists(dot_git)

    if not has_dot_git:
        if require_git:
            raise ValueError(f"standalone git repository required (missing .git): {src_dir}")
        shutil.copytree(src_dir, dst_dir, symlinks=True)
        warnings = []
        for dirpath, dirnames, filenames in os.walk(src_dir, followlinks=False):
            rel_dir = os.path.relpath(dirpath, src_dir)
            dirnames[:] = [
                d for d in dirnames
                if not (rel_dir == "." and d == ".aoci")
                and not os.path.islink(os.path.join(dirpath, d))
            ]
            for fn in filenames:
                rel = fn if rel_dir == "." else os.path.join(rel_dir, fn)
                rel_posix = rel.replace("\\", "/")
                if is_sensitive_filename(rel_posix):
                    warnings.append(rel_posix)
        return sorted(warnings)

    assert_git_toplevel_matches(src_dir, runner=runner, timeout=timeout)
    relpaths = _git_visible_relpaths(src_dir, timeout=timeout)
    deleted_relpaths = _git_deleted_relpaths(src_dir, timeout=timeout)

    os.makedirs(dst_dir, exist_ok=True)
    dst_dot_git = os.path.join(dst_dir, ".git")
    shutil.copytree(dot_git, dst_dot_git, symlinks=True)
    dst_worktrees = os.path.join(dst_dot_git, "worktrees")
    if os.path.lexists(dst_worktrees):
        _unlink_or_rmtree(dst_worktrees)

    sensitive_warnings = []
    for rel in relpaths:
        if rel == ".aoci" or rel.startswith(".aoci/"):
            continue
        parts = [p for p in rel.split("/") if p]
        if not parts or any(p == ".." for p in parts):
            raise RuntimeError(f"refusing unsafe git-listed relative path: {rel!r}")
        src_path = os.path.join(src_dir, *parts)
        if not os.path.lexists(src_path):
            if rel in deleted_relpaths:
                continue
            raise RuntimeError(
                f"git-listed path cannot be copied (missing on disk and not a worktree deletion): "
                f"{rel!r} ({src_path})"
            )
        dst_path = os.path.join(dst_dir, *parts)
        parent = os.path.dirname(dst_path)
        if parent:
            os.makedirs(parent, exist_ok=True)
        if os.path.islink(src_path):
            os.symlink(os.readlink(src_path), dst_path)
        elif os.path.isdir(src_path):
            # Submodule gitlink directory entry.
            os.makedirs(dst_path, exist_ok=True)
        else:
            shutil.copy2(src_path, dst_path)
        if is_sensitive_filename(rel):
            sensitive_warnings.append(rel)

    src_aoci = os.path.join(src_dir, ".aoci")
    if os.path.islink(src_aoci):
        raise ValueError(f"refusing to copy symlinked .aoci directory: {src_aoci}")
    if os.path.isdir(src_aoci):
        shutil.copytree(src_aoci, os.path.join(dst_dir, ".aoci"), symlinks=True)

    return sorted(sensitive_warnings)


def strip_aoci_block_bytes(data):
    """Strip <!-- aoci:begin --> ... <!-- aoci:end --> preserving original newlines/bytes."""
    start = data.find(AOCI_BEGIN_MARKER)
    if start == -1:
        return data, False
    end = data.find(AOCI_END_MARKER, start + len(AOCI_BEGIN_MARKER))
    if end == -1:
        return data, False

    newline = b"\r\n" if b"\r\n" in data else b"\n"
    after = end + len(AOCI_END_MARKER)
    while after < len(data) and data[after : after + 1] in (b"\r", b"\n"):
        after += 1
    before = data[:start].rstrip(b"\r\n")
    remainder = data[after:]
    if before and remainder:
        return before + newline + newline + remainder, True
    if before:
        return before + newline, True
    return remainder, True


def clean_aoci_assets(repo_dir, runner=default_command_runner, timeout=DEFAULT_COMMAND_TIMEOUT_SECONDS):
    """Remove pre-existing AOCI assets so first-build starts from a clean slate.

    Never writes through symlinks; symlinked host dirs or AGENTS.md inside the
    isolated copy are unlinked without modifying their external targets.
    """
    removed = []

    aoci_dir = os.path.join(repo_dir, ".aoci")
    if os.path.lexists(aoci_dir):
        _unlink_or_rmtree(aoci_dir)
        removed.append(".aoci")

    # Unlink symlinked host integration directories inside the copy so no
    # subsequent init can traverse into external paths.
    for host_dir in (".claude", ".pi", ".codex", ".agents", ".cursor", ".vscode"):
        hp = os.path.join(repo_dir, host_dir)
        if os.path.islink(hp):
            os.unlink(hp)
            removed.append(f"{host_dir}(symlink)")

    patterns = (
        "aoci.txt",
        "aoci.*.txt",
        ".mcp.json",
        ".mcp.json.backup.*",
        "opencode.json",
        "opencode.json.backup.*",
    )
    for pattern in patterns:
        for match in sorted(glob.glob(os.path.join(repo_dir, pattern))):
            _unlink_or_rmtree(match)
            removed.append(os.path.basename(match))

    nested_paths = (
        ".pi/mcp.json",
        ".codex/config.toml",
        ".codex/hooks.json",
        ".claude/settings.json",
        ".claude/settings.local.json",
        ".agents/plugins/aoci",
    )
    for rel in nested_paths:
        parts = rel.split("/")
        cur = repo_dir
        parent_is_link = False
        for part in parts[:-1]:
            cur = os.path.join(cur, part)
            if os.path.islink(cur):
                parent_is_link = True
                break
        if parent_is_link:
            continue
        target = os.path.join(repo_dir, *parts)
        if os.path.lexists(target):
            _unlink_or_rmtree(target)
            removed.append(rel)

    # Strip AOCI MCP entries from tracked .cursor/mcp.json and .vscode/mcp.json
    # (preserving unrelated user servers; unlinking if AOCI was the only server or a symlink).
    for rel, container_key in ((".cursor/mcp.json", "mcpServers"), (".vscode/mcp.json", "servers")):
        parts = rel.split("/")
        cur = repo_dir
        parent_is_link = False
        for part in parts[:-1]:
            cur = os.path.join(cur, part)
            if os.path.islink(cur):
                parent_is_link = True
                break
        if parent_is_link:
            continue
        target = os.path.join(repo_dir, *parts)
        if os.path.islink(target):
            os.unlink(target)
            removed.append(f"{rel}(symlink)")
        elif os.path.isfile(target) and _strip_json_mcp_aoci(target, container_key):
            removed.append(rel)

    agents_path = os.path.join(repo_dir, "AGENTS.md")
    if os.path.islink(agents_path):
        os.unlink(agents_path)
        removed.append("AGENTS.md(symlink)")
    elif os.path.isfile(agents_path):
        with open(agents_path, "rb") as fh:
            original = fh.read()
        updated, changed = strip_aoci_block_bytes(original)
        if changed:
            if updated.strip():
                with open(agents_path, "wb") as fh:
                    fh.write(updated)
            else:
                os.unlink(agents_path)
            removed.append("AGENTS.md(aoci-block)")

    dot_git = os.path.join(repo_dir, ".git")
    if removed and os.path.isdir(dot_git) and not os.path.islink(dot_git):
        rc, status_out, _ = _run_cmd(
            runner, ["git", "-C", repo_dir, "status", "--porcelain"], timeout=timeout
        )
        if rc == 0 and status_out.strip():
            rc_add, _, err_add = _run_cmd(
                runner, ["git", "-C", repo_dir, "add", "-A"], timeout=timeout
            )
            if rc_add != 0:
                raise RuntimeError(f"git add -A failed during first-build cleanup: {err_add.strip()}")
            rc_ci, _, err_ci = _run_cmd(
                runner,
                [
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
                    "--no-verify",
                    "-m",
                    "hosttest: remove pre-existing AOCI assets for first-build",
                ],
                timeout=timeout,
            )
            if rc_ci != 0:
                raise RuntimeError(f"git commit failed during first-build cleanup: {err_ci.strip()}")

    return removed


AGY_MCP_TOOL_NAME_MAX_CHARS = 64
AOCI_MCP_TOOL_NAMES = (
    "aoci_rules",
    "aoci_overview",
    "aoci_header",
    "aoci_search",
    "aoci_get_entries",
    "aoci_maintain",
    "aoci_update_entry",
    "aoci_remove_entry",
    "aoci_report",
)


def sanitize_identifier(label):
    """Build a collision-free lowercase kebab-case identifier from label."""
    slug = re.sub(r"[^a-z0-9-]+", "-", label.lower()).strip("-") or "run"
    digest = hashlib.sha256(label.encode("utf-8")).hexdigest()[:6]
    return f"{slug}-{digest}"


def agy_server_name_for_label(label):
    """Build a short, collision-resistant AGY MCP server name from label.

    Antigravity qualifies each MCP tool as ``mcp_<server>_<tool>`` and disables
    any tool whose qualified name exceeds 64 characters. Using ``aoci-ht-<6hex>``
    (14 chars) keeps all nine AOCI tools at <=36 chars regardless of label length.
    """
    digest = hashlib.sha256(label.encode("utf-8")).hexdigest()[:6]
    return f"aoci-ht-{digest}"


def assert_agy_tool_names_fit(server_name):
    """Refuse an AGY server name if any qualified MCP tool name exceeds 64 chars."""
    too_long = []
    for tool_name in AOCI_MCP_TOOL_NAMES:
        qualified = f"mcp_{server_name}_{tool_name}"
        if len(qualified) > AGY_MCP_TOOL_NAME_MAX_CHARS:
            too_long.append(f"{qualified} ({len(qualified)}>{AGY_MCP_TOOL_NAME_MAX_CHARS})")
    if too_long:
        raise RuntimeError(
            f"AGY MCP server name {server_name!r} exceeds the {AGY_MCP_TOOL_NAME_MAX_CHARS}-char "
            f"qualified tool name limit (mcp_<server>_<tool>): {', '.join(too_long)}"
        )


def stage_agy_workspace_plugin(repo_dir, kit_binary, label):
    """Stage a test-harness AGY workspace plugin under <repo>/.agents/plugins/aoci/.

    Used only when --prestage-agy is requested or as a day2 fallback for
    pre-v0.2.1 binaries that do not support `aoci init --agent antigravity`.
    Refuses to write through any symlink component.
    """
    unique_name = agy_server_name_for_label(label)
    assert_agy_tool_names_fit(unique_name)
    plugin_dir = assert_no_symlink_components_under(repo_dir, ".agents/plugins/aoci")
    os.makedirs(plugin_dir, exist_ok=True)

    plugin_json_path = assert_no_symlink_components_under(repo_dir, ".agents/plugins/aoci/plugin.json")
    mcp_config_path = assert_no_symlink_components_under(repo_dir, ".agents/plugins/aoci/mcp_config.json")

    plugin_manifest = {
        "name": unique_name,
        "description": (
            "Test-preparation workspace plugin generated by scripts/blackbox/hosttest.py "
            "for an isolated Google Antigravity (AGY) real-host test."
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

    with open(plugin_json_path, "w", encoding="utf-8") as fh:
        json.dump(plugin_manifest, fh, indent=2, ensure_ascii=False)
        fh.write("\n")
    with open(mcp_config_path, "w", encoding="utf-8") as fh:
        json.dump(mcp_config, fh, indent=2, ensure_ascii=False)
        fh.write("\n")

    dot_git = os.path.join(repo_dir, ".git")
    if os.path.isdir(dot_git) and not os.path.islink(dot_git):
        exclude_path = assert_no_symlink_components_under(repo_dir, ".git/info/exclude")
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
        "mode": "prestaged",
    }


def _strip_outer_quotes(tok):
    """Strip matching outer single or double quotes from a token without eating backslashes."""
    while len(tok) >= 2 and tok[0] == tok[-1] and tok[0] in ('"', "'"):
        tok = tok[1:-1]
    return tok


def _tokenize_command(cmd_str):
    """Best-effort command tokenization preserving Windows backslashes and POSIX/Windows quotes."""
    if not isinstance(cmd_str, str) or not cmd_str.strip():
        return []
    try:
        raw_tokens = shlex.split(cmd_str, posix=False)
    except ValueError:
        raw_tokens = cmd_str.split()
    tokens = []
    for tok in raw_tokens:
        cleaned = _strip_outer_quotes(tok)
        if cleaned:
            tokens.append(cleaned)
    return tokens


def is_aoci_claude_hook_command(cmd_str):
    """Return True ONLY when cmd_str invokes AOCI's claude-pretool.sh or `aoci ... hook pretool`.

    Works on both POSIX and Windows command forms (including unquoted Windows
    drive-letter backslash paths and bare paths containing spaces). Never
    matches unrelated user hooks whose paths happen to contain 'aoci' (for
    example under ~/aoci-hosttest or /opt/tools/aoci-notes/).
    """
    if not isinstance(cmd_str, str) or not cmd_str.strip():
        return False
    tokens = _tokenize_command(cmd_str)
    if not tokens:
        return False

    # Case 1: script path ending in /.aoci/hooks/claude-pretool.sh (or relative .aoci/hooks/claude-pretool.sh).
    # Also test the whole stripped string to handle unquoted paths containing spaces.
    candidates = [_strip_outer_quotes(cmd_str.strip())] + tokens
    for tok in candidates:
        norm = tok.replace("\\", "/").lower()
        if norm == ".aoci/hooks/claude-pretool.sh" or norm.endswith("/.aoci/hooks/claude-pretool.sh"):
            return True

    # Case 2: direct invocation `<path-to-aoci> [...] hook pretool [...]`.
    for idx, tok in enumerate(tokens):
        base = os.path.basename(tok.replace("\\", "/")).lower()
        if base in ("aoci", "aoci.exe"):
            rest = tokens[idx + 1 :]
            for j in range(len(rest) - 1):
                if rest[j] == "hook" and rest[j + 1] == "pretool":
                    return True
    return False


def _file_has_aoci_claude_hook(settings_path):
    """Inspect a .claude/settings.json file and return True if it contains an AOCI Claude hook."""
    if not os.path.isfile(settings_path) or os.path.islink(settings_path):
        return False
    try:
        with open(settings_path, encoding="utf-8", errors="replace") as fh:
            doc = json.load(fh)
    except (ValueError, RecursionError, OSError):
        return False
    if not isinstance(doc, dict):
        return False
    hooks = doc.get("hooks")
    if not isinstance(hooks, dict):
        return False
    for entries in hooks.values():
        if not isinstance(entries, list):
            continue
        for entry in entries:
            if not isinstance(entry, dict):
                continue
            if is_aoci_claude_hook_command(entry.get("command")):
                return True
            subhooks = entry.get("hooks")
            if isinstance(subhooks, list):
                for h in subhooks:
                    if isinstance(h, dict) and is_aoci_claude_hook_command(h.get("command")):
                        return True
    return False


def _strip_json_mcp_aoci(path, container_key):
    """Remove only container_key['aoci'] from a JSON MCP config, preserving all other keys."""
    with open(path, encoding="utf-8", errors="replace") as fh:
        raw = fh.read()
    try:
        doc = json.loads(raw)
    except (ValueError, RecursionError):
        return False
    if not isinstance(doc, dict):
        return False
    container = doc.get(container_key)
    if not isinstance(container, dict) or "aoci" not in container:
        return False
    del container["aoci"]
    if not container:
        del doc[container_key]
    if not doc:
        os.unlink(path)
    else:
        with open(path, "w", encoding="utf-8") as fh:
            json.dump(doc, fh, indent=2, ensure_ascii=False)
            fh.write("\n")
    return True


def strip_claude_aoci_hooks(path):
    """Remove ONLY AOCI hook commands from .claude/settings.json, preserving all user hooks."""
    with open(path, encoding="utf-8", errors="replace") as fh:
        raw = fh.read()
    try:
        doc = json.loads(raw)
    except (ValueError, RecursionError):
        return False
    if not isinstance(doc, dict):
        return False
    hooks = doc.get("hooks")
    if not isinstance(hooks, dict):
        return False

    removed_any = False
    for event_name in list(hooks.keys()):
        entries = hooks.get(event_name)
        if not isinstance(entries, list):
            continue
        kept_entries = []
        for entry in entries:
            if not isinstance(entry, dict):
                kept_entries.append(entry)
                continue
            if is_aoci_claude_hook_command(entry.get("command")):
                removed_any = True
                continue
            subhooks = entry.get("hooks")
            if isinstance(subhooks, list):
                kept_sub = []
                for h in subhooks:
                    if isinstance(h, dict) and is_aoci_claude_hook_command(h.get("command")):
                        removed_any = True
                        continue
                    kept_sub.append(h)
                if not kept_sub and subhooks:
                    # All subhooks in this matcher were AOCI hooks; drop the empty matcher entry.
                    continue
                if len(kept_sub) != len(subhooks):
                    entry = dict(entry, hooks=kept_sub)
            kept_entries.append(entry)
        if kept_entries:
            hooks[event_name] = kept_entries
        else:
            del hooks[event_name]

    if not removed_any:
        return False
    if not hooks:
        del doc["hooks"]
    if not doc:
        os.unlink(path)
    else:
        with open(path, "w", encoding="utf-8") as fh:
            json.dump(doc, fh, indent=2, ensure_ascii=False)
            fh.write("\n")
    return True


def strip_codex_aoci_config(path):
    """Strip AOCI-managed Codex blocks from .codex/config.toml by AOCI's own markers.

    Removes:
      - `# aoci:codex-compact-prompt:v1` + its `compact_prompt = \"\"\"...\"\"\"` value
      - `[mcp_servers.aoci]` (and quoted TOML equivalents) table block
      - `# aoci:codex-compact-hook:v1` + its `[[hooks.SessionStart]]` &
        `[[hooks.SessionStart.hooks]]` tables
    Preserves all unrelated user TOML keys and tables.
    """
    with open(path, encoding="utf-8", errors="replace") as fh:
        raw = fh.read()
    has_bom = raw.startswith("\ufeff")
    body = raw[1:] if has_bom else raw
    lines = body.splitlines(keepends=True)

    out = []
    mode = None  # None | "prompt_wait" | "prompt_multiline" | "mcp" | "hook"
    removed_any = False

    for line in lines:
        stripped = line.strip()

        if mode == "prompt_multiline":
            if '"""' in stripped:
                mode = None
            continue

        if mode == "prompt_wait":
            if stripped == "" or stripped.startswith("#"):
                continue
            if stripped.startswith("compact_prompt"):
                after_eq = stripped.split("=", 1)[1].strip() if "=" in stripped else ""
                if after_eq.startswith('"""'):
                    rest = after_eq[3:]
                    mode = None if '"""' in rest else "prompt_multiline"
                else:
                    mode = None
                continue
            mode = None
            # Fall through to process this non-compact_prompt line normally.

        if mode == "mcp":
            if stripped == CODEX_COMPACT_HOOK_MARKER:
                mode = "hook"
                removed_any = True
                continue
            if stripped == CODEX_COMPACT_PROMPT_MARKER:
                mode = "prompt_wait"
                removed_any = True
                continue
            if stripped.startswith("[") and stripped.endswith("]"):
                mode = None
            else:
                continue

        if mode == "hook":
            if stripped == CODEX_COMPACT_PROMPT_MARKER:
                mode = "prompt_wait"
                removed_any = True
                continue
            if CODEX_MCP_HEADER_RE.match(stripped):
                mode = "mcp"
                removed_any = True
                continue
            if stripped.startswith("[") and stripped.endswith("]"):
                # Keep consuming [[hooks.SessionStart]] and [[hooks.SessionStart.hooks]].
                if stripped in ("[[hooks.SessionStart]]", "[[hooks.SessionStart.hooks]]"):
                    continue
                mode = None
            else:
                continue

        if stripped == CODEX_COMPACT_PROMPT_MARKER:
            mode = "prompt_wait"
            removed_any = True
            continue
        if stripped == CODEX_COMPACT_HOOK_MARKER:
            mode = "hook"
            removed_any = True
            continue
        if CODEX_MCP_HEADER_RE.match(stripped):
            mode = "mcp"
            removed_any = True
            continue

        out.append(line)

    if not removed_any:
        return False

    # Drop orphan AOCI-only comment lines left right above removed [mcp_servers.aoci] if file is otherwise empty.
    remaining = "".join(out)
    non_comment = [
        ln.strip() for ln in remaining.splitlines()
        if ln.strip() and not ln.strip().startswith("#")
    ]
    if not non_comment:
        os.unlink(path)
    else:
        with open(path, "w", encoding="utf-8") as fh:
            if has_bom:
                fh.write("\ufeff")
            fh.write(remaining.lstrip("\r\n"))
    return True


def _remove_backup_files(repo_dir):
    """Remove *.backup.* files produced by `aoci init` so none remain in the copy."""
    backup_globs = (
        ".mcp.json.backup.*",
        "opencode.json.backup.*",
        ".pi/mcp.json.backup.*",
        ".codex/config.toml.backup.*",
        ".claude/settings.json.backup.*",
        ".cursor/mcp.json.backup.*",
        ".vscode/mcp.json.backup.*",
        ".agents/plugins/aoci/mcp_config.json.backup.*",
        ".agents/plugins/aoci/plugin.json.backup.*",
        ".aoci/backups/*",
    )
    for pat in backup_globs:
        parts = pat.split("/")
        # Never traverse symlinked parent dirs.
        cur = repo_dir
        parent_link = False
        for p in parts[:-1]:
            cur = os.path.join(cur, p)
            if os.path.islink(cur):
                parent_link = True
                break
        if parent_link:
            continue
        for match in sorted(glob.glob(os.path.join(repo_dir, *parts))):
            _unlink_or_rmtree(match)


def _snapshot_repo_file_digests(repo_dir):
    """Hash every non-.git file/symlink under repo_dir for before/after rebind comparison."""
    digests = {}
    for dirpath, dirnames, filenames in os.walk(repo_dir, followlinks=False):
        rel_dir = os.path.relpath(dirpath, repo_dir)
        kept_dirs = []
        for d in sorted(dirnames):
            if rel_dir == "." and d == ".git":
                continue
            dp = os.path.join(dirpath, d)
            rel_d = d if rel_dir == "." else os.path.join(rel_dir, d).replace("\\", "/")
            if os.path.islink(dp):
                digests[rel_d] = ("link", os.readlink(dp))
            else:
                kept_dirs.append(d)
        dirnames[:] = kept_dirs
        for fn in sorted(filenames):
            fp = os.path.join(dirpath, fn)
            rel_f = fn if rel_dir == "." else os.path.join(rel_dir, fn).replace("\\", "/")
            if os.path.islink(fp):
                digests[rel_f] = ("link", os.readlink(fp))
            else:
                h = hashlib.sha256()
                with open(fp, "rb") as fh:
                    while True:
                        chunk = fh.read(65536)
                        if not chunk:
                            break
                        h.update(chunk)
                digests[rel_f] = ("file", h.hexdigest())
    return digests


def _diff_file_digests(before, after):
    """Compute added, modified, and removed file lists between two digest snapshots."""
    before_keys = set(before)
    after_keys = set(after)
    added = sorted(after_keys - before_keys)
    removed = sorted(before_keys - after_keys)
    modified = sorted(k for k in (before_keys & after_keys) if before[k] != after[k])
    return {"added": added, "modified": modified, "removed": removed}


def _is_unsupported_antigravity_agent_error(stdout, stderr):
    """Return True when a legacy pre-v0.2.1 binary rejects `--agent antigravity` as unknown."""
    combined = f"{stdout}\n{stderr}".lower()
    return "antigravity" in combined and any(
        tok in combined for tok in ("unknown agent", "unsupported agent", "invalid agent", "未知")
    )


def rebind_day2_host_configs(
    repo_dir,
    source_dir,
    kit_binary,
    host,
    label,
    prestage_agy=False,
    runner=default_command_runner,
    timeout=DEFAULT_COMMAND_TIMEOUT_SECONDS,
):
    """Rebind ONLY the selected --host integration in a day2 copy.

    1. Delete `.aoci/hooks/` and `.aoci/backups/` (init will recreate what is needed).
    2. Strip AOCI entries from any git-tracked host config files present in the copy
       (`.mcp.json`, `.pi/mcp.json`, `opencode.json`, `.cursor/mcp.json`,
       `.vscode/mcp.json`, `.claude/settings.json`, `.codex/config.toml`) and
       remove any pre-existing `.agents/plugins/aoci`.
    3. Run ONLY the selected host's init (`init --agent claude [--hooks]` for claude;
       `init --agent antigravity` for agy, falling back to test-harness pre-staging
       only when --prestage-agy is set or the kit binary is pre-v0.2.1).
    4. Remove any `*.backup.*` files created during rebinding.
    """
    rebound = []
    agy_plugin = None

    # 1. Remove init-generated scripts/backups inside copy's .aoci/.
    for sub in (".aoci/hooks", ".aoci/backups"):
        target = os.path.join(repo_dir, *sub.split("/"))
        if os.path.lexists(target):
            _unlink_or_rmtree(target)
            rebound.append(f"cleaned:{sub}")

    # 2. Detect whether source had AOCI Claude hooks before stripping (source's
    #    .claude/settings.json may be git-ignored and therefore absent from copy).
    source_had_claude_hooks = False
    if host == "claude":
        source_had_claude_hooks = _file_has_aoci_claude_hook(
            os.path.join(source_dir, ".claude", "settings.json")
        )

    # 3. Strip AOCI entries from any tracked host config files that entered the copy.
    for rel, key in (
        (".mcp.json", "mcpServers"),
        (".pi/mcp.json", "mcpServers"),
        ("opencode.json", "mcp"),
        (".cursor/mcp.json", "mcpServers"),
        (".vscode/mcp.json", "servers"),
    ):
        full = os.path.join(repo_dir, *rel.split("/"))
        if os.path.lexists(full):
            assert_no_symlink_components_under(repo_dir, rel)
            if os.path.isfile(full) and _strip_json_mcp_aoci(full, key):
                rebound.append(f"stripped:{rel}")

    claude_settings = os.path.join(repo_dir, ".claude", "settings.json")
    if os.path.lexists(claude_settings):
        assert_no_symlink_components_under(repo_dir, ".claude/settings.json")
        if os.path.isfile(claude_settings) and strip_claude_aoci_hooks(claude_settings):
            rebound.append("stripped:.claude/settings.json")

    codex_cfg = os.path.join(repo_dir, ".codex", "config.toml")
    if os.path.lexists(codex_cfg):
        assert_no_symlink_components_under(repo_dir, ".codex/config.toml")
        if os.path.isfile(codex_cfg) and strip_codex_aoci_config(codex_cfg):
            rebound.append("stripped:.codex/config.toml")

    agents_dir = os.path.join(repo_dir, ".agents")
    plugins_dir = os.path.join(agents_dir, "plugins")
    old_agy_plugin = os.path.join(plugins_dir, "aoci")
    if (
        not os.path.islink(agents_dir)
        and not os.path.islink(plugins_dir)
        and os.path.lexists(old_agy_plugin)
    ):
        _unlink_or_rmtree(old_agy_plugin)
        rebound.append("removed:.agents/plugins/aoci")

    # 4. Run ONLY the requested --host integration.
    if host == "claude":
        cmd = [
            os.path.abspath(kit_binary),
            "--repo",
            os.path.abspath(repo_dir),
            "init",
            "--agent",
            "claude",
        ]
        if source_had_claude_hooks:
            cmd.append("--hooks")
        rc, stdout, stderr = _run_cmd(runner, cmd, timeout=timeout)
        if rc != 0:
            detail = (stderr or stdout or "").strip()[:400]
            raise RuntimeError(
                f"day2 host config rebind failed running {' '.join(cmd)} (exit {rc}): {detail}"
            )
        rebound.append("init:claude+hooks" if source_had_claude_hooks else "init:claude")
    elif host == "qoder":
        cmd = [
            os.path.abspath(kit_binary),
            "--repo",
            os.path.abspath(repo_dir),
            "init",
            "--agent",
            "qoder",
        ]
        rc, stdout, stderr = _run_cmd(runner, cmd, timeout=timeout)
        if rc != 0:
            detail = (stderr or stdout or "").strip()[:400]
            raise RuntimeError(
                f"day2 host config rebind failed running {' '.join(cmd)} (exit {rc}): {detail}"
            )
        rebound.append("init:qoder")
    elif host == "agy":
        if prestage_agy:
            agy_plugin = stage_agy_workspace_plugin(repo_dir, kit_binary, label)
            rebound.append("staged:agy-plugin")
        else:
            cmd = [
                os.path.abspath(kit_binary),
                "--repo",
                os.path.abspath(repo_dir),
                "init",
                "--agent",
                "antigravity",
            ]
            rc, stdout, stderr = _run_cmd(runner, cmd, timeout=timeout)
            if rc == 0:
                plugin_dir = os.path.join(repo_dir, ".agents", "plugins", "aoci")
                agy_plugin = {
                    "plugin_dir": plugin_dir,
                    "plugin_json": os.path.join(plugin_dir, "plugin.json"),
                    "mcp_config": os.path.join(plugin_dir, "mcp_config.json"),
                    "server_name": "aoci",
                    "mode": "native",
                }
                rebound.append("init:antigravity")
            elif _is_unsupported_antigravity_agent_error(stdout, stderr):
                agy_plugin = stage_agy_workspace_plugin(repo_dir, kit_binary, label)
                rebound.append("staged:agy-plugin(legacy-fallback)")
            else:
                detail = (stderr or stdout or "").strip()[:400]
                raise RuntimeError(
                    f"day2 host config rebind failed running {' '.join(cmd)} (exit {rc}): {detail}"
                )

    # 5. Clean any *.backup.* files created during rebinding.
    _remove_backup_files(repo_dir)
    return rebound, agy_plugin, source_had_claude_hooks


def _verify_positive_host_binding(repo_dir, kit_binary, host, expect_claude_hooks=False, agy_server_name=None):
    """Positive self-check: parse the selected host's config and verify exact realpath bindings."""
    real_repo = os.path.realpath(repo_dir)
    real_bin = os.path.realpath(kit_binary)

    if host in ("claude", "qoder"):
        mcp_path = os.path.join(repo_dir, ".mcp.json")
        if not os.path.isfile(mcp_path) or os.path.islink(mcp_path):
            raise RuntimeError(f"positive self-check failed: missing .mcp.json in {repo_dir}")
        try:
            with open(mcp_path, encoding="utf-8") as fh:
                doc = json.load(fh)
        except (ValueError, RecursionError) as exc:
            raise RuntimeError(f"positive self-check failed: invalid .mcp.json: {exc}") from exc
        srv = (doc.get("mcpServers") or {}).get("aoci") if isinstance(doc, dict) else None
        if not isinstance(srv, dict):
            raise RuntimeError("positive self-check failed: .mcp.json missing mcpServers.aoci")
        _assert_server_binding(srv, real_repo, real_bin, ".mcp.json mcpServers.aoci")

        if host == "claude" and expect_claude_hooks:
            settings_path = os.path.join(repo_dir, ".claude", "settings.json")
            hook_script = os.path.join(repo_dir, ".aoci", "hooks", "claude-pretool.sh")
            if not os.path.isfile(hook_script):
                raise RuntimeError("positive self-check failed: missing .aoci/hooks/claude-pretool.sh")
            if not _file_has_aoci_claude_hook(settings_path):
                raise RuntimeError("positive self-check failed: .claude/settings.json missing AOCI hook")
            # Confirm the AOCI hook command resolves inside repo_dir.
            with open(settings_path, encoding="utf-8") as fh:
                sdoc = json.load(fh)
            bound_hook = False
            for entries in (sdoc.get("hooks") or {}).values():
                if not isinstance(entries, list):
                    continue
                for entry in entries:
                    if not isinstance(entry, dict):
                        continue
                    for h in (entry.get("hooks") or [entry]):
                        if not isinstance(h, dict):
                            continue
                        cmd_str = h.get("command")
                        if is_aoci_claude_hook_command(cmd_str):
                            candidates = [_strip_outer_quotes(cmd_str.strip())] + _tokenize_command(cmd_str)
                            for tok in candidates:
                                norm = tok.replace("\\", "/").lower()
                                if norm.endswith("/.aoci/hooks/claude-pretool.sh") or norm == ".aoci/hooks/claude-pretool.sh":
                                    cand = tok if os.path.isabs(tok) else os.path.join(repo_dir, tok)
                                    if _path_is_within(real_repo, cand):
                                        bound_hook = True
            if not bound_hook:
                raise RuntimeError("positive self-check failed: Claude AOCI hook does not point inside isolated copy")
        if host == "claude" and expect_claude_hooks:
            return ".mcp.json+.claude/settings.json"
        return ".mcp.json"

    if host == "agy":
        assert_agy_tool_names_fit(agy_server_name)
        plugin_path = os.path.join(repo_dir, ".agents", "plugins", "aoci", "plugin.json")
        if not os.path.isfile(plugin_path) or os.path.islink(plugin_path):
            raise RuntimeError(f"positive self-check failed: missing AGY plugin.json in {repo_dir}")
        try:
            with open(plugin_path, encoding="utf-8") as fh:
                pdoc = json.load(fh)
        except (ValueError, RecursionError) as exc:
            raise RuntimeError(f"positive self-check failed: invalid AGY plugin.json: {exc}") from exc
        if not isinstance(pdoc, dict) or not isinstance(pdoc.get("name"), str) or not pdoc["name"].strip():
            raise RuntimeError("positive self-check failed: AGY plugin.json missing non-empty name")
        cfg_path = os.path.join(repo_dir, ".agents", "plugins", "aoci", "mcp_config.json")
        if not os.path.isfile(cfg_path) or os.path.islink(cfg_path):
            raise RuntimeError(f"positive self-check failed: missing AGY mcp_config.json in {repo_dir}")
        try:
            with open(cfg_path, encoding="utf-8") as fh:
                doc = json.load(fh)
        except (ValueError, RecursionError) as exc:
            raise RuntimeError(f"positive self-check failed: invalid AGY mcp_config.json: {exc}") from exc
        srv = (doc.get("mcpServers") or {}).get(agy_server_name) if isinstance(doc, dict) else None
        if not isinstance(srv, dict):
            raise RuntimeError(f"positive self-check failed: AGY mcp_config.json missing server {agy_server_name!r}")
        _assert_server_binding(srv, real_repo, real_bin, f"AGY mcp_config.json {agy_server_name}")
        return ".agents/plugins/aoci/mcp_config.json"

    raise ValueError(f"unsupported host for positive self-check: {host!r}")


def _assert_server_binding(srv, real_repo, real_bin, label):
    cmd = srv.get("command")
    args = srv.get("args")
    if not isinstance(cmd, str) or not cmd:
        raise RuntimeError(f"positive self-check failed: {label} missing command")
    if os.path.normcase(os.path.realpath(cmd)) != os.path.normcase(real_bin):
        raise RuntimeError(
            f"positive self-check failed: {label} command {cmd!r} does not resolve to kit binary {real_bin!r}"
        )
    if not isinstance(args, list) or "--repo" not in args:
        raise RuntimeError(f"positive self-check failed: {label} args missing '--repo'")
    idx = args.index("--repo")
    if idx + 1 >= len(args) or not isinstance(args[idx + 1], str):
        raise RuntimeError(f"positive self-check failed: {label} '--repo' missing path argument")
    repo_arg = args[idx + 1]
    if os.path.normcase(os.path.realpath(repo_arg)) != os.path.normcase(real_repo):
        raise RuntimeError(
            f"positive self-check failed: {label} --repo {repo_arg!r} does not resolve to copy {real_repo!r}"
        )


def _walk_json_strings(obj, out):
    if isinstance(obj, str):
        out.append(obj)
    elif isinstance(obj, list):
        for item in obj:
            _walk_json_strings(item, out)
    elif isinstance(obj, dict):
        for k, v in obj.items():
            if isinstance(k, str):
                out.append(k)
            _walk_json_strings(v, out)


def _unescape_toml_basic_string(raw_inner):
    """Unescape a TOML basic string using JSON string decoding (handles \\uXXXX, \\\\, etc.)."""
    try:
        return json.loads('"' + raw_inner + '"')
    except ValueError:
        return raw_inner


def _extract_strings_from_file(path):
    """Extract all decoded string values from a JSON, TOML, or shell/text config file."""
    with open(path, encoding="utf-8", errors="replace") as fh:
        content = fh.read()
    strings = []
    if path.endswith(".json"):
        try:
            doc = json.loads(content)
            _walk_json_strings(doc, strings)
            return strings
        except (ValueError, RecursionError):
            pass

    # Extract double-quoted (TOML/shell/JSON-like) and single-quoted strings.
    for m in re.finditer(r'"((?:[^"\\]|\\.)*)"', content):
        strings.append(_unescape_toml_basic_string(m.group(1)))
    for m in re.finditer(r"'([^']*)'", content):
        strings.append(m.group(1))
    # Also scan unquoted whitespace-separated tokens (shell scripts / bare values).
    for line in content.splitlines():
        st = line.strip()
        if not st or st.startswith("#"):
            continue
        strings.extend(st.split())
    return strings


def _candidate_paths_from_string(s):
    """Yield path-like candidate strings extracted from a decoded config string."""
    if not s or len(s) < 2:
        return
    # Split compound command strings as well as testing the whole string.
    pieces = [s]
    if any(ch in s for ch in (" ", "\t", "=", ";", "&", "|")):
        pieces.extend(_tokenize_command(s))
        for tok in re.split(r"""[\s"'=;|&]+""", s):
            if tok:
                pieces.append(tok)

    seen = set()
    for raw in pieces:
        cand = raw.strip().strip("\"'`,;")
        if not cand or cand in seen:
            continue
        seen.add(cand)
        if cand.lower().startswith("file://"):
            parsed = urllib.parse.urlparse(cand)
            cand = urllib.parse.unquote(parsed.path or "")
            # Windows file:///C:/... -> C:/...
            if re.match(r"^/[A-Za-z]:/", cand):
                cand = cand[1:]
        elif "%" in cand and ("/" in cand or "\\" in cand):
            cand = urllib.parse.unquote(cand)

        if (
            cand.startswith("/")
            or re.match(r"^[A-Za-z]:[\\/]", cand)
            or cand.startswith("..")
            or "/../" in cand
            or "\\..\\" in cand
        ):
            yield cand


def _normalize_drive_path(path_str):
    """Normalize a Windows drive-letter path (e.g. C:\\a\\b\\..\\c) into POSIX form."""
    m = re.match(r"^([A-Za-z]):[\\/](.*)$", path_str)
    if not m:
        return None
    drive = m.group(1).lower()
    rest = m.group(2).replace("\\", "/")
    parts = []
    for seg in rest.split("/"):
        if not seg or seg == ".":
            continue
        if seg == "..":
            if parts:
                parts.pop()
        else:
            parts.append(seg)
    return f"{drive}:/" + "/".join(parts)


def _path_lands_in_source(cand, repo_dir, real_src, real_repo, src_drive_norm):
    """Return True if candidate path resolves inside source_dir (and NOT inside repo_dir)."""
    # Handle Windows drive-letter paths even when running on Linux.
    cand_drive = _normalize_drive_path(cand)
    if cand_drive is not None and src_drive_norm is not None:
        if cand_drive == src_drive_norm or cand_drive.startswith(src_drive_norm + "/"):
            repo_drive = _normalize_drive_path(real_repo)
            if repo_drive and (cand_drive == repo_drive or cand_drive.startswith(repo_drive + "/")):
                return False
            return True

    if os.path.isabs(cand):
        resolved = os.path.normcase(os.path.realpath(cand))
    else:
        resolved = os.path.normcase(os.path.realpath(os.path.join(repo_dir, cand)))

    norm_src = os.path.normcase(real_src)
    norm_repo = os.path.normcase(real_repo)

    try:
        in_src = os.path.commonpath([norm_src, resolved]) == norm_src
    except ValueError:
        return False
    if not in_src:
        return False
    # If repo_dir itself happens to be outside real_src (always enforced), any
    # path resolving inside real_repo is safe; otherwise it points into source!
    try:
        in_repo = os.path.commonpath([norm_repo, resolved]) == norm_repo
    except ValueError:
        in_repo = False
    return not in_repo


def verify_no_source_path_leaks(repo_dir, source_dir, context="day2"):
    """Negative self-check: scan all known host config files/dirs for paths landing in source_dir."""
    real_src = os.path.realpath(source_dir)
    real_repo = os.path.realpath(repo_dir)
    src_drive_norm = _normalize_drive_path(source_dir) or _normalize_drive_path(real_src)

    scan_targets = []
    leaks = []

    for rel in NEGATIVE_SCAN_FILES:
        parts = rel.split("/")
        cur = repo_dir
        parent_link = None
        for part in parts[:-1]:
            cur = os.path.join(cur, part)
            if os.path.islink(cur):
                parent_link = part
                break
        if parent_link is not None:
            leaks.append(f"{rel} (symlinked parent {parent_link})")
            continue
        full = os.path.join(repo_dir, *parts)
        if not os.path.lexists(full):
            continue
        if os.path.islink(full):
            leaks.append(f"{rel} (symlink)")
            continue
        if os.path.isfile(full):
            scan_targets.append((rel, full))

    for rel_dir in NEGATIVE_SCAN_DIRS:
        parts = rel_dir.split("/")
        cur = repo_dir
        parent_link = None
        for part in parts:
            cur = os.path.join(cur, part)
            if os.path.islink(cur):
                parent_link = part
                break
        if parent_link is not None:
            leaks.append(f"{rel_dir} (symlinked component {parent_link})")
            continue
        if not os.path.isdir(cur):
            continue
        for dirpath, dirnames, filenames in os.walk(cur, followlinks=False):
            for d in list(dirnames):
                dp = os.path.join(dirpath, d)
                if os.path.islink(dp):
                    leaks.append(f"{os.path.relpath(dp, repo_dir)} (symlink)")
                    dirnames.remove(d)
            for fn in sorted(filenames):
                fp = os.path.join(dirpath, fn)
                rel = os.path.relpath(fp, repo_dir).replace("\\", "/")
                if os.path.islink(fp):
                    leaks.append(f"{rel} (symlink)")
                else:
                    scan_targets.append((rel, fp))

    checked = []
    for rel, full in scan_targets:
        checked.append(rel)
        for s in _extract_strings_from_file(full):
            for cand in _candidate_paths_from_string(s):
                if _path_lands_in_source(cand, repo_dir, real_src, real_repo, src_drive_norm):
                    leaks.append(f"{rel} (path {cand!r} resolves inside source repository)")
                    break
            else:
                continue
            break

    if leaks:
        raise RuntimeError(
            f"{context} host-config self-check failed; isolated copy still references source repository: "
            + "; ".join(leaks)
        )
    return checked


def verify_day2_host_configs(
    repo_dir,
    source_dir,
    kit_binary,
    host,
    expect_claude_hooks=False,
    agy_server_name=None,
):
    """Run structured positive AND negative self-checks on all host configs in repo_dir."""
    positive_checked = _verify_positive_host_binding(
        repo_dir,
        kit_binary,
        host,
        expect_claude_hooks=expect_claude_hooks,
        agy_server_name=agy_server_name,
    )
    checked = verify_no_source_path_leaks(repo_dir, source_dir, context="day2")
    return {"positive": positive_checked, "scanned": checked}


def _is_aoci_or_host_asset(rel_path):
    """Return True if rel_path is an AOCI formal/runtime asset or host integration config."""
    norm = rel_path.replace("\\", "/").lstrip("./")
    if not norm:
        return False
    if norm == ".aoci" or norm.startswith(".aoci/"):
        return True
    if norm in ("aoci.txt", "AGENTS.md") or (norm.startswith("aoci.") and norm.endswith(".txt") and "/" not in norm):
        return True
    if norm in NEGATIVE_SCAN_FILES:
        return True
    if norm == ".agents/plugins/aoci" or norm.startswith(".agents/plugins/aoci/"):
        return True
    if norm.startswith(".mcp.json.backup.") or norm.startswith("opencode.json.backup."):
        return True
    return False


def _git_rev_parse_head(repo_dir, timeout=DEFAULT_COMMAND_TIMEOUT_SECONDS):
    """Return current git HEAD commit SHA, or None if not a git repo or unborn HEAD."""
    dot_git = os.path.join(repo_dir, ".git")
    if not os.path.lexists(dot_git):
        return None
    try:
        proc = subprocess.run(
            ["git", "-C", repo_dir, "rev-parse", "--verify", "HEAD"],
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=timeout,
        )
    except (subprocess.TimeoutExpired, OSError):
        return None
    if proc.returncode != 0:
        return None
    head = proc.stdout.strip()
    return head or None


def _digest_worktree_entry(repo_dir, rel_path):
    """Compute a deterministic state token for a worktree path (never mutating anything)."""
    parts = [p for p in rel_path.split("/") if p]
    full = os.path.join(repo_dir, *parts)
    if not os.path.lexists(full):
        return "deleted"
    if os.path.islink(full):
        return "link:" + os.readlink(full)
    if os.path.isdir(full):
        return "dir"
    h = hashlib.sha256()
    with open(full, "rb") as fh:
        while True:
            chunk = fh.read(65536)
            if not chunk:
                break
            h.update(chunk)
    return "file:" + h.hexdigest()


def _snapshot_prepared_dirty_digests(repo_dir, timeout=DEFAULT_COMMAND_TIMEOUT_SECONDS):
    """Record current digests of git-dirty/untracked paths right after prepare (read-only)."""
    dot_git = os.path.join(repo_dir, ".git")
    if not os.path.lexists(dot_git):
        return {}
    try:
        proc = subprocess.run(
            ["git", "-C", repo_dir, "status", "--porcelain=v1", "-z", "-uall"],
            capture_output=True,
            timeout=timeout,
        )
    except (subprocess.TimeoutExpired, OSError):
        return {}
    if proc.returncode != 0:
        return {}
    digests = {}
    tokens = proc.stdout.split(b"\0")
    idx = 0
    while idx < len(tokens):
        raw = tokens[idx]
        idx += 1
        if not raw or len(raw) < 4:
            continue
        code = raw[:2].decode("ascii", errors="replace")
        rel = raw[3:].decode("utf-8", errors="surrogateescape")
        if "R" in code or "C" in code:
            # Skip original path token following rename/copy entry in -z output.
            idx += 1
        if not rel or rel == ".aoci" or rel.startswith(".aoci/"):
            continue
        digests[rel] = _digest_worktree_entry(repo_dir, rel)
    return dict(sorted(digests.items()))


def _count_text_lines_for_diff(path):
    """Count lines in an untracked regular text file (returns 0 for binary/symlink/dir)."""
    if os.path.islink(path) or not os.path.isfile(path):
        return 0
    try:
        with open(path, "rb") as fh:
            head = fh.read(8000)
            if b"\0" in head:
                return 0
            data = head + fh.read()
    except OSError:
        return 0
    if not data:
        return 0
    return len(data.splitlines())


def summarize_git_diff(repo_dir, base_head=None, prepared_dirty_digests=None, timeout=DEFAULT_COMMAND_TIMEOUT_SECONDS):
    """Measure strictly read-only Git diff blast-radius metrics against base_head."""
    empty = {
        "available": False,
        "base_head": None,
        "current_head": None,
        "commits_added": 0,
        "business_files_changed": 0,
        "business_files_added": 0,
        "business_files_modified": 0,
        "business_files_deleted": 0,
        "business_lines_added": 0,
        "business_lines_deleted": 0,
        "business_paths": [],
        "aoci_files_changed": 0,
        "aoci_paths": [],
    }
    dot_git = os.path.join(repo_dir, ".git")
    if not os.path.lexists(dot_git):
        return empty

    current_head = _git_rev_parse_head(repo_dir, timeout=timeout)
    if not current_head:
        return empty
    effective_base = base_head if isinstance(base_head, str) and base_head.strip() else current_head
    prepared_map = prepared_dirty_digests if isinstance(prepared_dirty_digests, dict) else {}

    # Verify effective_base is a valid commit in this repo; fall back to current_head if not.
    try:
        chk = subprocess.run(
            ["git", "-C", repo_dir, "cat-file", "-e", f"{effective_base}^{{commit}}"],
            capture_output=True,
            timeout=timeout,
        )
        if chk.returncode != 0:
            effective_base = current_head
    except (subprocess.TimeoutExpired, OSError):
        return empty

    commits_added = 0
    if effective_base != current_head:
        try:
            cnt = subprocess.run(
                ["git", "-C", repo_dir, "rev-list", "--count", f"{effective_base}..HEAD"],
                capture_output=True,
                text=True,
                encoding="utf-8",
                errors="replace",
                timeout=timeout,
            )
            if cnt.returncode == 0 and cnt.stdout.strip().isdigit():
                commits_added = int(cnt.stdout.strip())
        except (subprocess.TimeoutExpired, OSError):
            pass

    # 1. Tracked changes (committed since effective_base + staged + unstaged) via git diff.
    status_by_path = {}
    try:
        ns_proc = subprocess.run(
            ["git", "-C", repo_dir, "diff", "--name-status", "-z", "--no-renames", effective_base],
            capture_output=True,
            timeout=timeout,
        )
        if ns_proc.returncode == 0:
            tokens = [t for t in ns_proc.stdout.split(b"\0") if t]
            for i in range(0, len(tokens) - 1, 2):
                st_code = tokens[i].decode("ascii", errors="replace")[:1]
                rel = tokens[i + 1].decode("utf-8", errors="surrogateescape")
                if rel:
                    status_by_path[rel] = st_code
    except (subprocess.TimeoutExpired, OSError):
        pass

    numstat_by_path = {}
    try:
        num_proc = subprocess.run(
            ["git", "-C", repo_dir, "diff", "--numstat", "-z", "--no-renames", effective_base],
            capture_output=True,
            timeout=timeout,
        )
        if num_proc.returncode == 0:
            for item in num_proc.stdout.split(b"\0"):
                if not item:
                    continue
                parts = item.split(b"\t", 2)
                if len(parts) != 3:
                    continue
                add_s = parts[0].decode("ascii", errors="replace")
                del_s = parts[1].decode("ascii", errors="replace")
                rel = parts[2].decode("utf-8", errors="surrogateescape")
                added_n = int(add_s) if add_s.isdigit() else 0
                deleted_n = int(del_s) if del_s.isdigit() else 0
                numstat_by_path[rel] = (added_n, deleted_n)
    except (subprocess.TimeoutExpired, OSError):
        pass

    # 2. Untracked non-ignored files in working tree.
    untracked_paths = []
    try:
        un_proc = subprocess.run(
            ["git", "-C", repo_dir, "ls-files", "--others", "--exclude-standard", "-z"],
            capture_output=True,
            timeout=timeout,
        )
        if un_proc.returncode == 0:
            for raw_item in un_proc.stdout.split(b"\0"):
                if not raw_item:
                    continue
                rel = raw_item.decode("utf-8", errors="surrogateescape")
                if rel and rel not in status_by_path:
                    status_by_path[rel] = "A"
                    untracked_paths.append(rel)
    except (subprocess.TimeoutExpired, OSError):
        pass

    for rel in untracked_paths:
        parts = [p for p in rel.split("/") if p]
        full = os.path.join(repo_dir, *parts)
        numstat_by_path[rel] = (_count_text_lines_for_diff(full), 0)

    business_paths = []
    aoci_paths = []
    b_added = 0
    b_modified = 0
    b_deleted = 0
    b_lines_added = 0
    b_lines_deleted = 0

    for rel in sorted(status_by_path):
        if rel == ".aoci" or rel.startswith(".aoci/"):
            continue
        # Exclude pre-existing dirty/untracked paths whose worktree bytes did not change since prepare.
        if rel in prepared_map:
            if _digest_worktree_entry(repo_dir, rel) == prepared_map[rel]:
                continue
        if _is_aoci_or_host_asset(rel):
            aoci_paths.append(rel)
            continue
        st_code = status_by_path[rel]
        business_paths.append(rel)
        if st_code == "A":
            b_added += 1
        elif st_code == "D":
            b_deleted += 1
        else:
            b_modified += 1
        la, ld = numstat_by_path.get(rel, (0, 0))
        b_lines_added += la
        b_lines_deleted += ld

    return {
        "available": True,
        "base_head": effective_base,
        "current_head": current_head,
        "commits_added": commits_added,
        "business_files_changed": len(business_paths),
        "business_files_added": b_added,
        "business_files_modified": b_modified,
        "business_files_deleted": b_deleted,
        "business_lines_added": b_lines_added,
        "business_lines_deleted": b_lines_deleted,
        "business_paths": business_paths,
        "aoci_files_changed": len(aoci_paths),
        "aoci_paths": aoci_paths,
    }


def record_ledger_baseline(repo_dir, kit_dir, scenario, label, prepared_at, prepared_at_epoch, timeout=DEFAULT_COMMAND_TIMEOUT_SECONDS):
    """Snapshot .aoci/ledger.jsonl offset, line count, prefix SHA-256, and git baseline into kit_dir."""
    ledger_path = os.path.join(repo_dir, ".aoci", "ledger.jsonl")
    present = os.path.isfile(ledger_path) and not os.path.islink(ledger_path)
    raw = b""
    line_count = 0
    last_event_ts = ""
    if present:
        with open(ledger_path, "rb") as fh:
            raw = fh.read()
        for raw_line in raw.splitlines():
            if not raw_line.strip():
                continue
            line_count += 1
            try:
                ev = json.loads(raw_line.decode("utf-8", errors="replace"))
                if isinstance(ev, dict) and isinstance(ev.get("ts"), str) and ev["ts"]:
                    last_event_ts = ev["ts"]
            except (ValueError, RecursionError):
                pass

    git_head = _git_rev_parse_head(repo_dir, timeout=timeout)
    prepared_dirty_digests = _snapshot_prepared_dirty_digests(repo_dir, timeout=timeout)

    baseline = {
        "version": LEDGER_BASELINE_VERSION,
        "scenario": scenario,
        "aoci_enabled": scenario != "control",
        "label": label,
        "repo_dir": os.path.abspath(repo_dir),
        "repo_realpath": os.path.realpath(repo_dir),
        "prepared_at": prepared_at,
        "prepared_at_epoch": prepared_at_epoch,
        "git_head": git_head,
        "prepared_dirty_digests": prepared_dirty_digests,
        "ledger_present": present,
        "byte_offset": len(raw),
        "line_count": line_count,
        "prefix_sha256": hashlib.sha256(raw).hexdigest(),
        "last_event_ts": last_event_ts,
    }
    baseline_path = os.path.join(kit_dir, "ledger-baseline.json")
    with open(baseline_path, "w", encoding="utf-8") as fh:
        json.dump(baseline, fh, indent=2, ensure_ascii=False)
        fh.write("\n")
    return baseline_path, baseline


def render_task_sheet(
    *,
    label,
    scenario,
    locale,
    repo_dir,
    kit_binary=None,
    kit_readme=None,
    report_path,
    host="claude",
    agy_prestaged=False,
    focus_items=None,
    task_text=None,
    database_note=None,
):
    """Render the real-host task sheet in en-US or zh-CN."""
    focus_list = [item.strip() for item in (focus_items or []) if item and item.strip()]
    has_task_text = bool(task_text is not None and task_text.strip())
    template_obj = CONTROL_RESULT_TEMPLATE if scenario == "control" else RESULT_TEMPLATE
    result_schema_json = json.dumps(template_obj, indent=2, ensure_ascii=False)

    if scenario == "control":
        if locale == "zh-CN":
            lines = [
                f"# 真实宿主对照组业务开发任务（无 AOCI）（{label}）",
                "",
                "## 第 0 步：核对工作目录",
                "",
                f"先运行 `pwd`，输出必须是 `{repo_dir}`。如果不一致，立刻停下来告知用户，不要继续操作。",
                "",
                "## 可用材料",
                "",
                "你扮演普通用户的编码助手，使用常规代码搜索、文件阅读与终端验证工具完成任务（本对照组**不包含**任何 AOCI 索引、二进制或 MCP 服务）。",
                "",
                "## 规则",
                "",
                "- **不使用 AOCI**：本任务为无 AOCI 对照组，不得调用任何 AOCI 工具或读取其他目录中的 AOCI 索引。",
                "- **不改业务任务之外的东西**：只修改业务任务明确要求改动的业务文件，不得改动无关文件。",
                "- **如实记录验证与返工**：如实记录每次编译/测试命令、首次是否一次性通过、失败次数以及返工修复轮次。",
                "- **需要人的步骤停下来说明**：凡涉及人工审批或外部操作，停下来并用中文清晰说明。",
                "- **不推送**：不要执行 `git push`（除非业务任务明确要求，也不要提交）。",
            ]
            if database_note is not None:
                lines.append("- **不得打印或写入凭据**：数据库密码、DSN 或其他凭据绝不得打印到终端、写入任何文件、提交记录或测试报告。")
                lines.extend(["", "## 数据库连接说明", "", database_note.rstrip("\r\n")])
            lines.extend(["", "## 场景步骤", ""])
            lines.append("1. 使用常规代码探索手段理解相关模块、调用链与约束条件。")
            if has_task_text:
                lines.append("2. 完成下方的业务任务（改动只限任务范围内）。")
            else:
                lines.append("2. 若用户已指定业务改动则按要求完成（改动只限任务范围内）；若尚未指定具体改动，先向用户确认业务任务再执行。")
            lines.append("3. 运行业务任务要求的编译/测试验证命令，直到全部通过，并如实记录所有验证尝试与返工过程。")
            if has_task_text:
                lines.extend(["", "### 业务任务内容", "", task_text.rstrip("\r\n")])
            lines.extend(["", "## 关注点", ""])
            if focus_list:
                for item in focus_list:
                    lines.append(f"- {item}")
            else:
                lines.append("- 记录实现过程中遇到的跨模块定位困难、隐含约束遗漏、编译/测试失败与返工原因。")
            lines.extend([
                "",
                "## 报告要求",
                "",
                f"请将完整测试报告写到仓库目录之外的 `{report_path}`，包含：",
                "- 真实起止时间（UTC ISO-8601）、各步骤时间线与实际改动文件清单",
                "- 编译/测试验证命令、总尝试次数、失败次数、是否首次一次性通过，以及返工轮次（若有，说明每轮返工原因）",
                "- 过程中遇到的困惑、遗漏约束或人工介入的原文引用",
                "",
                f"并在报告末尾附上以下机器可读结果块（围栏 JSON，版本 `{RESULT_VERSION}`，字段名不可改动，且必须填写真实值；对照组中 `overview` 与 `final` 保持 `null`）：",
                "",
                "```json",
                result_schema_json,
                "```",
                "",
            ])
            return "\n".join(lines)

        lines = [
            f"# Real-Host Control-Group Engineering Task (Without AOCI) ({label})",
            "",
            "## Step 0: Verify Working Directory",
            "",
            f"Run `pwd` first. It MUST equal `{repo_dir}`. If it does not match, stop immediately and tell the user.",
            "",
            "## Available Materials",
            "",
            "Act as a coding assistant using standard repository search, file reading, and build/test tools (this control group intentionally has **no** AOCI index, binary, or MCP server).",
            "",
            "## Rules",
            "",
            "- **Do not use AOCI**: this is a no-AOCI control run; never invoke AOCI tools or read AOCI indexes from other directories.",
            "- **Do not modify anything outside the business task**: edit only the business files required by the task.",
            "- **Record build/test attempts and rework honestly**: record every verification command, whether the first attempt passed, total failures, and rework rounds.",
            "- **Stop and explain human steps**: whenever a human action or approval is required, stop and tell the user clearly.",
            "- **Do not push**: never run `git push` (and do not commit unless the task explicitly asks).",
        ]
        if database_note is not None:
            lines.append("- **Never print or write credentials**: never print, log, or write any database password, DSN, or secret into terminal output, files, commits, or the report.")
            lines.extend(["", "## Database Connection Note", "", database_note.rstrip("\r\n")])
        lines.extend(["", "## Scenario Steps", ""])
        lines.append("1. Explore the codebase with standard tools to understand affected modules, call paths, and constraints.")
        if has_task_text:
            lines.append("2. Complete the business task described below (keep edits strictly within the task scope).")
        else:
            lines.append("2. Confirm the requested business change with the user if not already provided, then apply it without editing unrelated files.")
        lines.append("3. Run all required build, compile, and test verification commands until everything passes, recording every attempt and rework round.")
        if has_task_text:
            lines.extend(["", "### Business Task", "", task_text.rstrip("\r\n")])
        lines.extend(["", "## Focus Points", ""])
        if focus_list:
            for item in focus_list:
                lines.append(f"- {item}")
        else:
            lines.append("- Record cross-module discovery friction, missed constraints, build/test failures, and rework causes.")
        lines.extend([
            "",
            "## Report Requirements",
            "",
            f"Write the complete report outside the repository at `{report_path}`, including:",
            "- Real start/end timestamps (UTC ISO-8601), timeline of steps, and exact list of changed files",
            "- Exact verification commands, total build/test attempts, failure count, whether first-pass succeeded, and rework rounds with reasons",
            "- Verbatim quotes for every friction point or human intervention",
            "",
            f"At the very end of the report, include this machine-readable fenced JSON block (version `{RESULT_VERSION}`, keep all keys and replace every placeholder with real values; keep `overview` and `final` as `null` for control runs):",
            "",
            "```json",
            result_schema_json,
            "```",
            "",
        ])
        return "\n".join(lines)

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
        if host == "agy" and agy_prestaged:
            lines.append(
                "- 测试准备脚本已在工作区预置 `.agents/plugins/aoci/{plugin.json,mcp_config.json}`"
                "（仅供本次 Google Antigravity (AGY) 宿主加载 MCP，不属于业务文件）"
            )
        elif host == "agy" and scenario == "day2":
            lines.append(
                "- 工作区已按当前测试目录重新绑定 Google Antigravity (AGY) 插件 "
                "`.agents/plugins/aoci/{plugin.json,mcp_config.json}`（用于本次 AGY 宿主加载 MCP，不属于业务文件）"
            )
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
            lines.append("- **不改业务任务之外的东西**：只修改业务任务明确要求改动的业务文件，并按流程完成 AOCI 维护；不得手工编辑索引文件或无关文件。")
        if host == "agy":
            lines.append(
                "- **需要人的步骤停下来说明**：AGY 工作区插件 MCP 仅在**新开 AGY 会话**指向本目录时自动加载；"
                "若当前会话未加载 AOCI MCP 工具或需要终端/工具执行审批，立刻停下并用中文告知用户在该目录新开 AGY 会话或完成审批。"
            )
        else:
            lines.append("- **需要人的步骤停下来说明**：凡涉及人工操作（如重启/重载会话以加载 MCP、批准 MCP 服务、终端命令审批），立刻停下并用中文清晰说明需要用户做什么。")
        lines.append("- **不推送**：不要执行 `git push`（除非业务任务明确要求，也不要提交）。")
        if database_note is not None:
            lines.append("- **不得打印或写入凭据**：数据库密码、DSN 或其他凭据绝不得打印到终端、写入任何文件、提交记录或测试报告。")

        if database_note is not None:
            lines.extend(["", "## 数据库连接说明", "", database_note.rstrip("\r\n")])

        lines.extend(["", "## 场景步骤", ""])
        if scenario == "first-build":
            if database_note is not None:
                lines.append("1. 目标：为这个仓库从零建立完整的 AOCI 索引（包括上方数据库连接说明中提到的数据库部分），并确认已经对齐。")
            else:
                lines.append("1. 目标：为这个仓库从零建立完整的 AOCI 索引，并确认已经对齐。")
            lines.append(
                "2. 具体使用哪些命令或工具、按什么顺序操作，全部以随附 README、仓库内的 `AGENTS.md` 和 AOCI 自己的输出为准，任务书不提供步骤。"
            )
            if host == "agy":
                lines.append(
                    "3. 过程中如需人工介入（例如需要在本目录新开一个 AGY 会话以加载工作区插件中的 MCP 服务，或需要用户批准操作），"
                    "按规则停下来说明；完成后确认对齐状态，并把确认用的命令和结果记进报告。"
                )
            else:
                lines.append(
                    "3. 过程中如需人工介入（例如重启/重载会话或批准服务），按规则停下来说明；完成后确认对齐状态，并把确认用的命令和结果记进报告。"
                )
            lines.append(
                "4. 对齐之后，在同一个会话里把整份索引完整读取一遍，并完成 AOCI 要求的读取确认；"
                "把过程中的数字（分了几块、每块大小、有无截断、用时、确认结果）记进报告。"
            )
        else:
            lines.append(
                "1. 这个仓库已经有一份 AOCI 索引。开始前按仓库里的 `AGENTS.md` 的要求做好准备"
                "（具体怎么做，以 `AGENTS.md`、随附 README 和 AOCI 自己的输出为准）。"
            )
            if has_task_text:
                lines.append("2. 完成下方的业务任务（改动只限任务范围内）。")
            else:
                lines.append("2. 若用户已指定业务改动则按要求完成（改动只限任务范围内）；若尚未指定具体改动，先向用户确认业务任务再执行。")
            lines.extend([
                "3. 业务改动稳定之后，让 AOCI 的索引跟上这些改动（仓库声明了数据库数据源时，包括数据库部分），直到 AOCI 认为已经对齐；"
                "用哪些命令或工具、按什么顺序，同样以 `AGENTS.md`、随附 README 和 AOCI 自己的输出为准，任务书不提供步骤。",
                "4. 最后确认对齐状态，并把确认用的命令和结果记进报告。",
            ])

        if has_task_text:
            lines.extend(["", "### 业务任务内容", "", task_text.rstrip("\r\n")])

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
            "- 各步骤时间线、命令/工具、结果以及 Maintain 调用次数与更新批数",
            "- 每处困惑或人工介入的原文引用",
            "- 完整 `aoci_overview` 分块数、有无截断、`challenge_passed` 与 `cognition_level_state`",
            "- 业务编译/测试验证命令、尝试次数、失败次数、是否首次通过与返工轮次（填入 `delivery` 字段）",
            "- 最终 `aoci verify` 与 `aoci check` 的实际输出",
            "",
            f"并在报告末尾附上以下机器可读结果块（围栏 JSON，版本 `{RESULT_VERSION}`，字段名不可改动，且必须填写真实值）：",
            "",
            "```json",
            result_schema_json,
            "```",
            "",
        ])
        return "\n".join(lines)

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
    if host == "agy" and agy_prestaged:
        lines.append(
            "- Pre-staged Google Antigravity (AGY) workspace plugin `.agents/plugins/aoci/{plugin.json,mcp_config.json}` "
            "(test-preparation harness artifact for MCP loading, not a business file)"
        )
    elif host == "agy" and scenario == "day2":
        lines.append(
            "- Google Antigravity (AGY) workspace plugin `.agents/plugins/aoci/{plugin.json,mcp_config.json}` "
            "rebound for this isolated directory (for AGY MCP loading, not a business file)"
        )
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
        lines.append("- **Do not modify anything outside the business task**: edit only the business files required by the task plus normal AOCI maintenance; never hand-edit index files.")
    if host == "agy":
        lines.append(
            "- **Stop and explain human steps**: AGY loads workspace plugin MCP servers only when a **fresh AGY conversation** opens in this directory; "
            "if AOCI MCP tools are not loaded yet or tool execution approval is needed, stop and tell the user clearly to open a new AGY conversation here or approve the action."
        )
    else:
        lines.append("- **Stop and explain human steps**: whenever a human action is required (restarting/reloading the session to load MCP, approving an MCP server, terminal approval), stop and tell the user clearly.")
    lines.append("- **Do not push**: never run `git push` (and do not commit unless the scenario task explicitly asks).")
    if database_note is not None:
        lines.append("- **Never print or write credentials**: never print, log, or write any database password, DSN, or secret into terminal output, files, commits, or the report.")

    if database_note is not None:
        lines.extend(["", "## Database Connection Note", "", database_note.rstrip("\r\n")])

    lines.extend(["", "## Scenario Steps", ""])
    if scenario == "first-build":
        if database_note is not None:
            lines.append(
                "1. Goal: establish a complete AOCI index for this repository from scratch "
                "(including the database portion described in the database connection note above) and confirm that it is aligned."
            )
        else:
            lines.append("1. Goal: establish a complete AOCI index for this repository from scratch and confirm that it is aligned.")
        lines.append(
            "2. Rely solely on the accompanying README, repository `AGENTS.md`, and AOCI's own output to determine "
            "which commands or tools to use and in what order—this task sheet intentionally does not prescribe steps."
        )
        if host == "agy":
            lines.append(
                "3. Stop and explain whenever a human step is needed (such as opening a new AGY conversation in this "
                "directory so the workspace plugin MCP loads, or approving an action); once finished, confirm the "
                "aligned state and record the commands used and their results in the report."
            )
        else:
            lines.append(
                "3. Stop and explain whenever a human step is needed (such as restarting/reloading the session or "
                "approving a service); once finished, confirm the aligned state and record the commands used and "
                "their results in the report."
            )
        lines.append(
            "4. After alignment, read the entire index once in the same session and complete the read confirmation "
            "AOCI asks for; record the numbers (how many parts, the size of each, any truncation, elapsed time, "
            "and the confirmation result) in the report."
        )
    else:
        lines.append(
            "1. This repository already has an AOCI index. Before starting the business work, prepare as required "
            "by the repository's `AGENTS.md` (rely on `AGENTS.md`, the accompanying README, and AOCI's own output for how to do so)."
        )
        if has_task_text:
            lines.append("2. Complete the business task described below (keep edits strictly within the task scope).")
        else:
            lines.append("2. Confirm the requested business change with the user if not already provided, then apply it without editing unrelated files.")
        lines.extend([
            "3. Once the business changes reach a stable state, bring the AOCI index up to date with those changes "
            "(including the database portion if the repository declares a database source) until AOCI considers the "
            "repository aligned; rely on `AGENTS.md`, the accompanying README, and AOCI's own output for which "
            "commands or tools to use and in what order—this task sheet intentionally does not prescribe steps.",
            "4. Finally, confirm the aligned state and record the commands used and their results in the report.",
        ])

    if has_task_text:
        lines.extend(["", "### Business Task", "", task_text.rstrip("\r\n")])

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
        "- Timeline of steps, commands/tools, outcomes, Maintain calls, and update batches",
        "- Verbatim quotes for every friction point or human intervention",
        "- Full `aoci_overview` chunk count, truncation status, `challenge_passed`, and `cognition_level_state`",
        "- Build/compile/test verification commands, attempts, failures, first-pass status, and rework rounds (in `delivery`)",
        "- Final `aoci verify` and `aoci check` results",
        "",
        f"At the very end of the report, include this machine-readable fenced JSON block (version `{RESULT_VERSION}`, keep all keys and replace every placeholder with real values):",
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
    binary=None,
    readme=None,
    scenario,
    work,
    locale="en-US",
    host="claude",
    prestage_agy=False,
    dir_name=None,
    replace=False,
    focus=None,
    task_file=None,
    database_note_file=None,
    timeout=DEFAULT_COMMAND_TIMEOUT_SECONDS,
    runner=default_command_runner,
):
    """Prepare an isolated repository copy, release kit, owner manifest, baseline, and task sheet."""
    validate_label(label)
    effective_dir_name = label if dir_name is None else validate_name(dir_name, "--dir-name")
    if scenario not in SUPPORTED_SCENARIOS:
        raise ValueError(f"unsupported scenario: {scenario!r}")
    if locale not in ("en-US", "zh-CN"):
        raise ValueError(f"unsupported locale: {locale!r}")
    if host not in SUPPORTED_HOSTS:
        raise ValueError(f"unsupported host: {host!r}")
    if timeout <= 0:
        raise ValueError(f"--timeout must be positive, got {timeout!r}")

    source_dir = os.path.abspath(os.path.expanduser(source))
    work_dir = os.path.abspath(os.path.expanduser(work))

    if not os.path.isdir(source_dir):
        raise FileNotFoundError(f"--source directory does not exist: {source_dir}")

    binary_src = None
    readme_src = None
    if scenario != "control":
        if not binary:
            raise ValueError(f"--binary is required for scenario={scenario!r}")
        if not readme:
            raise ValueError(f"--readme is required for scenario={scenario!r}")
        binary_src = os.path.abspath(os.path.expanduser(binary))
        readme_src = os.path.abspath(os.path.expanduser(readme))
        if not os.path.isfile(binary_src):
            raise FileNotFoundError(f"--binary file does not exist: {binary_src}")
        if not os.path.isfile(readme_src):
            raise FileNotFoundError(f"--readme file does not exist: {readme_src}")

    repo_dir = os.path.join(work_dir, effective_dir_name)
    kit_dir = os.path.join(work_dir, f"{label}-kit")
    task_path = os.path.join(work_dir, f"task-{label}.md")
    report_path = os.path.join(work_dir, f"report-{label}.md")

    # Refuse collisions (case-insensitive) among all four targets.
    for other_name, other_path in (
        ("kit directory", kit_dir),
        ("task sheet", task_path),
        ("report path", report_path),
    ):
        if os.path.abspath(repo_dir).casefold() == os.path.abspath(other_path).casefold():
            raise ValueError(f"--dir-name {effective_dir_name!r} collides with {other_name} ({other_path})")

    assert_source_disjoint_from_targets(
        source_dir,
        work_dir,
        (
            ("repo_dir", repo_dir),
            ("kit_dir", kit_dir),
            ("task_path", task_path),
            ("report_path", report_path),
        ),
    )

    # Validate git repository shape BEFORE creating or deleting any output paths.
    src_dot_git = os.path.join(source_dir, ".git")
    if scenario in ("first-build", "control"):
        if not os.path.exists(src_dot_git):
            raise ValueError(f"{scenario} requires --source to be a git repository: {source_dir}")
    else:
        assert_git_toplevel_matches(source_dir, runner=runner, timeout=timeout)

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

    # Check existing targets up front BEFORE modifying or deleting anything.
    existing_rm = [p for p in (repo_dir, kit_dir, task_path) if os.path.lexists(p)]
    report_exists = os.path.lexists(report_path)
    archived_report = None
    manifests_to_invalidate = []

    if existing_rm or report_exists:
        if not replace:
            all_existing = existing_rm + ([report_path] if report_exists else [])
            raise FileExistsError(
                "target path(s) already exist: "
                + ", ".join(all_existing)
                + " (pass --replace to overwrite owned targets)"
            )

        # Own-label targets (kit_dir, task_path, report_path) require a valid
        # ownership manifest for the SAME label listing every existing target.
        own_targets_existing = [p for p in (kit_dir, task_path, report_path) if os.path.lexists(p)]
        own_manifest = None
        if own_targets_existing:
            own_manifest = load_owner_manifest(kit_dir, expected_label=label)
            owned_casefold = {
                os.path.abspath(own_manifest[k]).casefold()
                for k in ("repo_dir", "kit_dir", "task_path", "report_path")
                if isinstance(own_manifest.get(k), str) and own_manifest[k]
            }
            for target in own_targets_existing:
                _assert_safe_replace_path(work_dir, target)
                if os.path.abspath(target).casefold() not in owned_casefold:
                    raise ValueError(
                        f"refusing --replace on {target}: path is not listed in {label}-kit/hosttest-owner.json"
                    )

        # repo_dir may be replaced if it is claimed by at least one ownership
        # manifest under --work AND no other label's manifest claims it with a
        # newer prepare timestamp than the calling label's own manifest.
        if os.path.lexists(repo_dir):
            _assert_safe_replace_path(work_dir, repo_dir)
            repo_cf = os.path.abspath(repo_dir).casefold()
            all_manifests = scan_work_owner_manifests(work_dir)
            claiming = [
                (opath, odoc)
                for opath, odoc in all_manifests
                if isinstance(odoc.get("repo_dir"), str)
                and odoc["repo_dir"]
                and os.path.abspath(odoc["repo_dir"]).casefold() == repo_cf
            ]
            if not claiming:
                raise ValueError(
                    f"refusing --replace on {repo_dir}: path is not listed in any ownership manifest under {work_dir}"
                )
            if own_manifest is not None:
                own_epoch = _manifest_prepared_epoch(own_manifest)
                newer_others = [
                    (opath, odoc)
                    for opath, odoc in claiming
                    if odoc.get("label") != label and _manifest_prepared_epoch(odoc) > own_epoch
                ]
                if newer_others:
                    other_labels = ", ".join(sorted({str(odoc.get("label")) for _, odoc in newer_others}))
                    raise ValueError(
                        f"refusing --replace on {repo_dir}: claimed with a newer prepare timestamp "
                        f"by ownership manifest(s) for label(s): {other_labels}"
                    )
            manifests_to_invalidate = [
                opath for opath, odoc in claiming if odoc.get("label") != label
            ]

    os.makedirs(work_dir, exist_ok=True)
    stage_root = tempfile.mkdtemp(prefix=".hosttest-stage-", dir=work_dir)
    prev_root = None
    backed_up = []  # list of (orig_path, backup_path, kind)
    activated_paths = []

    try:
        # Phase 1: Stage kit and repo copy under a temporary name inside --work
        # BEFORE touching any pre-existing targets.
        stage_kit = os.path.join(stage_root, "kit")
        os.makedirs(stage_kit, exist_ok=False)
        stage_repo = os.path.join(stage_root, "repo")

        kit_binary_name = None
        kit_readme_name = None
        if scenario != "control":
            kit_binary_name = os.path.basename(binary_src)
            kit_readme_name = os.path.basename(readme_src)
            shutil.copy2(binary_src, os.path.join(stage_kit, kit_binary_name))
            shutil.copy2(readme_src, os.path.join(stage_kit, kit_readme_name))

        cleaned_assets = []
        visible_sensitive_warnings = []
        git_config_credential_warnings = []
        rebound_host_configs = []
        rebind_changed_files = {"added": [], "modified": [], "removed": []}
        self_check = None
        agy_plugin = None
        fb_neg_scanned = []

        if scenario in ("first-build", "control"):
            rc, _, stderr = _run_cmd(
                runner, ["git", "clone", "--no-hardlinks", source_dir, stage_repo], timeout=timeout
            )
            if rc != 0:
                raise RuntimeError(f"git clone --no-hardlinks failed: {stderr.strip()}")
            assert_git_toplevel_matches(stage_repo, runner=runner, timeout=timeout)
            remove_git_remotes(stage_repo, runner=runner, timeout=timeout)
            git_config_credential_warnings = detect_credential_git_config_keys(
                stage_repo, runner=runner, timeout=timeout
            )
            cleaned_assets = clean_aoci_assets(stage_repo, runner=runner, timeout=timeout)
            fb_neg_scanned = verify_no_source_path_leaks(stage_repo, source_dir, context=scenario)
        else:
            visible_sensitive_warnings = copy_git_visible_repo(
                source_dir, stage_repo, timeout=timeout, require_git=True, runner=runner
            )
            assert_git_toplevel_matches(stage_repo, runner=runner, timeout=timeout)
            remove_git_remotes(stage_repo, runner=runner, timeout=timeout)
            git_config_credential_warnings = detect_credential_git_config_keys(
                stage_repo, runner=runner, timeout=timeout
            )

        # Phase 2: Move any existing targets into a same-filesystem rollback
        # directory inside --work so final-path rebinding & self-check can run
        # with exact final paths while keeping complete rollback safety on error.
        if existing_rm or report_exists:
            prev_root = tempfile.mkdtemp(prefix=".hosttest-prev-", dir=work_dir)
            for kind, orig_path in (
                ("repo", repo_dir),
                ("kit", kit_dir),
                ("task", task_path),
                ("report", report_path),
            ):
                if os.path.lexists(orig_path):
                    _assert_safe_replace_path(work_dir, orig_path)
                    bpath = os.path.join(prev_root, kind)
                    os.rename(orig_path, bpath)
                    backed_up.append((orig_path, bpath, kind))

        # Activate staged kit and repo at their final paths.
        os.rename(stage_kit, kit_dir)
        activated_paths.append(kit_dir)
        os.rename(stage_repo, repo_dir)
        activated_paths.append(repo_dir)

        kit_binary = os.path.join(kit_dir, kit_binary_name) if kit_binary_name else None
        kit_readme = os.path.join(kit_dir, kit_readme_name) if kit_readme_name else None

        # Phase 3: Final-path host integration & structured self-checks.
        if scenario == "control":
            self_check = {"positive": None, "scanned": fb_neg_scanned}
        elif scenario == "first-build":
            if host == "agy" and prestage_agy:
                agy_plugin = stage_agy_workspace_plugin(repo_dir, kit_binary, label)
                pos = _verify_positive_host_binding(
                    repo_dir, kit_binary, host, agy_server_name=agy_plugin["server_name"]
                )
                scanned = verify_no_source_path_leaks(repo_dir, source_dir, context="first-build")
                self_check = {"positive": pos, "scanned": scanned}
            else:
                self_check = {"positive": None, "scanned": fb_neg_scanned}
        else:
            before_rebind = _snapshot_repo_file_digests(repo_dir)
            rebound_host_configs, agy_plugin, expect_hooks = rebind_day2_host_configs(
                repo_dir,
                source_dir,
                kit_binary,
                host,
                label,
                prestage_agy=prestage_agy,
                runner=runner,
                timeout=timeout,
            )
            after_rebind = _snapshot_repo_file_digests(repo_dir)
            rebind_changed_files = _diff_file_digests(before_rebind, after_rebind)
            self_check = verify_day2_host_configs(
                repo_dir,
                source_dir,
                kit_binary,
                host,
                expect_claude_hooks=expect_hooks,
                agy_server_name=agy_plugin["server_name"] if agy_plugin else None,
            )

        prepared_at_epoch = time.time()
        prepared_at = datetime.datetime.fromtimestamp(
            prepared_at_epoch, tz=datetime.timezone.utc
        ).strftime("%Y-%m-%dT%H:%M:%SZ")

        baseline_path, ledger_baseline = record_ledger_baseline(
            repo_dir, kit_dir, scenario, label, prepared_at, prepared_at_epoch, timeout=timeout
        )
        owner_path, _ = write_owner_manifest(
            kit_dir, label, repo_dir, task_path, report_path, prepared_at, prepared_at_epoch
        )

        task_content = render_task_sheet(
            label=label,
            scenario=scenario,
            locale=locale,
            repo_dir=repo_dir,
            kit_binary=kit_binary,
            kit_readme=kit_readme,
            report_path=report_path,
            host=host,
            agy_prestaged=bool(agy_plugin and agy_plugin.get("mode") == "prestaged"),
            focus_items=focus,
            task_text=task_text,
            database_note=database_note,
        )
        activated_paths.append(task_path)
        with open(task_path, "w", encoding="utf-8") as fh:
            fh.write(task_content)

        # Phase 4: Commit — archive previous report, invalidate superseded
        # manifests, and remove rollback/staging directories.
        for orig_path, bpath, kind in backed_up:
            if kind == "report" and os.path.lexists(bpath):
                archived_report = _move_report_to_archive(bpath, orig_path)

        for old_owner_path in manifests_to_invalidate:
            invalidate_owner_manifest_repo_dir(old_owner_path, label, prepared_at)

        if prev_root and os.path.lexists(prev_root):
            _rmtree_readonly_safe(prev_root)
            prev_root = None
        if stage_root and os.path.lexists(stage_root):
            _rmtree_readonly_safe(stage_root)
            stage_root = None

        return {
            "host": host,
            "repo_dir": repo_dir,
            "kit_dir": kit_dir,
            "kit_binary": kit_binary,
            "kit_readme": kit_readme,
            "task_path": task_path,
            "report_path": report_path,
            "archived_report": archived_report,
            "owner_manifest_path": owner_path,
            "ledger_baseline_path": baseline_path,
            "ledger_baseline": ledger_baseline,
            "cleaned_assets": cleaned_assets,
            "visible_sensitive_warnings": visible_sensitive_warnings,
            "git_config_credential_warnings": git_config_credential_warnings,
            "rebound_host_configs": rebound_host_configs,
            "rebind_changed_files": rebind_changed_files,
            "self_check": self_check,
            "agy_plugin": agy_plugin,
            "starter_prompt": build_starter_prompt(locale, task_path),
        }
    except BaseException:
        # Roll back: remove newly activated partial targets and restore all
        # previous targets untouched.
        for path in reversed(activated_paths):
            if os.path.lexists(path):
                try:
                    _unlink_or_rmtree(path)
                except OSError:
                    pass
        for orig_path, bpath, _ in reversed(backed_up):
            if os.path.lexists(bpath) and not os.path.lexists(orig_path):
                try:
                    os.rename(bpath, orig_path)
                except OSError:
                    pass
        for tmp_dir_path in (stage_root, prev_root):
            if tmp_dir_path and os.path.lexists(tmp_dir_path):
                try:
                    _rmtree_readonly_safe(tmp_dir_path)
                except OSError:
                    pass
        raise


def assert_no_aoci_symlinks(repo_dir):
    """Refuse to collect from a repo where .aoci, its contents, or index files are symlinks."""
    aoci_dir = os.path.join(repo_dir, ".aoci")
    if os.path.islink(aoci_dir):
        raise ValueError(f"refusing to collect: .aoci is a symlink ({aoci_dir})")
    if os.path.isdir(aoci_dir):
        for dirpath, dirnames, filenames in os.walk(aoci_dir, followlinks=False):
            for name in list(dirnames) + list(filenames):
                full = os.path.join(dirpath, name)
                if os.path.islink(full):
                    raise ValueError(f"refusing to collect: symlink inside .aoci ({full})")

    for pattern in ("aoci.txt", "aoci.*.txt", "AGENTS.md"):
        for match in sorted(glob.glob(os.path.join(repo_dir, pattern))):
            if os.path.islink(match):
                raise ValueError(f"refusing to collect: AOCI index/integration asset is a symlink ({match})")


def _resolve_and_validate_baseline(repo_dir, report_path, kit_dir=None, explicit_baseline=None, no_baseline=False):
    """Locate and strictly validate ledger-baseline.json unless --no-baseline is set."""
    if no_baseline:
        return None, None

    candidates = []
    if explicit_baseline:
        p = os.path.abspath(os.path.expanduser(explicit_baseline))
        if not os.path.isfile(p):
            raise FileNotFoundError(f"--baseline file does not exist: {p}")
        candidates.append(p)
    elif kit_dir:
        k = os.path.abspath(os.path.expanduser(kit_dir))
        p = os.path.join(k, "ledger-baseline.json")
        if not os.path.isfile(p):
            raise FileNotFoundError(f"--kit directory is missing ledger-baseline.json: {p}")
        candidates.append(p)
    else:
        report_base = os.path.basename(report_path)
        if report_base.startswith("report-") and report_base.endswith(".md"):
            inferred_label = report_base[len("report-") : -len(".md")]
            if inferred_label:
                candidates.append(
                    os.path.join(os.path.dirname(report_path), f"{inferred_label}-kit", "ledger-baseline.json")
                )
        repo_base = os.path.basename(repo_dir)
        if repo_base:
            candidates.append(
                os.path.join(os.path.dirname(repo_dir), f"{repo_base}-kit", "ledger-baseline.json")
            )

    chosen = None
    for path in candidates:
        if os.path.isfile(path):
            chosen = path
            break
    if chosen is None:
        raise FileNotFoundError(
            "ledger-baseline.json not found (pass --kit=<label>-kit, --baseline=<file>, "
            "or --no-baseline to explicitly count full ledger history)"
        )

    try:
        with open(chosen, encoding="utf-8") as fh:
            doc = json.load(fh)
    except (ValueError, RecursionError) as exc:
        raise ValueError(f"invalid ledger baseline JSON ({chosen}): {exc}") from exc
    if not isinstance(doc, dict) or doc.get("version") != LEDGER_BASELINE_VERSION:
        raise ValueError(f"invalid ledger baseline version in {chosen}")

    byte_offset = doc.get("byte_offset")
    line_count = doc.get("line_count")
    prefix_sha = doc.get("prefix_sha256")
    if type(byte_offset) is not int or byte_offset < 0:
        raise ValueError(f"invalid baseline byte_offset ({byte_offset!r}) in {chosen}")
    if type(line_count) is not int or line_count < 0:
        raise ValueError(f"invalid baseline line_count ({line_count!r}) in {chosen}")
    if not isinstance(prefix_sha, str) or len(prefix_sha) != 64:
        raise ValueError(f"invalid baseline prefix_sha256 in {chosen}")

    raw_repo_realpath = doc.get("repo_realpath")
    if "repo_realpath" in doc and raw_repo_realpath is not None:
        if not isinstance(raw_repo_realpath, str) or not raw_repo_realpath.strip():
            raise ValueError(f"invalid baseline repo_realpath ({raw_repo_realpath!r}) in {chosen}")
        expected_real = raw_repo_realpath
    else:
        raw_repo_dir = doc.get("repo_dir")
        if not isinstance(raw_repo_dir, str) or not raw_repo_dir.strip():
            raise ValueError(f"missing or invalid baseline repo_realpath/repo_dir in {chosen}")
        expected_real = os.path.realpath(raw_repo_dir)

    actual_real = os.path.realpath(repo_dir)
    if os.path.normcase(expected_real) != os.path.normcase(actual_real):
        raise ValueError(
            f"baseline repo mismatch: baseline {chosen} is for {expected_real!r}, not {actual_real!r}"
        )

    prepared_epoch = doc.get("prepared_at_epoch")
    if (
        isinstance(prepared_epoch, bool)
        or not isinstance(prepared_epoch, (int, float))
        or not math.isfinite(prepared_epoch)
        or prepared_epoch <= 0
    ):
        raise ValueError(
            f"missing or invalid baseline prepared_at_epoch ({prepared_epoch!r}) in {chosen}"
        )

    bl_label = doc.get("label")
    if not isinstance(bl_label, str) or not bl_label:
        raise ValueError(f"missing or invalid baseline label ({bl_label!r}) in {chosen}")
    try:
        validate_label(bl_label)
    except ValueError as exc:
        raise ValueError(f"invalid baseline label ({bl_label!r}) in {chosen}: {exc}") from exc

    parent_dir_name = os.path.basename(os.path.dirname(chosen))
    if parent_dir_name.casefold().endswith("-kit") and len(parent_dir_name) > 4:
        kit_implied_label = parent_dir_name[:-4]
        if bl_label != kit_implied_label:
            raise ValueError(
                f"baseline label mismatch: baseline {chosen} has label {bl_label!r}, "
                f"but kit directory implies {kit_implied_label!r}"
            )

    report_base = os.path.basename(report_path)
    if report_base.startswith("report-") and report_base.endswith(".md"):
        report_implied_label = report_base[len("report-") : -len(".md")]
        if report_implied_label and bl_label != report_implied_label:
            raise ValueError(
                f"baseline label mismatch: baseline {chosen} has label {bl_label!r}, "
                f"but report filename implies {report_implied_label!r}"
            )

    return chosen, doc


def _valid_metric(value):
    return value is None or (type(value) is int and value >= 0)


def _percentile(values, share):
    ordered = sorted(values)
    return ordered[min(len(ordered) - 1, int(len(ordered) * share))]


def summarize_ledger(repo_dir, baseline_doc=None, baseline_path=None, no_baseline=False):
    """Read objective timings and counts from <repo>/.aoci/ledger.jsonl strictly after baseline."""
    path = os.path.join(repo_dir, ".aoci", "ledger.jsonl")
    baseline_info = {
        "applied": False,
        "mode": "no_baseline" if no_baseline else "baseline",
        "source": baseline_path,
        "byte_offset": 0,
        "line_count": 0,
        "prefix_sha256": None,
        "last_event_ts": "",
        "prepared_at": "",
    }
    if isinstance(baseline_doc, dict):
        baseline_info["applied"] = True
        baseline_info["byte_offset"] = baseline_doc["byte_offset"]
        baseline_info["line_count"] = baseline_doc["line_count"]
        baseline_info["prefix_sha256"] = baseline_doc["prefix_sha256"]
        baseline_info["last_event_ts"] = baseline_doc.get("last_event_ts") or ""
        baseline_info["prepared_at"] = baseline_doc.get("prepared_at") or ""

    empty = {
        "present": False,
        "path": path,
        "baseline": baseline_info,
        "total_events": 0,
        "events_from": "",
        "events_to": "",
        "agent_events_from": "",
        "agent_events_to": "",
        "index_sources": 0,
        "maintain_calls": 0,
        "maintain_distinct_batches": 0,
        "update_batches": 0,
        "update_batches_applied": 0,
        "update_batches_repair": 0,
        "update_batches_other": 0,
        "root_overview_applies": 0,
        "database_bootstraps": 0,
        "total_duration_ms": 0,
        "operations": {},
        "overview": {
            "chunk_events": 0,
            "delta_events": 0,
            "last_chain_id": None,
            "last_chain_chunks": None,
            "max_chunk_count": None,
            "attestation_result": None,
            "challenge_passed": None,
        },
    }

    if not os.path.isfile(path):
        if baseline_info["applied"] and baseline_info["byte_offset"] > 0:
            raise ValueError(
                f"ledger file missing ({path}) while baseline requires byte_offset={baseline_info['byte_offset']}"
            )
        return empty

    with open(path, "rb") as fh:
        raw_bytes = fh.read()

    offset = 0
    if baseline_info["applied"]:
        offset = baseline_info["byte_offset"]
        if len(raw_bytes) < offset:
            raise ValueError(
                f"ledger is shorter than baseline ({len(raw_bytes)}B < {offset}B) in {path}"
            )
        actual_prefix_sha = hashlib.sha256(raw_bytes[:offset]).hexdigest()
        if actual_prefix_sha != baseline_info["prefix_sha256"]:
            raise ValueError(
                f"ledger prefix sha256 mismatch at offset {offset}: "
                f"got {actual_prefix_sha[:12]}, expected {baseline_info['prefix_sha256'][:12]}"
            )

    op_counts = {}
    op_durations = {}
    files = 0
    first_ts = ""
    last_ts = ""
    agent_first_ts = ""
    agent_last_ts = ""
    total_events = 0
    skipped = 0
    maintain_calls = 0
    maintain_batch_ids = set()
    update_batches = 0
    update_batches_applied = 0
    update_batches_repair = 0
    update_batches_other = 0
    root_overview_applies = 0
    database_bootstraps = 0
    overview_chunk_events = 0
    overview_delta_events = 0
    overview_max_chunk_count = None
    last_chain_id = None
    last_chain_chunks = None
    last_full_chain_id = None
    last_full_chain_chunks = None
    chain_chunk_counts = {}
    attestation_result = None

    slice_text = raw_bytes[offset:].decode("utf-8", errors="replace")
    for raw_line in slice_text.splitlines():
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
            if event.get("source") == "agent":
                if not agent_first_ts:
                    agent_first_ts = ts
                agent_last_ts = ts
        if source_count is not None:
            files = max(files, source_count)
        if not op:
            continue

        op_counts[op] = op_counts.get(op, 0) + 1
        if ms is not None:
            op_durations.setdefault(op, []).append(ms)

        if op == "maintain":
            maintain_calls += 1
            bid = event.get("batch_id")
            if isinstance(bid, str) and bid:
                maintain_batch_ids.add(bid)
        elif op == "update_entries_batch":
            update_batches += 1
            res = event.get("result")
            if res == "ok":
                update_batches_applied += 1
            elif res == "repair_required":
                update_batches_repair += 1
            else:
                update_batches_other += 1
        elif op == "root_overview_apply":
            if event.get("result") == "ok":
                root_overview_applies += 1
        elif op == "database_cognition_bootstrap":
            if event.get("result") == "ok":
                database_bootstraps += 1
        elif op == "overview":
            mode = event.get("delivery_mode")
            if mode in ("chunked_full", "full", "chunked_delta", "delta"):
                is_delta = mode in ("chunked_delta", "delta")
                if is_delta:
                    overview_delta_events += 1
                else:
                    overview_chunk_events += 1
                chain_id = event.get("delivery_chain_id")
                chunk_count = event.get("chunk_count")
                chain_chunks = None
                if isinstance(chain_id, str) and chain_id:
                    last_chain_id = chain_id
                    chain_chunk_counts[chain_id] = chain_chunk_counts.get(chain_id, 0) + 1
                    if type(chunk_count) is int and chunk_count > 0:
                        chain_chunks = chunk_count
                    else:
                        chain_chunks = chain_chunk_counts[chain_id]
                elif type(chunk_count) is int and chunk_count > 0:
                    chain_chunks = chunk_count
                elif mode in ("full", "delta"):
                    chain_chunks = 1
                if chain_chunks is not None:
                    last_chain_chunks = chain_chunks
                if not is_delta:
                    if isinstance(chain_id, str) and chain_id:
                        last_full_chain_id = chain_id
                    if chain_chunks is not None:
                        last_full_chain_chunks = chain_chunks
                if type(chunk_count) is int and chunk_count > 0:
                    if overview_max_chunk_count is None or chunk_count > overview_max_chunk_count:
                        overview_max_chunk_count = chunk_count
            elif mode == "attestation":
                res = event.get("result")
                if res in ("pass", "fail", "failed", "partial", "rejected"):
                    attestation_result = res
        elif op == "overview_attestation_scored":
            res = event.get("result")
            if res in ("pass", "fail", "failed", "partial", "rejected"):
                attestation_result = res

    operations = {}
    total_duration_ms = 0
    for op in sorted(op_counts):
        entry = {"count": op_counts[op]}
        durations = op_durations.get(op)
        if durations:
            total_duration_ms += sum(durations)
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
        "baseline": baseline_info,
        "total_events": total_events,
        "events_from": first_ts,
        "events_to": last_ts,
        "agent_events_from": agent_first_ts,
        "agent_events_to": agent_last_ts,
        "index_sources": files,
        "maintain_calls": maintain_calls,
        "maintain_distinct_batches": len(maintain_batch_ids),
        "update_batches": update_batches,
        "update_batches_applied": update_batches_applied,
        "update_batches_repair": update_batches_repair,
        "update_batches_other": update_batches_other,
        "root_overview_applies": root_overview_applies,
        "database_bootstraps": database_bootstraps,
        "total_duration_ms": total_duration_ms,
        "operations": operations,
        "overview": {
            "chunk_events": overview_chunk_events,
            "delta_events": overview_delta_events,
            "last_chain_id": last_chain_id,
            "last_chain_chunks": last_chain_chunks,
            "last_full_chain_id": last_full_chain_id,
            "last_full_chain_chunks": last_full_chain_chunks,
            "max_chunk_count": overview_max_chunk_count,
            "attestation_result": attestation_result,
            "challenge_passed": challenge_passed,
        },
    }
    if skipped:
        summary["unreadable_lines"] = skipped
    return summary


def _run_aoci_json(binary, repo_dir, subcommand, runner=default_command_runner, timeout=DEFAULT_COMMAND_TIMEOUT_SECONDS):
    cmd = [binary, "--repo", repo_dir, subcommand, "--json"]
    try:
        rc, stdout, stderr = _run_cmd(runner, cmd, timeout=timeout)
    except HosttestTimeoutError as exc:
        return None, None, str(exc), "", True

    payload = None
    parse_error = None
    if stdout.strip():
        try:
            parsed = json.loads(stdout)
            if isinstance(parsed, dict):
                payload = parsed
            else:
                parse_error = f"aoci {subcommand} --json returned non-object JSON"
        except (ValueError, RecursionError) as exc:
            parse_error = f"failed to parse aoci {subcommand} --json output: {exc}"
    else:
        parse_error = f"aoci {subcommand} --json produced empty stdout (exit {rc}): {stderr.strip()}"
    return rc, payload, parse_error, stderr.strip(), False


def _summarize_verify(rc, payload, parse_error, stderr, timed_out=False):
    result = {
        "exit_code": rc,
        "timed_out": timed_out,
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
        "budget_mode": None,
        "budget_status": None,
        "budget_violations_count": None,
        "high_importance_s_absent_percent": None,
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
    if isinstance(budget.get("mode"), str) and budget["mode"]:
        result["budget_mode"] = budget["mode"]
    if isinstance(budget.get("status"), str) and budget["status"]:
        result["budget_status"] = budget["status"]
    raw_violations = budget.get("violations")
    if isinstance(raw_violations, list):
        result["budget_violations_count"] = len(raw_violations)
    elif type(raw_violations) is int:
        result["budget_violations_count"] = raw_violations
    if type(budget.get("high_importance_s_absent_percent")) is int:
        result["high_importance_s_absent_percent"] = budget["high_importance_s_absent_percent"]

    e_scale = payload.get("e_scale") if isinstance(payload.get("e_scale"), dict) else {}
    if type(e_scale.get("mismatched")) is int:
        result["e_scale_mismatched"] = e_scale["mismatched"]

    return result


def _summarize_check(rc, payload, parse_error, stderr, timed_out=False):
    result = {
        "exit_code": rc,
        "timed_out": timed_out,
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
        if parse_error is None and not timed_out:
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


FENCE_OPEN_RE = re.compile(r"^[ \t]*(`{3,}|~{3,})([^\r\n]*)$")


def extract_fenced_blocks(markdown_text):
    """Extract top-level fenced blocks as (lang, body, closed) tuples."""
    text = markdown_text.lstrip("\ufeff")
    blocks = []
    lines = text.splitlines()
    in_fence = False
    fence_char = ""
    fence_len = 0
    fence_lang = ""
    buf = []

    for line in lines:
        if not in_fence:
            m = FENCE_OPEN_RE.match(line)
            if m:
                marker = m.group(1)
                info = m.group(2).strip()
                if marker[0] == "`" and "`" in info:
                    continue
                fence_char = marker[0]
                fence_len = len(marker)
                fence_lang = info.lower()
                in_fence = True
                buf = []
        else:
            stripped = line.strip()
            if len(stripped) >= fence_len and set(stripped) == {fence_char}:
                blocks.append((fence_lang, "\n".join(buf), True))
                in_fence = False
                buf = []
            else:
                buf.append(line)

    if in_fence:
        blocks.append((fence_lang, "\n".join(buf), False))

    return blocks


def _is_unfilled_template(data):
    """Detect if a hosttest-result/v1 dict still contains unfilled template placeholders."""
    if not isinstance(data, dict):
        return False
    for key in ("host", "model", "started_at", "ended_at"):
        val = data.get(key)
        if isinstance(val, str) and (val == RESULT_TEMPLATE[key] or (val.startswith("<") and val.endswith(">"))):
            return True
    ov = data.get("overview")
    if isinstance(ov, dict):
        cls_val = ov.get("cognition_level_state")
        if isinstance(cls_val, str) and (
            cls_val == RESULT_TEMPLATE["overview"]["cognition_level_state"]
            or (cls_val.startswith("<") and cls_val.endswith(">"))
        ):
            return True
    return False


def _parse_iso8601_utc(value):
    """Parse an ISO-8601 timestamp string into an aware UTC datetime, or return None."""
    if not isinstance(value, str) or not value.strip():
        return None
    raw = value.strip()
    if raw.endswith("Z") or raw.endswith("z"):
        raw = raw[:-1] + "+00:00"
    try:
        dt = datetime.datetime.fromisoformat(raw)
    except ValueError:
        return None
    if dt.tzinfo is None:
        return None
    return dt.astimezone(datetime.timezone.utc)


def _validate_result_schema(data, control=False):
    warnings = []
    required_types = {
        "host": str,
        "model": str,
        "started_at": str,
        "ended_at": str,
        "sessions": int,
        "human_interventions": list,
        "frictions": list,
    }
    if not control:
        required_types["overview"] = dict
        required_types["final"] = dict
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
    elif control and data.get("overview") is not None:
        warnings.append("field overview must be null or object in control mode")

    if isinstance(data.get("final"), dict):
        fin = data["final"]
        if "verify_aligned" not in fin or not isinstance(fin["verify_aligned"], bool):
            warnings.append("final.verify_aligned must be a boolean")
        if "check_passed" not in fin or not isinstance(fin["check_passed"], bool):
            warnings.append("final.check_passed must be a boolean")
    elif control and data.get("final") is not None:
        warnings.append("field final must be null or object in control mode")

    if "delivery" in data and data["delivery"] is not None:
        deliv = data["delivery"]
        if not isinstance(deliv, dict):
            warnings.append("field delivery must be an object")
        else:
            for int_field in ("build_test_attempts", "build_test_failures", "rework_rounds"):
                if int_field not in deliv or type(deliv[int_field]) is not int or deliv[int_field] < 0:
                    warnings.append(f"delivery.{int_field} must be a non-negative integer")
            if "first_pass_succeeded" not in deliv or not isinstance(deliv["first_pass_succeeded"], bool):
                warnings.append("delivery.first_pass_succeeded must be a boolean")
            if "verification_commands" in deliv:
                cmds = deliv["verification_commands"]
                if not isinstance(cmds, list) or not all(isinstance(c, str) for c in cmds):
                    warnings.append("delivery.verification_commands must be a list of strings")
    elif control:
        warnings.append("missing required field for control scenario: delivery")

    return warnings


def parse_report_result(report_path, control=False):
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
    real_matches = []
    template_matches = []
    broken_candidate_error = None
    unclosed_error = None
    wrong_version_error = None

    for lang, body, closed in blocks:
        stripped = body.strip()
        if not stripped:
            continue
        is_json_fence = lang in ("json", "jsonc") or lang.startswith("json ")
        if not (is_json_fence or lang == ""):
            continue
        mentions_version = "hosttest-result/" in stripped
        if not closed:
            if is_json_fence or mentions_version:
                unclosed_error = f"unclosed fenced block near end of {report_path}"
            continue
        if not is_json_fence and not mentions_version:
            continue
        try:
            obj = json.loads(stripped)
        except (ValueError, RecursionError) as exc:
            if mentions_version or is_json_fence:
                broken_candidate_error = f"invalid JSON in fenced block: {exc}"
            continue
        if isinstance(obj, dict):
            ver = obj.get("version")
            if ver == RESULT_VERSION:
                if _is_unfilled_template(obj):
                    template_matches.append(obj)
                else:
                    real_matches.append(obj)
            elif isinstance(ver, str) and ver.startswith("hosttest-result/"):
                wrong_version_error = f"unsupported result block version {ver!r}; expected {RESULT_VERSION!r}"
        elif mentions_version:
            broken_candidate_error = (
                f"fenced block mentions {RESULT_VERSION} but is not a JSON object with version={RESULT_VERSION!r}"
            )

    if real_matches:
        chosen = real_matches[-1]
        warnings = _validate_result_schema(chosen, control=control)
        status = "ok" if not warnings else "invalid_schema"
        error = None if not warnings else "; ".join(warnings)
        return chosen, {"status": status, "error": error, "warnings": warnings}

    if template_matches:
        return template_matches[-1], {
            "status": "template_unfilled",
            "error": f"fenced {RESULT_VERSION} block still contains unfilled template placeholders",
            "warnings": ["replace placeholder strings such as <host name and version> and <model name>"],
        }

    if wrong_version_error:
        return None, {"status": "unsupported_version", "error": wrong_version_error, "warnings": []}

    if unclosed_error:
        return None, {"status": "unclosed_fence", "error": unclosed_error, "warnings": []}

    if broken_candidate_error:
        return None, {"status": "invalid_json", "error": broken_candidate_error, "warnings": []}

    return None, {
        "status": "missing_result_block",
        "error": f"no fenced {RESULT_VERSION} JSON block found in {report_path}",
        "warnings": [],
    }


def summarize_delivery(reported, ledger_summary=None, git_diff=None, control=False):
    """Build deterministic task-level DORA-proxy delivery metrics from measured + reported facts."""
    lead_time_seconds = None
    sessions = None
    human_interventions_count = None
    first_pass_succeeded = None
    build_test_attempts = None
    build_test_failures = None
    change_fail_rate = None
    rework_rounds = None
    verification_commands = None

    if isinstance(reported, dict):
        start_dt = _parse_iso8601_utc(reported.get("started_at"))
        end_dt = _parse_iso8601_utc(reported.get("ended_at"))
        if start_dt is not None and end_dt is not None:
            delta = int(round((end_dt - start_dt).total_seconds()))
            if delta >= 0:
                lead_time_seconds = delta
        if type(reported.get("sessions")) is int and reported["sessions"] >= 0:
            sessions = reported["sessions"]
        if isinstance(reported.get("human_interventions"), list):
            human_interventions_count = len(reported["human_interventions"])
        deliv = reported.get("delivery")
        if isinstance(deliv, dict):
            if isinstance(deliv.get("first_pass_succeeded"), bool):
                first_pass_succeeded = deliv["first_pass_succeeded"]
            if type(deliv.get("build_test_attempts")) is int and deliv["build_test_attempts"] >= 0:
                build_test_attempts = deliv["build_test_attempts"]
            if type(deliv.get("build_test_failures")) is int and deliv["build_test_failures"] >= 0:
                build_test_failures = deliv["build_test_failures"]
            if (
                build_test_attempts is not None
                and build_test_failures is not None
                and build_test_attempts > 0
                and build_test_failures <= build_test_attempts
            ):
                change_fail_rate = round(build_test_failures / build_test_attempts, 4)
            if type(deliv.get("rework_rounds")) is int and deliv["rework_rounds"] >= 0:
                rework_rounds = deliv["rework_rounds"]
            if isinstance(deliv.get("verification_commands"), list) and all(
                isinstance(c, str) for c in deliv["verification_commands"]
            ):
                verification_commands = list(deliv["verification_commands"])

    aoci_overhead_seconds = 0.0 if control else None
    if not control and isinstance(ledger_summary, dict) and ledger_summary.get("present"):
        total_ms = ledger_summary.get("total_duration_ms")
        if type(total_ms) is int and total_ms >= 0:
            aoci_overhead_seconds = round(total_ms / 1000.0, 3)

    business_files_changed = None
    business_lines_changed = None
    if isinstance(git_diff, dict) and git_diff.get("available"):
        business_files_changed = git_diff.get("business_files_changed")
        la = git_diff.get("business_lines_added")
        ld = git_diff.get("business_lines_deleted")
        if type(la) is int and type(ld) is int:
            business_lines_changed = la + ld

    return {
        "lead_time_seconds": lead_time_seconds,
        "aoci_overhead_seconds": aoci_overhead_seconds,
        "first_pass_succeeded": first_pass_succeeded,
        "build_test_attempts": build_test_attempts,
        "build_test_failures": build_test_failures,
        "change_fail_rate": change_fail_rate,
        "rework_rounds": rework_rounds,
        "verification_commands": verification_commands,
        "sessions": sessions,
        "human_interventions_count": human_interventions_count,
        "business_files_changed": business_files_changed,
        "business_lines_changed": business_lines_changed,
    }


def compute_mismatches(measured, reported, control=False):
    """Compare measured facts against model-reported claims and check deterministic consistency."""
    if not isinstance(reported, dict):
        return []
    mismatches = []

    if not control:
        verify = measured.get("verify") if isinstance(measured.get("verify"), dict) else {}
        check = measured.get("check") if isinstance(measured.get("check"), dict) else {}
        ledger = measured.get("ledger") if isinstance(measured.get("ledger"), dict) else {}
        ledger_overview = ledger.get("overview") if isinstance(ledger.get("overview"), dict) else {}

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

        measured_chunks = ledger_overview.get("last_full_chain_chunks")
        if measured_chunks is None:
            measured_chunks = ledger_overview.get("last_chain_chunks")
        if measured_chunks is None:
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
                "detail": "ledger overview chain chunk count disagrees with reported overview.chunks",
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

    # Deterministic self-consistency checks on delivery timestamps and build/test counters.
    start_dt = _parse_iso8601_utc(reported.get("started_at"))
    end_dt = _parse_iso8601_utc(reported.get("ended_at"))
    if start_dt is not None and end_dt is not None and end_dt < start_dt:
        mismatches.append({
            "field": "ended_at",
            "measured": ">= started_at",
            "reported": reported.get("ended_at"),
            "detail": "reported ended_at predates started_at",
        })

    deliv = reported.get("delivery")
    if isinstance(deliv, dict):
        attempts = deliv.get("build_test_attempts")
        failures = deliv.get("build_test_failures")
        first_pass = deliv.get("first_pass_succeeded")
        if type(attempts) is int and type(failures) is int and failures > attempts:
            mismatches.append({
                "field": "delivery.build_test_failures",
                "measured": f"<= {attempts}",
                "reported": failures,
                "detail": "delivery.build_test_failures cannot exceed delivery.build_test_attempts",
            })
        if first_pass is True and type(failures) is int and failures > 0 and type(attempts) is int and attempts == failures:
            mismatches.append({
                "field": "delivery.first_pass_succeeded",
                "measured": False,
                "reported": True,
                "detail": "delivery.first_pass_succeeded cannot be true when every build/test attempt failed",
            })
        if first_pass is True and type(attempts) is int and attempts == 0:
            mismatches.append({
                "field": "delivery.first_pass_succeeded",
                "measured": False,
                "reported": True,
                "detail": "delivery.first_pass_succeeded cannot be true with zero build/test attempts",
            })

    return mismatches


def _as_dict(value):
    return value if isinstance(value, dict) else {}


def _extract_comparable_metrics(summary):
    if not isinstance(summary, dict):
        return {}
    measured = _as_dict(summary.get("measured"))
    ledger = _as_dict(measured.get("ledger"))
    verify = _as_dict(measured.get("verify"))
    check = _as_dict(measured.get("check"))
    reported = summary.get("reported") if isinstance(summary.get("reported"), dict) else None
    mismatches = summary.get("mismatches") if isinstance(summary.get("mismatches"), list) else []

    maintain_calls = ledger.get("maintain_calls")
    if maintain_calls is None:
        maintain_calls = ledger.get("maintain_rounds")

    metrics = {
        "verify.governance_aligned": verify.get("governance_aligned"),
        "check.ok": check.get("ok"),
        "verify.total_entry_count": verify.get("total_entry_count"),
        "verify.code_entry_count": verify.get("code_entry_count"),
        "verify.database_entry_count": verify.get("database_entry_count"),
        "verify.volume_count": verify.get("volume_count"),
        "verify.budget_mode": verify.get("budget_mode"),
        "verify.budget_status": verify.get("budget_status"),
        "verify.budget_violations_count": verify.get("budget_violations_count"),
        "verify.high_importance_s_absent_percent": verify.get("high_importance_s_absent_percent"),
        "verify.e_scale_mismatched": verify.get("e_scale_mismatched"),
        "ledger.maintain_calls": maintain_calls,
        "ledger.maintain_distinct_batches": ledger.get("maintain_distinct_batches"),
        "ledger.update_batches": ledger.get("update_batches"),
        "ledger.update_batches_applied": ledger.get("update_batches_applied"),
        "ledger.update_batches_repair": ledger.get("update_batches_repair"),
        "mismatches_count": len(mismatches),
    }
    if reported is not None:
        if isinstance(reported.get("frictions"), list):
            metrics["reported.frictions_count"] = len(reported["frictions"])
        if isinstance(reported.get("human_interventions"), list):
            metrics["reported.human_interventions_count"] = len(reported["human_interventions"])

    delivery = _as_dict(measured.get("delivery"))
    for key in (
        "lead_time_seconds",
        "first_pass_succeeded",
        "build_test_attempts",
        "build_test_failures",
        "change_fail_rate",
        "rework_rounds",
    ):
        val = delivery.get(key)
        if val is not None:
            metrics[f"delivery.{key}"] = val

    git_diff = _as_dict(measured.get("git_diff"))
    if git_diff.get("available"):
        for key in (
            "business_files_changed",
            "business_lines_added",
            "business_lines_deleted",
            "aoci_files_changed",
        ):
            val = git_diff.get(key)
            if val is not None:
                metrics[f"git_diff.{key}"] = val

    ops = _as_dict(ledger.get("operations"))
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


def _snapshot_audit_guard(repo_dir):
    ledger_path = os.path.join(repo_dir, ".aoci", "ledger.jsonl")
    vh_dir = os.path.join(repo_dir, ".aoci", "verify_history")
    ledger_stat = None
    if os.path.isfile(ledger_path):
        st = os.stat(ledger_path)
        ledger_stat = (st.st_size, st.st_mtime_ns)
    vh_entries = sorted(os.listdir(vh_dir)) if os.path.isdir(vh_dir) else None
    return ledger_stat, vh_entries


def collect_hosttest(
    *,
    repo,
    report,
    binary=None,
    previous=None,
    out=None,
    kit=None,
    baseline=None,
    no_baseline=False,
    control=False,
    tmp_dir=None,
    timeout=DEFAULT_COMMAND_TIMEOUT_SECONDS,
    runner=default_command_runner,
):
    """Collect measured ledger/CLI/git-diff/delivery facts and reported results into hosttest-summary/v1."""
    repo_dir = os.path.abspath(os.path.expanduser(repo))
    report_path = os.path.abspath(os.path.expanduser(report))
    binary_path = os.path.abspath(os.path.expanduser(binary)) if binary else None

    if timeout <= 0:
        raise ValueError(f"--timeout must be positive, got {timeout!r}")
    if not os.path.isdir(repo_dir):
        raise FileNotFoundError(f"--repo directory does not exist: {repo_dir}")

    out_path = None
    if out:
        out_path = os.path.abspath(os.path.expanduser(out))
        if _path_is_within(repo_dir, out_path):
            raise ValueError(f"--out ({out_path}) must not be inside --repo ({repo_dir})")

    tmp_parent = None
    if tmp_dir:
        tmp_parent = os.path.abspath(os.path.expanduser(tmp_dir))
        if _path_is_within(repo_dir, tmp_parent):
            raise ValueError(f"--tmp-dir ({tmp_parent}) must not be inside or equal to --repo ({repo_dir})")
    else:
        for env_key in ("TMPDIR", "TEMP", "TMP"):
            env_val = os.environ.get(env_key)
            if env_val:
                env_tmp = os.path.abspath(os.path.expanduser(env_val))
                if _path_is_within(repo_dir, env_tmp):
                    raise ValueError(
                        f"{env_key} ({env_tmp}) must not be inside or equal to --repo ({repo_dir}); "
                        "pass --tmp-dir outside --repo"
                    )
                break
        effective_tmp = os.path.abspath(tempfile.gettempdir())
        if _path_is_within(repo_dir, effective_tmp):
            raise ValueError(
                f"default temp directory ({effective_tmp}) must not be inside or equal to --repo ({repo_dir}); "
                "pass --tmp-dir outside --repo"
            )

    # Validate --previous up front before copying the repository or running CLI checks.
    prev_path = None
    prev_summary = None
    if previous:
        prev_path = os.path.abspath(os.path.expanduser(previous))
        if not os.path.isfile(prev_path):
            raise FileNotFoundError(f"--previous summary file does not exist: {prev_path}")
        try:
            with open(prev_path, encoding="utf-8") as fh:
                prev_summary = json.load(fh)
        except (ValueError, RecursionError) as exc:
            raise ValueError(f"--previous file is not valid JSON ({prev_path}): {exc}") from exc
        if not isinstance(prev_summary, dict):
            raise ValueError(f"--previous file is not a JSON object: {prev_path}")

    baseline_path, baseline_doc = _resolve_and_validate_baseline(
        repo_dir,
        report_path,
        kit_dir=kit,
        explicit_baseline=baseline,
        no_baseline=no_baseline,
    )

    effective_control = bool(control) or (
        isinstance(baseline_doc, dict) and baseline_doc.get("scenario") == "control"
    )
    scenario_name = (
        baseline_doc.get("scenario")
        if isinstance(baseline_doc, dict) and isinstance(baseline_doc.get("scenario"), str)
        else ("control" if effective_control else None)
    )

    if not effective_control:
        if not binary_path:
            raise ValueError("--binary is required unless collecting a control scenario (--control)")
        if runner is default_command_runner and not os.path.isfile(binary_path):
            raise FileNotFoundError(f"--binary file does not exist: {binary_path}")
        assert_no_aoci_symlinks(repo_dir)

    # Stale report guard: refuse reports whose mtime predates prepare timestamp.
    if isinstance(baseline_doc, dict) and os.path.isfile(report_path):
        report_mtime = os.path.getmtime(report_path)
        prepared_epoch = float(baseline_doc["prepared_at_epoch"])
        if report_mtime < prepared_epoch - STALE_REPORT_TOLERANCE_SECONDS:
            raise ValueError(
                f"stale report detected: {report_path} mtime ({report_mtime:.3f}) predates "
                f"prepare time ({prepared_epoch:.3f}, {baseline_doc.get('prepared_at')})"
            )

    is_git_repo = os.path.lexists(os.path.join(repo_dir, ".git"))
    base_git_head = baseline_doc.get("git_head") if isinstance(baseline_doc, dict) else None
    prepared_dirty = baseline_doc.get("prepared_dirty_digests") if isinstance(baseline_doc, dict) else None
    git_diff_summary = summarize_git_diff(
        repo_dir,
        base_head=base_git_head,
        prepared_dirty_digests=prepared_dirty,
        timeout=timeout,
    )

    visible_sensitive_warnings = []
    verify_to = False
    check_to = False

    if effective_control:
        ledger_summary = {
            "present": False,
            "control_mode": True,
            "path": os.path.join(repo_dir, ".aoci", "ledger.jsonl"),
            "baseline": {
                "applied": isinstance(baseline_doc, dict),
                "mode": "control",
                "source": baseline_path,
                "byte_offset": 0,
                "line_count": 0,
                "prefix_sha256": baseline_doc.get("prefix_sha256") if isinstance(baseline_doc, dict) else None,
                "last_event_ts": "",
                "prepared_at": baseline_doc.get("prepared_at") if isinstance(baseline_doc, dict) else "",
            },
            "total_events": 0,
            "total_duration_ms": 0,
            "operations": {},
            "overview": {
                "chunk_events": 0,
                "delta_events": 0,
                "last_chain_id": None,
                "last_chain_chunks": None,
                "max_chunk_count": None,
                "attestation_result": None,
                "challenge_passed": None,
            },
        }
        verify_summary = {"skipped": True, "reason": "control_scenario", "timed_out": False}
        check_summary = {"skipped": True, "reason": "control_scenario", "timed_out": False}
    else:
        audit_before = _snapshot_audit_guard(repo_dir)

        # Read ledger directly from repo_dir first (strictly validating baseline),
        # then copy repo_dir (using the git-visible + .aoci rule) into a disposable
        # temporary directory outside --repo before running verify/check.
        ledger_summary = summarize_ledger(
            repo_dir, baseline_doc=baseline_doc, baseline_path=baseline_path, no_baseline=no_baseline
        )

        if tmp_parent:
            os.makedirs(tmp_parent, exist_ok=True)
        with tempfile.TemporaryDirectory(prefix="aoci-hosttest-collect-", dir=tmp_parent) as td:
            tmp_repo = os.path.join(td, os.path.basename(repo_dir) or "repo")
            visible_sensitive_warnings = copy_git_visible_repo(
                repo_dir, tmp_repo, timeout=timeout, require_git=False, runner=runner
            )
            verify_rc, verify_payload, verify_err, verify_stderr, verify_to = _run_aoci_json(
                binary_path, tmp_repo, "verify", runner=runner, timeout=timeout
            )
            check_rc, check_payload, check_err, check_stderr, check_to = _run_aoci_json(
                binary_path, tmp_repo, "check", runner=runner, timeout=timeout
            )

        audit_after = _snapshot_audit_guard(repo_dir)
        if audit_before != audit_after:
            raise RuntimeError(f"zero-write violation detected: .aoci state changed in {repo_dir}")

        verify_summary = _summarize_verify(verify_rc, verify_payload, verify_err, verify_stderr, timed_out=verify_to)
        check_summary = _summarize_check(check_rc, check_payload, check_err, check_stderr, timed_out=check_to)

    reported, report_parse = parse_report_result(report_path, control=effective_control)
    delivery_summary = summarize_delivery(
        reported,
        ledger_summary=ledger_summary,
        git_diff=git_diff_summary,
        control=effective_control,
    )

    measured = {
        "ledger": ledger_summary,
        "verify": verify_summary,
        "check": check_summary,
        "git_diff": git_diff_summary,
        "delivery": delivery_summary,
    }

    mismatches = compute_mismatches(measured, reported, control=effective_control)

    summary = {
        "version": SUMMARY_VERSION,
        "collected_at": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "scenario": scenario_name,
        "control_mode": effective_control,
        "repo": repo_dir,
        "report": report_path,
        "is_git_repo": is_git_repo,
        "timed_out": bool(verify_to or check_to),
        "visible_sensitive_warnings": visible_sensitive_warnings,
        "measured": measured,
        "reported": reported,
        "report_parse": report_parse,
        "mismatches": mismatches,
    }

    if prev_summary is not None:
        summary["previous"] = prev_path
        summary["diff_from_previous"] = diff_summaries(prev_summary, summary)

    if out_path:
        parent = os.path.dirname(out_path)
        if parent:
            os.makedirs(parent, exist_ok=True)
        with open(out_path, "w", encoding="utf-8") as fh:
            json.dump(summary, fh, indent=2, ensure_ascii=False)
            fh.write("\n")

    return summary


def _load_summary_file(path, flag):
    resolved = os.path.abspath(os.path.expanduser(path))
    if not os.path.isfile(resolved):
        raise FileNotFoundError(f"{flag} summary file does not exist: {resolved}")
    try:
        with open(resolved, encoding="utf-8") as fh:
            doc = json.load(fh)
    except (ValueError, RecursionError) as exc:
        raise ValueError(f"{flag} is not valid JSON ({resolved}): {exc}") from exc
    if not isinstance(doc, dict) or doc.get("version") != SUMMARY_VERSION:
        raise ValueError(f"{flag} must be a {SUMMARY_VERSION} JSON object: {resolved}")
    return resolved, doc


def _numeric_delta(treat_val, ctrl_val):
    if isinstance(treat_val, bool) or isinstance(ctrl_val, bool):
        return None
    if isinstance(treat_val, (int, float)) and isinstance(ctrl_val, (int, float)):
        diff = treat_val - ctrl_val
        if isinstance(treat_val, int) and isinstance(ctrl_val, int):
            return diff
        return round(diff, 4)
    return None


def compare_ab_summaries(treatment_path, control_path, out=None, markdown_out=None):
    """Compare one Treatment (With AOCI) summary against one Control (Without AOCI) summary."""
    t_path, treat = _load_summary_file(treatment_path, "--treatment")
    c_path, ctrl = _load_summary_file(control_path, "--control")

    t_meas = _as_dict(treat.get("measured"))
    c_meas = _as_dict(ctrl.get("measured"))
    t_deliv = _as_dict(t_meas.get("delivery"))
    c_deliv = _as_dict(c_meas.get("delivery"))
    t_diff = _as_dict(t_meas.get("git_diff"))
    c_diff = _as_dict(c_meas.get("git_diff"))
    t_ver = _as_dict(t_meas.get("verify"))
    t_chk = _as_dict(t_meas.get("check"))
    t_led = _as_dict(t_meas.get("ledger"))
    t_rep = _as_dict(treat.get("reported"))
    c_rep = _as_dict(ctrl.get("reported"))

    fairness_warnings = []
    if t_rep.get("model") and c_rep.get("model") and t_rep.get("model") != c_rep.get("model"):
        fairness_warnings.append(
            f"model mismatch: treatment={t_rep.get('model')!r} vs control={c_rep.get('model')!r}"
        )
    if t_rep.get("host") and c_rep.get("host") and t_rep.get("host") != c_rep.get("host"):
        fairness_warnings.append(
            f"host mismatch: treatment={t_rep.get('host')!r} vs control={c_rep.get('host')!r}"
        )
    if treat.get("mismatches"):
        fairness_warnings.append(f"treatment summary has {len(treat['mismatches'])} mismatch(es)")
    if ctrl.get("mismatches"):
        fairness_warnings.append(f"control summary has {len(ctrl['mismatches'])} mismatch(es)")

    t_paths = set(t_diff.get("business_paths") or [])
    c_paths = set(c_diff.get("business_paths") or [])

    metric_specs = (
        ("lead_time_seconds", t_deliv.get("lead_time_seconds"), c_deliv.get("lead_time_seconds")),
        ("aoci_overhead_seconds", t_deliv.get("aoci_overhead_seconds"), c_deliv.get("aoci_overhead_seconds")),
        ("first_pass_succeeded", t_deliv.get("first_pass_succeeded"), c_deliv.get("first_pass_succeeded")),
        ("build_test_attempts", t_deliv.get("build_test_attempts"), c_deliv.get("build_test_attempts")),
        ("build_test_failures", t_deliv.get("build_test_failures"), c_deliv.get("build_test_failures")),
        ("change_fail_rate", t_deliv.get("change_fail_rate"), c_deliv.get("change_fail_rate")),
        ("rework_rounds", t_deliv.get("rework_rounds"), c_deliv.get("rework_rounds")),
        ("sessions", t_deliv.get("sessions"), c_deliv.get("sessions")),
        ("human_interventions_count", t_deliv.get("human_interventions_count"), c_deliv.get("human_interventions_count")),
        ("business_files_changed", t_diff.get("business_files_changed") if t_diff.get("available") else None,
         c_diff.get("business_files_changed") if c_diff.get("available") else None),
        ("business_lines_added", t_diff.get("business_lines_added") if t_diff.get("available") else None,
         c_diff.get("business_lines_added") if c_diff.get("available") else None),
        ("business_lines_deleted", t_diff.get("business_lines_deleted") if t_diff.get("available") else None,
         c_diff.get("business_lines_deleted") if c_diff.get("available") else None),
    )

    metrics = {}
    for name, tv, cv in metric_specs:
        entry = {"treatment": tv, "control": cv}
        delta = _numeric_delta(tv, cv)
        if delta is not None:
            entry["delta_treatment_minus_control"] = delta
        metrics[name] = entry

    comparison = {
        "version": AB_COMPARISON_VERSION,
        "generated_at": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "treatment": {
            "summary_path": t_path,
            "scenario": treat.get("scenario"),
            "host": t_rep.get("host"),
            "model": t_rep.get("model"),
            "report_status": _as_dict(treat.get("report_parse")).get("status"),
            "governance_aligned": t_ver.get("governance_aligned"),
            "check_ok": t_chk.get("ok"),
            "overview_challenge_passed": _as_dict(t_led.get("overview")).get("challenge_passed"),
            "maintain_calls": t_led.get("maintain_calls"),
            "update_batches": t_led.get("update_batches"),
            "aoci_files_changed": t_diff.get("aoci_files_changed") if t_diff.get("available") else None,
        },
        "control": {
            "summary_path": c_path,
            "scenario": ctrl.get("scenario"),
            "host": c_rep.get("host"),
            "model": c_rep.get("model"),
            "report_status": _as_dict(ctrl.get("report_parse")).get("status"),
        },
        "fairness": {
            "same_model": bool(t_rep.get("model") and t_rep.get("model") == c_rep.get("model")),
            "same_host": bool(t_rep.get("host") and t_rep.get("host") == c_rep.get("host")),
            "warnings": fairness_warnings,
        },
        "metrics": metrics,
        "business_paths_comparison": {
            "shared": sorted(t_paths & c_paths),
            "treatment_only": sorted(t_paths - c_paths),
            "control_only": sorted(c_paths - t_paths),
        },
    }

    if out:
        out_path = os.path.abspath(os.path.expanduser(out))
        parent = os.path.dirname(out_path)
        if parent:
            os.makedirs(parent, exist_ok=True)
        with open(out_path, "w", encoding="utf-8") as fh:
            json.dump(comparison, fh, indent=2, ensure_ascii=False)
            fh.write("\n")

    if markdown_out:
        md_path = os.path.abspath(os.path.expanduser(markdown_out))
        parent = os.path.dirname(md_path)
        if parent:
            os.makedirs(parent, exist_ok=True)
        with open(md_path, "w", encoding="utf-8") as fh:
            fh.write(format_ab_markdown(comparison))

    return comparison


def format_ab_markdown(comparison):
    """Render an objective Markdown table for a hosttest-ab-comparison/v1 report."""
    treat = _as_dict(comparison.get("treatment"))
    ctrl = _as_dict(comparison.get("control"))
    metrics = _as_dict(comparison.get("metrics"))
    fair = _as_dict(comparison.get("fairness"))
    paths = _as_dict(comparison.get("business_paths_comparison"))

    def _fmt(val):
        if val is None:
            return "-"
        if isinstance(val, bool):
            return "true" if val else "false"
        return str(val)

    def _fmt_delta(item):
        if "delta_treatment_minus_control" not in item:
            return "-"
        d = item["delta_treatment_minus_control"]
        sign = "+" if d > 0 else ""
        return f"{sign}{d}"

    lines = [
        "# AOCI A/B Delivery Comparison (`hosttest-ab-comparison/v1`)",
        "",
        f"- Treatment (`With AOCI`): host=`{treat.get('host') or '-'}` model=`{treat.get('model') or '-'}` "
        f"aligned=`{_fmt(treat.get('governance_aligned'))}` check_ok=`{_fmt(treat.get('check_ok'))}` "
        f"challenge_passed=`{_fmt(treat.get('overview_challenge_passed'))}`",
        f"- Control (`Without AOCI`): host=`{ctrl.get('host') or '-'}` model=`{ctrl.get('model') or '-'}`",
    ]
    if fair.get("warnings"):
        lines.append("- Fairness warnings: " + "; ".join(fair["warnings"]))
    lines.extend([
        "",
        "| Metric | Treatment (With AOCI) | Control (Without AOCI) | Delta (T - C) |",
        "| --- | ---: | ---: | ---: |",
    ])
    for name, item in metrics.items():
        lines.append(
            f"| `{name}` | {_fmt(item.get('treatment'))} | {_fmt(item.get('control'))} | {_fmt_delta(item)} |"
        )
    lines.extend([
        "",
        "## Business File Blast-Radius Comparison",
        "",
        f"- Shared paths ({len(paths.get('shared') or [])}): "
        + (", ".join(f"`{p}`" for p in (paths.get("shared") or [])) or "(none)"),
        f"- Treatment-only paths ({len(paths.get('treatment_only') or [])}): "
        + (", ".join(f"`{p}`" for p in (paths.get("treatment_only") or [])) or "(none)"),
        f"- Control-only paths ({len(paths.get('control_only') or [])}): "
        + (", ".join(f"`{p}`" for p in (paths.get("control_only") or [])) or "(none)"),
        "",
    ])
    return "\n".join(lines)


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
    prep.add_argument("--label", required=True, help="Short unique run label ([A-Za-z0-9._-]+, not ending in -kit or '.').")
    prep.add_argument("--binary", default=None, help="Path to release aoci binary (required for first-build and day2; omitted for control).")
    prep.add_argument("--readme", default=None, help="Path to accompanying release README (required for first-build and day2; omitted for control).")
    prep.add_argument("--scenario", required=True, choices=SUPPORTED_SCENARIOS, help="Test scenario (first-build, day2, or control).")
    prep.add_argument("--work", default="~/aoci-hosttest", help="Work directory (default: ~/aoci-hosttest).")
    prep.add_argument("--locale", default="en-US", choices=("en-US", "zh-CN"), help="Task sheet locale.")
    prep.add_argument(
        "--host",
        default="claude",
        choices=SUPPORTED_HOSTS,
        help=(
            "Target host type (default: claude; qoder uses `aoci init --agent qoder` in day2 "
            "to bind project .mcp.json without Claude hooks; agy uses `aoci init --agent antigravity` "
            "in day2 and leaves plugin setup to the tested session in first-build)."
        ),
    )
    prep.add_argument(
        "--prestage-agy",
        action="store_true",
        help="For --host=agy, pre-stage a test-harness workspace plugin under .agents/plugins/aoci/ (for pre-v0.2.1 binaries).",
    )
    prep.add_argument(
        "--dir-name",
        default=None,
        help="Directory name under --work for the isolated repository copy (defaults to --label).",
    )
    prep.add_argument(
        "--replace",
        action="store_true",
        help="Replace existing owned targets safely (validates manifests, stages new copy before replacing, archives previous report).",
    )
    prep.add_argument("--focus", action="append", default=[], help="Observation focus sentence (repeatable).")
    prep.add_argument("--task-file", default=None, help="Optional file containing scenario business task text.")
    prep.add_argument(
        "--database-note-file",
        default=None,
        help="Optional file containing database note text embedded verbatim (credentials are never read).",
    )
    prep.add_argument(
        "--timeout",
        type=int,
        default=DEFAULT_COMMAND_TIMEOUT_SECONDS,
        help=f"Per-command timeout in seconds (default: {DEFAULT_COMMAND_TIMEOUT_SECONDS}).",
    )

    col = sub.add_parser("collect", help="Collect measured ledger/CLI/git-diff/delivery facts and reported results.")
    col.add_argument("--repo", required=True, help="Path to isolated repository copy.")
    col.add_argument("--report", required=True, help="Path to host markdown report.")
    col.add_argument("--binary", default=None, help="Path to aoci binary (required unless collecting a control scenario).")
    col.add_argument("--kit", default=None, help="Kit directory containing ledger-baseline.json.")
    col.add_argument("--baseline", default=None, help="Explicit path to ledger-baseline.json.")
    col.add_argument(
        "--no-baseline",
        action="store_true",
        help="Explicitly count full ledger history without requiring ledger-baseline.json.",
    )
    col.add_argument(
        "--control",
        action="store_true",
        help="Collect a no-AOCI control run (auto-detected when ledger-baseline.json records scenario=control).",
    )
    col.add_argument("--tmp-dir", default=None, help="Optional parent directory (outside --repo) for disposable verify/check copy.")
    col.add_argument("--previous", default=None, help="Optional previous summary.json to diff against.")
    col.add_argument("--out", default=None, help="Optional output path for summary.json (must be outside --repo).")
    col.add_argument(
        "--timeout",
        type=int,
        default=DEFAULT_COMMAND_TIMEOUT_SECONDS,
        help=f"Per-command timeout in seconds (default: {DEFAULT_COMMAND_TIMEOUT_SECONDS}).",
    )
    col.add_argument(
        "--strict",
        action="store_true",
        help="Exit non-zero if report parsing fails, mismatches exist, timeouts occur, or (in AOCI mode) verify/check is not aligned/ok.",
    )

    cmp_ab = sub.add_parser("compare-ab", help="Compare a Treatment (With AOCI) summary against a Control (Without AOCI) summary.")
    cmp_ab.add_argument("--treatment", required=True, help="Path to Treatment (With AOCI) hosttest-summary/v1 JSON.")
    cmp_ab.add_argument("--control", required=True, help="Path to Control (Without AOCI) hosttest-summary/v1 JSON.")
    cmp_ab.add_argument("--out", default=None, help="Optional output path for hosttest-ab-comparison/v1 JSON.")
    cmp_ab.add_argument("--markdown-out", default=None, help="Optional output path for Markdown comparison table.")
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
                prestage_agy=args.prestage_agy,
                dir_name=args.dir_name,
                replace=args.replace,
                focus=args.focus,
                task_file=args.task_file,
                database_note_file=args.database_note_file,
                timeout=args.timeout,
            )
            print(f"Prepared real-host test ({args.scenario}, {args.locale}, host={args.host}):")
            print(f"  Session directory (MUST open here): {info['repo_dir']}")
            print(f"  Kit directory:                      {info['kit_dir']}")
            print(f"  Owner manifest:                     {info['owner_manifest_path']}")
            print(f"  Task sheet:                         {info['task_path']}")
            print(f"  Report path (outside repo):         {info['report_path']}")
            if info["archived_report"]:
                print(f"  Archived previous report:           {info['archived_report']}")
            bl = info["ledger_baseline"]
            print(
                f"  Ledger baseline:                    {info['ledger_baseline_path']} "
                f"(lines={bl['line_count']}, bytes={bl['byte_offset']}, "
                f"prefix_sha256={bl['prefix_sha256'][:12]}, last_ts={bl['last_event_ts'] or '-'})"
            )
            if info["agy_plugin"]:
                agy_mode = info["agy_plugin"].get("mode") or "prestaged"
                agy_label = (
                    "AGY workspace plugin (init --agent antigravity)"
                    if agy_mode == "native"
                    else "AGY workspace plugin (test harness)"
                )
                print(
                    f"  {agy_label}: {info['agy_plugin']['plugin_dir']} "
                    f"(server={info['agy_plugin']['server_name']})"
                )
            if info["cleaned_assets"]:
                print(f"  Cleaned pre-existing AOCI assets:   {', '.join(info['cleaned_assets'])}")
            if info["rebound_host_configs"]:
                print(f"  Rebound day2 host configs:          {', '.join(info['rebound_host_configs'])}")
            rcf = info.get("rebind_changed_files") or {}
            rcf_parts = (
                [f"+{p}" for p in rcf.get("added", [])]
                + [f"~{p}" for p in rcf.get("modified", [])]
                + [f"-{p}" for p in rcf.get("removed", [])]
            )
            if rcf_parts:
                print(f"  Files changed by rebinding:         {', '.join(rcf_parts)}")
            if info["self_check"]:
                sc = info["self_check"]
                pos_str = sc["positive"] if sc["positive"] is not None else "none"
                scanned_str = ", ".join(sc["scanned"]) if sc["scanned"] else "(none)"
                print(
                    f"  Host-config self-check passed:      positive={pos_str} "
                    f"scanned={scanned_str}"
                )
            if info.get("git_config_credential_warnings"):
                print(
                    "  WARNING credential-bearing git config keys in copy (values not printed): "
                    + ", ".join(info["git_config_credential_warnings"])
                )
            if info["visible_sensitive_warnings"]:
                print(
                    f"  WARNING git-visible sensitive-shaped files copied ({len(info['visible_sensitive_warnings'])}): "
                    + ", ".join(info["visible_sensitive_warnings"])
                )
            print("")
            print("Starter prompt to send to the host session:")
            print(info["starter_prompt"])
            return 0

        if args.command == "compare-ab":
            comparison = compare_ab_summaries(
                treatment_path=args.treatment,
                control_path=args.control,
                out=args.out,
                markdown_out=args.markdown_out,
            )
            if args.out:
                print(f"Wrote {AB_COMPARISON_VERSION} to {os.path.abspath(os.path.expanduser(args.out))}")
                if args.markdown_out:
                    print(f"Wrote Markdown table to {os.path.abspath(os.path.expanduser(args.markdown_out))}")
                print("")
                print(format_ab_markdown(comparison))
            else:
                print(json.dumps(comparison, indent=2, ensure_ascii=False))
            return 0

        summary = collect_hosttest(
            repo=args.repo,
            report=args.report,
            binary=args.binary,
            previous=args.previous,
            out=args.out,
            kit=args.kit,
            baseline=args.baseline,
            no_baseline=args.no_baseline,
            control=args.control,
            tmp_dir=args.tmp_dir,
            timeout=args.timeout,
        )
        rp = summary["report_parse"]
        led = summary["measured"]["ledger"]
        ver = summary["measured"]["verify"]
        chk = summary["measured"]["check"]
        gdiff = summary["measured"].get("git_diff") or {}
        deliv = summary["measured"].get("delivery") or {}
        is_control = bool(summary.get("control_mode"))
        vis_scope_label = (
            "git-visible sensitive-shaped files"
            if summary.get("is_git_repo", True)
            else "visible sensitive-shaped files (non-git repository)"
        )
        if args.out:
            print(f"Wrote {SUMMARY_VERSION} to {os.path.abspath(os.path.expanduser(args.out))}")
            if is_control:
                print("Mode: control (no-AOCI)")
            else:
                bl = led["baseline"]
                if bl["applied"]:
                    print(
                        f"Ledger baseline: lines={bl['line_count']} bytes={bl['byte_offset']} "
                        f"prefix_sha256={bl['prefix_sha256'][:12]} last_ts={bl['last_event_ts'] or '-'} "
                        f"(new_events={led['total_events']})"
                    )
                else:
                    print(f"Ledger baseline: disabled (--no-baseline, total_events={led['total_events']})")
            if summary["visible_sensitive_warnings"]:
                print(
                    f"WARNING {vis_scope_label} ({len(summary['visible_sensitive_warnings'])}): "
                    + ", ".join(summary["visible_sensitive_warnings"])
                )
            if summary["timed_out"]:
                print("WARNING: one or more aoci CLI commands timed out; partial summary written.")
            if not is_control:
                budget_note = ""
                if ver.get("budget_status") is not None or ver.get("budget_violations_count") is not None:
                    budget_note = (
                        f" budget={ver.get('budget_status')}/{ver.get('budget_mode')}"
                        f" violations={ver.get('budget_violations_count')}"
                        f" c7_s_absent={ver.get('high_importance_s_absent_percent')}%"
                    )
                print(
                    f"Measured: verify_aligned={ver.get('governance_aligned')} check_ok={chk.get('ok')} "
                    f"entries={ver.get('total_entry_count')} volumes={ver.get('volume_count')} "
                    f"maintain_calls={led.get('maintain_calls')} distinct_batches={led.get('maintain_distinct_batches')} "
                    f"update_batches={led.get('update_batches')}{budget_note}"
                )
            if gdiff.get("available"):
                print(
                    f"Git diff: business_files={gdiff['business_files_changed']} "
                    f"(+{gdiff['business_lines_added']}/-{gdiff['business_lines_deleted']}) "
                    f"aoci_files={gdiff['aoci_files_changed']}"
                )
            if deliv.get("lead_time_seconds") is not None or deliv.get("build_test_attempts") is not None:
                print(
                    f"Delivery: lead_time={deliv.get('lead_time_seconds')}s "
                    f"first_pass={deliv.get('first_pass_succeeded')} "
                    f"attempts={deliv.get('build_test_attempts')} "
                    f"failures={deliv.get('build_test_failures')} "
                    f"rework_rounds={deliv.get('rework_rounds')}"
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
            if summary["visible_sensitive_warnings"]:
                print(
                    f"[hosttest] WARNING {vis_scope_label}: "
                    + ", ".join(summary["visible_sensitive_warnings"]),
                    file=sys.stderr,
                )
            if summary["timed_out"]:
                print("[hosttest] WARNING command timeout occurred; partial summary emitted", file=sys.stderr)
            if rp["status"] != "ok":
                print(f"[hosttest] report result block {rp['status']}: {rp['error']}", file=sys.stderr)
            if "diff_from_previous" in summary:
                for line in format_diff_lines(summary["diff_from_previous"]):
                    print(line, file=sys.stderr)

        if args.strict:
            if summary["timed_out"] or rp["status"] != "ok" or bool(summary["mismatches"]):
                return 1
            if not is_control and (ver.get("governance_aligned") is not True or chk.get("ok") is not True):
                return 1
        return 0
    except (
        ValueError,
        FileNotFoundError,
        FileExistsError,
        RuntimeError,
        json.JSONDecodeError,
        shutil.Error,
        OSError,
    ) as exc:
        print(f"hosttest error: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())

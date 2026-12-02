#!/usr/bin/env python3
"""Prepare and collect real-host AOCI test runs.

A real-host test places an unmodified release binary and its accompanying
README beside an isolated copy of a real repository, then lets a fresh coding
assistant session act as a first-time user (or day-2 maintainer) and record
every friction point.

Two subcommands:
  prepare  Create an isolated repository copy, stage the release kit, render a
           bilingual task sheet (en-US or zh-CN) with a required
           hosttest-result/v1 JSON block, record a Ledger baseline for day-2
           measurement, and print the starter prompt and required working
           directory. With --host=agy, also stages a workspace plugin under
           .agents/plugins/aoci/{plugin.json,mcp_config.json}; those generated
           files are test-preparation harness artifacts, not an AOCI product
           feature.
  collect  Validate there are no AOCI symlinks, read objective metrics from
           .aoci/ledger.jsonl starting after any recorded prepare baseline,
           copy the repository (excluding git-ignored sensitive files) to a
           disposable temporary directory before running `aoci verify --json`
           and `aoci check --json` so the tested copy receives strictly zero
           writes, delete the temporary copy, parse the model's
           hosttest-result/v1 block from the report, separate measured vs
           reported facts, flag mismatches, and optionally diff against a
           previous hosttest-summary/v1 file.

Standard library only. Credential handling: hosttest.py never opens or reads
`.env` or credential file contents, excludes git-ignored sensitive files when
copying repositories for day2 prepare or collect, and prints only excluded
filenames (never contents).
"""
import argparse
import datetime
import glob
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile


RESULT_VERSION = "hosttest-result/v1"
SUMMARY_VERSION = "hosttest-summary/v1"
LEDGER_BASELINE_VERSION = "hosttest-ledger-baseline/v1"
SUPPORTED_HOSTS = ("claude", "agy")
DEFAULT_COMMAND_TIMEOUT_SECONDS = 120

SAFE_NAME_RE = re.compile(r"^[A-Za-z0-9._-]+$")
AOCI_BEGIN_MARKER = b"<!-- aoci:begin -->"
AOCI_END_MARKER = b"<!-- aoci:end -->"

# Host config files that `aoci init --agent <...>` or this harness can write.
HOST_CONFIG_RELPATHS = (
    ".mcp.json",
    ".pi/mcp.json",
    ".codex/config.toml",
    "opencode.json",
    ".claude/settings.json",
    ".agents/plugins/aoci/mcp_config.json",
)

# Sensitive-name classification aligned with internal/fs/safe_inventory.go
# (sensitiveBaseV2) plus conservative secret/certificate extensions.
SENSITIVE_TEMPLATE_SUFFIXES = (".example", ".sample", ".template", ".dist")
SENSITIVE_EXACT_NAMES = frozenset({
    ".env",
    ".netrc",
    ".npmrc",
    ".pypirc",
    "credentials",
    "credentials.json",
    "credential.json",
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
}


def validate_name(value, flag="--label"):
    """Validate that value is a single safe path component ([A-Za-z0-9._-]+)."""
    if not value or value in (".", "..") or not SAFE_NAME_RE.match(value):
        raise ValueError(
            f"invalid {flag} {value!r}: must match [A-Za-z0-9._-]+ and not be '.' or '..'"
        )
    if value.endswith("-kit"):
        raise ValueError(f"invalid {flag} {value!r}: must not end with '-kit'")
    return value


def validate_label(label):
    """Validate that label is a single safe path component not ending in -kit."""
    return validate_name(label, "--label")


def _path_is_within(parent, child):
    real_parent = os.path.realpath(parent)
    real_child = os.path.realpath(child)
    try:
        return os.path.commonpath([real_parent, real_child]) == real_parent
    except ValueError:
        return False


def assert_disjoint_work_and_source(source_dir, work_dir):
    """Refuse --work inside/equal to --source or --source inside --work."""
    real_src = os.path.realpath(source_dir)
    real_work = os.path.realpath(work_dir)
    if real_src == real_work:
        raise ValueError(f"--work and --source must not be the same directory: {real_work}")
    if _path_is_within(real_src, real_work):
        raise ValueError(f"--work ({real_work}) must not be inside --source ({real_src})")
    if _path_is_within(real_work, real_src):
        raise ValueError(f"--source ({real_src}) must not be inside --work ({real_work})")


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


def safe_remove_replace_target(work_dir, target_path):
    """Safely delete an existing target under --replace.

    Enforces three safety guards before any deletion:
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

    if os.path.isdir(target_path):
        shutil.rmtree(target_path)
    elif os.path.lexists(target_path):
        os.unlink(target_path)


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
        raise RuntimeError(f"command timed out after {timeout}s: {' '.join(cmd)}") from exc
    return proc.returncode, proc.stdout, proc.stderr


def _run_cmd(runner, cmd, cwd=None):
    """Call runner with (cmd) or (cmd, cwd=cwd) compatible with injected test runners."""
    if cwd is None:
        return runner(cmd)
    return runner(cmd, cwd=cwd)


def remove_git_remotes(repo_dir, runner=default_command_runner):
    """Remove every configured git remote inside a standalone repository copy.

    Refuses linked git worktrees (where .git is a file) and symlinked .git
    entries so git config mutations can never reach an external repository.
    """
    dot_git = os.path.join(repo_dir, ".git")
    if not os.path.lexists(dot_git):
        return
    if os.path.islink(dot_git) or not os.path.isdir(dot_git):
        raise ValueError(
            f"refusing to edit git remotes: {dot_git} is not a standalone .git directory"
        )
    if not _path_is_within(repo_dir, dot_git):
        raise ValueError(f"refusing to edit git remotes outside {repo_dir}: {dot_git}")

    code, stdout, stderr = _run_cmd(runner, ["git", "-C", repo_dir, "remote"])
    if code != 0:
        raise RuntimeError(f"git remote listing failed in {repo_dir}: {stderr.strip()}")
    for remote in [line.strip() for line in stdout.splitlines() if line.strip()]:
        rc, _, err = _run_cmd(runner, ["git", "-C", repo_dir, "remote", "remove", remote])
        if rc != 0:
            raise RuntimeError(f"git remote remove {remote} failed in {repo_dir}: {err.strip()}")


def is_sensitive_filename(rel_path):
    """Return True if a path's basename matches conservative sensitive-file rules."""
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


def find_excluded_sensitive_files(src_dir):
    """Find sensitive files under src_dir that should be excluded from copies.

    In a standalone Git repository, excludes every file matching
    is_sensitive_filename() that Git reports as ignored (`git check-ignore`).
    Outside Git (or if git check-ignore cannot run), conservatively excludes
    every file matching is_sensitive_filename(). Never opens or reads any
    sensitive file's contents.
    """
    candidates = []
    for dirpath, dirnames, filenames in os.walk(src_dir, followlinks=False):
        rel_dir = os.path.relpath(dirpath, src_dir)
        # Never descend into .git or .aoci metadata directories.
        dirnames[:] = [
            d for d in dirnames
            if not (rel_dir == "." and d in (".git", ".aoci"))
            and not os.path.islink(os.path.join(dirpath, d))
        ]
        for fname in filenames:
            rel = fname if rel_dir == "." else os.path.join(rel_dir, fname)
            rel_posix = rel.replace("\\", "/")
            if is_sensitive_filename(rel_posix):
                candidates.append(rel_posix)

    if not candidates:
        return set()

    dot_git = os.path.join(src_dir, ".git")
    if os.path.isdir(dot_git) and not os.path.islink(dot_git):
        payload = ("\0".join(candidates) + "\0").encode("utf-8")
        try:
            proc = subprocess.run(
                ["git", "-C", src_dir, "check-ignore", "--stdin", "-z"],
                input=payload,
                capture_output=True,
                timeout=DEFAULT_COMMAND_TIMEOUT_SECONDS,
            )
            if proc.returncode in (0, 1):
                ignored = {
                    item.decode("utf-8", errors="replace").replace("\\", "/")
                    for item in proc.stdout.split(b"\0")
                    if item
                }
                return ignored
        except (OSError, subprocess.SubprocessError):
            pass

    # Non-git directory or git check-ignore failed: conservatively exclude all.
    return set(candidates)


def _copytree_excluding(src_dir, dst_dir, excluded_relpaths):
    """Copy src_dir to dst_dir preserving symlinks while skipping excluded_relpaths."""
    ignore_fn = None
    if excluded_relpaths:
        def ignore_fn(current_dir, names):
            rel_dir = os.path.relpath(current_dir, src_dir)
            ignored = []
            for name in names:
                rel = name if rel_dir == "." else os.path.join(rel_dir, name)
                if rel.replace("\\", "/") in excluded_relpaths:
                    ignored.append(name)
            return ignored

    shutil.copytree(src_dir, dst_dir, symlinks=True, ignore=ignore_fn)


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


def _unlink_or_rmtree(path):
    """Remove path safely: never follow a symlink to a directory."""
    if os.path.islink(path):
        os.unlink(path)
    elif os.path.isdir(path):
        shutil.rmtree(path)
    elif os.path.lexists(path):
        os.unlink(path)


def clean_aoci_assets(repo_dir, runner=default_command_runner):
    """Remove pre-existing AOCI assets so first-build starts from a clean slate.

    Never writes through symlinks; symlinks inside the isolated copy are
    unlinked without modifying their external targets.
    """
    removed = []

    aoci_dir = os.path.join(repo_dir, ".aoci")
    if os.path.lexists(aoci_dir):
        _unlink_or_rmtree(aoci_dir)
        removed.append(".aoci")

    patterns = (
        "aoci.txt",
        "aoci.*.txt",
        ".mcp.json",
        ".mcp.json.backup.*",
        "opencode.json",
    )
    for pattern in patterns:
        for match in sorted(glob.glob(os.path.join(repo_dir, pattern))):
            _unlink_or_rmtree(match)
            removed.append(os.path.basename(match))

    nested_paths = (
        ".pi/mcp.json",
        ".codex/config.toml",
        ".claude/settings.json",
        ".agents/plugins/aoci",
    )
    for rel in nested_paths:
        # Check parent dirs are not symlinks before descending into nested files.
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

    agents_path = os.path.join(repo_dir, "AGENTS.md")
    if os.path.islink(agents_path):
        # Never follow a symlink when stripping AOCI blocks; unlink inside the copy only.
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

    # If the source repo tracked AOCI files, commit their removal on the
    # isolated clone (with --no-verify to bypass global hooks) so the host
    # session begins with a clean git status.
    dot_git = os.path.join(repo_dir, ".git")
    if removed and os.path.isdir(dot_git) and not os.path.islink(dot_git):
        rc, status_out, _ = _run_cmd(runner, ["git", "-C", repo_dir, "status", "--porcelain"])
        if rc == 0 and status_out.strip():
            rc_add, _, err_add = _run_cmd(runner, ["git", "-C", repo_dir, "add", "-A"])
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
            )
            if rc_ci != 0:
                raise RuntimeError(f"git commit failed during first-build cleanup: {err_ci.strip()}")

    return removed


def sanitize_identifier(label):
    """Build a collision-free lowercase kebab-case identifier from label."""
    slug = re.sub(r"[^a-z0-9-]+", "-", label.lower()).strip("-") or "run"
    digest = hashlib.sha256(label.encode("utf-8")).hexdigest()[:6]
    return f"{slug}-{digest}"


def stage_agy_workspace_plugin(repo_dir, kit_binary, label):
    """Stage AGY workspace plugin files under <repo>/.agents/plugins/aoci/.

    These generated files are test-preparation artifacts created by hosttest.py
    only for isolated Google Antigravity (AGY) host tests; they are not an AOCI
    product feature. Refuses to write through any symlink component.
    """
    unique_name = f"aoci-hosttest-{sanitize_identifier(label)}"
    plugin_dir = assert_no_symlink_components_under(repo_dir, ".agents/plugins/aoci")
    os.makedirs(plugin_dir, exist_ok=True)

    plugin_json_path = assert_no_symlink_components_under(repo_dir, ".agents/plugins/aoci/plugin.json")
    mcp_config_path = assert_no_symlink_components_under(repo_dir, ".agents/plugins/aoci/mcp_config.json")

    plugin_manifest = {
        "name": unique_name,
        "description": (
            "Test-preparation workspace plugin generated by scripts/blackbox/hosttest.py "
            "for an isolated AGY real-host test (not an AOCI product feature)."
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

    # Exclude the harness-generated plugin directory locally inside the isolated
    # clone so git status and AOCI scan do not treat it as a business file.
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
    }


def _strip_json_mcp_aoci(path, container_key):
    """Remove 'aoci' from a JSON MCP config file so `aoci init` rewrites it cleanly.

    Returns True if an 'aoci' entry was present (and removed). Deletes the file
    if removing 'aoci' leaves no other top-level config or servers.
    """
    with open(path, encoding="utf-8", errors="replace") as fh:
        raw = fh.read()
    try:
        doc = json.loads(raw)
    except ValueError:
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


def _strip_claude_aoci_hooks(path):
    """Remove AOCI hook entries from .claude/settings.json. Returns True if found."""
    with open(path, encoding="utf-8", errors="replace") as fh:
        raw = fh.read()
    try:
        doc = json.loads(raw)
    except ValueError:
        return "aoci" in raw
    if not isinstance(doc, dict):
        return False
    hooks = doc.get("hooks")
    if not isinstance(hooks, dict):
        return False
    found = False
    for event_name in list(hooks.keys()):
        entries = hooks.get(event_name)
        if not isinstance(entries, list):
            continue
        kept = []
        for entry in entries:
            serialized = json.dumps(entry, ensure_ascii=False)
            if "aoci" in serialized and ("pretool" in serialized or "hook" in serialized):
                found = True
                continue
            kept.append(entry)
        if kept:
            hooks[event_name] = kept
        else:
            del hooks[event_name]
    if not found:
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


def _strip_codex_aoci_config(path):
    """Remove [mcp_servers.aoci] block from .codex/config.toml. Returns (mcp_found, hook_found)."""
    with open(path, encoding="utf-8", errors="replace") as fh:
        lines = fh.readlines()
    out = []
    in_aoci_section = False
    mcp_found = False
    hook_found = False
    for line in lines:
        stripped = line.strip()
        if stripped.startswith("[") and stripped.endswith("]"):
            sec = stripped[1:-1].strip()
            if sec == "mcp_servers.aoci" or sec.startswith("mcp_servers.aoci."):
                in_aoci_section = True
                mcp_found = True
                continue
            in_aoci_section = False
        if in_aoci_section:
            continue
        if "aoci" in stripped and "hook" in stripped:
            hook_found = True
        out.append(line)
    if not mcp_found:
        return False, hook_found
    remaining = "".join(out)
    if not remaining.strip():
        os.unlink(path)
    else:
        with open(path, "w", encoding="utf-8") as fh:
            fh.write(remaining)
    return True, hook_found


def rebind_day2_host_configs(repo_dir, source_dir, kit_binary, host, runner=default_command_runner):
    """Rebind AOCI host integration configs in a day2 copy to repo_dir and kit_binary.

    Uses the staged kit binary (`aoci --repo <copy> init --agent <agent>`) after
    removing the old `aoci` entry so `init` regenerates the binding cleanly
    without modifying the index, Baseline, or locale. Finishes with a strict
    self-check ensuring no host config file still references source_dir.
    """
    rebound = []
    agents_to_init = []  # list of (agent, with_hooks)

    claude_mcp = os.path.join(repo_dir, ".mcp.json")
    claude_settings = os.path.join(repo_dir, ".claude", "settings.json")
    claude_had_mcp = False
    claude_had_hooks = False
    if os.path.lexists(claude_mcp):
        assert_no_symlink_components_under(repo_dir, ".mcp.json")
        if os.path.isfile(claude_mcp):
            claude_had_mcp = _strip_json_mcp_aoci(claude_mcp, "mcpServers")
    if os.path.lexists(claude_settings):
        assert_no_symlink_components_under(repo_dir, ".claude/settings.json")
        if os.path.isfile(claude_settings):
            claude_had_hooks = _strip_claude_aoci_hooks(claude_settings)
    if claude_had_mcp or claude_had_hooks:
        agents_to_init.append(("claude", claude_had_hooks))

    pi_mcp = os.path.join(repo_dir, ".pi", "mcp.json")
    if os.path.lexists(pi_mcp):
        assert_no_symlink_components_under(repo_dir, ".pi/mcp.json")
        if os.path.isfile(pi_mcp) and _strip_json_mcp_aoci(pi_mcp, "mcpServers"):
            agents_to_init.append(("pi", False))

    opencode_cfg = os.path.join(repo_dir, "opencode.json")
    if os.path.lexists(opencode_cfg):
        assert_no_symlink_components_under(repo_dir, "opencode.json")
        if os.path.isfile(opencode_cfg) and _strip_json_mcp_aoci(opencode_cfg, "mcp"):
            agents_to_init.append(("opencode", False))

    codex_cfg = os.path.join(repo_dir, ".codex", "config.toml")
    if os.path.lexists(codex_cfg):
        assert_no_symlink_components_under(repo_dir, ".codex/config.toml")
        if os.path.isfile(codex_cfg):
            had_codex_mcp, had_codex_hooks = _strip_codex_aoci_config(codex_cfg)
            if had_codex_mcp or had_codex_hooks:
                agents_to_init.append(("codex", had_codex_hooks))

    # If --host=claude and source happened to carry an old AGY harness plugin, remove it
    # so it cannot retain stale paths to source_dir (never traversing symlinked parents).
    if host != "agy":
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

    for agent, with_hooks in agents_to_init:
        cmd = [os.path.abspath(kit_binary), "--repo", os.path.abspath(repo_dir), "init", "--agent", agent]
        if with_hooks:
            cmd.append("--hooks")
        rc, stdout, stderr = _run_cmd(runner, cmd)
        if rc != 0:
            detail = (stderr or stdout or "").strip()[:300]
            raise RuntimeError(
                f"day2 host config rebind failed running {' '.join(cmd)} (exit {rc}): {detail}"
            )
        rebound.append(f"init:{agent}" + ("+hooks" if with_hooks else ""))

    return rebound


def verify_no_source_paths_in_host_configs(repo_dir, source_dir):
    """Self-check that no host config in repo_dir still references source_dir."""
    needles = set()
    for candidate in (source_dir, os.path.abspath(source_dir), os.path.realpath(source_dir)):
        if candidate:
            needles.add(candidate)
            needles.add(candidate.replace("\\", "/"))

    checked = []
    leaks = []
    for rel in HOST_CONFIG_RELPATHS:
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
        if not os.path.isfile(full):
            continue
        checked.append(rel)
        with open(full, encoding="utf-8", errors="replace") as fh:
            content = fh.read()
        for needle in sorted(needles):
            if needle in content:
                leaks.append(f"{rel} (contains source path {needle!r})")
                break

    if leaks:
        raise RuntimeError(
            "day2 host-config self-check failed; isolated copy still references source repository: "
            + "; ".join(leaks)
        )
    return checked


def record_ledger_baseline(repo_dir, kit_dir, scenario, label):
    """Snapshot .aoci/ledger.jsonl offset, line count, and last timestamp into kit_dir."""
    ledger_path = os.path.join(repo_dir, ".aoci", "ledger.jsonl")
    present = os.path.isfile(ledger_path) and not os.path.islink(ledger_path)
    byte_offset = 0
    line_count = 0
    last_event_ts = ""
    if present:
        with open(ledger_path, "rb") as fh:
            raw = fh.read()
        byte_offset = len(raw)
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

    baseline = {
        "version": LEDGER_BASELINE_VERSION,
        "scenario": scenario,
        "label": label,
        "repo_dir": os.path.abspath(repo_dir),
        "ledger_present": present,
        "byte_offset": byte_offset,
        "line_count": line_count,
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
    kit_binary,
    kit_readme,
    report_path,
    host="claude",
    focus_items=None,
    task_text=None,
    database_note=None,
):
    """Render the real-host task sheet in en-US or zh-CN."""
    focus_list = [item.strip() for item in (focus_items or []) if item and item.strip()]
    has_task_text = bool(task_text is not None and task_text.strip())
    result_schema_json = json.dumps(RESULT_TEMPLATE, indent=2, ensure_ascii=False)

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
        if host == "agy":
            lines.append(
                "- 测试准备脚本已在工作区预置 `.agents/plugins/aoci/{plugin.json,mcp_config.json}`"
                "（仅供本次 Google Antigravity (AGY) 宿主加载 MCP，不属于业务文件）"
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
            lines.extend([
                "",
                "## 数据库连接说明",
                "",
                database_note.rstrip("\r\n"),
            ])

        lines.extend(["", "## 场景步骤", ""])
        if scenario == "first-build":
            lines.append("1. 阅读随附 README，按普通首次使用用户的流程完成 `init` 与 `scan`。")
            if host == "agy":
                lines.append("2. 若当前 AGY 会话尚未看到 AOCI MCP 工具，停下来请用户以本目录为工作区**新开一个 AGY 会话**（新开会话才会加载 `.agents/plugins/aoci` 中的 MCP 服务）。")
            else:
                lines.append("2. 如需要加载 MCP 工具，停下来请用户重启/重载会话并批准 MCP 服务。")
            if database_note is not None:
                lines.append("3. 按上方数据库说明声明数据源、采集只读快照并接受 Evidence，再完成代码条目与数据库条目撰写直至对齐。")
                next_num = 4
            else:
                lines.append("3. 通过 `aoci_rules`、`aoci_maintain`、`aoci_update_entry` 真实撰写全部索引条目直至治理对齐。")
                next_num = 4
            lines.extend([
                f"{next_num}. 对齐后执行一次完整 `aoci_overview`（逐块跟随 `next_cursor`）并提交认证。",
                f"{next_num + 1}. 最终运行 `aoci verify` 与 `aoci check` 验证对齐状态。",
            ])
        else:
            lines.append("1. 确认当前仓库已有 AOCI 索引，按 `AGENTS.md` 与 `aoci_rules` / `aoci_overview` 恢复完整仓库认知。")
            if has_task_text:
                lines.append("2. 完成下方指定的业务任务改动（保持改动聚焦在任务范围内）。")
            else:
                lines.append("2. 若用户已指定业务改动则按要求完成；若未指定具体业务改动，则先向用户确认业务任务再执行改动。")
            lines.extend([
                "3. 业务改动达到最终稳定状态后，调用 `aoci_maintain` 与 `aoci_update_entry` 完成增量认知维护直至对齐。",
                "4. 最终运行 `aoci verify` 与 `aoci check` 验证对齐状态。",
            ])

        if has_task_text:
            lines.extend([
                "",
                "### 业务任务内容",
                "",
                task_text.rstrip("\r\n"),
            ])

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

    # en-US template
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
    if host == "agy":
        lines.append(
            "- Pre-staged Google Antigravity (AGY) workspace plugin `.agents/plugins/aoci/{plugin.json,mcp_config.json}` "
            "(test-preparation harness artifact for MCP loading, not a business file)"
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
        lines.extend([
            "",
            "## Database Connection Note",
            "",
            database_note.rstrip("\r\n"),
        ])

    lines.extend(["", "## Scenario Steps", ""])
    if scenario == "first-build":
        lines.append("1. Read the accompanying README and run `init` and `scan` as a first-time user.")
        if host == "agy":
            lines.append("2. If AOCI MCP tools are not visible in this AGY session, stop and ask the user to open a **new AGY conversation** in this directory so AGY loads `.agents/plugins/aoci`.")
        else:
            lines.append("2. If MCP tools are not yet loaded, stop and ask the user to restart/reload the session and approve the MCP server.")
        if database_note is not None:
            lines.append("3. Follow the database note above to register the source, take a read-only snapshot, accept Evidence, and author both code and database entries until aligned.")
            next_num = 4
        else:
            lines.append("3. Use `aoci_rules`, `aoci_maintain`, and `aoci_update_entry` to author all entries from real source until aligned.")
            next_num = 4
        lines.extend([
            f"{next_num}. Once aligned, run a complete `aoci_overview` (following every `next_cursor`) and submit attestation.",
            f"{next_num + 1}. Finish with `aoci verify` and `aoci check` to confirm alignment.",
        ])
    else:
        lines.append("1. Confirm the existing AOCI index and restore complete repository cognition via `aoci_rules` and `aoci_overview` as guided by `AGENTS.md`.")
        if has_task_text:
            lines.append("2. Complete the business task described below without editing unrelated files.")
        else:
            lines.append("2. Confirm the requested business change with the user if not already provided, then apply it without editing unrelated files.")
        lines.extend([
            "3. After the business edits reach their final stable state, run `aoci_maintain` and `aoci_update_entry` until governance is aligned.",
            "4. Finish with `aoci verify` and `aoci check` to confirm alignment.",
        ])

    if has_task_text:
        lines.extend([
            "",
            "### Business Task",
            "",
            task_text.rstrip("\r\n"),
        ])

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
    binary,
    readme,
    scenario,
    work,
    locale="en-US",
    host="claude",
    dir_name=None,
    replace=False,
    focus=None,
    task_file=None,
    database_note_file=None,
    runner=default_command_runner,
):
    """Prepare an isolated repository copy, release kit, baseline, and task sheet."""
    validate_label(label)
    effective_dir_name = label if dir_name is None else validate_name(dir_name, "--dir-name")
    if scenario not in ("first-build", "day2"):
        raise ValueError(f"unsupported scenario: {scenario!r}")
    if locale not in ("en-US", "zh-CN"):
        raise ValueError(f"unsupported locale: {locale!r}")
    if host not in SUPPORTED_HOSTS:
        raise ValueError(f"unsupported host: {host!r}")

    source_dir = os.path.abspath(os.path.expanduser(source))
    binary_src = os.path.abspath(os.path.expanduser(binary))
    readme_src = os.path.abspath(os.path.expanduser(readme))
    work_dir = os.path.abspath(os.path.expanduser(work))

    if not os.path.isdir(source_dir):
        raise FileNotFoundError(f"--source directory does not exist: {source_dir}")
    if not os.path.isfile(binary_src):
        raise FileNotFoundError(f"--binary file does not exist: {binary_src}")
    if not os.path.isfile(readme_src):
        raise FileNotFoundError(f"--readme file does not exist: {readme_src}")

    assert_disjoint_work_and_source(source_dir, work_dir)

    # Validate git repository shape BEFORE creating any output directories.
    src_dot_git = os.path.join(source_dir, ".git")
    if scenario == "first-build":
        if not os.path.exists(src_dot_git):
            raise ValueError(f"first-build requires --source to be a git repository: {source_dir}")
    else:
        if os.path.lexists(src_dot_git) and (os.path.islink(src_dot_git) or not os.path.isdir(src_dot_git)):
            raise ValueError(
                f"day2 requires a standalone repository directory, not a linked git worktree or symlinked .git: {source_dir}"
            )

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

    repo_dir = os.path.join(work_dir, effective_dir_name)
    kit_dir = os.path.join(work_dir, f"{label}-kit")
    task_path = os.path.join(work_dir, f"task-{label}.md")
    report_path = os.path.join(work_dir, f"report-{label}.md")

    # Refuse collisions between repo_dir and kit/task/report paths.
    for other_name, other_path in (
        ("kit directory", kit_dir),
        ("task sheet", task_path),
        ("report path", report_path),
    ):
        if os.path.normcase(os.path.abspath(repo_dir)) == os.path.normcase(os.path.abspath(other_path)):
            raise ValueError(f"--dir-name {effective_dir_name!r} collides with {other_name} ({other_path})")

    # Check existence of repo_dir, kit_dir, and task_path up front so we never
    # overwrite another run's files or leave half-created artifacts.
    existing_targets = [p for p in (repo_dir, kit_dir, task_path) if os.path.lexists(p)]
    if existing_targets:
        if not replace:
            raise FileExistsError(
                "target path(s) already exist: "
                + ", ".join(existing_targets)
                + " (pass --replace to overwrite)"
            )
        for target in existing_targets:
            safe_remove_replace_target(work_dir, target)

    os.makedirs(work_dir, exist_ok=True)
    os.makedirs(kit_dir, exist_ok=True)

    kit_binary = os.path.join(kit_dir, os.path.basename(binary_src))
    kit_readme = os.path.join(kit_dir, os.path.basename(readme_src))
    shutil.copy2(binary_src, kit_binary)
    shutil.copy2(readme_src, kit_readme)

    cleaned_assets = []
    excluded_sensitive = []
    rebound_host_configs = []
    checked_host_configs = []

    if scenario == "first-build":
        rc, _, stderr = _run_cmd(runner, ["git", "clone", "--no-hardlinks", source_dir, repo_dir])
        if rc != 0:
            shutil.rmtree(kit_dir, ignore_errors=True)
            raise RuntimeError(f"git clone --no-hardlinks failed: {stderr.strip()}")
        remove_git_remotes(repo_dir, runner=runner)
        cleaned_assets = clean_aoci_assets(repo_dir, runner=runner)
    else:
        excluded_set = find_excluded_sensitive_files(source_dir)
        excluded_sensitive = sorted(excluded_set)
        _copytree_excluding(source_dir, repo_dir, excluded_set)
        remove_git_remotes(repo_dir, runner=runner)

    agy_plugin = None
    if host == "agy":
        agy_plugin = stage_agy_workspace_plugin(repo_dir, kit_binary, label)

    if scenario == "day2":
        rebound_host_configs = rebind_day2_host_configs(
            repo_dir, source_dir, kit_binary, host, runner=runner
        )
        checked_host_configs = verify_no_source_paths_in_host_configs(repo_dir, source_dir)

    baseline_path, ledger_baseline = record_ledger_baseline(repo_dir, kit_dir, scenario, label)

    task_content = render_task_sheet(
        label=label,
        scenario=scenario,
        locale=locale,
        repo_dir=repo_dir,
        kit_binary=kit_binary,
        kit_readme=kit_readme,
        report_path=report_path,
        host=host,
        focus_items=focus,
        task_text=task_text,
        database_note=database_note,
    )
    with open(task_path, "w", encoding="utf-8") as fh:
        fh.write(task_content)

    return {
        "host": host,
        "repo_dir": repo_dir,
        "kit_dir": kit_dir,
        "kit_binary": kit_binary,
        "kit_readme": kit_readme,
        "task_path": task_path,
        "report_path": report_path,
        "ledger_baseline_path": baseline_path,
        "ledger_baseline": ledger_baseline,
        "cleaned_assets": cleaned_assets,
        "excluded_sensitive_files": excluded_sensitive,
        "rebound_host_configs": rebound_host_configs,
        "checked_host_configs": checked_host_configs,
        "agy_plugin": agy_plugin,
        "starter_prompt": build_starter_prompt(locale, task_path),
    }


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


def _discover_ledger_baseline(repo_dir, report_path, explicit_baseline=None):
    """Locate and load ledger-baseline.json if explicit or adjacent to report/repo."""
    candidates = []
    if explicit_baseline:
        p = os.path.abspath(os.path.expanduser(explicit_baseline))
        if not os.path.isfile(p):
            raise FileNotFoundError(f"--baseline file does not exist: {p}")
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

    for path in candidates:
        if os.path.isfile(path):
            with open(path, encoding="utf-8") as fh:
                doc = json.load(fh)
            if not isinstance(doc, dict) or doc.get("version") != LEDGER_BASELINE_VERSION:
                raise ValueError(f"invalid ledger baseline file: {path}")
            return path, doc
    return None, None


def _valid_metric(value):
    return value is None or (type(value) is int and value >= 0)


def _percentile(values, share):
    ordered = sorted(values)
    return ordered[min(len(ordered) - 1, int(len(ordered) * share))]


def summarize_ledger(repo_dir, baseline_doc=None, baseline_path=None):
    """Read objective timings and counts from <repo>/.aoci/ledger.jsonl after baseline."""
    path = os.path.join(repo_dir, ".aoci", "ledger.jsonl")
    baseline_info = {
        "applied": False,
        "source": baseline_path,
        "byte_offset": 0,
        "line_count": 0,
        "last_event_ts": "",
    }
    if isinstance(baseline_doc, dict):
        baseline_info["applied"] = True
        baseline_info["byte_offset"] = (
            baseline_doc["byte_offset"] if type(baseline_doc.get("byte_offset")) is int else 0
        )
        baseline_info["line_count"] = (
            baseline_doc["line_count"] if type(baseline_doc.get("line_count")) is int else 0
        )
        if isinstance(baseline_doc.get("last_event_ts"), str):
            baseline_info["last_event_ts"] = baseline_doc["last_event_ts"]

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
        return empty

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
    chain_chunk_counts = {}
    attestation_result = None

    with open(path, "rb") as fh:
        raw_bytes = fh.read()

    offset = baseline_info["byte_offset"] if baseline_info["applied"] else 0
    if offset > len(raw_bytes):
        baseline_info["truncated_warning"] = (
            f"ledger size ({len(raw_bytes)}B) is smaller than baseline byte_offset ({offset}B); reading from 0"
        )
        offset = 0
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
                if mode in ("chunked_delta", "delta"):
                    overview_delta_events += 1
                else:
                    overview_chunk_events += 1
                chain_id = event.get("delivery_chain_id")
                chunk_count = event.get("chunk_count")
                if isinstance(chain_id, str) and chain_id:
                    last_chain_id = chain_id
                    chain_chunk_counts[chain_id] = chain_chunk_counts.get(chain_id, 0) + 1
                    if type(chunk_count) is int and chunk_count > 0:
                        last_chain_chunks = chunk_count
                    else:
                        last_chain_chunks = chain_chunk_counts[chain_id]
                elif type(chunk_count) is int and chunk_count > 0:
                    last_chain_chunks = chunk_count
                elif mode in ("full", "delta"):
                    last_chain_chunks = 1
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
    for op in sorted(op_counts):
        entry = {"count": op_counts[op]}
        durations = op_durations.get(op)
        if durations:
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
        "operations": operations,
        "overview": {
            "chunk_events": overview_chunk_events,
            "delta_events": overview_delta_events,
            "last_chain_id": last_chain_id,
            "last_chain_chunks": last_chain_chunks,
            "max_chunk_count": overview_max_chunk_count,
            "attestation_result": attestation_result,
            "challenge_passed": challenge_passed,
        },
    }
    if skipped:
        summary["unreadable_lines"] = skipped
    return summary


def _run_aoci_json(binary, repo_dir, subcommand, runner=default_command_runner):
    cmd = [binary, "--repo", repo_dir, subcommand, "--json"]
    rc, stdout, stderr = _run_cmd(runner, cmd)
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
    return rc, payload, parse_error, stderr.strip()


def _summarize_verify(rc, payload, parse_error, stderr):
    result = {
        "exit_code": rc,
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

    e_scale = payload.get("e_scale") if isinstance(payload.get("e_scale"), dict) else {}
    if type(e_scale.get("mismatched")) is int:
        result["e_scale_mismatched"] = e_scale["mismatched"]

    return result


def _summarize_check(rc, payload, parse_error, stderr):
    result = {
        "exit_code": rc,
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
        if parse_error is None:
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
    """Extract top-level fenced blocks as (lang, body, closed) tuples.

    Strips a leading UTF-8 BOM and respects fence delimiter length so nested
    shorter fences (e.g. ```json inside ````markdown) stay literal inside the
    outer block and are not misparsed as standalone JSON blocks.
    """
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
                # CommonMark: backtick fence info string cannot contain backticks.
                if marker[0] == "`" and "`" in info:
                    continue
                fence_char = marker[0]
                fence_len = len(marker)
                fence_lang = info.lower()
                in_fence = True
                buf = []
        else:
            stripped = line.strip()
            if (
                len(stripped) >= fence_len
                and set(stripped) == {fence_char}
            ):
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
    placeholder_fields = (
        ("host", RESULT_TEMPLATE["host"]),
        ("model", RESULT_TEMPLATE["model"]),
        ("started_at", RESULT_TEMPLATE["started_at"]),
        ("ended_at", RESULT_TEMPLATE["ended_at"]),
    )
    for key, template_val in placeholder_fields:
        val = data.get(key)
        if isinstance(val, str) and (val == template_val or (val.startswith("<") and val.endswith(">"))):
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


def _validate_result_schema(data):
    """Return list of schema validation warnings for a parsed hosttest-result/v1 dict."""
    warnings = []
    required_types = {
        "host": str,
        "model": str,
        "started_at": str,
        "ended_at": str,
        "sessions": int,
        "human_interventions": list,
        "frictions": list,
        "overview": dict,
        "final": dict,
    }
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

    if isinstance(data.get("final"), dict):
        fin = data["final"]
        if "verify_aligned" not in fin or not isinstance(fin["verify_aligned"], bool):
            warnings.append("final.verify_aligned must be a boolean")
        if "check_passed" not in fin or not isinstance(fin["check_passed"], bool):
            warnings.append("final.check_passed must be a boolean")

    return warnings


def parse_report_result(report_path):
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
        is_candidate_lang = is_json_fence or lang == ""
        mentions_version = "hosttest-result/" in stripped
        if not is_candidate_lang:
            continue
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
        warnings = _validate_result_schema(chosen)
        status = "ok" if not warnings else "invalid_schema"
        error = None if not warnings else "; ".join(warnings)
        return chosen, {
            "status": status,
            "error": error,
            "warnings": warnings,
        }

    if template_matches:
        return template_matches[-1], {
            "status": "template_unfilled",
            "error": f"fenced {RESULT_VERSION} block still contains unfilled template placeholders",
            "warnings": ["replace placeholder strings such as <host name and version> and <model name>"],
        }

    if wrong_version_error:
        return None, {
            "status": "unsupported_version",
            "error": wrong_version_error,
            "warnings": [],
        }

    if unclosed_error:
        return None, {
            "status": "unclosed_fence",
            "error": unclosed_error,
            "warnings": [],
        }

    if broken_candidate_error:
        return None, {
            "status": "invalid_json",
            "error": broken_candidate_error,
            "warnings": [],
        }

    return None, {
        "status": "missing_result_block",
        "error": f"no fenced {RESULT_VERSION} JSON block found in {report_path}",
        "warnings": [],
    }


def compute_mismatches(measured, reported):
    """Compare measured facts against model-reported claims and list conflicts."""
    if not isinstance(reported, dict):
        return []
    mismatches = []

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
            "detail": "ledger last overview chain chunk count disagrees with reported overview.chunks",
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
    binary,
    previous=None,
    out=None,
    baseline=None,
    tmp_dir=None,
    runner=default_command_runner,
):
    """Collect measured ledger/CLI facts and reported results into hosttest-summary/v1."""
    repo_dir = os.path.abspath(os.path.expanduser(repo))
    report_path = os.path.abspath(os.path.expanduser(report))
    binary_path = os.path.abspath(os.path.expanduser(binary))

    if not os.path.isdir(repo_dir):
        raise FileNotFoundError(f"--repo directory does not exist: {repo_dir}")
    if runner is default_command_runner and not os.path.isfile(binary_path):
        raise FileNotFoundError(f"--binary file does not exist: {binary_path}")

    out_path = None
    if out:
        out_path = os.path.abspath(os.path.expanduser(out))
        if _path_is_within(repo_dir, out_path):
            raise ValueError(f"--out ({out_path}) must not be inside --repo ({repo_dir})")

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

    # Refuse symlinked .aoci, symlinked files under .aoci, or symlinked index assets
    # so CLI runs on a temporary copy can never write through to repo_dir.
    assert_no_aoci_symlinks(repo_dir)

    baseline_path, baseline_doc = _discover_ledger_baseline(repo_dir, report_path, explicit_baseline=baseline)
    audit_before = _snapshot_audit_guard(repo_dir)

    # Read ledger directly from repo_dir first (respecting any recorded baseline),
    # then copy repo_dir (excluding git-ignored sensitive files) into a disposable
    # temporary directory before running `aoci verify --json` and `aoci check --json`.
    ledger_summary = summarize_ledger(repo_dir, baseline_doc=baseline_doc, baseline_path=baseline_path)
    excluded_set = find_excluded_sensitive_files(repo_dir)
    excluded_sensitive = sorted(excluded_set)

    tmp_parent = os.path.abspath(os.path.expanduser(tmp_dir)) if tmp_dir else None
    if tmp_parent:
        os.makedirs(tmp_parent, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="aoci-hosttest-collect-", dir=tmp_parent) as td:
        tmp_repo = os.path.join(td, os.path.basename(repo_dir) or "repo")
        _copytree_excluding(repo_dir, tmp_repo, excluded_set)
        verify_rc, verify_payload, verify_err, verify_stderr = _run_aoci_json(
            binary_path, tmp_repo, "verify", runner=runner
        )
        check_rc, check_payload, check_err, check_stderr = _run_aoci_json(
            binary_path, tmp_repo, "check", runner=runner
        )

    audit_after = _snapshot_audit_guard(repo_dir)
    if audit_before != audit_after:
        raise RuntimeError(f"zero-write violation detected: .aoci state changed in {repo_dir}")

    measured = {
        "ledger": ledger_summary,
        "verify": _summarize_verify(verify_rc, verify_payload, verify_err, verify_stderr),
        "check": _summarize_check(check_rc, check_payload, check_err, check_stderr),
    }

    reported, report_parse = parse_report_result(report_path)
    mismatches = compute_mismatches(measured, reported)

    summary = {
        "version": SUMMARY_VERSION,
        "collected_at": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "repo": repo_dir,
        "report": report_path,
        "excluded_sensitive_files": excluded_sensitive,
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
    prep.add_argument("--label", required=True, help="Short unique run label ([A-Za-z0-9._-]+, not ending in -kit).")
    prep.add_argument("--binary", required=True, help="Path to release aoci binary.")
    prep.add_argument("--readme", required=True, help="Path to accompanying release README.")
    prep.add_argument("--scenario", required=True, choices=("first-build", "day2"), help="Test scenario.")
    prep.add_argument("--work", default="~/aoci-hosttest", help="Work directory (default: ~/aoci-hosttest).")
    prep.add_argument("--locale", default="en-US", choices=("en-US", "zh-CN"), help="Task sheet locale.")
    prep.add_argument(
        "--host",
        default="claude",
        choices=SUPPORTED_HOSTS,
        help="Target host type (default: claude; agy also stages a workspace plugin under .agents/plugins/aoci).",
    )
    prep.add_argument(
        "--dir-name",
        default=None,
        help="Directory name under --work for the isolated repository copy (defaults to --label).",
    )
    prep.add_argument(
        "--replace",
        action="store_true",
        help="Replace existing target path(s) after verifying each is a non-symlink strictly inside --work.",
    )
    prep.add_argument("--focus", action="append", default=[], help="Observation focus sentence (repeatable).")
    prep.add_argument("--task-file", default=None, help="Optional file containing scenario business task text.")
    prep.add_argument(
        "--database-note-file",
        default=None,
        help="Optional file containing database note text embedded verbatim (credentials are never read).",
    )

    col = sub.add_parser("collect", help="Collect measured ledger/CLI facts and reported results.")
    col.add_argument("--repo", required=True, help="Path to isolated repository copy.")
    col.add_argument("--report", required=True, help="Path to host markdown report.")
    col.add_argument("--binary", required=True, help="Path to aoci binary.")
    col.add_argument("--baseline", default=None, help="Optional ledger-baseline.json recorded by prepare.")
    col.add_argument("--tmp-dir", default=None, help="Optional parent directory for the disposable verify/check copy.")
    col.add_argument("--previous", default=None, help="Optional previous summary.json to diff against.")
    col.add_argument("--out", default=None, help="Optional output path for summary.json (must be outside --repo).")
    col.add_argument(
        "--strict",
        action="store_true",
        help="Exit non-zero if report parsing fails, mismatches exist, or verify/check is not aligned/ok.",
    )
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
                dir_name=args.dir_name,
                replace=args.replace,
                focus=args.focus,
                task_file=args.task_file,
                database_note_file=args.database_note_file,
            )
            print(f"Prepared real-host test ({args.scenario}, {args.locale}, host={args.host}):")
            print(f"  Session directory (MUST open here): {info['repo_dir']}")
            print(f"  Kit directory:                      {info['kit_dir']}")
            print(f"  Task sheet:                         {info['task_path']}")
            print(f"  Report path (outside repo):         {info['report_path']}")
            bl = info["ledger_baseline"]
            print(
                f"  Ledger baseline:                    {info['ledger_baseline_path']} "
                f"(lines={bl['line_count']}, bytes={bl['byte_offset']}, last_ts={bl['last_event_ts'] or '-'})"
            )
            if info["agy_plugin"]:
                print(
                    f"  AGY workspace plugin (test harness): {info['agy_plugin']['plugin_dir']} "
                    f"(server={info['agy_plugin']['server_name']})"
                )
            if info["cleaned_assets"]:
                print(f"  Cleaned pre-existing AOCI assets:   {', '.join(info['cleaned_assets'])}")
            if info["rebound_host_configs"]:
                print(f"  Rebound day2 host configs:          {', '.join(info['rebound_host_configs'])}")
            if info["checked_host_configs"]:
                print(f"  Host-config self-check passed:      {', '.join(info['checked_host_configs'])}")
            if info["excluded_sensitive_files"]:
                print(
                    f"  Excluded ignored sensitive files ({len(info['excluded_sensitive_files'])}): "
                    + ", ".join(info["excluded_sensitive_files"])
                )
            print("")
            print("Starter prompt to send to the host session:")
            print(info["starter_prompt"])
            return 0

        summary = collect_hosttest(
            repo=args.repo,
            report=args.report,
            binary=args.binary,
            previous=args.previous,
            out=args.out,
            baseline=args.baseline,
            tmp_dir=args.tmp_dir,
        )
        rp = summary["report_parse"]
        led = summary["measured"]["ledger"]
        ver = summary["measured"]["verify"]
        chk = summary["measured"]["check"]
        if args.out:
            print(f"Wrote {SUMMARY_VERSION} to {os.path.abspath(os.path.expanduser(args.out))}")
            bl = led["baseline"]
            if bl["applied"]:
                print(
                    f"Ledger baseline: lines={bl['line_count']} bytes={bl['byte_offset']} "
                    f"last_ts={bl['last_event_ts'] or '-'} (new_events={led['total_events']})"
                )
            if summary["excluded_sensitive_files"]:
                print(
                    f"Excluded ignored sensitive files from temp copy ({len(summary['excluded_sensitive_files'])}): "
                    + ", ".join(summary["excluded_sensitive_files"])
                )
            print(
                f"Measured: verify_aligned={ver['governance_aligned']} check_ok={chk['ok']} "
                f"entries={ver['total_entry_count']} volumes={ver['volume_count']} "
                f"maintain_calls={led['maintain_calls']} distinct_batches={led['maintain_distinct_batches']} "
                f"update_batches={led['update_batches']}"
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
            if summary["excluded_sensitive_files"]:
                print(
                    "[hosttest] excluded ignored sensitive files: "
                    + ", ".join(summary["excluded_sensitive_files"]),
                    file=sys.stderr,
                )
            if rp["status"] != "ok":
                print(f"[hosttest] report result block {rp['status']}: {rp['error']}", file=sys.stderr)
            if "diff_from_previous" in summary:
                for line in format_diff_lines(summary["diff_from_previous"]):
                    print(line, file=sys.stderr)

        if args.strict:
            if (
                rp["status"] != "ok"
                or bool(summary["mismatches"])
                or ver.get("governance_aligned") is not True
                or chk.get("ok") is not True
            ):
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

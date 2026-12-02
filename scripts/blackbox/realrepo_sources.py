"""Pinned source repository manifest loading, HEAD verification, and shallow fetch.

Shared by realrepo.py and perf_calls.py so real-repository release measurements
stay bound to recorded commits unless --allow-unpinned is passed explicitly.
"""
import json
import os
import shutil
import subprocess

HERE = os.path.dirname(os.path.abspath(__file__))
DEFAULT_MANIFEST_PATH = os.path.join(HERE, "realrepo-sources.json")


def load_sources_manifest(manifest_path=None):
    """Load the name -> {url, commit} source manifest."""
    path = manifest_path or DEFAULT_MANIFEST_PATH
    with open(path, encoding="utf-8") as fh:
        data = json.load(fh)
    if not isinstance(data, dict):
        raise RuntimeError(f"invalid source manifest {path}: expected JSON object")
    return data


def git_head_commit(repo_dir):
    """Return the resolved HEAD commit SHA of a local Git repository."""
    proc = subprocess.run(
        ["git", "-C", repo_dir, "rev-parse", "HEAD"],
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        check=False,
    )
    if getattr(proc, "returncode", 0) != 0:
        err = (getattr(proc, "stderr", "") or getattr(proc, "stdout", "") or "").strip()
        raise RuntimeError(f"git rev-parse HEAD failed in {repo_dir}: {err}")
    return (getattr(proc, "stdout", "") or "").strip()


def fetch_pinned_source(dest_dir, url, commit):
    """Shallow-fetch a single pinned commit into dest_dir using ambient env (incl. https_proxy)."""
    dest_dir = os.path.normpath(dest_dir)
    os.makedirs(os.path.dirname(os.path.abspath(dest_dir)), exist_ok=True)
    tmp_dir = dest_dir + ".fetching"
    shutil.rmtree(tmp_dir, ignore_errors=True)
    os.makedirs(tmp_dir, exist_ok=True)
    try:
        subprocess.run(["git", "-C", tmp_dir, "init", "-q"], check=True)
        subprocess.run(["git", "-C", tmp_dir, "remote", "add", "origin", url], check=True)
        subprocess.run(["git", "-C", tmp_dir, "fetch", "--depth", "1", "origin", commit], check=True)
        subprocess.run(["git", "-C", tmp_dir, "checkout", "-q", "--detach", "FETCH_HEAD"], check=True)
        actual = git_head_commit(tmp_dir)
        if actual != commit:
            raise RuntimeError(f"fetched commit {actual} does not match pinned {commit} from {url}")
        shutil.move(tmp_dir, dest_dir)
    except Exception:
        shutil.rmtree(tmp_dir, ignore_errors=True)
        raise


def resolve_source_repo(
    name_or_path,
    sources_dir=None,
    fetch=False,
    allow_unpinned=False,
    manifest_path=None,
    fetcher=None,
):
    """Resolve, optionally fetch, and verify a real-repository source clone.

    Returns a dict: {name, source, source_commit, pinned_commit, unpinned}.
    """
    manifest = load_sources_manifest(manifest_path)
    src_root = sources_dir or os.environ.get("AOCI_REALREPO_SOURCES") or os.path.expanduser("~/aoci-demo-cand")

    if os.path.isdir(os.path.join(name_or_path, ".git")):
        src = os.path.abspath(name_or_path)
        name = os.path.basename(src.rstrip("/\\"))
    else:
        name = name_or_path
        src = os.path.join(src_root, name)

    pin = manifest.get(name)
    pinned_commit = pin.get("commit") if isinstance(pin, dict) else None
    pinned_url = pin.get("url") if isinstance(pin, dict) else None

    if not os.path.isdir(os.path.join(src, ".git")):
        if fetch and pinned_url and pinned_commit:
            if os.path.exists(src):
                raise RuntimeError(f"target exists but is not a git repository: {src}")
            (fetcher or fetch_pinned_source)(src, pinned_url, pinned_commit)
        elif pinned_url and pinned_commit:
            raise RuntimeError(
                f"source repository not found: {src} (pinned in realrepo-sources.json; pass --fetch to shallow-clone {pinned_url} @ {pinned_commit[:12]})"
            )
        else:
            raise RuntimeError(f"not a git repository: {src}")

    actual_commit = git_head_commit(src)
    if pinned_commit:
        if actual_commit != pinned_commit:
            if not allow_unpinned:
                raise RuntimeError(
                    f"source {name} HEAD {actual_commit} does not match pinned commit {pinned_commit} "
                    f"in realrepo-sources.json (pass --allow-unpinned to proceed anyway)"
                )
            unpinned = True
        else:
            unpinned = False
    else:
        unpinned = True

    return {
        "name": name,
        "source": src,
        "source_commit": actual_commit,
        "pinned_commit": pinned_commit,
        "unpinned": unpinned,
    }

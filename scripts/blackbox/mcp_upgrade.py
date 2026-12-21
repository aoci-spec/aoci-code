#!/usr/bin/env python3
"""AOCI upgrade-axis harness — a repository written by a previously released
binary must stay governable by the binary under test.

升级轴回归（每个已发布版本 80 项检查）：用**旧的已发布二进制**建仓、扫描、授权到
aligned,再让被测二进制跑上去,断言身份不变、不索要 Scope Change、不改写正式资产。
十种仓库形状各跑一遍: 两种 config 形状解析的是不同的预算 preimage, 两种路径形状
(根路径含空格 / 某个路径段以 "(" 开头)承载的是旧读法截断出来的两种段根, 一种
嵌套 worktree 形状(在 <repo>/.worktrees/wt 里建的索引合回主检出后从主检出读, #77),
一种在途批次形状, 一种旧版目录排除形状, 两种 git 忽略目录形状(被用户规则拉进索引的 gen/api.go; 几百个
文件的 node_modules 加一个被 observe 规则观察的 out/ 文件, #97), 以及一种降级形状
(被测二进制建仓授权, 旧的已发布二进制去读: 只读面有界、要么对齐要么以具名机器状态拒绝、
不改写任何正式字节)。

Why this suite exists at all: the other three suites build every fixture with the
binary under test, so a preimage that changed between versions is invisible to
them by construction. `cognitionbudget.LegacyPolicy` is the worked example — its
literals look like defaults but every repository without a `cognition_budget`
block re-resolves them and compares the result against a `budget_policy_identity`
already stamped into its Baseline. Change them and every such repository demands
a Scope Change from the upgrade alone. Nothing in conformance, scenarios, or
lifecycle can see that, because all three mint their Baseline with the new binary.

Two config shapes are required, and the second one is the whole point. Every
released `aoci init` writes an explicit `cognition_budget` block, so a fixture
built only by `init` never resolves LegacyPolicy at all and stays green while
LegacyPolicy is being broken — this suite was verified against a deliberately
un-frozen binary and, with the `init` shape alone, missed it completely. The
`nobudget` shape removes that block before `scan`, reproducing every repository
created before the block existed and the state `config.MutateManagedScope` still
produces today, and it is what actually turns red: scope_change_required=true,
governance blocked, from the upgrade alone.

The third shape, `spacedroot`, is the `init` shape in a directory whose path holds
a space. Until v0.1.0-rc13 a section header was read back only up to its first
space, so every such repository carries one full-spelled section and a family of
sections under the truncated root (#58). The reading was extended in rc14, and
that index is a persisted preimage like any other: the binary under test must
read it aligned in place, and what it then writes must keep a checkout at another
path aligned as well. The last check exercises exactly that for every shape: a
new source file in a directory whose name holds a space is authored with the
binary under test, and a copy of the repository at another path must verify
aligned. A writer that continued the full root instead of the spelling the index
already uses turns it red for `spacedroot` alone.

The fourth shape, `cutsegment`, puts the repository under a directory whose name
begins with "(". The truncation then falls on a directory boundary, so the
full-spelled first section lies *under* the truncated root instead of beside it,
and a reader that recognises the old writer only by a section outside that root
resolves root files as `(x)/repo/<file>` in every checkout while the origin stays
aligned. v0.1.0-rc13 read both sides aligned; a pre-release build of rc14 did
not, and the last check is what reports it.

The last two shapes put git-ignored directories under the released index (#97).
A released binary listed every file of an ignored directory one by one, and a
rule could pull such a file into the index or observe role; a later Safe
Inventory that collapses an ignored directory into one exclusion must not take
those objects away. `ignoredpull` ignores `gen/` and has a user rule index
`gen/**` before the released scan, so `gen/api.go` carries an Entry: the binary
under test must read it aligned with no orphan, and its own MCP Maintain and
update must then re-author a changed tracked file and the new one beside it.
`ignoredtree` ignores a `node_modules/` of a few hundred files and an `out/`
whose one file a user rule observes: collapsing the first must not move the
composite identity, and the second must stay observed.

`legacydirs` tracks root `build/` and nested `src/build/` and `src/vendor/`
before the released binary initializes the repository. Its persisted
any-depth exclusions must remain active after the upgrade (#104).

`downgrade` turns the axis around: the binary under test initializes and
authors the fixture, and the released binary is the one that reads it, over
the read-only CLI surface and an MCP Overview plus one Maintain. Every other
shape proves that a new binary governs an old repository; this one proves what
an old binary does with a new one, which is documented (docs/upgrading.md: a
repository initialized by rc20 needs rc20 on every machine, an older binary
answers scope_change_required) but was asserted nowhere. The released binary
must read the stamped identities back, answer every command with an ordinary
exit code and valid JSON, either align or refuse with a named machine state,
never crash, and rewrite no formal byte; the binary under test must then still
be aligned and able to grow. See DOWNGRADE_FLOOR for which side of the line
each release is expected on.

The published number is 80 checks *per released version* (8 per repository
shape), not a total: a total would change on every release and stop being a
property of this suite.

`--self` is the pre-tag step: the binary under test plays both roles of every
shape, labelled with the newest CHANGELOG version, with no download. A shape
premise that goes stale the moment the candidate is released (rc20's root list
turned `legacydirs` red on the first nightly after its tag, because nothing had
run the candidate as a released version before it) fails here first. `--recent
N` runs only the newest N releases, the layer a push to main gets in CI; the
nightly and a manual dispatch run the whole list.

Usage:  python3 scripts/blackbox/mcp_upgrade.py
        python3 scripts/blackbox/mcp_upgrade.py --versions v0.1.0-rc5,v0.1.0-rc7
        python3 scripts/blackbox/mcp_upgrade.py --recent 3
        python3 scripts/blackbox/mcp_upgrade.py --self
        python3 scripts/blackbox/mcp_upgrade.py --allow-offline
        python3 scripts/blackbox/mcp_upgrade.py --fetch v0.1.0-rc22   # cache one release, print its path
Env:    AOCI_REPO / AOCI_BIN override the repository and binary under test;
        AOCI_UPGRADE_CACHE overrides the downloaded-binary cache directory;
        AOCI_UPGRADE_SLUG overrides the owner/repo the releases are fetched from.
Requires: python3, git, network access to the release assets (cached after the
first run; `--self` needs none). Unlike conformance and scenarios this suite is
not a portable compatibility check: it asserts *this* project's own upgrade path.
"""
import argparse, hashlib, json, os, platform, re, shutil, subprocess, sys, tarfile
import tempfile, time, urllib.error, urllib.request, zipfile

from stdio_deadline import rpc_deadline
from stdio_capture import BoundedStderr, stderr_failure

# The suites print fixture output that may carry Chinese text; on a Windows
# runner the console codec is cp1252, so print the report as UTF-8 regardless.
for _stream in (sys.stdout, sys.stderr):
    if hasattr(_stream, "reconfigure"):
        try:
            _stream.reconfigure(encoding="utf-8", errors="replace")
        except (ValueError, OSError):
            pass


_REPO_DEFAULT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
REPO = os.environ.get("AOCI_REPO", _REPO_DEFAULT)
BIN = os.environ.get("AOCI_BIN", os.path.join(REPO, "build", "aoci"))
CACHE = os.environ.get("AOCI_UPGRADE_CACHE", os.path.join(_REPO_DEFAULT, "scripts", "blackbox", ".upgrade-cache"))
SLUG = os.environ.get("AOCI_UPGRADE_SLUG", "aoci-spec/aoci-code")

# Checks asserted for every released version. This is the published number: it
# describes the suite, while the version list grows with each release.
CHECKS_PER_SHAPE = 8
# "init" is config.json exactly as the released `aoci init` wrote it, which
# always carries an explicit cognition_budget block. "nobudget" removes that
# block before scan: that is the population LegacyPolicy exists for, and the
# only shape in which un-freezing it is observable. "spacedroot" is the "init"
# shape under a path that holds a space: the index every release up to rc13
# wrote there mixes a full-spelled root with a truncated one (#58). "cutsegment"
# is the same under a directory whose name begins with "(": the truncated root is
# then an ancestor of the full one, which is a different case for a relocated reader.
# "worktree" authors the index inside a git worktree nested under the primary
# checkout (<repo>/.worktrees/wt), merges it, and reads it from the primary
# checkout: the recorded root is then a descendant of the invocation root, the
# case every release up to rc14 misread as one directory per Entry (#77).
# "inflight" is the "init" shape whose growth step starts with a batch the
# released binary issued and nobody submitted: the candidate receipt of an
# older batch rule (a fixed count of 20 up to rc15, a byte budget since rc16)
# is still on disk when the binary under test plans, and it must author to
# aligned over it instead of wedging on the stale receipt.
# "legacydirs" pins old any-depth exclusions with tracked root and nested paths.
# "ignoredpull" and "ignoredtree" put git-ignored directories under the released
# index (#97); IGNORED_SHAPES below holds what each plants and which rule the
# released binary adds before its scan.
# "downgrade" is the "init" shape with the roles reversed: the binary under test
# initializes and authors it, the released binary reads it; DOWNGRADE_FLOOR
# below says what each release is expected to answer.
SHAPES = ("init", "nobudget", "spacedroot", "cutsegment", "worktree", "inflight",
          "legacydirs", "ignoredpull", "ignoredtree", "downgrade")
CHECKS_PER_VERSION = CHECKS_PER_SHAPE * len(SHAPES)
CHECK_NAMES = ("post_scan_identity_stable", "aligned_repo_stays_aligned",
               "composite_identity_unchanged", "no_scope_change_demanded",
               "mcp_maintain_reaches_terminal", "overview_delivers_complete_index",
               "read_only_commands_write_nothing", "growth_stays_aligned_in_a_checkout")
assert len(CHECK_NAMES) == CHECKS_PER_SHAPE

# Formal cognition plus the two governed state files. Deliberately excludes
# ledger.jsonl, verify_history/ and transactions/: Verify and Maintain are
# documented as appending audit there, so guarding them would assert the
# opposite of the contract.
GUARDED = ["aoci.txt", "aoci.meta.txt", "aoci.code.txt",
           os.path.join(".aoci", "baseline.json"), os.path.join(".aoci", "config.json")]

PASS, FAIL = [], []


def ok(name, cond, detail=""):
    (PASS if cond else FAIL).append((name, detail))
    print(("PASS " if cond else "FAIL ") + name + ((" | " + detail[:160]) if detail and not cond else ""))


# ---------- released-version discovery ----------
# The CHANGELOG is the release record the repository already maintains, so the
# matrix follows it instead of a hand-kept list that would silently miss a
# release. "## Unreleased" is skipped; it names no downloadable asset. The
# newest heading may be a release cut whose tag does not exist yet; main()
# characterizes that one case instead of failing it.
def released_versions():
    path = os.path.join(_REPO_DEFAULT, "CHANGELOG.md")
    with open(path, encoding="utf-8") as fh:
        found = re.findall(r"^## (v\d+\.\d+\.\d+\S*)\s*$", fh.read(), re.M)
    return list(dict.fromkeys(found))[::-1]  # oldest first


def platform_asset(version):
    bare = version.lstrip("v")
    system = platform.system().lower()
    machine = platform.machine().lower()
    arch = {"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64"}.get(machine)
    if arch is None or system not in ("linux", "darwin", "windows"):
        raise RuntimeError(f"unsupported platform {system}/{machine}")
    if system == "windows":
        return f"aoci_{bare}_windows_{arch}.zip", "aoci.exe"
    return f"aoci_{bare}_{system}_{arch}.tar.gz", "aoci"


def _download(url, dest):
    # Each attempt replaces the temporary file from the beginning. A failed
    # transfer must not be appended to the next response's bytes.
    for attempt in range(3):
        try:
            with urllib.request.urlopen(url, timeout=180) as resp, open(dest, "wb") as out:
                shutil.copyfileobj(resp, out)
            return
        except (urllib.error.URLError, TimeoutError, ConnectionError) as error:
            if isinstance(error, urllib.error.HTTPError):
                retryable = error.code in (408, 500, 502, 503, 504)
                error.close()
            elif isinstance(error, urllib.error.URLError):
                retryable = isinstance(error.reason, (TimeoutError, ConnectionError))
            else:
                retryable = True
            if not retryable or attempt == 2:
                raise
            time.sleep(2 ** attempt)


# Fetch one released binary into the cache, checksum-verified against the
# release's own SHA256SUMS. Everything stays inside a temporary directory until
# the checksum passes and only then moves to its cached name, so an interrupted
# or corrupted download can never be picked up as cached by the next run.
def fetch_release_binary(version):
    archive_name, member = platform_asset(version)
    target = os.path.join(CACHE, f"aoci-{version}" + (".exe" if member.endswith(".exe") else ""))
    if os.path.exists(target):
        return target
    os.makedirs(CACHE, exist_ok=True)
    base = f"https://github.com/{SLUG}/releases/download/{version}"
    with tempfile.TemporaryDirectory(dir=CACHE) as work:
        archive = os.path.join(work, archive_name)
        sums = os.path.join(work, "SHA256SUMS")
        _download(f"{base}/{archive_name}", archive)
        _download(f"{base}/SHA256SUMS", sums)
        want = None
        with open(sums, encoding="utf-8") as fh:
            for line in fh:
                parts = line.split()
                if len(parts) == 2 and parts[1] == archive_name:
                    want = parts[0]
        if want is None:
            raise RuntimeError(f"{version}: {archive_name} absent from SHA256SUMS")
        digest = hashlib.sha256()
        with open(archive, "rb") as fh:
            for block in iter(lambda: fh.read(1 << 20), b""):
                digest.update(block)
        if digest.hexdigest() != want:
            raise RuntimeError(f"{version}: checksum mismatch for {archive_name}")
        # Read exactly the one member out and write it ourselves. TarFile.extract
        # grew a `filter` argument whose default changed across 3.12-3.14 and does
        # not exist at all on older interpreters; copying the stream has none of
        # that history and cannot write a path the archive chose.
        extracted = os.path.join(work, "extracted-binary")
        opener = zipfile.ZipFile if archive_name.endswith(".zip") else tarfile.open
        with opener(archive) as archive_file:
            source = (archive_file.open(member) if archive_name.endswith(".zip")
                      else archive_file.extractfile(member))
            if source is None:
                raise RuntimeError(f"{version}: {member} is not a regular file in {archive_name}")
            with source, open(extracted, "wb") as out:
                shutil.copyfileobj(source, out)
        os.chmod(extracted, 0o755)
        shutil.move(extracted, target)
    return target


# ---------- fixture ----------
FIXTURE = {
    "go.mod": "module example.com/upgradeprobe\n\ngo 1.24\n",
    "main.go": 'package main\n\nimport "fmt"\n\nfunc main() { fmt.Println(Greet()) }\n',
    "greet.go": 'package main\n\n// Greet returns the banner.\nfunc Greet() string { return "hi" }\n',
    os.path.join("internal", "foo", "foo.go"):
        "package foo\n\n// Sum adds two ints.\nfunc Sum(a, b int) int { return a + b }\n",
}
ENTRY_F = "Fixture object authored by the upgrade-axis regression track"
# Exactly 140 ASCII runes: legal for C3 under v1 (F<=160), rejected under v2 (C4-1 F<=80 runes / 160 bytes).
ENTRY_F_LONG_C3 = ("Legacy v1 C3 summary authored before cognition-budget-policy/v2 tightening to prove old repos keep v1 writes while new v2 repos reject F=140")
assert len(ENTRY_F_LONG_C3) == 140

# A tracked module whose directory name is in the default exclude_dirs (#100).
# Every release excluded it, first through a built-in rule and from rc19
# through the exclude_dirs entry init persisted, so across the upgrade it must
# stay out without becoming Missing, an orphan, or a candidate; the day the
# default changes for new repositories, an old repository keeps its persisted
# list. It is planted from rc7 on: releases before that keyed the initial auto
# approval on every excluded tracked path and refuse init over one
# (initial_scope_requires_machine_decision), which is a fact about those
# releases, not about the upgrade.
BACKUP_MODULE = {
    os.path.join("src", "backup", "restore.go"):
        "package backup\n\n// Restore is a feature, not an artifact.\nfunc Restore() bool { return true }\n",
}
def release_number(version):
    """v0.1.0-rc18 -> (0, 1, 0, 18). A final release (v0.1.0) sorts after every
    candidate of its line, and a label that is no version (`candidate`, the
    --self label under an Unreleased section) after every release. The floors
    below are the same tuples, so a 0.2.0 candidate compares above every
    0.1.0 release, which an rc-number-only reading got backwards."""
    match = re.fullmatch(r"v?(\d+)\.(\d+)\.(\d+)(?:-rc(\d+))?", version)
    if not match:
        return (10 ** 6, 0, 0, 0)
    major, minor, patch, rc = match.groups()
    return (int(major), int(minor), int(patch), int(rc) if rc else 10 ** 6)


BACKUP_MODULE_FLOOR = release_number("v0.1.0-rc7")

LEGACY_ARTIFACT_FILES = {
    "build/output.txt": "generated output\n",
    "src/build/tool.go": "package build\n\nfunc Tool() {}\n",
    "src/vendor/parser.go": "package vendor\n\nfunc Parse() {}\n",
}


# rc20 initializes exclude_root_dirs (#104): a planted name is an artifact at
# the root or where git ignores it, and a tracked nested module is source.
ROOT_LIST_FLOOR = release_number("v0.1.0-rc20")


def legacy_artifact_roles(version):
    """What the released binary's own policy makes of the planted names, which
    the binary under test must preserve: every name an any-depth exclusion
    before rc20, the root list from rc20 on."""
    if release_number(version) >= ROOT_LIST_FLOOR:
        return {"build/output.txt": "exclude", "src/build/tool.go": "index", "src/vendor/parser.go": "index"}
    return {path: "exclude" for path in LEGACY_ARTIFACT_FILES}


# The downgrade shape runs for every release; the floor says which answer each
# one owes. It is the newest release that introduced a persisted preimage the
# binary under test still writes: exclude_root_dirs from rc20 (#104, the fact
# ROOT_LIST_FLOOR records for the other direction) and sensitive_name_rules
# from the first 0.2.0 candidate (#148, SENSITIVE_RULES_FLOOR). A release from
# the floor on shares every preimage, so it must read the fixture aligned with
# the same desired and active policy identity and its Maintain must reach
# `aligned`. A release before it computes the desired identity from fewer
# fields, so it must answer scope_change_required, exactly what
# docs/upgrading.md promises, and its Maintain must stop on that named state.
# Both sides must read the stamped active identity, budget, layout and
# composite identity back unchanged.
# Evidence, 2026-10-13, every cached release v0.1.0-rc1..rc20 against a
# post-rc20 build: rc20 reads the fixture aligned; rc1..rc19 answer
# scope_change_required on verify, check and Maintain with exit 1, valid JSON
# and empty stderr, rc1..rc5 adding a business_source_manifest_invalid finding
# for a manifest newer than they are; no release rewrote a guarded byte or left
# a file under .aoci, and the binary under test grew to aligned afterwards.
# Evidence, 2026-10-26, v0.1.0-rc22 against the first 0.2.0-line build: rc22
# answers scope_change_required on the fixture that build initializes, because
# init now persists sensitive_name_rules and rc22 evaluates the repository
# under the v1 rules it knows. A candidate that adds a persisted preimage moves
# this floor, and its release notes must say which binary every machine then
# needs; a candidate whose repository an older reader cannot handle at all
# turns the shape red before the tag, on the first `--recent` run after the
# change.
SENSITIVE_RULES_FLOOR = release_number("v0.2.0-rc1")
# Post-0.2.0 init writes cognition-budget-policy/v2 into .aoci/config.json.
# Releases up to v0.2.0 reject unknown budget policy versions cleanly at config
# load time (exit 3, cognition_budget_policy_version_unsupported) without
# panicking or modifying any file; `--self` (`candidate`) is >= this floor.
BUDGET_V2_FLOOR = release_number("v0.2.1")
DOWNGRADE_FLOOR = BUDGET_V2_FLOOR

# The read-only surface the released binary runs over the fixture, in order:
# the planted path is the backup module, whose role every release decides by
# its own policy. The surface is run again below only through MCP (Overview and
# one Maintain), never through a writer: `config set` from an older release is
# documented to drop exclude_root_dirs, which the probe confirmed for every
# release before the floor, and a shape that let it write could not then ask
# the binary under test to re-verify aligned.
DOWNGRADE_PROBE_PATH = next(iter(BACKUP_MODULE)).replace(os.sep, "/")
DOWNGRADE_SURFACE = (("verify", "--json"), ("check", "--json"), ("scope", "status", "--json"),
                     ("--json", "scope", "explain", DOWNGRADE_PROBE_PATH), ("status",))

# A refusal a host can act on. Besides the Scope Change the floor expects, a
# cognition_* state (the Overview and Maintain refusal family) or a layout the
# release does not support are named states; anything else is a crash or an
# unexplained stop and fails the shape.
NAMED_REFUSAL = re.compile(r"^(scope_change_required|cognition_[a-z0-9_]+|[a-z0-9_]+_unsupported|volume_read_only)$")


def machine_codes(doc):
    """Every machine state a JSON response names: each string under a `code`
    key, at any depth, which is where findings and tool refusals carry it."""
    found = set()

    def walk(node):
        if isinstance(node, dict):
            for key, value in node.items():
                if key == "code" and isinstance(value, str) and value:
                    found.add(value)
                else:
                    walk(value)
        elif isinstance(node, list):
            for item in node:
                walk(item)

    walk(doc)
    return found


def unbounded_answer(proc, wants_json):
    """Why a released binary's answer is not an ordinary one, or '' when it is:
    an ordinary exit code is 0, 1 (governance blocked) or 2 (usage), a Go panic
    also exits 2 but says so on stderr, and `--json` must put JSON on stdout."""
    if proc.returncode < 0 or proc.returncode > 2:
        return f"exit {proc.returncode}"
    if "panic:" in proc.stderr or "goroutine " in proc.stderr:
        return proc.stderr.strip().splitlines()[0][:120]
    if wants_json:
        try:
            json.loads(proc.stdout)
        except ValueError:
            return "no JSON on stdout"
    return ""


def plant_backup_module(path):
    for rel, body in BACKUP_MODULE.items():
        full = os.path.join(path, rel)
        os.makedirs(os.path.dirname(full), exist_ok=True)
        with open(full, "w", encoding="utf-8", newline="\n") as fh:
            fh.write(body)
    git(path, "add", "-A")
    git(path, "commit", "-qm", "track a module named backup")


def plant_legacy_artifact_dirs(path):
    for rel, body in LEGACY_ARTIFACT_FILES.items():
        full = os.path.join(path, *rel.split("/"))
        os.makedirs(os.path.dirname(full), exist_ok=True)
        with open(full, "w", encoding="utf-8", newline="\n") as fh:
            fh.write(body)
    git(path, "add", "-A")
    git(path, "commit", "-qm", "track old artifact directory names")

# The git-ignored trees of the #97 shapes. Nothing under them is committed:
# "ignored" are the .gitignore lines, "files" what is written beneath them,
# "rule" the user rule the released binary adds between init and scan, and
# "probe" the path whose role in the released Baseline proves that rule took
# effect. A release that gave the probe another role would leave the shape
# testing nothing, so that is reported instead of passing silently. The rules
# are user rules rather than starter rules because starter rules exist only
# from rc17 on, and the shape has to mean the same thing for every release.
IGNORED_TREE_FILES = 300
IGNORED_SHAPES = {
    "ignoredpull": {
        "ignored": ("gen/",),
        "files": {"gen/api.go": "package gen\n\n// API is generated, and a rule indexes it.\nfunc API() int { return 1 }\n"},
        "rule": ("pull-gen", "index", "gen/**", "the generated API surface is indexed"),
        "probe": ("gen/api.go", "index"),
    },
    "ignoredtree": {
        "ignored": ("node_modules/", "out/"),
        "files": dict({f"node_modules/pkg{i:03d}/index.js": f"module.exports = {i};\n"
                       for i in range(IGNORED_TREE_FILES)},
                      **{"out/app.js": "// Build output, observed by a rule.\nexport const app = 1;\n"}),
        "rule": ("observe-out", "observe", "out/**", "build output is observed, not indexed"),
        "probe": ("out/app.js", "observe"),
    },
}


def make_fixture(path):
    for rel, body in FIXTURE.items():
        full = os.path.join(path, rel)
        os.makedirs(os.path.dirname(full), exist_ok=True)
        with open(full, "w", encoding="utf-8", newline="\n") as fh:
            fh.write(body)
    for args in (["init", "-q"], ["add", "-A"], ["commit", "-qm", "fixture"]):
        git(path, *args)


# Write a shape's ignored tree and commit only the .gitignore that hides it.
def plant_ignored(path, spec):
    with open(os.path.join(path, ".gitignore"), "a", encoding="utf-8", newline="\n") as fh:
        fh.write("".join(line + "\n" for line in spec["ignored"]))
    for rel, body in spec["files"].items():
        full = os.path.join(path, *rel.split("/"))
        os.makedirs(os.path.dirname(full), exist_ok=True)
        with open(full, "w", encoding="utf-8", newline="\n") as fh:
            fh.write(body)
    git(path, "add", "-A")
    git(path, "commit", "-qm", "ignore generated trees")


def baseline_role(repo, rel):
    try:
        with open(os.path.join(repo, ".aoci", "baseline.json"), encoding="utf-8") as fh:
            files = json.load(fh).get("files") or {}
    except (OSError, ValueError):
        return None
    return (files.get(rel) or {}).get("role")


def git(path, *args):
    env = dict(os.environ, GIT_AUTHOR_NAME="probe", GIT_AUTHOR_EMAIL="probe@example.invalid",
               GIT_COMMITTER_NAME="probe", GIT_COMMITTER_EMAIL="probe@example.invalid")
    subprocess.run(["git", "-C", path] + list(args), check=True, env=env,
                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def run(binary, repo, *args, check=False):
    proc = subprocess.run([binary, "--repo", repo] + list(args), capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=300)
    if check and proc.returncode != 0:
        raise RuntimeError(f"{os.path.basename(binary)} {' '.join(args)} -> {proc.returncode}: {proc.stderr[:400]}")
    return proc


def explain_role(binary, repo, rel):
    proc = run(binary, repo, "--json", "scope", "explain", rel)
    try:
        return json.loads(proc.stdout).get("role")
    except (ValueError, AttributeError):
        return f"unparsable:{proc.returncode}"


def verify_facts(binary, repo):
    return facts_from_verify(run(binary, repo, "verify", "--json").stdout)


def facts_from_verify(stdout):
    try:
        doc = json.loads(stdout)
    except json.JSONDecodeError:
        return None
    gov = doc.get("governance") or {}
    scope = gov.get("managed_scope") or {}
    budget = gov.get("budget") or {}
    code_objects = 0
    for vol in doc.get("volumes") or []:
        if vol.get("id") == "code":
            code_objects = vol.get("object_count") or 0
    drift = gov.get("code_drift") or {}
    # An object the index or the Baseline still holds but the inventory no
    # longer offers. Either one fails alignment already; they are named so a
    # failure says which objects an upgrade took away.
    orphans = {f.get("target") for f in gov.get("findings") or []
               if isinstance(f, dict) and f.get("code") == "code_orphan"}
    orphans.update(p for p in drift.get("orphan") or [] if isinstance(p, str))
    return {
        "code_object_count": code_objects,
        "aligned": gov.get("governance_aligned"),
        "composite_identity": doc.get("composite_identity"),
        "layout_mode": doc.get("layout_mode"),
        "policy_identity": scope.get("policy_identity"),
        "active_policy_identity": scope.get("active_policy_identity"),
        "scope_change_required": scope.get("scope_change_required"),
        "budget_mode": budget.get("mode"),
        "budget_max_tokens": budget.get("max_tokens"),
        "next_required_action": gov.get("next_required_action"),
        "finding_count": len(gov.get("findings") or []),
        "finding_codes": sorted({f.get("code") for f in gov.get("findings") or []
                                 if isinstance(f, dict) and f.get("code")}),
        "orphans": sorted(p for p in orphans if p),
        "observed_removed": sorted(p for p in drift.get("observed_removed") or [] if isinstance(p, str)),
    }


def snapshot(repo):
    out = {}
    for rel in GUARDED:
        full = os.path.join(repo, rel)
        if os.path.exists(full):
            with open(full, "rb") as fh:
                out[rel] = hashlib.sha256(fh.read()).hexdigest()
    return out


# Author one Entry per missing target with the *old* binary, so the formal index
# is written entirely by the released version under test.
def author_to_aligned(binary, repo, long_c3_paths=None):
    long_c3 = set(long_c3_paths or ())
    for _ in range(8):
        proc = run(binary, repo, "verify", "--json")
        try:
            report = json.loads(proc.stdout)
        except json.JSONDecodeError:
            return False
        gov = report.get("governance") or {}
        if gov.get("governance_aligned"):
            return True
        targets = [f["target"] for f in gov.get("findings") or []
                   if isinstance(f, dict) and f.get("code") == "code_missing" and f.get("target")]
        if not targets:
            return False  # misaligned for a reason authoring cannot clear
        for rel in targets:
            with open(os.path.join(repo, rel), "rb") as fh:
                sha = hashlib.sha256(fh.read()).hexdigest()
            if rel in long_c3:
                entry = f"{os.path.basename(rel)}[CG3T]: F:{ENTRY_F_LONG_C3} | R:- | A:- | S:-"
            else:
                entry = f"{os.path.basename(rel)}[CG5T]: F:{ENTRY_F} | R:- | A:- | S:-"
            run(binary, repo, "update-entry", "--path", rel, "--source-sha256", sha, "--entry", entry)
    return False


# ---------- minimal MCP stdio client ----------
class Session:
    def __init__(self, binary, repo):
        self.p = subprocess.Popen([binary, "--repo", repo, "mcp"], stdin=subprocess.PIPE,
                                  stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                  text=True, encoding="utf-8", bufsize=1)
        self.stderr_capture = BoundedStderr(self.p.stderr)
        self.next_id = 1

    def rpc(self, method, params=None, timeout=180):
        with rpc_deadline(self.p, method, timeout, getattr(self, "stderr_capture", None)):
            rid = self.next_id
            self.next_id += 1
            msg = {"jsonrpc": "2.0", "id": rid, "method": method}
            if params is not None:
                msg["params"] = params
            self.p.stdin.write(json.dumps(msg) + "\n")
            self.p.stdin.flush()
            while True:
                line = self.p.stdout.readline()
                if not line:
                    raise RuntimeError(stderr_failure(getattr(self, "stderr_capture", None), "server closed stdout"))
                line = line.strip()
                if not line:
                    continue
                try:
                    obj = json.loads(line)
                except json.JSONDecodeError:
                    continue
                if obj.get("id") == rid:
                    return obj

    def __enter__(self):
        self.rpc("initialize", {"protocolVersion": "2025-06-18", "capabilities": {},
                                "clientInfo": {"name": "aoci-upgrade-harness", "version": "1"}})
        self.p.stdin.write(json.dumps({"jsonrpc": "2.0", "method": "notifications/initialized"}) + "\n")
        self.p.stdin.flush()
        return self

    def __exit__(self, *_):
        try:
            self.p.stdin.close()
            self.p.wait(timeout=20)
        except Exception:
            self.p.kill()
        finally:
            self.stderr_capture.finish()

    def call(self, tool, args=None):
        res = self.rpc("tools/call", {"name": tool, "arguments": args or {}})
        blocks = ((res.get("result") or {}).get("content") or [])
        return "".join(b.get("text", "") for b in blocks if b.get("type") == "text")


def maintain_facts(text):
    try:
        return json.loads(text)
    except json.JSONDecodeError:
        return None


# Overview answers in two shapes and both must be read here: an index that fits
# chunk_tokens comes back as a `key: value` metadata header (delivery_mode=full),
# and only a chunked delivery leads with a JSON receipt. A parser that knew just
# one of them would report the other as a delivery failure.
def parse_overview(text):
    head = text.split("<<<")[0].strip()
    if head.startswith("{"):
        return maintain_facts(head)
    doc = {}
    for line in head.splitlines():
        if ":" not in line:
            continue
        key, _, value = line.partition(":")
        key, value = key.strip(), value.strip()
        if not key or " " in key:
            continue
        if value in ("true", "false"):
            doc[key] = value == "true"
        elif value.isdigit():
            doc[key] = int(value)
        else:
            doc[key] = value
    return doc or None


# Walk the Overview to completion. A tiny fixture normally fits one chunk; the
# loop exists so a future fixture growing past chunk_tokens does not silently
# turn this into a one-chunk check.
def overview_delivery(session):
    doc = parse_overview(session.call("aoci_overview", {"scope": "all"}))
    if doc is None:
        return None
    guard = 0
    while doc.get("continuation_required") and guard < 64:
        guard += 1
        cursor = doc.get("next_cursor")
        if not cursor:
            return None
        doc = parse_overview(session.call("aoci_overview", {"scope": "all", "cursor": cursor}))
        if doc is None:
            return None
    return doc


# Governance as a host drives it: author every candidate the binary's own MCP
# Maintain issues and submit each batch whole through aoci_update_entry, until
# Maintain reports aligned. Returns (aligned, authored paths, last response),
# so a failure names the step that stopped it.
def mcp_author_to_aligned(binary, repo, rounds=8, long_c3_paths=None):
    long_c3 = set(long_c3_paths or ())
    authored, last = [], None
    with Session(binary, repo) as s:
        for _ in range(rounds):
            planned = maintain_facts(s.call("aoci_maintain"))
            last = planned
            if planned is None:
                return False, authored, last
            cands = planned.get("candidates") or []
            if planned.get("aligned") is True and not cands:
                return True, authored, last
            batch = (planned.get("code_plan") or {}).get("batch_id")
            if not cands or not batch:
                return False, authored, last
            entries = [{
                "path": c["path"], "source_sha256": c["source_sha256"], "candidate_id": c["candidate_id"],
                "new_entry": (f"{os.path.basename(c['path'])}[CG3T]: F:{ENTRY_F_LONG_C3} | R:- | A:- | S:-"
                              if c["path"] in long_c3 else
                              f"{os.path.basename(c['path'])}[CG5T]: F:{ENTRY_F} | R:- | A:- | S:-"),
            } for c in cands]
            applied = maintain_facts(s.call("aoci_update_entry", {"code_batch_id": batch, "entries": entries}))
            last = applied
            if not applied or applied.get("status") != "applied":
                return False, authored, last
            authored.extend(c["path"] for c in cands)
    return False, authored, last


def mcp_probe_v2_rejects_long_c3_f(binary, repo, target_path):
    """Verify that a newly initialized v2 repository refuses a C3 Entry with
    F=140 ASCII runes with zero writes and structured v2 rune/byte bounds."""
    with Session(binary, repo) as s:
        planned = maintain_facts(s.call("aoci_maintain"))
        cands = (planned or {}).get("candidates") or []
        batch = ((planned or {}).get("code_plan") or {}).get("batch_id")
        if not batch or not any(c.get("path") == target_path for c in cands):
            return False, f"target {target_path} not issued: {planned}"
        entries = [{
            "path": c["path"], "source_sha256": c["source_sha256"], "candidate_id": c["candidate_id"],
            "new_entry": (f"{os.path.basename(c['path'])}[CG3T]: F:{ENTRY_F_LONG_C3} | R:- | A:- | S:-"
                          if c["path"] == target_path else
                          f"{os.path.basename(c['path'])}[CG5T]: F:{ENTRY_F} | R:- | A:- | S:-"),
        } for c in cands]
        res = maintain_facts(s.call("aoci_update_entry", {"code_batch_id": batch, "entries": entries}))
        if not res:
            return False, "empty update_entry response"
        findings = res.get("findings") or []
        matched = any(
            isinstance(f, dict)
            and f.get("rule_code") == "entry_field_budget_exceeded"
            and f.get("field") == "F"
            and f.get("expected") == "max_runes=80,max_bytes=160"
            for f in findings
        )
        ok_refusal = (res.get("status") == "repair_required"
                      and res.get("formal_writes_started") is False
                      and res.get("applied") == 0
                      and matched)
        return ok_refusal, "" if ok_refusal else f"unexpected v2 long-F response: {json.dumps(res)[:300]}"


def strip_budget_block(repo):
    path = os.path.join(repo, ".aoci", "config.json")
    with open(path, encoding="utf-8") as fh:
        config = json.load(fh)
    removed = config.pop("cognition_budget", None) is not None
    with open(path, "w", encoding="utf-8", newline="\n") as fh:
        json.dump(config, fh, indent=2)
        fh.write("\n")
    return removed


def check_version(version, shape, old_binary, workdir):
    tag = f"{version}[{shape}]"
    repo = os.path.join(workdir, f"{version}-{shape}")
    if shape == "spacedroot":
        repo = os.path.join(workdir, f"{version} spaced root", "repo")
    if shape == "cutsegment":
        repo = os.path.join(workdir, f"{version}-cutsegment", "(x)", "repo")
    os.makedirs(repo, exist_ok=True)
    make_fixture(repo)
    if release_number(version) >= BACKUP_MODULE_FLOOR:
        plant_backup_module(repo)
    if shape == "legacydirs" and release_number(version) >= BACKUP_MODULE_FLOOR:
        plant_legacy_artifact_dirs(repo)
    # The worktree shape authors in a git worktree nested under the primary
    # checkout and reads from the primary checkout after the merge; every other
    # shape authors and reads at the same root.
    authoring = repo
    if shape == "worktree":
        with open(os.path.join(repo, ".gitignore"), "a", encoding="utf-8", newline="\n") as fh:
            fh.write(".worktrees/\n")
        git(repo, "add", "-A")
        git(repo, "commit", "-qm", "ignore worktrees")
        authoring = os.path.join(repo, ".worktrees", "wt")
        git(repo, "worktree", "add", "-q", os.path.join(".worktrees", "wt"), "-b", "feat/index")
    ignored = IGNORED_SHAPES.get(shape)
    if ignored:
        plant_ignored(repo, ignored)
    run(old_binary, authoring, "init", "--locale", "en-US", check=True)
    # The block must go before scan: scan is what stamps budget_policy_identity
    # into the Baseline, and stamping the explicit block would defeat the shape.
    if shape == "nobudget" and not strip_budget_block(authoring):
        for name in CHECK_NAMES:
            ok(f"{tag}.{name}", False, "this release wrote no cognition_budget block to remove")
        return
    # Likewise the rule: added before the first scan it is part of the initial
    # policy, so the released Baseline carries the ignored object in its role.
    if ignored:
        rule_id, action, pattern, reason = ignored["rule"]
        run(old_binary, authoring, "scope", "rule", "add", rule_id, "--action", action,
            "--pattern", pattern, "--reason", reason, check=True)
    run(old_binary, authoring, "scan", check=True)
    if shape == "legacydirs" and release_number(version) >= BACKUP_MODULE_FLOOR:
        want = legacy_artifact_roles(version)
        got = {path: baseline_role(authoring, path) for path in LEGACY_ARTIFACT_FILES}
        wrong = {path: got[path] for path, role in want.items()
                 if got[path] != (None if role == "exclude" else role)}
        if wrong:
            for name in CHECK_NAMES:
                ok(f"{tag}.{name}", False, f"released binary's Baseline roles for the planted names: {wrong}, policy expects {want}")
            return
    if ignored:
        probe, want = ignored["probe"]
        got = baseline_role(authoring, probe)
        if got != want:
            for name in CHECK_NAMES:
                ok(f"{tag}.{name}", False, f"the released Baseline gives {probe} role {got}, not {want}")
            return

    # 1. Identity stability is observable before a single Entry exists: scan is
    #    what stamps the policy and budget identities into the Baseline.
    old_scan = verify_facts(old_binary, authoring)
    new_scan = verify_facts(BIN, authoring)
    keys = ("policy_identity", "active_policy_identity", "budget_mode", "budget_max_tokens", "layout_mode")
    same = old_scan is not None and new_scan is not None and all(old_scan[k] == new_scan[k] for k in keys)
    ok(f"{tag}.post_scan_identity_stable", same,
       "" if same else f"old={old_scan} new={new_scan}")

    v1_long_c3 = shape in ("init", "nobudget") and release_number(version) < BUDGET_V2_FLOOR
    if not author_to_aligned(old_binary, authoring, long_c3_paths={"greet.go"} if v1_long_c3 else None):
        for name in CHECK_NAMES[1:]:  # post_scan_identity_stable already reported
            ok(f"{tag}.{name}", False, "the released binary could not author this fixture to aligned")
        return
    if shape == "worktree":
        # Commit the cognition on the worktree branch and merge it, so the primary
        # checkout carries the same formal bytes under its own root.
        git(authoring, "add", "-A")
        git(authoring, "commit", "-qm", "index")
        git(repo, "merge", "-q", "feat/index")

    old = verify_facts(old_binary, authoring)
    before = snapshot(repo)
    new = verify_facts(BIN, repo)

    # 2-4. The upgrade must not move alignment, identity, or governance posture.
    #      Alignment includes keeping every object the release governed: an
    #      orphaned Entry or an observed object gone from the inventory is an
    #      upgrade that took away what the released Baseline holds.
    stays = bool(new and new["aligned"] and not new["orphans"] and not new["observed_removed"])
    detail = "" if stays else f"new={new}"
    if shape == "legacydirs" and release_number(version) >= BACKUP_MODULE_FLOOR:
        # The shape's purpose, asserted directly: the released policy's roles
        # for the planted names must still hold under the binary under test,
        # any-depth exclusions before rc20 and the root list from rc20 on (#104).
        want = legacy_artifact_roles(version)
        roles = {path: explain_role(BIN, repo, path) for path in LEGACY_ARTIFACT_FILES}
        if roles != want:
            stays = False
            detail = f"planted-name roles after the upgrade: {roles}, policy expects {want} {detail}"
    ok(f"{tag}.aligned_repo_stays_aligned", stays, detail)
    ok(f"{tag}.composite_identity_unchanged",
       bool(new and old and new["composite_identity"] == old["composite_identity"]),
       "" if (new and old and new["composite_identity"] == old["composite_identity"])
       else f"old={old and old['composite_identity']} new={new and new['composite_identity']}")
    ok(f"{tag}.no_scope_change_demanded", bool(new and new["scope_change_required"] is False),
       "" if (new and new["scope_change_required"] is False) else f"scope_change_required={new and new['scope_change_required']}")

    # 5-7. The read paths a host actually drives, then the no-write guard over
    #      everything they touched.
    maintain, overview = None, None
    with Session(BIN, repo) as s:
        maintain = maintain_facts(s.call("aoci_maintain"))
        overview = overview_delivery(s)
    run(BIN, repo, "status")

    terminal = bool(maintain and maintain.get("aligned") is True
                    and maintain.get("next_action") == "none"
                    and not (maintain.get("governance") or {}).get("findings"))
    ok(f"{tag}.mcp_maintain_reaches_terminal", terminal,
       "" if terminal else f"aligned={maintain and maintain.get('aligned')} next={maintain and maintain.get('next_action')}")

    code_objects = (old or {}).get("code_object_count") or 0
    delivered = bool(overview and overview.get("completed") and overview.get("entry_count") == code_objects
                     and code_objects > 0)
    ok(f"{tag}.overview_delivers_complete_index", delivered,
       "" if delivered else f"completed={overview and overview.get('completed')} "
                            f"entry_count={overview and overview.get('entry_count')} objects={code_objects}")

    after = snapshot(repo)
    drift = sorted(k for k in set(before) | set(after) if before.get(k) != after.get(k))
    ok(f"{tag}.read_only_commands_write_nothing", not drift,
       "" if not drift else "rewrote " + ", ".join(drift))

    # 8. Growth, then relocation. The binary under test authors a new file in a
    #    directory whose name holds a space, on top of the index the release wrote,
    #    and a copy at another path must read the result aligned. It comes after the
    #    no-write guard because it is the one step that is meant to write.
    grown = os.path.join(repo, "pkg", "new dir", "grow.go")
    os.makedirs(os.path.dirname(grown), exist_ok=True)
    with open(grown, "w", encoding="utf-8", newline="\n") as fh:
        fh.write("package grow\n\n// Grow is authored by the binary under test.\nfunc Grow() {}\n")
    how = ""
    if shape == "inflight":
        # The released binary issues the batch for the new file and the session
        # ends without a submission, exactly what a lost host context leaves
        # behind across an upgrade. The binary under test must then plan over
        # that receipt through the MCP path (the path that reads receipts):
        # its Maintain has to issue the new file and its own batch must apply.
        # No CLI fallback: update-entry reads no batch receipt, so finishing
        # through it once the MCP path failed passed this shape without
        # testing the receipt it exists for (audit G7-02).
        with Session(old_binary, repo) as stale:
            stale_plan = maintain_facts(stale.call("aoci_maintain"))
        stale_issued = bool(((stale_plan or {}).get("code_plan") or {}).get("batch_id"))
        grew, first_applied = False, None
        with Session(BIN, repo) as fresh:
            planned = maintain_facts(fresh.call("aoci_maintain"))
            cands = (planned or {}).get("candidates") or []
            batch = ((planned or {}).get("code_plan") or {}).get("batch_id")
            if batch and any(c.get("path") == "pkg/new dir/grow.go" for c in cands):
                entries = [{"path": c["path"], "source_sha256": c["source_sha256"], "candidate_id": c["candidate_id"],
                            "new_entry": f"{os.path.basename(c['path'])}[CG5T]: F:{ENTRY_F} | R:- | A:- | S:-"}
                           for c in cands]
                first_applied = maintain_facts(fresh.call("aoci_update_entry", {"code_batch_id": batch, "entries": entries}))
        if stale_issued and first_applied and first_applied.get("status") == "applied":
            # Any batch still left goes through the same MCP path.
            grew = first_applied.get("aligned") is True or mcp_author_to_aligned(BIN, repo)[0]
        if not grew:
            how = (f" stale_issued={stale_issued} planned={json.dumps(planned)[:200] if planned else planned}"
                   f" applied={json.dumps(first_applied)[:200] if first_applied else first_applied}")
    elif shape == "ignoredpull":
        # Further governance beside the rule-pulled object, only through the MCP
        # path a host drives and with no CLI fallback: a changed tracked file and
        # the new one must both be issued by the binary under test's own Maintain
        # and applied by its own update, and the rule-pulled Entry must survive.
        with open(os.path.join(repo, "greet.go"), "a", encoding="utf-8", newline="\n") as fh:
            fh.write("\n// Changed after the upgrade.\n")
        aligned, authored, last = mcp_author_to_aligned(BIN, repo)
        grew = aligned and {"greet.go", "pkg/new dir/grow.go"} <= set(authored)
        if not grew:
            how = f" mcp_authored={authored} last={json.dumps(last)[:300] if last else last}"
    elif v1_long_c3:
        # Old v1 / nobudget repositories must keep allowing C3 F=140 writes via MCP.
        aligned, authored, last = mcp_author_to_aligned(BIN, repo, long_c3_paths={"pkg/new dir/grow.go"})
        grew = aligned and "pkg/new dir/grow.go" in set(authored)
        if not grew:
            how = f" v1_long_c3_mcp_authored={authored} last={json.dumps(last)[:300] if last else last}"
    else:
        grew = author_to_aligned(BIN, repo)
    checkout = os.path.join(workdir, f"{version}-{shape}-checkout")
    shutil.copytree(repo, checkout)
    moved = verify_facts(BIN, checkout)
    held = bool(grew and moved and moved["aligned"] and not moved["orphans"])
    if ignored:
        # Every object the release governed is still there, plus the grown one:
        # an upgrade that quietly dropped the rule-pulled Entry stays aligned
        # once it is gone, and only the count shows it.
        held = held and moved["code_object_count"] == code_objects + 1
    ok(f"{tag}.growth_stays_aligned_in_a_checkout", held,
       "" if held else f"authored_in_place={grew}{how} released_objects={code_objects} checkout={moved}")


# The downgrade shape: the binary under test writes, the released binary reads.
# The eight check names keep their meaning with the subject turned around:
# identity is what the released binary reads back from the fixture the binary
# under test scanned; aligned, composite identity and no Scope Change are the
# binary under test's own verdicts after the released binary's excursion;
# Maintain, the Overview and the no-write guard are the released binary's; and
# growth is the binary under test authoring over whatever the excursion left.
def check_downgrade(version, old_binary, workdir):
    tag = f"{version}[downgrade]"
    repo = os.path.join(workdir, f"{version}-downgrade")
    os.makedirs(repo, exist_ok=True)
    make_fixture(repo)
    # The rc7 gate on planting the module guards the released `init`; here the
    # binary under test initializes, so every release reads the module.
    plant_backup_module(repo)
    run(BIN, repo, "init", "--locale", "en-US", check=True)
    run(BIN, repo, "scan", check=True)
    expects_aligned = release_number(version) >= DOWNGRADE_FLOOR
    pre_budget_v2 = release_number(version) < BUDGET_V2_FLOOR

    # 1. The released binary reads the identities the binary under test stamped.
    #    The desired policy identity is the floor's fact: equal from the floor
    #    on, different before it, and scope_change_required says the same.
    #    Releases predating cognition-budget-policy/v2 refuse the new config
    #    version cleanly at load time with cognition_budget_policy_version_unsupported.
    new_scan = verify_facts(BIN, repo)
    if pre_budget_v2:
        old_proc = run(old_binary, repo, "verify", "--json")
        old_combined = (old_proc.stdout or "") + "\n" + (old_proc.stderr or "")
        stable = (new_scan is not None and new_scan["scope_change_required"] is False
                  and new_scan["budget_mode"] == "enforce"
                  and old_proc.returncode in (1, 2, 3)
                  and "panic:" not in old_combined
                  and "cognition_budget_policy_version_unsupported" in old_combined)
        ok(f"{tag}.post_scan_identity_stable", stable,
           "" if stable else f"pre_budget_v2 expected clean version refusal, rc={old_proc.returncode} out={old_combined[:200]} new={new_scan}")
    else:
        old_scan = verify_facts(old_binary, repo)
        stamped = ("active_policy_identity", "budget_mode", "budget_max_tokens", "layout_mode", "composite_identity")
        same = old_scan is not None and new_scan is not None and all(old_scan[k] == new_scan[k] for k in stamped)
        desired_same = bool(old_scan and new_scan and old_scan["policy_identity"] == new_scan["policy_identity"])
        stable = same and desired_same is expects_aligned and old_scan["scope_change_required"] is (not expects_aligned)
        ok(f"{tag}.post_scan_identity_stable", stable,
           "" if stable else f"floor expects aligned={expects_aligned} old={old_scan} new={new_scan}")

    if not author_to_aligned(BIN, repo):
        for name in CHECK_NAMES[1:]:
            ok(f"{tag}.{name}", False, "the binary under test could not author this fixture to aligned")
        return
    authored = verify_facts(BIN, repo)
    before = snapshot(repo)

    # The excursion: the read-only CLI surface, then an Overview and one
    # Maintain over MCP. A server that dies or hangs on the newer repository is
    # the crash this shape exists to report, so it is caught and named.
    unbounded, old_facts = [], None
    for args in DOWNGRADE_SURFACE:
        proc = run(old_binary, repo, *args)
        if pre_budget_v2:
            combined = (proc.stdout or "") + "\n" + (proc.stderr or "")
            if proc.returncode not in (1, 2, 3) or "panic:" in combined or "goroutine " in combined or "cognition_budget_policy_version_unsupported" not in combined:
                unbounded.append(f"{' '.join(args)}: rc={proc.returncode} {combined[:120]}")
        else:
            why = unbounded_answer(proc, "--json" in args)
            if why:
                unbounded.append(f"{' '.join(args)}: {why}")
            if args[0] == "verify":
                old_facts = facts_from_verify(proc.stdout)
    maintain, overview, crashed = None, None, ""
    try:
        with Session(old_binary, repo) as s:
            overview = overview_delivery(s)
            maintain = maintain_facts(s.call("aoci_maintain"))
    except Exception as err:
        crashed = f"{type(err).__name__}: {err}"
    after = snapshot(repo)
    new = verify_facts(BIN, repo)

    # 2-4. The binary under test's own verdict after the excursion: still
    #      aligned over every object it authored, same composite identity (which
    #      the released binary must also have read), no Scope Change demanded.
    stays = bool(new and new["aligned"] and not new["orphans"] and not new["observed_removed"])
    ok(f"{tag}.aligned_repo_stays_aligned", stays, "" if stays else f"new={new}")
    if pre_budget_v2:
        composite = bool(new and authored and new["composite_identity"] == authored["composite_identity"])
    else:
        composite = bool(new and authored and old_facts
                         and new["composite_identity"] == authored["composite_identity"] == old_facts["composite_identity"])
    ok(f"{tag}.composite_identity_unchanged", composite,
       "" if composite else f"before={authored and authored['composite_identity']} "
                            f"released_read={old_facts and old_facts['composite_identity']} "
                            f"after={new and new['composite_identity']}")
    ok(f"{tag}.no_scope_change_demanded", bool(new and new["scope_change_required"] is False),
       "" if (new and new["scope_change_required"] is False) else f"scope_change_required={new and new['scope_change_required']}")

    # 5-6. The released binary's Maintain reaches a terminal state the floor
    #      allows: `aligned` from the floor on, a named refusal before it, never
    #      a crash or an unexplained stop. Its Overview delivers the whole index
    #      either way: every release reads the index the binary under test writes.
    if pre_budget_v2:
        clean_v2_refusal = ("cognition_budget_policy_version_unsupported" in crashed and "panic:" not in crashed)
        ok(f"{tag}.mcp_maintain_reaches_terminal", clean_v2_refusal,
           "" if clean_v2_refusal else f"pre_budget_v2 expected clean MCP version refusal, got crashed={crashed or None} maintain={maintain}")
        ok(f"{tag}.overview_delivers_complete_index", clean_v2_refusal,
           "" if clean_v2_refusal else f"pre_budget_v2 expected clean MCP version refusal, got crashed={crashed or None} overview={overview}")
    else:
        findings = ((maintain or {}).get("governance") or {}).get("findings")
        if expects_aligned:
            terminal = bool(maintain and maintain.get("aligned") is True
                            and maintain.get("next_action") == "none" and not findings)
        else:
            terminal = bool(maintain and maintain.get("aligned") is False
                            and any(NAMED_REFUSAL.match(code) for code in machine_codes(maintain)))
        ok(f"{tag}.mcp_maintain_reaches_terminal", terminal and not crashed,
           "" if (terminal and not crashed) else
           f"floor expects aligned={expects_aligned} crashed={crashed or None} aligned={maintain and maintain.get('aligned')} "
           f"next={maintain and maintain.get('next_action')} states={sorted(machine_codes(maintain)) if maintain else None}")
        code_objects = (authored or {}).get("code_object_count") or 0
        delivered = bool(overview and overview.get("completed") and overview.get("entry_count") == code_objects
                         and code_objects > 0)
        ok(f"{tag}.overview_delivers_complete_index", delivered,
           "" if delivered else f"crashed={crashed or None} completed={overview and overview.get('completed')} "
                                f"entry_count={overview and overview.get('entry_count')} objects={code_objects}")

    # 7. Nothing formal moved, and every command of the surface answered in bounds.
    drift = sorted(k for k in set(before) | set(after) if before.get(k) != after.get(k))
    quiet = not drift and not unbounded and (not crashed or (pre_budget_v2 and "cognition_budget_policy_version_unsupported" in crashed and "panic:" not in crashed))
    ok(f"{tag}.read_only_commands_write_nothing", quiet,
       "" if quiet else ("rewrote " + ", ".join(drift) + " " if drift else "") + "; ".join(unbounded) + (f" mcp: {crashed}" if crashed else ""))

    # 8. Growth after the excursion, read from a checkout: first prove the newly
    #    initialized v2 repository rejects C3 F=140 with zero writes, then author
    #    within the v2 C-band and verify aligned in a relocated checkout.
    code_objects = (authored or {}).get("code_object_count") or 0
    grown = os.path.join(repo, "pkg", "new dir", "grow.go")
    os.makedirs(os.path.dirname(grown), exist_ok=True)
    with open(grown, "w", encoding="utf-8", newline="\n") as fh:
        fh.write("package grow\n\n// Grow is authored by the binary under test.\nfunc Grow() {}\n")
    v2_rejected, v2_reject_detail = mcp_probe_v2_rejects_long_c3_f(BIN, repo, "pkg/new dir/grow.go")
    grew = v2_rejected and mcp_author_to_aligned(BIN, repo)[0]
    checkout = os.path.join(workdir, f"{version}-downgrade-checkout")
    shutil.copytree(repo, checkout)
    moved = verify_facts(BIN, checkout)
    held = bool(grew and moved and moved["aligned"] and not moved["orphans"]
                and moved["code_object_count"] == code_objects + 1)
    ok(f"{tag}.growth_stays_aligned_in_a_checkout", held,
       "" if held else f"v2_rejected={v2_rejected} {v2_reject_detail} authored_in_place={grew} released_objects={code_objects} checkout={moved}")


# The label `--self` runs under: the newest CHANGELOG version, or `candidate`
# when the top section is still Unreleased. release_number() reads either as
# at least as new as every released floor, which is what a candidate is.
def changelog_top_label():
    path = os.path.join(_REPO_DEFAULT, "CHANGELOG.md")
    with open(path, encoding="utf-8") as fh:
        match = re.search(r"^## (\S+)", fh.read(), re.M)
    heading = match.group(1) if match else ""
    return heading if re.fullmatch(r"v\d+\.\d+\.\d+\S*", heading) else "candidate"


def main():
    ap = argparse.ArgumentParser(description="AOCI upgrade-axis black-box suite")
    ap.add_argument("--versions", default="", help="comma-separated release tags (default: every CHANGELOG release)")
    ap.add_argument("--recent", type=int, default=None, metavar="N",
                    help="run only the newest N CHANGELOG releases (the layer a push to main gets in CI)")
    ap.add_argument("--self", dest="self_axis", action="store_true",
                    help="the binary under test plays both roles of every shape, labelled with the newest "
                         "CHANGELOG version (or `candidate` under an Unreleased section); downloads nothing")
    ap.add_argument("--allow-offline", action="store_true",
                    help="report a download failure as a skip instead of failing the run")
    ap.add_argument("--fetch", metavar="TAG",
                    help="only download one release binary into the cache, checksum-verified, and print its path")
    args = ap.parse_args()

    if args.fetch:
        print(fetch_release_binary(args.fetch))
        return 0

    if not os.path.exists(BIN):
        print(f"binary under test not found: {BIN} (run make build, or set AOCI_BIN)")
        return 2
    chosen = sum(1 for flag in (args.versions, args.recent is not None, args.self_axis) if flag)
    if chosen > 1 or (args.recent is not None and args.recent < 1):
        print("--versions, --recent N (N >= 1) and --self choose the matrix in three different ways; pass one")
        return 2

    all_versions = released_versions()
    if args.self_axis:
        versions = [changelog_top_label()]
    elif args.versions:
        versions = [v.strip() for v in args.versions.split(",") if v.strip()]
    elif args.recent:
        versions = all_versions[-args.recent:]
    else:
        versions = all_versions
    if not versions:
        print("no released versions discovered in CHANGELOG.md")
        return 2
    print(f"binary under test: {BIN}")
    if args.self_axis:
        print(f"self-axis: the binary under test plays both roles of every shape as {versions[0]}\n")
    else:
        layer = f" of {len(all_versions)}, --recent {args.recent}" if args.recent else ""
        print(f"upgrade matrix ({len(versions)}{layer}): {', '.join(versions)}\n")

    # The newest CHANGELOG heading is allowed to precede its GitHub release by
    # the one commit the release cut takes: that commit is what the four gates
    # run on, and the tag they gate is what creates the release. A 404 for that
    # version alone is therefore a characterization, not a failure. It is the
    # only exemption: an older version answering 404 is a vanished release, and
    # any other fetch error is still the outage it looks like.
    newest = (all_versions or [None])[-1]
    skipped, pending, probed = [], [], []
    with tempfile.TemporaryDirectory(prefix="aoci-upgrade-") as workdir:
        for version in versions:
            if args.self_axis:
                old_binary = BIN
            else:
                try:
                    old_binary = fetch_release_binary(version)
                except (urllib.error.URLError, OSError, RuntimeError) as err:
                    if isinstance(err, urllib.error.HTTPError) and err.code == 404 and version == newest:
                        pending.append(version)
                        print(f"CHAR {version}.release_pending | changelog section cut, release not yet published")
                        continue
                    # A download failure is a real gate failure by default: a suite
                    # that quietly skips its whole matrix is a false green.
                    if args.allow_offline:
                        skipped.append(f"{version}: {err}")
                        print(f"SKIP {version} | {err}")
                        continue
                    ok(f"{version}.release_binary_available", False, str(err))
                    continue
            probed.append(version)
            for shape in SHAPES:
                try:
                    if shape == "downgrade":
                        check_downgrade(version, old_binary, workdir)
                    else:
                        check_version(version, shape, old_binary, workdir)
                except Exception as err:  # a crash while probing one shape is that shape's failure
                    ok(f"{version}[{shape}].upgrade_probe_completed", False, f"{type(err).__name__}: {err}")
    # An exemption or a skip that empties the matrix is exactly the false green
    # the default failure policy exists to prevent.
    if not probed:
        ok("upgrade_matrix.nonempty", False,
           "no released binary was probed; pending=" + ",".join(pending) + " skipped=" + str(len(skipped)))

    # ---------- documentation binding ----------
    # Same discipline as the conformance and scenario suites: the run is the
    # authority and enforces the documents. The published number is the
    # per-version check count, because a total would move on every release and
    # stop describing this suite. Kept outside PASS/FAIL so the number counts
    # upgrade checks rather than counting itself.
    doc_counts = {
        "README.md": r"\*\*Upgrade axis\*\* — (\d+) checks per released version",
        "README.zh-CN.md": r"\*\*升级轴\*\* —— 每个已发布版本 (\d+) 项检查",
        os.path.join("scripts", "blackbox", "README.md"): r"Upgrade axis \((\d+) checks per released version",
        os.path.join("scripts", "blackbox", "mcp_upgrade.py"): r"每个已发布版本 (\d+) 项检查",
    }
    drift = []
    for rel, pattern in (doc_counts.items() if REPO == _REPO_DEFAULT else []):
        try:
            with open(os.path.join(_REPO_DEFAULT, rel), encoding="utf-8") as fh:
                match = re.search(pattern, fh.read())
        except OSError as err:
            drift.append(f"{rel}: unreadable ({err})")
            continue
        if match is None:
            drift.append(f"{rel}: no documented per-version check count found")
        elif int(match.group(1)) != CHECKS_PER_VERSION:
            drift.append(f"{rel}: documents {match.group(1)}, this suite asserts {CHECKS_PER_VERSION}")
    print(("PASS " if not drift else "FAIL ") + "docs.published_check_count_matches_this_suite"
          + ((" | " + "; ".join(drift)) if drift else f" | {CHECKS_PER_VERSION} per version"))

    print()
    print(f"RESULT: {len(PASS)} passed, {len(FAIL)} failed"
          + (f", {len(skipped)} skipped" if skipped else "")
          + (f", {len(pending)} pending" if pending else ""))
    for name, detail in FAIL:
        print("  FAILED:", name, "|", detail[:220])
    for version in pending:
        print("  PENDING:", version, "| changelog section cut, release not yet published")
    for line in skipped:
        print("  SKIPPED:", line)
    if drift:
        print("  FAILED: docs.published_check_count_matches_this_suite |", "; ".join(drift))
    return 1 if (FAIL or drift) else 0


if __name__ == "__main__":
    sys.exit(main())

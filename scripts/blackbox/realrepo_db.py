"""Disposable MySQL container, read-only catalog user, and database authoring helpers
for realrepo.py.

Secrets (root password, read-only catalog user password, and DSN) live only in
process memory, short-lived owner-only secret files (MYSQL_ROOT_PASSWORD_FILE,
unlinked immediately on readiness and on normal exit, exceptions, and handled
termination signals such as SIGTERM/SIGHUP), stdin SQL, and child subprocess
environments (MYSQL_PWD / configured credential env var). They never appear in
CLI argvs, docker inspect Config.Env, logs, reports, or persisted files, and all
captured diagnostics are redacted. Because SIGKILL cannot run cleanup hooks,
startup sweeps stale `aoci-realrepo-mysql-*` containers (with their volumes) and
`aoci-mysql-sec-*` directories owned by the current user.
"""
import getpass
import glob
import json
import os
import re
import secrets
import shutil
import signal
import socket
import stat
import subprocess
import tempfile
import time

DEFAULT_MYSQL_IMAGE = "mysql:8.4"
DEFAULT_DB_NAME = "aoci_realrepo"
DEFAULT_SOURCE_ID = "primary"
DEFAULT_CREDENTIAL_ENV = "AOCI_REALREPO_MYSQL_DSN"
CONTAINER_NAME_PREFIX = "aoci-realrepo-mysql-"
SECRET_DIR_PREFIX = "aoci-mysql-sec-"
OWNER_LABEL_KEY = "aoci.realrepo.owner"
PID_LABEL_KEY = "aoci.realrepo.pid"
_SECRET_DIR_PID_RE = re.compile(r"^aoci-mysql-sec-(\d+)-")


def current_owner_id():
    """Return a stable identifier for the current OS user."""
    if hasattr(os, "getuid"):
        return str(os.getuid())
    return os.environ.get("USERNAME") or getpass.getuser()


def _windows_pid_is_alive(pid):
    """Query a Windows process without signalling it; unknown reads as alive."""
    try:
        import ctypes

        kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
        handle = kernel32.OpenProcess(0x1000, False, int(pid))  # PROCESS_QUERY_LIMITED_INFORMATION
        if not handle:
            # 87 = ERROR_INVALID_PARAMETER: no such process. Anything else
            # (access denied included) is treated as alive, so nothing is swept.
            return ctypes.get_last_error() != 87
        try:
            code = ctypes.c_ulong()
            if not kernel32.GetExitCodeProcess(handle, ctypes.byref(code)):
                return True
            return code.value == 259  # STILL_ACTIVE
        finally:
            kernel32.CloseHandle(handle)
    except Exception:  # noqa: BLE001 - a failed probe must never look dead
        return True


def _pid_is_alive(pid):
    """Return True if a local process with the given positive PID appears alive."""
    if not isinstance(pid, int) or pid <= 0:
        return False
    if pid == os.getpid():
        return True
    if os.name == "nt":
        # os.kill(pid, 0) is not a probe on Windows: any signal other than the
        # two console events terminates the target process.
        return _windows_pid_is_alive(pid)
    try:
        os.kill(pid, 0)
        return True
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    except OSError:
        return False


def sweep_stale_containers(owner=None, active_names=(), run_fn=subprocess.run, pid_alive_fn=_pid_is_alive):
    """Remove stale `aoci-realrepo-mysql-*` containers (with their volumes) owned by
    the current user whose creator PID is no longer alive.

    Only containers matching CONTAINER_NAME_PREFIX AND labeled with
    `aoci.realrepo.owner == owner` are ever touched. Returns the list of removed names.
    """
    owner_id = current_owner_id() if owner is None else str(owner)
    active = set(active_names or ())
    removed = []
    try:
        proc = run_fn(
            [
                "docker", "ps", "-a",
                "--filter", f"name=^/{CONTAINER_NAME_PREFIX}",
                "--format", f'{{{{.Names}}}}\t{{{{.Label "{OWNER_LABEL_KEY}"}}}}\t{{{{.Label "{PID_LABEL_KEY}"}}}}',
            ],
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=30,
            check=False,
        )
    except (OSError, subprocess.SubprocessError):
        return removed
    if getattr(proc, "returncode", 1) != 0:
        return removed
    for raw_line in (getattr(proc, "stdout", "") or "").splitlines():
        parts = raw_line.split("\t")
        if not parts:
            continue
        cname = parts[0].strip()
        label_owner = parts[1].strip() if len(parts) > 1 else ""
        label_pid = parts[2].strip() if len(parts) > 2 else ""
        if not cname.startswith(CONTAINER_NAME_PREFIX) or cname in active:
            continue
        if label_owner != owner_id:
            continue
        if label_pid.isdigit():
            pid = int(label_pid)
            if pid != os.getpid() and pid_alive_fn(pid):
                continue
        try:
            rm = run_fn(["docker", "rm", "-fv", cname], capture_output=True, text=True, timeout=30, check=False)
            if getattr(rm, "returncode", 1) == 0:
                removed.append(cname)
        except (OSError, subprocess.SubprocessError):
            pass
    return removed


def sweep_stale_secret_dirs(temp_root=None, active_dirs=(), owner_uid=None, pid_alive_fn=_pid_is_alive):
    """Remove stale `aoci-mysql-sec-*` temp directories owned by the current user.

    Only non-symlink directories directly under `temp_root` whose name starts with
    SECRET_DIR_PREFIX, whose owner UID matches the current user (on POSIX), and
    whose embedded PID (if any) is no longer alive are removed. Returns removed paths.
    """
    root = temp_root or tempfile.gettempdir()
    active = {os.path.abspath(p) for p in (active_dirs or ()) if p}
    my_uid = (os.getuid() if hasattr(os, "getuid") else None) if owner_uid is None else owner_uid
    removed = []
    try:
        names = sorted(os.listdir(root))
    except OSError:
        return removed
    for entry in names:
        if not entry.startswith(SECRET_DIR_PREFIX):
            continue
        full = os.path.abspath(os.path.join(root, entry))
        if full in active:
            continue
        try:
            st = os.lstat(full)
        except OSError:
            continue
        if not stat.S_ISDIR(st.st_mode):
            continue
        if my_uid is not None and st.st_uid != my_uid:
            continue
        m = _SECRET_DIR_PID_RE.match(entry)
        if m:
            pid = int(m.group(1))
            if pid != os.getpid() and pid_alive_fn(pid):
                continue
        shutil.rmtree(full, ignore_errors=True)
        if not os.path.exists(full):
            removed.append(full)
    return removed


def sweep_stale_resources(temp_root=None, active_names=(), active_dirs=()):
    """Sweep stale harness MySQL containers (with volumes) and secret directories."""
    return {
        "containers": sweep_stale_containers(active_names=active_names),
        "secret_dirs": sweep_stale_secret_dirs(temp_root=temp_root, active_dirs=active_dirs),
    }


def docker_available(timeout=15):
    """Return True when the docker CLI exists and the daemon responds cleanly."""
    if not shutil.which("docker"):
        return False
    try:
        proc = subprocess.run(
            ["docker", "info"],
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=timeout,
            check=False,
        )
        return proc.returncode == 0
    except (OSError, subprocess.SubprocessError):
        return False


def redact_secrets(text, secret_values):
    """Replace any non-empty secret substring with [REDACTED]."""
    if not text:
        return text
    out = str(text)
    for sec in secret_values or ():
        if sec:
            out = out.replace(sec, "[REDACTED]")
    return out


def resolve_sql_files(work, patterns):
    """Expand repeatable relative glob patterns under work into sorted SQL paths."""
    matched = []
    seen = set()
    for pat in patterns or ("sql/*.sql",):
        full_pat = pat if os.path.isabs(pat) else os.path.join(work, pat)
        for path in sorted(glob.glob(full_pat)):
            if os.path.isfile(path):
                norm = os.path.abspath(path)
                if norm not in seen:
                    seen.add(norm)
                    matched.append(norm)
    if not matched:
        raise RuntimeError(f"no SQL files matched patterns {list(patterns or ('sql/*.sql',))} under {work}")
    return matched


def template_table_entry(repo_name, table):
    """Build a valid table-fras-v2 template Entry matching Maintain's contract."""
    return f"{table}[EB5T]: F:Stores {table.replace('_', ' ')} records for the {repo_name} database | R:- | A:- | S:-"


class MySQLRealRepoBox:
    """Disposable MySQL container on a free loopback port with random in-memory secrets."""

    def __init__(self, image=DEFAULT_MYSQL_IMAGE, db_name=DEFAULT_DB_NAME):
        self.image = image
        self.db = db_name
        self.name = f"aoci-realrepo-mysql-{secrets.token_hex(4)}"
        self.port = None
        self.server_version = ""
        self.major = 0
        self.reader_user = "aoci_reader"
        self._root_pw = secrets.token_hex(16)
        self._reader_pw = secrets.token_hex(16)
        self._secret_dir = None
        self._secret_file = None

    def _write_root_secret_file(self):
        """Write root password to an owner-only (0700/0600) temp file for MYSQL_ROOT_PASSWORD_FILE."""
        self._cleanup_secret_file()
        sec_dir = tempfile.mkdtemp(prefix=f"{SECRET_DIR_PREFIX}{os.getpid()}-")
        os.chmod(sec_dir, 0o700)
        sec_file = os.path.join(sec_dir, "root_pw")
        fd = os.open(sec_file, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
        try:
            os.write(fd, self._root_pw.encode("utf-8"))
        finally:
            os.close(fd)
        self._secret_dir = sec_dir
        self._secret_file = sec_file
        return sec_file

    def _cleanup_secret_file(self):
        if self._secret_file:
            try:
                os.unlink(self._secret_file)
            except OSError:
                pass
            self._secret_file = None
        if self._secret_dir:
            shutil.rmtree(self._secret_dir, ignore_errors=True)
            self._secret_dir = None

    def secret_values(self):
        vals = [self._root_pw, self._reader_pw]
        if self.port is not None:
            vals.append(self.reader_dsn())
        return vals

    def reader_dsn(self):
        return f"{self.reader_user}:{self._reader_pw}@tcp(127.0.0.1:{self.port})/{self.db}"

    def _root_env(self):
        env = os.environ.copy()
        env["MYSQL_PWD"] = self._root_pw
        return env

    def _exec_root(self, args, input_sql=None, timeout=120):
        return subprocess.run(
            ["docker", "exec", "-i", "-e", "MYSQL_PWD", self.name, *args],
            input=input_sql,
            env=self._root_env(),
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=timeout,
            check=False,
        )

    def probe_version(self):
        r = self._exec_root(["mysql", "-uroot", "-N", "-s", "-e", "SELECT VERSION()"], timeout=30)
        reported = (r.stdout or "").strip()
        m = re.match(r"(\d+)\.(\d+)\.(\d+)", reported)
        if r.returncode != 0 or not m:
            raise RuntimeError(redact_secrets(f"mysql version probe failed: {reported[:80]} {(r.stderr or '')[:120]}", self.secret_values()))
        self.server_version, self.major = reported, int(m.group(1))

    def start(self, timeout=180):
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            self.port = sock.getsockname()[1]
        subprocess.run(["docker", "rm", "-fv", self.name], capture_output=True, check=False)
        secret_file = self._write_root_secret_file()
        try:
            r = subprocess.run(
                [
                    "docker", "run", "-d", "--rm", "--name", self.name,
                    "--label", f"{OWNER_LABEL_KEY}={current_owner_id()}",
                    "--label", f"{PID_LABEL_KEY}={os.getpid()}",
                    "-v", f"{secret_file}:/run/secrets/aoci_mysql_root_pw:ro",
                    "-e", "MYSQL_ROOT_PASSWORD_FILE=/run/secrets/aoci_mysql_root_pw",
                    "-e", f"MYSQL_DATABASE={self.db}",
                    "-p", f"127.0.0.1:{self.port}:3306",
                    self.image,
                ],
                capture_output=True,
                text=True,
                encoding="utf-8",
                errors="replace",
                check=False,
            )
            if r.returncode != 0:
                raise RuntimeError(redact_secrets(f"docker run failed: {(r.stderr or r.stdout)[:300]}", self.secret_values()))
            ok_streak, deadline = 0, time.time() + timeout
            while time.time() < deadline:
                p = self._exec_root(["mysqladmin", "ping", "-uroot", "--silent"], timeout=15)
                q = self._exec_root(["mysql", "-uroot", "-e", "SELECT 1"], timeout=15)
                ok_streak = ok_streak + 1 if (p.returncode == 0 and q.returncode == 0) else 0
                if ok_streak >= 3:
                    self.probe_version()
                    return self
                time.sleep(2)
            raise RuntimeError("mysql readiness timeout")
        finally:
            self._cleanup_secret_file()

    def create_readonly_user(self):
        # Pass the SQL over stdin so the password never appears in process argv.
        sql = (
            f"CREATE USER '{self.reader_user}'@'%' IDENTIFIED BY '{self._reader_pw}';\n"
            f"GRANT SELECT ON `{self.db}`.* TO '{self.reader_user}'@'%';\n"
            "FLUSH PRIVILEGES;\n"
        )
        r = self._exec_root(["mysql", "-uroot"], input_sql=sql, timeout=30)
        if r.returncode != 0:
            raise RuntimeError(redact_secrets(f"create readonly user failed: {(r.stderr or r.stdout)[:240]}", self.secret_values()))

    def apply_sql_text(self, sql_text, label="inline.sql"):
        r = self._exec_root(
            ["mysql", "--default-character-set=utf8mb4", "-uroot", self.db],
            input_sql=sql_text,
            timeout=120,
        )
        if r.returncode != 0:
            raise RuntimeError(redact_secrets(f"apply {label} failed: {(r.stderr or r.stdout)[:300]}", self.secret_values()))

    def apply_sql_file(self, path):
        with open(path, encoding="utf-8") as fh:
            sql_text = fh.read()
        self.apply_sql_text(sql_text, label=os.path.basename(path))

    def query_lines(self, sql_text):
        r = self._exec_root(["mysql", "-uroot", "-N", "-s", self.db], input_sql=sql_text, timeout=30)
        if r.returncode != 0:
            raise RuntimeError(redact_secrets(f"mysql query failed: {(r.stderr or r.stdout)[:240]}", self.secret_values()))
        return [ln.strip() for ln in (r.stdout or "").splitlines() if ln.strip()]

    def choose_drift_tables(self, authored_tables):
        """Pick (alter_table, drop_table, added_table) safely avoiding FK-referenced tables for DROP."""
        referenced = set(
            self.query_lines(
                "SELECT DISTINCT REFERENCED_TABLE_NAME FROM information_schema.KEY_COLUMN_USAGE "
                f"WHERE TABLE_SCHEMA = '{self.db}' AND REFERENCED_TABLE_NAME IS NOT NULL;"
            )
        )
        ordered = sorted(set(authored_tables))
        if len(ordered) < 2:
            raise RuntimeError(f"need at least 2 authored tables for drift wave, got {ordered}")
        drop_candidates = [t for t in ordered if t not in referenced]
        if not drop_candidates:
            raise RuntimeError(f"no unreferenced table available to drop among {ordered}")
        drop_table = drop_candidates[-1]
        alter_table = next(t for t in ordered if t != drop_table)
        added_table = "aoci_probe_added"
        return alter_table, drop_table, added_table

    def apply_drift_wave(self, alter_table, drop_table, added_table):
        sql = (
            f"ALTER TABLE `{alter_table}` ADD COLUMN aoci_probe_col VARCHAR(32) NULL;\n"
            f"CREATE TABLE `{added_table}` (id BIGINT PRIMARY KEY, note VARCHAR(64) NOT NULL);\n"
            f"DROP TABLE `{drop_table}`;\n"
        )
        self.apply_sql_text(sql, label="drift_wave.sql")

    def stop(self):
        # Defer repeat termination signals while tearing down the container and
        # secret file so a second SIGTERM cannot abort `docker rm -fv`.
        saved = {}
        for sig_name in ("SIGTERM", "SIGHUP"):
            sig = getattr(signal, sig_name, None)
            if sig is not None:
                try:
                    saved[sig] = signal.signal(sig, signal.SIG_IGN)
                except (ValueError, OSError):
                    pass
        try:
            self._cleanup_secret_file()
            subprocess.run(["docker", "rm", "-fv", self.name], capture_output=True, check=False)
        finally:
            for sig, prev in saved.items():
                try:
                    signal.signal(sig, prev)
                except (ValueError, OSError):
                    pass


def _parse_json_output(proc, secret_values):
    raw = redact_secrets((getattr(proc, "stdout", "") or "").strip(), secret_values)
    err = redact_secrets((getattr(proc, "stderr", "") or "").strip(), secret_values)
    try:
        doc = json.loads(raw) if raw else {}
    except ValueError:
        doc = {}
    return doc, raw, err


def setup_database_evidence(upgrade_mod, binary, work, source_id, db_name, cred_env, secret_values):
    """Run database source add -> snapshot -> baseline accept and return redacted evidence facts."""
    errors = []
    t0 = time.perf_counter()

    t_add = time.perf_counter()
    p_add = upgrade_mod.run(
        binary, work,
        "database", "source", "add",
        "--source-id", source_id,
        "--engine", "mysql",
        "--database-name", db_name,
        "--namespace", db_name,
        "--credential-env", cred_env,
        "--json",
        check=False,
    )
    add_doc, add_raw, add_err = _parse_json_output(p_add, secret_values)
    add_sec = round(time.perf_counter() - t_add, 3)
    if p_add.returncode != 0:
        errors.append(f"database source add exit={p_add.returncode}: {(add_raw or add_err)[:300]}")
        return {
            "source_add": {"exit": p_add.returncode, "seconds": add_sec, "raw": (add_raw or add_err)[:500]},
            "seconds": round(time.perf_counter() - t0, 3),
            "errors": errors,
        }

    t_snap = time.perf_counter()
    p_snap = upgrade_mod.run(binary, work, "database", "snapshot", "--source", source_id, "--json", check=False)
    snap_doc, snap_raw, snap_err = _parse_json_output(p_snap, secret_values)
    snap_sec = round(time.perf_counter() - t_snap, 3)
    snap_sha = snap_doc.get("source_snapshot_sha256") or ""
    if p_snap.returncode != 0 or not snap_sha:
        errors.append(f"database snapshot exit={p_snap.returncode}: {(snap_raw or snap_err)[:300]}")
        return {
            "source_add": {"exit": 0, "seconds": add_sec},
            "snapshot": {"exit": p_snap.returncode, "seconds": snap_sec, "raw": (snap_raw or snap_err)[:500]},
            "seconds": round(time.perf_counter() - t0, 3),
            "errors": errors,
        }

    t_acc = time.perf_counter()
    p_acc = upgrade_mod.run(
        binary, work,
        "database", "baseline", "accept",
        "--source", source_id,
        "--snapshot-sha", snap_sha,
        "--json",
        check=False,
    )
    acc_doc, acc_raw, acc_err = _parse_json_output(p_acc, secret_values)
    acc_sec = round(time.perf_counter() - t_acc, 3)
    if p_acc.returncode != 0:
        errors.append(f"database baseline accept exit={p_acc.returncode}: {(acc_raw or acc_err)[:300]}")

    accept_summary = {
        "exit": p_acc.returncode,
        "seconds": acc_sec,
        "status": acc_doc.get("status"),
        "baseline_sha256": acc_doc.get("baseline_sha256") or acc_doc.get("source_snapshot_sha256"),
        "next_action": acc_doc.get("next_action"),
        "database_bootstrap_deferred": acc_doc.get("database_bootstrap_deferred"),
    }
    if p_acc.returncode != 0:
        accept_summary["raw"] = (acc_raw or acc_err)[:600]

    tbl_count = snap_doc.get("table_count") or snap_doc.get("object_count")
    if tbl_count is None and isinstance(snap_doc.get("tables"), list):
        tbl_count = len(snap_doc["tables"])

    return {
        "source_add": {"exit": 0, "seconds": add_sec, "source_id": source_id},
        "snapshot": {
            "exit": 0,
            "seconds": snap_sec,
            "source_snapshot_sha256": snap_sha,
            "table_count": tbl_count,
        },
        "accept": accept_summary,
        "seconds": round(time.perf_counter() - t0, 3),
        "errors": errors,
    }


def refresh_database_evidence(upgrade_mod, binary, work, source_id, secret_values):
    """Run database snapshot -> baseline accept after a schema drift wave."""
    errors = []
    t0 = time.perf_counter()
    p_snap = upgrade_mod.run(binary, work, "database", "snapshot", "--source", source_id, "--json", check=False)
    snap_doc, snap_raw, snap_err = _parse_json_output(p_snap, secret_values)
    snap_sha = snap_doc.get("source_snapshot_sha256") or ""
    if p_snap.returncode != 0 or not snap_sha:
        errors.append(f"drift snapshot exit={p_snap.returncode}: {(snap_raw or snap_err)[:300]}")
        return {"snapshot_exit": p_snap.returncode, "seconds": round(time.perf_counter() - t0, 3), "errors": errors, "raw": (snap_raw or snap_err)[:600]}

    p_acc = upgrade_mod.run(
        binary, work,
        "database", "baseline", "accept",
        "--source", source_id,
        "--snapshot-sha", snap_sha,
        "--json",
        check=False,
    )
    acc_doc, acc_raw, acc_err = _parse_json_output(p_acc, secret_values)
    if p_acc.returncode != 0:
        errors.append(f"drift baseline accept exit={p_acc.returncode}: {(acc_raw or acc_err)[:300]}")
    return {
        "snapshot_sha256": snap_sha,
        "accept_exit": p_acc.returncode,
        "accept_status": acc_doc.get("status"),
        "accept_next_action": acc_doc.get("next_action"),
        "seconds": round(time.perf_counter() - t0, 3),
        "errors": errors,
        **({"raw": (acc_raw or acc_err)[:600]} if p_acc.returncode != 0 else {}),
    }


def _asks_for_manual_bootstrap(msg):
    cmds = msg.get("next_commands") or []
    if any(isinstance(c, str) and "database cognition bootstrap" in c for c in cmds):
        return True
    na = str(msg.get("next_action") or "")
    return "database_bootstrap" in na and "maintain" not in na


def author_database_rounds(session, repo_name, budget, secret_values=(), max_rounds=100):
    """Drive database cognition to alignment using ONLY no-argument aoci_maintain.

    Fails immediately if Maintain returns stopped, requests manual
    `database cognition bootstrap`, or stalls in an interlock without candidates.
    """
    t0 = time.perf_counter()
    rounds = 0
    written = 0
    removed = 0
    sizes = []
    calls = {}
    authored_tables = []
    removed_refs = []
    removed_set = set()
    orphan_remove_stops = []
    seen_bootstrap = None
    stopped = None
    proof = None

    def timed(tool, tool_args=None):
        ts = time.perf_counter()
        raw = session.call(tool, tool_args)
        spent = time.perf_counter() - ts
        c = calls.setdefault(tool, [0, 0.0, 0.0])
        c[0] += 1
        c[1] += spent
        c[2] = max(c[2], spent)
        return raw

    while rounds < max_rounds:
        text = timed("aoci_maintain")
        safe_text = redact_secrets(text, secret_values)
        try:
            m = json.loads(text)
        except ValueError as exc:
            stopped = {"round": rounds + 1, "reason": f"non-json maintain: {exc}", "raw": safe_text[:1200]}
            break
        rounds += 1
        sizes.append(len(text.encode("utf-8")))

        if m.get("database_bootstrap") and seen_bootstrap is None:
            seen_bootstrap = m.get("database_bootstrap")

        if _asks_for_manual_bootstrap(m):
            stopped = {
                "round": rounds,
                "reason": "manual database cognition bootstrap requested",
                "status": m.get("status"),
                "next_action": m.get("next_action"),
                "next_commands": m.get("next_commands"),
                "raw": safe_text[:1500],
            }
            break

        status = m.get("status")
        if status == "applied" and m.get("aligned") is True:
            rounds -= 1
            sizes.pop()
            break

        orphans = [
            o for o in (m.get("orphan_remove_candidates") or [])
            if isinstance(o, str) and o.startswith("database://")
        ]
        cands = m.get("candidates") or []
        dbc = [
            c for c in cands
            if c.get("domain") == "database" or str(c.get("object_ref", "")).startswith("database://")
        ]

        # Database orphans require explicit aoci_remove_entry before Maintain
        # issues remaining candidates; Maintain signals this with status=stopped
        # and next_action=explicit_orphan_remove_or_resolve_blocker.
        if (
            status == "stopped"
            and m.get("next_action") == "explicit_orphan_remove_or_resolve_blocker"
            and orphans
            and not dbc
        ):
            repeated = [ref for ref in orphans if ref in removed_set]
            if repeated:
                stopped = {
                    "round": rounds,
                    "reason": f"interlock: orphan still reported after removal ({repeated[0]})",
                    "status": status,
                    "next_action": m.get("next_action"),
                    "raw": safe_text[:1500],
                }
                break
            orphan_remove_stops.append({
                "round": rounds,
                "status": status,
                "result": m.get("result"),
                "next_action": m.get("next_action"),
                "refs": list(orphans),
            })
            for ref in orphans:
                rt = timed("aoci_remove_entry", {"path": ref})
                safe_rt = redact_secrets(rt, secret_values)
                try:
                    rr = json.loads(rt)
                except ValueError:
                    rr = {}
                if rr.get("status") == "stopped" or "error" in rr:
                    stopped = {"round": rounds, "reason": f"remove_entry failed for {ref}", "raw": safe_rt[:1200]}
                    break
                removed += 1
                removed_refs.append(ref)
                removed_set.add(ref)
            if stopped:
                break
            continue

        if status == "stopped":
            stopped = {
                "round": rounds,
                "reason": "maintain returned stopped",
                "status": status,
                "result": m.get("result"),
                "next_action": m.get("next_action"),
                "findings": [f.get("code") for f in ((m.get("governance") or {}).get("findings") or [])][:10],
                "raw": safe_text[:1500],
            }
            break
        if status != "repair_required":
            stopped = {
                "round": rounds,
                "reason": f"unexpected maintain status {status!r}",
                "status": status,
                "result": m.get("result"),
                "next_action": m.get("next_action"),
                "raw": safe_text[:1500],
            }
            break

        if not dbc and orphans:
            for ref in orphans:
                rt = timed("aoci_remove_entry", {"path": ref})
                safe_rt = redact_secrets(rt, secret_values)
                try:
                    rr = json.loads(rt)
                except ValueError:
                    rr = {}
                if rr.get("status") == "stopped" or "error" in rr:
                    stopped = {"round": rounds, "reason": f"remove_entry failed for {ref}", "raw": safe_rt[:1200]}
                    break
                removed += 1
                removed_refs.append(ref)
                removed_set.add(ref)
            if stopped:
                break
            continue

        if not dbc:
            stopped = {
                "round": rounds,
                "reason": "interlock or stall: repair_required without database candidates or orphans",
                "status": status,
                "result": m.get("result"),
                "next_action": m.get("next_action"),
                "raw": safe_text[:1500],
            }
            break

        bid = dbc[0].get("batch_id") or (m.get("database_plan") or {}).get("batch_id")
        entries = []
        for c in dbc:
            ref = c["object_ref"]
            table = str(ref).rsplit("/", 1)[-1] or "table"
            authored_tables.append(table)
            entries.append({
                "object_ref": ref,
                "candidate_id": c["candidate_id"],
                "new_entry": template_table_entry(repo_name, table),
            })

        ut = timed("aoci_update_entry", {"batch_id": bid, "entries": entries})
        safe_ut = redact_secrets(ut, secret_values)
        try:
            r = json.loads(ut)
        except ValueError as exc:
            stopped = {"round": rounds, "reason": f"non-json update_entry: {exc}", "raw": safe_ut[:1200]}
            break
        if _asks_for_manual_bootstrap(r):
            stopped = {
                "round": rounds,
                "reason": "update_entry requested manual database cognition bootstrap",
                "raw": safe_ut[:1500],
            }
            break
        if r.get("status") != "applied":
            stopped = {
                "round": rounds,
                "reason": f"database update_entry status={r.get('status')!r}",
                "findings": (r.get("findings") or [])[:5],
                "raw": safe_ut[:1500],
            }
            break
        written += r.get("applied", 0)
        if r.get("terminal_proof"):
            proof = r.get("terminal_proof")

        # Also remove any database orphans reported alongside the batch.
        if orphans:
            for ref in orphans:
                rt = timed("aoci_remove_entry", {"path": ref})
                safe_rt = redact_secrets(rt, secret_values)
                try:
                    rr = json.loads(rt)
                except ValueError:
                    rr = {}
                if rr.get("status") == "stopped" or "error" in rr:
                    stopped = {"round": rounds, "reason": f"remove_entry failed for {ref}", "raw": safe_rt[:1200]}
                    break
                removed += 1
                removed_refs.append(ref)
            if stopped:
                break
            continue

        if proof and proof.get("aligned") is True and r.get("aligned") is True:
            break

    if rounds >= max_rounds and not stopped:
        stopped = {"round": rounds, "reason": f"exceeded max_rounds={max_rounds}"}

    mcp_calls = sum(c[0] for c in calls.values())
    return {
        "rounds": rounds,
        "mcp_calls": mcp_calls,
        "entries_written": written,
        "entries_removed": removed,
        "authored_tables": sorted(set(authored_tables)),
        "removed_refs": removed_refs,
        "orphan_remove_stops": orphan_remove_stops,
        "database_bootstrap": seen_bootstrap,
        "maintain_bytes_max": max(sizes) if sizes else 0,
        "maintain_bytes_avg": (sum(sizes) // len(sizes)) if sizes else 0,
        "over_budget_rounds": sum(1 for s in sizes if s > budget),
        "seconds": round(time.perf_counter() - t0, 2),
        "call_seconds": {
            tool: {"count": c[0], "total": round(c[1], 2), "max": round(c[2], 2), "avg": round(c[1] / c[0], 3)}
            for tool, c in sorted(calls.items())
        },
        "stopped": stopped,
    }

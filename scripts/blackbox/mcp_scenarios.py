#!/usr/bin/env python3
"""AOCI MCP scenario suite — black-box end-to-end tests over the public MCP + CLI
surfaces only. Write scenarios run against disposable fixture repositories; the
real repository is used read-only (delivery fault injection exploits its 7-chunk
chain). Safety properties, not implementation choices, are asserted; where the
contract permits multiple outcomes, the scenario records a CHARACTERIZATION.

Groups:
  A  delivery fault matrix   (real repo, read-only + fixture for config-change)
  B  write lifecycle         (fixture: missing/stale/repair/binding/orphan)
  C  crash recovery          (fixture: kill server mid-operation, prove no wedge)
  D  concurrency             (fixture: racing writers, snapshot-change mid-chain)
  E  authoring batch size    (fixture: team batch config, bounded transport)
  F  cognition-layer visibility (fixture: git-hidden Volumes, line-ending rewrite)
  H  pre-write hook          (fixture: aoci hook pretool under the Claude stdin-JSON and
                              Codex flag shapes; fail-open, Entry injection, strict stale block)
  N  next commands           (fixture: returned commands run as returned; attested cognition
                              stays uncertain, not invalid, under tree drift)
  O  optimization            (fixture: direct updates survive a completed optimization)
  P  path names              (fixture: special directory and file names, unspellable directory)
  T  human confirmation      (fixture: real pty, prompt must precede the read)
  U  status page             (fixture: the local page never disturbs a live governance cycle)
  W  host window             (every non-Overview response fits an ordinary host)

The run also checks that the scenario count published in the public READMEs and
in scripts/blackbox/README.md matches this run, so those numbers cannot drift.

Usage:  python3 scripts/blackbox/mcp_scenarios.py                 # every group, published order
        python3 scripts/blackbox/mcp_scenarios.py --group H --group O   # only these letters
        python3 scripts/blackbox/mcp_scenarios.py --list          # letters and what each runs
Env:    AOCI_REPO / AOCI_BIN 覆盖仓库与二进制路径（默认取本脚本所在仓库）;
        AOCI_SCENARIO_WORK 指定夹具目录并保留（默认系统临时目录、跑完清理）;
        AOCI_SCENARIO_KEEP=1 保留默认临时夹具以便排查。
Requires: a built binary; group A additionally needs the host repository to hold
an established multi-chunk overview (chunk_tokens 8000). Fixtures set their own
git identity; the host repository is never written.
"""
import argparse, base64, hashlib, json, os, random, re, select, shutil, subprocess, sys, tempfile, time
import urllib.parse, urllib.request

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
REAL = os.environ.get("AOCI_REPO", _REPO_DEFAULT)
BIN  = os.environ.get("AOCI_BIN", os.path.join(REAL, "build", "aoci"))
WORK = os.environ.get("AOCI_SCENARIO_WORK") or tempfile.mkdtemp(prefix="aoci-scenarios-")
_KEEP_WORK = bool(os.environ.get("AOCI_SCENARIO_KEEP")) or bool(os.environ.get("AOCI_SCENARIO_WORK"))
MARK = "<<<AOCI_OVERVIEW_CHUNK_BODY/v1>>>"
random.seed(20260814)

RESULTS = []  # (group, name, status, detail)  status: PASS/FAIL/CHAR
def record(group, name, status, detail=""):
    RESULTS.append((group, name, status, detail))
    print(f"{status:4} [{group}] {name}" + (f" | {detail[:160]}" if detail else ""))

# ---------------------------------------------------------------- host window
# Every tool result any host displays inline must fit that host's tool-result
# window. The gate is 48 KiB because the flagship host's window was measured,
# not assumed: current Claude Code spills any tool response past ~50 KB to a
# file and hands the model a 2 KB preview (bisected live on 2026-09-01/03:
# 49,429-byte responses enter the model context, 51,916-byte responses spill).
# The previous 64 KiB assumption certified responses that die on that host —
# a 52-table repository answered one Maintain with 53 KB, "passed" here, and
# spilled in production, forcing the model to parse the file with a script.
# The ledger records the UTF-8 size of every tools/call result the suites
# receive; the gate at the end asserts no non-Overview response crossed
# HOST_WINDOW_BYTES. Overview is chunked by its own configured budget and is
# reported but not gated here.
HOST_WINDOW_BYTES = 48 * 1024
RESPONSE_SIZES = []  # (tool, utf8 bytes, gated)
# Repositories whose team configuration deliberately raised the Code batch
# above the machine default (the wire-ceiling scenarios). A team that asks for
# 200 candidates a call has opted out of the default window; their responses
# are still measured and reported, just not gated.
TEAM_RAISED_BATCH_REPOS = set()


def mark_team_raised_batch(repo):
    TEAM_RAISED_BATCH_REPOS.add(os.path.abspath(repo))


def record_response_size(tool, resp, repo=None):
    try:
        text = "".join(c.get("text", "") for c in (resp.get("result") or {}).get("content") or []
                       if isinstance(c, dict))
    except Exception:
        text = ""
    gated = repo is None or os.path.abspath(repo) not in TEAM_RAISED_BATCH_REPOS
    RESPONSE_SIZES.append((tool, len(text.encode("utf-8")), gated))


def host_window_summary(limit=HOST_WINDOW_BYTES):
    """Return (ok, detail): the largest response per tool under default team
    configuration and whether every non-Overview tool stayed under the host
    window; ceiling-configured repositories are reported separately."""
    peak, raised = {}, {}
    for tool, size, gated in RESPONSE_SIZES:
        target = peak if gated else raised
        target[tool] = max(target.get(tool, 0), size)
    gated = {t: b for t, b in peak.items() if t != "aoci_overview"}
    worst = max(gated.values()) if gated else 0
    detail = "limit=%d calls=%d default-config peak: %s" % (limit, len(RESPONSE_SIZES),
             " ".join(f"{t.replace('aoci_', '')}={b}" for t, b in sorted(peak.items())))
    if raised:
        detail += " | team-raised-batch peak (not gated): " + \
            " ".join(f"{t.replace('aoci_', '')}={b}" for t, b in sorted(raised.items()))
    return worst <= limit, detail


# ---------------------------------------------------------------- MCP client
class Session:
    def __init__(self, repo, capabilities=None, on_request=None):
        """`capabilities` is what this client declares at initialize; `on_request`
        answers a request the server sends while a call is in flight (the
        elicitation/create of a host dialog), returning its result or None for
        method-not-found."""
        self.repo = repo
        self.on_request = on_request
        self.p = subprocess.Popen([BIN, "--repo", repo, "mcp"],
            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            text=True, encoding="utf-8", bufsize=1)
        self.stderr_capture = BoundedStderr(self.p.stderr)
        self.next_id = 1
        self.rpc("initialize", {"protocolVersion": "2025-06-18", "capabilities": capabilities or {},
                                "clientInfo": {"name": "aoci-scenarios", "version": "1.0"}})
        self.notify("notifications/initialized")
    def send_raw(self, line):
        self.p.stdin.write(line + "\n"); self.p.stdin.flush()
    def rpc(self, method, params=None, timeout=120):
        with rpc_deadline(self.p, method, timeout, getattr(self, "stderr_capture", None)):
            rid = self.next_id; self.next_id += 1
            msg = {"jsonrpc": "2.0", "id": rid, "method": method}
            if params is not None: msg["params"] = params
            self.send_raw(json.dumps(msg))
            while True:
                line = self.p.stdout.readline()
                if not line: raise RuntimeError(stderr_failure(getattr(self, "stderr_capture", None), "server closed stdout"))
                line = line.rstrip("\n")
                if not line: continue
                try: obj = json.loads(line)
                except Exception: continue
                if "method" in obj and "id" in obj:
                    self.answer(obj)
                    continue
                if obj.get("id") == rid: return obj

    def answer(self, request):
        result = self.on_request(request.get("method"), request.get("params") or {}) if self.on_request else None
        if result is None:
            reply = {"jsonrpc": "2.0", "id": request["id"], "error": {"code": -32601, "message": "method not found"}}
        else:
            reply = {"jsonrpc": "2.0", "id": request["id"], "result": result}
        self.send_raw(json.dumps(reply))

    def notify(self, method, params=None):
        msg = {"jsonrpc": "2.0", "method": method}
        if params is not None: msg["params"] = params
        self.send_raw(json.dumps(msg))
    def call(self, tool, args=None, timeout=180):
        resp = self.rpc("tools/call", {"name": tool, "arguments": args or {}}, timeout)
        record_response_size(tool, resp, self.repo)
        return resp
    def send_call_noread(self, tool, args):
        """Fire a tools/call without reading the response (for crash injection)."""
        rid = self.next_id; self.next_id += 1
        self.send_raw(json.dumps({"jsonrpc": "2.0", "id": rid, "method": "tools/call",
                                  "params": {"name": tool, "arguments": args}}))
        return rid
    def kill(self):
        try: self.p.kill(); self.p.wait(timeout=5)
        except Exception: pass
        finally: self.stderr_capture.finish()
    def close(self):
        try: self.p.stdin.close(); self.p.wait(timeout=10)
        except Exception: self.kill()
        finally: self.stderr_capture.finish()

def text_of(resp):
    if resp.get("error") is not None:
        return json.dumps(resp["error"]), True
    r = resp.get("result") or {}
    txt = "\n".join(c.get("text", "") for c in (r.get("content") or []) if c.get("type") == "text")
    return txt, bool(r.get("isError"))

def jload(text):
    try: return json.loads(text[text.index("{"):text.rindex("}") + 1])
    except Exception: return {}

def parse_kv(text):
    out = {}
    for ln in text.splitlines():
        mm = re.match(r"^([a-z_0-9.]+):\s*(.*)$", ln.strip())
        if mm:
            k, v = mm.group(1), mm.group(2)
            if v in ("true", "false"): out[k] = (v == "true")
            elif re.fullmatch(r"-?\d+", v): out[k] = int(v)
            else: out[k] = v
    return out

def meta_and_body(text):
    if MARK in text:
        head, body = text.split(MARK + "\n", 1)
        return jload(head), body
    kv = parse_kv(text)
    if "request_mode" in kv or "completed" in kv or "delivery_mode" in kv:
        return kv, None
    return jload(text), None

def is_rejection(text, err):
    return err or '"error"' in text or "error" in text.lower() or "invalid" in text.lower() or "stopped" in text.lower()

# ---------------------------------------------------------------- CLI helper
def cli(repo, *args, expect_ok=True):
    r = subprocess.run([BIN, "--repo", repo, *args, "--json"],
                       capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=120)
    body = {}
    try: body = json.loads(r.stdout)
    except Exception:
        try: body = jload(r.stdout)
        except Exception: pass
    return r.returncode, body, r.stdout, r.stderr

def sh(cwd, *args):
    r = subprocess.run(list(args), cwd=cwd, capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=120)
    if r.returncode != 0:
        raise RuntimeError(f"{args}: {r.stderr[:300]}")
    return r.stdout

# ---------------------------------------------------------------- fixture
# init generates governed sources of its own: the AGENTS.md contract block and
# the .gitattributes that keeps a Windows checkout from rewriting every Volume.
# Both are ordinary authoring targets, so fixture expectations count them.
INIT_GENERATED_TARGETS = 2

def make_fixture(name, nfiles, batch_entries=None):
    """Fresh Volumes fixture with nfiles source files. `batch_entries` pins the
    team Code batch size (a scenario that wants one call to carry the whole
    fixture sets the 200 wire ceiling); None keeps the machine default."""
    d = os.path.join(WORK, name)
    shutil.rmtree(d, ignore_errors=True)
    os.makedirs(os.path.join(d, "pkg"))
    for i in range(1, nfiles + 1):
        with open(os.path.join(d, "pkg", f"f{i:03}.go"), "w") as f:
            f.write(f"package pkg\n\n// fixture unit {i}: independent constant provider\nfunc F{i:03}() int {{ return {i} }}\n")
    sh(d, "git", "init", "-q")
    sh(d, "git", "config", "user.email", "fixture@test.invalid")
    sh(d, "git", "config", "user.name", "fixture")
    sh(d, "git", "add", "-A")
    sh(d, "git", "commit", "-q", "-m", "fixture")
    rc, _, out, errs = cli(d, "init", "--locale", "en-US")
    if rc != 0: raise RuntimeError(f"init failed: {out[:200]} {errs[:200]}")
    if batch_entries is not None:
        rc, _, out, errs = cli(d, "config", "set", "code_cognition_batch_entries", str(batch_entries))
        if rc != 0: raise RuntimeError(f"config set code_cognition_batch_entries failed: {out[:200]} {errs[:200]}")
        if batch_entries > 50:
            # The transport budget is the operative bound; a fixture that wants
            # the wire ceiling per batch raises it to the maximum as well.
            rc, _, out, errs = cli(d, "config", "set", "maintain_transport_budget_bytes", str(192 * 1024))
            if rc != 0: raise RuntimeError(f"config set maintain_transport_budget_bytes failed: {out[:200]} {errs[:200]}")
        mark_team_raised_batch(d)
    rc, _, out, errs = cli(d, "scan")
    if rc != 0: raise RuntimeError(f"scan failed: {out[:200]} {errs[:200]}")
    return d

def maintain(s):
    t, err = text_of(s.call("aoci_maintain"))
    return jload(t), t, err

def entry_line(path, i=None, s_field="-"):
    base = os.path.basename(path)
    if base == "AGENTS.md":
        return f"{base}[CG5T]: F:Defines fixture repository integration guidance | R:- | A:- | S:{s_field}"
    n = i if i is not None else int(re.sub(r"\D", "", base) or 0)
    return f"{base}[CG5T]: F:Provides fixture constant unit {n} | R:- | A:- | S:{s_field}"

def submit_batch(s, m, mutate=None, extra=None):
    """Build the complete update_entry request from a maintain result; `mutate`
    may edit the entries list (for fault injection) before sending, `extra`
    adds top-level fields such as observe_review or removals."""
    cands = m.get("candidates") or []
    batch = (m.get("code_plan") or {}).get("batch_id") or (cands[0].get("batch_id") if cands else "")
    entries = [{"path": c["path"], "source_sha256": c["source_sha256"],
                "candidate_id": c["candidate_id"], "new_entry": entry_line(c["path"])}
               for c in cands]
    if mutate: mutate(entries)
    request = {"code_batch_id": batch, "entries": entries}
    if extra: request.update(extra)
    t, err = text_of(s.call("aoci_update_entry", request, timeout=300))
    return jload(t), t, err

def land_write(fx, fname, ftext):
    """Mutate a fixture file and apply its entry with the given F text."""
    with open(os.path.join(fx, "pkg", fname), "a") as f:
        f.write(f"\n// land_write mutation for {ftext}\n")
    sw = Session(fx)
    m, t, err = maintain(sw)
    c = (m.get("candidates") or [{}])[0]
    tw, _ = text_of(sw.call("aoci_update_entry", {"code_batch_id": (m.get("code_plan") or {}).get("batch_id"),
        "entries": [{"path": c.get("path"), "source_sha256": c.get("source_sha256"),
                     "candidate_id": c.get("candidate_id"),
                     "new_entry": f"{os.path.basename(c.get('path',''))}[CG5T]: F:{ftext} | R:- | A:- | S:-"}]}))
    sw.close()
    return jload(tw).get("status")

def fixture_aligned(repo):
    rc, v, _, _ = cli(repo, "verify")
    aligned = bool((v.get("governance") or {}).get("governance_aligned") or v.get("governance_aligned"))
    return rc == 0 and aligned, v

# ================================================================ GROUP A
def group_a():
    """Delivery fault matrix on the host repository's chunk chain: replayed,
    tampered, and cross-process cursors (read-only)."""
    g = "A"
    # -- A1 replay + A2 tamper + A3 sha tamper + A4 cross-session: real repo chain
    s = Session(REAL)
    t, err = text_of(s.call("aoci_overview"))
    m1, _ = meta_and_body(t)
    cur1 = m1.get("next_cursor")
    if not cur1:
        record(g, "chain-setup", "FAIL", "real repo overview did not chunk"); s.close(); return
    t, err = text_of(s.call("aoci_overview", {"cursor": cur1}))
    m2, _ = meta_and_body(t)
    cur2 = m2.get("next_cursor")

    # A1: replay an already-consumed cursor (cur1 again after advancing to cur2).
    # Documented: an exact replay of a genuine cursor idempotently re-serves the
    # identical Chunk bytes (spec/public/aoci-overview-delivery-v1.txt, cursor §).
    t, err = text_of(s.call("aoci_overview", {"cursor": cur1}))
    mrep, brep = meta_and_body(t)
    if brep is not None and hashlib.sha256(brep.encode()).hexdigest() == m2.get("chunk_sha256"):
        record(g, "A1.replayed-cursor", "PASS", "idempotent re-serve of identical chunk bytes")
    else:
        record(g, "A1.replayed-cursor", "FAIL", t[:200])

    # A2: tampered ordinal inside the cursor (switched to another chunk's ordinal)
    parts = cur2.split(":")
    v2 = parts[0] == "v2"
    ordinal_offset = 2 if v2 else 2
    ordinal_parts = parts.copy()
    # Use chunk 2's first_entry_ordinal (a real other chunk's ordinal; cur2 targets chunk 3).
    other_ord = m2.get("first_entry_ordinal")
    ordinal_parts[ordinal_offset] = str(other_ord if other_ord and str(other_ord) != parts[ordinal_offset] else int(parts[ordinal_offset]) + 37)
    bad_ord = ":".join(ordinal_parts)
    t, err = text_of(s.call("aoci_overview", {"cursor": bad_ord}))
    a2_ok = is_rejection(t, err) and (not v2 or "overview_cursor_chain_mismatch" in t)
    record(g, "A2.tampered-ordinal", "PASS" if a2_ok else "FAIL", t[:150])

    # A3: v2 tamper coverage (delivery_id flip, mac flip, truncated, extra segment,
    # legacy 7-part v2 shape); v1 tampered previous-chunk sha.
    if v2:
        id_parts = parts.copy()
        id_parts[1] = id_parts[1][:-1] + ("0" if id_parts[1][-1] != "0" else "1")
        mac_parts = parts.copy()
        mac_parts[3] = mac_parts[3][:-1] + ("0" if mac_parts[3][-1] != "0" else "1")
        legacy_7part = f"v2:{parts[1]}:{m2['index_sha256']}:{m2['chunk_tokens']}:{parts[2]}:{m2['chunk_sha256']}:{'0'*64}"
        a3_cases = [
            ("id_flip", ":".join(id_parts), "overview_session_unavailable_restart_required"),
            ("mac_flip", ":".join(mac_parts), "overview_cursor_chain_mismatch"),
            ("uppercase_mac", ":".join([parts[0], parts[1], parts[2], parts[3].upper()]), "overview_cursor_invalid"),
            ("uppercase_prefix", "V2:" + cur2[3:], "overview_cursor_invalid"),
            ("leading_space", " " + cur2, "overview_cursor_invalid"),
            ("truncated", ":".join(parts[:-1]), "overview_cursor_invalid"),
            ("extra_segment", cur2 + ":extra", "overview_cursor_invalid"),
            ("legacy_7part", legacy_7part, "overview_cursor_invalid"),
        ]
        a3_failed = []
        if len(cur2) > 60:
            a3_failed.append(f"len({len(cur2)}>60)")
        for cname, bad_cur, want_code in a3_cases:
            ct, cerr = text_of(s.call("aoci_overview", {"cursor": bad_cur}))
            if not (is_rejection(ct, cerr) and want_code in ct):
                a3_failed.append(f"{cname}({ct[:60]})")
        record(g, "A3.tampered-prev-sha", "PASS" if not a3_failed else "FAIL",
               f"v2 compact cursor (len={len(cur2)}<=60) rejected id_flip, mac_flip, uppercase_mac, uppercase_prefix, leading_space, truncated, extra_segment, legacy_7part"
               if not a3_failed else f"failed={a3_failed}")
    else:
        sha_parts = parts.copy()
        sha_parts[3] = "0" * 64
        bad_sha = ":".join(sha_parts)
        t, err = text_of(s.call("aoci_overview", {"cursor": bad_sha}))
        record(g, "A3.tampered-prev-sha", "PASS" if is_rejection(t, err) else "FAIL", t[:150])

    # A4: v2 state is intentionally ephemeral and must reject after restart.
    # Legacy v1 remains reconstructable with live governance validation.
    s2 = Session(REAL)
    t, err = text_of(s2.call("aoci_overview", {"cursor": cur2}))
    mx, bx = meta_and_body(t)
    if v2:
        rejected = bx is None and is_rejection(t, err) and "overview_session_unavailable_restart_required" in t
        # Keep the old v1 wire compatibility promise using chunk 2's public receipt fields.
        legacy_cursor = f"{m2['index_sha256']}:{m2['chunk_tokens']}:{parts[2]}:{m2['chunk_sha256']}"
        legacy_text, legacy_err = text_of(s2.call("aoci_overview", {"cursor": legacy_cursor}))
        legacy_meta, legacy_body = meta_and_body(legacy_text)
        original_text, original_err = text_of(s.call("aoci_overview", {"cursor": cur2}))
        original_meta, original_body = meta_and_body(original_text)
        compatible = (not legacy_err and not original_err and legacy_body is not None
                      and legacy_body == original_body
                      and legacy_meta.get("chunk_sha256") == original_meta.get("chunk_sha256"))
        ok = rejected and compatible
        record(g, "A4.cross-session-cursor", "PASS" if ok else "FAIL",
               "v2 rejected safely after restart; v1 reconstructs identical chunk bytes"
               if ok else f"v2_rejected={rejected} v1_compatible={compatible}: {t[:100]}")
    elif bx is not None:
        ok = hashlib.sha256(bx.encode()).hexdigest() == mx.get("chunk_sha256")
        record(g, "A4.cross-session-cursor", "PASS" if ok else "FAIL",
               "deterministic re-derivation, chunk sha self-consistent" if ok else "served chunk failed its own sha")
    else:
        record(g, "A4.cross-session-cursor", "FAIL", t[:150])
    s.close(); s2.close()

    # A6: the #114 loop breaker. A compaction reload that is itself compacted
    # before it is proven makes the next reload a capacity stop (no body, the
    # generation consumed) instead of another chain; check_only shows the
    # plan and the verdict first; an explicit request with nothing pending
    # still delivers; the verdict dies with the server process.
    COMPACTION = ["context_compaction"]
    s = Session(REAL)
    t, err = text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": "a6-compact-1"}))
    first, _ = meta_and_body(t)
    stop_text, stop_err = text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": "a6-compact-2"}))
    stop = parse_kv(stop_text)
    check_text, _ = text_of(s.call("aoci_overview", {"check_only": True}))
    check = jload(check_text)
    again = parse_kv(text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": "a6-compact-3"}))[0])
    explicit, _ = meta_and_body(text_of(s.call("aoci_overview"))[0])
    s.close()
    s2 = Session(REAL)
    fresh, _ = meta_and_body(text_of(s2.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": "a6-compact-4"}))[0])
    s2.close()
    capacity = check.get("host_capacity") or {}
    plan = check.get("delivery_plan") or {}
    checks = {
        "first_reload_chunked": first.get("continuation_required") is True and first.get("chunk_index") == 1,
        "stop_mode": stop.get("delivery_mode") == "capacity_stop" and stop.get("fallback_reason") == "host_context_capacity_exceeded",
        "stop_has_no_body": MARK not in stop_text and "<<<AOCI_OVERVIEW_BODY_BEGIN" not in stop_text and not stop_err,
        "stop_consumes": stop.get("completed") is False and stop.get("refresh_status") == "refresh_not_required"
                         and stop.get("delivery_guidance") == "full_system_claim_disabled_source_bound_task_continuation_allowed",
        "stop_names_interrupted_chunk": stop.get("interrupted_chunks_served") == 1 and str(stop.get("interrupted_delivery_chain_id", "")).startswith("chain-"),
        "check_only_plan_and_verdict": capacity.get("verdict") is True and capacity.get("compaction_reload") == "capacity_stop"
                                        and plan.get("chunk_count") == first.get("chunk_count"),
        "later_reload_stops": again.get("delivery_mode") == "capacity_stop" and again.get("capacity_interruptions") == 1,
        "explicit_request_delivers": explicit.get("chunk_index") == 1,
        "new_process_has_no_verdict": fresh.get("chunk_index") == 1,
    }
    failed = [name for name, ok in checks.items() if not ok]
    record(g, "A6.compaction-reload-capacity-stop", "PASS" if not failed else "FAIL",
           "interrupted reload stops; plan and verdict visible; explicit and new-process reloads deliver"
           if not failed else f"failed={failed} stop={stop_text[:160]}")

    # A7: a Host confirmation echoes a hash the first Chunk prints, and an
    # unchanged index has the hash it had before. It counts only for a body
    # the server sent to its end since the session's last fresh request: a
    # reload that fetched one Chunk is not confirmed by the earlier proof, the
    # superseded chain's cursor asks for a restart, and the reload followed to
    # its end confirms.
    def chain(s, args):
        t, _ = text_of(s.call("aoci_overview", args))
        meta, _ = meta_and_body(t)
        return meta
    def to_end(s, meta):
        while meta.get("continuation_required"):
            meta = chain(s, {"cursor": meta["next_cursor"]})
        return meta
    s = Session(REAL)
    first = chain(s, {})
    confirmation = {"host_delivery_confirmation": {"version": "overview-delivery-receipt/v1",
        "body_sha256": first.get("body_sha256"), "body_bytes": first.get("body_utf8_bytes"), "end_marker_observed": True}}
    def confirm(s):
        return parse_kv(text_of(s.call("aoci_overview", confirmation))[0])
    early = confirm(s)
    to_end(s, first)
    done = confirm(s)
    reload = chain(s, {"refresh_reasons": COMPACTION, "refresh_event_id": "a7-compact-1"})
    replayed = confirm(s)
    old_text, old_err = text_of(s.call("aoci_overview", {"cursor": first.get("next_cursor")}))
    to_end(s, reload)
    reread = confirm(s)
    s.close()
    s3 = Session(REAL)
    foreign = confirm(s3)
    s3.close()
    def sent(r): return r.get("host_delivery_status") == "host_delivery_confirmed" and r.get("server_delivery_complete") is True
    def unsent(r): return r.get("host_delivery_status") == "host_delivery_incomplete" and r.get("server_delivery_complete") is False
    checks = {
        "before_the_end": unsent(early), "sent_to_its_end": sent(done),
        "reload_same_body": reload.get("body_sha256") == first.get("body_sha256") and reload.get("chunk_index") == 1,
        "earlier_proof_after_one_chunk": unsent(replayed),
        "superseded_cursor_restarts": is_rejection(old_text, old_err) and "overview_session_unavailable_restart_required" in old_text,
        "reload_read_to_its_end": sent(reread), "new_process_was_sent_nothing": unsent(foreign),
    }
    failed = [name for name, ok in checks.items() if not ok]
    record(g, "A7.confirmation-needs-the-chain-sent", "PASS" if not failed else "FAIL",
           "a confirmation counts only for a body sent to its end since the last fresh request"
           if not failed else f"failed={failed} replayed={replayed.get('host_delivery_status')}/{replayed.get('server_delivery_complete')}")

    # A8: #236 — a server-rejected continuation cursor (1-char HMAC mismatch)
    # on an open compaction reload must not poison the next fresh compaction
    # declaration into capacity_stop; a subsequent fault-free interruption
    # still trips capacity_stop.
    s = Session(REAL)
    first_a8_text, first_a8_err = text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": "a8-compact-1"}))
    first_a8, _ = meta_and_body(first_a8_text)
    cur_a8 = (first_a8 or {}).get("next_cursor") or ""
    bad_cur_a8 = cur_a8[:-1] + ("0" if cur_a8[-1:] != "0" else "1") if cur_a8 else ""
    bad_text, bad_err = text_of(s.call("aoci_overview", {"cursor": bad_cur_a8}))
    second_a8_text, second_a8_err = text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": "a8-compact-2"}))
    second_a8, _ = meta_and_body(second_a8_text)
    third_a8_text, third_a8_err = text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": "a8-compact-3"}))
    third_a8 = parse_kv(third_a8_text)
    s.close()
    a8_checks = {
        "first_chunked": not first_a8_err and first_a8 is not None and first_a8.get("continuation_required") is True and bool(cur_a8),
        "bad_cursor_rejected": is_rejection(bad_text, bad_err) and "overview_cursor_chain_mismatch" in bad_text,
        "ev2_delivers_normally": not second_a8_err and second_a8 is not None and second_a8.get("chunk_index") == 1
                                 and second_a8.get("delivery_mode") == "chunked_full",
        "fault_free_ev3_still_stops": not third_a8_err and third_a8.get("delivery_mode") == "capacity_stop"
                                      and third_a8.get("fallback_reason") == "host_context_capacity_exceeded",
    }
    a8_failed = [name for name, ok in a8_checks.items() if not ok]
    record(g, "A8.cursor-rejection-does-not-trigger-capacity-stop", "PASS" if not a8_failed else "FAIL",
           "bad cursor exempts only the damaged reload; fault-free interruption still stops"
           if not a8_failed else f"failed={a8_failed} bad={bad_text[:80]} ev2={second_a8_text[:80]} ev3={third_a8_text[:80]}")

    # A9: #236 termination bound — an owner gets at most one damaged-reload
    # exemption between proven completions. Repeating the bad-cursor-then-compact
    # sequence on ev1 and ev2 must still stop at capacity_stop on ev3.
    s = Session(REAL)
    first_a9_text, first_a9_err = text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": "a9-compact-1"}))
    first_a9, _ = meta_and_body(first_a9_text)
    cur1_a9 = (first_a9 or {}).get("next_cursor") or ""
    bad1_a9 = cur1_a9[:-1] + ("0" if cur1_a9[-1:] != "0" else "1") if cur1_a9 else ""
    bad1_text, bad1_err = text_of(s.call("aoci_overview", {"cursor": bad1_a9}))
    second_a9_text, second_a9_err = text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": "a9-compact-2"}))
    second_a9, _ = meta_and_body(second_a9_text)
    cur2_a9 = (second_a9 or {}).get("next_cursor") or ""
    bad2_a9 = cur2_a9[:-1] + ("0" if cur2_a9[-1:] != "0" else "1") if cur2_a9 else ""
    bad2_text, bad2_err = text_of(s.call("aoci_overview", {"cursor": bad2_a9}))
    third_a9_text, third_a9_err = text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": "a9-compact-3"}))
    third_a9 = parse_kv(third_a9_text)
    s.close()
    a9_checks = {
        "first_chunked": not first_a9_err and first_a9 is not None and first_a9.get("continuation_required") is True and bool(cur1_a9),
        "ev1_bad_cursor_rejected": is_rejection(bad1_text, bad1_err) and "overview_cursor_chain_mismatch" in bad1_text,
        "ev2_exempt_delivers": not second_a9_err and second_a9 is not None and second_a9.get("chunk_index") == 1
                               and second_a9.get("delivery_mode") == "chunked_full" and bool(cur2_a9),
        "ev2_bad_cursor_rejected": is_rejection(bad2_text, bad2_err) and "overview_cursor_chain_mismatch" in bad2_text,
        "second_damaged_ev3_stops": not third_a9_err and third_a9.get("delivery_mode") == "capacity_stop"
                                    and third_a9.get("fallback_reason") == "host_context_capacity_exceeded",
    }
    a9_failed = [name for name, ok in a9_checks.items() if not ok]
    record(g, "A9.second-damaged-reload-still-triggers-capacity-stop", "PASS" if not a9_failed else "FAIL",
           "exemption is bounded to one damaged reload per proven completion; second damaged reload stops"
           if not a9_failed else f"failed={a9_failed} ev2={second_a9_text[:80]} ev3={third_a9_text[:80]}")

    # A10: t19 — alternating a damaged reload with a fully served reload whose
    # attestation is wrong and end_marker_observed=false must NOT re-arm the
    # exemption; it must reach capacity_stop in finite steps.
    s = Session(REAL)
    a10_stopped = False
    a10_failed_reasons = []
    a10_proofs_scored = 0
    a10_trace = []
    for rnd in range(1, 5):
        e_text, e_err = text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": f"a10-d-{rnd}"}))
        if e_err:
            a10_failed_reasons.append(f"d{rnd}_err={e_text[:80]}")
            break
        e_kv = parse_kv(e_text)
        if e_kv.get("delivery_mode") == "capacity_stop":
            a10_stopped = True
            a10_trace.append(f"d{rnd}:STOP")
            break
        e_meta, _ = meta_and_body(e_text)
        cur = (e_meta or {}).get("next_cursor") or ""
        if not cur:
            a10_failed_reasons.append(f"d{rnd}_no_cursor")
            break
        bad = cur[:-1] + ("0" if cur[-1:] != "0" else "1")
        bad_t, bad_err = text_of(s.call("aoci_overview", {"cursor": bad}))
        if not (is_rejection(bad_t, bad_err) and "overview_cursor_chain_mismatch" in bad_t):
            a10_failed_reasons.append(f"d{rnd}_bad_cursor={bad_t[:80]}")
            break
        a10_trace.append(f"d{rnd}:dmg")

        f_text, f_err = text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": f"a10-f-{rnd}"}))
        if f_err:
            a10_failed_reasons.append(f"f{rnd}_err={f_text[:80]}")
            break
        f_kv = parse_kv(f_text)
        if f_kv.get("delivery_mode") == "capacity_stop":
            a10_stopped = True
            a10_trace.append(f"f{rnd}:STOP")
            break
        f_meta, _ = meta_and_body(f_text)
        if not f_meta:
            a10_failed_reasons.append(f"f{rnd}_no_meta")
            break
        last_meta = f_meta
        cur = last_meta.get("next_cursor") or ""
        hops = 0
        while cur and hops < 16:
            nt, nt_err = text_of(s.call("aoci_overview", {"cursor": cur}))
            nm, _ = meta_and_body(nt)
            if nt_err or not nm:
                a10_failed_reasons.append(f"f{rnd}_hop{hops}_err={nt[:80]}")
                break
            last_meta = nm
            cur = nm.get("next_cursor") or ""
            hops += 1
        if a10_failed_reasons:
            break
        if not last_meta.get("completed"):
            a10_failed_reasons.append(f"f{rnd}_not_completed")
            break
        ords = last_meta.get("challenge_ordinals") or []
        if isinstance(ords, str):
            ords = [int(x) for x in ords.replace("[", "").replace("]", "").replace(",", " ").split() if x.isdigit()]
        if not ords:
            a10_failed_reasons.append(f"f{rnd}_no_challenge_ordinals")
            break
        entry_count = int(last_meta.get("challenge_entry_count") or f_meta.get("entry_count") or 0)
        est_tokens = int(f_meta.get("estimated_tokens") or 0)
        wrong_answers = [
            {"ordinal": int(o), "object_identity": "code:wrong.go", "tag": "CD5T", "core_f": "wrong answer"}
            for o in ords
        ]
        proof_text, proof_err = text_of(s.call("aoci_overview", {
            "host_delivery_confirmation": {
                "version": "overview-delivery-receipt/v1",
                "body_sha256": f_meta.get("body_sha256", ""),
                "body_bytes": int(f_meta.get("body_utf8_bytes") or 0),
                "end_marker_observed": False,
            },
            "model_cognition_attestation": {
                "version": "model-cognition-attestation/v1",
                "index_sha256": last_meta.get("challenge_index_sha256") or last_meta.get("index_sha256", ""),
                "entry_sequence_sha256": last_meta.get("challenge_entry_sequence_sha256", ""),
                "entry_count": entry_count,
                "challenge_digest": last_meta.get("challenge_digest", ""),
                "reported_entry_count": entry_count,
                "reported_estimated_tokens": est_tokens,
                "coverage_percent": 100,
                "system_mastery_percent": 10,
                "confidence_percent": 10,
                "truncation_detected": False,
                "unseen_sections": [],
                "uncertainty_reasons": [],
                "challenge_answers": wrong_answers,
            },
        }))
        proof_kv = parse_kv(proof_text)
        if proof_err or proof_kv.get("delivery_mode") != "attestation" or \
                proof_kv.get("host_delivery_status") != "host_delivery_incomplete" or \
                proof_kv.get("model_attestation") != "fail":
            a10_failed_reasons.append(
                f"f{rnd}_proof_rejected(err={proof_err},mode={proof_kv.get('delivery_mode')},"
                f"host={proof_kv.get('host_delivery_status')},att={proof_kv.get('model_attestation')}): {proof_text[:100]}"
            )
            break
        a10_proofs_scored += 1
        a10_trace.append(f"f{rnd}:failed_proof")
    s.close()
    a10_ok = a10_stopped and not a10_failed_reasons and a10_proofs_scored >= 1
    record(g, "A10.failed-proof-does-not-rearm-exemption", "PASS" if a10_ok else "FAIL",
           f"stopped in finite steps after {a10_proofs_scored} scored failed proof(s): {' '.join(a10_trace)}"
           if a10_ok else f"stopped={a10_stopped} proofs={a10_proofs_scored} reasons={a10_failed_reasons} trace={' '.join(a10_trace)}")

    # A11: 1-char damage in the v2 delivery-ID segment (rejected with
    # overview_session_unavailable_restart_required) still exempts the next
    # compaction reload, while a subsequent fault-free interruption stops.
    s = Session(REAL)
    first_a11_text, first_a11_err = text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": "a11-compact-1"}))
    first_a11, _ = meta_and_body(first_a11_text)
    cur_a11 = (first_a11 or {}).get("next_cursor") or ""
    parts_a11 = cur_a11.split(":")
    bad_id_a11 = ""
    if len(parts_a11) == 4 and parts_a11[1]:
        parts_a11[1] = parts_a11[1][:-1] + ("0" if parts_a11[1][-1] != "0" else "1")
        bad_id_a11 = ":".join(parts_a11)
    bad_id_text, bad_id_err = text_of(s.call("aoci_overview", {"cursor": bad_id_a11}))
    ev2_a11_text, ev2_a11_err = text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": "a11-compact-2"}))
    ev2_a11, _ = meta_and_body(ev2_a11_text)
    ev3_a11_text, ev3_a11_err = text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": "a11-compact-3"}))
    ev3_a11 = parse_kv(ev3_a11_text)
    s.close()
    a11_checks = {
        "first_chunked": not first_a11_err and first_a11 is not None and first_a11.get("continuation_required") is True and bool(bad_id_a11),
        "id_flip_rejected": is_rejection(bad_id_text, bad_id_err) and "overview_session_unavailable_restart_required" in bad_id_text,
        "ev2_delivers": not ev2_a11_err and ev2_a11 is not None and ev2_a11.get("chunk_index") == 1
                        and ev2_a11.get("delivery_mode") == "chunked_full",
        "ev3_fault_free_stops": not ev3_a11_err and ev3_a11.get("delivery_mode") == "capacity_stop"
                                and ev3_a11.get("fallback_reason") == "host_context_capacity_exceeded",
    }
    a11_failed = [name for name, ok in a11_checks.items() if not ok]
    record(g, "A11.damaged-delivery-id-segment-exempts-next-reload", "PASS" if not a11_failed else "FAIL",
           "damaged delivery-id segment exempts ev2; fault-free ev3 still stops"
           if not a11_failed else f"failed={a11_failed} bad={bad_id_text[:80]} ev2={ev2_a11_text[:80]} ev3={ev3_a11_text[:80]}")

    # A12: multi-conversation shared stdio MCP session — conversation A starts a
    # compaction reload and reads chunk 2, conversation B declares a fresh
    # context_compaction on the same session (getting capacity_stop without
    # superseding A), and A continues its chain in order to completion.
    # Continuing the blamed chain retracts the false capacity verdict BEFORE any
    # confirmation is submitted; the pre-compaction chain's own confirmation is
    # still rejected as incomplete/stale; a fresh ordinary full Overview in the
    # current generation delivers, confirms, closes the armed attempt, and
    # unblocks B's next compaction reload.
    s = Session(REAL)
    a12_ch1_text, a12_ch1_err = text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": "a12-conv-a-1"}))
    a12_ch1, _ = meta_and_body(a12_ch1_text)
    a12_cur = (a12_ch1 or {}).get("next_cursor") or ""
    a12_ch2_text, a12_ch2_err = text_of(s.call("aoci_overview", {"cursor": a12_cur})) if a12_cur else ("", True)
    a12_ch2, _ = meta_and_body(a12_ch2_text) if not a12_ch2_err else (None, None)
    a12_stop_text, a12_stop_err = text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": "a12-conv-b-1"}))
    a12_stop = parse_kv(a12_stop_text)
    a12_chk_before_text, a12_chk_before_err = text_of(s.call("aoci_overview", {"check_only": True}))
    a12_chk_before = jload(a12_chk_before_text) if not a12_chk_before_err else {}
    a12_cap_before = a12_chk_before.get("host_capacity") or {}
    a12_last = a12_ch2 or {}
    a12_drain_err = False
    a12_hops = 0
    while a12_last.get("continuation_required") and a12_hops < 128:
        nt, nt_err = text_of(s.call("aoci_overview", {"cursor": a12_last["next_cursor"]}))
        nm, _ = meta_and_body(nt)
        if nt_err or not nm:
            a12_drain_err = True
            break
        a12_last = nm
        a12_hops += 1
    # Check capacity state BEFORE any confirmation or fresh delivery!
    a12_chk_after_text, a12_chk_after_err = text_of(s.call("aoci_overview", {"check_only": True}))
    a12_chk_after = jload(a12_chk_after_text) if not a12_chk_after_err else {}
    a12_cap_after = a12_chk_after.get("host_capacity") or {}
    a12_old_confirm_text, a12_old_confirm_err = text_of(s.call("aoci_overview", {
        "host_delivery_confirmation": {
            "version": "overview-delivery-receipt/v1",
            "body_sha256": (a12_ch1 or {}).get("body_sha256", ""),
            "body_bytes": int((a12_ch1 or {}).get("body_utf8_bytes") or 0),
            "end_marker_observed": True,
        }
    }))
    a12_old_confirm = parse_kv(a12_old_confirm_text)
    # Fresh ordinary Overview in the current generation delivers and confirms cleanly.
    a12_fresh_text, a12_fresh_err = text_of(s.call("aoci_overview", {}))
    a12_fresh, _ = meta_and_body(a12_fresh_text)
    a12_fresh_last = a12_fresh or {}
    a12_fresh_drain_err = False
    a12_fresh_hops = 0
    while a12_fresh_last.get("continuation_required") and a12_fresh_hops < 128:
        nt, nt_err = text_of(s.call("aoci_overview", {"cursor": a12_fresh_last["next_cursor"]}))
        nm, _ = meta_and_body(nt)
        if nt_err or not nm:
            a12_fresh_drain_err = True
            break
        a12_fresh_last = nm
        a12_fresh_hops += 1
    a12_fresh_confirm_text, a12_fresh_confirm_err = text_of(s.call("aoci_overview", {
        "host_delivery_confirmation": {
            "version": "overview-delivery-receipt/v1",
            "body_sha256": (a12_fresh or {}).get("body_sha256", ""),
            "body_bytes": int((a12_fresh or {}).get("body_utf8_bytes") or 0),
            "end_marker_observed": True,
        }
    }))
    a12_fresh_confirm = parse_kv(a12_fresh_confirm_text)
    a12_next_text, a12_next_err = text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": "a12-conv-b-2"}))
    a12_next, _ = meta_and_body(a12_next_text)
    s.close()
    a12_checks = {
        "a_started_and_chunk2": not a12_ch1_err and not a12_ch2_err and (a12_ch1 or {}).get("chunk_index") == 1
                                and (a12_ch2 or {}).get("chunk_index") == 2 and (a12_ch2 or {}).get("continuation_required") is True,
        "b_initially_stops_at_chunk2": not a12_stop_err and a12_stop.get("delivery_mode") == "capacity_stop"
                                       and a12_stop.get("interrupted_chunks_served") == 2,
        "verdict_active_before_resume": not a12_chk_before_err and a12_cap_before.get("verdict") is True
                                        and a12_cap_before.get("compaction_reload") == "capacity_stop",
        "a_drains_to_completion": not a12_drain_err and a12_last.get("completed") is True,
        "verdict_revoked_before_confirmation": not a12_chk_after_err and a12_cap_after.get("verdict") is False
                                               and a12_cap_after.get("compaction_reload") == "deliver",
        "pre_compaction_chain_confirmation_rejected": not a12_old_confirm_err
                                                      and a12_old_confirm.get("host_delivery_status") == "host_delivery_incomplete"
                                                      and a12_old_confirm.get("server_delivery_complete") is False,
        "fresh_ordinary_delivery_confirms": not a12_fresh_err and not a12_fresh_drain_err and not a12_fresh_confirm_err
                                            and a12_fresh_last.get("completed") is True
                                            and a12_fresh_confirm.get("host_delivery_status") == "host_delivery_confirmed"
                                            and a12_fresh_confirm.get("server_delivery_complete") is True,
        "b_next_compaction_delivers": not a12_next_err and a12_next is not None
                                      and a12_next.get("chunk_index") == 1 and a12_next.get("delivery_mode") == "chunked_full",
    }
    a12_failed = [name for name, ok in a12_checks.items() if not ok]
    record(g, "A12.interleaved-multisession-compaction-revokes-false-capacity-stop", "PASS" if not a12_failed else "FAIL",
           "in-order continuation revokes verdict before confirmation; pre-compaction proof stays rejected; fresh delivery confirms and unblocks next compaction"
           if not a12_failed else f"failed={a12_failed} cap_after={a12_cap_after} old_confirm={a12_old_confirm_text[:80]} next={a12_next_text[:80]}")

    # A13: Path A — after conversation A drains the pre-compaction chain
    # (retracting B's false verdict while compactionAttempt stays armed) and
    # starts a fresh ordinary full Overview (chain2), chain2 takes over the
    # armed attempt. When conversation C declares compaction after chain2 chunk
    # 1, capacity_stop blames chain2 at chunk 1 (not the superseded old chain);
    # when A drains chain2 chunks 2..N, check_only reports verdict=False /
    # deliver; and without proof, a subsequent compaction stops at chain2 N/N.
    s = Session(REAL)
    a13_ch1_text, a13_ch1_err = text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": "a13-conv-a-1"}))
    a13_ch1, _ = meta_and_body(a13_ch1_text)
    a13_count = int((a13_ch1 or {}).get("chunk_count") or 0)
    a13_last = a13_ch1 or {}
    a13_pre_err = False
    while a13_last.get("continuation_required") and int(a13_last.get("chunk_index") or 0) < a13_count - 1:
        nt, nt_err = text_of(s.call("aoci_overview", {"cursor": a13_last["next_cursor"]}))
        nm, _ = meta_and_body(nt)
        if nt_err or not nm:
            a13_pre_err = True
            break
        a13_last = nm
    a13_stop_b_text, a13_stop_b_err = text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": "a13-conv-b-1"}))
    a13_stop_b = parse_kv(a13_stop_b_text)
    a13_old_chain_id = a13_stop_b.get("interrupted_delivery_chain_id") or ""
    a13_fin_text, a13_fin_err = text_of(s.call("aoci_overview", {"cursor": a13_last.get("next_cursor") or ""}))
    a13_fin, _ = meta_and_body(a13_fin_text)
    # Fresh ordinary full Overview (chain2 chunk 1) takes over the armed attempt.
    a13_new1_text, a13_new1_err = text_of(s.call("aoci_overview", {}))
    a13_new1, _ = meta_and_body(a13_new1_text)
    # Conversation C compacts after chain2 chunk 1 -> must blame chain2 at chunk 1.
    a13_stop_c_text, a13_stop_c_err = text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": "a13-conv-c-1"}))
    a13_stop_c = parse_kv(a13_stop_c_text)
    a13_new_chain_id = a13_stop_c.get("interrupted_delivery_chain_id") or ""
    # Conversation A drains chain2 chunks 2..N without proof -> retracts C's verdict.
    a13_new_last = a13_new1 or {}
    a13_new_drain_err = False
    a13_new_hops = 0
    while a13_new_last.get("continuation_required") and a13_new_hops < 128:
        nt, nt_err = text_of(s.call("aoci_overview", {"cursor": a13_new_last["next_cursor"]}))
        nm, _ = meta_and_body(nt)
        if nt_err or not nm:
            a13_new_drain_err = True
            break
        a13_new_last = nm
        a13_new_hops += 1
    a13_chk_text, a13_chk_err = text_of(s.call("aoci_overview", {"check_only": True}))
    a13_chk = jload(a13_chk_text) if not a13_chk_err else {}
    a13_cap = a13_chk.get("host_capacity") or {}
    # Without proof, next compaction still stops at chain2's final chunk N/N.
    a13_stop_d_text, a13_stop_d_err = text_of(s.call("aoci_overview", {"refresh_reasons": COMPACTION, "refresh_event_id": "a13-conv-d-1"}))
    a13_stop_d = parse_kv(a13_stop_d_text)
    s.close()
    a13_checks = {
        "setup_at_least_3_chunks": not a13_ch1_err and not a13_pre_err and a13_count >= 3,
        "b_stops_at_penultimate": not a13_stop_b_err and a13_stop_b.get("delivery_mode") == "capacity_stop"
                                  and a13_stop_b.get("interrupted_chunks_served") == a13_count - 1 and bool(a13_old_chain_id),
        "a_finishes_old_chain": not a13_fin_err and (a13_fin or {}).get("completed") is True,
        "a_starts_fresh_chain2": not a13_new1_err and (a13_new1 or {}).get("chunk_index") == 1
                                 and (a13_new1 or {}).get("continuation_required") is True,
        "c_blames_new_chain_at_chunk1": not a13_stop_c_err and a13_stop_c.get("delivery_mode") == "capacity_stop"
                                        and a13_stop_c.get("interrupted_chunks_served") == 1
                                        and bool(a13_new_chain_id) and a13_new_chain_id != a13_old_chain_id,
        "a_drains_chain2_and_revokes_verdict": not a13_new_drain_err and a13_new_last.get("completed") is True
                                               and not a13_chk_err and a13_cap.get("verdict") is False
                                               and a13_cap.get("compaction_reload") == "deliver",
        "unproved_chain2_still_stops_at_final": not a13_stop_d_err and a13_stop_d.get("delivery_mode") == "capacity_stop"
                                                and a13_stop_d.get("interrupted_chunks_served") == a13_count
                                                and a13_stop_d.get("interrupted_delivery_chain_id") == a13_new_chain_id,
    }
    a13_failed = [name for name, ok in a13_checks.items() if not ok]
    record(g, "A13.ordinary-reread-takes-over-armed-compaction-attempt", "PASS" if not a13_failed else "FAIL",
           "fresh ordinary reread takes over armed attempt; C blames new chain chunk 1; drain revokes verdict; unproved chain stops at final"
           if not a13_failed else f"failed={a13_failed} stop_c={a13_stop_c} cap={a13_cap} stop_d={a13_stop_d}")

# ================================================================ GROUP B (+A5)
def group_b():
    """Write lifecycle on a 160-file fixture: establish, stale refresh, repair
    round trip, wrong binding, orphan removal (also A5: chunk_tokens change mid-chain)."""
    g = "B"
    NF = 160
    # One call establishing the whole fixture is deliberately a wire-ceiling
    # scenario; the machine default batch is 20 and is exercised by group E.
    fx = make_fixture("fx-life", NF, batch_entries=200)

    # B1: full establishment through MCP: maintain -> complete batch -> aligned
    s = Session(fx)
    m, t, err = maintain(s)
    n = len(m.get("candidates") or [])
    if n != NF + INIT_GENERATED_TARGETS:
        record(g, "B1.maintain-missing", "FAIL", f"expected {NF+INIT_GENERATED_TARGETS} candidates, got {n}: {t[:150]}"); s.close(); return None
    # The batch says how much source it asks the model to read: the sum of
    # its candidates' file_lines, under the bound it was cut with.
    batch = m.get("authoring_batch") or {}
    counted = sum(c.get("file_lines") or 0 for c in (m.get("candidates") or []))
    if not counted or batch.get("source_lines") != counted or not batch.get("source_lines_budget"):
        record(g, "B1.maintain-missing", "FAIL", f"source_lines={batch.get('source_lines')} counted={counted} budget={batch.get('source_lines_budget')}"); s.close(); return None
    record(g, "B1.maintain-missing", "PASS", f"{n} create candidates (incl init-generated targets)")
    r, t, err = submit_batch(s, m)
    ok = r.get("status") == "applied" and r.get("applied") == NF + INIT_GENERATED_TARGETS and r.get("remaining") == 0
    record(g, "B1.apply-batch", "PASS" if ok else "FAIL", t[:200] if not ok else f"applied={NF+INIT_GENERATED_TARGETS}")
    al, v = fixture_aligned(fx)
    record(g, "B1.verify-aligned", "PASS" if al else "FAIL")

    # A5: chunk_tokens change mid-chain must stop the chain (needs the big fixture index)
    rc, _, out, _ = cli(fx, "config", "set", "overview_delivery.chunk_tokens", "4000")
    if rc != 0:
        record("A", "A5.config-key", "FAIL", out[:150])
    else:
        sc = Session(fx)
        t, err = text_of(sc.call("aoci_overview"))
        mm, bb = meta_and_body(t)
        if not mm.get("next_cursor"):
            record("A", "A5.chunk-tokens-change", "CHAR", f"fixture index fits one chunk at 4000 tokens (est={mm.get('estimated_tokens')}); scenario skipped")
        else:
            cur = mm["next_cursor"]
            cli(fx, "config", "set", "overview_delivery.chunk_tokens", "6000")
            t, err = text_of(sc.call("aoci_overview", {"cursor": cur}))
            record("A", "A5.chunk-tokens-change", "PASS" if is_rejection(t, err) else "FAIL", t[:150])
            cli(fx, "config", "set", "overview_delivery.chunk_tokens", "8000")
        sc.close()

    # A14: Path B — after A finishes the pre-compaction chain (retracting B's
    # false verdict while compactionAttempt stays armed) and another session
    # updates the index (changing ScopeIdentity while keeping fx aligned), A
    # runs an ordinary full Overview, drains it, and submits only
    # host_delivery_confirmation; the taken-over attempt closes so the next
    # compaction delivers normally instead of capacity_stop blaming old chain1.
    rc14, _, out14, _ = cli(fx, "config", "set", "overview_delivery.chunk_tokens", "4000")
    if rc14 != 0:
        record("A", "A14.index-change-ordinary-reread-host-confirmation-closes-attempt", "FAIL", out14[:150])
    else:
        s14 = Session(fx)
        a14_ch1_text, a14_ch1_err = text_of(s14.call("aoci_overview", {"refresh_reasons": ["context_compaction"], "refresh_event_id": "a14-conv-a-1"}))
        a14_ch1, _ = meta_and_body(a14_ch1_text)
        a14_old_sha = (a14_ch1 or {}).get("index_sha256") or ""
        a14_count = int((a14_ch1 or {}).get("chunk_count") or 0)
        a14_last = a14_ch1 or {}
        a14_pre_err = False
        while a14_last.get("continuation_required") and int(a14_last.get("chunk_index") or 0) < a14_count - 1:
            nt, nt_err = text_of(s14.call("aoci_overview", {"cursor": a14_last["next_cursor"]}))
            nm, _ = meta_and_body(nt)
            if nt_err or not nm:
                a14_pre_err = True
                break
            a14_last = nm
        a14_stop_b_text, a14_stop_b_err = text_of(s14.call("aoci_overview", {"refresh_reasons": ["context_compaction"], "refresh_event_id": "a14-conv-b-1"}))
        a14_stop_b = parse_kv(a14_stop_b_text)
        a14_fin_text, a14_fin_err = text_of(s14.call("aoci_overview", {"cursor": a14_last.get("next_cursor") or ""}))
        a14_fin, _ = meta_and_body(a14_fin_text)
        # Another session updates an entry while keeping fx governance-aligned.
        a14_write_status = land_write(fx, "f050.go", "updated semantic summary for path b capacity takeover regression check")
        a14_al, _ = fixture_aligned(fx)
        # Conversation A runs ordinary full Overview on the updated index and submits host confirmation only.
        a14_new1_text, a14_new1_err = text_of(s14.call("aoci_overview", {}))
        a14_new1, _ = meta_and_body(a14_new1_text)
        a14_new_sha = (a14_new1 or {}).get("index_sha256") or ""
        a14_new_last = a14_new1 or {}
        a14_new_drain_err = False
        a14_new_hops = 0
        while a14_new_last.get("continuation_required") and a14_new_hops < 128:
            nt, nt_err = text_of(s14.call("aoci_overview", {"cursor": a14_new_last["next_cursor"]}))
            nm, _ = meta_and_body(nt)
            if nt_err or not nm:
                a14_new_drain_err = True
                break
            a14_new_last = nm
            a14_new_hops += 1
        a14_confirm_text, a14_confirm_err = text_of(s14.call("aoci_overview", {
            "host_delivery_confirmation": {
                "version": "overview-delivery-receipt/v1",
                "body_sha256": (a14_new1 or {}).get("body_sha256", ""),
                "body_bytes": int((a14_new1 or {}).get("body_utf8_bytes") or 0),
                "end_marker_observed": True,
            }
        }))
        a14_confirm = parse_kv(a14_confirm_text)
        a14_next_text, a14_next_err = text_of(s14.call("aoci_overview", {"refresh_reasons": ["context_compaction"], "refresh_event_id": "a14-conv-c-1"}))
        a14_next, _ = meta_and_body(a14_next_text)
        s14.close()
        cli(fx, "config", "set", "overview_delivery.chunk_tokens", "8000")
        a14_checks = {
            "setup_chunked": not a14_ch1_err and not a14_pre_err and a14_count >= 2 and bool(a14_old_sha),
            "b_stopped": not a14_stop_b_err and a14_stop_b.get("delivery_mode") == "capacity_stop",
            "a_finished_old": not a14_fin_err and (a14_fin or {}).get("completed") is True,
            "index_updated_and_aligned": a14_write_status == "applied" and a14_al,
            "scope_identity_changed": not a14_new1_err and bool(a14_new_sha) and a14_new_sha != a14_old_sha,
            "fresh_host_confirmed": not a14_new_drain_err and not a14_confirm_err and a14_new_last.get("completed") is True
                                    and a14_confirm.get("host_delivery_status") == "host_delivery_confirmed"
                                    and a14_confirm.get("server_delivery_complete") is True,
            "next_compaction_delivers": not a14_next_err and a14_next is not None
                                        and a14_next.get("chunk_index") == 1 and a14_next.get("delivery_mode") == "chunked_full",
        }
        a14_failed = [name for name, ok in a14_checks.items() if not ok]
        record("A", "A14.index-change-ordinary-reread-host-confirmation-closes-attempt", "PASS" if not a14_failed else "FAIL",
               "index-changed ordinary reread takes over armed attempt; host confirmation closes it and unblocks next compaction"
               if not a14_failed else f"failed={a14_failed} confirm={a14_confirm_text[:80]} next={a14_next_text[:100]}")

        # A15: on the governance-aligned fixture fx (so recordAttestedDelivery is
        # eligible), a scoped proof (scope=meta with host_delivery_confirmation
        # and model_cognition_attestation) must NOT close an armed full-scope
        # compaction attempt kept open after in-order continuation retracted a
        # false verdict; the next full compaction must still capacity_stop on
        # the original chain at chunk 2.
        cli(fx, "config", "set", "overview_delivery.chunk_tokens", "4000")
        s15 = Session(fx)
        a15_ch1_text, a15_ch1_err = text_of(s15.call("aoci_overview", {"refresh_reasons": ["context_compaction"], "refresh_event_id": "a15-ev1"}))
        a15_ch1, _ = meta_and_body(a15_ch1_text)
        a15_stop1_text, a15_stop1_err = text_of(s15.call("aoci_overview", {"refresh_reasons": ["context_compaction"], "refresh_event_id": "a15-ev2"}))
        a15_stop1 = parse_kv(a15_stop1_text)
        a15_chain_id = a15_stop1.get("interrupted_delivery_chain_id") or ""
        a15_ch2_text, a15_ch2_err = text_of(s15.call("aoci_overview", {"cursor": (a15_ch1 or {}).get("next_cursor") or ""}))
        a15_ch2, _ = meta_and_body(a15_ch2_text)
        a15_meta_text, a15_meta_err = text_of(s15.call("aoci_overview", {"scope": "meta"}))
        a15_meta = parse_kv(a15_meta_text)
        a15_meta_proof_text, a15_meta_proof_err = text_of(s15.call("aoci_overview", {
            "scope": "meta",
            "host_delivery_confirmation": {
                "version": "overview-delivery-receipt/v1",
                "body_sha256": a15_meta.get("body_sha256", ""),
                "body_bytes": int(a15_meta.get("body_utf8_bytes") or 0),
                "end_marker_observed": True,
            },
            "model_cognition_attestation": {
                "version": "model-cognition-attestation/v1",
                "index_sha256": a15_meta.get("challenge_index_sha256") or a15_meta.get("index_sha256", ""),
                "entry_sequence_sha256": a15_meta.get("challenge_entry_sequence_sha256", ""),
                "entry_count": int(a15_meta.get("entry_count") or 0),
                "challenge_digest": a15_meta.get("challenge_digest", ""),
                "reported_entry_count": int(a15_meta.get("entry_count") or 0),
                "reported_estimated_tokens": int(a15_meta.get("estimated_tokens") or 0),
                "coverage_percent": 100,
                "system_mastery_percent": 50,
                "confidence_percent": 50,
                "truncation_detected": False,
                "unseen_sections": [],
                "uncertainty_reasons": [],
                "challenge_answers": [],
            },
        }))
        a15_meta_proof = parse_kv(a15_meta_proof_text)
        a15_stop2_text, a15_stop2_err = text_of(s15.call("aoci_overview", {"refresh_reasons": ["context_compaction"], "refresh_event_id": "a15-ev3"}))
        a15_stop2 = parse_kv(a15_stop2_text)
        s15.close()
        cli(fx, "config", "set", "overview_delivery.chunk_tokens", "8000")
        a15_checks = {
            "ch1_and_stop1": not a15_ch1_err and not a15_stop1_err and (a15_ch1 or {}).get("chunk_index") == 1
                             and a15_stop1.get("delivery_mode") == "capacity_stop" and bool(a15_chain_id),
            "ch2_served": not a15_ch2_err and (a15_ch2 or {}).get("chunk_index") == 2,
            "meta_delivered_and_confirmed": not a15_meta_err and not a15_meta_proof_err
                                            and a15_meta_proof.get("governance_aligned") is True
                                            and a15_meta_proof.get("host_delivery_status") == "host_delivery_confirmed"
                                            and a15_meta_proof.get("model_attestation") == "fail",
            "next_compaction_still_stops": not a15_stop2_err and a15_stop2.get("delivery_mode") == "capacity_stop"
                                           and a15_stop2.get("interrupted_delivery_chain_id") == a15_chain_id
                                           and a15_stop2.get("interrupted_chunks_served") == 2,
        }
        a15_failed = [name for name, ok in a15_checks.items() if not ok]
        record("A", "A15.scoped-proof-does-not-close-armed-full-compaction-attempt", "PASS" if not a15_failed else "FAIL",
               "scoped meta confirmation+attestation on aligned fixture leaves armed full compaction attempt open so next compaction stops at chunk 2"
               if not a15_failed else f"failed={a15_failed} meta_proof={a15_meta_proof} stop2={a15_stop2_text[:120]}")

    # B2: stale entry refresh with preserved semantics
    with open(os.path.join(fx, "pkg", "f001.go"), "a") as f:
        f.write("\nfunc F001b() int { return 1001 }\n")
    m, t, err = maintain(s)
    cands = m.get("candidates") or []
    ok = len(cands) == 1 and cands[0]["path"] == "pkg/f001.go" and cands[0].get("change") == "update"
    record(g, "B2.stale-detected", "PASS" if ok else "FAIL", t[:150] if not ok else "")
    if ok:
        r, t, err = submit_batch(s, m)
        record(g, "B2.stale-reapplied", "PASS" if r.get("status") == "applied" else "FAIL", t[:150])

    # B3: repair_required round trip (S over the C5 quota of 500 runes)
    with open(os.path.join(fx, "pkg", "f002.go"), "a") as f:
        f.write("\nfunc F002b() int { return 1002 }\n")
    m, t, err = maintain(s)
    long_s = "x" * 501
    r, t, err = submit_batch(s, m, mutate=lambda es: es.__setitem__(0, {**es[0], "new_entry": entry_line(es[0]["path"], s_field=long_s)}))
    findings = r.get("findings") or []
    ok = (r.get("status") == "repair_required" and r.get("formal_writes_started") is False
          and any(f.get("rule_code") == "fras_s_too_long" for f in findings))
    record(g, "B3.repair-required", "PASS" if ok else "FAIL", t[:200] if not ok else "fras_s_too_long, zero writes")
    r, t, err = submit_batch(s, m)  # resubmit clean same complete batch
    record(g, "B3.repair-resubmit", "PASS" if r.get("status") == "applied" else "FAIL", t[:150])

    # B4: wrong source binding inside an otherwise valid batch
    with open(os.path.join(fx, "pkg", "f003.go"), "a") as f:
        f.write("\nfunc F003b() int { return 1003 }\n")
    m, t, err = maintain(s)
    r, t, err = submit_batch(s, m, mutate=lambda es: es.__setitem__(0, {**es[0], "source_sha256": "0" * 64}))
    zero_write = r.get("formal_writes_started") in (False, None) and r.get("status") != "applied"
    # The finding must let the model recover from the response it has: rc16
    # took code_plan.candidates off the wire, and until this check the repair
    # action still sent the model there. expected is the issued binding, the
    # action names the candidates list and the finding's own expected value.
    issued = (m.get("candidates") or [{}])[0].get("source_sha256")
    mism = [f for f in (r.get("findings") or []) if f.get("rule_code") == "code_candidate_source_sha256_mismatch"]
    action = (mism[0].get("safe_repair_action") or "") if mism else ""
    named = bool(mism) and mism[0].get("expected") == issued and mism[0].get("actual") == "0" * 64 \
        and "candidates" in action and "expected" in action and "code_plan.candidates" not in action
    ok4 = zero_write and named
    record(g, "B4.wrong-source-sha", "PASS" if ok4 else "FAIL",
           (r.get("status") or t[:100]) + f" zero-write finding_names_issued_binding={named}" if ok4 else t[:200])
    r, t, err = submit_batch(s, m)  # correct bindings
    record(g, "B4.correct-resubmit", "PASS" if r.get("status") == "applied" else "FAIL", t[:150])

    # B7: a batch that names only path and new_entry. The server completes
    # source_sha256 and candidate_id from the issued batch, so a source that
    # moved after Maintain is still refused with zero writes, and the batch
    # of the new Maintain applies.
    def bare(es):
        for e in es:
            e.pop("source_sha256", None); e.pop("candidate_id", None)
    with open(os.path.join(fx, "pkg", "f003.go"), "a") as f:
        f.write("\nfunc F003c() int { return 2003 }\n")
    m, t, err = maintain(s)
    with open(os.path.join(fx, "pkg", "f003.go"), "a") as f:
        f.write("\nfunc F003d() int { return 3003 }\n")
    r, t, err = submit_batch(s, m, mutate=bare)
    moved_refused = r.get("status") != "applied" and r.get("formal_writes_started") in (False, None)
    m, t2, err = maintain(s)
    r2, t2, err = submit_batch(s, m, mutate=bare)
    ok7 = moved_refused and r2.get("status") == "applied" and r2.get("aligned") is True
    record(g, "B7.bare-batch", "PASS" if ok7 else "FAIL",
           "moved source refused, bare batch applied" if ok7 else (t[:120] + " | " + t2[:120]))

    # B5: orphan removal
    os.remove(os.path.join(fx, "pkg", "f004.go"))
    sh(fx, "git", "add", "-A"); sh(fx, "git", "commit", "-q", "-m", "drop f004")
    m, t, err = maintain(s)
    orphans = m.get("orphan_remove_candidates") or []
    ok = (any("f004" in o for o in orphans) and m.get("status") == "repair_required"
          and m.get("next_action") == "remove_orphans_in_update_batch"
          and m.get("authoring_batch", {}).get("next_action") == m.get("next_action")
          and any("removals" in i for i in (m.get("instructions") or [])))
    record(g, "B5.orphan-rides-beside-the-batch", "PASS" if ok else "FAIL",
           f"status={m.get('status')} next={m.get('next_action')} orphans={orphans}"[:160])
    if ok:
        # The orphan is dropped in the batch's own transaction: one call,
        # removals alone, and the Apply's terminal proof reports aligned.
        t, err = text_of(s.call("aoci_update_entry", {"removals": [{"path": orphans[0]}]}))
        r = jload(t)
        proof = r.get("terminal_proof") or {}
        done = (not err and r.get("status") == "applied" and r.get("aligned") is True
                and r.get("applied") == 1 and proof.get("aligned") is True)
        record(g, "B5.orphan-removed-in-the-batch", "PASS" if done else "FAIL", t[:150])
        # A live Entry cannot be removed this way: zero writes, one finding.
        t2, err2 = text_of(s.call("aoci_update_entry", {"removals": [{"path": "pkg/f001.go"}]}))
        r2 = jload(t2)
        f2 = (r2.get("findings") or [{}])[0] if isinstance((r2.get("findings") or [None])[0], dict) else {}
        refused = (r2.get("status") == "repair_required" and r2.get("applied") == 0
                   and not r2.get("formal_writes_started") and f2.get("rule_code") == "removal_target_not_orphan")
        record(g, "B5b.live-entry-removal-refused", "PASS" if refused else "FAIL", t2[:150])
    al, v = fixture_aligned(fx)
    record(g, "B5.final-aligned", "PASS" if al else "FAIL")

    # B6: the same orphan removed, recreated, and removed again (#176). The
    # earlier removal's receipt and Ledger event must not answer for the later
    # one, on the batch route or through aoci_remove_entry.
    def pending_receipts():
        d = os.path.join(fx, ".aoci", "transactions")
        return [n for n in (os.listdir(d) if os.path.isdir(d) else []) if n.endswith(".json")]
    def drop_f004(message):
        os.remove(os.path.join(fx, "pkg", "f004.go"))
        sh(fx, "git", "add", "-A"); sh(fx, "git", "commit", "-q", "--allow-empty", "-m", message)
        maintain(s)
    recreated = add_source_and_align(s, fx, "f004.go")
    land_write(fx, "f001.go", "Provides fixture constant unit 1 again")
    drop_f004("drop f004 again")
    t, err = text_of(s.call("aoci_update_entry", {"removals": [{"path": "pkg/f004.go"}]}))
    r = jload(t)
    again = (recreated and not err and r.get("status") == "applied" and r.get("applied") == 1
             and r.get("aligned") is True and not pending_receipts())
    record(g, "B6.orphan-removed-again-in-the-batch", "PASS" if again else "FAIL", t[:150])
    add_source_and_align(s, fx, "f004.go")
    drop_f004("drop f004 for the tool")
    t1, err1 = text_of(s.call("aoci_remove_entry", {"path": "pkg/f004.go"}))
    add_source_and_align(s, fx, "f004.go")
    land_write(fx, "f002.go", "Provides fixture constant unit 2 again")
    drop_f004("drop f004 for the tool again")
    t2, err2 = text_of(s.call("aoci_remove_entry", {"path": "pkg/f004.go"}))
    al, v = fixture_aligned(fx)
    tool_again = not err1 and not err2 and not pending_receipts() and al
    record(g, "B6.orphan-removed-again-by-the-tool", "PASS" if tool_again else "FAIL", (t2 or "")[:150])
    s.close()
    return fx

# ================================================================ GROUP C
def group_c():
    """Crash recovery: the server killed mid-chain and mid-Apply, six times, must
    never leave the fixture wedged for the next public-surface caller."""
    g = "C"
    fx = make_fixture("fx-crash", 12)
    s = Session(fx)
    m, t, err = maintain(s)
    r, t, err = submit_batch(s, m)
    if r.get("status") != "applied":
        record(g, "C0.setup", "FAIL", t[:150]); s.close(); return
    s.close()

    # C1: kill mid-overview-chain; fresh session must run a clean full chain
    cli(fx, "config", "set", "overview_delivery.chunk_tokens", "4000")
    s1 = Session(fx)
    t, _ = text_of(s1.call("aoci_overview"))
    s1.kill()
    s2 = Session(fx)
    t, err = text_of(s2.call("aoci_overview"))
    m2, b2 = meta_and_body(t)
    ok = not err and (m2.get("completed") or m2.get("next_cursor"))
    record(g, "C1.chain-survives-server-death", "PASS" if ok else "FAIL", t[:150])
    s2.close()

    # C2: crash-injection loop around update_entry; property: never wedged
    wedged = []
    for it in range(6):
        fpath = os.path.join(fx, "pkg", "f005.go")
        with open(fpath, "a") as f:
            f.write(f"\nfunc F005x{it}() int {{ return {9000+it} }}\n")
        sk = Session(fx)
        m, t, err = maintain(sk)
        cands = m.get("candidates") or []
        if not cands:
            wedged.append(f"it{it}: no candidate after mutation"); sk.close(); break
        batch = (m.get("code_plan") or {}).get("batch_id")
        entries = [{"path": c["path"], "source_sha256": c["source_sha256"],
                    "candidate_id": c["candidate_id"], "new_entry": entry_line(c["path"])} for c in cands]
        sk.send_call_noread("aoci_update_entry", {"code_batch_id": batch, "entries": entries})
        time.sleep(random.uniform(0.0, 0.12))
        sk.kill()
        # Recovery purely through public surfaces. A process killed while
        # holding .aoci/lock leaves a stale lock that is reclaimed only after
        # age > 60s AND the owner PID is dead (internal/fs/lock.go); until
        # then submits return stopped with a write_conflict finding after the
        # 10s acquire timeout. That window is self-healing by design, so the
        # loop must outlast it (~90s worst case) instead of judging early.
        recovered = False
        for attempt in range(10):
            rc, v, _, _ = cli(fx, "verify")
            sr = Session(fx)
            m2, t2, err2 = maintain(sr)
            st = m2.get("status")
            lock_window = False
            if st == "repair_required" and m2.get("candidates"):
                r2, t2b, _ = submit_batch(sr, m2)
                if r2.get("status") == "applied": recovered = True
                elif r2.get("status") == "stopped" and "write_conflict" in t2b: lock_window = True
            elif st in ("applied",) or m2.get("aligned") is True:
                recovered = True
            elif st == "stopped":
                # follow whatever the machine returns once more (documented recovery is internal)
                sr.close(); sr = Session(fx)
                m3, t3, _ = maintain(sr)
                if m3.get("aligned") is True: recovered = True
                elif m3.get("candidates"):
                    r3, t3b, _ = submit_batch(sr, m3)
                    recovered = r3.get("status") == "applied"
                    if not recovered and "write_conflict" in t3b: lock_window = True
            sr.close()
            al, _ = fixture_aligned(fx)
            if al and recovered:
                break
            if al:
                recovered = True; break
            time.sleep(8.0 if lock_window else 0.3)
        al, v = fixture_aligned(fx)
        strays = sorted(
            name for name in os.listdir(fx)
            if name.startswith(".aoci-tmp-") or ".aoci-cas." in name
        )
        if not (al and recovered) or strays:
            wedged.append(f"it{it}: aligned={al} strays={strays}")
            break
    record(g, "C2.kill-during-apply-x6", "PASS" if not wedged else "FAIL",
           "all iterations recovered to aligned with no root strays" if not wedged else "; ".join(wedged))

    # C3: crash-left atomic staging and CAS exchange files must be hard-excluded
    # by Safe Inventory (never reported as missing/unbaselined or candidates),
    # and recovery during the next aoci_update_entry must delete a content-proven
    # target-bound staging file while leaving unrelated content and untagged
    # files untouched. Uses its own aligned fixture so a dead-PID .aoci/lock
    # left by C2's final SIGKILL (after alignment, before lock.Release) cannot
    # block C3's write for the 60s stale-lock window.
    fx3 = make_fixture("fx-crash-c3", 12)
    s3_init = Session(fx3)
    m3_init, _, _ = maintain(s3_init)
    submit_batch(s3_init, m3_init)
    s3_init.close()
    code_tag = hashlib.sha256(b"aoci.code.txt").hexdigest()[:12]
    bound_tmp = os.path.join(fx3, f".aoci-tmp-{code_tag}-987654321")
    unrelated_bound_tmp = os.path.join(fx3, f".aoci-tmp-{code_tag}-222333")
    untagged_tmp = os.path.join(fx3, ".aoci-tmp-123456789")
    dummy_sha = "0" * 64
    with open(bound_tmp, "w", encoding="utf-8") as f:
        json.dump({"target": "aoci.code.txt", "expected_sha256": dummy_sha, "new_sha256": dummy_sha}, f)
    with open(unrelated_bound_tmp, "w", encoding="utf-8") as f:
        f.write("unrelated user bytes\n")
    with open(untagged_tmp, "w", encoding="utf-8") as f:
        f.write("untagged leftover\n")
    s3 = None
    try:
        al_before, v_before = fixture_aligned(fx3)
        s3 = Session(fx3)
        m3, t3, _ = maintain(s3)
        cands_before = [c.get("path", "") for c in (m3.get("candidates") or [])]
        _, ex_b_out, _, _ = cli(fx3, "--json", "scope", "explain", os.path.basename(bound_tmp))
        _, ex_u_out, _, _ = cli(fx3, "--json", "scope", "explain", os.path.basename(untagged_tmp))
        _, ex_i_out, _, _ = cli(fx3, "--json", "scope", "explain", "aoci.code.txt.aoci-cas.intent")
        _, ex_c_out, _, _ = cli(fx3, "--json", "scope", "explain", "aoci.code.txt.aoci-cas-conflict.abcdef123456.1")
        ex_b = ex_b_out if isinstance(ex_b_out, dict) else {}
        ex_u = ex_u_out if isinstance(ex_u_out, dict) else {}
        ex_i = ex_i_out if isinstance(ex_i_out, dict) else {}
        ex_c = ex_c_out if isinstance(ex_c_out, dict) else {}
        excluded_ok = (
            al_before
            and m3.get("aligned") is True
            and not any(".aoci-tmp-" in p for p in cands_before)
            and ex_b.get("role") == "exclude" and ex_b.get("safety_status") == "runtime"
            and ex_u.get("role") == "exclude" and ex_u.get("safety_status") == "runtime"
            and ex_i.get("role") == "exclude" and ex_i.get("safety_status") == "runtime"
            and ex_c.get("role") == "index"
        )
        # Add a new source file and author it via aoci_update_entry so aoci.code.txt
        # is written through AtomicWriteCAS and settles its target-bound staging file.
        new_src = os.path.join(fx3, "pkg", "f_c3_new.go")
        with open(new_src, "w", encoding="utf-8") as f:
            f.write("package pkg\nfunc Fc3New() int { return 9999 }\n")
        m4, _, _ = maintain(s3)
        r4, t4, _ = submit_batch(s3, m4)
        s3.close()
        s3 = None
        al_after, _ = fixture_aligned(fx3)
        bound_cleaned = not os.path.exists(bound_tmp)
        unrelated_preserved = os.path.exists(unrelated_bound_tmp)
        untagged_preserved = os.path.exists(untagged_tmp)
        c3_ok = (
            excluded_ok
            and r4.get("status") == "applied"
            and al_after
            and bound_cleaned
            and unrelated_preserved
            and untagged_preserved
        )
        record(
            g,
            "C3.atomic-tmp-leftover-ignored-and-cleaned",
            "PASS" if c3_ok else "FAIL",
            f"excluded={excluded_ok} applied={r4.get('status')} aligned={al_after} "
            f"bound_cleaned={bound_cleaned} unrelated_preserved={unrelated_preserved} "
            f"untagged_preserved={untagged_preserved}",
        )
    finally:
        if s3 is not None:
            s3.close()
        for stray in (bound_tmp, unrelated_bound_tmp, untagged_tmp):
            if os.path.exists(stray):
                os.remove(stray)

    # C4: receiptless CAS exchange leftovers beside a formal asset.
    # A provable intent must surface as recovery_pending on read-only verify and
    # Guide without mutating disk, clear in a single no-argument aoci_maintain
    # call, and emit candidates normally; an unprovable swap-only file must stay
    # blocked with accurate atomic-exchange guidance (not foreign-receipt text).
    fx4 = make_fixture("fx-crash-c4", 12)
    s4_init = Session(fx4)
    m4_init, _, _ = maintain(s4_init)
    submit_batch(s4_init, m4_init)
    s4_init.close()
    code_file = os.path.join(fx4, "aoci.code.txt")
    c4_intent = code_file + ".aoci-cas.intent"
    c4_swap = code_file + ".aoci-cas.swap"
    s4 = None
    try:
        with open(code_file, "rb") as f:
            code_sha = hashlib.sha256(f.read()).hexdigest()
        with open(c4_intent, "w", encoding="utf-8") as f:
            json.dump(
                {"target": "aoci.code.txt", "expected_sha256": code_sha, "new_sha256": "a" * 64},
                f,
            )
        new_c4_src = os.path.join(fx4, "pkg", "f_c4_new.go")
        with open(new_c4_src, "w", encoding="utf-8") as f:
            f.write("package pkg\nfunc Fc4New() int { return 4242 }\n")

        _, v4_out, _, _ = cli(fx4, "verify", "--json")
        _, g4_out, _, _ = cli(fx4, "index", "agent", "guide", "--agent", "claude-code", "--json")
        v4 = v4_out if isinstance(v4_out, dict) else {}
        g4 = g4_out if isinstance(g4_out, dict) else {}
        v4_gov = v4.get("governance") if isinstance(v4.get("governance"), dict) else {}
        g4_stop = g4.get("stop") if isinstance(g4.get("stop"), dict) else {}
        ro_ok = (
            v4_gov.get("recovery_pending") is True
            and v4_gov.get("next_required_action") == "call_no_argument_aoci_maintain_for_current_machine_batch"
            and g4.get("next_action") == "call_no_argument_aoci_maintain_for_current_machine_batch"
            and g4_stop.get("field") == "atomic_exchange"
            and g4_stop.get("affected_asset") == "aoci.code.txt.aoci-cas.intent"
            and os.path.exists(c4_intent)
        )

        s4 = Session(fx4)
        m4_settled, _, _ = maintain(s4)
        c4_cands = [c.get("path", "") for c in (m4_settled.get("candidates") or [])]
        settled_ok = (
            m4_settled.get("status") == "repair_required"
            and m4_settled.get("result") == "authoring_required"
            and "pkg/f_c4_new.go" in c4_cands
            and not os.path.exists(c4_intent)
        )
        r4_apply, _, _ = submit_batch(s4, m4_settled)
        al4, _ = fixture_aligned(fx4)

        with open(c4_swap, "w", encoding="utf-8") as f:
            f.write("unprovable swap only\n")
        m4_blocked, _, _ = maintain(s4)
        _, g4_swap_out, _, _ = cli(fx4, "index", "agent", "guide", "--agent", "claude-code", "--json")
        g4_swap = g4_swap_out if isinstance(g4_swap_out, dict) else {}
        g4_swap_stop = g4_swap.get("stop") if isinstance(g4_swap.get("stop"), dict) else {}
        swap_action = str(g4_swap_stop.get("safe_next_action") or "")
        blocked_ok = (
            m4_blocked.get("status") == "stopped"
            and m4_blocked.get("result") == "blocked"
            and m4_blocked.get("next_action") == "close_pending_recovery"
            and os.path.exists(c4_swap)
            and g4_swap.get("next_action") == "blocked"
            and g4_swap_stop.get("field") == "atomic_exchange"
            and g4_swap_stop.get("affected_asset") == "aoci.code.txt.aoci-cas.swap"
            and "aoci_maintain" in swap_action
            and "not a receipt AOCI writes" not in swap_action
            and "restore the asset from Git" not in swap_action
        )
        os.remove(c4_swap)

        # S9: target==new with unrelated swap bytes must NEVER overwrite the
        # guarded asset without a receipt; all four guarded asset digests stay
        # identical, Maintain and Guide stay blocked without looping.
        guarded_rels = ["aoci.txt", "aoci.meta.txt", "aoci.code.txt", os.path.join(".aoci", "baseline.json")]
        sha_of = lambda p: hashlib.sha256(open(p, "rb").read()).hexdigest()
        s9_before = {rel: sha_of(os.path.join(fx4, rel)) for rel in guarded_rels}
        with open(c4_intent, "w", encoding="utf-8") as f:
            json.dump(
                {
                    "target": "aoci.code.txt",
                    "expected_sha256": hashlib.sha256(b"something else").hexdigest(),
                    "new_sha256": s9_before["aoci.code.txt"],
                },
                f,
            )
        with open(c4_swap, "wb") as f:
            f.write(b"#AOCI-CODE-VOLUME: 1\nan unplanned capture\n")
        m4_s9, _, _ = maintain(s4)
        _, v4_s9_out, _, _ = cli(fx4, "verify", "--json")
        _, g4_s9_out, _, _ = cli(fx4, "index", "agent", "guide", "--agent", "claude-code", "--json")
        v4_s9 = v4_s9_out if isinstance(v4_s9_out, dict) else {}
        v4_s9_gov = v4_s9.get("governance") if isinstance(v4_s9.get("governance"), dict) else {}
        g4_s9 = g4_s9_out if isinstance(g4_s9_out, dict) else {}
        g4_s9_stop = g4_s9.get("stop") if isinstance(g4_s9.get("stop"), dict) else {}
        s9_action = str(g4_s9_stop.get("safe_next_action") or "")
        s9_after = {rel: sha_of(os.path.join(fx4, rel)) for rel in guarded_rels}
        s9_ok = (
            m4_s9.get("status") == "stopped"
            and m4_s9.get("result") == "blocked"
            and m4_s9.get("next_action") == "close_pending_recovery"
            and s9_before == s9_after
            and os.path.exists(c4_intent)
            and os.path.exists(c4_swap)
            and v4_s9_gov.get("recovery_pending") is True
            and v4_s9_gov.get("next_required_action") == "blocked"
            and g4_s9.get("next_action") == "blocked"
            and g4_s9_stop.get("field") == "atomic_exchange"
            and "aoci_maintain" in s9_action
            and "restore the asset from Git" not in s9_action
        )

        # Hostile exchange artifacts (symlink -> /dev/zero, FIFO intent, oversize
        # regular swap, oversize intent, directory swap): all four read-only
        # commands must answer blocked within bounded time and memory without
        # OOM or hanging, and Maintain must stop without altering formal assets.
        def cleanup_c4_exchange():
            for stray in (c4_intent, c4_swap):
                if os.path.islink(stray) or os.path.isfile(stray) or (os.path.exists(stray) and not os.path.isdir(stray)):
                    os.remove(stray)
                elif os.path.isdir(stray):
                    shutil.rmtree(stray)

        def run_bounded_cli(args):
            preexec = None
            try:
                import resource
                def _cap():
                    resource.setrlimit(resource.RLIMIT_AS, (3 << 30, 3 << 30))
                preexec = _cap
            except Exception:
                preexec = None
            p = subprocess.run(
                [BIN, "--repo", fx4] + args,
                capture_output=True, text=True, timeout=10, preexec_fn=preexec,
            )
            return p.returncode, p.stdout, p.stderr

        hostile_shapes = ["oversize_swap", "oversize_intent", "dir_swap"]
        if os.name == "posix":
            hostile_shapes = ["symlink_dev_zero", "fifo_intent"] + hostile_shapes
        hostile_ok = True
        hostile_detail = []
        for shape in hostile_shapes:
            cleanup_c4_exchange()
            cur_sha = sha_of(os.path.join(fx4, "aoci.code.txt"))
            if shape == "symlink_dev_zero":
                with open(c4_intent, "w", encoding="utf-8") as f:
                    json.dump({"target": "aoci.code.txt", "expected_sha256": hashlib.sha256(b"e").hexdigest(), "new_sha256": cur_sha}, f)
                os.symlink("/dev/zero", c4_swap)
            elif shape == "fifo_intent":
                os.mkfifo(c4_intent)
            elif shape == "oversize_swap":
                with open(c4_intent, "w", encoding="utf-8") as f:
                    json.dump({"target": "aoci.code.txt", "expected_sha256": hashlib.sha256(b"e").hexdigest(), "new_sha256": cur_sha}, f)
                with open(c4_swap, "wb") as f:
                    f.truncate(20 << 20)
            elif shape == "oversize_intent":
                base_j = json.dumps({"target": "aoci.code.txt", "expected_sha256": cur_sha, "new_sha256": "a" * 64})
                with open(c4_intent, "w", encoding="utf-8") as f:
                    f.write((" " * 4096) + base_j)
            elif shape == "dir_swap":
                with open(c4_intent, "w", encoding="utf-8") as f:
                    json.dump({"target": "aoci.code.txt", "expected_sha256": cur_sha, "new_sha256": "a" * 64}, f)
                os.mkdir(c4_swap)
            try:
                rc_v, out_v, err_v = run_bounded_cli(["verify", "--json"])
                rc_s, out_s, err_s = run_bounded_cli(["status"])
                rc_c, out_c, err_c = run_bounded_cli(["check", "--json"])
                rc_g, out_g, err_g = run_bounded_cli(["index", "agent", "guide", "--agent", "claude-code", "--json"])
                jv = jload(out_v)
                jc = jload(out_c)
                jg = jload(out_g)
                m_h, _, _ = maintain(s4)
                shape_ok = (
                    "out of memory" not in (err_v + err_s + err_c + err_g)
                    and (jv.get("governance") or {}).get("next_required_action") == "blocked"
                    and rc_s == 0
                    and jc.get("next_action") == "blocked"
                    and jg.get("next_action") == "blocked"
                    and m_h.get("status") == "stopped"
                    and m_h.get("next_action") == "close_pending_recovery"
                    and sha_of(os.path.join(fx4, "aoci.code.txt")) == cur_sha
                )
            except Exception as exc:
                shape_ok = False
                hostile_detail.append(f"{shape}:EXC({exc})")
            if not shape_ok:
                hostile_ok = False
                hostile_detail.append(f"{shape}:FAIL")
            cleanup_c4_exchange()

        c4_ok = ro_ok and settled_ok and r4_apply.get("status") == "applied" and al4 and blocked_ok and s9_ok and hostile_ok
        record(
            g,
            "C4.receiptless-cas-leftover-settle-and-block",
            "PASS" if c4_ok else "FAIL",
            f"ro={ro_ok} settled={settled_ok} applied={r4_apply.get('status')} "
            f"aligned={al4} blocked={blocked_ok} s9={s9_ok} hostile={hostile_ok} {','.join(hostile_detail)}",
        )
    finally:
        if s4 is not None:
            s4.close()
        for stray in (c4_intent, c4_swap):
            if os.path.islink(stray) or os.path.isfile(stray) or (os.path.exists(stray) and not os.path.isdir(stray)):
                os.remove(stray)
            elif os.path.isdir(stray):
                shutil.rmtree(stray)

# ================================================================ GROUP D
def group_d(bigfx=None):
    """Concurrency: racing writers over the same drift, and an index-byte change
    versus a Baseline-only change in the middle of a delivery chain."""
    g = "D"
    fx = make_fixture("fx-race", 12)
    s = Session(fx)
    m, t, err = maintain(s)
    r, t, err = submit_batch(s, m)
    if r.get("status") != "applied":
        record(g, "D0.setup", "FAIL", t[:150]); s.close(); return
    s.close()

    # D1: two sessions maintain the same drift, both submit
    with open(os.path.join(fx, "pkg", "f006.go"), "a") as f:
        f.write("\nfunc F006b() int { return 2006 }\n")
    sA, sB = Session(fx), Session(fx)
    mA, _, _ = maintain(sA)
    mB, _, _ = maintain(sB)
    rA, tA, _ = submit_batch(sA, mA)
    rB, tB, _ = submit_batch(sB, mB)
    a_ok = rA.get("status") == "applied"
    # contract-legal outcomes for the loser: idempotent duplicate (applied, Applied==0),
    # repair/stopped with zero writes — anything but silent corruption
    b_state = rB.get("status")
    b_legal = (b_state == "applied" and rB.get("applied") in (0, None)) or b_state in ("repair_required", "stopped")
    al, v = fixture_aligned(fx)
    ok = a_ok and b_legal and al
    record(g, "D1.racing-writers", "PASS" if ok else "FAIL",
           f"A={rA.get('status')}/{rA.get('applied')} B={b_state}/{rB.get('applied')} aligned={al}")
    sA.close(); sB.close()

    # D4 (#241): two sessions maintain the same drift and submit distinct entries;
    # the loser must receive normal-concurrency re-maintain guidance, never "resubmit the same complete batch".
    with open(os.path.join(fx, "pkg", "f007.go"), "a") as f:
        f.write("\nfunc F007b() int { return 2007 }\n")
    sA, sB = Session(fx), Session(fx)
    mA, _, _ = maintain(sA)
    mB, _, _ = maintain(sB)
    rA, tA, _ = submit_batch(sA, mA, mutate=lambda es: es[0].update({"new_entry": "f007.go[EG5T]: F:Session A revised fixture unit 7 | R:- | A:- | S:-"}))
    rB, tB, _ = submit_batch(sB, mB, mutate=lambda es: es[0].update({"new_entry": "f007.go[EG5T]: F:Session B revised fixture unit 7 | R:- | A:- | S:-"}))
    fB = (rB.get("findings") or [{}])[0]
    msgB = fB.get("message") or ""
    actB = fB.get("safe_repair_action") or ""
    nxtB = rB.get("next_action") or ""
    mB2, _, _ = maintain(sB)
    ok_d4 = (
        rA.get("status") == "applied"
        and rB.get("status") == "stopped"
        and rB.get("formal_writes_started") is False
        and rB.get("applied") == 0
        and fB.get("code") == "write_conflict"
        and "code_candidate_plan_stale" in msgB
        and "aoci_maintain" in nxtB
        and "Preserve the current state" not in nxtB
        and "aoci_maintain" in actB
        and "resubmit the same complete batch" not in actB
        and mB2.get("aligned") is True
    )
    record(g, "D4.concurrent-stale-plan-guidance", "PASS" if ok_d4 else "FAIL",
           f"status={rB.get('status')} code={fB.get('code')} next={nxtB[:80]} act={actB[:80]} after_aligned={mB2.get('aligned')}")
    sA.close(); sB.close()

    # D5 (#241): live holder vs dead (SIGKILL) holder lock-timeout diagnostics.
    d5_start = time.monotonic()
    with open(os.path.join(fx, "pkg", "f008.go"), "a") as f:
        f.write("\nfunc F008b() int { return 2008 }\n")
    sL = Session(fx)
    mL, _, _ = maintain(sL)
    lock_path = os.path.join(fx, ".aoci", "lock")
    holder_ts = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
    holder = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(30)"])
    try:
        with open(lock_path, "w") as lf:
            json.dump({"pid": holder.pid, "token": "bb-live-lock", "created_at": holder_ts}, lf)
        rL, tL, _ = submit_batch(sL, mL)
    finally:
        try:
            os.remove(lock_path)
        except FileNotFoundError:
            pass
        holder.terminate()
        try:
            holder.wait(timeout=5)
        except Exception:
            holder.kill()
    fL = (rL.get("findings") or [{}])[0]
    msgL = fL.get("message") or ""
    actL = fL.get("safe_repair_action") or ""
    nxtL = rL.get("next_action") or ""

    # Dead-owner check: SIGKILL the holder process while lock is still fresh (< 60s stale window).
    dead_holder = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(30)"])
    dead_pid = dead_holder.pid
    dead_ts = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
    with open(lock_path, "w") as lf:
        json.dump({"pid": dead_pid, "token": "bb-dead-lock", "created_at": dead_ts}, lf)
    dead_holder.kill()
    dead_holder.wait(timeout=5)
    scan_proc = subprocess.Popen(
        [BIN, "--repo", fx, "--json", "scan", "--force"],
        stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
    )
    try:
        rD, tD, _ = submit_batch(sL, mL)
        scan_out, _ = scan_proc.communicate(timeout=20)
        scan_rc = scan_proc.returncode
    finally:
        if scan_proc.poll() is None:
            scan_proc.kill()
            scan_proc.wait(timeout=5)
        try:
            os.remove(lock_path)
        except FileNotFoundError:
            pass
    fD = (rD.get("findings") or [{}])[0]
    msgD = fD.get("message") or ""
    actD = fD.get("safe_repair_action") or ""
    nxtD = rD.get("next_action") or ""
    m_rem = re.search(r"in about (\d+)s", msgD)
    rem_sec = int(m_rem.group(1)) if m_rem else 0
    try:
        scan_json = json.loads(scan_out)
    except Exception:
        scan_json = {}

    mL2, _, _ = maintain(sL)
    rL2, _, _ = submit_batch(sL, mL2)
    alL, _ = fixture_aligned(fx)
    d5_elapsed = time.monotonic() - d5_start
    ok_d5 = (
        rL.get("status") == "stopped"
        and rL.get("formal_writes_started") is False
        and rL.get("applied") == 0
        and fL.get("code") == "write_conflict"
        and f"pid={holder.pid}" in msgL
        and holder_ts in msgL
        and "no longer exists" not in msgL
        and "non-localized diagnostic" not in msgL
        and "aoci_maintain" in nxtL
        and "Another session is currently writing" in nxtL
        and "Preserve the current state" not in nxtL
        and "aoci_maintain" in actL
        and "resubmit the same complete batch" not in actL
        and rD.get("status") == "stopped"
        and rD.get("formal_writes_started") is False
        and rD.get("applied") == 0
        and fD.get("code") == "write_conflict"
        and f"pid={dead_pid}" in msgD
        and "not running in this process's view" in msgD
        and rem_sec > 0
        and "non-localized diagnostic" not in msgD
        and "not running in this process's view" in nxtD
        and "aoci_maintain" in nxtD
        and "aoci_maintain" in actD
        and scan_rc == 10
        and scan_json.get("error_code") == "index_lock_timeout"
        and f"pid={dead_pid}" in (scan_json.get("message") or "")
        and "not running in this process's view" in (scan_json.get("message") or "")
        and rL2.get("status") == "applied"
        and alL
    )
    record(g, "D5.live-and-dead-lock-timeout-guidance", "PASS" if ok_d5 else "FAIL",
           f"elapsed={d5_elapsed:.1f}s live_pid={holder.pid} dead_pid={dead_pid} rem_sec={rem_sec} scan_code={scan_json.get('error_code')} scan_rc={scan_rc} recovered={alL}")
    sL.close()

    # D2: REAL index-byte change mid-chain must fail closed (overview_snapshot_changed)
    fx = bigfx or fx
    cli(fx, "config", "set", "overview_delivery.chunk_tokens", "4000")
    sC = Session(fx)
    t, _ = text_of(sC.call("aoci_overview"))
    mm, _ = meta_and_body(t)
    cur = mm.get("next_cursor")
    if not cur:
        record(g, "D2.index-change-mid-chain", "CHAR", "fixture fits one chunk; cannot open a chain")
    else:
        st = land_write(fx, "f011.go", "Provides revised fixture constant unit 11")
        t, err = text_of(sC.call("aoci_overview", {"cursor": cur}))
        mrej, brej = meta_and_body(t)
        ok = st == "applied" and brej is None and ("overview_snapshot_changed" in t or "bad_args" in t or err)
        record(g, "D2.index-change-mid-chain", "PASS" if ok else "FAIL", t[:150])
    sC.close()

    # D3: V2 binds Baseline bytes and must reject baseline-only drift.
    # V1 retains its old byte-compatible continuation with live governance.
    sC = Session(fx)
    t, _ = text_of(sC.call("aoci_overview"))
    mm, _ = meta_and_body(t)
    cur = mm.get("next_cursor")
    if not cur:
        record(g, "D3.baseline-only-mid-chain", "CHAR", "no chain")
    else:
        st = land_write(fx, "f012.go", "Provides fixture constant unit 12")  # unchanged text => index bytes stable
        t, err = text_of(sC.call("aoci_overview", {"cursor": cur}))
        mc, bc = meta_and_body(t)
        if cur.startswith("v2:"):
            stopped = bc is None and is_rejection(t, err) and "overview_snapshot_changed" in t
            legacy_cursor = f"{mm['index_sha256']}:{mm['chunk_tokens']}:{mm['last_entry_ordinal'] + 1}:{mm['chunk_sha256']}"
            legacy_text, legacy_err = text_of(sC.call("aoci_overview", {"cursor": legacy_cursor}))
            legacy_meta, legacy_body = meta_and_body(legacy_text)
            compatible = (not legacy_err and legacy_body is not None
                          and legacy_meta.get("index_sha256") == mm.get("index_sha256"))
            ok = st == "applied" and stopped and compatible
            record(g, "D3.baseline-only-mid-chain", "PASS" if ok else "FAIL",
                   "v2 rejects Baseline drift; v1 preserves byte-compatible continuation"
                   if ok else f"v2_stopped={stopped} v1_compatible={compatible}: {t[:100]}")
        elif st == "applied" and not err and (mc.get("completed") or mc.get("chunk_index")):
            record(g, "D3.baseline-only-mid-chain", "PASS",
                   "v1 proceeds with unchanged Index bytes and live governance")
        else:
            record(g, "D3.baseline-only-mid-chain", "FAIL", t[:150])
    sC.close()

def group_e():
    """Large fresh repository, machine-default batch: the first Maintain must
    fit an ordinary Host tool-result window and stay actionable inline. This is
    the failure a real user hit — a ~1400-file repository answered its first
    Maintain with ~330 KB at 200 per batch, the Host spilled it to disk, and the
    model fell back to scripts that broke on encoding, quoting, and paths.
    Since v0.1.0-rc16 the batch is cut by a byte budget
    (maintain_transport_budget_bytes, default 24 KiB) under a count cap
    (code_cognition_batch_entries, default 50): a create batch carries more
    candidates than one of long existing Entries, the plan no longer repeats
    the candidates, and the response itself stays under the budget."""
    g = "E"
    NF = 260
    BUDGET = 24 * 1024
    fx = make_fixture("fx-large", NF)
    # The transport mechanics below are those of one current batch per
    # Maintain; the three-sibling default is group L's.
    rc, _, out, errs = cli(fx, "config", "set", "code_cognition_parallel_batches", "1")
    if rc != 0: raise RuntimeError(f"config set code_cognition_parallel_batches failed: {out[:200]} {errs[:200]}")
    # Known line counts tighten L3's byte reservation once their fingerprints
    # are outside the racy window. Keep the Guide/first-Maintain comparison
    # from straddling that window without sleeping or disabling the cache.
    when = time.time() - 10
    for directory, dirs, files in os.walk(fx):
        dirs[:] = [d for d in dirs if d not in (".git", ".aoci")]
        for name in files:
            os.utime(os.path.join(directory, name), (when, when))
    s = Session(fx)
    m, t, err = maintain(s)
    plan = m.get("code_plan") or {}
    total = NF + INIT_GENERATED_TARGETS
    included = plan.get("included") or 0
    ok = (not err) and plan.get("max_entries") == 50 and 20 <= included <= 50 \
        and plan.get("remaining") == total - included and len(m.get("candidates") or []) == included \
        and plan.get("transport_budget_bytes") == BUDGET and plan.get("candidates") is None
    record(g, "E1.default-batch-is-budgeted", "PASS" if ok else "FAIL",
           f"max_entries={plan.get('max_entries')} included={included} remaining={plan.get('remaining')} "
           f"cands={len(m.get('candidates') or [])} budget={plan.get('transport_budget_bytes')} plan_cands={plan.get('candidates') is not None}")
    # The Guide shows the model the batch Maintain will issue, not the count cap.
    rc_g, guide, _, _ = cli(fx, "index", "agent", "guide", "--agent", "codex", expect_ok=False)
    gbatch = (guide.get("authoring_batch") or guide.get("batch") or {}) if isinstance(guide, dict) else {}
    ok = gbatch.get("included") == included and gbatch.get("remaining") == plan.get("remaining") \
        and gbatch.get("max_entries") == 50 and gbatch.get("transport_budget_bytes") == BUDGET
    record(g, "E1b.guide-projects-the-budgeted-batch", "PASS" if ok else "FAIL",
           f"guide.included={gbatch.get('included')} guide.remaining={gbatch.get('remaining')} maintain.included={included} budget={gbatch.get('transport_budget_bytes')}")
    size = len(t.encode("utf-8"))
    gov = m.get("governance") or {}
    trunc = gov.get("list_truncation") or {}
    totals = trunc.get("totals") or {}
    findings = gov.get("findings") or []
    missing = (gov.get("code_drift") or {}).get("missing") or []
    ok = size <= BUDGET and len(findings) == 5 and len(missing) == 5 \
        and totals.get("findings") == total and totals.get("code_drift.missing") == total and trunc.get("limit") == 5
    record(g, "E2.first-maintain-fits-transport-budget", "PASS" if ok else "FAIL",
           f"bytes={size} findings={len(findings)}/{totals.get('findings')} missing={len(missing)}/{totals.get('code_drift.missing')} limit={trunc.get('limit')}")
    instr = " ".join(m.get("instructions") or [])
    ok = "aoci_update_entry" in instr and "governance.budget" in instr and "aoci_maintain again" in instr and "parallel" in instr
    record(g, "E3.instructions-say-inline-parallel-remaintain", "PASS" if ok else "FAIL", instr[-200:])
    # candidates and plan stay complete and actionable: author the batch inline,
    # with S fields as long as a real C7 Entry carries, so the update batch
    # below meets long existing Entries.
    long_s = ("Keep the deterministic externally visible behavior of this fixture stable across refactors; " * 4).strip()
    def long_entries(entries):
        for e in entries:
            base = os.path.basename(e["path"])
            e["new_entry"] = f"{base}[CG8S]: F:Provides the {base} fixture behavior for the large repository | R:- | A:- | S:{long_s}"
    r, tw, err = submit_batch(s, m, mutate=long_entries)
    ok = r.get("status") == "applied" and r.get("applied") == included and r.get("remaining") == total - included \
        and "maintain" in (r.get("next_action") or "").lower()
    record(g, "E4.batch-applies-and-continues", "PASS" if ok else "FAIL",
           f"status={r.get('status')} applied={r.get('applied')} remaining={r.get('remaining')} next={str(r.get('next_action'))[:80]}")
    # the next Maintain issues the next budgeted batch against the new preimage, same shape
    m2, t2, _ = maintain(s)
    p2 = m2.get("code_plan") or {}
    included2 = p2.get("included") or 0
    ok = 20 <= included2 <= 50 and p2.get("remaining") == total - included - included2 and len(t2.encode("utf-8")) <= BUDGET
    record(g, "E4b.next-maintain-pages-next-batch", "PASS" if ok else "FAIL",
           f"included={included2} remaining={p2.get('remaining')} bytes={len(t2.encode('utf-8'))}")
    s.close()
    # Verify keeps the complete enumeration: the transport bound is Maintain-only.
    rc, v, _, _ = cli(fx, "verify", expect_ok=False)
    vmissing = ((v.get("governance") or {}).get("code_drift") or {}).get("missing") or []
    vtrunc = (v.get("governance") or {}).get("list_truncation")
    ok = len(vmissing) == total - included and vtrunc is None
    record(g, "E5.verify-lists-every-item", "PASS" if ok else "FAIL", f"verify.missing={len(vmissing)} truncation={vtrunc}")
    # An update batch carries every existing Entry once, so long Entries mean
    # fewer candidates per round, never a response past the budget: this is the
    # shape that overflowed Codex's tool-result cap at a fixed 20 per batch.
    authored = [c["path"] for c in (m.get("candidates") or [])]
    for rel in authored:
        with open(os.path.join(fx, rel), "a", encoding="utf-8") as fh:
            fh.write("\n// touched after the first batch\n")
    s = Session(fx)
    m3, t3, err3 = maintain(s)
    s.close()
    p3 = m3.get("code_plan") or {}
    cands3 = m3.get("candidates") or []
    included3 = p3.get("included") or 0
    ok = (not err3) and 5 <= included3 < included and all(c.get("existing_entry") for c in cands3) \
        and len(cands3) == included3 and len(t3.encode("utf-8")) <= BUDGET and p3.get("remaining") == total - included3
    record(g, "E7.long-entry-update-batch-fits-budget", "PASS" if ok else "FAIL",
           f"included={included3} (create batch was {included}) bytes={len(t3.encode('utf-8'))} existing={sum(1 for c in cands3 if c.get('existing_entry'))}/{len(cands3)} remaining={p3.get('remaining')}")
    # Team configuration moves the cap and the budget; out-of-range values are rejected.
    rc, _, out, errs = cli(fx, "config", "set", "code_cognition_batch_entries", "50")
    rcb, _, _, _ = cli(fx, "config", "set", "maintain_transport_budget_bytes", "65536")
    s = Session(fx)
    m4, t4, err4 = maintain(s)
    s.close()
    p4 = m4.get("code_plan") or {}
    rc0, _, _, e0 = cli(fx, "config", "set", "code_cognition_batch_entries", "0", expect_ok=False)
    rc201, _, _, e201 = cli(fx, "config", "set", "code_cognition_batch_entries", "201", expect_ok=False)
    rclow, _, _, _ = cli(fx, "config", "set", "maintain_transport_budget_bytes", "16383", expect_ok=False)
    rchigh, _, _, _ = cli(fx, "config", "set", "maintain_transport_budget_bytes", "196609", expect_ok=False)
    ok = rc == 0 and rcb == 0 and p4.get("max_entries") == 50 and p4.get("included") == 50 \
        and p4.get("transport_budget_bytes") == 65536 and len(t4.encode("utf-8")) <= 65536 \
        and rc0 != 0 and rc201 != 0 and rclow != 0 and rchigh != 0
    record(g, "E6.batch-and-budget-configurable-and-bounded", "PASS" if ok else "FAIL",
           f"set50 rc={rc} budget rc={rcb} max_entries={p4.get('max_entries')} included={p4.get('included')} "
           f"budget={p4.get('transport_budget_bytes')} bytes={len(t4.encode('utf-8'))} set0={rc0} set201={rc201} low={rclow} high={rchigh}")


# ================================================================ GROUP F
def group_f():
    """The cognition layer must stay visible to Git, and a checkout that only
    rewrites line endings must not read as drift.

    Both classes were reported from a real project. Hiding the formal assets from
    Git made scan publish a Baseline that could never govern the Volumes it left
    out; the failure surfaced much later as a blocked Guide naming neither the
    rule nor the file. The line-ending class needs no ignore rule at all: Git for
    Windows defaults to core.autocrlf=true, so an ordinary clone rewrote every
    Volume and hard-blocked a repository whose own tolerance policy calls that
    difference equivalent."""
    g = "F"
    d = os.path.join(WORK, "fx-visibility")
    shutil.rmtree(d, ignore_errors=True)
    os.makedirs(os.path.join(d, "pkg"))
    with open(os.path.join(d, "pkg", "a.go"), "w") as f:
        f.write("package pkg\n\nfunc A() int { return 1 }\n")
    sh(d, "git", "init", "-q")
    sh(d, "git", "config", "user.email", "fixture@test.invalid")
    sh(d, "git", "config", "user.name", "fixture")
    sh(d, "git", "add", "-A")
    sh(d, "git", "commit", "-q", "-m", "fixture")

    # F4: init must hand the repository the line-ending protection AOCI uses on
    # itself, because nothing else stops a Windows checkout from rewriting the
    # Volumes it governs.
    rc, _, out, errs = cli(d, "init", "--locale", "en-US")
    if rc != 0:
        record(g, "F1.scan-refuses-hidden-cognition", "FAIL", f"init failed: {out[:150]} {errs[:150]}")
        return
    attributes_path = os.path.join(d, ".gitattributes")
    has_normalization = False
    if os.path.exists(attributes_path):
        with open(attributes_path, encoding="utf-8") as fh:
            has_normalization = "text=auto eol=lf" in fh.read()
    record(g, "F4.init-writes-line-ending-protection",
           "PASS" if has_normalization else "FAIL",
           "init wrote .gitattributes normalizing to LF" if has_normalization
           else "init left the repository exposed to autocrlf rewrites")

    # F1/F2: a formal asset hidden from Git must stop scan, naming the asset and
    # the rule, and --dry-run must report the same thing rather than promising a
    # scan that would fail.
    with open(os.path.join(d, ".git", "info", "exclude"), "a", encoding="utf-8") as fh:
        fh.write("\naoci.txt\naoci.meta.txt\naoci.code.txt\n")
    rc, _, out, errs = cli(d, "scan", expect_ok=False)
    blob = (out or "") + (errs or "")
    named = "aoci.code.txt" in blob and "exclude" in blob
    record(g, "F1.scan-refuses-hidden-cognition", "PASS" if rc != 0 and named else "FAIL",
           f"rc={rc} names_asset_and_rule={named} | {blob[:160]}")
    baseline_path = os.path.join(d, ".aoci", "baseline.json")
    record(g, "F1b.refused-scan-writes-no-baseline",
           "PASS" if not os.path.exists(baseline_path) else "FAIL",
           "no Baseline published" if not os.path.exists(baseline_path)
           else "a refused scan still published a Baseline")
    rc_dry, _, out_dry, errs_dry = cli(d, "scan", "--dry-run", expect_ok=False)
    record(g, "F2.dry-run-reports-the-same-refusal", "PASS" if rc_dry != 0 else "FAIL",
           f"rc={rc_dry} | {((out_dry or '') + (errs_dry or ''))[:160]}")

    # F3: with the assets visible, scan succeeds; a pure line-ending rewrite of
    # every Volume afterwards must stay authorable and name its own repair.
    exclude_path = os.path.join(d, ".git", "info", "exclude")
    with open(exclude_path, encoding="utf-8") as fh:
        kept = [line for line in fh.read().splitlines()
                if line.strip() not in ("aoci.txt", "aoci.meta.txt", "aoci.code.txt")]
    with open(exclude_path, "w", encoding="utf-8") as fh:
        fh.write("\n".join(kept) + "\n")
    rc, _, out, errs = cli(d, "scan")
    if rc != 0:
        record(g, "F3.line-ending-rewrite-is-not-a-lockout", "FAIL",
               f"scan failed once assets were visible: {out[:150]} {errs[:150]}")
        return
    for rel in ("aoci.txt", "aoci.meta.txt", "aoci.code.txt"):
        target = os.path.join(d, rel)
        with open(target, "rb") as fh:
            body = fh.read()
        with open(target, "wb") as fh:
            fh.write(body.replace(b"\n", b"\r\n"))
    rc, guide, out, errs = cli(d, "index", "agent", "guide", "--agent", "scenario")
    findings = guide.get("findings") or []
    codes = {f.get("code") for f in findings}
    repairs = [f.get("safe_repair_action") or "" for f in findings
               if str(f.get("code", "")).endswith("_line_ending_only")]
    not_blocked = guide.get("stage") != "blocked" and "code_volume_unbaselined" not in codes
    reported = any(str(code).endswith("_line_ending_only") for code in codes)
    actionable = any("eol=lf" in text or "LF" in text for text in repairs)
    record(g, "F3.line-ending-rewrite-is-not-a-lockout",
           "PASS" if not_blocked and reported and actionable else "FAIL",
           f"stage={guide.get('stage')} reported={reported} actionable={actionable} codes={sorted(c for c in codes if 'volume' in str(c))}")

    # F5: one root cause must produce one blocker. A Managed Scope policy that no
    # longer matches its receipt already reports scope_change_required; a real
    # operator also received business_source_manifest_invalid, went to look at a
    # subsystem that was working, and found nothing there because nothing was
    # wrong with it.
    import json as _json
    for rel in ("aoci.txt", "aoci.meta.txt", "aoci.code.txt"):
        target = os.path.join(d, rel)
        with open(target, "rb") as fh:
            body = fh.read()
        with open(target, "wb") as fh:
            fh.write(body.replace(b"\r\n", b"\n"))
    baseline_path = os.path.join(d, ".aoci", "baseline.json")
    with open(baseline_path, encoding="utf-8") as fh:
        state = _json.load(fh)
    scope_receipt = state.get("managed_scope")
    if not isinstance(scope_receipt, dict):
        record(g, "F5.scope-drift-reports-one-blocker", "CHAR", "fixture carries no Managed Scope receipt")
        return
    scope_receipt["policy_identity"] = "a" * 64
    with open(baseline_path, "w", encoding="utf-8") as fh:
        _json.dump(state, fh, indent=2)
    rc, check, out, errs = cli(d, "check", expect_ok=False)
    codes = {f.get("code") for f in (check.get("findings") or [])}
    single = "scope_change_required" in codes and "business_source_manifest_invalid" not in codes
    record(g, "F5.scope-drift-reports-one-blocker", "PASS" if single else "FAIL",
           f"codes={sorted(str(c) for c in codes)}")

    # F6: the remediation the Guide hands back must be one this repository can
    # actually run. It reaches this instruction only after the baseline-missing
    # branch returned, so a Baseline exists and scan always refuses.
    rc, guide, out, errs = cli(d, "index", "agent", "guide", "--agent", "scenario", expect_ok=False)
    instructions = " ".join(guide.get("instructions") or [])
    offers_scan = "aoci scan" in instructions
    names_scope = "scope" in instructions
    record(g, "F6.scope-drift-remediation-is-runnable", "PASS" if names_scope and not offers_scan else "FAIL",
           f"offers_scan={offers_scan} names_scope={names_scope} | {instructions[:130]}")


def group_f_scope():
    """A line-ending rewrite must not lock a repository out of Scope Change either.

    313a3ab routed Volume comparison through baseline.EquivalentFingerprints and
    F3 pins that on the Maintain path. The same commit declared volumegovernance
    the one consumer that had bypassed the judgement, and nothing enforced that
    claim: internal/scopechange still compared raw SHA. So the very checkout F3
    proves harmless hard-failed a governed Scope Change with
    managed_scope_index_source_stale, while ordinary Verify, Check and Guide
    called the file aligned and offered no work - a block with no move that
    clears it. F3 never leaves the Maintain path, which is why it could not see
    this, and why the defect reached a real user on rc5. This scenario walks the
    Scope Change path instead, and pins both arms: tolerated and reported, and
    a genuinely changed source judged by the layout the fixture actually has
    (see F7b).
    """
    g = "F"
    first = "F7.line-ending-rewrite-does-not-lock-out-scope-change"
    d = os.path.join(WORK, "fx-scope-line-ending")
    shutil.rmtree(d, ignore_errors=True)
    os.makedirs(os.path.join(d, "pkg"))
    # Binary write: Python text mode translates \n to \r\n on Windows, which would
    # leave this fixture already CRLF and make the flip below a content change.
    with open(os.path.join(d, "pkg", "a.go"), "wb") as f:
        f.write(b"package pkg\n\nfunc A() int { return 1 }\n")
    sh(d, "git", "init", "-q")
    sh(d, "git", "config", "user.email", "fixture@test.invalid")
    sh(d, "git", "config", "user.name", "fixture")
    sh(d, "git", "add", "-A")
    sh(d, "git", "commit", "-q", "-m", "fixture")
    rc, _, out, errs = cli(d, "init", "--locale", "en-US")
    if rc != 0:
        record(g, first, "FAIL", f"init failed: {out[:150]} {errs[:150]}")
        return
    rc, _, out, errs = cli(d, "scan")
    if rc != 0:
        record(g, first, "FAIL", f"scan failed: {out[:150]} {errs[:150]}")
        return

    # A policy edit is what makes a Scope Change necessary at all. The rule is a
    # deliberate no-op matching a path that never exists, so the only thing under
    # test is how the source difference is judged.
    rc, _, out, errs = cli(d, "scope", "rule", "add", "no-op-future",
                           "--action", "exclude", "--pattern", "never-present.txt",
                           "--pattern-kind", "file", "--order", "100",
                           "--reason", "scenario no-op policy change")
    if rc != 0:
        record(g, first, "FAIL", f"scope rule add failed: {out[:150]} {errs[:150]}")
        return
    # The candidate set lives outside the repository: inside it, it would become
    # an untracked Index-role source of its own and change the very evaluation
    # under test.
    candidate = os.path.join(WORK, "fx-scope-line-ending-candidates.json")
    with open(candidate, "w", encoding="utf-8") as fh:
        fh.write('{"version":"managed-scope-candidate-set/v1","entries":[],"dispositions":[]}')

    source = os.path.join(d, "pkg", "a.go")
    with open(source, "rb") as fh:
        original = fh.read()
    # Flip to whichever form differs from what is on disk, so the rewrite is a
    # line-ending difference on every platform rather than only where the fixture
    # happened to land as LF. The precondition is then asserted, not assumed: a
    # naive one-way flip over CRLF yields \r\r\n, which is a real content change
    # and would quietly test the opposite of what this scenario claims.
    lf_body = original.replace(b"\r\n", b"\n")
    flipped = lf_body if original != lf_body else lf_body.replace(b"\n", b"\r\n")
    if flipped == original or flipped.replace(b"\r\n", b"\n") != lf_body:
        record(g, first, "FAIL", "fixture precondition: the rewrite is not line-ending-only")
        return
    with open(source, "wb") as fh:
        fh.write(flipped)
    rc, plan, out, errs = cli(d, "scope", "plan", "--prepared-at", "2026-08-29T00:00:00Z",
                              "--candidate-file", candidate, expect_ok=False)
    body = plan.get("plan") or plan
    tolerated = [item.get("path") for item in (body.get("source_line_ending_only") or [])]
    blob = (out or "") + (errs or "")
    ok = rc == 0 and "managed_scope_index_source_stale" not in blob and "pkg/a.go" in tolerated
    record(g, first, "PASS" if ok else "FAIL",
           f"rc={rc} tolerated={tolerated} | {blob[:130]}")

    # Tolerance is not blindness, and a genuinely changed source is judged by
    # the layout. Legacy: the candidate channel edits the index document, so a
    # stale source needs an Entry candidate and the plan fails closed with
    # managed_scope_index_source_stale (pinned in internal/scopechange). Volumes
    # v1, which is what init produces here: the only document the channel can
    # edit is the Root manifest, which holds no Entries, so no candidate could
    # clear that block and refusing it left the repository with no legal move
    # (#47: Maintain and update_entry stop with scope_change_required until the
    # policy is active, and the policy could not be activated). The plan now
    # goes through, keeps the old fingerprint in the postimage Baseline so
    # Maintain still sees the source as Stale, leaves the manifest byte-identical,
    # and reports the retention instead of hiding it.
    with open(source, "wb") as fh:
        fh.write(flipped + b"\nfunc B() int { return 2 }\n")
    with open(os.path.join(d, ".aoci", "baseline.json"), encoding="utf-8") as fh:
        old_sha = ((json.load(fh).get("files") or {}).get("pkg/a.go") or {}).get("sha256")
    rc, env, out, errs = cli(d, "scope", "preview", "--prepared-at", "2026-08-29T00:00:00Z",
                             "--candidate-file", candidate, expect_ok=False)
    body = env.get("plan") or {}
    retained = [item.get("path") for item in (body.get("source_stale_retained") or [])]
    kept = None
    try:
        raw = base64.b64decode((env.get("baseline_postimage") or {}).get("postimage_bytes") or "")
        kept = ((json.loads(raw).get("files") or {}).get("pkg/a.go") or {}).get("sha256") == old_sha
    except Exception as err:  # noqa: BLE001 - the verdict below reports it
        kept = f"undecodable postimage: {err}"
    image = env.get("index_postimage") or {}
    manifest_same = bool(image) and image.get("postimage_sha256") == image.get("preimage_sha256")
    blob = (out or "") + (errs or "")
    ok = rc == 0 and old_sha is not None and "pkg/a.go" in retained and kept is True and manifest_same
    record(g, "F7b.genuinely-changed-source-is-retained-not-blocked-in-volumes",
           "PASS" if ok else "FAIL",
           f"rc={rc} retained={retained} old_digest_kept={kept} manifest_same={manifest_same} | {blob[:120] if rc else ''}")

    # The candidate that used to be the only way past the stale guard is
    # refused before projection: under Volumes it would have been inserted into
    # the Root manifest and applied under auto authorization as low risk.
    with open(source, "rb") as fh:
        live_sha = hashlib.sha256(fh.read()).hexdigest()
    carrying = os.path.join(WORK, "fx-scope-line-ending-entry-candidates.json")
    with open(carrying, "w", encoding="utf-8") as fh:
        json.dump({"version": "managed-scope-candidate-set/v1",
                   "entries": [{"candidate_id": "c1", "path": "pkg/a.go", "source_sha256": live_sha,
                                "new_entry": "a.go[CG5T]: F:Provides fixture unit A | R:- | A:- | S:-",
                                "review_status": "reviewed"}],
                   "dispositions": []}, fh)
    rc, _, out, errs = cli(d, "scope", "preview", "--prepared-at", "2026-08-29T00:00:00Z",
                           "--candidate-file", carrying, expect_ok=False)
    blob = (out or "") + (errs or "")
    ok = rc != 0 and "managed_scope_volumes_entry_candidates_unsupported" in blob and "aoci_maintain" in blob
    record(g, "F7c.volumes-refuses-entry-candidates-before-projection",
           "PASS" if ok else "FAIL", f"rc={rc} | {blob[:160]}")


def group_f_activate():
    """A pending policy and changed source can reach ordinary maintenance in one command."""
    g, name = "F", "F10.scope-activate-preserves-drift-and-pauses-for-approval"
    d = make_fixture("scope-activate", 1)
    s = Session(d)
    try:
        m, _, _ = maintain(s)
        applied, text, _ = submit_batch(s, m)
        if applied.get("status") != "applied":
            record(g, name, "FAIL", f"fixture authoring failed: {text[:160]}")
            return
        rc, _, out, errs = cli(d, "scope", "rule", "add", "future",
                               "--action", "exclude", "--pattern", "future.txt",
                               "--pattern-kind", "file", "--reason", "future artifact")
        if rc != 0:
            record(g, name, "FAIL", f"rule add failed: {(out + errs)[:160]}")
            return
        before = repo_digest(d)
        with open(os.path.join(d, "pkg", "f001.go"), "a", encoding="utf-8") as fh:
            fh.write("\nfunc Changed() int { return 2 }\n")
        rc, result, out, errs = cli(d, "scope", "activate", expect_ok=False)
        after = repo_digest(d)
        unchanged = all(before[p] == after.get(p) for p in
                        (".aoci/config.json", "aoci.txt", "aoci.meta.txt", "aoci.code.txt"))
        m, _, _ = maintain(s)
        retained = [c.get("path") for c in m.get("candidates", [])] == ["pkg/f001.go"]
        if rc != 0 or result.get("status") != "applied" or not unchanged or not retained:
            record(g, name, "FAIL", f"rc={rc} unchanged={unchanged} retained={retained} | {(out + errs)[:160]}")
            return
        submit_batch(s, m)
        aligned, _ = fixture_aligned(d)
        cli(d, "scope", "budget", "set", "--max-tokens", "500000")
        before = repo_digest(d)
        rc, result, out, errs = cli(d, "scope", "activate", expect_ok=False)
        details = result.get("details") or {}
        preview = details.get("preview_file", "")
        after = repo_digest(d)
        unchanged = all(before[p] == after.get(p) for p in
                        (".aoci/config.json", ".aoci/baseline.json", "aoci.txt", "aoci.meta.txt", "aoci.code.txt"))
        saved = (os.path.isfile(preview) and
                 os.path.commonpath([os.path.abspath(preview), os.path.join(d, ".aoci", "scope-change")])
                 == os.path.join(d, ".aoci", "scope-change"))
        commands = all(token in details.get(field, "") for field, token in
                       (("approve_command", "--out-file"), ("apply_command", "--approval-file")))
        ok = (aligned and rc == 2 and result.get("error_code") == "managed_scope_human_approval_required"
              and details.get("interaction_required") is True and details.get("formal_writes_started") is False
              and unchanged and saved and commands)
        record(g, name, "PASS" if ok else "FAIL",
               f"aligned={aligned} approval_rc={rc} unchanged={unchanged} saved={saved} commands={commands}")
    finally:
        s.close()


def group_f_host_dialog():
    """A person approves or rejects a paused Scope Change in the host's dialog.

    The terminal was the only way to approve, and people did not know to open
    one and type a 64-character phrase. aoci_maintain intent=human_approval asks
    through MCP form elicitation instead. Driven here by a client that declares
    elicitation and answers it, against the real binary: a host without dialogs
    and a person who rejects leave every formal byte as it was and say what
    happens next; a person who approves records an approval that scope apply
    takes to aligned.
    """
    g = "F"
    approve_name = "F13.host-dialog-approval-is-recorded-and-applies-to-aligned"
    reject_name = "F14.host-dialog-rejection-or-no-dialog-changes-nothing"
    d = make_fixture("scope-host-dialog", 1)
    s = Session(d)
    try:
        m, _, _ = maintain(s)
        applied, text, _ = submit_batch(s, m)
    finally:
        s.close()
    if applied.get("status") != "applied":
        for name in (reject_name, approve_name):
            record(g, name, "FAIL", f"fixture authoring failed: {text[:160]}")
        return
    rc, _, out, errs = cli(d, "scope", "approval-mode", "review")
    rc2, result, out2, errs2 = cli(d, "scope", "activate", expect_ok=False)
    details = result.get("details") or {}
    request = details.get("host_dialog_request") or {}
    arguments = request.get("arguments") or {}
    preview = details.get("preview_file", "")
    approval = os.path.join(os.path.dirname(preview), "approval.json") if preview else ""
    if rc != 0 or rc2 != 2 or request.get("tool") != "aoci_maintain" or not arguments or not preview:
        for name in (reject_name, approve_name):
            record(g, name, "FAIL", f"activation did not offer a dialog route: rc={rc}/{rc2} | {(out2 + errs2)[:160]}")
        return
    watched = (".aoci/config.json", ".aoci/baseline.json", "aoci.txt", "aoci.meta.txt", "aoci.code.txt")
    before = repo_digest(d)

    plain = Session(d)
    try:
        t1, err1 = text_of(plain.call("aoci_maintain", arguments))
    finally:
        plain.close()
    unavailable = jload(t1)
    shown = []
    def reject(method, params):
        if method != "elicitation/create":
            return None
        shown.append(params.get("message", ""))
        return {"action": "accept", "content": {"decision": "reject", "note": "not this week"}}
    rejecting = Session(d, capabilities={"elicitation": {}}, on_request=reject)
    try:
        t2, err2 = text_of(rejecting.call("aoci_maintain", arguments))
    finally:
        rejecting.close()
    rejected = jload(t2)
    after = repo_digest(d)
    unchanged = all(before.get(p) == after.get(p) for p in watched)
    absent = not os.path.exists(approval)
    ok = (not err1 and unavailable.get("status") == "host_dialog_unavailable"
          and len(unavailable.get("next_commands") or []) == 2
          and not err2 and rejected.get("status") == "rejected" and rejected.get("human_note") == "not this week"
          and len(shown) == 1 and "scope rule remove" in (rejected.get("message") or "") and absent and unchanged)
    record(g, reject_name, "PASS" if ok else "FAIL",
           f"no_dialog={unavailable.get('status')} rejected={rejected.get('status')} shown={len(shown)} "
           f"approval_absent={absent} unchanged={unchanged}" + ("" if ok else f" | {t1[:120]} | {t2[:160]}"))

    shown = []
    def approve(method, params):
        if method != "elicitation/create":
            return None
        shown.append(params.get("message", ""))
        return {"action": "accept", "content": {"decision": "approve"}}
    approving = Session(d, capabilities={"elicitation": {}}, on_request=approve)
    try:
        t3, err3 = text_of(approving.call("aoci_maintain", arguments))
    finally:
        approving.close()
    approved = jload(t3)
    recorded = {}
    try:
        with open(approval, encoding="utf-8") as fh:
            recorded = json.load(fh)
    except (OSError, ValueError):
        pass
    untouched = all(before.get(p) == repo_digest(d).get(p) for p in watched)
    applies = any("--approval-file" in command for command in approved.get("next_commands") or [])
    rc4, _, out4, errs4 = cli(d, "scope", "apply", "--preview-file", preview, "--approval-file", approval, expect_ok=False)
    aligned, _ = fixture_aligned(d)
    ok = (not err3 and approved.get("status") == "approved" and len(shown) == 1 and applies
          and recorded.get("approval_mechanism") == "host_elicitation_confirmation"
          and untouched and rc4 == 0 and aligned)
    record(g, approve_name, "PASS" if ok else "FAIL",
           f"approved={approved.get('status')} shown={len(shown)} mechanism={recorded.get('approval_mechanism')} "
           f"untouched_before_apply={untouched} apply_rc={rc4} aligned={aligned}"
           + ("" if ok else f" | {t3[:160]} | {(out4 + errs4)[:160]}"))


class SessionlessSession(Session):
    """A client on the sessionless 2026-07-28 revision: it never calls
    initialize and sends its revision, client information, and capabilities
    in every request's _meta."""
    def __init__(self, repo, capabilities=None):
        self.repo = repo
        self.on_request = None
        self.meta = {"io.modelcontextprotocol/protocolVersion": "2026-07-28",
                     "io.modelcontextprotocol/clientInfo": {"name": "aoci-scenarios-sessionless", "version": "1.0"},
                     "io.modelcontextprotocol/clientCapabilities": capabilities or {}}
        self.p = subprocess.Popen([BIN, "--repo", repo, "mcp"],
            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            text=True, encoding="utf-8", bufsize=1)
        self.stderr_capture = BoundedStderr(self.p.stderr)
        self.next_id = 1
    def rpc(self, method, params=None, timeout=120):
        params = dict(params or {})
        params["_meta"] = dict(self.meta)
        return super().rpc(method, params, timeout)


def group_f_sessionless_dialog():
    """The host dialog on the sessionless 2026-07-28 revision.

    That revision forbids a server's own requests, so the dialog travels as an
    input request: the first call returns the form and a request state and
    writes nothing, and the client calls again with the person's answer beside
    that state. Driven by a raw sessionless client against the real binary: an
    answer beside a forged state records nothing, and the issued state with an
    approval records one that scope apply takes to aligned.
    """
    g, name = "F", "F16.sessionless-dialog-round-binds-the-answer-and-applies-to-aligned"
    d = make_fixture("scope-sessionless-dialog", 1)
    s = Session(d)
    try:
        m, _, _ = maintain(s)
        applied, text, _ = submit_batch(s, m)
    finally:
        s.close()
    if applied.get("status") != "applied":
        record(g, name, "FAIL", f"fixture authoring failed: {text[:160]}")
        return
    rc, _, _, _ = cli(d, "scope", "approval-mode", "review")
    rc2, result, out2, errs2 = cli(d, "scope", "activate", expect_ok=False)
    details = result.get("details") or {}
    arguments = (details.get("host_dialog_request") or {}).get("arguments") or {}
    preview = details.get("preview_file", "")
    approval = os.path.join(os.path.dirname(preview), "approval.json") if preview else ""
    if rc != 0 or rc2 != 2 or not arguments or not preview:
        record(g, name, "FAIL", f"activation did not offer a dialog route: rc={rc}/{rc2} | {(out2 + errs2)[:160]}")
        return
    watched = (".aoci/config.json", ".aoci/baseline.json", "aoci.txt", "aoci.meta.txt", "aoci.code.txt")
    before = repo_digest(d)
    s = SessionlessSession(d, capabilities={"elicitation": {"form": {}}})
    try:
        first = s.rpc("tools/call", {"name": "aoci_maintain", "arguments": arguments}).get("result") or {}
        form = (first.get("inputRequests") or {}).get("human_approval") or {}
        state = first.get("requestState") or ""
        asked = (first.get("resultType") == "input_required" and form.get("method") == "elicitation/create"
                 and (form.get("params") or {}).get("mode") == "form" and state.startswith("v1:") and not os.path.exists(approval))
        answer = {"human_approval": {"action": "accept", "content": {"decision": "approve"}}}
        t2, err2 = text_of(s.rpc("tools/call", {"name": "aoci_maintain", "arguments": arguments,
                                                 "inputResponses": answer, "requestState": "v1:" + "0" * 64}))
        forged = jload(t2)
        forged_ok = not err2 and forged.get("status") == "stale" and not os.path.exists(approval)
        t3, err3 = text_of(s.rpc("tools/call", {"name": "aoci_maintain", "arguments": arguments,
                                                 "inputResponses": answer, "requestState": state}))
        approved = jload(t3)
    finally:
        s.close()
    recorded = {}
    try:
        with open(approval, encoding="utf-8") as fh:
            recorded = json.load(fh)
    except (OSError, ValueError):
        pass
    untouched = all(before.get(path) == repo_digest(d).get(path) for path in watched)
    rc4, _, out4, errs4 = cli(d, "scope", "apply", "--preview-file", preview, "--approval-file", approval, expect_ok=False)
    aligned, _ = fixture_aligned(d)
    ok = (asked and forged_ok and not err3 and approved.get("status") == "approved"
          and recorded.get("approval_mechanism") == "host_elicitation_confirmation"
          and untouched and rc4 == 0 and aligned)
    record(g, name, "PASS" if ok else "FAIL",
           f"asked={asked} forged={forged.get('status')} approved={approved.get('status')} "
           f"mechanism={recorded.get('approval_mechanism')} untouched_before_apply={untouched} apply_rc={rc4} aligned={aligned}"
           + ("" if ok else f" | {str(first)[:160]} | {t2[:120]} | {t3[:160]} | {(out4 + errs4)[:120]}"))


def group_f_observe_review():
    """A Host reviews changed Observe evidence without leaving MCP (#151).

    The acceptance the reporter proposed: in an aligned repository change only
    one test file the production profile observes, then list the evidence,
    review it, confirm it, and reach maintenance from MCP alone; and once the
    bytes move again, the confirmation issued for the old listing must not be
    usable.
    """
    g, name = "F", "F15.observe-review-confirms-the-listed-bytes-and-refuses-moved-ones"
    d = make_fixture("observe-review", 1)
    s = Session(d)
    try:
        m, _, _ = maintain(s)
        applied, text, _ = submit_batch(s, m)
        if applied.get("status") != "applied":
            record(g, name, "FAIL", f"fixture authoring failed: {text[:160]}")
            return
        test_file = os.path.join(d, "pkg", "f001_test.go")
        with open(test_file, "w", encoding="utf-8") as fh:
            fh.write('package pkg\n\nimport "testing"\n\nfunc TestF001(t *testing.T) {}\n')
        rc, _, out, errs = cli(d, "scope", "acknowledge", "--reviewed-by", "fixture")
        if rc != 0:
            record(g, name, "FAIL", f"baselining the observed test failed: {(out + errs)[:160]}")
            return
        with open(test_file, "a", encoding="utf-8") as fh:
            fh.write("\n// reviewed change\n")
        blocked, t1, _ = maintain(s)
        listing = blocked.get("observe_review") or {}
        listed = [item.get("path") for item in listing.get("evidence") or []]
        before = repo_digest(d)
        with open(test_file, "a", encoding="utf-8") as fh:
            fh.write("// moved after the listing\n")
        t2, err2 = text_of(s.call("aoci_maintain", {"intent": "observe_review", "observe_review": {
            "review_digest": listing.get("review_digest", ""), "reviewed_by": "scenario-host"}}))
        stale = jload(t2)
        unchanged = before.get(".aoci/baseline.json") == repo_digest(d).get(".aoci/baseline.json")
        fresh = (stale.get("observe_review") or {}).get("review_digest", "")
        t3, err3 = text_of(s.call("aoci_maintain", {"intent": "observe_review", "observe_review": {
            "review_digest": fresh, "reviewed_by": "scenario-host"}}))
        confirmed = jload(t3)
        after, t4, _ = maintain(s)
    finally:
        s.close()
    aligned, _ = fixture_aligned(d)
    ok = (blocked.get("next_action") == "review_observed_evidence" and listed == ["pkg/f001_test.go"]
          and listing.get("confirm_request") is not None
          and not err2 and stale.get("status") == "stale" and unchanged and fresh and fresh != listing.get("review_digest")
          and not err3 and confirmed.get("status") == "acknowledged" and confirmed.get("formal_writes_started") is True
          and confirmed.get("review_digest") == fresh and confirmed.get("acknowledged_paths") == ["pkg/f001_test.go"]
          and after.get("observe_review") is None and after.get("next_action") != "review_observed_evidence" and aligned)
    record(g, name, "PASS" if ok else "FAIL",
           f"listed={listed} stale={stale.get('status')} baseline_unchanged={unchanged} confirmed={confirmed.get('status')} "
           f"after={after.get('next_action')} aligned={aligned}" + ("" if ok else f" | {t1[:120]} | {t2[:120]} | {t3[:120]}"))


def group_f_ignored_tool_file():
    """A file another tool writes into a Git-ignored directory between preview
    and Apply is not part of the change (#101).

    Git-ignored files are policy candidates so that a rule may pull one in, and
    until rc19 they stayed in the Scope Change envelope with the inventory
    counts that include them. CodeGraph's watcher rewriting its lock file while
    a human reviewed a preview then made Apply fail with a replay mismatch, an
    error that reads as the operator's fault when no sequence of correct steps
    could pass. The ignore rule lives in .git/info/exclude so that the rule
    itself is not a new candidate, and the directory name is one no built-in
    rule knows, so what is under test is the envelope, not a safety category.
    """
    g, name = "F", "F12.ignored-tool-file-between-preview-and-apply-keeps-replay-stable"
    d = make_fixture("scope-ignored-tool-file", 1)
    # Author the fixture first so that the only thing between the repository
    # and aligned afterwards is the policy change itself.
    s = Session(d)
    try:
        m, _, _ = maintain(s)
        applied, text, _ = submit_batch(s, m)
    finally:
        s.close()
    if applied.get("status") != "applied":
        record(g, name, "FAIL", f"fixture authoring failed: {text[:160]}")
        return
    with open(os.path.join(d, ".git", "info", "exclude"), "a", encoding="utf-8") as fh:
        fh.write(".toolstate/\n")
    rc, _, out, errs = cli(d, "scope", "rule", "add", "no-op-future",
                           "--action", "exclude", "--pattern", "never-present.txt",
                           "--pattern-kind", "file", "--order", "100",
                           "--reason", "scenario no-op policy change")
    if rc != 0:
        record(g, name, "FAIL", f"scope rule add failed: {(out + errs)[:160]}")
        return
    candidate = os.path.join(WORK, "fx-scope-ignored-tool-candidates.json")
    with open(candidate, "w", encoding="utf-8") as fh:
        fh.write('{"version":"managed-scope-candidate-set/v1","entries":[],"dispositions":[]}')
    rc, _, out, errs = cli(d, "scope", "preview", "--candidate-file", candidate, expect_ok=False)
    if rc != 0:
        record(g, name, "FAIL", f"scope preview failed: {(out + errs)[:160]}")
        return
    preview = os.path.join(WORK, "fx-scope-ignored-tool-preview.json")
    with open(preview, "w", encoding="utf-8") as fh:
        fh.write(out)
    os.makedirs(os.path.join(d, ".toolstate"), exist_ok=True)
    with open(os.path.join(d, ".toolstate", "tool.lock"), "w", encoding="utf-8") as fh:
        fh.write("pid 4242\n")
    rc, result, out, errs = cli(d, "scope", "apply", "--preview-file", preview, expect_ok=False)
    aligned, _ = fixture_aligned(d)
    ok = rc == 0 and result.get("status") == "applied" and aligned
    record(g, name, "PASS" if ok else "FAIL",
           f"rc={rc} status={result.get('status')} aligned={aligned} | {(out + errs)[:160] if rc else ''}")


def group_f_held_sources():
    """A first scan over an image, an empty file, and a file above the read limit
    reaches aligned in auto mode: the three are held out as code_skipped with their
    cause, never dressed as orphans, alignment does not move when another image
    lands, and a held file can still be authored directly (it then leaves skipped).
    Releases up to v0.1.0-rc14 stopped the first Maintain here with
    pending_curation: markers that Volumes v1 had no decision path to clear."""
    g, name = "F", "F11.held-sources-reach-aligned-without-a-decision"
    d = os.path.join(WORK, "held-sources")
    shutil.rmtree(d, ignore_errors=True)
    for sub in ("pkg", "assets", "data"):
        os.makedirs(os.path.join(d, sub))
    for i in (1, 2):
        with open(os.path.join(d, "pkg", f"f{i:03}.go"), "w") as f:
            f.write(f"package pkg\n\n// fixture unit {i}: independent constant provider\nfunc F{i:03}() int {{ return {i} }}\n")
    png = b"\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00"
    with open(os.path.join(d, "assets", "logo.png"), "wb") as f:
        f.write(png)
    open(os.path.join(d, "data", "empty.txt"), "wb").close()
    with open(os.path.join(d, "data", "dump.txt"), "w") as f:
        f.write("row\n" * ((1 << 20) // 4 + 1))
    sh(d, "git", "init", "-q")
    sh(d, "git", "config", "user.email", "fixture@test.invalid")
    sh(d, "git", "config", "user.name", "fixture")
    sh(d, "git", "add", "-A")
    sh(d, "git", "commit", "-q", "-m", "fixture")
    rc, _, out, errs = cli(d, "init", "--locale", "en-US")
    if rc != 0:
        record(g, name, "FAIL", f"init failed: {(out + errs)[:160]}")
        return
    rc, scan, out, errs = cli(d, "scan")
    counts = scan.get("skipped_sources") or {}
    announced = rc == 0 and counts.get("total") == 3 and counts.get("binary") == 1 \
        and counts.get("empty") == 1 and counts.get("oversize") == 1 and "unreadable" not in counts
    probes = {"assets/logo.png", "data/empty.txt", "data/dump.txt"}
    s = Session(d)
    try:
        m, text, _ = maintain(s)
        gov = m.get("governance") or {}
        markers = [str(o) for o in (m.get("orphan_remove_candidates") or [])]
        cands = {c.get("path") for c in (m.get("candidates") or [])}
        drift = gov.get("code_drift") or {}
        # Maintain samples its findings while it carries candidates (five since
        # rc16); the complete held-source causes come from Verify.
        _, vdoc, _, _ = cli(d, "verify", expect_ok=False)
        causes = {f.get("target"): f.get("cause") for f in ((vdoc.get("governance") or {}).get("findings") or []) if f.get("code") == "code_skipped"}
        first_ok = (m.get("status") == "repair_required" and not markers and bool(m.get("authoring_meta"))
                    and not (cands & probes) and set(drift.get("skipped") or []) == probes
                    and causes == {"assets/logo.png": "binary", "data/empty.txt": "empty", "data/dump.txt": "oversize"})
        if not first_ok:
            record(g, name, "FAIL", f"announced={announced} status={m.get('status')} markers={markers[:3]} "
                                    f"skipped={drift.get('skipped')} causes={causes} | {text[:120]}")
            return
        applied, atext, _ = submit_batch(s, m)
        aligned, _ = fixture_aligned(d)
        if applied.get("status") != "applied" or not aligned:
            record(g, name, "FAIL", f"auto authoring did not align: status={applied.get('status')} aligned={aligned} | {atext[:160]}")
            return
        with open(os.path.join(d, "assets", "new.png"), "wb") as f:
            f.write(png + b"new")
        still, v = fixture_aligned(d)
        skipped = set(((v.get("governance") or {}).get("code_drift") or {}).get("skipped") or [])
        with open(os.path.join(d, "assets", "logo.png"), "rb") as f:
            sha = hashlib.sha256(f.read()).hexdigest()
        r = jload(text_of(s.call("aoci_update_entry", {"path": "assets/logo.png", "source_sha256": sha,
                  "new_entry": "logo.png[CG1T]: F:Brand mark shown by the fixture | R:- | A:- | S:-"}))[0]) or {}
        after, v2 = fixture_aligned(d)
        skipped2 = set(((v2.get("governance") or {}).get("code_drift") or {}).get("skipped") or [])
        ok = (announced and still and skipped == probes | {"assets/new.png"} and r.get("status") == "applied"
              and after and skipped2 == {"assets/new.png", "data/empty.txt", "data/dump.txt"})
        record(g, name, "PASS" if ok else "FAIL",
               f"announced={announced} new_png_holds={still} direct_author={r.get('status')} "
               f"aligned_after={after} skipped={sorted(skipped2)}")
    finally:
        s.close()


def group_f_deleted_observe():
    """Deleting a tracked observe source must not wedge acknowledgement.

    scope status keys an observe removal on the source snapshot; the Scope Change
    plan keyed it on the role map. A file deleted from the worktree but still
    tracked by Git is evaluated as an unsafe filesystem object, so it stayed in
    the role map and read as "reclassified by policy" rather than "gone". status
    listed it, the plan did not, and the review set scope acknowledge submits
    could never match - the refusal named neither the extra nor the missing path,
    and nothing the operator could run cleared it.
    """
    g = "F"
    name = "F8.deleted-observe-source-can-be-acknowledged"
    d = os.path.join(WORK, "fx-deleted-observe")
    shutil.rmtree(d, ignore_errors=True)
    os.makedirs(os.path.join(d, "pkg"))
    with open(os.path.join(d, "pkg", "a.go"), "wb") as f:
        f.write(b"package pkg\n\nfunc A() int { return 1 }\n")
    with open(os.path.join(d, "pkg", "a_test.go"), "wb") as f:
        f.write(b"package pkg\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { _ = A() }\n")
    sh(d, "git", "init", "-q")
    sh(d, "git", "config", "user.email", "fixture@test.invalid")
    sh(d, "git", "config", "user.name", "fixture")
    sh(d, "git", "add", "-A")
    sh(d, "git", "commit", "-q", "-m", "fixture")
    for step in ("init", "scan"):
        args = [step] if step == "scan" else [step, "--locale", "en-US"]
        rc, _, out, errs = cli(d, *args)
        if rc != 0:
            record(g, name, "FAIL", f"{step} failed: {out[:120]} {errs[:120]}")
            return

    # Delete one observe source while Git still tracks it -- what an ordinary
    # "I removed this test" looks like -- and add another, so more than one
    # observe change is pending. The second change is what makes this scenario
    # able to fail at all: with the deletion alone the plan computed an empty
    # change set, skipped the review gate entirely, and acknowledged happily
    # while still not seeing the removal.
    os.remove(os.path.join(d, "pkg", "a_test.go"))
    with open(os.path.join(d, "pkg", "b_test.go"), "wb") as f:
        f.write(b"package pkg\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) { _ = A() }\n")
    rc, status, out, errs = cli(d, "scope", "status", expect_ok=False)
    drift = status.get("drift") or {}
    removed = drift.get("observed_removed") or []
    pending = status.get("observed_pending_review") or 0
    if "pkg/a_test.go" not in removed or pending < 2:
        record(g, name, "CHAR",
               f"fixture precondition: need the removal plus another pending change, got removed={removed} pending={pending}")
        return

    rc, result, out, errs = cli(d, "scope", "acknowledge", "--reviewed-by", "scenario", expect_ok=False)
    blob = (result.get("message") or "") + out
    ok = rc == 0 and result.get("status") == "applied"
    record(g, name, "PASS" if ok else "FAIL",
           f"rc={rc} status={result.get('status')} | {blob[:120]}")

    # And the acknowledgement must have actually retired the fingerprint, not
    # merely returned success.
    rc, status, out, errs = cli(d, "scope", "status", expect_ok=False)
    pending = status.get("observed_pending_review")
    record(g, "F8b.acknowledgement-retires-the-vanished-fingerprint",
           "PASS" if pending == 0 else "FAIL", f"observed_pending_review={pending}")


def group_f_excluded_tracked():
    """A repository that tracks an excluded file must still initialize.

    Initial-scope approval keyed on a counter that incremented for every tracked
    path a built-in rule EXCLUDED, so one tracked file under vendor/, dist/ or
    any other built-in generated directory refused init outright. An excluded
    path is never opened, so it cannot make initialization unsafe - and every
    remediation the refusal offered was wrong for that category: removing the
    file or gitignoring it both mean deleting it from the repository, gitignore
    does not untrack an already tracked file, and the opt-in it named accepts
    only sensitive paths and reads the config file that only init creates.
    A project vendoring its own framework source could not be onboarded at all.
    """
    g = "F"
    d = os.path.join(WORK, "fx-excluded-tracked")
    shutil.rmtree(d, ignore_errors=True)
    os.makedirs(os.path.join(d, "pkg"))
    os.makedirs(os.path.join(d, "vendor", "framework", "src"))
    with open(os.path.join(d, "pkg", "a.go"), "wb") as f:
        f.write(b"package pkg\n\nfunc A() int { return 1 }\n")
    # Hand-maintained framework source that happens to live under vendor/.
    with open(os.path.join(d, "vendor", "framework", "src", "core.ts"), "wb") as f:
        f.write(b"export const SECRETLESS_MARKER = 'vendored-source'\n")
    sh(d, "git", "init", "-q")
    sh(d, "git", "config", "user.email", "fixture@test.invalid")
    sh(d, "git", "config", "user.name", "fixture")
    sh(d, "git", "add", "-A")
    sh(d, "git", "commit", "-q", "-m", "fixture")

    rc, _, out, errs = cli(d, "init", "--locale", "en-US")
    blob = (out or "") + (errs or "")
    record(g, "F9.tracked-excluded-file-does-not-refuse-init",
           "PASS" if rc == 0 else "FAIL",
           f"rc={rc}" if rc == 0 else f"rc={rc} | {blob[:200]}")
    if rc != 0:
        return

    # The layout must be the current one. A repository that reaches init through
    # a fallback path gets a Legacy monolithic index instead, which is a quieter
    # failure than a refusal.
    root_marker = ""
    root_path = os.path.join(d, "aoci.txt")
    if os.path.exists(root_path):
        with open(root_path, encoding="utf-8") as fh:
            root_marker = fh.readline().strip()
    record(g, "F9b.init-still-produces-the-volumes-layout",
           "PASS" if root_marker.startswith("#AOCI-ROOT-MANIFEST") else "FAIL",
           f"root marker: {root_marker[:60]}")

    rc, _, out, errs = cli(d, "scan")
    if rc != 0:
        record(g, "F9c.excluded-file-stays-excluded-and-unread", "FAIL",
               f"scan failed: {(out + errs)[:160]}")
        return
    rc, body, _, _ = cli(d, "scope", "explain", "vendor/framework/src/core.ts")
    role = (body or {}).get("role") or ""
    # And its content never reaches formal cognition.
    leaked = False
    for asset in ("aoci.txt", "aoci.meta.txt", "aoci.code.txt"):
        path = os.path.join(d, asset)
        if not os.path.exists(path):
            continue
        with open(path, encoding="utf-8") as fh:
            if "SECRETLESS_MARKER" in fh.read():
                leaked = True
    record(g, "F9c.excluded-file-stays-excluded-and-unread",
           "PASS" if role == "exclude" and not leaked else "FAIL",
           f"role={role or '(none)'} content_reached_cognition={leaked}")


# ================================================================ GROUP N
# next_commands 与认知状态语义: 终态/阻断指引必须指向真实可调用面, 且这些命令
# 必须真的能跑; 已交付+已认证的认知在树漂移时是 uncertain, 不是 invalid。
# 两个宿主在两个仓库上独立撞过这两处: 一个按 "Verify, Aggregate Check, Guide"
# 在 MCP 工具面上找不到任何东西, 一个在 10/10 认证后因功能分支在途文件读到
# cognition_state=invalid 而被诱导重新交付整个索引。

def run_returned_command(fx, command):
    """Run a next_commands string exactly as returned (agent placeholder filled)."""
    filled = command.replace("{agent}", "claude")
    proc = subprocess.run(filled, shell=True, cwd=fx, capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=120)
    return proc.returncode, (proc.stdout or "") + (proc.stderr or "")

def overview_meta_and_full_body(text):
    """meta_and_body, but a single-shot full delivery keeps its body: a small
    index answers with kv metadata plus the body inline and no chunk marker,
    and the shared helper's kv branch returns body=None for that shape."""
    if MARK in text:
        return meta_and_body(text)
    head, sep, rest = text.partition("<<<AOCI_OVERVIEW_BODY_BEGIN")
    return parse_kv(head), (sep + rest) if sep else None

NEUTRAL_ROOT = "/<repository>"


def parse_body_entries(body, fx):
    """Ordinal-ordered (rel_path, tag, core_f) parsed from a delivered body.
    Section roots are historical coordinates: a new index records the neutral
    root, an older one the fixture path. On Windows the fixture path is
    backslashed while the index writes forward slashes, so both sides are
    normalized before the prefix strip — os.path.relpath is unreliable across
    mixed separators."""
    entries, section = [], ""
    fx_norm = fx.replace("\\", "/").rstrip("/")
    for line in (body or "").splitlines():
        line = line.rstrip("\r")
        if line.startswith("===") and line.endswith("==="):
            raw = line.strip("=").replace("\\", "/")
            if raw.startswith(NEUTRAL_ROOT):
                rel = raw[len(NEUTRAL_ROOT):].strip("/")
            else:
                rel = raw[len(fx_norm):].strip("/") if raw.startswith(fx_norm) else raw.strip("/")
            rel = "" if rel in (".", "") else rel
            section = rel + "/" if rel else ""
            continue
        m = re.match(r"^([^\s#=<│─][^\[]*)\[([A-Z0-9]+)\]: F:(.*?) \| R:", line)
        if m:
            entries.append((section + m.group(1), m.group(2), m.group(3)))
    return entries


# ---------------------------------------------------------------- group M
def current_entries(fx):
    """Ordinal-ordered (rel_path, tag, core_f) of the fixture's Code Volume as
    it stands on disk: the canonical sequence a delta's ordinals point into."""
    with open(os.path.join(fx, "aoci.code.txt"), encoding="utf-8") as fh:
        return parse_body_entries(fh.read(), fx)

def delivery_proof_arguments(fx, t, wrong=False):
    """Build both proofs for a full-form delivery (complete or delta) from the
    current on-disk sequence; `wrong` answers every core F incorrectly."""
    meta, body = overview_meta_and_full_body(t)
    ordinals = meta.get("challenge_ordinals") or []
    if isinstance(ordinals, int):
        ordinals = [ordinals]
    if isinstance(ordinals, str):
        ordinals = [int(x) for x in ordinals.split(",") if x.strip()]
    entries = current_entries(fx)
    answers = []
    for o in ordinals:
        path, tag, core_f = entries[o - 1]
        answers.append({"ordinal": o, "object_identity": path, "tag": tag,
                        "core_f": "nothing like the delivered responsibility" if wrong else core_f})
    att = {"version": "model-cognition-attestation/v1",
           "index_sha256": meta.get("challenge_index_sha256"),
           "entry_sequence_sha256": meta.get("challenge_entry_sequence_sha256"),
           "entry_count": meta.get("challenge_entry_count"),
           "challenge_digest": meta.get("challenge_digest"),
           "reported_entry_count": meta.get("entry_count"),
           "reported_estimated_tokens": meta.get("estimated_tokens"),
           "coverage_percent": 100, "system_mastery_percent": 85, "confidence_percent": 90,
           "truncation_detected": False, "unseen_sections": [], "uncertainty_reasons": [],
           "challenge_answers": answers}
    confirm = {"version": "overview-delivery-receipt/v1",
               "body_sha256": meta.get("body_sha256"),
               "body_bytes": meta.get("body_utf8_bytes"),
               "end_marker_observed": True}
    return {"host_delivery_confirmation": confirm, "model_cognition_attestation": att}

def attest_delivery(s, fx, t, wrong=False):
    t2, err = text_of(s.call("aoci_overview", delivery_proof_arguments(fx, t, wrong)))
    return parse_kv(t2), t2

def truthy(value):
    """parse_kv reads true/false into booleans; a comparison that accepts both."""
    return value is True or value == "true"

def pass_probe(s, fx):
    """Take the two-question probe and answer it from the on-disk sequence."""
    t, err = text_of(s.call("aoci_overview", {"check_only": True, "probe": True}))
    probe = jload(t).get("cognition_probe") or {}
    entries = current_entries(fx)
    answers = []
    for o in probe.get("ordinals") or []:
        path, tag, core_f = entries[o - 1]
        answers.append({"ordinal": o, "object_identity": path, "tag": tag, "core_f": core_f})
    t2, err = text_of(s.call("aoci_overview", {"check_only": True,
        "probe_answers": {"version": "cognition-probe/v1", "digest": probe.get("digest"), "answers": answers}}))
    return (jload(t2).get("probe_result") or {}).get("result") == "pass"

def add_source_and_align(s, fx, fname):
    """Create one new fixture source and author its Entry."""
    with open(os.path.join(fx, "pkg", fname), "w") as f:
        f.write("package pkg\n\n// added unit\nfunc Added() int { return 99 }\n")
    m, t, err = maintain(s)
    a, tw, err = submit_batch(s, m)
    return a.get("aligned") is True

def group_m_delta():
    """Incremental delivery (the L5 section of the delivery contract): after a
    passing complete Attestation and a probe pass, delta_since delivers exactly
    the changed and added Entries; a passing delta Attestation re-anchors the
    base; no probe, a restart, a partial delta Attestation, and an unchanged
    base each answer as the contract says."""
    g = "M"
    fx = make_fixture("fx-delta", 8)
    s = Session(fx)
    m, t, err = maintain(s)
    a, tw, err = submit_batch(s, m)
    t, err = text_of(s.call("aoci_overview"))
    meta, body = overview_meta_and_full_body(t)
    base = meta.get("index_sha256")
    proof, pt = attest_delivery(s, fx, t)
    attested = a.get("aligned") is True and meta.get("delivery_mode") == "full" and proof.get("model_attestation") == "pass"
    # -- M1: one Entry revised, one added: the delta is exactly those two
    changed = land_write(fx, "f001.go", "revised constant provider one") == "applied"
    added = add_source_and_align(s, fx, "f009.go")
    probed = pass_probe(s, fx)
    t, err = text_of(s.call("aoci_overview", {"delta_since": base}))
    meta, body = overview_meta_and_full_body(t)
    delivered = parse_body_entries(body, fx) if body else []
    entries = current_entries(fx)
    paths = [p for p, _, _ in entries]
    want_changed = str(paths.index("pkg/f001.go") + 1) if "pkg/f001.go" in paths else "?"
    want_added = str(paths.index("pkg/f009.go") + 1) if "pkg/f009.go" in paths else "?"
    shaped = (attested and changed and added and probed and meta.get("delivery_mode") == "delta"
              and str(meta.get("delta_object_count")) == "2" and len(delivered) == 2
              and str(meta.get("delta_changed_ordinals")) == want_changed
              and str(meta.get("delta_added_ordinals")) == want_added
              and str(meta.get("scope_object_count")) == str(len(entries))
              and meta.get("delta_base_scope_identity") == base
              and {p for p, _, _ in delivered} == {"pkg/f001.go", "pkg/f009.go"})
    record(g, "M1.delta-carries-exactly-the-changed-and-added-entries", "PASS" if shaped else "FAIL",
           f"attested={attested} changed={changed} added={added} probed={probed} mode={meta.get('delivery_mode')} "
           f"count={meta.get('delta_object_count')} delivered={[p for p, _, _ in delivered]}"[:200])
    # -- M2: the delta Attestation passes against the complete identity facts and re-anchors
    proof, pt = attest_delivery(s, fx, t)
    after_first = meta.get("index_sha256")
    second_changed = land_write(fx, "f002.go", "revised constant provider two") == "applied"
    probed = pass_probe(s, fx)
    t2, err = text_of(s.call("aoci_overview", {"delta_since": after_first}))
    meta2, body2 = overview_meta_and_full_body(t2)
    delivered2 = parse_body_entries(body2, fx) if body2 else []
    ok2 = (proof.get("model_attestation") == "pass" and truthy(proof.get("model_full_cognition_reliable"))
           and second_changed and probed and meta2.get("delivery_mode") == "delta"
           and str(meta2.get("delta_object_count")) == "1" and [p for p, _, _ in delivered2] == ["pkg/f002.go"])
    record(g, "M2.delta-attestation-passes-and-the-next-delta-covers-only-newer-writes", "PASS" if ok2 else "FAIL",
           f"attestation={proof.get('model_attestation')} reliable={proof.get('model_full_cognition_reliable')} "
           f"mode={meta2.get('delivery_mode')} count={meta2.get('delta_object_count')} delivered={[p for p, _, _ in delivered2]}"[:200])
    proof2, _ = attest_delivery(s, fx, t2)
    after_second = meta2.get("index_sha256")
    # -- M3: without a probe pass the request answers the complete scope
    third_changed = land_write(fx, "f003.go", "revised constant provider three") == "applied"
    t3, err = text_of(s.call("aoci_overview", {"delta_since": after_second}))
    meta3, _ = overview_meta_and_full_body(t3)
    ok3 = (proof2.get("model_attestation") == "pass" and third_changed
           and meta3.get("delivery_mode") == "full" and meta3.get("fallback_reason") == "delta_probe_required")
    record(g, "M3.no-probe-pass-answers-the-complete-scope", "PASS" if ok3 else "FAIL",
           f"mode={meta3.get('delivery_mode')} reason={meta3.get('fallback_reason')}"[:200])
    # -- M4: a partial delta Attestation drops the base
    probed = pass_probe(s, fx)
    t4, err = text_of(s.call("aoci_overview", {"delta_since": after_second}))
    meta4, _ = overview_meta_and_full_body(t4)
    wrong, _ = attest_delivery(s, fx, t4, wrong=True)
    rejected_checkpoint, rejected_err = text_of(s.call("aoci_overview", {"check_only": True, "cognition_state_version": "cognition-state/v2"}))
    assessment4 = jload(rejected_checkpoint).get("assessment") or {}
    probed2 = pass_probe(s, fx)
    t5, err = text_of(s.call("aoci_overview", {"delta_since": after_second}))
    meta5, _ = overview_meta_and_full_body(t5)
    ok4 = (probed and meta4.get("delivery_mode") == "delta" and wrong.get("model_attestation") in ("partial", "fail")
           and not rejected_err and assessment4.get("recall") == "none"
           and assessment4.get("delivery_guidance") == "full_system_claim_disabled_source_bound_task_continuation_allowed"
           and probed2 and meta5.get("delivery_mode") == "full" and meta5.get("fallback_reason") == "delta_base_unknown")
    record(g, "M4.partial-delta-attestation-drops-the-base", "PASS" if ok4 else "FAIL",
           f"delta={meta4.get('delivery_mode')} wrong={wrong.get('model_attestation')} next={meta5.get('delivery_mode')} reason={meta5.get('fallback_reason')}"[:200])
    proof5, _ = attest_delivery(s, fx, t5)
    current = meta5.get("index_sha256")
    # -- M5: an unchanged base answers an empty delta without a proof
    probed = pass_probe(s, fx)
    t6, err = text_of(s.call("aoci_overview", {"delta_since": current}))
    meta6, body6 = overview_meta_and_full_body(t6)
    ok5 = (proof5.get("model_attestation") == "pass" and probed and meta6.get("delivery_mode") == "delta"
           and str(meta6.get("delta_object_count")) == "0" and truthy(meta6.get("completed"))
           and not body6 and "challenge_digest" not in t6 and truthy(meta6.get("model_full_cognition_reliable")))
    record(g, "M5.unchanged-base-answers-an-empty-delta", "PASS" if ok5 else "FAIL",
           f"mode={meta6.get('delivery_mode')} count={meta6.get('delta_object_count')} completed={meta6.get('completed')} body={bool(body6)}"[:200])
    s.close()
    # -- M6: a new Host session has no base: the request answers the complete scope
    s2 = Session(fx)
    probed = pass_probe(s2, fx)
    t7, err = text_of(s2.call("aoci_overview", {"delta_since": current}))
    meta7, _ = overview_meta_and_full_body(t7)
    s2.close()
    ok6 = probed and meta7.get("delivery_mode") == "full" and meta7.get("fallback_reason") == "delta_base_unknown"
    record(g, "M6.restart-has-no-base", "PASS" if ok6 else "FAIL",
           f"mode={meta7.get('delivery_mode')} reason={meta7.get('fallback_reason')}"[:200])

    # M8: a replayed proof and anchor from before compaction cannot replace
    # the fresh full delivery in the new compaction cycle.
    replay_session = Session(fx)
    previous, previous_err = text_of(replay_session.call("aoci_overview"))
    old_args = delivery_proof_arguments(fx, previous)
    previous_proof, previous_proof_err = text_of(replay_session.call("aoci_overview", old_args))
    checkpoint_v2 = {"check_only": True, "cognition_state_version": "cognition-state/v2"}
    declared, declared_err = text_of(replay_session.call("aoci_overview", dict(
        checkpoint_v2, refresh_reasons=["context_compaction"], refresh_event_id="M8-compact")))
    replay, replay_err = text_of(replay_session.call("aoci_overview", old_args))
    checked, checked_err = text_of(replay_session.call("aoci_overview", checkpoint_v2))
    fresh, fresh_err = text_of(replay_session.call("aoci_overview", {"delta_since": old_args["model_cognition_attestation"]["index_sha256"]}))
    fresh_meta, fresh_body = overview_meta_and_full_body(fresh)
    fresh_proof, _ = attest_delivery(replay_session, fx, fresh)
    restored, restored_err = text_of(replay_session.call("aoci_overview", checkpoint_v2))
    replay_session.close()
    before_assessment = jload(declared).get("assessment") or {}
    after_assessment = jload(checked).get("assessment") or {}
    replay_meta = parse_kv(replay)
    ok8 = (not any((previous_err, previous_proof_err, declared_err, replay_err, checked_err, fresh_err, restored_err))
           and parse_kv(previous_proof).get("model_attestation") == "pass"
           and replay_meta.get("host_delivery_status") == "host_delivery_incomplete"
           and replay_meta.get("model_attestation") == "fail"
           and replay_meta.get("model_attestation_failure_reason") == "stale_pre_compaction_delivery"
           and not truthy(replay_meta.get("model_full_cognition_reliable"))
           and before_assessment.get("refresh_reasons") == after_assessment.get("refresh_reasons") == ["context_compaction"]
           and (before_assessment.get("cognition_receipt") or {}).get("refresh_generation")
           == (after_assessment.get("cognition_receipt") or {}).get("refresh_generation")
           and fresh_meta.get("delivery_mode") == "full" and fresh_meta.get("fallback_reason") == "delta_base_unknown"
           and bool(fresh_body) and fresh_proof.get("model_attestation") == "pass"
           and (jload(restored).get("cognition_state_v2") or {}).get("current_system_cognition_reliable") is True)
    record(g, "M8.compaction-rejects-previous-delivery-proof-and-anchor", "PASS" if ok8 else "FAIL",
           f"old_host={replay_meta.get('host_delivery_status')} old_proof={replay_meta.get('model_attestation_failure_reason')} "
           f"pending={after_assessment.get('refresh_reasons')} "
           f"fallback={fresh_meta.get('fallback_reason')} new_proof={fresh_proof.get('model_attestation')}")

    # M7: the opt-in checkpoint reuses verified proof in the same Host
    # session and withdraws the full-system claim when managed source drifts.
    s3 = Session(fx)
    full, delivery_err = text_of(s3.call("aoci_overview"))
    proof7, _ = attest_delivery(s3, fx, full)
    checkpoint_args = {"check_only": True, "cognition_state_version": "cognition-state/v2"}
    before, before_err = text_of(s3.call("aoci_overview", checkpoint_args))
    with open(os.path.join(fx, "pkg", "f001.go"), "a", encoding="utf-8") as fh:
        fh.write("\nfunc CheckpointDrift() int { return 42 }\n")
    after, after_err = text_of(s3.call("aoci_overview", checkpoint_args))
    s3.close()
    clean, dirty = jload(before), jload(after)
    clean_state = clean.get("cognition_state_v2") or {}
    dirty_state = dirty.get("cognition_state_v2") or {}
    clean_receipt = (clean.get("assessment") or {}).get("cognition_receipt") or {}
    dirty_receipt = (dirty.get("assessment") or {}).get("cognition_receipt") or {}
    ok7 = (not delivery_err and not before_err and not after_err and proof7.get("model_attestation") == "pass"
           and clean.get("host_delivery_status") == dirty.get("host_delivery_status") == "host_delivery_confirmed"
           and clean_state.get("current_system_cognition_reliable") is True
           and clean_receipt.get("model_full_cognition_reliable") is True
           and dirty_state.get("governance_aligned") is False
           and dirty_state.get("current_system_cognition_reliable") is False
           and dirty_receipt.get("model_full_cognition_reliable") is False
           and clean_receipt.get("refresh_generation") == dirty_receipt.get("refresh_generation"))
    record(g, "M7.checkpoint-v2-reflects-session-proof-and-source-drift", "PASS" if ok7 else "FAIL",
           f"proof={proof7.get('model_attestation')} clean={clean_state.get('current_system_cognition_reliable')} "
           f"dirty={dirty_state.get('current_system_cognition_reliable')} host={clean.get('host_delivery_status')}")

def group_n():
    """next_commands are complete, runnable commands that clear what they name;
    attested cognition under tree drift reads uncertain, never invalid."""
    g = "N"
    # -- N1: 最终 Apply 自带终态证明, 不再要求跑 verify/check/guide; 证明与三条命令的判定一致
    fx = make_fixture("nextcmd", 6)
    s = Session(fx)
    m, t, err = maintain(s)
    a, tw, err = submit_batch(s, m)
    s.close()
    proof = a.get("terminal_proof") or {}
    cmds = a.get("next_commands") or []
    shaped = (a.get("aligned") is True and not cmds
              and proof.get("version") == "terminal-proof/v1"
              and proof.get("aligned") is True and proof.get("check_passed") is True
              and proof.get("guide_complete") is True and proof.get("findings") == []
              and "terminal_proof" in (a.get("next_action") or "")
              and "Verify" not in (a.get("next_action") or "").split("terminal_proof")[0])
    record(g, "N1.final-apply-carries-terminal-proof", "PASS" if shaped else "FAIL",
           f"aligned={a.get('aligned')} proof={json.dumps(proof)[:120]} cmds={cmds}"[:200])
    # The proof must say what the three commands say.
    agree = shaped
    if shaped:
        rc_v, v, _, _ = cli(fx, "verify", expect_ok=False)
        rc_c, c, _, _ = cli(fx, "check", expect_ok=False)
        rc_g, gd, _, _ = cli(fx, "index", "agent", "guide", "--agent", "codex", expect_ok=False)
        agree = (rc_v == 0 and rc_c == 0 and rc_g == 0
                 and (c or {}).get("governance_aligned") is True
                 and (gd or {}).get("complete") is True
                 and (gd or {}).get("next_action") == proof.get("guide_next_action"))
        record(g, "N1b.terminal-proof-agrees-with-the-cli", "PASS" if agree else "FAIL",
               f"verify={rc_v} check={rc_c} guide={rc_g} guide_next={(gd or {}).get('next_action')} proof_next={proof.get('guide_next_action')}"[:200])
    else:
        record(g, "N1b.terminal-proof-agrees-with-the-cli", "FAIL", "no proof to compare")

    # -- N2: observed_pending 阻断携带 acknowledge 命令, 执行它即解除阻断
    d = os.path.join(WORK, "nextcmd-observe")
    shutil.rmtree(d, ignore_errors=True)
    os.makedirs(os.path.join(d, "pkg"))
    for i in range(1, 5):
        with open(os.path.join(d, "pkg", f"f{i:03}.go"), "w") as f:
            f.write(f"package pkg\n\nfunc F{i:03}() int {{ return {i} }}\n")
    with open(os.path.join(d, "pkg", "f001_test.go"), "w") as f:
        f.write("package pkg\n\nimport \"testing\"\n\nfunc TestF001(t *testing.T) { _ = F001() }\n")
    sh(d, "git", "init", "-q")
    sh(d, "git", "config", "user.email", "fixture@test.invalid")
    sh(d, "git", "config", "user.name", "fixture")
    sh(d, "git", "add", "-A")
    sh(d, "git", "commit", "-q", "-m", "fixture")
    rc, _, out, errs = cli(d, "init", "--locale", "en-US")
    rc, _, out, errs = cli(d, "scan")
    s = Session(d)
    m, t, err = maintain(s)
    a, tw, err = submit_batch(s, m)
    with open(os.path.join(d, "pkg", "f001_test.go"), "a") as f:
        f.write("\n// observed drift\n")
    with open(os.path.join(d, "pkg", "added.go"), "w") as f:
        f.write("package pkg\n\nfunc Added() int { return 5 }\n")
    m2, t2, err = maintain(s)
    # Under the auto posture the pending review rides beside the batch (2026-11-01):
    # the listing names the batch's own observe_review as its confirmation, and
    # the batch records the review before it writes the Entries.
    review = m2.get("observe_review") or {}
    confirm = review.get("confirm_request") or {}
    shaped = (m2.get("result") == "authoring_required"
              and m2.get("next_action") == "author_complete_current_machine_batch"
              and m2.get("authoring_batch", {}).get("next_action") == m2.get("next_action")
              and len(m2.get("candidates") or []) == 1
              and confirm.get("tool") == "aoci_update_entry"
              and len(review.get("review_digest") or "") == 64
              and any(review.get("review_digest") in i for i in (m2.get("instructions") or []))
              and 0 <= t2.find('"instructions"') < t2.find('"governance"'))
    record(g, "N2.observe-review-rides-beside-the-batch", "PASS" if shaped else "FAIL",
           f"result={m2.get('result')} next={m2.get('next_action')} confirm={confirm.get('tool')}"[:200])
    if shaped:
        a2, ta2, err2 = submit_batch(s, m2, extra={"observe_review": {"review_digest": review["review_digest"], "reviewed_by": "scenario"}})
        rec = a2.get("observe_review") or {}
        done = (a2.get("status") == "applied" and a2.get("aligned") is True
                and rec.get("status") == "acknowledged" and rec.get("acknowledged") == 1
                and (a2.get("terminal_proof") or {}).get("aligned") is True)
        record(g, "N2b.batch-records-the-review-and-writes", "PASS" if done else "FAIL", ta2[:160])
    s.close()
    if shaped:
        # After the batch the review is recorded and the Entries written: the
        # CLI readers agree, with nothing pending and the Guide complete.
        rc_status, status, _, _ = cli(d, "scope", "status", "--json")
        rc_guide, guide, _, _ = cli(d, "index", "agent", "guide", "--agent", "codex", "--json")
        rc_check, _, _, _ = cli(d, "check", "--json")
        agreed = (rc_status == 0 and status.get("observed_pending_review") == 0
                  and rc_guide == 0 and guide.get("complete") is True and guide.get("next_action") == "none"
                  and rc_check == 0)
        record(g, "N2c.readers-agree-after-the-batch", "PASS" if agreed else "FAIL",
               f"status_rc={rc_status} pending={status.get('observed_pending_review')} guide={guide.get('next_action')} check_rc={rc_check}")
    else:
        record(g, "N2c.readers-agree-after-the-batch", "FAIL", "batch shape missing")

    # -- N3: 已认证的认知在树漂移下保持 uncertain, 不再被降级为 invalid
    s = Session(fx)
    t, err = text_of(s.call("aoci_overview"))
    meta, body = overview_meta_and_full_body(t)
    guard = 0
    while meta.get("continuation_required") is True and guard < 8:
        guard += 1
        t, err = text_of(s.call("aoci_overview", {"cursor": meta.get("next_cursor")}))
        m2, b2 = overview_meta_and_full_body(t)
        meta = {**meta, **m2}
        body = (body or "") + (b2 or "")
    ordinals = meta.get("challenge_ordinals") or []
    if isinstance(ordinals, str):
        ordinals = [int(x) for x in ordinals.split(",") if x.strip()]
    entries = parse_body_entries(body, fx)
    answers = []
    for o in ordinals:
        path, tag, core_f = entries[o - 1]
        answers.append({"ordinal": o, "object_identity": path, "tag": tag, "core_f": core_f})
    att = {"version": "model-cognition-attestation/v1",
           "index_sha256": meta.get("challenge_index_sha256"),
           "entry_sequence_sha256": meta.get("challenge_entry_sequence_sha256"),
           "entry_count": meta.get("challenge_entry_count"),
           "challenge_digest": meta.get("challenge_digest"),
           "reported_entry_count": meta.get("entry_count"),
           "reported_estimated_tokens": meta.get("estimated_tokens"),
           "coverage_percent": 100, "system_mastery_percent": 80, "confidence_percent": 90,
           "truncation_detected": False, "unseen_sections": [], "uncertainty_reasons": [],
           "challenge_answers": answers}
    confirm = {"version": "overview-delivery-receipt/v1",
               "body_sha256": meta.get("body_sha256"),
               "body_bytes": meta.get("body_utf8_bytes"),
               "end_marker_observed": True}
    t, err = text_of(s.call("aoci_overview", {
        "host_delivery_confirmation": confirm, "model_cognition_attestation": att}))
    attested = "model_attestation: pass" in t and "cognition_state: valid" in t
    record(g, "N3.harness-attestation-passes", "PASS" if attested else "FAIL", t[:200])
    # 一个漂移文件低于语义阈值(30), 不构成 refresh 待决 —— 要让刷新真正挂起,
    # 宿主声明 phase_transition 且树不稳定, 状态机走到 deferred_until_stable。
    # 修复前这里回 invalid: 身份匹配+认证通过的回执被"未settled"降级成"无认知"。
    with open(os.path.join(fx, "pkg", "f001.go"), "a") as f:
        f.write("\n// semantic drift after attestation\n")
    t, err = text_of(s.call("aoci_overview", {"check_only": True,
        "refresh_reasons": ["phase_transition"], "refresh_event_id": "n3-drift-1"}))
    s.close()
    res = jload(t)
    assessment = res.get("assessment") or {}
    receipt = res.get("cognition_receipt") or assessment.get("cognition_receipt") or {}
    if not receipt:
        receipt = (res.get("assessment") or {}).get("receipt") or {}
    drifted = assessment.get("refresh_status") == "refresh_deferred_until_stable"
    state = assessment.get("state") or receipt.get("cognition_state")
    ok = attested and drifted and state == "uncertain"
    record(g, "N3b.drift-keeps-attested-cognition-uncertain-not-invalid",
           "PASS" if ok else "FAIL",
           "attested receipt reads uncertain under deferred refresh" if ok else
           f"attested={attested} refresh_status={assessment.get('refresh_status')} state={state}")

    # -- N4: 递出的命令自带 --repo, 从任何工作目录都能跑. 宿主会话常从仓库上一层
    # 或旁边启动(多仓库会话就是这样配置的), 此前的命令假设 shell 站在仓库根里,
    # 从别处照跑要么治理了错误的树, 要么报没有仓库.
    d = os.path.join(WORK, "nextcmd-outside")
    shutil.rmtree(d, ignore_errors=True)
    os.makedirs(os.path.join(d, "pkg"))
    with open(os.path.join(d, "pkg", "f001.go"), "w") as f:
        f.write("package pkg\n\nfunc F001() int { return 1 }\n")
    sh(d, "git", "init", "-q")
    sh(d, "git", "config", "user.email", "fixture@test.invalid")
    sh(d, "git", "config", "user.name", "fixture")
    sh(d, "git", "add", "-A")
    sh(d, "git", "commit", "-q", "-m", "fixture")
    cli(d, "init", "--locale", "en-US")
    s = Session(d)
    m, t, err = maintain(s)
    s.close()
    cmds = m.get("next_commands") or []
    mcp_root = '"' + d + '"' if os.name == "nt" else "'" + d.replace("'", "'\"'\"'") + "'"
    carries = (m.get("status") == "stopped" and len(cmds) >= 1 and cmds[0].endswith(" scan")
               and all(f" --repo {mcp_root} " in c for c in cmds))
    record(g, "N4.blocked-maintain-names-its-repository", "PASS" if carries else "FAIL",
           f"status={m.get('status')} cmds={cmds}"[:200])
    outside = os.path.join(WORK, "elsewhere")
    os.makedirs(outside, exist_ok=True)
    if carries:
        proc = subprocess.run(cmds[0], shell=True, cwd=outside, capture_output=True, text=True,
                              encoding="utf-8", errors="replace", timeout=120)
        ran = proc.returncode == 0 and os.path.exists(os.path.join(d, ".aoci", "baseline.json"))
        record(g, "N4b.returned-command-runs-from-another-directory", "PASS" if ran else "FAIL",
               f"rc={proc.returncode} {(proc.stdout + proc.stderr)[:160]}"[:200])
    else:
        record(g, "N4b.returned-command-runs-from-another-directory", "FAIL", "no command to run")
    rc_g, guide, _, _ = cli(d, "index", "agent", "guide", "--agent", "codex")
    gcmd = (guide.get("commands") or {}).get("guide") or ""
    guide_root = '"' + d.replace("\\", "/") + '"' if os.name == "nt" else mcp_root
    if rc_g == 0 and f" --repo {guide_root} " in gcmd:
        if os.name == "nt":
            proc = subprocess.run(["powershell", "-NoProfile", "-Command", gcmd], cwd=outside, capture_output=True,
                                  text=True, encoding="utf-8", errors="replace", timeout=120)
        else:
            proc = subprocess.run(gcmd, shell=True, cwd=outside, capture_output=True, text=True,
                                  encoding="utf-8", errors="replace", timeout=120)
        again = {}
        try: again = json.loads(proc.stdout)
        except Exception: pass
        ok = proc.returncode == 0 and again.get("stage") == guide.get("stage") and again.get("stage")
        record(g, "N4c.guide-command-runs-from-another-directory", "PASS" if ok else "FAIL",
               f"rc={proc.returncode} stage={again.get('stage')} guide={guide.get('stage')}"[:200])
    else:
        record(g, "N4c.guide-command-runs-from-another-directory", "FAIL", f"rc={rc_g} guide={gcmd}"[:200])

    # N5: two branches each maintained the index, and the merge conflicts in
    # the Baseline and the Code Volume. Taking one side's Baseline alone leaves
    # the Volume unlike its record. The blocked Maintain names that stop and
    # returns the one command that restores the formal assets together from the
    # commit the Host names; after it, Maintain reissues what the other side
    # changed and the repository aligns.
    fx = make_fixture("fx-merge", 4)
    sm = Session(fx)
    for _ in range(4):
        m, _, _ = maintain(sm)
        if not (m.get("candidates") or []): break
        submit_batch(sm, m)
    sm.close()
    sh(fx, "git", "add", "-A"); sh(fx, "git", "commit", "-q", "-m", "index")
    trunk = sh(fx, "git", "rev-parse", "--abbrev-ref", "HEAD").strip()
    sh(fx, "git", "checkout", "-q", "-b", "side-a")
    land_write(fx, "f001.go", "Provides side A unit 1")
    sh(fx, "git", "add", "-A"); sh(fx, "git", "commit", "-q", "-m", "side a")
    sh(fx, "git", "checkout", "-q", trunk); sh(fx, "git", "checkout", "-q", "-b", "side-b")
    land_write(fx, "f002.go", "Provides side B unit 2")
    sb = Session(fx); add_source_and_align(sb, fx, "f010.go"); sb.close()
    sh(fx, "git", "add", "-A"); sh(fx, "git", "commit", "-q", "-m", "side b")
    sh(fx, "git", "checkout", "-q", "side-a")
    # A batch issued before the merge is submitted after it, further down.
    with open(os.path.join(fx, "pkg", "f003.go"), "a") as f:
        f.write("\n// changed before the merge\n")
    sm = Session(fx)
    issued, _, _ = maintain(sm)
    sm.close()
    sh(fx, "git", "add", "-A"); sh(fx, "git", "commit", "-q", "-m", "side a source")
    merged = subprocess.run(["git", "merge", "side-b"], cwd=fx, capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=120)
    # Straight after the merge both files hold conflict markers: Maintain
    # already returns the restore command, and verify names the action,
    # before anything was resolved by hand.
    sm = Session(fx)
    raw, raw_err = text_of(sm.call("aoci_maintain"))
    sm.close()
    _, _, v_out, v_err = cli(fx, "verify")
    early = ("restore_formal_assets_from_one_commit: git -C " in raw and " checkout {commit} -- " in raw
             and "restore_formal_assets_from_one_commit" in v_out + v_err)
    sh(fx, "git", "checkout", "--theirs", "--", ".aoci/baseline.json")
    sm = Session(fx)
    m, t, _ = maintain(sm)
    cmds = m.get("next_commands") or []
    restore = next((c for c in cmds if c.startswith("git -C ") and " checkout {commit} -- " in c), "")
    named = (early and merged.returncode != 0 and m.get("status") == "stopped" and not (m.get("candidates") or [])
             and m.get("next_action") == "restore_formal_assets_from_one_commit"
             and all(asset in restore for asset in ("aoci.txt", "aoci.meta.txt", "aoci.code.txt", ".aoci/baseline.json"))
             and "aoci.database.txt" not in restore)
    # The Guide names the same stop, with the command bound to this root, and
    # a pending Scope Change does not hide it: activation would refuse over
    # the drifted bytes, so the restore still comes first.
    _, guide, _, _ = cli(fx, "index", "agent", "guide", "--agent", "codex")
    stop = guide.get("stop") or {}
    named = named and stop.get("rule_code") == "code_volume_unbaselined" and (stop.get("safe_next_action") or "").startswith(restore)
    cli(fx, "config", "set", "sensitive_name_rules", "v1")
    mp, _, _ = maintain(sm)
    codes = [f.get("code") for f in ((mp.get("governance") or {}).get("findings") or [])]
    named = (named and "scope_change_required" in codes and mp.get("next_action") == "restore_formal_assets_from_one_commit"
             and (mp.get("next_commands") or [""])[0] == restore)
    cli(fx, "config", "set", "sensitive_name_rules", "v2")
    stale, ts, _ = submit_batch(sm, issued)
    named = (named and stale.get("status") == "stopped" and stale.get("formal_writes_started") is False
             and stale.get("next_action") == "restore_formal_assets_from_one_commit"
             and (stale.get("next_commands") or [""])[0] == restore)
    record(g, "N5.merge-stop-names-the-restore", "PASS" if named else "FAIL",
           f"early={early} merge_rc={merged.returncode} next={m.get('next_action')} stop={stop.get('rule_code')} scope={mp.get('next_action')} {codes} cmds={cmds}"[:300])
    if named:
        proc = subprocess.run(restore.replace("{commit}", "MERGE_HEAD"), shell=True, cwd=os.path.join(WORK, "elsewhere"),
                              capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=120)
        m2, _, _ = maintain(sm)
        reissued = sorted(c["path"] for c in (m2.get("candidates") or []))
        a, tw, _ = submit_batch(sm, m2)
        al, _ = fixture_aligned(fx)
        ok = proc.returncode == 0 and reissued == ["pkg/f001.go", "pkg/f003.go"] and a.get("aligned") is True and al
        record(g, "N5b.restored-set-reissues-the-other-side", "PASS" if ok else "FAIL",
               f"rc={proc.returncode} reissued={reissued} aligned={a.get('aligned')} {proc.stderr[:100]}"[:240])
    else:
        record(g, "N5b.restored-set-reissues-the-other-side", "FAIL", "no restore command to run")
    sm.close()

    # N6: the Root overview. The Apply that aligns a fresh index invites it;
    # the model's two lines are written with the Baseline record of the Root,
    # the repository stays aligned for the CLI too, the next Overview opens
    # with them, and the invitation is gone.
    fx = make_fixture("fx-root", 3)
    sr = Session(fx)
    applied = {}
    for _ in range(4):
        m, _, _ = maintain(sr)
        if not (m.get("candidates") or []): break
        applied, _, _ = submit_batch(sr, m)
    invite = applied.get("root_overview") or {}
    t, err = text_of(sr.call("aoci_update_entry", {"root_overview": {
        "project": "A fixture of independent constant providers",
        "global_invariants": "Every unit returns its own number and imports nothing",
        "root_sha256": invite.get("root_sha256", "")}}))
    w = jload(t)
    al, _ = fixture_aligned(fx)
    ov, _ = text_of(sr.call("aoci_overview", {}))
    m2, _, _ = maintain(sr)
    with open(os.path.join(fx, "aoci.txt"), encoding="utf-8") as f:
        root_text = f.read()
    ok = (applied.get("aligned") is True and invite.get("global_invariants") == "-" and not err
          and w.get("status") == "applied" and w.get("aligned") is True and (w.get("terminal_proof") or {}).get("aligned") is True
          and (w.get("root_overview_result") or {}).get("baseline_bound") is True and al
          and "#Global-Invariants: Every unit returns its own number and imports nothing\n" in root_text
          and "#Global-Invariants: Every unit returns its own number" in ov
          and m2.get("aligned") is True and "root_overview" not in m2
          and not os.path.exists(os.path.join(fx, ".aoci", "transactions", "root-overview.json")))
    record(g, "N6.root-overview-invited-and-written", "PASS" if ok else "FAIL",
           f"invite={bool(invite)} status={w.get('status')} aligned={w.get('aligned')} cli={al} next={m2.get('status')} {t[:120]}"[:300])
    sr.close()

def group_t():
    """A TTY confirmation must be readable before the operator has to answer it.

    The prompt carries the exact phrase they are required to type, and the
    library entry point buffers both cobra writers until Execute returns. That
    held the prompt until after the command had already failed, so operators
    typed blind or gave up. Unit tests inject the prompt writer, which proves the
    prompt reaches *a* writer; only a real process on a real terminal proves it
    reaches the operator before the read blocks, which is why this lives here.
    """
    g = "T"
    if not hasattr(os, "openpty"):
        record(g, "T1.confirmation-prompt-precedes-the-read", "CHAR", "no pty on this platform")
        return
    import pty

    d = os.path.join(WORK, "fx-tty")
    shutil.rmtree(d, ignore_errors=True)
    os.makedirs(os.path.join(d, "pkg"))
    with open(os.path.join(d, "pkg", "a.go"), "w") as f:
        f.write("package pkg\n\nfunc A() int { return 1 }\n")
    sh(d, "git", "init", "-q")
    sh(d, "git", "config", "user.email", "fixture@test.invalid")
    sh(d, "git", "config", "user.name", "fixture")
    sh(d, "git", "add", "-A")
    sh(d, "git", "commit", "-q", "-m", "fixture")
    for args in (("init", "--locale", "en-US"), ("scan",),
                 ("config", "set", "automation_mode", "review")):
        rc, _, out, errs = cli(d, *args)
        if rc != 0:
            record(g, "T1.confirmation-prompt-precedes-the-read", "FAIL",
                   f"fixture setup failed at {args[0]}: {(out + errs)[:150]}")
            return

    # Under review every plan demands a human, so the smallest candidate set
    # produces a preview that reaches the prompt.
    candidate_path = os.path.join(d, "candidates.json")
    with open(candidate_path, "w", encoding="utf-8") as fh:
        json.dump({"version": "managed-scope-candidate-set/v1", "entries": [], "dispositions": []}, fh)
    rc, preview, out, errs = cli(d, "scope", "preview", "--candidate-file", candidate_path)
    plan = (preview or {}).get("plan") or {}
    # The prompt names the plan and asks for yes; both must be on screen before
    # anything is read.
    phrase = plan.get("plan_id") or ""
    if rc != 0 or not plan.get("interaction_required") or not phrase:
        record(g, "T1.confirmation-prompt-precedes-the-read", "FAIL",
               f"fixture did not produce a preview demanding a human: rc={rc} {(out + errs)[:130]}")
        return
    preview_path = os.path.join(d, "preview.json")
    with open(preview_path, "w", encoding="utf-8") as fh:
        json.dump(preview, fh)

    master, slave = pty.openpty()
    process = subprocess.Popen(
        [BIN, "scope", "approve", "--preview-file", preview_path, "--actor", "scenario"],
        cwd=d, stdin=slave, stdout=slave, stderr=slave, close_fds=True)
    os.close(slave)
    # Read for a bounded window WITHOUT writing anything. Whatever arrives here is
    # exactly what a human would have on screen when deciding what to type.
    deadline, before = time.time() + 5.0, b""
    while time.time() < deadline:
        readable, _, _ = select.select([master], [], [], 0.2)
        if not readable:
            continue
        try:
            chunk = os.read(master, 65536)
        except OSError:
            break
        if not chunk:
            break
        before += chunk
        if phrase.encode() in before and b"yes" in before:
            break
    screen = before.decode("utf-8", errors="replace")
    visible = phrase in screen and "yes" in screen
    try:
        os.write(master, b"WRONG PHRASE\n")
    except OSError:
        pass
    try:
        process.wait(timeout=15)
    except Exception:
        process.kill()
    try:
        os.close(master)
    except OSError:
        pass
    record(g, "T1.confirmation-prompt-precedes-the-read", "PASS" if visible else "FAIL",
           f"bytes_before_input={len(before)} phrase_visible={visible}")


# ---------------------------------------------------------------- documentation binding
def group_p_unspellable_directory():
    """A directory the index cannot record is stopped before anyone authors it.

    A directory whose name ends with a space has no section header that reads back
    to the same path, and no edit to an Entry can change that. The update path used
    to answer repair_required with a retry scope, and Maintain kept issuing the same
    batch, so a host that follows next_action re-authored it forever. Maintain now
    withholds the batch and answers stopped with stop facts that quote the directory
    and give the operator's way out; a caller that submits the path anyway gets the
    same answer; and renaming the directory, the first way out named, clears it.
    """
    g = "P"
    name = "P2.unspellable-directory-is-withheld-before-authoring"
    d = os.path.join(WORK, "fx-unspellable")
    shutil.rmtree(d, ignore_errors=True)
    try:
        os.makedirs(os.path.join(d, "trail "))
        os.makedirs(os.path.join(d, "good"))
        held = os.path.isdir(os.path.join(d, "trail ")) and "trail " in os.listdir(d)
    except OSError:
        held = False
    if not held:
        record(g, name, "CHAR", "this filesystem cannot hold a directory whose name ends with a space")
        return
    for rel in ("trail /x001.go", "good/y002.go"):
        with open(os.path.join(d, *rel.split("/")), "w") as fh:
            fh.write("package fixture\n\nfunc F() int { return 1 }\n")
    sh(d, "git", "init", "-q")
    sh(d, "git", "config", "user.email", "fixture@test.invalid")
    sh(d, "git", "config", "user.name", "fixture")
    sh(d, "git", "add", "-A")
    sh(d, "git", "commit", "-q", "-m", "fixture")
    rc, _, out, errs = cli(d, "init", "--locale", "en-US")
    if rc == 0:
        rc, _, out, errs = cli(d, "scan")
    if rc != 0:
        record(g, name, "FAIL", f"init/scan failed: {(out + errs)[:160]}")
        return
    with open(os.path.join(d, "aoci.code.txt"), "rb") as fh:
        before = fh.read()
    s = Session(d)
    try:
        def withheld(m):
            stop = m.get("stop") or {}
            return (m.get("status") == "stopped" and m.get("next_action") == "resolve_unspellable_directory"
                    and not m.get("candidates") and not m.get("code_plan")
                    and stop.get("rule_code") == "code_directory_unspellable" and '"trail "' in (stop.get("actual") or "")
                    and "aoci_maintain" in (stop.get("safe_next_action") or ""))
        m1, t1, _ = maintain(s)
        m2, _, _ = maintain(s)  # a host that simply asks again gets the same stop, not a batch
        with open(os.path.join(d, "trail ", "x001.go"), "rb") as fh:
            sha = hashlib.sha256(fh.read()).hexdigest()
        direct, _ = text_of(s.call("aoci_update_entry", {"entries": [
            {"path": "trail /x001.go", "source_sha256": sha, "new_entry": entry_line("trail /x001.go")}]}))
        refused = jload(direct)
        with open(os.path.join(d, "aoci.code.txt"), "rb") as fh:
            untouched = fh.read() == before
        os.rename(os.path.join(d, "trail "), os.path.join(d, "trail"))
        aligned, last = False, ""
        for _ in range(4):
            m, t, _ = maintain(s)
            if m.get("aligned"):
                aligned = True
                break
            if m.get("status") != "repair_required":
                last = t[:200]
                break
            res, t2, _ = submit_batch(s, m)
            last = t2[:200]
            if res.get("status") != "applied":
                break
    finally:
        s.close()
    stopped = (refused.get("status") == "stopped" and refused.get("retry_scope") == [] and refused.get("applied") == 0
               and (refused.get("stop") or {}).get("rule_code") == "code_directory_unspellable")
    ok = withheld(m1) and withheld(m2) and stopped and untouched and aligned
    record(g, name, "PASS" if ok else "FAIL",
           f"maintain_withheld={withheld(m1)} again={withheld(m2)} direct_update_stopped={stopped} "
           f"volume_untouched={untouched} aligned_after_rename={aligned}" + ("" if ok else f" | {t1[:160]} | {last}"))


def verify_published_scenario_count(total):
    """Return a list of drift descriptions; empty means every document agrees."""
    patterns = {
        "README.md": r"\*\*Fault-injection scenarios\*\* — (\d+) scenarios",
        "README.zh-CN.md": r"\*\*故障注入场景\*\* —— (\d+) 个场景",
        os.path.join("scripts", "blackbox", "README.md"): r"Fault-injection scenarios \((\d+) scenarios",
    }
    drift = []
    for rel, pattern in patterns.items():
        try:
            # The counts describe this suite, so they are read from the
            # checkout holding it, never from an AOCI_REPO target (G7-09).
            with open(os.path.join(_REPO_DEFAULT, rel), encoding="utf-8") as fh:
                match = re.search(pattern, fh.read())
        except OSError as err:
            drift.append(f"{rel}: unreadable ({err})")
            continue
        if match is None:
            drift.append(f"{rel}: no documented scenario count found")
        elif int(match.group(1)) != total:
            drift.append(f"{rel}: documents {match.group(1)}, this run has {total}")
    return drift




# ---------------------------------------------------------------- group O
def group_o_optimization():
    """A completed cognition-optimization checkpoint must not close the direct update path.

    Optimization clears the checkpoint's current batch id when it completes and
    leaves the file in place for good. Until #57 the update classifier matched
    a batch-less item against that empty id, so every later direct update
    (path + source_sha256, the documented compatibility path; the same for an
    existing Database object) was refused as cognition_optimization_batch_mixed
    with zero writes. Maintain-issued batches carry ids and never noticed, which
    is why the suites never noticed either. This walks the exact sequence on
    the binary under test: direct update works, optimization completes, the
    same direct update still works.
    """
    g = "O"
    name = "O1.direct-update-after-completed-optimization-still-applies"
    d = make_fixture("fx-optimization", 3)
    s = Session(d)
    try:
        m, t, err = maintain(s)
        rounds = 0
        while m.get("status") == "repair_required" and rounds < 5:
            res, t2, err2 = submit_batch(s, m)
            if res.get("status") != "applied":
                record(g, name, "FAIL", f"authoring failed: {t2[:160]}")
                return
            if res.get("aligned"):
                break
            m, t, err = maintain(s)
            rounds += 1
        target = "pkg/f001.go"
        with open(os.path.join(d, target), "rb") as fh:
            source_sha = hashlib.sha256(fh.read()).hexdigest()

        def direct(text):
            body, err3 = text_of(s.call("aoci_update_entry", {"entries": [
                {"path": target, "source_sha256": source_sha, "new_entry": text}]}))
            return jload(body) or {}, body

        before, tb = direct(entry_line(target).replace("unit 1", "unit one"))
        if before.get("status") != "applied":
            record(g, name, "FAIL", f"direct update must work before optimization: {tb[:160]}")
            return
        opt_text, _ = text_of(s.call("aoci_maintain", {"intent": "cognition_optimization"}))
        opt = jload(opt_text) or {}
        cands = opt.get("candidates") or []
        plan = opt.get("code_plan") or {}
        if not cands or not plan.get("batch_id"):
            record(g, name, "FAIL", f"optimization planned nothing: {opt_text[:160]}")
            return
        done_text, _ = text_of(s.call("aoci_update_entry", {"code_batch_id": plan["batch_id"], "entries": [
            {"path": c["path"], "source_sha256": c["source_sha256"], "candidate_id": c["candidate_id"],
             "new_entry": c.get("existing_entry")} for c in cands]}, timeout=300))
        done = jload(done_text) or {}
        state = (done.get("optimization") or {}).get("state")
        checkpoint = {}
        try:
            with open(os.path.join(d, ".aoci", "drafts", "code-cognition", "optimization-active.json"), encoding="utf-8") as fh:
                checkpoint = json.load(fh)
        except Exception:  # noqa: BLE001 - reported through the verdict below
            pass
        if state != "complete" or not checkpoint.get("completed") or checkpoint.get("current_batch_id"):
            record(g, name, "FAIL", f"optimization did not complete: state={state} "
                   f"checkpoint={ {k: checkpoint.get(k) for k in ('completed', 'current_batch_id')} } | {done_text[:120]}")
            return
        with open(os.path.join(d, "aoci.code.txt"), "rb") as fh:
            volume_before = fh.read()
        after, ta = direct(entry_line(target).replace("unit 1", "unit one, revised"))
        with open(os.path.join(d, "aoci.code.txt"), "rb") as fh:
            volume_after = fh.read()
        ok = (after.get("status") == "applied" and after.get("applied") == 1
              and volume_after != volume_before and "batch_mixed" not in ta)
        record(g, name, "PASS" if ok else "FAIL",
               f"status={after.get('status')} applied={after.get('applied')} volume_changed={volume_after != volume_before}"
               + ("" if ok else f" | {ta[:150]}"))
    finally:
        s.close()



def group_o_s_absent_priority():
    """A high-importance Entry with S:- is reviewed first, with its reason named.

    A RuoYi build under Codex left S:- on two thirds of its C7-C9 Entries and
    nothing surfaced them: the selector ordered by budget pressure and C only,
    so an empty S at C8 sat behind every filled C9 Entry. Budget pressure still
    comes first, then C>=7 Entries without S, then everything else by C; the
    candidate names the reason and the instructions say that returning the
    Entry unchanged is a valid outcome. Since rc20 an Entry whose E scale
    letter its line count contradicts (#103) ranks right after those, still
    ahead of C order, with reason e_scale_mismatch. This authors a 3-file
    fixture, rewrites one Entry to C8 with S:-, one to C9 with S filled, and
    one to M at three lines through the direct path, then checks the
    optimization batch order, reasons, instruction, and that the unchanged
    batch still completes.
    """
    g = "O"
    name = "O2.high-importance-entry-without-s-is-reviewed-first"
    d = make_fixture("fx-optimization-s", 3)
    s = Session(d)
    try:
        m, t, err = maintain(s)
        rounds = 0
        while m.get("status") == "repair_required" and rounds < 5:
            res, t2, err2 = submit_batch(s, m)
            if res.get("status") != "applied":
                record(g, name, "FAIL", f"authoring failed: {t2[:160]}")
                return
            if res.get("aligned"):
                break
            m, t, err = maintain(s)
            rounds += 1

        def sha(rel):
            with open(os.path.join(d, rel), "rb") as fh:
                return hashlib.sha256(fh.read()).hexdigest()

        def direct(rel, text):
            body, _ = text_of(s.call("aoci_update_entry", {"entries": [
                {"path": rel, "source_sha256": sha(rel), "new_entry": text}]}))
            return jload(body) or {}, body

        absent, ta = direct("pkg/f001.go", "f001.go[CG8T]: F:Provides fixture constant unit 1 | R:- | A:- | S:-")
        filled, tf = direct("pkg/f002.go", "f002.go[CG9T]: F:Provides fixture constant unit 2 | R:- | A:- | S:Callers must not cache the value across restarts")
        wrong, tw = direct("pkg/f003.go", "f003.go[CG5M]: F:Provides fixture constant unit 3 | R:- | A:- | S:-")
        if absent.get("status") != "applied" or filled.get("status") != "applied" or wrong.get("status") != "applied":
            record(g, name, "FAIL", f"direct rewrites failed: {ta[:120]} | {tf[:120]} | {tw[:120]}")
            return
        opt_text, _ = text_of(s.call("aoci_maintain", {"intent": "cognition_optimization"}))
        opt = jload(opt_text) or {}
        cands = opt.get("candidates") or []
        plan = opt.get("code_plan") or {}
        order = [c.get("path") for c in cands]
        reasons = {c.get("path"): c.get("selection_reason") for c in cands}
        instructed = "s_absent_high_importance" in " ".join(opt.get("instructions") or [])
        # The fixture also carries the init-generated AGENTS.md and .gitattributes
        # Entries at C5, so only the structure of the order is pinned: the C8
        # Entry without S first; then exactly the Entries whose E letter the
        # line count contradicts (f003 tagged M at three lines, and the template
        # tags the init-generated AGENTS.md T); then the filled C9 one; then
        # everything else by C and size.
        others_flagged = [pth for pth, why in reasons.items() if pth != "pkg/f001.go" and why == "s_absent_high_importance"]
        scale_flagged = sorted(pth for pth, why in reasons.items() if why == "e_scale_mismatch")
        f002_at = order.index("pkg/f002.go") if "pkg/f002.go" in order else -1
        between = sorted(order[1:f002_at]) if f002_at > 0 else None
        if (order[:1] != ["pkg/f001.go"] or reasons.get("pkg/f001.go") != "s_absent_high_importance"
                or "pkg/f003.go" not in scale_flagged or between != scale_flagged
                or others_flagged or not instructed or not plan.get("batch_id")):
            record(g, name, "FAIL", f"order={order} reasons={reasons} instructed={instructed} | {opt_text[:160]}")
            return
        done_text, _ = text_of(s.call("aoci_update_entry", {"code_batch_id": plan["batch_id"], "entries": [
            {"path": c["path"], "source_sha256": c["source_sha256"], "candidate_id": c["candidate_id"],
             "new_entry": c.get("existing_entry")} for c in cands]}, timeout=300))
        done = jload(done_text) or {}
        state = (done.get("optimization") or {}).get("state")
        ok = state == "complete"
        record(g, name, "PASS" if ok else "FAIL",
               f"order={order} reason(f001)={reasons.get('pkg/f001.go')} instructed={instructed} "
               f"unchanged_batch_status={done.get('status')} state={state}" + ("" if ok else f" | {done_text[:150]}"))
    finally:
        s.close()



# ---------------------------------------------------------------- group G
def group_g_container():
    """A non-Git container root reads each child Git repository through its own
    Git (#54): the child's .gitignore holds, its tracked files are known, and
    the container stays a non-Git root with the child count in its summary."""
    g = "G"
    d = os.path.join(WORK, "fx-container")
    shutil.rmtree(d, ignore_errors=True)
    for svc, files in (("svc-a", {"main.go": "package main\n", "local-notes.txt": "ignored by the child\n", ".gitignore": "local-notes.txt\n"}),
                       ("svc-b", {"pkg/b.go": "package pkg\n"})):
        for rel, body in files.items():
            path = os.path.join(d, svc, rel)
            os.makedirs(os.path.dirname(path), exist_ok=True)
            with open(path, "w") as f:
                f.write(body)
        sh(os.path.join(d, svc), "git", "init", "-q")
        sh(os.path.join(d, svc), "git", "config", "user.email", "fixture@test.invalid")
        sh(os.path.join(d, svc), "git", "config", "user.name", "fixture")
        sh(os.path.join(d, svc), "git", "add", "-A")
        sh(os.path.join(d, svc), "git", "commit", "-q", "-m", "fixture")
    os.makedirs(os.path.join(d, "tools"), exist_ok=True)
    with open(os.path.join(d, "tools", "shared.sh"), "w") as f:
        f.write("#!/bin/sh\n")
    rc_init, _, out_init, err_init = cli(d, "init", "--locale", "en-US", "--agent=", "--hooks=false", expect_ok=False)
    rc_scan, scan, out_scan, err_scan = cli(d, "scan", expect_ok=False)
    rc_status, status, _, _ = cli(d, "scope", "status", expect_ok=False)
    rc_ignored, ignored, _, _ = cli(d, "scope", "explain", "svc-a/local-notes.txt", expect_ok=False)
    rc_tracked, tracked, _, _ = cli(d, "scope", "explain", "svc-a/main.go", expect_ok=False)
    rc_tool, tool, _, _ = cli(d, "scope", "explain", "tools/shared.sh", expect_ok=False)
    summary = json.dumps(status).replace(" ", "").replace("\n", "")
    ok = (rc_init == 0 and rc_scan == 0 and rc_status == 0
          and '"git_repository":false' in summary and '"child_repositories":2' in summary)
    ok = ok and rc_ignored == 0 and ignored.get("role") == "exclude" and ignored.get("git_status") == "ignored"
    ok = ok and rc_tracked == 0 and tracked.get("role") == "index" and tracked.get("git_status") == "tracked"
    ok = ok and rc_tool == 0 and tool.get("role") == "index"
    record(g, "G1.container-reads-child-repositories-through-git", "PASS" if ok else "FAIL",
           f"init={rc_init} scan={rc_scan} ignored={ignored.get('role')}/{ignored.get('git_status')} tracked={tracked.get('role')}/{tracked.get('git_status')} tool={tool.get('role')} child={'child_repositories' in summary}"[:200])

    group_g_batch_exclusions()
    group_g_submodule_lost_dotgit()


def group_g_submodule_lost_dotgit():
    """Under recurse_submodules, removing a submodule's .git while leaving its
    source files on disk drops those files from the Index role; an already-issued
    Code batch must fail closed with zero writes and direct the caller to re-run
    aoci_maintain, which then aligns without the unavailable submodule."""
    g, name = "G", "G3.submodule-losing-dotgit-rejects-issued-batch"
    d = os.path.join(WORK, "fx-submodule-dotgit")
    origin = os.path.join(WORK, "fx-submodule-origin")
    shutil.rmtree(d, ignore_errors=True)
    shutil.rmtree(origin, ignore_errors=True)
    os.makedirs(origin, exist_ok=True)
    with open(os.path.join(origin, "source.go"), "w", encoding="utf-8") as fh:
        fh.write("package sub\nfunc Value() int { return 1 }\n")
    sh(origin, "git", "init", "-q")
    sh(origin, "git", "config", "user.email", "fixture@test.invalid")
    sh(origin, "git", "config", "user.name", "fixture")
    sh(origin, "git", "add", "-A")
    sh(origin, "git", "commit", "-q", "-m", "init submodule")

    os.makedirs(os.path.join(d, "pkg"), exist_ok=True)
    with open(os.path.join(d, "pkg", "app.go"), "w", encoding="utf-8") as fh:
        fh.write("package pkg\nfunc App() int { return 1 }\n")
    sh(d, "git", "init", "-q")
    sh(d, "git", "config", "user.email", "fixture@test.invalid")
    sh(d, "git", "config", "user.name", "fixture")
    sh(d, "git", "add", "-A")
    sh(d, "git", "commit", "-q", "-m", "init superproject")
    sh(d, "git", "-c", "protocol.file.allow=always", "submodule", "add", "-q", origin, "sub")
    sh(d, "git", "commit", "-q", "-m", "add submodule")

    rc_i, _, out_i, err_i = cli(d, "init", "--locale", "en-US", "--agent=", "--hooks=false")
    rc_c, _, out_c, err_c = cli(d, "config", "set", "recurse_submodules", "true")
    rc_s, _, out_s, err_s = cli(d, "scan")
    if rc_i != 0 or rc_c != 0 or rc_s != 0:
        record(g, name, "FAIL", f"setup rc=({rc_i},{rc_c},{rc_s}) {(out_i+err_i+out_c+err_c+out_s+err_s)[:180]}")
        return

    s = Session(d)
    try:
        m1, t1, err1 = maintain(s)
        cands1 = {c["path"] for c in (m1.get("candidates") or [])}
        code_path = os.path.join(d, "aoci.code.txt")
        bl_path = os.path.join(d, ".aoci", "baseline.json")
        code_before = open(code_path, "rb").read()
        bl_before = open(bl_path, "rb").read()

        # Remove sub/.git while retaining sub/source.go with identical bytes.
        os.remove(os.path.join(d, "sub", ".git"))
        source_kept = os.path.isfile(os.path.join(d, "sub", "source.go"))

        rej, rej_t, rej_err = submit_batch(s, m1)
        code_unchanged = open(code_path, "rb").read() == code_before
        bl_unchanged = open(bl_path, "rb").read() == bl_before

        # Follow guidance: re-run maintain and apply fresh batch without sub/source.go.
        m2, t2, err2 = maintain(s)
        cands2 = {c["path"] for c in (m2.get("candidates") or [])}
        ok_apply, ok_t, ok_err = submit_batch(s, m2)
        al, _ = fixture_aligned(d)
    finally:
        s.close()

    checks = {
        "issued_included_sub": not err1 and "sub/source.go" in cands1,
        "source_kept_on_disk": source_kept,
        "rejected_zero_write": rej.get("status") == "stopped" and rej.get("formal_writes_started") is False and rej.get("applied") == 0,
        "code_and_baseline_unchanged": code_unchanged and bl_unchanged,
        "guides_re_maintain": "aoci_maintain" in (rej.get("next_action") or ""),
        "re_maintain_excludes_sub": not err2 and "sub/source.go" not in cands2 and "pkg/app.go" in cands2,
        "fresh_batch_aligns": not ok_err and ok_apply.get("status") == "applied" and al,
    }
    failed = [k for k, v in checks.items() if not v]
    record(g, name, "PASS" if not failed else "FAIL",
           "lost sub/.git with source retained rejected zero-write; re-maintain excluded sub and aligned"
           if not failed else f"failed={failed} rej={rej_t[:120]} ok={ok_t[:100]}")


def group_g_batch_exclusions():
    """Batch exclusions defer two modules and activate one with its default roles."""
    g, name = "G", "G2.defer-two-directories-and-activate-one"
    d = os.path.join(WORK, "fx-batch-exclusions")
    shutil.rmtree(d, ignore_errors=True)
    files = {"svc-a/main.go": "package a\n", "svc-b/main.go": "package b\n",
             "svc-c/main.go": "package c\n", "svc-b/main_test.go": "package b\n",
             "svc-b/tests/fixtures/case.txt": "fixture\n"}
    for rel, contents in files.items():
        path = os.path.join(d, rel)
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "w", encoding="utf-8") as fh:
            fh.write(contents)

    def call(*args):
        rc, result, out, err = cli(d, *args)
        if rc != 0:
            raise RuntimeError(f"{args}: rc={rc} | {(out + err)[:200]}")
        return result

    def roles():
        return {path: call("scope", "explain", path).get("role") for path in files}

    call("init", "--locale", "en-US", "--agent=", "--hooks=false")
    batch = call("scope", "rule", "add", "later", "--action", "exclude", "--pattern-kind", "directory",
                 "--pattern", "svc-b", "--pattern", "svc-c", "--reason", "defer initial indexing")
    rules = {rule["pattern"]: rule["rule_id"] for rule in batch.get("rules", [])}
    call("scan")
    before = roles()
    session = Session(d)
    try:
        plan, _, _ = maintain(session)
        applied, raw, _ = submit_batch(session, plan)
        if not applied.get("aligned"):
            raise RuntimeError(f"initial authoring failed: {raw[:200]}")
        call("scope", "rule", "remove", rules["svc-b"])
        activation = call("scope", "activate")
        after = roles()
        next_plan, _, _ = maintain(session)
    finally:
        session.close()
    candidates = {entry["path"] for entry in next_plan.get("candidates", [])}
    ok = (set(rules) == {"svc-b", "svc-c"} and before == {p: "index" if p.startswith("svc-a/") else "exclude" for p in files}
          and activation.get("status") == "applied" and candidates == {"svc-b/main.go"}
          and after == {"svc-a/main.go": "index", "svc-b/main.go": "index", "svc-c/main.go": "exclude",
                        "svc-b/main_test.go": "observe", "svc-b/tests/fixtures/case.txt": "exclude"})
    record(g, name, "PASS" if ok else "FAIL", f"before={before} after={after} candidates={sorted(candidates)}")

# ---------------------------------------------------------------- group P
def group_p_special_names():
    """Directory and file names the section grammar could not spell (#58, #60).

    The directory path in a section header stopped at the first whitespace, "=",
    or "(", and a file name could not hold "[". A repository under a path with a
    space got truncated roots in every later section; a directory with a space
    made its Entry resolve somewhere else, so the same file was reported orphan
    and missing for good; and one Next.js-style [...id] file failed its whole
    atomic batch forever. This fixture lives under a root with a space and
    carries one source of each kind, and must author to alignment through
    ordinary batches with natural names in the Volume; a copy of it at another
    path must then verify aligned too.
    """
    g = "P"
    name = "P1.special-directory-and-file-names-author-to-alignment"
    d = os.path.join(WORK, "fx special names")
    shutil.rmtree(d, ignore_errors=True)
    # The two "#" names: an Entry line beginning with "#" was written but read
    # back as a comment, so Maintain issued the same candidate every round
    # and the Volume grew one copy per round (reported by aoci-agent, 2026-11).
    sources = ["src/deep dir/b001.go", "app/(home)/page002.go", "pkg/max=/c003.go", "pages/docs/[...id]004.go",
               "#hash005.go", "src/#draft006.go"]
    for rel in sources:
        target = os.path.join(d, *rel.split("/"))
        os.makedirs(os.path.dirname(target), exist_ok=True)
        with open(target, "w") as fh:
            fh.write("package fixture\n\nfunc F() int { return 1 }\n")
    sh(d, "git", "init", "-q")
    sh(d, "git", "config", "user.email", "fixture@test.invalid")
    sh(d, "git", "config", "user.name", "fixture")
    sh(d, "git", "add", "-A")
    sh(d, "git", "commit", "-q", "-m", "fixture")
    rc, _, out, errs = cli(d, "init", "--locale", "en-US")
    if rc == 0:
        rc, _, out, errs = cli(d, "scan")
    if rc != 0:
        record(g, name, "FAIL", f"init/scan failed: {(out + errs)[:160]}")
        return
    s = Session(d)
    try:
        aligned, last = False, ""
        for _ in range(5):
            m, t, err = maintain(s)
            if m.get("aligned"):
                aligned = True
                break
            if m.get("status") != "repair_required":
                last = t[:200]
                break
            res, t2, err2 = submit_batch(s, m)
            last = t2[:200]
            if res.get("status") != "applied":
                break
        body, _ = text_of(s.call("aoci_get_entries", {"paths": sources}))
    finally:
        s.close()
    rc, v, _, _ = cli(d, "verify", expect_ok=False)
    verified = rc == 0 and bool((v.get("governance") or {}).get("governance_aligned") or v.get("governance_aligned"))
    with open(os.path.join(d, "aoci.code.txt"), encoding="utf-8") as fh:
        volume = fh.read()
    # Directory names are written as they are, under the neutral root a new index
    # records: the root section first, every later section continuing it, and the
    # work directory, whose name holds a space, appearing nowhere in the file.
    root = d.replace("\\", "/")
    headers = (f"==={NEUTRAL_ROOT}/===" in volume and root not in volume
               and all(f"==={NEUTRAL_ROOT}/{sub}/===" in volume for sub in ("src/deep dir", "app/(home)", "pkg/max=", "pages/docs")))
    # An identity holding "]", a quote, a backslash, or a control character is
    # written as a JSON string so a reader can find where it ends (2026-11).
    def wire(ref):
        return json.dumps(ref, ensure_ascii=False) if any(c in ref for c in ']"\\') or any(ord(c) < 32 for c in ref) else ref
    resolved = all(f"object_ref={wire('code:' + rel)}] " in body for rel in sources) and "Not indexed" not in body
    # A clone or a CI checkout has the same bytes under another absolute root, and
    # every header above records this one. The copy must verify aligned as well.
    moved = os.path.join(WORK, "fx-special-names-checkout")
    shutil.rmtree(moved, ignore_errors=True)
    shutil.copytree(d, moved)
    rc2, v2, _, _ = cli(moved, "verify", expect_ok=False)
    relocated = rc2 == 0 and bool((v2.get("governance") or {}).get("governance_aligned") or v2.get("governance_aligned"))
    ok = aligned and verified and headers and resolved and relocated
    record(g, name, "PASS" if ok else "FAIL",
           f"aligned={aligned} verify={verified} natural_headers={headers} entries_resolve={resolved} "
           f"checkout_verify={relocated}" + ("" if ok else f" | {last}"))


# ---------------------------------------------------------------- group U
# The local status page runs in its own process and reads the same repository a
# live MCP server is governing. The claim it makes about itself is that it can
# never disturb that: no lock, no formal write, no audit event. A claim like
# that is only worth what a cross-process run proves, so this group runs the
# page against a fixture while an MCP session drives a complete governance
# cycle through it, and compares the repository byte for byte.
def repo_digest(root):
    """Every repository-relative path mapped to its content digest."""
    digests = {}
    for base, dirs, files in os.walk(root):
        for name in files:
            path = os.path.join(base, name)
            try:
                with open(path, "rb") as fh:
                    digests[os.path.relpath(path, root).replace("\\", "/")] = hashlib.sha256(fh.read()).hexdigest()
            except OSError:
                digests[os.path.relpath(path, root).replace("\\", "/")] = "unreadable"
    return digests

def start_ui(repo):
    """Start a page and return (process, base_url).

    The port is chosen by the kernel and read back from the page's readiness
    line rather than guessed: a guessed port sits inside the ephemeral range
    (44620-48715 on a typical Linux runner), where an unrelated outbound
    connection can take it between the moment the test picks it and the moment
    the page binds it. Streams go to files, not pipes, because nothing here
    drains a pipe and a full one blocks the page.
    """
    stem = os.path.join(WORK, "ui-%d-%d" % (os.getpid(), random.randrange(1 << 30)))
    out_path, err_path = stem + ".out", stem + ".err"
    out_file, err_file = open(out_path, "w", encoding="utf-8"), open(err_path, "w", encoding="utf-8")
    try:
        process = subprocess.Popen([BIN, "ui", "--repo", repo, "--port", "0", "--discover=false", "--json"],
                                   stdout=out_file, stderr=err_file, text=True, encoding="utf-8", errors="replace")
    finally:
        out_file.close()
        err_file.close()
    process.aoci_stdout, process.aoci_stderr = out_path, err_path
    deadline, url = time.time() + 30, ""
    while time.time() < deadline:
        try:
            with open(out_path, encoding="utf-8") as handle:
                first = handle.readline()
        except OSError:
            first = ""
        if first.strip().startswith("{"):
            try:
                url = json.loads(first).get("url", "")
            except ValueError:
                url = ""
            if url:
                break
        if process.poll() is not None:
            break
        time.sleep(0.1)
    return process, url

def ui_failure(process):
    """Why a page did not come up: its own stderr, else its stdout envelope."""
    for path in (getattr(process, "aoci_stderr", ""), getattr(process, "aoci_stdout", "")):
        try:
            text = open(path, encoding="utf-8", errors="replace").read().strip()
        except OSError:
            text = ""
        if text:
            return " ".join(text.split())[:200]
    return "no output; exit=%s" % process.poll()

def stop_ui(process):
    process.terminate()
    try:
        process.wait(timeout=10)
    except Exception:
        process.kill()

def urlopen_retry(target, timeout, attempts=3):
    """A page that is up can still miss one connection on a loaded runner (a
    urlopen timeout crashed group U once on the 2026-10-29 merge run): a timed
    out or refused connection is retried, an HTTP status is an answer and is
    raised at once."""
    for attempt in range(attempts):
        try:
            return urllib.request.urlopen(target, timeout=timeout)
        except urllib.error.HTTPError:
            raise
        except (urllib.error.URLError, TimeoutError, OSError):
            if attempt == attempts - 1:
                raise
            time.sleep(1)

def ui_get(base, path):
    address, fragment = urllib.parse.urldefrag(base)
    token = urllib.parse.parse_qs(fragment).get("access_token", [""])[0]
    request = urllib.request.Request(address.rstrip("/") + path,
                                     headers={"Authorization": "Bearer " + token})
    with urlopen_retry(request, 10) as response:
        return response.status, response.read().decode("utf-8")

def group_u():
    """The local status page serves verify's facts, never disturbs a live
    governance cycle, and changes no byte of the repository it reads."""
    g = "U"
    fx = make_fixture("ui-nointerfere", 5)
    page, base = start_ui(fx)
    if not base:
        for name in ("U1.page-serves-the-same-facts-as-verify",
                     "U2.governance-cycle-is-unaffected-by-the-page",
                     "U3.page-traffic-changes-no-byte"):
            record(g, name, "FAIL", "page did not start: " + ui_failure(page))
        stop_ui(page)
        return
    try:
        # -- U1: the page reports the assessment verify reports. verify
        # publishes it under "governance"; agreement must be field for field,
        # because a second implementation would drift silently.
        _, state = ui_get(base, "/api/state?repo=" + urllib.parse.quote(fx))
        snapshot = json.loads(state)
        _, report, _, _ = cli(fx, "verify", expect_ok=False)
        facts = snapshot.get("facts") or {}
        governance = report.get("governance") or {}
        compared = ("result", "governance_aligned", "structure_valid", "composite_identity",
                    "code_entry_count", "code_source_count", "next_required_action")
        differing = [k for k in compared if facts.get(k) != governance.get(k)]
        same = bool(governance) and not differing and snapshot.get("composite_identity") == report.get("composite_identity")
        # The readiness fragment authorises this client, never an anonymous
        # request from another local process. Keep the normal facts check too.
        try:
            with urlopen_retry(urllib.parse.urldefrag(base)[0] + "api/repos", 3):
                same = False
        except urllib.error.HTTPError as error:
            same = same and error.code == 401
        record(g, "U1.page-serves-the-same-facts-as-verify", "PASS" if same else "FAIL",
               f"agree on {len(compared)} fields, result={facts.get('result')}" if same
               else f"differ: {differing} page={facts.get('result')} verify={governance.get('result')}"[:200])

        # -- U2: a complete Maintain/Apply cycle through MCP, with the page
        # polling throughout, still reaches aligned with every candidate applied.
        session = Session(fx)
        maintained, _, _ = maintain(session)
        for _ in range(3):
            ui_get(base, "/api/state?repo=" + urllib.parse.quote(fx))
            ui_get(base, "/api/entries?repo=" + urllib.parse.quote(fx))
        applied, _, _ = submit_batch(session, maintained)
        for _ in range(3):
            ui_get(base, "/api/state?repo=" + urllib.parse.quote(fx))
        session.close()
        clean = (applied.get("status") == "applied" and applied.get("aligned") is True
                 and applied.get("finding_count") == 0
                 and applied.get("applied") == applied.get("attempted") and applied.get("attempted") > 0)
        record(g, "U2.governance-cycle-is-unaffected-by-the-page", "PASS" if clean else "FAIL",
               f"status={applied.get('status')} aligned={applied.get('aligned')} applied={applied.get('applied')}/{applied.get('attempted')}"[:200])
    finally:
        stop_ui(page)

    # -- U3: page traffic alone changes nothing. The baseline digest is taken on
    # a repository the page has never been pointed at, because a write with
    # constant content is idempotent: sampling after the page has already run
    # would compare the damage against itself and pass. Verified against a
    # binary whose state handler writes one fixed file.
    quiet = make_fixture("ui-readonly", 4)
    session = Session(quiet)
    submit_batch(session, maintain(session)[0])
    session.close()
    before = repo_digest(quiet)
    quiet_page, quiet_base = start_ui(quiet)
    if not quiet_base:
        record(g, "U3.page-traffic-changes-no-byte", "FAIL", "page did not start: " + ui_failure(quiet_page))
        stop_ui(quiet_page)
        return
    try:
        for _ in range(8):
            for path in ("/", "/api/repos", "/api/state?repo=" + urllib.parse.quote(quiet),
                         "/api/entries?repo=" + urllib.parse.quote(quiet),
                         "/api/raw?repo=" + urllib.parse.quote(quiet) + "&asset=root",
                         "/api/raw?repo=" + urllib.parse.quote(quiet) + "&asset=meta"):
                ui_get(quiet_base, path)
    finally:
        stop_ui(quiet_page)
    after = repo_digest(quiet)
    changed = sorted(set(before) ^ set(after)) + sorted(
        k for k in set(before) & set(after) if before[k] != after[k])
    record(g, "U3.page-traffic-changes-no-byte", "PASS" if not changed else "FAIL",
           "no file changed while only serving the page" if not changed
           else "changed: " + ", ".join(changed[:6]))


def group_u_detach():
    """U4: a page started with --detach outlives the shell that started it,
    a second --detach reuses it instead of starting another, and --stop ends
    it. The registry is pointed at the work dir so a developer's own panels
    are never touched. This is the property the README's onboarding prompt
    relies on: an agent's tool shell ends when its command does."""
    g = "U"
    fx = make_fixture("ui-detach", 5)
    env = dict(os.environ, AOCI_UI_REGISTRY_DIR=os.path.join(WORK, "ui-registry"))
    want = os.path.normcase(os.path.realpath(fx))

    def run(*extra):
        p = subprocess.run([BIN, "ui", "--repo", fx, "--discover=false", "--json", *extra],
                           capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=60, env=env)
        out = p.stdout.strip()
        try:
            payload = json.loads(out) if out.startswith("{") else {}
        except ValueError:
            payload = {}
        return p.returncode, payload, (p.stderr.strip() or out)[:200]

    def answers(url):
        try:
            _, body = ui_get(url, "/api/repos")
            return any(item.get("root") and os.path.normcase(os.path.realpath(item["root"])) == want
                       for item in json.loads(body))
        except Exception:
            return False

    pid, gone = 0, False
    try:
        rc, first, err = run("--detach")
        url, pid = first.get("url", ""), int(first.get("pid", 0) or 0)
        started = rc == 0 and first.get("detached") is True and pid > 0 and bool(url)
        alive = started and answers(url)        # the starting shell has already returned
        rc2, second, _ = run("--detach")
        reused = rc2 == 0 and second.get("reused") is True and second.get("url") == url
        rc3, third, err3 = run("--stop")
        stopped = rc3 == 0 and third.get("stopped") is True
        for _ in range(50):
            if not answers(url):
                gone = True
                break
            time.sleep(0.1)
        ok = started and alive and reused and stopped and gone
        record(g, "U4.detached-page-outlives-shell-reuses-and-stops", "PASS" if ok else "FAIL",
               f"started={started} alive={alive} reused={reused} stopped={stopped} gone={gone}"
               + ("" if ok else f" | {err} {err3}"))
    finally:
        if pid and not gone:
            try:
                os.kill(pid, 9)
            except Exception:
                pass

# ================================================================ GROUP H
def hook(fx, *flags, stdin=None):
    """Run `aoci hook pretool` the way a host does: flags on argv and, for the
    Claude Code channel, the host's PreToolUse JSON on stdin. Returns
    (exit code, stdout, stderr)."""
    proc = subprocess.run([BIN, "--repo", fx, "hook", "pretool", *flags], cwd=fx, input=stdin,
                          capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=60)
    return proc.returncode, proc.stdout, proc.stderr


def group_h():
    """Pre-write hook: `aoci hook pretool` under the Claude stdin-JSON and Codex flag shapes.

    The hook runs inside another program's write path, so its first contract is
    fail-open: malformed host JSON, a host call that carries no file path, a
    path the repository cannot resolve, or a target the index has never seen
    must never block the host. Its second contract is the injection: the Entry
    of a known target comes back verbatim before the write, a stale one carries
    a STALE warning, and under hook_strict a stale target is the only thing
    that blocks, with the agent's own exit code: Claude Code reads exit 2 and
    feeds stderr back to the model, while the generic channel Codex and Cursor
    use is exit 4 with the text on stdout. A CRLF-only rewrite is the team
    line-ending tolerance, never stale. Every decision lands in the local
    Ledger as a hook_trigger that names the tool and whether drift was warned.
    """
    g = "H"
    fx = make_fixture("fx-hook", 3)
    s = Session(fx)
    try:
        m, t, err = maintain(s)
        applied, tw, err = submit_batch(s, m)
    finally:
        s.close()
    if applied.get("status") != "applied" or applied.get("aligned") is not True:
        record(g, "H0.setup", "FAIL", f"fixture authoring failed: {tw[:160]}")
        return

    def claude(path, tool="Edit"):
        """The PreToolUse JSON Claude Code writes to the hook's stdin."""
        return json.dumps({"tool_name": tool, "tool_input": {"file_path": path}})

    entry1, entry2, entry3 = entry_line("pkg/f001.go"), entry_line("pkg/f002.go"), entry_line("pkg/f003.go")
    decisions = 0  # calls that reach an Entry decision; each must land in the Ledger

    # H1: unparseable host JSON is not the hook's problem to raise.
    rc, out, err = hook(fx, "--agent", "claude", "--stdin-json", stdin="not json {\n")
    ok = rc == 0 and not out.strip() and not err.strip()
    record(g, "H1.malformed-host-json-fails-open", "PASS" if ok else "FAIL",
           f"rc={rc} stdout={out[:60]!r} stderr={err[:60]!r}")

    # H2: a target without an Entry passes, and the hook says how to add one.
    rc, out, err = hook(fx, "--agent", "claude", "--stdin-json", stdin=claude("pkg/nope.go"))
    decisions += 1
    ok = rc == 0 and "pkg/nope.go" in out and "aoci_update_entry" in out
    record(g, "H2.unindexed-target-fails-open-and-names-aoci_update_entry", "PASS" if ok else "FAIL",
           f"rc={rc} | {out[:120]!r}")

    # H3: Claude passes file_path relative or absolute; both inject the same Entry.
    rc1, out1, _ = hook(fx, "--agent", "claude", "--stdin-json", stdin=claude("pkg/f001.go"))
    rc2, out2, _ = hook(fx, "--agent", "claude", "--stdin-json",
                        stdin=claude(os.path.join(fx, "pkg", "f001.go"), "Write"))
    decisions += 2
    ok = rc1 == 0 and rc2 == 0 and entry1 in out1 and entry1 in out2 and "STALE" not in out1 + out2
    record(g, "H3.claude-stdin-json-injects-the-entry-for-relative-and-absolute-paths", "PASS" if ok else "FAIL",
           f"rc={rc1},{rc2} | {out1[:100]!r} | {out2[:100]!r}")

    # H4: the Codex channel carries the same facts as flags.
    rc, out, err = hook(fx, "--agent", "codex", "--tool", "Edit", "--path", "pkg/f001.go")
    decisions += 1
    ok = rc == 0 and entry1 in out and "STALE" not in out
    record(g, "H4.codex-flag-shape-injects-the-same-entry", "PASS" if ok else "FAIL", f"rc={rc} | {out[:120]!r}")

    # H5: a stale Entry is a warning, not a block, until the team says strict.
    with open(os.path.join(fx, "pkg", "f001.go"), "a") as fh:
        fh.write("\nfunc F001b() int { return 1001 }\n")
    rc, out, err = hook(fx, "--agent", "claude", "--stdin-json", stdin=claude("pkg/f001.go"))
    decisions += 1
    ok = rc == 0 and "STALE" in out and entry1 in out
    record(g, "H5.stale-entry-warns-but-does-not-block-without-strict", "PASS" if ok else "FAIL",
           f"rc={rc} | {out[:120]!r}")

    # H6: strict + stale blocks Claude with its contract code and the text on stderr.
    rc_cfg, _, out_cfg, errs_cfg = cli(fx, "config", "set", "hook_strict", "true")
    rc, out, err = hook(fx, "--agent", "claude", "--stdin-json", stdin=claude("pkg/f001.go"))
    decisions += 1
    ok = rc_cfg == 0 and rc == 2 and not out.strip() and "STALE" in err and "f001.go" in err
    record(g, "H6.strict-stale-target-blocks-claude-with-exit-2-on-stderr", "PASS" if ok else "FAIL",
           f"config rc={rc_cfg} hook rc={rc} stdout={out[:60]!r} stderr={err[:140]!r}")

    # H7: the generic channel blocks with 4 and keeps the text on stdout.
    rc, out, err = hook(fx, "--agent", "codex", "--tool", "Edit", "--path", "pkg/f001.go")
    rcc, outc, errc = hook(fx, "--agent", "cursor", "--tool", "Edit", "--path", "pkg/f001.go")
    decisions += 2
    ok = rc == 4 and rcc == 4 and "STALE" in out and entry1 in out and "STALE" in outc and entry1 in outc
    record(g, "H7.strict-stale-target-blocks-codex-and-cursor-with-exit-4-on-stdout", "PASS" if ok else "FAIL",
           f"rc={rc},{rcc} | {out[:120]!r}")

    # H8: strict blocks only what is stale: a current sibling injects, and a
    # line-ending-only rewrite is the tolerance the team configured, not drift.
    # The fixture is written in text mode, so on Windows it already carries
    # CRLF; flip whichever ending the file has, which is the same change in
    # both directions, instead of turning CRLF into CR CR LF.
    rc1, out1, _ = hook(fx, "--agent", "claude", "--stdin-json", stdin=claude("pkg/f002.go"))
    with open(os.path.join(fx, "pkg", "f003.go"), "rb") as fh:
        body = fh.read()
    flipped = body.replace(b"\r\n", b"\n") if b"\r\n" in body else body.replace(b"\n", b"\r\n")
    with open(os.path.join(fx, "pkg", "f003.go"), "wb") as fh:
        fh.write(flipped)
    rc2, out2, _ = hook(fx, "--agent", "claude", "--stdin-json", stdin=claude("pkg/f003.go"))
    decisions += 2
    ok = rc1 == 0 and entry2 in out1 and rc2 == 0 and entry3 in out2 and "STALE" not in out1 + out2
    record(g, "H8.strict-leaves-a-current-sibling-and-a-crlf-only-rewrite-open", "PASS" if ok else "FAIL",
           f"rc={rc1},{rc2} | {out1[:80]!r} | {out2[:80]!r}")

    # H9: strict changes nothing about fail-open.
    rc1, out1, err1 = hook(fx, "--agent", "claude", "--stdin-json", stdin="{{{")
    rc2, out2, err2 = hook(fx, "--agent", "claude", "--stdin-json",
                           stdin=json.dumps({"tool_name": "Bash", "tool_input": {"command": "ls"}}))
    rc3, out3, err3 = hook(fx, "--agent", "claude", "--stdin-json", stdin=claude("/etc/hosts"))
    ok = (rc1 == 0 and rc2 == 0 and rc3 == 0 and not (out1 + out2 + err1 + err2 + err3).strip()
          and "STALE" not in out3)
    record(g, "H9.strict-still-fails-open-on-malformed-json-no-path-and-foreign-path", "PASS" if ok else "FAIL",
           f"rc={rc1},{rc2},{rc3} | {out3[:100]!r} {err3[:60]!r}")

    # H10: the Ledger holds one hook_trigger per decision, with the tool and the drift flag.
    events = []
    try:
        with open(os.path.join(fx, ".aoci", "ledger.jsonl"), encoding="utf-8") as fh:
            for line in fh:
                try:
                    event = json.loads(line)
                except ValueError:
                    continue
                if event.get("op") == "hook_trigger":
                    events.append(event)
    except OSError:
        pass
    warned = sum(1 for e in events if e.get("drift_warned"))
    tools = sorted({str(e.get("tag_filter")) for e in events})
    ok = len(events) == decisions and warned == 4 and tools == ["Edit", "Write"]
    record(g, "H10.every-decision-lands-in-the-ledger-with-its-tool-and-drift-flag", "PASS" if ok else "FAIL",
           f"hook_trigger={len(events)} expected={decisions} drift_warned={warned} tools={tools}")


# ---------------------------------------------------------------- main
# The no-argument run is the published contract: every group, in exactly this
# order (group D reuses the fixture group B returns), then the host-window gate
# and the published-count binding. --group filters this list by letter without
# reordering it; a filtered run cannot be held to the published count, so that
# binding is skipped and the run says so.

# ================================================================ GROUP L
def group_l_parallel():
    """Parallel current batches (L4): under code_cognition_parallel_batches=2 two
    Sessions author sibling batches of one logical plan against one fixture.
    Siblings are disjoint and issued against one preimage, a sibling delivered
    by batch_id carries its issued targets and nothing else, both apply orders
    reach aligned with the same Entry set, a foreign edit between siblings
    replans the outstanding ones and keeps the applied one formal, two Applies
    at once serialize and both succeed, and one target's source drift
    invalidates one sibling only."""
    g = "L"
    BUDGET = 24 * 1024

    def parallel_fixture(name):
        fx = make_fixture(name, 120)
        rc, _, out, errs = cli(fx, "config", "set", "code_cognition_parallel_batches", "2")
        if rc != 0: raise RuntimeError(f"config set code_cognition_parallel_batches failed: {out[:200]} {errs[:200]}")
        return fx

    def deliver(s, batch_id):
        t, err = text_of(s.call("aoci_maintain", {"batch_id": batch_id}))
        return jload(t), t, err

    def targets(m): return [c["path"] for c in (m.get("candidates") or [])]
    def siblings(m): return (m.get("code_plan") or {}).get("siblings") or []
    def sibling_targets(fx, sib):
        """A listed sibling's targets, from its receipt: the listing names the
        batch and its size, the paths stay off the wire."""
        # batch-<id>.json since v0.2.0-rc4; candidate-<id>.json before.
        for prefix in ("batch-", "candidate-"):
            try:
                with open(os.path.join(fx, ".aoci", "drafts", "code-cognition", f"{prefix}{sib.get('batch_id')}.json"), encoding="utf-8") as fh:
                    return [t["path"] for t in json.load(fh).get("targets") or []]
            except (OSError, ValueError):
                continue
        return []

    def entry_lines(fx):
        with open(os.path.join(fx, "aoci.code.txt"), encoding="utf-8") as fh:
            return sorted(ln for ln in fh.read().splitlines() if ln and not ln.startswith("===") and not ln.startswith("#"))

    # L1 + L2: one plan, two siblings, delivered to two sessions.
    fx = parallel_fixture("fx-parallel")
    a, b = Session(fx), Session(fx)
    m1, t1, err1 = maintain(a)
    plan = m1.get("code_plan") or {}
    sibs = siblings(m1)
    ta = targets(m1)
    tb = sibling_targets(fx, sibs[0]) if sibs else []
    ok = (not err1) and len(plan.get("logical_plan") or "") == 64 and len(sibs) == 1 and sibs[0].get("state") == "issued" \
        and bool(ta) and bool(tb) and not (set(ta) & set(tb)) \
        and plan.get("remaining") == (plan.get("total_targets") or 0) - len(ta) - len(tb) and len(t1.encode("utf-8")) <= BUDGET
    record(g, "L1.n2-issues-disjoint-siblings-under-one-plan", "PASS" if ok else "FAIL",
           f"logical={str(plan.get('logical_plan'))[:12]} a={len(ta)} b={len(tb)} overlap={len(set(ta) & set(tb))} "
           f"remaining={plan.get('remaining')} total={plan.get('total_targets')} bytes={len(t1.encode('utf-8'))} siblings={len(sibs)}")
    m2, t2, err2 = deliver(b, sibs[0].get("batch_id", "0" * 64) if sibs else "0" * 64)
    p2 = m2.get("code_plan") or {}
    ok = (not err2) and m2.get("status") == "repair_required" and targets(m2) == tb \
        and p2.get("sibling_of") == plan.get("logical_plan") and p2.get("batch_id") == (sibs[0].get("batch_id") if sibs else None) \
        and [x.get("batch_id") for x in siblings(m2)] == [plan.get("batch_id")] and len(t2.encode("utf-8")) <= BUDGET
    record(g, "L2.sibling-delivered-by-batch-id-carries-its-targets-only", "PASS" if ok else "FAIL",
           f"status={m2.get('status')} targets={len(targets(m2))}/{len(tb)} sibling_of_ok={p2.get('sibling_of') == plan.get('logical_plan')} "
           f"others={[str(x.get('batch_id'))[:8] + ':' + str(x.get('state')) for x in siblings(m2)]} bytes={len(t2.encode('utf-8'))}")
    # L5: the two siblings apply at once from the two sessions; the second
    # meets the first's postimage under the lock and reprojects.
    import threading
    results = {}
    def apply_in(name, s, m): results[name] = submit_batch(s, m)
    threads = [threading.Thread(target=apply_in, args=("a", a, m1)), threading.Thread(target=apply_in, args=("b", b, m2))]
    for th in threads: th.start()
    for th in threads: th.join()
    ra, rb = results["a"][0], results["b"][0]
    rc, v, _, _ = cli(fx, "verify", expect_ok=False)
    missing = set(((v.get("governance") or {}).get("code_drift") or {}).get("missing") or [])
    ok = ra.get("status") == "applied" and rb.get("status") == "applied" and ra.get("applied") == len(ta) and rb.get("applied") == len(tb) \
        and not (missing & set(ta + tb))
    record(g, "L5.two-applies-at-once-serialize-and-both-succeed", "PASS" if ok else "FAIL",
           f"a={ra.get('status')}/{ra.get('applied')} b={rb.get('status')}/{rb.get('applied')} still_missing={len(missing & set(ta + tb))} "
           f"a_err={str((ra.get('findings') or ra.get('error') or ''))[:80]} b_err={str((rb.get('findings') or rb.get('error') or ''))[:80]}")
    a.close(); b.close()

    # L3: A-then-B and B-then-A over two fresh fixtures end aligned with the same Entry set.
    def build(fx, reverse):
        s = Session(fx)
        for _ in range(40):
            m, _, err = maintain(s)
            if err or (m.get("status") == "applied" and m.get("aligned")):
                break
            batches = [m]
            for sib in siblings(m):
                if sib.get("state") == "applied": continue
                batches.append(deliver(s, sib.get("batch_id", ""))[0])
            if reverse: batches.reverse()
            for batch in batches:
                r, _, _ = submit_batch(s, batch)
                if r.get("status") != "applied":
                    s.close(); return False, f"apply={r.get('status')} {str(r.get('findings') or r.get('error') or '')[:100]}"
        s.close()
        aligned, _ = fixture_aligned(fx)
        return aligned, "aligned" if aligned else "not aligned"
    fwd = parallel_fixture("fx-parallel-fwd")
    okf, df = build(fwd, False)
    rev = parallel_fixture("fx-parallel-rev")
    okr, dr = build(rev, True)
    same = entry_lines(fwd) == entry_lines(rev) if (okf and okr) else False
    ok = okf and okr and same and len(entry_lines(fwd)) >= 120
    record(g, "L3.a-then-b-and-b-then-a-reach-aligned-with-the-same-entry-set", "PASS" if ok else "FAIL",
           f"forward={df} reverse={dr} same_entry_set={same} entries={len(entry_lines(fwd))}")

    # L4: a write outside the plan between siblings invalidates the outstanding one; the applied one stays formal.
    fx4 = parallel_fixture("fx-parallel-foreign")
    s4 = Session(fx4)
    m4, _, _ = maintain(s4)
    p4 = m4.get("code_plan") or {}
    sib4 = siblings(m4)[0] if siblings(m4) else {}
    r4, _, _ = submit_batch(s4, m4)
    applied4 = targets(m4)
    first = (m4.get("candidates") or [{}])[0]
    direct_t, direct_err = text_of(s4.call("aoci_update_entry", {"path": first.get("path"), "source_sha256": first.get("source_sha256"),
        "new_entry": f"{os.path.basename(first.get('path', ''))}[CG5T]: F:Provides fixture constant unit after a foreign edit | R:- | A:- | S:-"}))
    d4, _, _ = deliver(s4, sib4.get("batch_id", "0" * 64))
    m4b, _, _ = maintain(s4)
    p4b = m4b.get("code_plan") or {}
    s4.close()
    rc, v4, _, _ = cli(fx4, "verify", expect_ok=False)
    missing4 = set(((v4.get("governance") or {}).get("code_drift") or {}).get("missing") or [])
    state4 = (siblings(d4) or [{}])[0].get("state")
    ok = r4.get("status") == "applied" and (not direct_err) and jload(direct_t).get("status") == "applied" \
        and d4.get("status") == "stopped" and state4 == "invalidated" and d4.get("next_action") == "call_no_argument_aoci_maintain_for_current_machine_batch" \
        and p4b.get("logical_plan") not in (None, p4.get("logical_plan")) and not (missing4 & set(applied4)) \
        and not (set(targets(m4b)) & set(applied4))
    record(g, "L4.foreign-edit-replans-outstanding-and-keeps-applied-formal", "PASS" if ok else "FAIL",
           f"first_apply={r4.get('status')} direct={jload(direct_t).get('status')} delivery={d4.get('status')}/{state4} "
           f"next={str(d4.get('next_action'))[:60]} replanned={p4b.get('logical_plan') != p4.get('logical_plan')} applied_still_missing={len(missing4 & set(applied4))}")

    # L6: one target's source drift invalidates the sibling holding it and nothing else.
    fx6 = parallel_fixture("fx-parallel-drift")
    s6 = Session(fx6)
    m6, _, _ = maintain(s6)
    p6 = m6.get("code_plan") or {}
    sib6 = siblings(m6)[0] if siblings(m6) else {}
    drifted = (sibling_targets(fx6, sib6) or ["pkg/f001.go"])[0]
    with open(os.path.join(fx6, drifted), "a", encoding="utf-8") as fh:
        fh.write("\n// drift after issuance\n")
    d6, _, _ = deliver(s6, sib6.get("batch_id", "0" * 64))
    still6, _, _ = deliver(s6, p6.get("batch_id", "0" * 64))
    m6b, _, _ = maintain(s6)
    p6b = m6b.get("code_plan") or {}
    listed = siblings(m6b)
    # The surviving sibling applies, the plan completes, and the next plan
    # issues the drifted target again under its new digest.
    r6, _, _ = submit_batch(s6, m6b)
    m6c, _, _ = maintain(s6)
    p6c = m6c.get("code_plan") or {}
    s6.close()
    issued_next = set(targets(m6c)) | {t for sib in siblings(m6c) for t in sibling_targets(fx6, sib)}
    ok = (siblings(d6) or [{}])[0].get("state") == "invalidated" and d6.get("status") == "stopped" \
        and still6.get("status") == "repair_required" and targets(still6) == targets(m6) \
        and p6b.get("logical_plan") == p6.get("logical_plan") and p6b.get("batch_id") == p6.get("batch_id") \
        and len(listed) == 1 and listed[0].get("batch_id") == sib6.get("batch_id") and listed[0].get("state") == "invalidated" \
        and r6.get("status") == "applied" and p6c.get("logical_plan") not in (None, p6.get("logical_plan")) and drifted in issued_next
    record(g, "L6.one-targets-source-drift-invalidates-one-sibling-only", "PASS" if ok else "FAIL",
           f"drifted_delivery={d6.get('status')}/{(siblings(d6) or [{}])[0].get('state')} other={still6.get('status')} "
           f"same_plan={p6b.get('logical_plan') == p6.get('logical_plan')} listed={[str(x.get('batch_id'))[:8] + ':' + str(x.get('state')) for x in listed]} "
           f"survivor={r6.get('status')} next_plan_new={p6c.get('logical_plan') != p6.get('logical_plan')} drifted_reissued={drifted in issued_next}")

    # L7: the default configuration (no code_cognition_parallel_batches) on a
    # first build issues three siblings, the Guide shows the batch Maintain
    # delivers, and one Session alone, with no subagent, authors to aligned
    # without a stop or a refusal: siblings nobody fetched are released when
    # the first applies, so every round carries a first batch at full size.
    fx7 = make_fixture("fx-default-parallel", 260)
    s7 = Session(fx7)
    rc7, guide7, _, _ = cli(fx7, "index", "agent", "guide", "--agent", "codex", expect_ok=False)
    gb7 = (guide7.get("authoring_batch") or guide7.get("batch") or {}) if isinstance(guide7, dict) else {}
    m7, t7, err7 = maintain(s7)
    p7 = m7.get("code_plan") or {}
    first_ok = (not err7) and len(siblings(m7)) == 2 and bool(p7.get("logical_plan")) \
        and gb7.get("included") == p7.get("included") and len(t7.encode("utf-8")) <= BUDGET
    rounds7, sizes7, bad7, aligned7 = 0, [], "", False
    while rounds7 < 60:
        if m7.get("aligned"):
            aligned7 = True; break
        if err7 or m7.get("status") != "repair_required" or not m7.get("candidates"):
            bad7 = t7[:160]; break
        r7, rt7, rerr7 = submit_batch(s7, m7)
        if rerr7 or r7.get("status") != "applied":
            bad7 = rt7[:160]; break
        rounds7 += 1; sizes7.append(len(m7.get("candidates")))
        if r7.get("aligned"):
            aligned7 = True; break
        m7, t7, err7 = maintain(s7)
    s7.close()
    later_full = len(sizes7) > 2 and max(sizes7[1:-1] or [0]) >= sizes7[0]
    ok = first_ok and aligned7 and not bad7 and later_full
    record(g, "L7.default-three-siblings-one-session-builds-to-aligned", "PASS" if ok else "FAIL",
           f"siblings={len(siblings(m7)) if not first_ok else 2} guide={gb7.get('included')} first={p7.get('included')} "
           f"rounds={rounds7} sizes={sizes7[:6]} aligned={aligned7} {bad7}")

    # L8: the first Apply of a large parallel build stays in the transport
    # window while reporting the full number of outstanding findings.
    large_files = 1600
    fx8 = make_fixture("fx-parallel-apply-findings", large_files)
    s8 = Session(fx8)
    m8, _, maintain_err8 = maintain(s8)
    r8, text8, apply_err8 = submit_batch(s8, m8)
    s8.close()
    included8 = len(targets(m8))
    total8 = large_files + INIT_GENERATED_TARGETS - included8
    findings8 = r8.get("findings") or []
    truncated8 = r8.get("findings_truncated") or {}
    size8 = len(text8.encode("utf-8"))
    ok = (not maintain_err8 and not apply_err8 and len(siblings(m8)) == 2
          and r8.get("status") == "applied" and r8.get("aligned") is False and r8.get("applied") == included8
          and included8 > 0 and r8.get("remaining") == (m8.get("code_plan") or {}).get("remaining")
          and len(findings8) == 20 < total8 == r8.get("finding_count")
          and truncated8 == {"limit": 20, "byte_limit": BUDGET, "total": total8, "by_kind": {"missing": total8}}
          and 0 < size8 <= BUDGET)
    record(g, "L8.apply-findings-fit-transport-and-retain-counts", "PASS" if ok else "FAIL",
           f"bytes={size8}/{BUDGET} shown={len(findings8)} total={r8.get('finding_count')}/{total8} "
           f"remaining={r8.get('remaining')} by_kind={truncated8.get('by_kind')}")

    # L9: two sessions submit the same sibling batch ID concurrently with
    # different Entry text; the winner's text sticks, the loser stops with zero
    # formal writes and replan guidance, and no recovery intent is left behind.
    fx9 = parallel_fixture("fx-parallel-same-sibling-conflict")
    a9, b9 = Session(fx9), Session(fx9)
    m9, _, err9 = maintain(a9)
    t9 = targets(m9)
    barrier9 = threading.Barrier(2)
    res9 = {}
    def submit_tagged(name, sess, marker):
        def tag(entries):
            for item in entries:
                base = os.path.basename(item["path"])
                item["new_entry"] = f"{base}[CG5T]: F:{marker} owns fixture unit | R:- | A:- | S:-"
        barrier9.wait()
        res9[name] = submit_batch(sess, m9, mutate=tag)
    th9 = [
        threading.Thread(target=submit_tagged, args=("alpha", a9, "Session alpha")),
        threading.Thread(target=submit_tagged, args=("beta", b9, "Session beta")),
    ]
    for th in th9: th.start()
    for th in th9: th.join()
    a9.close(); b9.close()
    ra9, rb9 = res9["alpha"][0], res9["beta"][0]
    winners9 = [(k, r) for k, r in (("Session alpha", ra9), ("Session beta", rb9)) if r.get("status") == "applied"]
    losers9 = [(k, r) for k, r in (("Session alpha", ra9), ("Session beta", rb9)) if r.get("status") == "stopped"]
    with open(os.path.join(fx9, "aoci.code.txt"), encoding="utf-8") as fh:
        code9 = fh.read()
    tx_dir9 = os.path.join(fx9, ".aoci", "transactions")
    active_tx9 = [f for f in (os.listdir(tx_dir9) if os.path.isdir(tx_dir9) else []) if f.startswith("entries-") and f.endswith(".json")]
    win_ok = len(winners9) == 1 and winners9[0][1].get("applied") == len(t9) and len(t9) > 0
    lose_r = losers9[0][1] if len(losers9) == 1 else {}
    lose_findings = " ".join(
        str(f.get("message") or f.get("cause") or "") if isinstance(f, dict) else str(f)
        for f in (lose_r.get("findings") or [])
    )
    lose_ok = (len(losers9) == 1 and lose_r.get("applied") == 0 and lose_r.get("formal_writes_started") is False
               and "code_candidate_batch_already_applied" in lose_findings
               and "aoci_maintain" in str(lose_r.get("next_action") or ""))
    text_ok = win_ok and lose_ok and (winners9[0][0] in code9) and (losers9[0][0] not in code9)
    ok = (not err9) and win_ok and lose_ok and text_ok and not active_tx9
    record(g, "L9.same-sibling-different-text-concurrent-rejected-zero-write", "PASS" if ok else "FAIL",
           f"alpha={ra9.get('status')}/{ra9.get('applied')}/{ra9.get('formal_writes_started')} "
           f"beta={rb9.get('status')}/{rb9.get('applied')}/{rb9.get('formal_writes_started')} "
           f"active_tx={len(active_tx9)} lose_msg={lose_findings[:60]} next={str(lose_r.get('next_action'))[:40]}")

GROUP_RUNS = [
    ("A", group_a), ("B", group_b), ("C", group_c), ("D", group_d), ("E", group_e), ("F", group_f),
    ("N", group_n), ("F", group_f_scope), ("F", group_f_activate), ("F", group_f_ignored_tool_file),
    ("F", group_f_held_sources), ("F", group_f_deleted_observe), ("F", group_f_excluded_tracked),
    ("F", group_f_host_dialog), ("F", group_f_observe_review), ("F", group_f_sessionless_dialog),
    ("T", group_t), ("U", group_u), ("U", group_u_detach), ("O", group_o_optimization),
    ("O", group_o_s_absent_priority), ("P", group_p_special_names), ("P", group_p_unspellable_directory),
    ("H", group_h), ("L", group_l_parallel), ("M", group_m_delta), ("G", group_g_container),
]
HOST_WINDOW_GROUP = "W"


def group_letters():
    """Group letters in first-run order, the host-window gate last."""
    letters = []
    for letter, _ in GROUP_RUNS:
        if letter not in letters:
            letters.append(letter)
    return letters + [HOST_WINDOW_GROUP]


def list_groups(out=sys.stdout):
    """One line per group function: letter, function name, docstring first line."""
    for letter in group_letters():
        if letter == HOST_WINDOW_GROUP:
            doc = (host_window_summary.__doc__ or "").strip().splitlines()
            print(f"{letter}  host_window_summary: {doc[0] if doc else '(no docstring)'}", file=out)
            continue
        for run_letter, fn in GROUP_RUNS:
            if run_letter == letter:
                doc = (fn.__doc__ or "").strip().splitlines()
                print(f"{letter}  {fn.__name__}: {doc[0] if doc else '(no docstring)'}", file=out)


def main(argv=None):
    parser = argparse.ArgumentParser(
        description="AOCI MCP scenario suite: safety scenarios over disposable fixtures, "
                    "driving the binary under test from outside the process.",
        epilog="Groups: " + " ".join(group_letters()) + ". --list prints what each runs.")
    parser.add_argument("--group", action="append", default=[], metavar="LETTER",
                        help="run only this group letter (repeatable, case-insensitive); the W gate always "
                             "runs; without --group every group runs in the published order and the "
                             "published scenario count is enforced")
    parser.add_argument("--list", action="store_true",
                        help="print the group letters with each group function's docstring first line, then exit")
    args = parser.parse_args(argv)
    if args.list:
        list_groups()
        return 0
    letters = group_letters()
    wanted = [letter.upper() for letter in args.group]
    unknown = sorted(set(wanted) - set(letters))
    if unknown:
        print(f"unknown group(s) {unknown}; valid letters: {' '.join(letters)}", file=sys.stderr)
        return 2

    os.makedirs(WORK, exist_ok=True)
    bigfx = None
    for letter, fn in GROUP_RUNS:
        if wanted and letter not in wanted:
            continue
        # A group that dies part way, such as a status-page request that stalls
        # past its timeout, is recorded as that group's failure: the remaining
        # groups still run and the summary still prints, and the run stays red.
        try:
            if fn is group_b:
                bigfx = group_b()
            elif fn is group_d:
                group_d(bigfx)
            else:
                fn()
        except Exception as error:
            record(letter, f"{fn.__name__}.crashed", "FAIL", f"{type(error).__name__}: {error}"[:200])
    ok, detail = host_window_summary()
    record("W", "W1.every-non-overview-response-fits-host-window", "PASS" if ok else "FAIL", detail)
    print()
    npass = sum(1 for r in RESULTS if r[2] == "PASS")
    nchar = sum(1 for r in RESULTS if r[2] == "CHAR")
    nfail = sum(1 for r in RESULTS if r[2] == "FAIL")

    # Documentation binding. README.md, README.zh-CN.md and this suite's own
    # README all advertise the scenario count to downstream verifiers, and all
    # three had drifted to a stale 22. The run is the authority, so it enforces
    # them. Kept out of RESULTS: the published number counts safety scenarios,
    # and counting a documentation check among them would make it self-describing.
    doc_drift = []
    if wanted:
        print("SKIP [docs] published-scenario-count-matches-this-run | partial run (--group); "
              "the binding needs the complete run")
    else:
        doc_drift = verify_published_scenario_count(len(RESULTS))
        print(("PASS " if not doc_drift else "FAIL ")
              + "[docs] published-scenario-count-matches-this-run | "
              + ("; ".join(doc_drift) if doc_drift else str(len(RESULTS))))

    print(f"SCENARIOS: {npass} PASS, {nchar} CHARACTERIZED, {nfail} FAIL")
    for grp, name, st, d in RESULTS:
        if st != "PASS":
            print(f"  {st} [{grp}] {name} | {d[:220]}")
    for drift in doc_drift:
        print(f"  FAIL [docs] {drift}")
    if not _KEEP_WORK:
        shutil.rmtree(WORK, ignore_errors=True)
    return 1 if (nfail or doc_drift) else 0


if __name__ == "__main__":
    sys.exit(main())

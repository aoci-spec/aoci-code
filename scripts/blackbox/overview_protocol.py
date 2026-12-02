"""Shared Overview delivery, formal Entry parsing, probe, and attestation helpers.

Used by both mcp_conformance.py and realrepo.py so there is one parser for
delivered Overview bodies and one protocol client for chunk chains, probes,
deltas, and attestations. Entries are always parsed strictly from the delivered
Overview body, never by reading aoci.code.txt on disk.

Section header, Entry line, duplicate-#, truncated-root, and database://
parsing rules mirror internal/index/parser.go and internal/cognition/objects.go.
"""
import hashlib
import json
import re
import time

OVERVIEW_CHUNK_MARKER = "<<<AOCI_OVERVIEW_CHUNK_BODY/v1>>>"
OVERVIEW_BODY_BEGIN = "<<<AOCI_OVERVIEW_BODY_BEGIN"
OVERVIEW_BODY_END = "<<<AOCI_OVERVIEW_BODY_END"
NEUTRAL_ROOT = "/<repository>"
COGNITION_STATE_V2 = "cognition-state/v2"

# Mirror internal/cognition/objects.go:13-14.
_DB_SECTION_RE = re.compile(r"^===(.*?)/(database://[^\s=]+/)===\s*$")
_DB_NAME_RE = re.compile(r"^[A-Za-z_][A-Za-z0-9_$-]*$")

# Mirror internal/index/parser.go:50-71.
_DIR_HEADER_RE = re.compile(r"^===(.*?)((?:[A-Za-z]:)?/[^\s=(（]+)(.*)===\s*$")
_SEP_HEADER_RE = re.compile(r"^={3,}.*={3,}\s*$")
_SECOND_PATH_START_RE = re.compile(r"\s(?:[A-Za-z]:)?/")
_LEGACY_ENTRY_RE = re.compile(r"^([^\[\s][^\[]*?)\[([^\]]*)\]:\s?(.*)$")
_EXTENDED_ENTRY_RE = re.compile(r"^(\S.*?)\[([^\[\]]*)\]:\s?(F:.*)$")


def parse_kv(text):
    """Parse key: value lines from Overview metadata or attestation responses."""
    out = {}
    for ln in (text or "").splitlines():
        m = re.match(r"^([a-z_0-9.]+):\s*(.*)$", ln.strip())
        if not m:
            continue
        k, v = m.group(1), m.group(2)
        if v in ("true", "false"):
            out[k] = (v == "true")
        elif re.fullmatch(r"-?\d+", v):
            out[k] = int(v)
        else:
            out[k] = v
    return out


def parse_cognition_state_v2(meta):
    """Extract cognition_state_v2 as a dict from chunk JSON or kv metadata."""
    raw = (meta or {}).get("cognition_state_v2")
    if isinstance(raw, dict):
        return raw
    if isinstance(raw, str) and raw.startswith("{"):
        try:
            parsed = json.loads(raw)
            if isinstance(parsed, dict):
                return parsed
        except ValueError:
            pass
    return None


def parse_overview_response(text):
    """Split an Overview response into (meta_dict, body_or_None).

    Supports:
    - chunked responses (JSON metadata + OVERVIEW_CHUNK_MARKER + chunk body);
    - single-shot full/delta responses (kv metadata + framed BEGIN..END body);
    - empty-delta or attestation-only responses (kv metadata, body=None).
    """
    if OVERVIEW_CHUNK_MARKER in text:
        head, body = text.split(OVERVIEW_CHUNK_MARKER + "\n", 1)
        return json.loads(head[head.index("{"):head.rindex("}") + 1]), body
    begin = text.find(OVERVIEW_BODY_BEGIN)
    end = text.find(OVERVIEW_BODY_END, begin) if begin >= 0 else -1
    if begin < 0 or end < 0:
        return parse_kv(text), None
    stop = text.find("\n", end)
    stop = len(text) if stop < 0 else stop + 1
    return parse_kv(text[:begin] + text[stop:]), text[begin:stop]


def parse_ordinals(raw):
    """Normalize challenge or delta ordinals from list, int, or CSV string."""
    if raw is None or raw == "" or raw == "-":
        return []
    if isinstance(raw, int):
        return [raw]
    if isinstance(raw, list):
        return [int(x) for x in raw]
    return [int(x) for x in str(raw).split(",") if x.strip() and x.strip() != "-"]


def _normalize_root(path_str):
    """Mirror internal/index/parser.go normalizeRootPath."""
    s = path_str.replace("\\", "/").rstrip("/")
    if len(s) >= 2 and s[1] == ":" and "a" <= s[0] <= "z":
        s = s[0].upper() + s[1:]
    return s


def _rel_under(path_str, base):
    """Mirror internal/index/parser.go relUnder."""
    if not base:
        return None
    if path_str == base:
        return ""
    if path_str.startswith(base + "/"):
        return path_str[len(base) + 1:]
    return None


def _common_dir_prefix(paths):
    """Mirror internal/index/parser.go commonDirPrefixOf."""
    normed = [_normalize_root(p) for p in paths if p]
    if not normed:
        return ""
    split_parts = [p.split("/") for p in normed]
    common = split_parts[0]
    for parts in split_parts[1:]:
        n = min(len(common), len(parts))
        i = 0
        while i < n and common[i] == parts[i]:
            i += 1
        common = common[:i]
        if not common:
            return ""
    prefix = "/".join(common).rstrip("/")
    # Do not collapse to bare "/" as a valid repository root prefix.
    return "" if prefix == "" else prefix


def match_database_header(line):
    """Mirror internal/cognition/objects.go parseDatabaseVolume section header."""
    m = _DB_SECTION_RE.match(line.strip())
    if not m:
        return None
    ns = m.group(2).rstrip("/")
    parts = ns[len("database://"):].split("/")
    if len(parts) != 2 or not _DB_NAME_RE.match(parts[0]) or not _DB_NAME_RE.match(parts[1]):
        return None
    return ns


def match_dir_header(line):
    """Mirror internal/index/parser.go matchDirHeader.

    Returns (name, legacy_path, abs_path) or None.
    """
    m = _DIR_HEADER_RE.match(line)
    if not m:
        return None
    legacy_path = m.group(2).strip()
    abs_path = legacy_path
    rest = m.group(3)
    note_like = m.group(2).endswith("/") and rest != "" and rest[0] in (" ", "\t")
    if rest.endswith("/") and not note_like and not _SECOND_PATH_START_RE.search(rest):
        abs_path = m.group(2) + rest
    return m.group(1).strip(), legacy_path, abs_path


def _match_entry_line(line):
    """Mirror internal/index/parser.go matchEntryLine."""
    m = _LEGACY_ENTRY_RE.match(line)
    if not m:
        m = _EXTENDED_ENTRY_RE.match(line)
    if not m:
        return None
    name = m.group(1).strip()
    if not name:
        return None
    return name, m.group(2), m.group(3)


def _extract_core_f(rest):
    """Mirror internal/index/parser.go splitFRAS for the F field."""
    for seg in rest.split(" | "):
        s = seg.strip()
        if s.startswith("F:"):
            return s[2:].strip()
    return ""


def _old_writer_readings(code_sections):
    """Mirror internal/index/parser.go oldWriterReadings (text-only truncated root)."""
    if not code_sections:
        return None
    first = code_sections[0]
    prefix = _common_dir_prefix([s["legacy_path"] for s in code_sections])
    if not prefix:
        return None
    out = {}
    full_spelled = False
    for idx, sec in enumerate(code_sections):
        eff = _normalize_root(sec["abs_path"])
        if idx == 0:
            if _normalize_root(sec["legacy_path"]) != prefix or eff == prefix:
                return None
            out[idx] = ""
            full_spelled = True
            continue
        rel = _rel_under(eff, prefix)
        if rel is None or rel == "":
            return None
        out[idx] = rel
    return out if full_spelled else None


def _parse_sections(body):
    """Parse delivered Overview body into ordered code/database sections with entries."""
    normalized = (body or "").lstrip("\ufeff").replace("\r\n", "\n")
    sections = []
    cur = None
    for raw_line in normalized.split("\n"):
        line = raw_line.rstrip("\r")
        trimmed = line.strip()
        if not trimmed:
            continue
        if _SEP_HEADER_RE.match(line) or _DIR_HEADER_RE.match(line):
            db_ns = match_database_header(line)
            if db_ns is not None:
                cur = {"kind": "database", "legacy_path": db_ns, "abs_path": db_ns, "entries": []}
                sections.append(cur)
                continue
            # A header carrying "database://" that failed strict databaseSectionPattern
            # is an invalid database header, not a filesystem directory header.
            if "database://" in line:
                cur = None
                continue
            dh = match_dir_header(line)
            if dh is not None:
                _, legacy_path, abs_path = dh
                cur = {"kind": "code", "legacy_path": legacy_path, "abs_path": abs_path, "entries": []}
                sections.append(cur)
            else:
                cur = None
            continue
        if cur is None:
            continue
        if trimmed.startswith("<<<") or trimmed.startswith("──") or trimmed.startswith("AOCI Cognition Asset:"):
            continue
        matched = _match_entry_line(line)
        if not matched:
            continue
        name, tag, rest = matched
        core_f = _extract_core_f(rest)
        if not core_f and "F:" not in rest:
            continue
        if cur["kind"] == "database" and not _DB_NAME_RE.match(name):
            continue
        # Mirror parser.go:307-321: duplicate #-prefixed entries in the same section
        # keep only the last copy (earlier copies were historical comment lines).
        if cur["kind"] == "code" and name.startswith("#"):
            cur["entries"] = [e for e in cur["entries"] if e[0] != name]
        cur["entries"].append((name, tag, core_f))
    return sections


def _resolve_code_section_rels(code_sections, code_root=None):
    """Resolve relative directory paths for non-neutral code sections and return (rel_map, detected_root)."""
    rels = {}
    non_neutral = []
    for idx, sec in enumerate(code_sections):
        norm = _normalize_root(sec["abs_path"])
        if norm == NEUTRAL_ROOT or norm.startswith(NEUTRAL_ROOT + "/"):
            rels[idx] = norm[len(NEUTRAL_ROOT):].strip("/")
        else:
            non_neutral.append((idx, sec))

    if not non_neutral:
        return rels, None

    norm_hint = _normalize_root(code_root) if code_root else ""
    unresolved = []
    for idx, sec in non_neutral:
        if norm_hint:
            rel = _rel_under(_normalize_root(sec["abs_path"]), norm_hint)
            if rel is not None:
                rels[idx] = rel
                continue
        unresolved.append((idx, sec))

    detected_root = norm_hint or None
    if not unresolved:
        return rels, detected_root

    unres_secs = [sec for _, sec in unresolved]
    ow = _old_writer_readings(unres_secs)
    if ow is not None:
        detected_root = _common_dir_prefix([s["legacy_path"] for s in unres_secs]) or detected_root
        for local_i, (orig_idx, _) in enumerate(unresolved):
            rels[orig_idx] = ow[local_i]
        return rels, detected_root

    prefix = _common_dir_prefix([s["abs_path"] for s in unres_secs])
    if prefix:
        detected_root = prefix
        for orig_idx, sec in unresolved:
            rel = _rel_under(_normalize_root(sec["abs_path"]), prefix)
            rels[orig_idx] = rel if rel is not None else _normalize_root(sec["abs_path"]).strip("/")
    else:
        for orig_idx, sec in unresolved:
            rels[orig_idx] = _normalize_root(sec["abs_path"]).strip("/")
    return rels, detected_root


def extract_recorded_root(body):
    """Return the recorded historical root prefix from a delivered full Overview body, or None."""
    sections = _parse_sections(body)
    code_sections = [s for s in sections if s["kind"] == "code"]
    _, detected_root = _resolve_code_section_rels(code_sections)
    return detected_root


def parse_entry_sequence(body, code_root=None):
    """Parse the formal Entry sequence as [(identity, tag, core_f), ...] from a
    delivered Overview body (never reading files on disk).

    Mirrors internal/index/parser.go and internal/cognition/objects.go:
    - Code sections support neutral /<repository>, recorded roots, annotated
      headers (e.g. "===Section /path/ (note)==="), truncated legacy roots,
      bracketed filenames, and duplicate #-prefixed entries (last copy wins).
    - Database sections preserve canonical database://<source>/<ns>/<table>.
    """
    sections = _parse_sections(body)
    code_sections = [s for s in sections if s["kind"] == "code"]
    code_rels, _ = _resolve_code_section_rels(code_sections, code_root=code_root)

    seq = []
    code_idx = 0
    for sec in sections:
        if sec["kind"] == "database":
            ns = sec["abs_path"].rstrip("/")
            for name, tag, core_f in sec["entries"]:
                seq.append((f"{ns}/{name}", tag, core_f))
            continue
        rel_dir = code_rels.get(code_idx, "")
        code_idx += 1
        for name, tag, core_f in sec["entries"]:
            rel_path = f"{rel_dir}/{name}" if rel_dir else name
            seq.append((rel_path, tag, core_f))
    return seq


def build_confirmation(meta0):
    """Build host_delivery_confirmation from the first chunk or single metadata."""
    return {
        "version": "overview-delivery-receipt/v1",
        "body_sha256": meta0["body_sha256"],
        "body_bytes": meta0["body_utf8_bytes"],
        "end_marker_observed": True,
    }


def build_attestation(meta_last, meta0, answers, mastery=90):
    """Build model-cognition-attestation/v1 from final/first metadata and answers."""
    reported_entries = meta0.get("entry_count")
    if reported_entries is None:
        reported_entries = meta0.get("scope_object_count", meta_last.get("challenge_entry_count", 0))
    return {
        "version": "model-cognition-attestation/v1",
        "index_sha256": meta_last["challenge_index_sha256"],
        "entry_sequence_sha256": meta_last["challenge_entry_sequence_sha256"],
        "entry_count": meta_last["challenge_entry_count"],
        "challenge_digest": meta_last["challenge_digest"],
        "reported_entry_count": reported_entries,
        "reported_estimated_tokens": meta0.get("estimated_tokens", 0),
        "coverage_percent": 100,
        "system_mastery_percent": mastery,
        "confidence_percent": 90,
        "truncation_detected": False,
        "unseen_sections": [],
        "uncertainty_reasons": [],
        "challenge_answers": answers,
    }


def answers_from_sequence(ordinals, entry_seq, wreck_f=(), wreck_ident=(), bare=False):
    """Answer Challenge or probe ordinals strictly from an in-memory Entry sequence."""
    answers = []
    for i, o in enumerate(ordinals):
        if o < 1 or o > len(entry_seq):
            raise IndexError(f"ordinal {o} out of range for delivered sequence of {len(entry_seq)} entries")
        ident, tag, core_f = entry_seq[o - 1]
        if bare:
            ident = "not-a-directory/" + ident.rsplit("/", 1)[-1]
        if i in wreck_ident:
            ident = "internal/definitely/not/this.go"
        if i in wreck_f:
            core_f = "totally wrong responsibility"
        answers.append({"ordinal": o, "object_identity": ident, "tag": tag, "core_f": core_f})
    return answers


def answers_from_delta(ordinals, delta_body, meta0, prior_seq=None, code_root=None):
    """Answer delta Challenge ordinals from the delivered delta body (plus prior
    remembered sequence and recorded code_root if needed). Never reads disk."""
    delta_entries = parse_entry_sequence(delta_body, code_root=code_root)
    delivered_ordinals = sorted(
        set(parse_ordinals(meta0.get("delta_changed_ordinals")))
        | set(parse_ordinals(meta0.get("delta_added_ordinals")))
    )
    by_ordinal = {}
    if len(delivered_ordinals) == len(delta_entries):
        for o, entry in zip(delivered_ordinals, delta_entries):
            by_ordinal[o] = entry
    answers = []
    for o in ordinals:
        if o in by_ordinal:
            ident, tag, core_f = by_ordinal[o]
        elif prior_seq and 1 <= o <= len(prior_seq):
            ident, tag, core_f = prior_seq[o - 1]
        else:
            raise IndexError(f"delta ordinal {o} not found in delivered delta entries ({len(delta_entries)})")
        answers.append({"ordinal": o, "object_identity": ident, "tag": tag, "core_f": core_f})
    return answers


def deliver_overview_chain(call_fn, initial_args, continuation_base_args=None):
    """Deliver a complete or delta aoci_overview response, following next_cursor
    one chunk per tool call until completed=true.

    `call_fn(tool, args)` returns the raw response text string.
    Returns a dict with metadata, concatenated body, timings, byte stats, and
    any integrity errors.
    """
    cont_base = dict(continuation_base_args or {})
    t_total = time.perf_counter()
    chunk_bytes = []
    chunk_seconds = []
    chunks = []
    errors = []
    seen_cursors = set()
    declared_count = None
    seen_indices = set()

    args = dict(initial_args)
    while True:
        t0 = time.perf_counter()
        text = call_fn("aoci_overview", args)
        spent = time.perf_counter() - t0
        chunk_bytes.append(len(text.encode("utf-8")))
        chunk_seconds.append(spent)

        meta, body = parse_overview_response(text)
        mode = meta.get("delivery_mode") or ""
        is_chunked = OVERVIEW_CHUNK_MARKER in text

        if not is_chunked:
            chunks.append((meta, body))
            if meta.get("completed") is not True:
                errors.append(f"single overview response did not complete (delivery_mode={mode!r})")
            if body is not None and meta.get("body_sha256"):
                got_sha = hashlib.sha256(body.encode("utf-8")).hexdigest()
                if got_sha != meta["body_sha256"]:
                    errors.append(f"body_sha256 mismatch: got={got_sha[:12]} want={meta['body_sha256'][:12]}")
                if meta.get("body_utf8_bytes") is not None and len(body.encode("utf-8")) != meta["body_utf8_bytes"]:
                    errors.append(f"body_utf8_bytes mismatch: got={len(body.encode('utf-8'))} want={meta['body_utf8_bytes']}")
            break

        if body is None:
            errors.append("chunked overview response missing body")
            break
        cc = meta.get("chunk_count")
        if type(cc) is not int or cc < 1:
            errors.append(f"invalid chunk_count: {cc!r}")
            break
        if declared_count is None:
            declared_count = cc
        elif cc != declared_count:
            errors.append(f"chunk_count changed mid-chain: {declared_count} -> {cc}")
            break

        idx = meta.get("chunk_index")
        if idx in seen_indices:
            errors.append(f"duplicate chunk_index {idx}")
            break
        seen_indices.add(idx)

        got_chunk_sha = hashlib.sha256(body.encode("utf-8")).hexdigest()
        if meta.get("chunk_sha256") and got_chunk_sha != meta["chunk_sha256"]:
            errors.append(f"chunk {len(chunks) + 1} sha256 mismatch")

        chunks.append((meta, body))

        if meta.get("completed") is True:
            if len(chunks) != declared_count:
                errors.append(f"overview completed at chunk {len(chunks)} of {declared_count}")
            break
        cursor = meta.get("next_cursor")
        if not isinstance(cursor, str) or not cursor:
            errors.append(f"chunk {len(chunks)} incomplete without next_cursor")
            break
        if cursor in seen_cursors:
            errors.append(f"duplicate continuation cursor at chunk {len(chunks)}")
            break
        if len(chunks) >= declared_count:
            errors.append(f"overview did not complete within declared chunk_count={declared_count}")
            break
        seen_cursors.add(cursor)
        args = dict(cont_base)
        args["cursor"] = cursor

    total_seconds = round(time.perf_counter() - t_total, 3)
    meta0 = chunks[0][0] if chunks else {}
    meta_last = chunks[-1][0] if chunks else {}
    is_chunked_chain = len(chunks) > 0 and meta0.get("chunk_count") is not None
    whole_body = "".join(b for _, b in chunks if b is not None) if any(b is not None for _, b in chunks) else None

    if is_chunked_chain and whole_body is not None:
        if meta0.get("body_sha256"):
            got_sha = hashlib.sha256(whole_body.encode("utf-8")).hexdigest()
            if got_sha != meta0["body_sha256"]:
                errors.append(f"concatenated body_sha256 mismatch: got={got_sha[:12]} want={meta0['body_sha256'][:12]}")
        if meta0.get("body_utf8_bytes") is not None and len(whole_body.encode("utf-8")) != meta0["body_utf8_bytes"]:
            errors.append(f"concatenated body_utf8_bytes mismatch: got={len(whole_body.encode('utf-8'))} want={meta0['body_utf8_bytes']}")
        if meta_last.get("completed_marker") is not True:
            errors.append("final chunk missing completed_marker=true")
        if meta0.get("delivery_mode") == "chunked_full" and meta0.get("entry_count", 0) > 0:
            if chunks[0][0].get("first_entry_ordinal") != 1:
                errors.append(f"first chunk first_entry_ordinal={chunks[0][0].get('first_entry_ordinal')} != 1")
            if meta_last.get("last_entry_ordinal") != meta0.get("entry_count"):
                errors.append(f"last chunk last_entry_ordinal={meta_last.get('last_entry_ordinal')} != entry_count={meta0.get('entry_count')}")
            for i in range(1, len(chunks)):
                prev_last = chunks[i - 1][0].get("last_entry_ordinal")
                curr_first = chunks[i][0].get("first_entry_ordinal")
                if prev_last is not None and curr_first is not None and curr_first != prev_last + 1:
                    errors.append(f"ordinal gap between chunk {i} ({prev_last}) and {i + 1} ({curr_first})")

    return {
        "delivery_mode": meta0.get("delivery_mode"),
        "scope_identity": meta0.get("index_sha256"),
        "entry_count": meta0.get("entry_count", meta0.get("scope_object_count", 0)),
        "chunk_count": len(chunks),
        "chunk_bytes_max": max(chunk_bytes) if chunk_bytes else 0,
        "chunk_bytes_avg": (sum(chunk_bytes) // len(chunk_bytes)) if chunk_bytes else 0,
        "chunk_seconds_max": round(max(chunk_seconds), 3) if chunk_seconds else 0.0,
        "total_seconds": total_seconds,
        "body_utf8_bytes": len(whole_body.encode("utf-8")) if whole_body is not None else 0,
        "meta0": meta0,
        "meta_last": meta_last,
        "body": whole_body,
        "errors": errors,
    }


def run_probe(call_fn, remembered_seq):
    """Run the two-question cognition probe, answering strictly from remembered_seq."""
    t0 = time.perf_counter()
    raw_issue = call_fn("aoci_overview", {"check_only": True, "probe": True})
    try:
        issued_doc = json.loads(raw_issue)
    except ValueError as exc:
        return {
            "issued": False,
            "passed": False,
            "result": "invalid_json",
            "ordinals": [],
            "unanswered_ordinals": [],
            "seconds": round(time.perf_counter() - t0, 3),
            "error": str(exc),
        }
    probe = issued_doc.get("cognition_probe") or {}
    ordinals = parse_ordinals(probe.get("ordinals"))
    digest = probe.get("digest")
    if probe.get("version") != "cognition-probe/v1" or not ordinals or not digest:
        return {
            "issued": False,
            "passed": False,
            "result": "not_issued",
            "ordinals": ordinals,
            "unanswered_ordinals": [],
            "seconds": round(time.perf_counter() - t0, 3),
        }

    answers = []
    unanswered = []
    for o in ordinals:
        if 1 <= o <= len(remembered_seq):
            ident, tag, core_f = remembered_seq[o - 1]
            answers.append({"ordinal": o, "object_identity": ident, "tag": tag, "core_f": core_f})
        else:
            unanswered.append(o)
            answers.append({"ordinal": o, "object_identity": "", "tag": "", "core_f": ""})

    raw_grade = call_fn(
        "aoci_overview",
        {
            "check_only": True,
            "probe_answers": {
                "version": "cognition-probe/v1",
                "digest": digest,
                "answers": answers,
            },
        },
    )
    elapsed = round(time.perf_counter() - t0, 3)
    try:
        graded_doc = json.loads(raw_grade)
    except ValueError as exc:
        return {
            "issued": True,
            "passed": False,
            "result": "invalid_json",
            "ordinals": ordinals,
            "unanswered_ordinals": unanswered,
            "seconds": elapsed,
            "error": str(exc),
        }
    pr = graded_doc.get("probe_result") or {}
    res = pr.get("result")
    return {
        "issued": True,
        "passed": res == "pass",
        "result": res,
        "ordinals": ordinals,
        "unanswered_ordinals": unanswered,
        "seconds": elapsed,
    }


def attest_overview(call_fn, delivery, answers, cognition_state_version=COGNITION_STATE_V2, mastery=90):
    """Submit host_delivery_confirmation + model_cognition_attestation and parse results."""
    meta0 = delivery["meta0"]
    meta_last = delivery["meta_last"]
    req = {
        "model_cognition_attestation": build_attestation(meta_last, meta0, answers, mastery=mastery),
    }
    if meta0.get("body_sha256") and meta0.get("body_utf8_bytes") is not None:
        req["host_delivery_confirmation"] = build_confirmation(meta0)
    if cognition_state_version:
        req["cognition_state_version"] = cognition_state_version
    t0 = time.perf_counter()
    raw = call_fn("aoci_overview", req)
    elapsed = round(time.perf_counter() - t0, 3)
    kv = parse_kv(raw)
    v2 = parse_cognition_state_v2(kv)
    model_att = kv.get("model_attestation")
    return {
        "model_attestation": model_att,
        "challenge_passed": model_att == "pass",
        "cognition_level": kv.get("cognition_level"),
        "cognition_level_state": kv.get("cognition_level_state"),
        "model_full_cognition_reliable": kv.get("model_full_cognition_reliable"),
        "cognition_state_v2": v2,
        "attest_seconds": elapsed,
    }

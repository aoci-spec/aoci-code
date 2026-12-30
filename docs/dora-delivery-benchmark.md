# DORA Delivery Baseline and Controlled A/B Benchmark

> English edition · [中文版](dora-delivery-benchmark.zh-CN.md)

AOCI-CODE is designed to keep repository-level architecture, cross-module relationships (`R`), and non-inferable safety constraints (`S`) aligned with source code and database schemas across coding-agent sessions. Evaluating whether that cognition layer actually improves software delivery requires objective engineering metrics rather than subjective model grading.

This document applies the **Google DORA** software delivery framework (throughput + stability: Deployment Frequency, Lead Time for Changes, Change Fail Rate, Rework Rate, and Recovery Readiness) in two ways:

1. **Internal delivery baseline of `aoci-code` itself** — verifying the engineering discipline of this repository over its public `v0.2.0` release line.
2. **Controlled real-repository A/B experiments (`With AOCI` vs. `Without AOCI`)** — measuring task-level delivery outcomes on an open-source enterprise Java codebase (`RuoYi-Vue-Plus v6.1.0`) using 100% deterministic, zero-LLM-judge collection via `scripts/blackbox/hosttest.py`.

---

## 1. Why Google DORA Fits an AI Cognition Layer

A recurring finding in DORA's research on AI-assisted engineering is that introducing coding assistants in isolation often accelerates local code generation while putting downward pressure on **delivery stability** (higher change failure rates and rework) when agents lack reliable system-wide context.

In practice, the most expensive defects in real repositories are rarely syntax errors; they are **missed cross-module invariants** — cache eviction contracts, transaction boundaries, AOP proxy semantics, permission bypass edge cases, or undocumented schema couplings — that cause rework rounds or silently pass unit tests only to fail in production.

Measuring AOCI-CODE against DORA keeps every claim anchored to observable outcomes:
- **Throughput**: end-to-end task lead time (explicitly including AOCI's full overview load and post-task index maintenance) and pure exploration/coding/verification time.
- **Stability**: first-pass build/test success, change fail rate, rework rounds, blast-radius diff footprint, and post-run code audits for hidden invariant regressions.

---

## 2. Internal Delivery Baseline (`aoci-code`, `v0.2.0` .. `77c724b`)

The table below was measured directly from `aoci-code`'s public Git history, GitHub Actions runs, signed release history, and `scripts/blackbox/ladder.json` over the 16.7-day `v0.2.0` public release line (**174 first-parent commits**, **59 pushes to `main`**, **7 signed releases `v0.2.0..v0.2.6`**):

| DORA Dimension | Measured Value (`v0.2.0` .. `77c724b`) | DORA Tier Reference | Notes |
| --- | --- | --- | --- |
| **Deployment / Release Frequency** | 7 signed releases in 16.7 days (median interval **0.7 days**, mean **1.6 days**) | **Elite** (on-demand / multiple per week) | Every tag ships 16 signed assets (6 archives, 6 SBOMs, checksums, Sigstore signature & SLSA provenance). |
| **Lead Time for Changes (PRs)** | All 17 landed PRs: median **37.5 h**, P90 **2.5 days**; recent 5 interactive PRs (`#278/#280/#281/#282/#287`): median **2.4 h** | **High** overall / **Elite** recent | Includes full local `make verify` + AOCI index alignment + cloud multi-OS CI gates. |
| **Change Fail Rate (Main CI)** | `fast-ci`: **0 / 59 (0.0%)** (`118 / 118` across `main` & `v0.2.0-line`); `full-confidence`: **4 / 55 (7.3%)**; unique `main` pushes with any failure: **4 / 59 (6.8%)**; last 7 days: **0.0%** | **Elite** (<= 15%) | All 4 failures were cross-OS/environment blind spots (2 Windows NTFS/path semantics, 2 Linux CI runs without a MongoDB URI). |
| **Rework / Rollback Rate** | Published releases requiring rollback or hotfix: **0 / 7 (0.0%)**; `main` pushes requiring CI follow-up fixes: **4 / 59 (6.8%)** | **Elite** | Zero broken release tags across `v0.2.0..v0.2.6`. |
| **Recovery & Upgrade Readiness** | `release-rehearsal`: **7 / 7**; `signed-release` dry-run: **7 / 7**; `mcp_upgrade.py` across `v0.2.5..v0.2.6`: **160 / 160 PASS**; test ladder: **22 / 25** current (3 weekly/external-runner contracts overdue) | **High / Elite** | Upgrade axis proves backward/forward compatibility across released binaries before and after every tag. |

---

## 3. Controlled Real-Repository A/B Benchmark (`With AOCI` vs. `Without AOCI`)

### 3.1 Experimental Design and Fairness Controls

- **Target repository**: Public open-source **RuoYi-Vue-Plus `v6.1.0`** (commit `835246eb`, Spring Boot 4.1 / JDK 21 multi-module Java backend). The Treatment baseline holds an aligned AOCI Volumes v1 index of **1,058 Entries** (`976` Code Entries + `82` Database Entries, ~145k estimated tokens, 13 chunks at `chunk_tokens=12000`).
- **Strict variable control**:
  - Identical base commit (`835246eb`) prepared via `scripts/blackbox/hosttest.py prepare` (`--scenario=day2` for Treatment; `--scenario=control` with all AOCI assets and configs stripped for Control).
  - Identical host runtime (`Antigravity CLI 1.6.6`), identical model (`gemini-4-carbon-medium`), identical permissions, and identical task sheets & Docker Maven (`maven:3.9-eclipse-temurin-21`) verification commands.
  - Every run executes in a **fresh, zero-memory session** sequentially (avoiding CPU/Docker contention); Task 2 reversed the run order (Control first, Treatment second) to guard against ordering bias.
- **Zero LLM-as-a-judge**:
  - Every summary is collected with `hosttest.py collect --strict` (zero writes to `--repo`, read-only `git diff` against prepared `git_head`, Ledger latency sums, and timestamp/counter consistency checks) and compared via `hosttest.py compare-ab`.
  - All 6 produced workspaces were independently re-verified via Docker Maven unit test execution (`6/6 PASS`) plus manual production-code diff inspection.

### 3.2 Three-Task Matrix Summary (6 Independent Sessions)

| Task & Scenario Profile | Metric | Treatment (`With AOCI`) | Control (`Without AOCI`) | Delta (`T - C`) / Audit Finding |
| --- | --- | ---: | ---: | --- |
| **Task 1: Cross-Module Dict Batch Query & Write**<br>(Single cold-start task across `ruoyi-common-core` + `ruoyi-system` + offline JUnit 5/Mockito tests) | End-to-end lead time<br>Pure dev + verify time (excl. AOCI load/close)<br>Code/test rework rounds (excl. shared CLI flag)<br>Business diff footprint<br>AOCI tool runtime (Ledger) | `1021 s`<br>**`446 s`**<br>**`0`**<br>`6` files (`+503/-6`)<br>`2.42 s` | `1051 s`<br>`890 s`<br>`2`<br>`8` files (`+679/-6`)<br>`0.00 s` | Lead time **`-30 s`**, pure dev **`-50%`**<br>Rework **`0 vs 2`**, **`-176`** lines |
| **Task 2: Two-Stage Config + Dept Batch**<br>(Fully specified blueprint: task sheet explicitly named every target class and cache key) | End-to-end lead time<br>Pure dev + verify time<br>Code/test rework rounds<br>Business diff footprint<br>AOCI tool runtime (Ledger) | `1162 s`<br>**`585 s`**<br>**`0`** (`first_pass=true`)<br>`9` files (`+790/-0`)<br>`2.30 s` | `763 s`<br>`618 s`<br>`0` (`first_pass=true`)<br>`9` files (`+788/-0`)<br>`0.00 s` | Both passed first try with 0 rework; Treatment paid ~6.5 min fixed cold-start overview + maintenance cost |
| **Task 3: Security Audit Remediation**<br>(Realistic PM/audit ticket: role clone, revoke all role users, harden 3 single-delete holes — **zero internal class, cache key, or event names given**) | End-to-end lead time<br>Pure dev + verify time<br>Code/test rework rounds<br>Business diff footprint<br>AOCI tool runtime (Ledger)<br>**Code-audit production risks** | `1197 s`<br>**`660 s`**<br>`1` (test assertion only)<br>`7` files (`+857/-2`)<br>`2.39 s`<br>**`0`** | `986 s`<br>`925 s`<br>`1` (test compile error)<br>`7` files (`+998/-1`)<br>`0.00 s`<br>**`2` real risks** | Pure dev **`-29%`**, **`-141`** lines<br>Treatment prevented multi-value `roleKey` superadmin bypass & avoided global cache wipe |
| **Aggregate (3 Tasks, 6 Sessions)** | **Total code/test rework rounds**<br>**Total pure dev + verify time**<br>**Mean end-to-end lead time (cold start)**<br>**Total business lines added**<br>**Mean AOCI tool runtime**<br>**Production invariant defects found** | **`1`**<br>**`1691 s`** (`28.2 m`)<br>`1127 s`<br>**`2150`**<br>`2.37 s`<br>**`0`** | `3`<br>`2433 s` (`40.6 m`)<br>`933 s`<br>`2465`<br>`0.00 s`<br>**`2`** | Rework **`-66.7%`**<br>Pure dev **`-30.5%`**<br>Footprint **`-12.8%`**<br>All 3 Treatment runs: `10/10` Challenge & aligned |

### 3.3 Key Findings

1. **Passing tests do not guarantee absence of production risks — `S` constraints caught two real invariant regressions in Task 3**:
   - **Superadmin role-key bypass prevented**: `SysRoleServiceImpl.java`'s `S` field explicitly documents that `roleKey` supports comma-separated multi-values (`roleKey可逗号分隔多个`). Treatment implemented `hasSuperAdminRoleKey(...)` splitting on commas so values such as `"ops,superadmin"` cannot bypass superadmin protection during role cloning or revocation. Control checked only exact string equality (`StringUtils.equals(SUPER_ADMIN_ROLE_KEY, ...)`), leaving multi-value bypass open.
   - **Global cache-avalanche avoided**: `SysUserServiceImpl.java`'s `S` field records the existing cache policy (`sys_user_name` is never globally evicted; `sys_nickname` is evicted per user on update). Treatment respected that boundary. Control defensively added `@CacheEvict(cacheNames = CacheNames.SYS_USER_NAME, allEntries = true)` and `@CacheEvict(cacheNames = CacheNames.SYS_NICKNAME, allEntries = true)` to `deleteUserByIds`, which would flush every user's cached username and nickname across the entire system on any batch user deletion.
2. **Upfront `S` constraints directly cut exploration and test rework**:
   - Across Tasks 1 and 3, AOCI's `S` fields surfaced `MapstructUtils`/`CacheUtils` static one-time Spring bean binding, `DataBaseHelper` static `DynamicRoutingDataSource` initialization, `TableInfoHelper.initTableInfo` requirements for MyBatis-Plus `lambda()`, and `OnlineUserCleanEvent` `AFTER_COMMIT` timing — cutting pure exploration/coding/verification time by **30.5%** overall and code/test rework rounds by **66.7%**.
3. **Honest ROI Boundary (Cold-Start Break-Even)**:
   - AOCI's own server execution averaged only **`2.37 s`** per run. The remaining ~6 minutes of Treatment overhead came from single-task cold start: streaming 13 chunks (~145k tokens) of the Whole-Index (~4–5 min, compounded on hosts that spill large tool outputs to files requiring 13 extra file reads) plus authoring incremental Entry updates at close-out (~2 min).
   - **When AOCI does NOT save wall-clock time**: a single, short, fully specified task where every class name and cache key is already handed to the agent (Task 2).
   - **When AOCI pays off decisively**: cross-module tasks with hidden architecture/security invariants (Tasks 1 and 3), and multi-task Day-2 sessions where one Whole-Index load is amortized across several tasks (or refreshed via L5 `delta_since`).

### 3.4 Methodology Disclosures and Limitations

- **Sample size**: This benchmark covers `n = 3` tasks (6 sessions) on one Java repository (`RuoYi-Vue-Plus v6.1.0`) and one model (`gemini-4-carbon-medium`). It demonstrates concrete mechanisms and real trade-offs, not a universal percentage claim across all languages or models.
- **Task 1 shared CLI friction**: Task 1's initial verification command omitted `-Dsurefire.failIfNoSpecifiedTests=false`, causing one identical non-code Maven failure on both Treatment and Control (reflected in raw `build_test_failures` = `1 vs 3` and separated cleanly in code/test rework = `0 vs 2`). Tasks 2 and 3 included both `-Dsurefire.failIfNoSpecifiedTests=false` and `-Dmaven.repo.local=/tmp/build/.m2/repository` up front.
- **Database scope**: All three tasks intentionally kept the database schema unchanged so Treatment and Control could execute cleanly without mutating shared database tables; Treatment still loaded and leveraged all 82 Database Entries (`aoci.database.txt`) for schema constraints (such as `sys_role.role_sort NOT NULL`).

---

## 4. Reproducing the A/B Harness on Your Own Repository

`scripts/blackbox/hosttest.py` ships with the repository and supports preparing matched Treatment (`day2`) and Control (`control`) workspaces, collecting zero-write objective summaries, and generating JSON + Markdown A/B comparisons:

```bash
# 1. Prepare Treatment (With AOCI) and Control (Without AOCI) from the same repository
python3 scripts/blackbox/hosttest.py prepare \
  --source=<path-to-aligned-repo> \
  --label=ab-run-aoci \
  --binary=<path-to-aoci-binary> \
  --readme=<path-to-aoci-README> \
  --scenario=day2 \
  --host=claude \
  --work=<work-dir> \
  --task-file=<path-to-business-task.md>

python3 scripts/blackbox/hosttest.py prepare \
  --source=<path-to-aligned-repo> \
  --label=ab-run-ctrl \
  --scenario=control \
  --host=claude \
  --work=<work-dir> \
  --task-file=<path-to-business-task.md>

# 2. Run the same model in two fresh, zero-memory sessions against the two directories,
#    then collect strict objective summaries (zero writes to either repository)
python3 scripts/blackbox/hosttest.py collect \
  --repo=<work-dir>/ab-run-aoci \
  --report=<work-dir>/report-ab-run-aoci.md \
  --kit=<work-dir>/ab-run-aoci-kit \
  --binary=<path-to-aoci-binary> \
  --out=<work-dir>/summary-ab-run-aoci.json \
  --strict

python3 scripts/blackbox/hosttest.py collect \
  --repo=<work-dir>/ab-run-ctrl \
  --report=<work-dir>/report-ab-run-ctrl.md \
  --kit=<work-dir>/ab-run-ctrl-kit \
  --out=<work-dir>/summary-ab-run-ctrl.json \
  --strict

# 3. Generate deterministic A/B comparison JSON + Markdown table
python3 scripts/blackbox/hosttest.py compare-ab \
  --treatment=<work-dir>/summary-ab-run-aoci.json \
  --control=<work-dir>/summary-ab-run-ctrl.json \
  --out=<work-dir>/ab-comparison.json \
  --markdown-out=<work-dir>/ab-comparison.md
```

See [scripts/blackbox/README.md](../scripts/blackbox/README.md) for the full `hosttest.py` schema and contract details.

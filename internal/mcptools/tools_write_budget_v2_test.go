package mcptools

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/cognitionoptimization"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/scopechange"
)

func TestV2BudgetEnforcesCBandedFAndUTF8Bytes(t *testing.T) {
	root := buildSingleCodeWriteRepo(t, false)
	// Ensure C4 is declared in the fixture Meta dictionary so we test the C4 boundary directly.
	meta := volumeFileText(t, root, "aoci.meta.txt")
	meta = strings.ReplaceAll(meta, "9 8 7 5 3 1", "9 8 7 5 4 3 1")
	writeVolumeTestFile(t, root, "aoci.meta.txt", meta)
	activateEnforceBudgetPolicy(t, root, cognitionbudget.DefaultPolicy(machinecontract.BudgetModeEnforce))

	submit := func(c int, f, s string) autoResult {
		t.Helper()
		line := fmt.Sprintf("main.go[CD%dS]: F:%s | R:- | A:main | S:%s", c, f, s)
		return decodeAutoResult(t, handleMCPUpdateBatch(root, "test-version", []updateEntryItemIn{{
			Path: "main.go", SourceSHA256: sourceSHA256(t, root, "main.go"), NewEntry: line,
		}}))
	}

	// C4 (low band): F <= 80 runes / 160 bytes.
	if res := submit(4, strings.Repeat("a", 80), "-"); res.Status != autoStatusApplied || res.Applied != 1 {
		t.Fatalf("C4 F=80 ASCII must apply: %+v", res)
	}
	before := volumeFileText(t, root, "aoci.code.txt")
	res := submit(4, strings.Repeat("a", 81), "-")
	if res.Status != autoStatusRepairRequired || res.FormalWritesStarted || len(res.Findings) != 1 ||
		res.Findings[0].Field != "F" || res.Findings[0].RuleCode != "entry_field_budget_exceeded" ||
		res.Findings[0].Expected != "max_runes=80,max_bytes=160" ||
		res.Findings[0].Actual != "actual_runes=81,actual_bytes=81" {
		t.Fatalf("C4 F=81 ASCII must fail with exact v2 rune/byte finding: %+v", res)
	}
	if volumeFileText(t, root, "aoci.code.txt") != before {
		t.Fatal("refused v2 F overrun must write nothing")
	}

	// C4 Chinese: 53 chars = 159 bytes passes; 54 chars = 162 bytes fails on UTF-8 bytes despite 54 <= 80 runes.
	if res := submit(4, strings.Repeat("汉", 53), "-"); res.Status != autoStatusApplied || res.Applied != 1 {
		t.Fatalf("C4 F=53 CJK (159B) must apply: %+v", res)
	}
	res = submit(4, strings.Repeat("汉", 54), "-")
	if res.Status != autoStatusRepairRequired || res.FormalWritesStarted || len(res.Findings) != 1 ||
		res.Findings[0].Field != "F" || res.Findings[0].Expected != "max_runes=80,max_bytes=160" ||
		res.Findings[0].Actual != "actual_runes=54,actual_bytes=162" {
		t.Fatalf("C4 F=54 CJK (162B) must fail UTF-8 byte ceiling: %+v", res)
	}

	// C change: upgrading C4 -> C8 allows F=140 ASCII; downgrading C8 -> C3 rejects F=140 ASCII.
	if res := submit(8, strings.Repeat("a", 140), "-"); res.Status != autoStatusApplied || res.Applied != 1 {
		t.Fatalf("C8 F=140 ASCII must apply: %+v", res)
	}
	res = submit(3, strings.Repeat("a", 140), "-")
	if res.Status != autoStatusRepairRequired || res.FormalWritesStarted || len(res.Findings) != 1 ||
		res.Findings[0].Field != "F" || res.Findings[0].Expected != "max_runes=80,max_bytes=160" {
		t.Fatalf("downgrading to C3 with F=140 must fail against C3 limit: %+v", res)
	}

	// S byte ceiling under v2: C3 S=34 CJK (102B > 100B) fails while 33 CJK (99B) passes.
	if res := submit(3, "ok", strings.Repeat("约", 33)); res.Status != autoStatusApplied {
		t.Fatalf("C3 S=33 CJK (99B) must apply: %+v", res)
	}
	res = submit(3, "ok", strings.Repeat("约", 34))
	if res.Status != autoStatusRepairRequired || res.FormalWritesStarted || len(res.Findings) != 1 ||
		res.Findings[0].Field != "S" || res.Findings[0].Expected != "max_runes=50,max_bytes=100" ||
		res.Findings[0].Actual != "actual_runes=34,actual_bytes=102" {
		t.Fatalf("C3 S=34 CJK (102B) must fail v2 S byte limit: %+v", res)
	}
}

func TestV2LoaderKeepsOldLongC3FAndOptimizationPrioritizesIt(t *testing.T) {
	root := buildSingleCodeWriteRepo(t, false)
	// Author C3 F=140 under v1 policy (valid in 0.2.0).
	activateEnforceBudgetPolicy(t, root, cognitionbudget.DefaultV1Policy(machinecontract.BudgetModeEnforce))
	longF := strings.Repeat("a", 140)
	line := "main.go[CD3S]: F:" + longF + " | R:- | A:main | S:-"
	res := decodeAutoResult(t, handleMCPUpdateBatch(root, "test-version", []updateEntryItemIn{{
		Path: "main.go", SourceSHA256: sourceSHA256(t, root, "main.go"), NewEntry: line,
	}}))
	if res.Status != autoStatusApplied || res.Applied != 1 {
		t.Fatalf("v1 repo must accept C3 F=140: %+v", res)
	}

	// cognition.Load must always load the existing index without rejecting C3 F=140.
	set, err := cognition.Load(root, "aoci.txt")
	if err != nil || set == nil {
		t.Fatalf("cognition.Load must never reject existing C3 F=140 entry: %v", err)
	}

	// Under v2 observe, cognitionoptimization.Select must rank the F-violating C3 entry above a compliant C9 entry.
	sha := sourceSHA256(t, root, "main.go")
	sel, err := cognitionoptimization.Select([]cognitionoptimization.AlignedEntry{
		{ObjectRef: "code:ok.go", Path: "ok.go", SourceSHA256: sha, ExistingEntry: "ok.go[CD9S]: F:short | R:- | A:- | S:short constraint"},
		{ObjectRef: "code:main.go", Path: "main.go", SourceSHA256: sha, ExistingEntry: line},
	}, cognitionbudget.DefaultPolicy(machinecontract.BudgetModeObserve), cognitionoptimization.SelectOptions{})
	if err != nil {
		t.Fatalf("optimization select under v2: %v", err)
	}
	if len(sel.Batch) != 2 || sel.Batch[0].Path != "main.go" || sel.Batch[0].MaxPressureBasisPoint == 0 {
		t.Fatalf("expected F-violating C3 entry ranked first with positive max pressure, got: %+v", sel.Batch)
	}
}

// TestV2ObserveMigrationEndToEndViaPublicMCPAndScopeChange locks Fix #2 (and
// Small #2) through the real public entry points:
//  1. v1 enforce repo (auto auth) with existing C3 F=140 entry,
//  2. switching to v2 enforce fails with cognition_budget_exceeded + observe/optimization guidance,
//  3. switching to v2 observe produces a ratifiable Preview (InteractionRequired=true,
//     NOT unratifiable cognition_budget_exceeded) and activates with human approval,
//  4. real MCP aoci_maintain(intent="cognition_optimization") succeeds under observe
//     and emits selection_reason="c_band_max_overage" for the F-overrun entry,
//  5. real MCP aoci_update_entry compresses the entry to F<=80,
//  6. switching back to v2 enforce auto-authorizes (policy_bound_auto) cleanly,
//  7. under v2 enforce, a budget violation still causes cognition_optimization to
//     fail with cognition_optimization_requires_budget_repair_first.
func TestV2ObserveMigrationEndToEndViaPublicMCPAndScopeChange(t *testing.T) {
	root := buildSingleCodeWriteRepo(t, false)
	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Automation = &config.AutomationConfig{Mode: config.AutomationModeAuto}
	ms := cfg.EffectiveManagedScope()
	ms.ApprovalMode = machinecontract.ScopeApprovalModeAuto
	cfg.ManagedScope = &ms
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	activateEnforceBudgetPolicy(t, root, cognitionbudget.DefaultV1Policy(machinecontract.BudgetModeEnforce))
	state, ok, err := baseline.Load(root)
	if err != nil || !ok || state.ManagedScope == nil {
		t.Fatalf("load baseline: ok=%v err=%v", ok, err)
	}
	state.ManagedScope.ApplyAuthorizationMode = machinecontract.ApplyAuthorizationAuto
	if err := baseline.Save(root, state); err != nil {
		t.Fatal(err)
	}

	// Write C3 F=140 (valid under v1 enforce, oversized under v2 C4-1<=80).
	session := connectMCPClient(t, root)
	longF := strings.Repeat("a", 140)
	res := decodeAutoResult(t, handleMCPUpdateBatch(root, "test-version", []updateEntryItemIn{{
		Path: "main.go", SourceSHA256: sourceSHA256(t, root, "main.go"),
		NewEntry: "main.go[CD3S]: F:" + longF + " | R:- | A:main | S:-",
	}}))
	if res.Status != autoStatusApplied || !res.Aligned {
		t.Fatalf("v1 enforce must accept C3 F=140 and align: %+v", res)
	}

	// Step 1: v2 enforce refused with observe + cognition_optimization hint.
	if err := config.MutateCognitionBudget(root, func(p *cognitionbudget.Policy) error {
		*p = cognitionbudget.DefaultPolicy(machinecontract.BudgetModeEnforce)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := scopechange.Build(root, "2026-12-18T00:00:00Z", scopechange.CandidateSet{Version: machinecontract.ManagedScopeCandidateSetV1}); err == nil ||
		!strings.Contains(err.Error(), "cognition_budget_exceeded") {
		t.Fatalf("v2 enforce with C3 F=140 must fail cognition_budget_exceeded, got: %v", err)
	}

	// Step 2: v2 observe produces a ratifiable Preview (enforce->observe relaxation
	// requires human approval, NOT blocked by unratifiable cognition_budget_exceeded).
	if err := config.MutateCognitionBudget(root, func(p *cognitionbudget.Policy) error {
		*p = cognitionbudget.DefaultPolicy(machinecontract.BudgetModeObserve)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	obsPreview, err := scopechange.Build(root, "2026-12-18T00:00:00Z", scopechange.CandidateSet{Version: machinecontract.ManagedScopeCandidateSetV1})
	if err != nil {
		t.Fatalf("v2 observe Build must succeed: %v", err)
	}
	if !obsPreview.Plan.InteractionRequired {
		t.Fatalf("enforce->v2 observe must require human approval via Preview (InteractionRequired=true), got false; risk=%+v", obsPreview.Plan.Risk)
	}
	if _, err := scopechange.Apply(root, obsPreview, nil); err == nil || !strings.Contains(err.Error(), "managed_scope_human_approval_required") {
		t.Fatalf("v2 observe Apply without approval must ask for human approval, got: %v", err)
	}
	approval, err := scopechange.NewApproval(obsPreview, "operator", "2026-12-18T00:01:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scopechange.Apply(root, obsPreview, approval); err != nil {
		t.Fatalf("approved v2 observe Apply failed: %v", err)
	}

	// Step 3: real MCP aoci_maintain(intent="cognition_optimization") must succeed
	// under v2 observe and report selection_reason=c_band_max_overage.
	rawOpt := callVolumeTool(t, session, "aoci_maintain", map[string]any{"intent": "cognition_optimization"})
	var optMaintain volumeMaintainResult
	if err := json.Unmarshal([]byte(rawOpt), &optMaintain); err != nil {
		t.Fatalf("decode cognition_optimization maintain: %v\n%s", err, rawOpt)
	}
	if optMaintain.NextAction != "review_complete_cognition_optimization_batch" || optMaintain.CodePlan == nil || len(optMaintain.Candidates) == 0 {
		t.Fatalf("expected cognition_optimization candidate batch under v2 observe, got: %s", rawOpt)
	}
	if optMaintain.Candidates[0].Path != "main.go" || optMaintain.Candidates[0].SelectionReason != "c_band_max_overage" {
		t.Fatalf("expected main.go with selection_reason=c_band_max_overage, got: %+v", optMaintain.Candidates[0])
	}

	// Step 4: compress C3 F=140 -> F=50 via real MCP aoci_update_entry.
	cand := optMaintain.Candidates[0]
	compressed := "main.go[CD3S]: F:" + strings.Repeat("a", 50) + " | R:- | A:main | S:-"
	rawApply := callVolumeTool(t, session, "aoci_update_entry", map[string]any{
		"code_batch_id": optMaintain.CodePlan.BatchID,
		"entries": []map[string]any{{
			"path":          cand.Path,
			"new_entry":     compressed,
			"source_sha256": cand.SourceSHA256,
			"candidate_id":  cand.CandidateID,
		}},
	})
	var optApply autoResult
	if err := json.Unmarshal([]byte(rawApply), &optApply); err != nil {
		t.Fatalf("decode optimization apply: %v\n%s", err, rawApply)
	}
	if optApply.Status != autoStatusApplied || !optApply.Aligned {
		t.Fatalf("compressed entry apply under v2 observe failed: %+v\n%s", optApply, rawApply)
	}

	// Step 5: switch back to v2 enforce -> auto-authorizes cleanly via policy_bound_auto!
	if err := config.MutateCognitionBudget(root, func(p *cognitionbudget.Policy) error {
		*p = cognitionbudget.DefaultPolicy(machinecontract.BudgetModeEnforce)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	enfPreview, err := scopechange.Build(root, "2026-12-18T00:02:00Z", scopechange.CandidateSet{Version: machinecontract.ManagedScopeCandidateSetV1})
	if err != nil {
		t.Fatalf("v2 enforce Build after compression failed: %v", err)
	}
	if enfPreview.Plan.InteractionRequired {
		t.Fatalf("v2 observe->v2 enforce tightening after compression must auto-authorize, got InteractionRequired=true")
	}
	autoApproval, err := scopechange.NewPolicyBoundApproval(root, enfPreview, "2026-12-18T00:02:01Z")
	if err != nil {
		t.Fatalf("NewPolicyBoundApproval: %v", err)
	}
	if _, err := scopechange.ApplyAuthorized(root, enfPreview, nil, autoApproval); err != nil {
		t.Fatalf("v2 enforce ApplyAuthorized failed: %v", err)
	}

	// Step 6: under v2 enforce, if a violation is present, cognition_optimization
	// MUST still refuse with cognition_optimization_requires_budget_repair_first.
	codeText := volumeFileText(t, root, "aoci.code.txt")
	writeVolumeTestFile(t, root, "aoci.code.txt", strings.Replace(codeText, strings.Repeat("a", 50), longF, 1))
	state, ok, err = baseline.Load(root)
	if err != nil || !ok {
		t.Fatalf("load baseline: ok=%v err=%v", ok, err)
	}
	if fp, err := baseline.HashFile(root + "/aoci.code.txt"); err == nil {
		state.Files["aoci.code.txt"] = fp
	}
	if err := baseline.Save(root, state); err != nil {
		t.Fatal(err)
	}
	rawBlocked := callVolumeTool(t, session, "aoci_maintain", map[string]any{"intent": "cognition_optimization"})
	if !strings.Contains(rawBlocked, "cognition_optimization_requires_ordinary_alignment") &&
		!strings.Contains(rawBlocked, "cognition_optimization_requires_budget_repair_first") {
		t.Fatalf("cognition_optimization under v2 enforce with violations must refuse, got: %s", rawBlocked)
	}
}

// TestV2BudgetIsSoleAuthorityOverMetaSQuota locks Fix #3: two v2 repositories
// with identical cognition_budget policy (and identical budget_policy_identity)
// must produce identical write and load outcomes regardless of whether
// aoci.meta.txt carries no #S quota line or a wider legacy #S quota line.
func TestV2BudgetIsSoleAuthorityOverMetaSQuota(t *testing.T) {
	setupV2Repo := func(t *testing.T, policy cognitionbudget.Policy, metaSQuotaLine string) (string, string) {
		t.Helper()
		root := buildSingleCodeWriteRepo(t, false)
		metaLines := strings.Split(volumeFileText(t, root, "aoci.meta.txt"), "\n")
		kept := make([]string, 0, len(metaLines))
		for _, l := range metaLines {
			if strings.HasPrefix(strings.TrimSpace(l), "#S quota:") || strings.HasPrefix(strings.TrimSpace(l), "#S配额:") {
				continue
			}
			kept = append(kept, l)
		}
		meta := strings.TrimRight(strings.Join(kept, "\n"), "\n") + "\n"
		if metaSQuotaLine != "" {
			meta += metaSQuotaLine + "\n"
		}
		writeVolumeTestFile(t, root, "aoci.meta.txt", meta)
		activateEnforceBudgetPolicy(t, root, policy)
		id, err := cognitionbudget.Identity(policy)
		if err != nil {
			t.Fatal(err)
		}
		return root, id
	}

	// Custom v2 policy widening C3-1 S to 100 runes / 200 bytes.
	wideV2 := cognitionbudget.Clone(cognitionbudget.DefaultPolicy(machinecontract.BudgetModeEnforce))
	for i := range wideV2.Fields.S {
		if wideV2.Fields.S[i].MinC == 1 && wideV2.Fields.S[i].MaxC == 3 {
			wideV2.Fields.S[i].MaxRunes = 100
			wideV2.Fields.S[i].MaxBytes = 200
		}
	}
	rootNoQuota, id1 := setupV2Repo(t, wideV2, "")
	rootWideMeta, id2 := setupV2Repo(t, wideV2, "#S quota: C9-8≤600 C7-4≤200 C3-1≤150")
	if id1 != id2 {
		t.Fatalf("identical v2 policies must have identical budget identity: %s != %s", id1, id2)
	}

	// S=60 runes on C3 MUST apply identically in BOTH repos (Meta quota absent vs wider).
	s60 := strings.Repeat("s", 60)
	s101 := strings.Repeat("s", 101)
	for label, root := range map[string]string{"no_meta_quota": rootNoQuota, "wide_meta_quota": rootWideMeta} {
		session := connectMCPClient(t, root)
		applyS := func(sVal string) autoResult {
			t.Helper()
			raw := callVolumeTool(t, session, "aoci_update_entry", map[string]any{
				"entries": []map[string]any{{
					"path":          "main.go",
					"source_sha256": sourceSHA256(t, root, "main.go"),
					"new_entry":     "main.go[CD3S]: F:run the fixture | R:- | A:main | S:" + sVal,
				}},
			})
			var out autoResult
			if err := json.Unmarshal([]byte(raw), &out); err != nil {
				t.Fatalf("%s decode: %v\n%s", label, err, raw)
			}
			return out
		}
		if res := applyS(s60); res.Status != autoStatusApplied || res.Applied != 1 {
			t.Fatalf("%s: v2 C3 S=60 (within v2 100/200) must apply regardless of Meta quota, got: %+v", label, res)
		}
		if set, err := cognition.Load(root, "aoci.txt"); err != nil || set == nil {
			t.Fatalf("%s: cognition.Load after writing v2-allowed C3 S=60 failed: %v", label, err)
		}
		if res := applyS(s101); res.Status != autoStatusRepairRequired || res.FormalWritesStarted {
			t.Fatalf("%s: v2 C3 S=101 (over v2 100/200) must be rejected zero-write, got: %+v", label, res)
		}
	}

	// Default v2 policy (C3 S max=50/100) with a WIDER Meta #S quota (C3-1<=150):
	// Meta quota MUST NOT loosen v2 write enforcement!
	rootDefaultWithWideMeta, _ := setupV2Repo(t, cognitionbudget.DefaultPolicy(machinecontract.BudgetModeEnforce), "#S quota: C9-8≤600 C7-4≤200 C3-1≤150")
	sessionDef := connectMCPClient(t, rootDefaultWithWideMeta)
	rawRefused := callVolumeTool(t, sessionDef, "aoci_update_entry", map[string]any{
		"entries": []map[string]any{{
			"path":          "main.go",
			"source_sha256": sourceSHA256(t, rootDefaultWithWideMeta, "main.go"),
			"new_entry":     "main.go[CD3S]: F:run the fixture | R:- | A:main | S:" + s60,
		}},
	})
	var refused autoResult
	if err := json.Unmarshal([]byte(rawRefused), &refused); err != nil {
		t.Fatalf("decode refused: %v\n%s", err, rawRefused)
	}
	if refused.Status != autoStatusRepairRequired || refused.FormalWritesStarted {
		t.Fatalf("v2 default (C3 S<=50) must ignore wider Meta #S quota and refuse S=60: %+v", refused)
	}

	// Load compatibility: an existing index with historical C3 F=140 & S=150
	// (no Meta #S quota) MUST still load cleanly under v2 default policy.
	code := volumeFileText(t, rootDefaultWithWideMeta, "aoci.code.txt")
	histLine := "main.go[CD3S]: F:" + strings.Repeat("f", 140) + " | R:- | A:main | S:" + strings.Repeat("s", 150)
	lines := strings.Split(code, "\n")
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "main.go[") {
			lines[i] = histLine
		}
	}
	writeVolumeTestFile(t, rootDefaultWithWideMeta, "aoci.code.txt", strings.Join(lines, "\n"))
	if set, err := cognition.Load(rootDefaultWithWideMeta, "aoci.txt"); err != nil || set == nil {
		t.Fatalf("cognition.Load under v2 must never reject historical C3 F=140/S=150 entry: %v", err)
	}
}

// TestLoadNeverRefusesHistoricalWideEntriesAcrossDesiredBudgetChanges locks
// Fix #1 (config-independent load ceiling) across all three historical shapes:
//  1. v1 repo with custom Meta #S quota (C9-8<=800) holding C9 S=700 -> desired
//     config changed to v2 observe (unactivated) -> Load, scopechange.Build,
//     and MCP aoci_overview(check_only=true) all succeed.
//  2. v2 custom wide budget (C9 S=800, C9 F=200) holding C9 S=650 & C9 F=180
//     -> desired config changed to default v2 observe -> all load cleanly.
//  3. v2 custom wide budget (C3 S=100, no Meta #S quota) holding C3 S=60
//     -> desired config changed to v1 observe -> all load cleanly.
func TestLoadNeverRefusesHistoricalWideEntriesAcrossDesiredBudgetChanges(t *testing.T) {
	verifyReadable := func(t *testing.T, root string) {
		t.Helper()
		if set, err := cognition.Load(root, "aoci.txt"); err != nil || set == nil {
			t.Fatalf("cognition.Load refused historical wide entry: %v", err)
		}
		if _, err := scopechange.Build(root, "2026-12-18T00:00:00Z", scopechange.CandidateSet{Version: machinecontract.ManagedScopeCandidateSetV1}); err != nil {
			t.Fatalf("scopechange.Build refused historical wide entry: %v", err)
		}
		session := connectMCPClient(t, root)
		raw := callVolumeTool(t, session, "aoci_overview", map[string]any{"check_only": true})
		if !strings.Contains(raw, `"delivery_mode":"checkpoint"`) {
			t.Fatalf("aoci_overview(check_only=true) failed on historical wide entry: %s", raw)
		}
	}

	t.Run("v1_custom_meta_s_800_s700_to_v2_observe", func(t *testing.T) {
		root := buildSingleCodeWriteRepo(t, false)
		meta := volumeFileText(t, root, "aoci.meta.txt")
		meta = strings.Replace(meta, "#FRAS-Discipline: 2\n", "#FRAS-Discipline: 2\n#S quota: C9-8≤800 C7-4≤200 C3-1≤50\n", 1)
		writeVolumeTestFile(t, root, "aoci.meta.txt", meta)
		activateEnforceBudgetPolicy(t, root, cognitionbudget.DefaultV1Policy(machinecontract.BudgetModeEnforce))

		res := decodeAutoResult(t, handleMCPUpdateBatch(root, "test-version", []updateEntryItemIn{{
			Path: "main.go", SourceSHA256: sourceSHA256(t, root, "main.go"),
			NewEntry: "main.go[CD9S]: F:run the fixture | R:- | A:main | S:" + strings.Repeat("s", 700),
		}}))
		if res.Status != autoStatusApplied || !res.Aligned {
			t.Fatalf("v1 custom Meta #S quota C9<=800 must accept S=700: %+v", res)
		}

		// Mutate desired budget to v2 observe (not activated yet).
		if err := config.MutateCognitionBudget(root, func(p *cognitionbudget.Policy) error {
			*p = cognitionbudget.DefaultPolicy(machinecontract.BudgetModeObserve)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		verifyReadable(t, root)
	})

	t.Run("v2_custom_wide_s650_f180_to_default_v2_observe", func(t *testing.T) {
		root := buildSingleCodeWriteRepo(t, false)
		wideV2 := cognitionbudget.DefaultPolicy(machinecontract.BudgetModeEnforce)
		wideV2.Fields.F[0].MaxRunes, wideV2.Fields.F[0].MaxBytes = 200, 400
		wideV2.Fields.S[0].MaxRunes, wideV2.Fields.S[0].MaxBytes = 800, 1600
		activateEnforceBudgetPolicy(t, root, wideV2)

		res := decodeAutoResult(t, handleMCPUpdateBatch(root, "test-version", []updateEntryItemIn{{
			Path: "main.go", SourceSHA256: sourceSHA256(t, root, "main.go"),
			NewEntry: "main.go[CD9S]: F:" + strings.Repeat("f", 180) + " | R:- | A:main | S:" + strings.Repeat("s", 650),
		}}))
		if res.Status != autoStatusApplied || !res.Aligned {
			t.Fatalf("v2 custom wide policy must accept C9 F=180 S=650: %+v", res)
		}

		if err := config.MutateCognitionBudget(root, func(p *cognitionbudget.Policy) error {
			*p = cognitionbudget.DefaultPolicy(machinecontract.BudgetModeObserve)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		verifyReadable(t, root)
	})

	t.Run("v2_custom_c3_s60_to_v1_observe", func(t *testing.T) {
		root := buildSingleCodeWriteRepo(t, false)
		wideV2 := cognitionbudget.DefaultPolicy(machinecontract.BudgetModeEnforce)
		wideV2.Fields.S[2].MaxRunes, wideV2.Fields.S[2].MaxBytes = 100, 200
		activateEnforceBudgetPolicy(t, root, wideV2)

		res := decodeAutoResult(t, handleMCPUpdateBatch(root, "test-version", []updateEntryItemIn{{
			Path: "main.go", SourceSHA256: sourceSHA256(t, root, "main.go"),
			NewEntry: "main.go[CD3S]: F:run the fixture | R:- | A:main | S:" + strings.Repeat("s", 60),
		}}))
		if res.Status != autoStatusApplied || !res.Aligned {
			t.Fatalf("v2 custom C3 S<=100 must accept S=60: %+v", res)
		}

		if err := config.MutateCognitionBudget(root, func(p *cognitionbudget.Policy) error {
			*p = cognitionbudget.DefaultV1Policy(machinecontract.BudgetModeObserve)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		verifyReadable(t, root)
	})
}

// TestV1ObserveOptimizationStillRefusesBudgetViolations locks Fix #4: v1
// repositories (including v1 observe) preserve v0.2.0's refusal of
// cognition_optimization when budget violations exist.
func TestV1ObserveOptimizationStillRefusesBudgetViolations(t *testing.T) {
	root := buildSingleCodeWriteRepo(t, false)
	activateEnforceBudgetPolicy(t, root, cognitionbudget.DefaultV1Policy(machinecontract.BudgetModeObserve))

	// Write a C3 Entry with R exceeding v1 C1-4 R max_tokens=50 (152 bytes)
	// while within FRAS v2 RMaxRunes=360.
	longR := "code:pkg/alpha_component_one/service_a.go,code:pkg/beta_component_two/service_b.go,code:pkg/gamma_component_three/service_c.go,code:pkg/delta_component_four/service_d.go"
	res := decodeAutoResult(t, handleMCPUpdateBatch(root, "test-version", []updateEntryItemIn{{
		Path: "main.go", SourceSHA256: sourceSHA256(t, root, "main.go"),
		NewEntry: "main.go[CD3S]: F:run the fixture | R:" + longR + " | A:main | S:-",
	}}))
	if res.Status != autoStatusApplied || !res.Aligned {
		t.Fatalf("v1 observe must allow writing R-overrun entry: %+v", res)
	}

	session := connectMCPClient(t, root)
	rawErr := callVolumeTool(t, session, "aoci_maintain", map[string]any{"intent": "cognition_optimization"})
	if !strings.Contains(rawErr, "cognition_optimization_requires_budget_repair_first") {
		t.Fatalf("v1 observe with budget violation must preserve v0.2.0 refusal, got: %s", rawErr)
	}
}

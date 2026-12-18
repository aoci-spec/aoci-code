package scopechange

import (
	"github.com/aoci-spec/aoci-code/internal/config"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

// Under Volumes the Scope Change measures the Code Volume, where the Entries
// are, and the Whole-Index over every declared asset (audit G1-08): it used to
// measure the Entry-less Root alone, so its bands checked nothing and its
// plan and approval recorded zero Entries.
func TestVolumesScopeChangeMeasuresTheCodeVolume(t *testing.T) {
	root := buildVolumesChangeFixture(t)
	preview, err := Build(root, authorizationTestTime, emptyCandidateSet())
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, rel := range []string{"aoci.txt", "aoci.meta.txt", "aoci.code.txt"} {
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		total += len(data)
	}
	for name, report := range map[string]cognitionbudget.Report{"before": preview.Plan.WholeIndexBefore, "after": preview.Plan.WholeIndexAfter} {
		if report.EntryCount != 1 {
			t.Fatalf("%s: the plan must count the Code Volume's Entry: %d", name, report.EntryCount)
		}
		if report.WholeIndexTokens != cognitionbudget.EstimateTokensOfSize(total) {
			t.Fatalf("%s: the Whole-Index must span every asset: %d", name, report.WholeIndexTokens)
		}
	}
}

// Under Volumes the S hard limit is the Meta's declared quota, as governance
// applies it (audit G4-06): an S within a raised quota is no violation.
func TestVolumesBudgetReportUsesTheMetaSQuota(t *testing.T) {
	root := buildVolumesChangeFixture(t)
	meta, err := os.ReadFile(filepath.Join(root, "aoci.meta.txt"))
	if err != nil {
		t.Fatal(err)
	}
	writeChangeFixture(t, root, "aoci.meta.txt", strings.TrimRight(string(meta), "\n")+"\n#S quota: C9-8≤600 C7-4≤400 C3-1≤50\n")
	code, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("确", 300)
	writeChangeFixture(t, root, "aoci.code.txt", strings.Replace(string(code), "S:Execution remains deterministic", "S:"+long, 1))
	cfg, err := config.LoadReadOnly(root)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "aoci.txt"))
	if err != nil {
		t.Fatal(err)
	}
	report, err := BuildBudgetReport(root, cfg, raw, cognitionbudget.DefaultV1Policy(machinecontract.BudgetModeEnforce))
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Violations) != 0 {
		t.Fatalf("an S within the Meta quota is no violation: %+v", report.Violations)
	}
}

func TestScopeChangeV2EnforceRejectsOversizedAndObserveAllows(t *testing.T) {
	root := buildVolumesChangeFixture(t)
	// Put a C3 entry with F=140 ASCII (valid in v1 and loadable by cognition.Load,
	// over v2's C4-1 F<=80 runes limit).
	codePath := filepath.Join(root, "aoci.code.txt")
	code, err := os.ReadFile(codePath)
	if err != nil {
		t.Fatal(err)
	}
	updatedCode := strings.Replace(string(code), "main.go[CD9S]: F:Runs the fixture", "main.go[CD3S]: F:"+strings.Repeat("a", 140), 1)
	if updatedCode == string(code) {
		// Fall back to replacing any main.go entry line.
		lines := strings.Split(string(code), "\n")
		for i, line := range lines {
			if strings.HasPrefix(line, "main.go[") {
				lines[i] = "main.go[CD3S]: F:" + strings.Repeat("a", 140) + " | R:- | A:- | S:-"
				break
			}
		}
		updatedCode = strings.Join(lines, "\n")
	}
	writeChangeFixture(t, root, "aoci.code.txt", updatedCode)
	// Re-stamp aoci.code.txt in Baseline so the fixture starts aligned on v1.
	state, ok, err := baseline.Load(root)
	if err != nil || !ok {
		t.Fatalf("load baseline: ok=%v err=%v", ok, err)
	}
	fp, err := baseline.HashFile(codePath)
	if err != nil {
		t.Fatal(err)
	}
	state.Files["aoci.code.txt"] = fp
	if err := baseline.Save(root, state); err != nil {
		t.Fatal(err)
	}

	// Switching desired budget to v2 enforce must fail with observe+optimization guidance.
	if err := config.MutateCognitionBudget(root, func(p *cognitionbudget.Policy) error {
		*p = cognitionbudget.DefaultPolicy(machinecontract.BudgetModeEnforce)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := Build(root, authorizationTestTime, emptyCandidateSet()); err == nil ||
		!strings.Contains(err.Error(), "cognition_budget_exceeded") ||
		!strings.Contains(err.Error(), "observe") ||
		!strings.Contains(err.Error(), "cognition_optimization") {
		t.Fatalf("v2 enforce activation with oversized C3 F must fail with observe+optimization guidance, got: %v", err)
	}

	// Switching desired budget to v2 observe must succeed so the operator can run cognition_optimization.
	if err := config.MutateCognitionBudget(root, func(p *cognitionbudget.Policy) error {
		*p = cognitionbudget.DefaultPolicy(machinecontract.BudgetModeObserve)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	preview, err := Build(root, authorizationTestTime, emptyCandidateSet())
	if err != nil {
		t.Fatalf("v2 observe activation must be allowed with existing oversized entries: %v", err)
	}
	if len(preview.Plan.WholeIndexAfter.Violations) == 0 {
		t.Fatalf("v2 observe report must still surface the F violation for optimization")
	}
}

// TestCrossVersionBudgetRelaxationWithCustomMetaQuotaRequiresApproval locks
// Fix #1: when a v2 repository retains a custom Meta #S quota that is wider
// than v2's S ceiling, switching v2 -> v1 actually relaxes S and must require
// human approval instead of policy_bound_auto.
func TestCrossVersionBudgetRelaxationWithCustomMetaQuotaRequiresApproval(t *testing.T) {
	root := buildVolumesChangeFixture(t)
	// Add a custom wide Meta S quota for C3-1 (150 runes > v2's custom 100 runes).
	meta, err := os.ReadFile(filepath.Join(root, "aoci.meta.txt"))
	if err != nil {
		t.Fatal(err)
	}
	writeChangeFixture(t, root, "aoci.meta.txt", strings.TrimRight(string(meta), "\n")+"\n#S quota: C9-8≤600 C7-4≤200 C3-1≤150\n")
	// Set active Baseline budget to v2 enforce matching v1's F/R/S ceilings
	// EXCEPT C3-1 S is 100 runes / 400 bytes — wider than v1's default 50/152
	// (so ignoring Meta #S quota misclassifies v2->v1 as tightening) yet narrower
	// than the repository's actual custom Meta #S quota C3-1<=150 (150/452).
	v2Policy := cognitionbudget.Clone(cognitionbudget.DefaultPolicy(machinecontract.BudgetModeEnforce))
	v2Policy.Fields.F = []cognitionbudget.FieldLimitBand{{MinC: 1, MaxC: 9, MaxRunes: 160, MaxBytes: 640}}
	v2Policy.Fields.S = []cognitionbudget.FieldLimitBand{
		{MinC: 8, MaxC: 9, MaxRunes: 600, MaxBytes: 1802, TargetBytes: 300},
		{MinC: 4, MaxC: 7, MaxRunes: 200, MaxBytes: 602, TargetBytes: 120},
		{MinC: 1, MaxC: 3, MaxRunes: 100, MaxBytes: 400, TargetBytes: 60},
	}
	if err := config.MutateCognitionBudget(root, func(p *cognitionbudget.Policy) error {
		*p = v2Policy
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	setFixtureAuthorization(t, root, config.AutomationModeAuto, machinecontract.ScopeApprovalModeAuto)
	v2Identity, err := cognitionbudget.Identity(v2Policy)
	if err != nil {
		t.Fatal(err)
	}
	state, ok, err := baseline.Load(root)
	if err != nil || !ok || state.ManagedScope == nil {
		t.Fatalf("load baseline: ok=%v err=%v", ok, err)
	}
	state.ManagedScope.BudgetPolicyIdentity = v2Identity
	clonedV2 := cognitionbudget.Clone(v2Policy)
	state.ManagedScope.BudgetPolicy = &clonedV2
	state.ManagedScope.ApplyAuthorizationMode = machinecontract.ApplyAuthorizationAuto
	if fp, err := baseline.HashFile(filepath.Join(root, "aoci.meta.txt")); err == nil {
		state.Files["aoci.meta.txt"] = fp
	}
	if err := baseline.Save(root, state); err != nil {
		t.Fatal(err)
	}

	// Switch desired budget from v2 enforce to v1 enforce (with custom Meta C3-1<=150,
	// v1 allows 150 runes / 452 bytes on C3 S — wider than v2's 100 / 400!).
	if err := config.MutateCognitionBudget(root, func(p *cognitionbudget.Policy) error {
		*p = cognitionbudget.DefaultV1Policy(machinecontract.BudgetModeEnforce)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	preview, err := Build(root, authorizationTestTime, emptyCandidateSet())
	if err != nil {
		t.Fatalf("build v2->v1 preview: %v", err)
	}
	if !preview.Plan.Risk.BudgetRelaxation {
		t.Fatalf("v2->v1 with wider custom Meta S quota must set BudgetRelaxation=true: %+v", preview.Plan.Risk)
	}
	if !preview.Plan.InteractionRequired {
		t.Fatalf("v2->v1 relaxation under auto must set InteractionRequired=true")
	}
	if _, err := Apply(root, preview, nil); err == nil || !strings.Contains(err.Error(), "managed_scope_human_approval_required") {
		t.Fatalf("v2->v1 relaxation must require human approval instead of policy_bound_auto, got: %v", err)
	}
}

// TestV1ObserveScopeChangePreservesV020ViolationRefusal locks Fix #4: under v1
// observe + review mode, a Scope Change over existing budget violations must
// still fail with cognition_budget_exceeded exactly as v0.2.0 did (the
// observe-migration Preview path is restricted to cognition-budget-policy/v2).
func TestV1ObserveScopeChangePreservesV020ViolationRefusal(t *testing.T) {
	root := buildVolumesChangeFixture(t)
	// Put an R-band violation into the existing C5 Entry (> 272 bytes for C5 R).
	codePath := filepath.Join(root, "aoci.code.txt")
	codeBytes, err := os.ReadFile(codePath)
	if err != nil {
		t.Fatal(err)
	}
	longR := "pkg/a.go,pkg/b.go,pkg/c.go,pkg/d.go," + strings.Repeat("r", 260)
	updatedCode := strings.Replace(string(codeBytes), "R:-", "R:"+longR, 1)
	if updatedCode == string(codeBytes) {
		t.Fatalf("failed to inject R violation into fixture:\n%s", string(codeBytes))
	}
	writeChangeFixture(t, root, "aoci.code.txt", updatedCode)
	state, ok, err := baseline.Load(root)
	if err != nil || !ok {
		t.Fatalf("load baseline: ok=%v err=%v", ok, err)
	}
	fp, err := baseline.HashFile(codePath)
	if err != nil {
		t.Fatal(err)
	}
	state.Files["aoci.code.txt"] = fp
	v1Obs := cognitionbudget.DefaultV1Policy(machinecontract.BudgetModeObserve)
	v1ObsID, err := cognitionbudget.Identity(v1Obs)
	if err != nil {
		t.Fatal(err)
	}
	state.ManagedScope.BudgetPolicyIdentity = v1ObsID
	clonedV1 := cognitionbudget.Clone(v1Obs)
	state.ManagedScope.BudgetPolicy = &clonedV1
	state.ManagedScope.ApplyAuthorizationMode = machinecontract.ApplyAuthorizationReview
	if err := baseline.Save(root, state); err != nil {
		t.Fatal(err)
	}
	setFixtureAuthorization(t, root, config.AutomationModeAuto, machinecontract.ScopeApprovalModeReview)
	if err := config.MutateCognitionBudget(root, func(p *cognitionbudget.Policy) error {
		v1Next := cognitionbudget.Clone(v1Obs)
		v1Next.WholeIndex.TargetTokens = 190000
		*p = v1Next
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := Build(root, authorizationTestTime, emptyCandidateSet()); err == nil ||
		!strings.Contains(err.Error(), "cognition_budget_exceeded") {
		t.Fatalf("v1 observe+review Scope Change with budget violations must preserve v0.2.0 cognition_budget_exceeded refusal, got: %v", err)
	}
}

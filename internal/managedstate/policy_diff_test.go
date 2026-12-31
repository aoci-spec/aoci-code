package managedstate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/config"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/managedscope"
)

func setupAlignedManagedRepoForDiff(t *testing.T) (string, *config.Config, *baseline.Baseline) {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.SetNewProjectGovernance(machinecontract.ScopeProfileProduction)
	cfg.SetNewProjectArtifactExclusions()
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	eval, err := managedscope.Build(root, cfg.EffectiveManagedScope(), managedscope.BuildOptions{WalkOptions: cfg.WalkOptions()})
	if err != nil {
		t.Fatal(err)
	}
	budget := cfg.EffectiveCognitionBudget()
	budgetID, err := cognitionbudget.Identity(budget)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := managedscope.Snapshot(root, eval, managedscope.SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	bl := baseline.NewBaseline(snap)
	bl.ManagedScope = &baseline.ManagedScopeState{
		Version:                machinecontract.ManagedScopeBaselineV1,
		PolicyIdentity:         eval.PolicyIdentity,
		ObserveChangePolicy:    cfg.EffectiveManagedScope().ObserveChangePolicy,
		BudgetPolicyIdentity:   budgetID,
		BudgetPolicy:           &budget,
		ApplyAuthorizationMode: config.AutomationModeAuto,
	}
	if err := baseline.Save(root, bl); err != nil {
		t.Fatal(err)
	}
	return root, cfg, bl
}

func TestBuildPolicyDiffSensitiveNameRulesDropped(t *testing.T) {
	root, cfg, _ := setupAlignedManagedRepoForDiff(t)
	// Reproduce #240: drop sensitive_name_rules from config so desired falls back to v1 while Baseline has v2.
	cfg.SensitiveNameRules = ""
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	reloaded, err := config.LoadReadOnly(root)
	if err != nil {
		t.Fatal(err)
	}
	state, err := Load(root, reloaded)
	if err != nil {
		t.Fatal(err)
	}
	if !state.ScopeChangeRequired || state.PolicyAligned || !state.BudgetAligned {
		t.Fatalf("expected policy-only scope_change_required, got %+v", state)
	}
	if state.PolicyDiff == nil || len(state.PolicyDiff.Fields) != 1 {
		t.Fatalf("expected single proven field diff, got %+v", state.PolicyDiff)
	}
	got := state.PolicyDiff.Fields[0]
	if got.Field != "sensitive_name_rules" || got.Status != "missing_in_desired" || got.Active != afs.SensitiveNameRulesV2 || !got.Proven {
		t.Fatalf("unexpected sensitive_name_rules diff: %+v", got)
	}
}

func TestBuildPolicyDiffBudgetFields(t *testing.T) {
	root, cfg, _ := setupAlignedManagedRepoForDiff(t)
	budget := cfg.EffectiveCognitionBudget()
	budget.Mode = machinecontract.BudgetModeObserve
	budget.WholeIndex.TargetTokens = 250000
	cfg.CognitionBudget = &budget
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	reloaded, err := config.LoadReadOnly(root)
	if err != nil {
		t.Fatal(err)
	}
	state, err := Load(root, reloaded)
	if err != nil {
		t.Fatal(err)
	}
	if !state.ScopeChangeRequired || !state.PolicyAligned || state.BudgetAligned {
		t.Fatalf("expected budget-only scope_change_required, got %+v", state)
	}
	if state.PolicyDiff == nil {
		t.Fatal("expected PolicyDiff on budget mismatch")
	}
	byField := map[string]PolicyFieldDiff{}
	for _, item := range state.PolicyDiff.Fields {
		byField[item.Field] = item
	}
	if mode, ok := byField["cognition_budget.mode"]; !ok || mode.Desired != "observe" || mode.Active != "enforce" || !mode.Proven {
		t.Fatalf("missing or wrong mode diff: %+v", state.PolicyDiff.Fields)
	}
	if target, ok := byField["cognition_budget.target_tokens"]; !ok || target.Desired != "250000" || target.Active != "200000" || !target.Proven {
		t.Fatalf("missing or wrong target_tokens diff: %+v", state.PolicyDiff.Fields)
	}
}

func TestBuildPolicyDiffSingleFieldCounterfactuals(t *testing.T) {
	t.Run("recurse_submodules", func(t *testing.T) {
		root, cfg, _ := setupAlignedManagedRepoForDiff(t)
		cfg.RecurseSubmodules = true
		if err := config.Save(root, cfg); err != nil {
			t.Fatal(err)
		}
		state, err := Load(root, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if state.PolicyDiff == nil || len(state.PolicyDiff.Fields) != 1 || state.PolicyDiff.Fields[0].Field != "recurse_submodules" || !state.PolicyDiff.Fields[0].Proven {
			t.Fatalf("expected proven recurse_submodules diff, got %+v", state.PolicyDiff)
		}
	})

	t.Run("observe_change_policy", func(t *testing.T) {
		root, cfg, _ := setupAlignedManagedRepoForDiff(t)
		policy := cfg.EffectiveManagedScope()
		policy.ObserveChangePolicy = machinecontract.ObserveChangeInformational
		cfg.ManagedScope = &policy
		if err := config.Save(root, cfg); err != nil {
			t.Fatal(err)
		}
		state, err := Load(root, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if state.PolicyDiff == nil || len(state.PolicyDiff.Fields) != 1 ||
			state.PolicyDiff.Fields[0].Field != "managed_scope.observe_change_policy" ||
			state.PolicyDiff.Fields[0].Desired != machinecontract.ObserveChangeInformational ||
			state.PolicyDiff.Fields[0].Active != machinecontract.ObserveChangeReviewRequired ||
			!state.PolicyDiff.Fields[0].Proven {
			t.Fatalf("expected proven observe_change_policy diff, got %+v", state.PolicyDiff)
		}
	})

	t.Run("user_rule_added", func(t *testing.T) {
		root, cfg, _ := setupAlignedManagedRepoForDiff(t)
		policy := cfg.EffectiveManagedScope()
		policy.Rules = append(policy.Rules, managedscope.Rule{
			RuleID: "user-exclude-docs", Action: machinecontract.ScopeRoleExclude,
			Pattern: "docs", PatternKind: machinecontract.ScopePatternDirectory,
			Reason: "test", Source: machinecontract.ScopeRuleUser, CreatedBy: "test", Order: 1, Enabled: true,
		})
		cfg.ManagedScope = &policy
		if err := config.Save(root, cfg); err != nil {
			t.Fatal(err)
		}
		state, err := Load(root, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if state.PolicyDiff == nil || len(state.PolicyDiff.Fields) != 1 || state.PolicyDiff.Fields[0].Field != "managed_scope.rules" || !state.PolicyDiff.Fields[0].Proven {
			t.Fatalf("expected proven managed_scope.rules diff, got %+v", state.PolicyDiff)
		}
	})
}

func TestBuildPolicyDiffMultiFieldDoesNotGuess(t *testing.T) {
	root, cfg, _ := setupAlignedManagedRepoForDiff(t)
	cfg.SensitiveNameRules = ""
	cfg.RecurseSubmodules = true
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	state, err := Load(root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if state.PolicyDiff == nil || len(state.PolicyDiff.Fields) != 1 {
		t.Fatalf("expected conservative diverged diff, got %+v", state.PolicyDiff)
	}
	got := state.PolicyDiff.Fields[0]
	if got.Field != "managed_scope.policy" || got.Status != "diverged" || got.Proven {
		t.Fatalf("multi-field drift must not guess a single field: %+v", got)
	}
}

func TestBuildPolicyDiffAlignedAndPreBaselineNil(t *testing.T) {
	root, cfg, _ := setupAlignedManagedRepoForDiff(t)
	state, err := Load(root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if state.ScopeChangeRequired || state.PolicyDiff != nil {
		t.Fatalf("aligned repo must have nil PolicyDiff, got %+v", state.PolicyDiff)
	}
	if err := os.Remove(filepath.Join(root, ".aoci", "baseline.json")); err != nil {
		t.Fatal(err)
	}
	pre, err := Load(root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !pre.ScopeChangeRequired || pre.PolicyDiff != nil {
		t.Fatalf("pre-Baseline repo must omit PolicyDiff, got %+v", pre.PolicyDiff)
	}
}

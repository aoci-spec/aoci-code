package volumegovernance

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/managedscope"
	"github.com/aoci-spec/aoci-code/internal/managedstate"
)

func TestCodeDriftStatusDistinguishesEvaluatedNotApplicableAndBlocked(t *testing.T) {
	// 1. Code disabled -> not_applicable.
	rootNoCode, cfgNoCode := alignedFixture(t, false, false)
	setNoCode, err := cognition.Load(rootNoCode, cfgNoCode.IndexPath)
	if err != nil {
		t.Fatal(err)
	}
	factsNoCode, err := Assess(rootNoCode, cfgNoCode, setNoCode)
	if err != nil {
		t.Fatal(err)
	}
	if factsNoCode.CodeDriftStatus != machinecontract.CodeDriftStatusNotApplicable || factsNoCode.CodeDriftStatusReason != "" {
		t.Fatalf("code-absent layout expected not_applicable with no reason, got status=%q reason=%q",
			factsNoCode.CodeDriftStatus, factsNoCode.CodeDriftStatusReason)
	}

	// 2. Aligned Code -> evaluated, no reason.
	root, cfg := alignedFixture(t, true, false)
	set, err := cognition.Load(root, cfg.IndexPath)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := Assess(root, cfg, set)
	if err != nil {
		t.Fatal(err)
	}
	if facts.CodeDriftStatus != machinecontract.CodeDriftStatusEvaluated || facts.CodeDriftStatusReason != "" {
		t.Fatalf("aligned Code expected evaluated with no reason, got status=%q reason=%q",
			facts.CodeDriftStatus, facts.CodeDriftStatusReason)
	}

	// 3. Scope Change blocker -> not_evaluated_due_to_blocker with reason scope_change_required,
	//    and transport projection preserves both fields.
	policy := managedscope.DefaultPolicy(machinecontract.ScopeProfileProduction)
	cfg.ManagedScope = &policy
	blocked, err := Assess(root, cfg, set)
	if err != nil {
		t.Fatal(err)
	}
	if !blocked.ManagedScope.ScopeChangeRequired {
		t.Fatalf("expected scope_change_required blocker: %+v", blocked.ManagedScope)
	}
	if blocked.CodeDriftStatus != machinecontract.CodeDriftStatusNotEvaluatedDueToBlocker ||
		blocked.CodeDriftStatusReason != machinecontract.CodeDriftReasonScopeChangeRequired {
		t.Fatalf("blocked Code expected not_evaluated_due_to_blocker/scope_change_required, got status=%q reason=%q",
			blocked.CodeDriftStatus, blocked.CodeDriftStatusReason)
	}
	wire, err := json.Marshal(BoundForMaintainTransport(blocked, 5))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wire), `"code_drift_status":"not_evaluated_due_to_blocker"`) ||
		!strings.Contains(string(wire), `"code_drift_status_reason":"scope_change_required"`) {
		t.Fatalf("Maintain transport must retain code_drift_status and reason: %s", wire)
	}

	// 4. C02: managed_scope_invalid (invalid rule in ManagedScope makes LoadFromBaseline fail -> managed == nil).
	badPolicy := managedscope.DefaultPolicy(machinecontract.ScopeProfileProduction)
	badPolicy.Rules = append(badPolicy.Rules, managedscope.Rule{
		RuleID:      "bad-rule",
		Action:      "invalid_action",
		Pattern:     "*.go",
		PatternKind: "glob",
		Reason:      "test invalid",
	})
	badCfg := *cfg
	badCfg.ManagedScope = &badPolicy
	invalidFacts, err := Assess(root, &badCfg, set)
	if err != nil {
		t.Fatal(err)
	}
	if invalidFacts.CodeDriftStatus != machinecontract.CodeDriftStatusNotEvaluatedDueToBlocker ||
		invalidFacts.CodeDriftStatusReason != machinecontract.CodeDriftReasonManagedScopeInvalid {
		t.Fatalf("C02: managed_scope_invalid expected not_evaluated_due_to_blocker/managed_scope_invalid, got status=%q reason=%q",
			invalidFacts.CodeDriftStatus, invalidFacts.CodeDriftStatusReason)
	}

	// 5. C03: code_drift_unavailable fail-closed guard when codeDrift returns an error.
	prevDrift := assessCodeDrift
	assessCodeDrift = func(string, *config.Config, *index.Document, *managedstate.State) (Drift, *baseline.DetectResult, heldSources, error) {
		return Drift{}, nil, heldSources{}, fmt.Errorf("injected_drift_error")
	}
	t.Cleanup(func() { assessCodeDrift = prevDrift })

	root3, cfg3 := alignedFixture(t, true, false)
	set3, err := cognition.Load(root3, cfg3.IndexPath)
	if err != nil {
		t.Fatal(err)
	}
	unavailFacts, err := Assess(root3, cfg3, set3)
	if err != nil {
		t.Fatal(err)
	}
	if unavailFacts.CodeDriftStatus != machinecontract.CodeDriftStatusNotEvaluatedDueToBlocker ||
		unavailFacts.CodeDriftStatusReason != machinecontract.CodeDriftReasonUnavailable {
		t.Fatalf("C03: code_drift_unavailable expected not_evaluated_due_to_blocker/code_drift_unavailable, got status=%q reason=%q",
			unavailFacts.CodeDriftStatus, unavailFacts.CodeDriftStatusReason)
	}
	assessCodeDrift = prevDrift

	// 6. No active Baseline -> omit code_drift_status and reason (Refs #244).
	rootNoBL, cfgNoBL := alignedFixture(t, true, false)
	if err := cfgNoBL.SetNewProjectGovernance(machinecontract.ScopeProfileProduction); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(rootNoBL, ".aoci", "baseline.json")); err != nil {
		t.Fatal(err)
	}
	setNoBL, err := cognition.Load(rootNoBL, cfgNoBL.IndexPath)
	if err != nil {
		t.Fatal(err)
	}
	noBLFacts, err := Assess(rootNoBL, cfgNoBL, setNoBL)
	if err != nil {
		t.Fatal(err)
	}
	if noBLFacts.CodeDriftStatus != "" || noBLFacts.CodeDriftStatusReason != "" {
		t.Fatalf("no active Baseline expected empty code_drift_status and reason, got status=%q reason=%q",
			noBLFacts.CodeDriftStatus, noBLFacts.CodeDriftStatusReason)
	}
	noBLWire, err := json.Marshal(BoundForMaintainTransport(noBLFacts, 5))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(noBLWire), `"code_drift_status"`) || strings.Contains(string(noBLWire), `"code_drift_status_reason"`) {
		t.Fatalf("no active Baseline must omit code_drift_status fields from JSON: %s", noBLWire)
	}
}

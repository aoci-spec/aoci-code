package volumegovernance

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/managedscope"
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
}

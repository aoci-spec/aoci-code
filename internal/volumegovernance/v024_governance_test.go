package volumegovernance

import (
	"testing"

	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/dbcognition"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

func TestDatabaseStructuralFRASRefsSkipsObserveMode(t *testing.T) {
	base := &Facts{
		DatabaseCognition: dbcognition.Assessment{
			Items: []dbcognition.Item{
				{ObjectRef: "database://pg/public/orders", State: machinecontract.DatabaseCognitionCurrent},
			},
		},
		Budget: BudgetFacts{
			Version: machinecontract.CognitionBudgetPolicyV2,
			Mode:    machinecontract.BudgetModeObserve,
			Violations: []cognitionbudget.Violation{
				{Code: "entry_field_budget_exceeded", Path: "database://pg/public/orders", Field: "F"},
			},
		},
	}
	if refs := DatabaseStructuralFRASRefs(base); len(refs) != 0 {
		t.Fatalf("observe mode must not return DatabaseStructuralFRASRefs, got %v (T1-02)", refs)
	}
	base.Budget.Mode = machinecontract.BudgetModeEnforce
	refs := DatabaseStructuralFRASRefs(base)
	if len(refs) != 1 || refs[0] != "database://pg/public/orders" {
		t.Fatalf("enforce mode must return violating database ref, got %v", refs)
	}
}

func TestFinalizeExcludesInformationalFromAffectedDomains(t *testing.T) {
	facts := &Facts{
		Layout:         cognition.LayoutVolumesV1,
		StructureValid: true,
		Findings: []Finding{
			{Code: "code_skipped", Domain: cognition.ScopeCode, Target: "empty.go"},
		},
		ManagedScope: ManagedScopeFacts{Aligned: true},
	}
	finalize(facts)
	if !facts.GovernanceAligned {
		t.Fatalf("expected aligned facts with only informational finding, got result=%s", facts.Result)
	}
	if len(facts.AffectedDomains) != 0 {
		t.Fatalf("informational findings must not pollute AffectedDomains, got %v (T1-07)", facts.AffectedDomains)
	}
}

func TestCodeReadyForDatabaseBootstrapBlocksOnRecoveryAndLocaleMismatch(t *testing.T) {
	ready := func() *Facts {
		return &Facts{
			StructureValid:  true,
			Code:            AssetState{AssetState: cognition.AssetPresent},
			CodeDriftStatus: machinecontract.CodeDriftStatusEvaluated,
			ManagedScope:    ManagedScopeFacts{Aligned: true},
		}
	}
	if !ready().CodeReadyForDatabaseBootstrap() {
		t.Fatal("baseline ready facts must report CodeReadyForDatabaseBootstrap=true")
	}
	f1 := ready()
	f1.RecoveryPending = true
	if f1.CodeReadyForDatabaseBootstrap() {
		t.Fatal("RecoveryPending must block CodeReadyForDatabaseBootstrap (T1-03)")
	}
	f2 := ready()
	f2.CodeDriftStatus = machinecontract.CodeDriftStatusNotEvaluatedDueToBlocker
	if f2.CodeReadyForDatabaseBootstrap() {
		t.Fatal("not_evaluated_due_to_blocker must block CodeReadyForDatabaseBootstrap (T1-03)")
	}
	f3 := ready()
	f3.Findings = []Finding{{Code: "root_locale_mismatch", Domain: cognition.ScopeCode}}
	if f3.CodeReadyForDatabaseBootstrap() {
		t.Fatal("root_locale_mismatch must block CodeReadyForDatabaseBootstrap (T1-03)")
	}
	f4 := ready()
	f4.Findings = []Finding{{Code: "cognition_budget_exceeded"}}
	if f4.CodeReadyForDatabaseBootstrap() {
		t.Fatal("cognition_budget_exceeded must block CodeReadyForDatabaseBootstrap (T1-03)")
	}
}

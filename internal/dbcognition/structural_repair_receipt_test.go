package dbcognition

import (
	"testing"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

func TestPreparePlanWithTargetsMapsStructuralRepairCurrentTargetToActionableReceipt(t *testing.T) {
	root, sources := databaseFixture(t, []string{"orders", "users"}, []string{"orders", "users"})
	set := loadFixtureSet(t, root)
	state := baseline.NewBaseline(nil)
	initial := Assess(root, sources, set, state)
	for _, ref := range []string{"database://primary/public/orders", "database://primary/public/users"} {
		item := itemByRef(t, initial, ref)
		if err := baseline.UpdateDatabaseCognitionBinding(state, baseline.DatabaseCognitionBinding{
			ObjectRef:           item.ObjectRef,
			SourceID:            item.SourceID,
			EvidenceVersion:     item.EvidenceVersion,
			TableEvidenceSHA256: item.TableEvidenceSHA256,
			EntrySHA256:         EntrySHA256(item.CurrentEntry),
		}); err != nil {
			t.Fatal(err)
		}
	}
	assessment := Assess(root, sources, set, state)
	if !assessment.CognitionCurrent || assessment.Summary.Current != 2 {
		t.Fatalf("fixture should be cognition_current for both tables: %#v", assessment)
	}

	// Plain PreparePlan must not select cognition_current items.
	plainPlan, err := PreparePlan(root, assessment, set, 20, 1<<20)
	if err != nil {
		t.Fatalf("PreparePlan failed: %v", err)
	}
	if len(plainPlan.Candidates) != 0 || plainPlan.BatchID != "" {
		t.Fatalf("plain PreparePlan must not issue cognition_current targets: %#v", plainPlan)
	}

	// PreparePlanWithTargets with an explicit structural-repair ref must map that
	// target to the actionable cognition_stale receipt state, leave non-requested
	// cognition_current targets untouched, and pass PublishPlan + LoadReceipt +
	// ValidateSubmission.
	targetRef := "database://primary/public/users"
	repairPlan, err := PreparePlanWithTargets(root, assessment, set, 20, 1<<20, []string{targetRef})
	if err != nil {
		t.Fatalf("PreparePlanWithTargets failed: %v", err)
	}
	if repairPlan.BatchID == "" || repairPlan.TargetCount != 1 || len(repairPlan.Candidates) != 1 {
		t.Fatalf("unexpected repair plan: %#v", repairPlan)
	}
	candidate := repairPlan.Candidates[0]
	if candidate.ObjectRef != targetRef {
		t.Fatalf("candidate.ObjectRef = %q, want %q", candidate.ObjectRef, targetRef)
	}
	if candidate.CognitionState != machinecontract.DatabaseCognitionStale {
		t.Fatalf("candidate.CognitionState = %q, want %q", candidate.CognitionState, machinecontract.DatabaseCognitionStale)
	}
	// Original assessment item must stay cognition_current (not mutated in place).
	if got := itemByRef(t, assessment, targetRef).State; got != machinecontract.DatabaseCognitionCurrent {
		t.Fatalf("assessment item state was mutated to %q", got)
	}
	if err := PublishPlan(root, repairPlan); err != nil {
		t.Fatalf("PublishPlan rejected structural-repair receipt: %v", err)
	}
	loaded, err := LoadReceipt(root, repairPlan.BatchID)
	if err != nil {
		t.Fatalf("LoadReceipt rejected published structural-repair receipt: %v", err)
	}
	if len(loaded.Targets) != 1 || loaded.Targets[0].CognitionState != machinecontract.DatabaseCognitionStale {
		t.Fatalf("loaded receipt targets = %+v", loaded.Targets)
	}
	validated, err := ValidateSubmission(root, sources, repairPlan.BatchID, []Submission{{
		ObjectRef:   candidate.ObjectRef,
		CandidateID: candidate.CandidateID,
	}})
	if err != nil {
		t.Fatalf("ValidateSubmission rejected structural-repair receipt: %v", err)
	}
	if validated.BatchID != repairPlan.BatchID {
		t.Fatalf("validated batch_id = %q, want %q", validated.BatchID, repairPlan.BatchID)
	}

	// Plain cognition_current receipts must remain unconditionally rejected by
	// validateReceipt and SaveReceipt.
	forged := loaded
	forged.Targets = append([]ReceiptTarget(nil), loaded.Targets...)
	forged.Targets[0].CognitionState = machinecontract.DatabaseCognitionCurrent
	forged.BatchID = receiptHash("database-cognition-batch/v1", forged.DatabaseVolumePath, forged.DatabaseVolumeSHA256, encodeTargets(forged.Targets, false))
	forged.Targets[0].CandidateID = receiptHash("database-cognition-object/v1", forged.BatchID, forged.Targets[0].ObjectRef, forged.Targets[0].SourceID, forged.Targets[0].CognitionState, forged.Targets[0].EvidenceVersion, forged.Targets[0].TableEvidenceSHA256, forged.Targets[0].EvidenceRef)
	if err := SaveReceipt(root, forged); err == nil || err.Error() != "database_candidate_target_invalid" {
		t.Fatalf("SaveReceipt must still reject cognition_current target, got err=%v", err)
	}
}

func TestPreparePlanWithTargetsIgnoresNonActionableOrphanEvenWhenRequested(t *testing.T) {
	root, sources := databaseFixture(t, []string{"users"}, []string{"users", "ghost"})
	set := loadFixtureSet(t, root)
	state := baseline.NewBaseline(nil)
	initial := Assess(root, sources, set, state)
	users := itemByRef(t, initial, "database://primary/public/users")
	if err := baseline.UpdateDatabaseCognitionBinding(state, baseline.DatabaseCognitionBinding{
		ObjectRef:           users.ObjectRef,
		SourceID:            users.SourceID,
		EvidenceVersion:     users.EvidenceVersion,
		TableEvidenceSHA256: users.TableEvidenceSHA256,
		EntrySHA256:         EntrySHA256(users.CurrentEntry),
	}); err != nil {
		t.Fatal(err)
	}
	assessment := Assess(root, sources, set, state)
	if itemByRef(t, assessment, "database://primary/public/ghost").State != machinecontract.DatabaseCognitionOrphan {
		t.Fatalf("expected ghost to be orphan: %#v", assessment)
	}
	plan, err := PreparePlanWithTargets(root, assessment, set, 20, 1<<20, []string{"database://primary/public/ghost"})
	if err != nil {
		t.Fatalf("PreparePlanWithTargets failed: %v", err)
	}
	if len(plan.Candidates) != 0 {
		t.Fatalf("orphan target must never be issued via extraObjectRefs: %#v", plan)
	}
}

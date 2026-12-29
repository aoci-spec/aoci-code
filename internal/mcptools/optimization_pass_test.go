package mcptools

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/codebatch"
	"github.com/aoci-spec/aoci-code/internal/cognitionoptimization"
	"github.com/aoci-spec/aoci-code/internal/config"
)

// A completed pass and a subsequent reverse edit can restore exactly the
// starting Volume. A fresh pass may then submit exactly the same replacement.
func TestOptimizationReissuedAfterRevert(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(map[bool]string{false: "same_session", true: "restart"}[restart], func(t *testing.T) {
			root := buildManagedScopeCognitionOptimizationRepo(t, 1)
			session := connectMCPClient(t, root)
			refs := cognitionOptimizationObjectRefs(1)
			first := callCognitionOptimizationMaintain(t, session, refs)
			if again := callCognitionOptimizationMaintain(t, session, refs); again.CodePlan.BatchID != first.CodePlan.BatchID ||
				again.Optimization.OptimizationID != first.Optimization.OptimizationID {
				t.Fatal("re-requesting identical open work changed the issuance")
			}
			original := first.Candidates[0].ExistingEntry
			replacement := refinedOptimizationEntry(t, original)
			paths := []string{"aoci.txt", "aoci.meta.txt", "aoci.code.txt", ".aoci/baseline.json", optimizationCheckpointRelativePath}
			request := func(plan optimizationMaintainPayload, entry string) map[string]any {
				return map[string]any{"code_batch_id": plan.CodePlan.BatchID, "entries": []map[string]any{
					{"path": plan.Candidates[0].Path, "new_entry": entry},
				}}
			}
			old := request(first, replacement)
			plan := first
			for step, next := range []string{replacement, original, replacement, original, replacement} {
				if step > 0 {
					if restart {
						_ = session.Close()
						session = connectMCPClient(t, root)
					}
					plan = callCognitionOptimizationMaintain(t, session, refs)
				}
				if plan.Candidates[0].ExistingEntry == next {
					t.Fatalf("step %d did not start on the expected preimage", step)
				}
				if step == 2 && plan.CodePlan.BatchID != first.CodePlan.BatchID {
					before := cognitionOptimizationFormalPreimages(t, root, paths)
					stale := callCognitionOptimizationUpdate(t, session, old)
					if stale.Status != autoStatusStopped || stale.FormalWritesStarted || stale.Applied != 0 {
						t.Fatalf("a superseded submission wrote over a fresh pass: %+v", stale)
					}
					assertCognitionOptimizationFormalPreimages(t, root, before)
				}
				args := request(plan, next)
				got := callCognitionOptimizationUpdate(t, session, args)
				if got.Status != autoStatusApplied || !got.Aligned || !got.FormalWritesStarted || got.Applied != 1 {
					t.Fatalf("step %d: status=%s applied=%d findings=%s", step, got.Status, got.Applied, got.Findings)
				}
				if step == 2 && (plan.CodePlan.BatchID == first.CodePlan.BatchID ||
					plan.Candidates[0].CandidateID == first.Candidates[0].CandidateID ||
					plan.Optimization.OptimizationID == first.Optimization.OptimizationID ||
					plan.CodePlan.PlanID != first.CodePlan.PlanID) {
					t.Fatal("a fresh pass on identical bytes must change the issuance and preserve the plan")
				}
				after := cognitionOptimizationFormalPreimages(t, root, paths)
				retry := callCognitionOptimizationUpdate(t, session, args)
				if retry.Status != autoStatusApplied || !retry.Aligned || retry.FormalWritesStarted || retry.Applied != 0 {
					t.Fatalf("step %d replay: %+v", step, retry)
				}
				assertCognitionOptimizationFormalPreimages(t, root, after)
				assertNoActiveOptimizationRecovery(t, root)
			}
			assertOrdinaryVolumeGovernanceAligned(t, root)
		})
	}
}

func TestOptimizationReplacingOnlyUnissuedTargetsKeepsOpenBatch(t *testing.T) {
	root := buildCognitionOptimizationRepo(t, 3)
	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg.CodeCognitionBatchEntries = 1
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	session := connectMCPClient(t, root)
	first := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(3))
	if len(first.Candidates) != 1 || first.Optimization.Remaining != 2 {
		t.Fatal("expected one issued and two unissued targets")
	}
	replacement := callCognitionOptimizationMaintain(t, session, []string{first.Candidates[0].ObjectRef})
	if replacement.Optimization.Remaining != 0 || replacement.CodePlan.BatchID != first.CodePlan.BatchID {
		t.Fatal("replacing only the unissued tail changed the open batch")
	}
	got := callCognitionOptimizationUpdate(t, session, optimizationUpdateArguments(first, nil))
	if got.Status != autoStatusApplied || !got.Aligned || got.FormalWritesStarted || got.Optimization.Remaining != 0 {
		t.Fatalf("the original review did not complete the replacement: %+v", got)
	}
}

func TestOptimizationOpenReceiptFromBeforePassBinding(t *testing.T) {
	root := buildManagedScopeCognitionOptimizationRepo(t, 1)
	session := connectMCPClient(t, root)
	first := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(1))
	p := first.CodePlan
	// Before pass binding, optimization issued the sorted prefix through
	// the ordinary batch constructor. Resume that on-disk pair after restart.
	ids := codebatch.ParallelIdentities{CompositeIdentity: p.CompositeIdentity, ScopePolicyIdentity: p.ScopePolicyIdentity,
		CodeVolumePath: p.CodeVolumePath, CodeVolumeSHA256: p.CodeVolumeSHA256}
	issued, err := codebatch.LoadReceipt(root, p.BatchID)
	if err != nil {
		t.Fatal(err)
	}
	targets := []codebatch.Candidate{{Target: issued.Targets[0]}}
	old, publish, err := codebatch.PrepareBatch(ids, "", targets, targets, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := publish(root); err != nil {
		t.Fatal(err)
	}
	stored, err := cognitionoptimization.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cognitionoptimization.RebindBatch(root, stored.SHA256, stored.Checkpoint.OptimizationID, p.BatchID, old.BatchID); err != nil {
		t.Fatal(err)
	}
	_ = session.Close()
	session = connectMCPClient(t, root)
	resumed := callCognitionOptimizationMaintain(t, session, nil)
	if resumed.CodePlan.BatchID != old.BatchID || resumed.Candidates[0].CandidateID != old.Candidates[0].CandidateID {
		t.Fatal("an existing batch was reissued during upgrade")
	}
	args := optimizationUpdateArguments(resumed, func(_ int, c optimizationCandidatePayload) string {
		return refinedOptimizationEntry(t, c.ExistingEntry)
	})
	if got := callCognitionOptimizationUpdate(t, session, args); got.Status != autoStatusApplied || got.Applied != 1 || !got.Aligned {
		t.Fatalf("pre-upgrade batch: %+v", got)
	}
	if got := callCognitionOptimizationUpdate(t, session, args); got.Status != autoStatusApplied || got.FormalWritesStarted || got.Applied != 0 {
		t.Fatalf("pre-upgrade replay: %+v", got)
	}
}

func TestOptimizationSupersededNoChangeCannotBecomeOrdinaryWrite(t *testing.T) {
	root := buildManagedScopeCognitionOptimizationRepo(t, 1)
	session := connectMCPClient(t, root)
	first := callCognitionOptimizationMaintain(t, session, nil)
	unchanged := callCognitionOptimizationUpdate(t, session, optimizationUpdateArguments(first, nil))
	if unchanged.Status != autoStatusApplied || unchanged.FormalWritesStarted {
		t.Fatalf("no-change: %+v", unchanged)
	}
	next := callCognitionOptimizationMaintain(t, session, nil)
	if next.CodePlan.BatchID == first.CodePlan.BatchID {
		t.Fatal("completed batch was reused")
	}
	again := callCognitionOptimizationMaintain(t, session, nil)
	if !reflect.DeepEqual(next.Candidates, again.Candidates) || next.CodePlan.BatchID != again.CodePlan.BatchID {
		t.Fatal("redelivery changed the current batch")
	}
	author := func(_ int, candidate optimizationCandidatePayload) string {
		return refinedOptimizationEntry(t, candidate.ExistingEntry)
	}
	before := cognitionOptimizationFormalPreimages(t, root, []string{"aoci.code.txt", ".aoci/baseline.json"})
	// Lose the draft after planning but before the locked write. Neither the
	// in-flight batch nor an older one may become an ordinary update.
	previous := beforeVolumeBatchCommitLocked
	t.Cleanup(func() { beforeVolumeBatchCommitLocked = previous })
	checkpoint := filepath.Join(root, optimizationCheckpointRelativePath)
	beforeVolumeBatchCommitLocked = func(dir string) {
		if dir == root {
			_ = os.Remove(checkpoint)
		}
	}
	waiting := callCognitionOptimizationUpdate(t, session, optimizationUpdateArguments(next, author))
	beforeVolumeBatchCommitLocked = previous
	if _, err := os.Stat(checkpoint); !os.IsNotExist(err) {
		t.Fatalf("expected checkpoint loss before commit, got %v", err)
	}
	if waiting.Status != autoStatusStopped || waiting.Applied != 0 || waiting.FormalWritesStarted {
		t.Fatalf("lost pass wrote under the lock: %+v", waiting)
	}
	assertCognitionOptimizationFormalPreimages(t, root, before)
	stale := callCognitionOptimizationUpdate(t, session, optimizationUpdateArguments(first, author))
	if stale.Status != autoStatusStopped || stale.Applied != 0 || stale.FormalWritesStarted {
		t.Fatalf("stale: %+v", stale)
	}
	assertCognitionOptimizationFormalPreimages(t, root, before)
}

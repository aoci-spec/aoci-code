package mcptools

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/codebatch"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

func cutTwoParallelSiblings(t *testing.T, fileCount int) (root string, siblingA, siblingB volumeMaintainResult) {
	t.Helper()
	root = buildManyFileVolumesRepo(t, fileCount)
	session := connectMCPClient(t, root)
	siblingA = maintainVolumeBatch(t, session)
	if siblingA.CodePlan == nil || siblingA.CodePlan.LogicalPlan == "" || len(siblingA.CodePlan.Siblings) == 0 {
		t.Fatalf("expected parallel logical plan with siblings, got: %#v", siblingA.CodePlan)
	}
	fetchedID := siblingA.CodePlan.Siblings[0].BatchID
	raw := callVolumeTool(t, session, "aoci_maintain", map[string]any{"batch_id": fetchedID})
	if err := json.Unmarshal([]byte(raw), &siblingB); err != nil {
		t.Fatalf("decode sibling B maintain: %v\n%s", err, raw)
	}
	if siblingB.Status != autoStatusRepairRequired || siblingB.CodePlan == nil || siblingB.CodePlan.BatchID != fetchedID {
		t.Fatalf("expected sibling B batch %s, got: %#v", fetchedID, siblingB)
	}
	return root, siblingA, siblingB
}

// TestParallelSiblingMidCommitRaceSerializesAndMatchesSerialResult pins Race A:
// Sibling A pauses inside .aoci/lock AFTER publishing aoci.code.txt and BEFORE
// saving Baseline and applied-<A>.json. Sibling B submits while A is paused.
// Before the fix B failed immediately with code_candidate_volume_preimage_stale
// (unlocked ReplayProvesReached saw A's postimage without applied-<A>.json).
// With locked re-validation, B serializes on .aoci/lock, proves latest state
// via ReplayProves, applies cleanly, and yields byte-for-byte identical
// aoci.code.txt to serial execution.
func TestParallelSiblingMidCommitRaceSerializesAndMatchesSerialResult(t *testing.T) {
	// 1. Serial reference run on an identical fixture shape.
	serialRoot, serA, serB := cutTwoParallelSiblings(t, 150)
	serSession := connectMCPClient(t, serialRoot)
	if res := applyVolumeBatch(t, serSession, codeBatchArguments(wireCodePlan(serA))); res.Status != autoStatusApplied {
		t.Fatalf("serial sibling A failed: %#v", res)
	}
	if res := applyVolumeBatch(t, serSession, codeBatchArguments(wireCodePlan(serB))); res.Status != autoStatusApplied {
		t.Fatalf("serial sibling B failed: %#v", res)
	}
	serialCodeBytes, err := os.ReadFile(filepath.Join(serialRoot, "aoci.code.txt"))
	if err != nil {
		t.Fatal(err)
	}
	// Normalize temp root path in section headers for byte-for-byte comparison.
	norm := func(raw []byte, dir string) []byte {
		return bytes.ReplaceAll(raw, []byte(filepath.ToSlash(dir)), []byte("<ROOT>"))
	}
	wantCodeBytes := norm(serialCodeBytes, serialRoot)

	// 2. Concurrent Race A run: pause A inside saveAtomicBaseline (after
	// writeAtomicIndex has written aoci.code.txt, before applied-<A>.json exists).
	raceRoot, sibA, sibB := cutTwoParallelSiblings(t, 150)
	preCodeBytes, err := os.ReadFile(filepath.Join(raceRoot, "aoci.code.txt"))
	if err != nil {
		t.Fatal(err)
	}
	aMidCommit := make(chan struct{})
	releaseA := make(chan struct{})
	origSaveBaseline := saveAtomicBaseline
	pausedOnce := false
	saveAtomicBaseline = func(dir string, state *baseline.Baseline) error {
		if dir == raceRoot && !pausedOnce {
			pausedOnce = true
			close(aMidCommit)
			select {
			case <-releaseA:
			case <-time.After(15 * time.Second):
			}
		}
		return origSaveBaseline(dir, state)
	}
	t.Cleanup(func() { saveAtomicBaseline = origSaveBaseline })

	sessionA := connectMCPClient(t, raceRoot)
	sessionB := connectMCPClient(t, raceRoot)

	type updateResp struct {
		Status     string `json:"status"`
		Applied    int    `json:"applied"`
		NextAction string `json:"next_action"`
	}
	type applyRes struct {
		raw string
		res updateResp
	}
	aDone := make(chan applyRes, 1)
	go func() {
		raw := callVolumeTool(t, sessionA, "aoci_update_entry", codeBatchArguments(wireCodePlan(sibA)))
		var res updateResp
		_ = json.Unmarshal([]byte(raw), &res)
		aDone <- applyRes{raw: raw, res: res}
	}()

	select {
	case <-aMidCommit:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for sibling A to reach mid-commit window")
	}

	// Confirm the exact Race A window on disk: aoci.code.txt already moved to
	// A's postimage while applied-<A>.json has NOT been written yet.
	midCodeBytes, err := os.ReadFile(filepath.Join(raceRoot, "aoci.code.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(midCodeBytes, preCodeBytes) {
		t.Fatal("expected aoci.code.txt to already hold sibling A's postimage at mid-commit pause")
	}
	appliedPathA := filepath.Join(raceRoot, ".aoci", "drafts", "code-cognition", "applied-"+sibA.CodePlan.BatchID+".json")
	if _, statErr := os.Stat(appliedPathA); !os.IsNotExist(statErr) {
		t.Fatalf("expected applied-%s.json to be absent at mid-commit pause, err=%v", sibA.CodePlan.BatchID, statErr)
	}

	bDone := make(chan applyRes, 1)
	go func() {
		raw := callVolumeTool(t, sessionB, "aoci_update_entry", codeBatchArguments(wireCodePlan(sibB)))
		var res updateResp
		_ = json.Unmarshal([]byte(raw), &res)
		bDone <- applyRes{raw: raw, res: res}
	}()

	// B must hit unlocked ErrVolumePreimageStale and then wait on .aoci/lock
	// rather than returning stopped before A releases the lock.
	select {
	case earlyB := <-bDone:
		close(releaseA)
		<-aDone
		t.Fatalf("sibling B returned before sibling A released .aoci/lock (expected lock serialization): %s", earlyB.raw)
	case <-time.After(200 * time.Millisecond):
		close(releaseA)
	}

	resA := <-aDone
	resB := <-bDone
	if resA.res.Status != autoStatusApplied || resA.res.Applied != len(sibA.Candidates) {
		t.Fatalf("sibling A must apply cleanly, got: %s", resA.raw)
	}
	if resB.res.Status != autoStatusApplied || resB.res.Applied != len(sibB.Candidates) {
		t.Fatalf("sibling B must serialize and apply cleanly, got: %s", resB.raw)
	}

	raceCodeBytes, err := os.ReadFile(filepath.Join(raceRoot, "aoci.code.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(norm(raceCodeBytes, raceRoot), wantCodeBytes) {
		t.Fatalf("concurrent race final aoci.code.txt differs from serial reference")
	}
}

// TestParallelSiblingExternalEditFailsClosedUnderLock pins Constraints (c) and
// (d) as well as ReplayProves under the lock: genuine out-of-band edits and
// rollbacks still fail closed under .aoci/lock, preserving
// restore_formal_assets_from_one_commit when Baseline disagrees and rejecting
// foreign edits even when Baseline was advanced externally.
func TestParallelSiblingExternalEditFailsClosedUnderLock(t *testing.T) {
	t.Run("manual_edit_preserves_restore_formal_assets", func(t *testing.T) {
		root, _, sibB := cutTwoParallelSiblings(t, 150)
		volPath := filepath.Join(root, "aoci.code.txt")
		orig, err := os.ReadFile(volPath)
		if err != nil {
			t.Fatal(err)
		}
		tampered := append(append([]byte{}, orig...), []byte("\n# manual out-of-band edit\n")...)
		if err := os.WriteFile(volPath, tampered, 0o644); err != nil {
			t.Fatal(err)
		}

		session := connectMCPClient(t, root)
		raw := callVolumeTool(t, session, "aoci_update_entry", codeBatchArguments(wireCodePlan(sibB)))
		var res struct {
			Status     string `json:"status"`
			Applied    int    `json:"applied"`
			NextAction string `json:"next_action"`
		}
		if err := json.Unmarshal([]byte(raw), &res); err != nil {
			t.Fatalf("decode response: %v\n%s", err, raw)
		}
		if res.Status != autoStatusStopped || res.Applied != 0 {
			t.Fatalf("manual edit must stop sibling B with zero writes, got:\n%s", raw)
		}
		if res.NextAction != machinecontract.MaintainActionRestoreFormalAssets {
			t.Fatalf("manual out-of-band edit must preserve %q, got %q\n%s",
				machinecontract.MaintainActionRestoreFormalAssets, res.NextAction, raw)
		}
		after, err := os.ReadFile(volPath)
		if err != nil || !bytes.Equal(after, tampered) {
			t.Fatalf("refused sibling B must not alter aoci.code.txt")
		}
	})

	t.Run("external_edit_with_baseline_fails_closed_via_replay_proves", func(t *testing.T) {
		root, _, sibB := cutTwoParallelSiblings(t, 150)
		volPath := filepath.Join(root, "aoci.code.txt")
		orig, err := os.ReadFile(volPath)
		if err != nil {
			t.Fatal(err)
		}
		// Valid external edit + matching Baseline advance so restore_formal_assets
		// does not apply and ReplayProves under the lock is the sole gatekeeper.
		tampered := append(append([]byte{}, orig...), []byte("\n# external edit aligned with baseline\n")...)
		if err := os.WriteFile(volPath, tampered, 0o644); err != nil {
			t.Fatal(err)
		}
		state, exists, err := baseline.Load(root)
		if err != nil || !exists {
			t.Fatalf("load baseline: exists=%v err=%v", exists, err)
		}
		fp, err := baseline.HashFile(volPath)
		if err != nil {
			t.Fatal(err)
		}
		fp.Role = machinecontract.ScopeRoleIndex
		state.Files["aoci.code.txt"] = fp
		if err := baseline.Save(root, state); err != nil {
			t.Fatal(err)
		}

		// Also verify at applyUpdateEntriesAtomicWithBatches level that the
		// failure carries LockedAssessed=true (Constraint d).
		wireB := wireCodePlan(sibB)
		items := make([]AtomicUpdateItem, 0, len(wireB.Candidates))
		for _, cand := range wireB.Candidates {
			items = append(items, AtomicUpdateItem{
				Path:         cand.Path,
				NewEntry:     filepath.Base(cand.Path) + "[CD5T]: F:Test | R:- | A:- | S:-",
				SourceSHA256: cand.SourceSHA256,
				CandidateID:  cand.CandidateID,
				BatchID:      wireB.BatchID,
			})
		}
		outcome, fail := applyUpdateEntriesAtomicWithBatches(root, items, ledger.SourceAgent, false, "", false, explicitVolumeBatchIDs{Code: wireB.BatchID})
		if outcome != nil || fail == nil {
			t.Fatalf("external edit must fail closed via ReplayProves under lock, got outcome=%#v fail=%#v", outcome, fail)
		}
		if !strings.Contains(fail.Msg, "code_candidate_volume_preimage_stale") {
			t.Fatalf("expected code_candidate_volume_preimage_stale, got %#v", fail)
		}
		if !fail.LockedAssessed || fail.LockedRestoreBlocked {
			t.Fatalf("locked failure must record LockedAssessed=true, LockedRestoreBlocked=false, got %#v", fail)
		}
		after, err := os.ReadFile(volPath)
		if err != nil || !bytes.Equal(after, tampered) {
			t.Fatalf("refused sibling B must not overwrite aoci.code.txt")
		}
	})

	t.Run("rollback_to_earlier_state_fails_closed", func(t *testing.T) {
		root, sibA, sibB := cutTwoParallelSiblings(t, 150)
		volPath := filepath.Join(root, "aoci.code.txt")
		preimage, err := os.ReadFile(volPath)
		if err != nil {
			t.Fatal(err)
		}
		session := connectMCPClient(t, root)
		if res := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(sibA))); res.Status != autoStatusApplied {
			t.Fatalf("sibling A failed: %#v", res)
		}
		// Roll aoci.code.txt back to the plan's initial preimage and sync Baseline.
		if err := os.WriteFile(volPath, preimage, 0o644); err != nil {
			t.Fatal(err)
		}
		state, exists, err := baseline.Load(root)
		if err != nil || !exists {
			t.Fatalf("load baseline: exists=%v err=%v", exists, err)
		}
		fp, err := baseline.HashFile(volPath)
		if err != nil {
			t.Fatal(err)
		}
		fp.Role = machinecontract.ScopeRoleIndex
		state.Files["aoci.code.txt"] = fp
		if err := baseline.Save(root, state); err != nil {
			t.Fatal(err)
		}

		raw := callVolumeTool(t, session, "aoci_update_entry", codeBatchArguments(wireCodePlan(sibB)))
		var res struct {
			Status  string `json:"status"`
			Applied int    `json:"applied"`
		}
		if err := json.Unmarshal([]byte(raw), &res); err != nil {
			t.Fatalf("decode response: %v\n%s", err, raw)
		}
		if res.Status != autoStatusStopped || res.Applied != 0 || !strings.Contains(raw, "code_candidate_volume_preimage_stale") {
			t.Fatalf("rollback to earlier state must fail closed with code_candidate_volume_preimage_stale, got:\n%s", raw)
		}
		after, err := os.ReadFile(volPath)
		if err != nil || !bytes.Equal(after, preimage) {
			t.Fatalf("refused sibling B must not alter rolled-back aoci.code.txt")
		}
	})
}

// TestNonSiblingSingleBatchDoesNotEnterLockedRevalidation pins Constraint (a):
// a single (non-parallel) batch whose preimage is stale fails immediately on
// the unlocked pre-check and must NEVER acquire .aoci/lock to re-validate.
func TestNonSiblingSingleBatchDoesNotEnterLockedRevalidation(t *testing.T) {
	root := buildManyFileVolumesRepo(t, 5)
	pinSingleBatch(t, root)
	session := connectMCPClient(t, root)
	batch := maintainVolumeBatch(t, session)
	if batch.CodePlan == nil || batch.CodePlan.LogicalPlan != "" || len(batch.CodePlan.Siblings) != 0 {
		t.Fatalf("expected non-parallel single batch, got: %#v", batch.CodePlan)
	}
	// Make the single batch stale by editing aoci.code.txt.
	volPath := filepath.Join(root, "aoci.code.txt")
	orig, err := os.ReadFile(volPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(volPath, append(orig, []byte("\n# stale single batch\n")...), 0o644); err != nil {
		t.Fatal(err)
	}

	// Verify receipt truly has no LogicalPlan.
	issued, err := codebatch.LoadReceipt(root, batch.CodePlan.BatchID)
	if err != nil || issued.LogicalPlan != "" {
		t.Fatalf("expected single-batch receipt with empty LogicalPlan, got %#v err=%v", issued, err)
	}

	// Hold .aoci/lock: a single stale batch must fail immediately on unlocked
	// pre-check without attempting to acquire .aoci/lock.
	lock, err := afs.AcquireIndexLock(root)
	if err != nil {
		t.Fatalf("acquire index lock: %v", err)
	}
	released := false
	releaseLock := func() {
		if !released {
			released = true
			_ = lock.Release()
		}
	}
	t.Cleanup(releaseLock)

	wire := wireCodePlan(batch)
	items := make([]AtomicUpdateItem, 0, len(wire.Candidates))
	for _, cand := range wire.Candidates {
		items = append(items, AtomicUpdateItem{
			Path:         cand.Path,
			NewEntry:     filepath.Base(cand.Path) + "[CG5T]: F:Test | R:- | A:- | S:-",
			SourceSHA256: cand.SourceSHA256,
			CandidateID:  cand.CandidateID,
			BatchID:      wire.BatchID,
		})
	}

	type callResult struct {
		outcome *AtomicBatchOutcome
		fail    *Fail
	}
	done := make(chan callResult, 1)
	go func() {
		o, f := applyUpdateEntriesAtomicWithBatches(root, items, ledger.SourceAgent, false, "", false, explicitVolumeBatchIDs{Code: wire.BatchID})
		done <- callResult{outcome: o, fail: f}
	}()

	select {
	case res := <-done:
		if res.outcome != nil || res.fail == nil {
			t.Fatalf("stale single batch must fail, got outcome=%#v fail=%#v", res.outcome, res.fail)
		}
		if res.fail.ParallelSiblingStale || res.fail.LockedAssessed {
			t.Fatalf("non-sibling single batch must NOT mark ParallelSiblingStale or LockedAssessed: %#v", res.fail)
		}
		if res.fail.ConflictKind != writeConflictPlanStale || !strings.Contains(res.fail.Msg, "code_candidate_plan_stale") {
			t.Fatalf("expected unlocked writeConflictPlanStale/code_candidate_plan_stale, got %#v", res.fail)
		}
	case <-time.After(1500 * time.Millisecond):
		releaseLock()
		<-done
		t.Fatal("non-sibling single batch blocked on .aoci/lock (must not enter locked sibling re-validation)")
	}
}

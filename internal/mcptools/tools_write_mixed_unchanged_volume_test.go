package mcptools

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitiontxn"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/textassets"
)

func setupMixedUnchangedCodeFixture(t *testing.T) (root string, maintain volumeMaintainResult, args map[string]any) {
	t.Helper()
	root = databaseCognitionWriteFixture(t, []string{"users"})
	// Modify main.go source so Code has a stale candidate while its existing
	// Entry remains accurate and is resubmitted byte-identically.
	writeVolumeTestFile(t, root, "main.go", "package main\n\nfunc main() { println(\"source changed, entry still accurate\") }\n")

	session := connectMCPClient(t, root)
	raw := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
	if err := json.Unmarshal([]byte(raw), &maintain); err != nil {
		t.Fatalf("decode maintain: %v\n%s", err, raw)
	}
	if maintain.CodePlan == nil || maintain.DatabasePlan == nil || len(maintain.Candidates) != 2 {
		t.Fatalf("expected mixed 1 Code + 1 Database batch, got code=%v db=%v cands=%d",
			maintain.CodePlan != nil, maintain.DatabasePlan != nil, len(maintain.Candidates))
	}

	entries := make([]map[string]any, 0, 2)
	for _, cand := range maintain.Candidates {
		switch cand.Domain {
		case cognition.ScopeCode:
			if cand.ExistingEntry == "" {
				t.Fatalf("expected existing Entry on stale Code candidate: %#v", cand)
			}
			entries = append(entries, map[string]any{
				"path":          cand.Path,
				"source_sha256": cand.SourceSHA256,
				"candidate_id":  cand.CandidateID,
				"new_entry":     cand.ExistingEntry,
			})
		case cognition.ScopeDatabase:
			entries = append(entries, map[string]any{
				"object_ref":   cand.ObjectRef,
				"candidate_id": cand.CandidateID,
				"new_entry":    modelAuthoredDatabaseTestEntry(cand.ObjectRef),
			})
		}
	}
	args = map[string]any{
		"code_batch_id": maintain.CodePlan.BatchID,
		"batch_id":      maintain.DatabasePlan.BatchID,
		"entries":       entries,
	}
	return root, maintain, args
}

func TestMixedBatchUnchangedCodeVolumeAppliesAndReplays(t *testing.T) {
	root, _, args := setupMixedUnchangedCodeFixture(t)
	session := connectMCPClient(t, root)

	firstRaw := callVolumeTool(t, session, "aoci_update_entry", args)
	var first autoResult
	if err := json.Unmarshal([]byte(firstRaw), &first); err != nil {
		t.Fatalf("decode first apply: %v\n%s", err, firstRaw)
	}
	if first.Status != autoStatusApplied || !first.Aligned || !first.FormalWritesStarted || first.Applied != 2 {
		t.Fatalf("first mixed Apply with unchanged Code Volume failed: status=%q aligned=%v formal_writes_started=%v applied=%d findings=%#v",
			first.Status, first.Aligned, first.FormalWritesStarted, first.Applied, first.Findings)
	}
	pending, err := cognitiontxn.Pending(root)
	if err != nil || len(pending) != 0 {
		t.Fatalf("expected zero active transactions after Apply, got %v err=%v", pending, err)
	}
	assertVolumeBaselineAligned(t, root, "main.go", "aoci.code.txt", "aoci.database.txt")

	// Resubmitting the identical batch must replay idempotently without receipt_invalid.
	retryRaw := callVolumeTool(t, session, "aoci_update_entry", args)
	var retry autoResult
	if err := json.Unmarshal([]byte(retryRaw), &retry); err != nil {
		t.Fatalf("decode retry apply: %v\n%s", err, retryRaw)
	}
	if retry.Status != autoStatusApplied || !retry.Aligned || retry.Applied != 0 || retry.Metrics.DuplicateApplies != 1 {
		t.Fatalf("identical replay failed: status=%q aligned=%v applied=%d dup=%d findings=%#v",
			retry.Status, retry.Aligned, retry.Applied, retry.Metrics.DuplicateApplies, retry.Findings)
	}
}

func TestMixedBatchUnchangedDatabaseVolumeAppliesAndReplays(t *testing.T) {
	root := databaseCognitionWriteFixture(t, []string{"users"})
	session := connectMCPClient(t, root)
	// First align Database Volume so users has an existing Entry.
	initMaintain := decodeDatabaseMaintain(t, handleDatabaseMaintain(root, "test-version", cognition.ScopeDatabase))
	initApply := decodeAutoResult(t, handleMCPUpdateBatch(root, "test-version", databaseCandidateInput(initMaintain.Plan)))
	if initApply.Status != autoStatusApplied || !initApply.Aligned {
		t.Fatalf("initial database align failed: %#v", initApply)
	}

	// Now change main.go (we will change its Entry text) AND change users schema
	// Evidence (we will resubmit users' Entry text byte-identically so only its
	// Database binding advances).
	writeVolumeTestFile(t, root, "main.go", "package main\n\nfunc main() { println(\"v2\") }\n")
	updatedTable := databaseEvidenceTable("users")
	updatedTable.Columns = append(updatedTable.Columns, dbevidence.Column{
		Ordinal: 2, Name: "updated_at", NativeType: "timestamptz", CanonicalType: "timestamptz", Nullable: true,
	})
	writeDatabaseEvidenceFixture(t, root, []dbevidence.TableEvidence{updatedTable})

	raw := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
	var maintain volumeMaintainResult
	if err := json.Unmarshal([]byte(raw), &maintain); err != nil {
		t.Fatal(err)
	}
	if maintain.CodePlan == nil || maintain.DatabasePlan == nil || len(maintain.Candidates) != 2 {
		t.Fatalf("expected mixed 1 Code + 1 Database batch, got %#v", maintain)
	}
	entries := make([]map[string]any, 0, 2)
	for _, cand := range maintain.Candidates {
		switch cand.Domain {
		case cognition.ScopeCode:
			entries = append(entries, map[string]any{
				"path":          cand.Path,
				"source_sha256": cand.SourceSHA256,
				"candidate_id":  cand.CandidateID,
				"new_entry":     "main.go[CD9S]: F:run the v2 fixture | R:aoci.meta.txt | A:main | S:Keep execution deterministic",
			})
		case cognition.ScopeDatabase:
			if cand.ExistingEntry == "" {
				t.Fatalf("expected existing Entry on stale Database candidate: %#v", cand)
			}
			entries = append(entries, map[string]any{
				"object_ref":   cand.ObjectRef,
				"candidate_id": cand.CandidateID,
				"new_entry":    cand.ExistingEntry,
			})
		}
	}
	args := map[string]any{
		"code_batch_id": maintain.CodePlan.BatchID,
		"batch_id":      maintain.DatabasePlan.BatchID,
		"entries":       entries,
	}

	firstRaw := callVolumeTool(t, session, "aoci_update_entry", args)
	var first autoResult
	if err := json.Unmarshal([]byte(firstRaw), &first); err != nil {
		t.Fatal(err)
	}
	if first.Status != autoStatusApplied || !first.Aligned || !first.FormalWritesStarted || first.Applied != 2 {
		t.Fatalf("first mixed Apply with unchanged Database Volume failed: status=%q aligned=%v formal=%v applied=%d findings=%#v",
			first.Status, first.Aligned, first.FormalWritesStarted, first.Applied, first.Findings)
	}
	pending, err := cognitiontxn.Pending(root)
	if err != nil || len(pending) != 0 {
		t.Fatalf("expected zero active transactions after Apply, got %v err=%v", pending, err)
	}

	retryRaw := callVolumeTool(t, session, "aoci_update_entry", args)
	var retry autoResult
	if err := json.Unmarshal([]byte(retryRaw), &retry); err != nil {
		t.Fatal(err)
	}
	if retry.Status != autoStatusApplied || !retry.Aligned || retry.Applied != 0 || retry.Metrics.DuplicateApplies != 1 {
		t.Fatalf("identical replay failed: %#v", retry)
	}
}

func TestSingleDomainUnchangedVolumeAppliesCleanly(t *testing.T) {
	t.Run("code_only_baseline_advance", func(t *testing.T) {
		root := buildVolumeRepo(t, true, false)
		writeVolumeTestFile(t, root, "main.go", "package main\n\nfunc main() { println(\"touched\") }\n")
		session := connectMCPClient(t, root)
		raw := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
		var maintain volumeMaintainResult
		if err := json.Unmarshal([]byte(raw), &maintain); err != nil {
			t.Fatal(err)
		}
		cand := maintain.Candidates[0]
		applyRaw := callVolumeTool(t, session, "aoci_update_entry", map[string]any{
			"code_batch_id": maintain.CodePlan.BatchID,
			"entries": []map[string]any{{
				"path":          cand.Path,
				"source_sha256": cand.SourceSHA256,
				"candidate_id":  cand.CandidateID,
				"new_entry":     cand.ExistingEntry,
			}},
		})
		var applied autoResult
		if err := json.Unmarshal([]byte(applyRaw), &applied); err != nil {
			t.Fatal(err)
		}
		if applied.Status != autoStatusApplied || !applied.Aligned {
			t.Fatalf("code-only unchanged volume Apply failed: %#v", applied)
		}
		pending, err := cognitiontxn.Pending(root)
		if err != nil || len(pending) != 0 {
			t.Fatalf("unexpected pending receipts: %v err=%v", pending, err)
		}
		assertVolumeBaselineAligned(t, root, "main.go", "aoci.code.txt")
	})

	t.Run("database_only_binding_advance", func(t *testing.T) {
		root := databaseCognitionWriteFixture(t, []string{"users"})
		initMaintain := decodeDatabaseMaintain(t, handleDatabaseMaintain(root, "test-version", cognition.ScopeDatabase))
		initApply := decodeAutoResult(t, handleMCPUpdateBatch(root, "test-version", databaseCandidateInput(initMaintain.Plan)))
		if initApply.Status != autoStatusApplied || !initApply.Aligned {
			t.Fatalf("initial align failed: %#v", initApply)
		}
		updatedTable := databaseEvidenceTable("users")
		updatedTable.Columns = append(updatedTable.Columns, dbevidence.Column{
			Ordinal: 2, Name: "note", NativeType: "text", CanonicalType: "text", Nullable: true,
		})
		writeDatabaseEvidenceFixture(t, root, []dbevidence.TableEvidence{updatedTable})

		session := connectMCPClient(t, root)
		raw := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
		var maintain volumeMaintainResult
		if err := json.Unmarshal([]byte(raw), &maintain); err != nil {
			t.Fatal(err)
		}
		cand := maintain.Candidates[0]
		args := map[string]any{
			"batch_id": maintain.DatabasePlan.BatchID,
			"entries": []map[string]any{{
				"object_ref":   cand.ObjectRef,
				"candidate_id": cand.CandidateID,
				"new_entry":    cand.ExistingEntry,
			}},
		}
		firstRaw := callVolumeTool(t, session, "aoci_update_entry", args)
		var first autoResult
		if err := json.Unmarshal([]byte(firstRaw), &first); err != nil {
			t.Fatal(err)
		}
		if first.Status != autoStatusApplied || !first.Aligned {
			t.Fatalf("database-only unchanged volume Apply failed: %#v", first)
		}
		pending, err := cognitiontxn.Pending(root)
		if err != nil || len(pending) != 0 {
			t.Fatalf("unexpected pending receipts: %v err=%v", pending, err)
		}
		retryRaw := callVolumeTool(t, session, "aoci_update_entry", args)
		var retry autoResult
		if err := json.Unmarshal([]byte(retryRaw), &retry); err != nil {
			t.Fatal(err)
		}
		if retry.Status != autoStatusApplied || !retry.Aligned || retry.Metrics.DuplicateApplies != 1 {
			t.Fatalf("database-only unchanged volume replay failed: %#v", retry)
		}
	})
}

func TestMixedBatchUnchangedCodeVolumeFaultAfterDatabaseBeforeBaselineRecovers(t *testing.T) {
	root, _, args := setupMixedUnchangedCodeFixture(t)
	dbBefore := volumeFileText(t, root, "aoci.database.txt")

	originalSave := saveAtomicBaseline
	saveAtomicBaseline = func(string, *baseline.Baseline) error {
		return errors.New("injected baseline failure after database write")
	}
	t.Cleanup(func() { saveAtomicBaseline = originalSave })

	session := connectMCPClient(t, root)
	interruptedRaw := callVolumeTool(t, session, "aoci_update_entry", args)
	saveAtomicBaseline = originalSave

	var interrupted autoResult
	if err := json.Unmarshal([]byte(interruptedRaw), &interrupted); err != nil {
		t.Fatalf("decode interrupted apply: %v\n%s", err, interruptedRaw)
	}
	if interrupted.Status != autoStatusStopped || interrupted.Aligned {
		t.Fatalf("fault after Database write must stop unaligned: %#v", interrupted)
	}
	if !interrupted.FormalWritesStarted {
		t.Fatalf("formal_writes_started must be true once Database Volume was written: %#v", interrupted)
	}
	if volumeFileText(t, root, "aoci.database.txt") == dbBefore {
		t.Fatal("fixture did not write Database Volume before injected Baseline failure")
	}
	pending, err := cognitiontxn.Pending(root)
	if err != nil || len(pending) != 1 || pending[0].Operation != "entries" {
		t.Fatalf("expected 1 active entries recovery receipt after fault, got %v err=%v", pending, err)
	}

	// Resubmit identical batch after fault clears: must roll forward cleanly.
	recoveredRaw := callVolumeTool(t, session, "aoci_update_entry", args)
	var recovered autoResult
	if err := json.Unmarshal([]byte(recoveredRaw), &recovered); err != nil {
		t.Fatalf("decode recovered apply: %v\n%s", err, recoveredRaw)
	}
	if recovered.Status != autoStatusApplied || !recovered.Aligned {
		t.Fatalf("retry after Database-written/Baseline-failed fault did not recover: %#v", recovered)
	}
	pendingAfter, err := cognitiontxn.Pending(root)
	if err != nil || len(pendingAfter) != 0 {
		t.Fatalf("active receipt was not archived after recovery: %v err=%v", pendingAfter, err)
	}
	assertVolumeBaselineAligned(t, root, "main.go", "aoci.code.txt", "aoci.database.txt")

	finalRaw := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
	var final volumeMaintainResult
	if err := json.Unmarshal([]byte(finalRaw), &final); err != nil {
		t.Fatal(err)
	}
	if !final.Aligned {
		t.Fatalf("repository not aligned after recovery: %#v", final)
	}
}

func TestLegacyRC6ActiveMixedReceiptUpgradesAndRecovers(t *testing.T) {
	// Synthesizes the exact active v4 receipt rc6 left behind on rv85-4:
	// version=4, assets=[database] only, guards=[meta, root] (no code guard),
	// code_batch_id set, database_batch_id + database_bindings set.
	buildRC6StuckRepo := func(t *testing.T, advanceBaseline bool) (string, map[string]any, []AtomicUpdateItem, string) {
		t.Helper()
		root, maintain, args := setupMixedUnchangedCodeFixture(t)
		dbPreRaw, err := os.ReadFile(filepath.Join(root, "aoci.database.txt"))
		if err != nil {
			t.Fatal(err)
		}
		dbPreSHA := governanceBytesSHA256(dbPreRaw)
		metaRaw, err := os.ReadFile(filepath.Join(root, "aoci.meta.txt"))
		if err != nil {
			t.Fatal(err)
		}
		rootRaw, err := os.ReadFile(filepath.Join(root, "aoci.txt"))
		if err != nil {
			t.Fatal(err)
		}
		blPreState, blPreSHA, err := volumeRecoveryBaselinePreimage(root)
		if err != nil {
			t.Fatal(err)
		}

		// Build the exact AtomicUpdateItems matching args so batchKey matches.
		var items []AtomicUpdateItem
		for _, cand := range maintain.Candidates {
			if cand.Domain == cognition.ScopeCode {
				items = append(items, AtomicUpdateItem{
					Path: cand.Path, NewEntry: cand.ExistingEntry,
					SourceSHA256: cand.SourceSHA256, CandidateID: cand.CandidateID,
					BatchID: maintain.CodePlan.BatchID,
				})
			} else {
				items = append(items, AtomicUpdateItem{
					ObjectRef: cand.ObjectRef, NewEntry: modelAuthoredDatabaseTestEntry(cand.ObjectRef),
					CandidateID: cand.CandidateID, BatchID: maintain.DatabasePlan.BatchID,
				})
			}
		}
		plan, fail := planUpdateEntriesAtomic(root, items, false)
		if fail != nil {
			t.Fatalf("plan setup failed: %#v", fail)
		}
		dbTarget := targetByVolume(plan.volumePlan.targets, cognition.ScopeDatabase)
		if dbTarget == nil {
			t.Fatal("expected database target in setup plan")
		}
		// Write Database Volume postimage (as rc6 did).
		if err := afs.AtomicWrite(filepath.Join(root, "aoci.database.txt"), dbTarget.PostRaw); err != nil {
			t.Fatal(err)
		}
		if advanceBaseline {
			// Advance Baseline (as rc6 did before failing in validateVolumePlanPrewrite).
			blState, _, loadErr := baseline.Load(root)
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			for rel, fp := range plan.volumePlan.sourceFingerprints {
				baseline.UpdateOne(blState, rel, asManagedIndexFingerprint(blState, fp))
			}
			for _, rel := range plan.volumePlan.volumePaths {
				fp, hashErr := baseline.HashFile(filepath.Join(root, filepath.FromSlash(rel)))
				if hashErr != nil {
					t.Fatal(hashErr)
				}
				baseline.UpdateOne(blState, rel, asManagedIndexFingerprint(blState, fp))
			}
			for _, b := range plan.volumePlan.databaseBindings {
				if err := baseline.UpdateDatabaseCognitionBinding(blState, b); err != nil {
					t.Fatal(err)
				}
			}
			if err := baseline.Save(root, blState); err != nil {
				t.Fatal(err)
			}
		}
		// Persist the exact rc6-shape active receipt (no "code" asset, no "code" guard).
		rc6Receipt := atomicBatchRecovery{
			Version:          4,
			BatchKey:         plan.batchKey,
			PreIndexSHA256:   plan.indexHash,
			PostIndexSHA256:  plan.finalText,
			BaselinePreState: blPreState,
			BaselinePreSHA:   blPreSHA,
			Assets: []atomicBatchRecoveryAsset{{
				VolumeID:   cognition.ScopeDatabase,
				Path:       "aoci.database.txt",
				PreSHA256:  dbPreSHA,
				PostSHA256: dbTarget.PostSHA,
				Preimage:   dbPreRaw,
			}},
			Guards: []atomicBatchRecoveryGuard{
				{VolumeID: "meta", Path: "aoci.meta.txt", SHA256: governanceBytesSHA256(metaRaw)},
				{VolumeID: "root", Path: "aoci.txt", SHA256: governanceBytesSHA256(rootRaw)},
			},
			CodeBatchID:     maintain.CodePlan.BatchID,
			DatabaseBatchID: maintain.DatabasePlan.BatchID,
		}
		for _, b := range plan.volumePlan.databaseBindings {
			rc6Receipt.DatabaseBindings = append(rc6Receipt.DatabaseBindings, atomicBatchRecoveryDatabaseBinding{
				ObjectRef: b.ObjectRef, SourceID: b.SourceID, EvidenceVersion: b.EvidenceVersion,
				TableEvidenceSHA256: b.TableEvidenceSHA256, EntrySHA256: b.EntrySHA256,
			})
		}
		receiptBytes, err := json.MarshalIndent(rc6Receipt, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		receiptPath := atomicBatchRecoveryPath(root, plan.batchKey)
		if err := os.MkdirAll(filepath.Dir(receiptPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(receiptPath, append(receiptBytes, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return root, args, items, string(dbPreRaw)
	}

	t.Run("after_baseline_advanced_resumes_cleanly", func(t *testing.T) {
		root, args, items, _ := buildRC6StuckRepo(t, true)
		// Rollback must refuse because Baseline already moved past preimage.
		if err := RollbackUpdateEntriesAtomicRecovery(root, items); err == nil || !strings.Contains(err.Error(), "entries_rollback_baseline_changed") {
			t.Fatalf("expected rollback refusal after Baseline advanced, got %v", err)
		}
		// Forward resume via identical resubmission must succeed and archive the receipt.
		session := connectMCPClient(t, root)
		resumedRaw := callVolumeTool(t, session, "aoci_update_entry", args)
		var resumed autoResult
		if err := json.Unmarshal([]byte(resumedRaw), &resumed); err != nil {
			t.Fatalf("decode resumed apply: %v\n%s", err, resumedRaw)
		}
		if resumed.Status != autoStatusApplied || !resumed.Aligned {
			t.Fatalf("upgraded binary failed to resume rc6 stuck receipt: %#v", resumed)
		}
		pending, err := cognitiontxn.Pending(root)
		if err != nil || len(pending) != 0 {
			t.Fatalf("rc6 active receipt still pending after resume: %v err=%v", pending, err)
		}
		finalRaw := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
		var final volumeMaintainResult
		if err := json.Unmarshal([]byte(finalRaw), &final); err != nil {
			t.Fatal(err)
		}
		if !final.Aligned {
			t.Fatalf("repository not aligned after resuming rc6 receipt: %#v", final)
		}
	})

	t.Run("before_baseline_advanced_rollback_restores_preimage", func(t *testing.T) {
		root, _, items, dbPreText := buildRC6StuckRepo(t, false)
		if err := RollbackUpdateEntriesAtomicRecovery(root, items); err != nil {
			t.Fatalf("rollback of rc6 pre-Baseline receipt failed: %v", err)
		}
		if got := volumeFileText(t, root, "aoci.database.txt"); got != dbPreText {
			t.Fatalf("Database Volume was not restored to exact preimage")
		}
		pending, err := cognitiontxn.Pending(root)
		if err != nil || len(pending) != 0 {
			t.Fatalf("rc6 active receipt still pending after rollback: %v err=%v", pending, err)
		}
	})
}

func TestSaveAtomicBatchRecoveryRejectsUnreadableReceiptBeforeWrite(t *testing.T) {
	root := t.TempDir()
	batchKey := strings.Repeat("a", 64)
	invalid := atomicBatchRecovery{
		Version:         4,
		BatchKey:        batchKey,
		PreIndexSHA256:  strings.Repeat("b", 64),
		PostIndexSHA256: strings.Repeat("c", 64),
		// Missing BaselinePreState, Assets, Guards -> must fail before touching disk.
		CodeBatchID: strings.Repeat("d", 64),
	}
	if err := saveValidatedAtomicBatchRecovery(root, invalid); err == nil {
		t.Fatal("saveValidatedAtomicBatchRecovery persisted an unreadable recovery receipt")
	}
	if _, statErr := os.Stat(atomicBatchRecoveryPath(root, batchKey)); !os.IsNotExist(statErr) {
		t.Fatalf("unreadable recovery receipt file must not exist on disk: statErr=%v", statErr)
	}
}

func setupMixedUnchangedDatabaseFixture(t *testing.T) (root string, maintain volumeMaintainResult, args map[string]any) {
	t.Helper()
	root = databaseCognitionWriteFixture(t, []string{"users"})
	session := connectMCPClient(t, root)
	initMaintain := decodeDatabaseMaintain(t, handleDatabaseMaintain(root, "test-version", cognition.ScopeDatabase))
	initApply := decodeAutoResult(t, handleMCPUpdateBatch(root, "test-version", databaseCandidateInput(initMaintain.Plan)))
	if initApply.Status != autoStatusApplied || !initApply.Aligned {
		t.Fatalf("initial database align failed: %#v", initApply)
	}
	writeVolumeTestFile(t, root, "main.go", "package main\n\nfunc main() { println(\"v2\") }\n")
	updatedTable := databaseEvidenceTable("users")
	updatedTable.Columns = append(updatedTable.Columns, dbevidence.Column{
		Ordinal: 2, Name: "updated_at", NativeType: "timestamptz", CanonicalType: "timestamptz", Nullable: true,
	})
	writeDatabaseEvidenceFixture(t, root, []dbevidence.TableEvidence{updatedTable})

	raw := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
	if err := json.Unmarshal([]byte(raw), &maintain); err != nil {
		t.Fatal(err)
	}
	if maintain.CodePlan == nil || maintain.DatabasePlan == nil || len(maintain.Candidates) != 2 {
		t.Fatalf("expected mixed 1 Code + 1 Database batch, got %#v", maintain)
	}
	entries := make([]map[string]any, 0, 2)
	for _, cand := range maintain.Candidates {
		switch cand.Domain {
		case cognition.ScopeCode:
			entries = append(entries, map[string]any{
				"path":          cand.Path,
				"source_sha256": cand.SourceSHA256,
				"candidate_id":  cand.CandidateID,
				"new_entry":     "main.go[CD9S]: F:run the v2 fixture | R:aoci.meta.txt | A:main | S:Keep execution deterministic",
			})
		case cognition.ScopeDatabase:
			if cand.ExistingEntry == "" {
				t.Fatalf("expected existing Entry on stale Database candidate: %#v", cand)
			}
			entries = append(entries, map[string]any{
				"object_ref":   cand.ObjectRef,
				"candidate_id": cand.CandidateID,
				"new_entry":    cand.ExistingEntry,
			})
		}
	}
	args = map[string]any{
		"code_batch_id": maintain.CodePlan.BatchID,
		"batch_id":      maintain.DatabasePlan.BatchID,
		"entries":       entries,
	}
	return root, maintain, args
}

func TestMixedBatchUnchangedVolumeThirdPartyDriftBeforeBaselineFailsClosed(t *testing.T) {
	cases := []struct {
		name               string
		setup              func(*testing.T) (string, volumeMaintainResult, map[string]any)
		writtenRel         string
		unchangedRel       string
		tamperUnchangedFn  func(original string) string
		expectedGuardToken string
	}{
		{
			name:         "code_written_database_tampered_before_baseline",
			setup:        setupMixedUnchangedDatabaseFixture,
			writtenRel:   "aoci.code.txt",
			unchangedRel: "aoci.database.txt",
			tamperUnchangedFn: func(original string) string {
				if !strings.Contains(original, "S:-") {
					return strings.Replace(original, " | S:", " | S:Third-party note; ", 1)
				}
				return strings.Replace(original, "S:-", "S:Third-party database edit", 1)
			},
			expectedGuardToken: cognition.ScopeDatabase,
		},
		{
			name:         "database_written_code_tampered_before_baseline",
			setup:        setupMixedUnchangedCodeFixture,
			writtenRel:   "aoci.database.txt",
			unchangedRel: "aoci.code.txt",
			tamperUnchangedFn: func(original string) string {
				return strings.Replace(original, "run the fixture", "third-party edited fixture", 1)
			},
			expectedGuardToken: cognition.ScopeCode,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, _, args := tc.setup(t)
			baselineBefore, err := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
			if err != nil {
				t.Fatalf("read pre-apply baseline: %v", err)
			}
			unchangedBefore := volumeFileText(t, root, tc.unchangedRel)
			tamperedText := tc.tamperUnchangedFn(unchangedBefore)
			if tamperedText == unchangedBefore {
				t.Fatalf("tamper helper did not modify %s:\n%s", tc.unchangedRel, unchangedBefore)
			}

			// Inject third-party edit to the unchanged sibling Volume right after the
			// written Volume's AtomicWriteCAS succeeds and before Baseline is saved.
			originalWrite := writeAtomicIndex
			tampered := false
			writeAtomicIndex = func(target string, data []byte, expected string) error {
				writeErr := originalWrite(target, data, expected)
				if writeErr == nil && filepath.Base(target) == filepath.Base(tc.writtenRel) && !tampered {
					tampered = true
					if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(tc.unchangedRel)), []byte(tamperedText), 0o644); err != nil {
						return err
					}
				}
				return writeErr
			}
			t.Cleanup(func() { writeAtomicIndex = originalWrite })

			session := connectMCPClient(t, root)
			stoppedRaw := callVolumeTool(t, session, "aoci_update_entry", args)
			writeAtomicIndex = originalWrite

			if !tampered {
				t.Fatalf("expected fault injection after writing %s", tc.writtenRel)
			}
			var stopped autoResult
			if err := json.Unmarshal([]byte(stoppedRaw), &stopped); err != nil {
				t.Fatalf("decode stopped apply: %v\n%s", err, stoppedRaw)
			}
			if stopped.Status != autoStatusStopped || stopped.Aligned || stopped.Applied != 0 || !stopped.FormalWritesStarted {
				t.Fatalf("third-party drift before Baseline must fail closed with recoverable stop: status=%q aligned=%v applied=%d formal=%v raw=%s",
					stopped.Status, stopped.Aligned, stopped.Applied, stopped.FormalWritesStarted, stoppedRaw)
			}
			if !strings.Contains(stoppedRaw, tc.expectedGuardToken) {
				t.Fatalf("expected finding to identify changed guard %q, got:\n%s", tc.expectedGuardToken, stoppedRaw)
			}

			// Baseline must stay byte-for-byte at its preimage, never recording the third-party SHA.
			baselineAfterStop, err := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
			if err != nil {
				t.Fatalf("read baseline after stop: %v", err)
			}
			if string(baselineAfterStop) != string(baselineBefore) {
				t.Fatalf("Baseline was overwritten despite third-party drift on %s", tc.unchangedRel)
			}
			pending, err := cognitiontxn.Pending(root)
			if err != nil || len(pending) != 1 || pending[0].Operation != "entries" {
				t.Fatalf("active entries recovery receipt must remain pending, got %v err=%v", pending, err)
			}

			// Replaying while the third-party bytes remain on disk must still fail closed.
			refusedRaw := callVolumeTool(t, session, "aoci_update_entry", args)
			var refused autoResult
			if err := json.Unmarshal([]byte(refusedRaw), &refused); err != nil {
				t.Fatalf("decode refused replay: %v\n%s", err, refusedRaw)
			}
			if refused.Status == autoStatusApplied || refused.Aligned {
				t.Fatalf("replay must stay refused while %s holds third-party bytes: %s", tc.unchangedRel, refusedRaw)
			}
			baselineAfterRefusal, err := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
			if err != nil || string(baselineAfterRefusal) != string(baselineBefore) {
				t.Fatalf("Baseline changed during refused replay")
			}

			// Restoring the guarded Volume to its original bytes makes the retained receipt recoverable.
			if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(tc.unchangedRel)), []byte(unchangedBefore), 0o644); err != nil {
				t.Fatalf("restore %s: %v", tc.unchangedRel, err)
			}
			recoveredRaw := callVolumeTool(t, session, "aoci_update_entry", args)
			var recovered autoResult
			if err := json.Unmarshal([]byte(recoveredRaw), &recovered); err != nil {
				t.Fatalf("decode recovered apply: %v\n%s", err, recoveredRaw)
			}
			if recovered.Status != autoStatusApplied || !recovered.Aligned || !recovered.FormalWritesStarted {
				t.Fatalf("replay after restoring %s must recover cleanly with formal_writes_started=true: %s", tc.unchangedRel, recoveredRaw)
			}
			if recovered.NextAction != mcpContract(textassets.ContractMaintainActionApplyFinalProofDatabase) {
				t.Fatalf("recovery replay that published Baseline must return final-proof wording, not zero-write wording: %q", recovered.NextAction)
			}
			pendingAfter, err := cognitiontxn.Pending(root)
			if err != nil || len(pendingAfter) != 0 {
				t.Fatalf("active receipt must be archived after recovery, got %v err=%v", pendingAfter, err)
			}
			assertVolumeBaselineAligned(t, root, "main.go", "aoci.code.txt", "aoci.database.txt")
		})
	}
}

func TestReplayAndFingerprintOnlyApplyReportBaselinePublicationTruthfully(t *testing.T) {
	runMixedCrashReplay := func(t *testing.T, setup func(*testing.T) (string, volumeMaintainResult, map[string]any)) {
		t.Helper()
		root, _, args := setup(t)
		baselineBefore, err := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
		if err != nil {
			t.Fatal(err)
		}

		originalSave := saveAtomicBaseline
		saveAtomicBaseline = func(string, *baseline.Baseline) error {
			return errors.New("injected baseline failure after volume CAS")
		}
		t.Cleanup(func() { saveAtomicBaseline = originalSave })

		session := connectMCPClient(t, root)
		cutRaw := callVolumeTool(t, session, "aoci_update_entry", args)
		saveAtomicBaseline = originalSave

		var cut autoResult
		if err := json.Unmarshal([]byte(cutRaw), &cut); err != nil {
			t.Fatalf("decode cut apply: %v\n%s", err, cutRaw)
		}
		if cut.Status != autoStatusStopped || !cut.FormalWritesStarted {
			t.Fatalf("cut apply must stop with formal_writes_started=true: %s", cutRaw)
		}

		// Replay publishes .aoci/baseline.json -> formal_writes_started must be true and copy must not claim zero formal writes.
		replayRaw := callVolumeTool(t, session, "aoci_update_entry", args)
		var replay autoResult
		if err := json.Unmarshal([]byte(replayRaw), &replay); err != nil {
			t.Fatalf("decode replay apply: %v\n%s", err, replayRaw)
		}
		baselineAfterReplay, err := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
		if err != nil {
			t.Fatal(err)
		}
		if string(baselineAfterReplay) == string(baselineBefore) {
			t.Fatal("expected replay to publish updated .aoci/baseline.json")
		}
		if replay.Status != autoStatusApplied || !replay.Aligned || !replay.FormalWritesStarted {
			t.Fatalf("replay publishing Baseline must report formal_writes_started=true: status=%q aligned=%v formal=%v next=%q",
				replay.Status, replay.Aligned, replay.FormalWritesStarted, replay.NextAction)
		}
		if replay.NextAction != mcpContract(textassets.ContractMaintainActionApplyFinalProofDatabase) {
			t.Fatalf("replay that wrote Baseline must return final-proof wording, got %q", replay.NextAction)
		}

		// Third submission changes nothing on disk -> must keep zero-formal-writes reporting.
		noopRaw := callVolumeTool(t, session, "aoci_update_entry", args)
		var noop autoResult
		if err := json.Unmarshal([]byte(noopRaw), &noop); err != nil {
			t.Fatalf("decode noop apply: %v\n%s", err, noopRaw)
		}
		baselineAfterNoop, err := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
		if err != nil {
			t.Fatal(err)
		}
		if string(baselineAfterNoop) != string(baselineAfterReplay) {
			t.Fatal("true zero-change resubmission should not rewrite .aoci/baseline.json")
		}
		if noop.Status != autoStatusApplied || !noop.Aligned || noop.Applied != 0 || noop.Metrics.DuplicateApplies != 1 || noop.FormalWritesStarted {
			t.Fatalf("true zero-change resubmission must keep formal_writes_started=false: %s", noopRaw)
		}
		if noop.NextAction != mcpContract(textassets.ContractMaintainActionApplyDuplicateFinalProof) {
			t.Fatalf("true zero-change resubmission should keep zero-formal-writes duplicate wording, got %q", noop.NextAction)
		}
	}

	t.Run("mixed_unchanged_code_crash_replay", func(t *testing.T) {
		runMixedCrashReplay(t, setupMixedUnchangedCodeFixture)
	})
	t.Run("mixed_unchanged_database_crash_replay", func(t *testing.T) {
		runMixedCrashReplay(t, setupMixedUnchangedDatabaseFixture)
	})
	t.Run("code_only_fingerprint_advance_then_zero_change_resubmit", func(t *testing.T) {
		root := buildVolumeRepo(t, true, false)
		writeVolumeTestFile(t, root, "main.go", "package main\n\nfunc main() { println(\"fingerprint-only\") }\n")
		baselineBefore, err := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
		if err != nil {
			t.Fatal(err)
		}
		session := connectMCPClient(t, root)
		raw := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
		var maintain volumeMaintainResult
		if err := json.Unmarshal([]byte(raw), &maintain); err != nil {
			t.Fatal(err)
		}
		cand := maintain.Candidates[0]
		args := map[string]any{
			"code_batch_id": maintain.CodePlan.BatchID,
			"entries": []map[string]any{{
				"path":          cand.Path,
				"source_sha256": cand.SourceSHA256,
				"candidate_id":  cand.CandidateID,
				"new_entry":     cand.ExistingEntry,
			}},
		}
		firstRaw := callVolumeTool(t, session, "aoci_update_entry", args)
		var first autoResult
		if err := json.Unmarshal([]byte(firstRaw), &first); err != nil {
			t.Fatalf("decode first fingerprint-only apply: %v\n%s", err, firstRaw)
		}
		baselineAfterFirst, err := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
		if err != nil {
			t.Fatal(err)
		}
		if string(baselineAfterFirst) == string(baselineBefore) {
			t.Fatal("expected first fingerprint-only Apply to publish updated .aoci/baseline.json")
		}
		if first.Status != autoStatusApplied || !first.Aligned || !first.FormalWritesStarted {
			t.Fatalf("first fingerprint-only Apply publishing Baseline must report formal_writes_started=true: %s", firstRaw)
		}
		if first.NextAction != mcpContract(textassets.ContractMaintainActionApplyFinalProof) {
			t.Fatalf("first fingerprint-only Apply must return final-proof wording, got %q", first.NextAction)
		}

		// Resubmitting identical batch when Baseline is already current -> true zero-change.
		secondRaw := callVolumeTool(t, session, "aoci_update_entry", args)
		var second autoResult
		if err := json.Unmarshal([]byte(secondRaw), &second); err != nil {
			t.Fatalf("decode second apply: %v\n%s", err, secondRaw)
		}
		baselineAfterSecond, err := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
		if err != nil {
			t.Fatal(err)
		}
		if string(baselineAfterSecond) != string(baselineAfterFirst) {
			t.Fatal("second identical resubmission should not rewrite .aoci/baseline.json")
		}
		if second.Status != autoStatusApplied || !second.Aligned || second.Applied != 0 || second.Metrics.DuplicateApplies != 1 || second.FormalWritesStarted {
			t.Fatalf("second identical resubmission must report formal_writes_started=false: %s", secondRaw)
		}
		if second.NextAction != mcpContract(textassets.ContractMaintainActionApplyDuplicateFinalProof) {
			t.Fatalf("second identical resubmission should keep zero-formal-writes duplicate wording, got %q", second.NextAction)
		}
	})
}

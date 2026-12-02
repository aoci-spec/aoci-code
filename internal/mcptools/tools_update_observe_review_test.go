package mcptools

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitiontxn"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/scopechange"
	"github.com/aoci-spec/aoci-code/internal/volumegovernance"
	"github.com/aoci-spec/aoci-code/textassets"
)

// pendingObserveRepoWithWork is pendingObserveRepo plus one source the Index
// role still has to author, so Maintain has a batch to issue beside the
// pending review.
func pendingObserveRepoWithWork(t *testing.T, automation string) string {
	t.Helper()
	root := pendingObserveRepo(t, automation)
	if err := os.WriteFile(filepath.Join(root, "extra.go"), []byte("package sample\n\nfunc Extra() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func maintainResultOf(t *testing.T, root string) volumeMaintainResult {
	t.Helper()
	var maintain volumeMaintainResult
	if err := json.Unmarshal([]byte(resText(t, handleMaintainInput(root, "test", maintainIn{}, nil))), &maintain); err != nil {
		t.Fatal(err)
	}
	return maintain
}

// The Observe review of 2026-11-01: under a posture that lets the model
// acknowledge, pending Observe evidence no longer stops a Maintain that has
// work to issue. The listing rides beside the batch, the batch confirms it
// through its own observe_review, and one call records the review and
// writes the Entries. Until then the model called observe_review, then
// Maintain again, then the batch.
func TestObserveReviewRidesWithTheBatchUnderAuto(t *testing.T) {
	root := pendingObserveRepoWithWork(t, config.AutomationModeAuto)
	maintain := maintainResultOf(t, root)
	if maintain.Status != autoStatusRepairRequired || maintain.Result != volumegovernance.ResultAuthoringRequired ||
		maintain.NextAction != "author_complete_current_machine_batch" || len(maintain.Candidates) != 1 ||
		maintain.ObserveReview == nil || maintain.ObserveReview.Confirm == nil || maintain.ObserveReview.Confirm.Tool != "aoci_update_entry" {
		t.Fatalf("pending observe evidence beside work must ride with the batch: status=%s result=%s next=%s candidates=%d review=%#v",
			maintain.Status, maintain.Result, maintain.NextAction, len(maintain.Candidates), maintain.ObserveReview)
	}
	if !strings.Contains(strings.Join(maintain.Instructions, "\n"), maintain.ObserveReview.ReviewDigest) {
		t.Fatalf("the instructions do not name the digest to confirm: %v", maintain.Instructions)
	}
	session := connectMCPClient(t, root)
	// A wrong digest is a zero-write repair finding with the current listing.
	arguments := codeBatchArguments(wireCodePlan(maintain))
	arguments["observe_review"] = map[string]any{"review_digest": strings.Repeat("0", 64), "reviewed_by": "codex-agent"}
	stale := applyVolumeBatch(t, session, arguments)
	if stale.Status != autoStatusRepairRequired || stale.Applied != 0 || stale.FormalWritesStarted ||
		len(stale.Findings) != 1 || stale.Findings[0].RuleCode != "observe_review_stale" ||
		stale.ObserveReviewCurrent == nil || stale.ObserveReviewCurrent.ReviewDigest != maintain.ObserveReview.ReviewDigest {
		t.Fatalf("a stale digest must be a zero-write finding with the current listing: %#v", stale)
	}
	// The right digest records the review and writes the Entries in one call.
	arguments["observe_review"] = map[string]any{"review_digest": maintain.ObserveReview.ReviewDigest, "reviewed_by": "codex-agent"}
	applied := applyVolumeBatch(t, session, arguments)
	if applied.Status != autoStatusApplied || !applied.Aligned || applied.Applied != 1 ||
		applied.ObserveReview == nil || applied.ObserveReview.Status != machinecontract.ObserveReviewStatusAcknowledged ||
		applied.ObserveReview.Acknowledged != 1 || applied.ObserveReview.TransactionID == "" ||
		applied.TerminalProof == nil || !applied.TerminalProof.Aligned {
		t.Fatalf("the batch did not record the review and reach aligned: %#v review=%#v", applied, applied.ObserveReview)
	}
	if after := maintainResultOf(t, root); after.ObserveReview != nil || !after.Aligned {
		t.Fatalf("the reviewed evidence still waits after the batch: %#v", after)
	}
	// A spent digest on an aligned repository is a no-op, never a fault.
	if again := applyVolumeBatch(t, session, arguments); again.ObserveReview == nil || again.ObserveReview.Status != machinecontract.ObserveReviewStatusNotPending {
		t.Fatalf("a spent review is not reported as not_pending: %#v", again.ObserveReview)
	}
}

func TestRejectedBatchDoesNotAcknowledgeObserveReview(t *testing.T) {
	for _, defect := range []string{"incomplete", "bad_binding", "empty_entries", "fras", "budget", "first_write_failure"} {
		t.Run(defect, func(t *testing.T) {
			root := pendingObserveRepoWithWork(t, config.AutomationModeAuto)
			if defect == "budget" {
				// Establish the policy before changing the Observe file again.
				activateEnforceBudget(t, root)
				writeVolumeTestFile(t, root, "main_test.go", "package sample\n// pending review after the budget change\n")
			}
			writeVolumeTestFile(t, root, "second.go", "package sample\n\nfunc Second() int { return 3 }\n")
			maintain := maintainResultOf(t, root)
			if len(maintain.Candidates) < 2 || maintain.ObserveReview == nil || maintain.Governance.ManagedScope.ObservedPendingReview != 1 {
				t.Fatalf("fixture must issue multiple Entries and one review: candidates=%d review=%#v", len(maintain.Candidates), maintain.ObserveReview)
			}
			arguments := codeBatchArguments(wireCodePlan(maintain))
			arguments["observe_review"] = map[string]any{"review_digest": maintain.ObserveReview.ReviewDigest, "reviewed_by": "codex-agent"}
			entries := arguments["entries"].([]map[string]any)
			beforeBaseline := volumeFileText(t, root, ".aoci/baseline.json")
			beforeCode := volumeFileText(t, root, "aoci.code.txt")
			switch defect {
			case "incomplete":
				arguments["entries"] = entries[:1]
			case "bad_binding":
				entries[0]["candidate_id"] = strings.Repeat("f", 64)
			case "empty_entries":
				arguments["entries"] = []map[string]any{}
			case "fras":
				entries[0]["new_entry"] = filepath.Base(entries[0]["path"].(string)) + "[CD5S]: F:" + strings.Repeat("x", 1000) + " | R:- | A:- | S:-"
			case "budget":
				relations := make([]string, 8)
				for i := range relations {
					relations[i] = fmt.Sprintf("code:src/relation%02d.go", i)
				}
				entries[0]["new_entry"] = filepath.Base(entries[0]["path"].(string)) + "[CD3S]: F:fixture | R:" + strings.Join(relations, ",") + " | A:- | S:-"
			case "first_write_failure":
				previous := writeAtomicIndex
				writeAtomicIndex = func(string, []byte, string) error { return errors.New("injected first Entry write failure") }
				t.Cleanup(func() { writeAtomicIndex = previous })
			}
			result := applyVolumeBatch(t, connectMCPClient(t, root), arguments)
			if result.Status == autoStatusApplied || result.Applied != 0 || result.FormalWritesStarted || result.ObserveReview != nil {
				t.Errorf("a rejected batch recorded a review or claimed writes: status=%s review=%#v", result.Status, result.ObserveReview)
			}
			expectedRule := map[string]string{
				"bad_binding": "code_candidate_id_mismatch",
				"fras":        "fras_f_too_long",
				"budget":      "entry_field_budget_exceeded",
			}[defect]
			if expectedRule != "" && !slices.ContainsFunc([]cognition.RepairFinding(result.Findings), func(finding cognition.RepairFinding) bool { return finding.RuleCode == expectedRule }) {
				t.Errorf("fixture did not exercise %s: %+v", expectedRule, result.Findings)
			}
			if beforeBaseline != volumeFileText(t, root, ".aoci/baseline.json") || beforeCode != volumeFileText(t, root, "aoci.code.txt") {
				t.Error("rejected batch changed the Baseline or Code Volume")
			}
			if after := maintainResultOf(t, root); after.Governance.ManagedScope.ObservedPendingReview != 1 ||
				after.ObserveReview == nil || after.ObserveReview.ReviewDigest != maintain.ObserveReview.ReviewDigest {
				t.Error("the original Observe review must still be pending")
			}
		})
	}
}

func TestObserveReviewDriftDuringEntryCommitKeepsNewEvidencePending(t *testing.T) {
	root := pendingObserveRepoWithWork(t, config.AutomationModeAuto)
	maintain := maintainResultOf(t, root)
	arguments := codeBatchArguments(wireCodePlan(maintain))
	arguments["observe_review"] = map[string]any{"review_digest": maintain.ObserveReview.ReviewDigest, "reviewed_by": "codex-agent"}
	previous := beforeVolumeBatchCommitLocked
	beforeVolumeBatchCommitLocked = func(root string) {
		writeVolumeTestFile(t, root, "notes.txt", "different Observe bytes after the submitted review\n")
	}
	t.Cleanup(func() { beforeVolumeBatchCommitLocked = previous })
	result := applyVolumeBatch(t, connectMCPClient(t, root), arguments)
	if result.Status != autoStatusApplied || result.Applied != 1 || result.Aligned || !result.FormalWritesStarted ||
		result.ObserveReview != nil || result.ObserveReviewCurrent == nil ||
		result.ObserveReviewCurrent.ReviewDigest == maintain.ObserveReview.ReviewDigest {
		t.Fatalf("the committed Entry should be reported and the changed review remain pending: %#v", result)
	}
	if !slices.ContainsFunc([]cognition.RepairFinding(result.Findings), func(finding cognition.RepairFinding) bool {
		return finding.RuleCode == "observe_review_stale" && finding.Field == "observe_review.review_digest" &&
			finding.Expected == result.ObserveReviewCurrent.ReviewDigest && finding.Actual == maintain.ObserveReview.ReviewDigest
	}) {
		t.Fatalf("mid-apply Observe drift must preserve the structured observe_review_stale finding: %+v", result.Findings)
	}
	if result.NextAction != machinecontract.ObserveReviewActionReviewCurrent {
		t.Fatalf("mid-apply Observe drift must point to review_current_observe_evidence, got %q", result.NextAction)
	}
	if after := maintainResultOf(t, root); after.Governance.ManagedScope.ObservedPendingReview != 1 {
		t.Fatal("an unseen Observe change was acknowledged")
	}
}

func TestObserveReviewWithOptimizationBatchAppliesWithoutDeadlock(t *testing.T) {
	setupOptimizationWithPendingObserve := func(t *testing.T) (string, optimizationMaintainPayload, string) {
		t.Helper()
		root := buildManagedScopeCognitionOptimizationRepo(t, 3)
		cfg, err := config.LoadBase(root)
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.SetAutomationMode(config.AutomationModeAuto); err != nil {
			t.Fatal(err)
		}
		if err := config.Save(root, cfg); err != nil {
			t.Fatal(err)
		}
		session := connectMCPClient(t, root)
		optMaintain := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(3))
		if optMaintain.CodePlan == nil || len(optMaintain.Candidates) != 3 {
			t.Fatalf("expected 3 optimization candidates: %#v", optMaintain)
		}
		// Introduce Observe evidence drift after issuing the optimization batch.
		writeVolumeTestFile(t, root, "optimized/optimization_test.go", "package optimized\n\n// Observe drift while optimization batch is open.\n")
		ordinary := maintainResultOf(t, root)
		if ordinary.ObserveReview == nil || ordinary.Governance.ManagedScope.ObservedPendingReview != 1 {
			t.Fatalf("expected 1 pending Observe review: %#v", ordinary)
		}
		return root, optMaintain, ordinary.ObserveReview.ReviewDigest
	}

	t.Run("rejected_incomplete_then_replaced_applies_and_aligns", func(t *testing.T) {
		root, optMaintain, digest := setupOptimizationWithPendingObserve(t)
		session := connectMCPClient(t, root)
		reviewArg := map[string]any{"review_digest": digest, "reviewed_by": "agy-agent"}

		fullArgs := optimizationUpdateArguments(optMaintain, func(position int, candidate optimizationCandidatePayload) string {
			if position == 0 {
				return refinedOptimizationEntry(t, candidate.ExistingEntry)
			}
			return candidate.ExistingEntry
		})
		fullArgs["observe_review"] = reviewArg
		partialArgs := map[string]any{
			"code_batch_id":  optMaintain.CodePlan.BatchID,
			"entries":        fullArgs["entries"].([]map[string]any)[:2],
			"observe_review": reviewArg,
		}

		baselineBefore := volumeFileText(t, root, ".aoci/baseline.json")
		codeBefore := volumeFileText(t, root, "aoci.code.txt")
		rejected := applyVolumeBatch(t, session, partialArgs)
		if rejected.Status == autoStatusApplied || rejected.Applied != 0 || rejected.FormalWritesStarted || rejected.ObserveReview != nil {
			t.Fatalf("incomplete optimization batch must not acknowledge review or write: %#v", rejected)
		}
		if volumeFileText(t, root, ".aoci/baseline.json") != baselineBefore || volumeFileText(t, root, "aoci.code.txt") != codeBefore {
			t.Fatal("rejected optimization batch mutated Baseline or Code Volume")
		}
		if afterReject := maintainResultOf(t, root); afterReject.Governance.ManagedScope.ObservedPendingReview != 1 {
			t.Fatalf("rejected optimization batch cleared pending Observe review: %#v", afterReject.Governance.ManagedScope)
		}

		// Submitting the complete optimization batch (Replaced > 0) with valid
		// observe_review must archive the Entries receipt before acknowledging
		// Observe, avoiding managed_scope_other_transaction_pending deadlock.
		applied := applyVolumeBatch(t, session, fullArgs)
		if applied.Status != autoStatusApplied || !applied.Aligned || applied.Applied != 1 || !applied.FormalWritesStarted ||
			applied.ObserveReview == nil || applied.ObserveReview.Status != machinecontract.ObserveReviewStatusAcknowledged ||
			applied.Optimization == nil || applied.Optimization.State != "complete" || applied.Optimization.Replaced != 1 {
			t.Fatalf("optimization batch with observe_review did not apply and align cleanly: %#v review=%#v opt=%#v",
				applied, applied.ObserveReview, applied.Optimization)
		}
		assertNoActiveOptimizationRecovery(t, root)
		assertOrdinaryVolumeGovernanceAligned(t, root)
	})

	t.Run("observe_drift_during_optimization_archives_entries_and_recovers_without_deadlock", func(t *testing.T) {
		root, optMaintain, digest := setupOptimizationWithPendingObserve(t)
		session := connectMCPClient(t, root)
		args := optimizationUpdateArguments(optMaintain, func(position int, candidate optimizationCandidatePayload) string {
			if position == 0 {
				return refinedOptimizationEntry(t, candidate.ExistingEntry)
			}
			return candidate.ExistingEntry
		})
		args["observe_review"] = map[string]any{"review_digest": digest, "reviewed_by": "agy-agent"}

		previous := beforeVolumeBatchCommitLocked
		beforeVolumeBatchCommitLocked = func(r string) {
			writeVolumeTestFile(t, r, "optimized/optimization_test.go", "package optimized\n\n// Drifted again during optimization Entries commit.\n")
		}
		t.Cleanup(func() { beforeVolumeBatchCommitLocked = previous })

		stopped := applyVolumeBatch(t, session, args)
		beforeVolumeBatchCommitLocked = previous
		if stopped.Status != autoStatusStopped || stopped.Aligned || !stopped.FormalWritesStarted ||
			stopped.ObserveReview != nil || stopped.ObserveReviewCurrent == nil ||
			stopped.ObserveReviewCurrent.ReviewDigest == digest ||
			stopped.Optimization == nil || stopped.Optimization.State != "checkpoint_recovery_required" {
			t.Fatalf("mid-commit Observe drift during optimization must stop with current review listing: %#v", stopped)
		}
		if !slices.ContainsFunc([]cognition.RepairFinding(stopped.Findings), func(finding cognition.RepairFinding) bool {
			return finding.RuleCode == "observe_review_stale" && finding.Field == "observe_review.review_digest" &&
				finding.Expected == stopped.ObserveReviewCurrent.ReviewDigest && finding.Actual == digest
		}) {
			t.Fatalf("mid-commit Observe drift during optimization must preserve structured observe_review_stale: %+v", stopped.Findings)
		}
		if stopped.NextAction != machinecontract.ObserveReviewActionReviewCurrent {
			t.Fatalf("mid-commit Observe drift during optimization must use review_current_observe_evidence, got %q", stopped.NextAction)
		}
		// Entries receipt was archived into history/, so no active transaction deadlocks recovery.
		assertNoActiveOptimizationRecovery(t, root)

		args["observe_review"] = map[string]any{
			"review_digest": stopped.ObserveReviewCurrent.ReviewDigest,
			"reviewed_by":   "agy-agent",
		}
		recovered := applyVolumeBatch(t, session, args)
		if recovered.Status != autoStatusApplied || !recovered.Aligned ||
			recovered.ObserveReview == nil || recovered.ObserveReview.Status != machinecontract.ObserveReviewStatusAcknowledged ||
			recovered.Optimization == nil || recovered.Optimization.State != "complete" {
			t.Fatalf("retrying optimization with current observe_review digest did not recover: %#v review=%#v opt=%#v",
				recovered, recovered.ObserveReview, recovered.Optimization)
		}
		assertNoActiveOptimizationRecovery(t, root)
		assertOrdinaryVolumeGovernanceAligned(t, root)
	})
}

func TestObserveReviewWithParallelSiblingBatchesAppliesCleanly(t *testing.T) {
	root := pendingObserveRepo(t, config.AutomationModeAuto)
	for i := 1; i <= 4; i++ {
		writeVolumeTestFile(t, root, fmt.Sprintf("part%d.go", i), fmt.Sprintf("package sample\n\nfunc Part%d() int { return %d }\n", i, i))
	}
	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetCodeCognitionBatchEntries(2); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetCodeCognitionParallelBatches(2); err != nil {
		t.Fatal(err)
	}
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}

	session := connectMCPClient(t, root)
	lead := maintainJSON(t, session, nil)
	plan := codePlanOf(t, lead)
	siblings := siblingsOf(plan)
	if len(siblings) != 1 {
		t.Fatalf("expected 1 parallel sibling beside lead, got %#v", siblings)
	}
	sibling := maintainJSON(t, session, map[string]any{"batch_id": siblings[0]["batch_id"]})
	reviewMap, ok := lead["observe_review"].(map[string]any)
	if !ok || reviewMap["review_digest"] == "" {
		t.Fatalf("lead parallel batch must carry pending observe_review: %#v", lead)
	}
	digest := reviewMap["review_digest"].(string)
	reviewArg := map[string]any{"review_digest": digest, "reviewed_by": "agy-agent"}

	buildArgs := func(batch map[string]any) map[string]any {
		candidates := batch["candidates"].([]any)
		entries := make([]map[string]any, 0, len(candidates))
		for _, raw := range candidates {
			cand := raw.(map[string]any)
			rel := cand["path"].(string)
			entries = append(entries, map[string]any{
				"path":          rel,
				"source_sha256": cand["source_sha256"].(string),
				"candidate_id":  cand["candidate_id"].(string),
				"new_entry":     filepath.Base(rel) + "[CD5T]: F:Implement parallel fixture part | R:- | A:- | S:-",
			})
		}
		return map[string]any{
			"code_batch_id":  codePlanOf(t, batch)["batch_id"].(string),
			"entries":        entries,
			"observe_review": reviewArg,
		}
	}

	leadArgs := buildArgs(lead)
	incompleteLead := map[string]any{
		"code_batch_id":  leadArgs["code_batch_id"],
		"entries":        leadArgs["entries"].([]map[string]any)[:1],
		"observe_review": reviewArg,
	}
	baselineBefore := volumeFileText(t, root, ".aoci/baseline.json")
	codeBefore := volumeFileText(t, root, "aoci.code.txt")
	rejected := applyVolumeBatch(t, session, incompleteLead)
	if rejected.Status == autoStatusApplied || rejected.Applied != 0 || rejected.FormalWritesStarted || rejected.ObserveReview != nil {
		t.Fatalf("incomplete parallel sibling must not acknowledge review or write: %#v", rejected)
	}
	if volumeFileText(t, root, ".aoci/baseline.json") != baselineBefore || volumeFileText(t, root, "aoci.code.txt") != codeBefore {
		t.Fatal("rejected parallel sibling mutated Baseline or Code Volume")
	}

	leadApplied := applyVolumeBatch(t, session, leadArgs)
	if leadApplied.Status != autoStatusApplied || leadApplied.Aligned || leadApplied.Applied != 2 || !leadApplied.FormalWritesStarted ||
		leadApplied.ObserveReview == nil || leadApplied.ObserveReview.Status != machinecontract.ObserveReviewStatusAcknowledged {
		t.Fatalf("lead parallel batch did not apply and acknowledge observe_review: %#v review=%#v", leadApplied, leadApplied.ObserveReview)
	}

	siblingApplied := applyVolumeBatch(t, session, buildArgs(sibling))
	if siblingApplied.Status != autoStatusApplied || !siblingApplied.Aligned || siblingApplied.Applied != 2 ||
		siblingApplied.ObserveReview == nil || siblingApplied.ObserveReview.Status != machinecontract.ObserveReviewStatusNotPending {
		t.Fatalf("second parallel sibling did not finish alignment with spent review as not_pending: %#v review=%#v",
			siblingApplied, siblingApplied.ObserveReview)
	}
}

// A posture that needs a person keeps the review a stop: the batch is not
// issued over it, and the person answers in the dialog or the terminal.
func TestObserveReviewStillStopsUnderAReviewPosture(t *testing.T) {
	root := pendingObserveRepoWithWork(t, config.AutomationModeReview)
	maintain := maintainResultOf(t, root)
	if maintain.Status != autoStatusStopped || maintain.NextAction != machinecontract.ActionReviewObservedEvidence ||
		maintain.ObserveReview == nil || maintain.ObserveReview.Confirm == nil || maintain.ObserveReview.Confirm.Tool != "aoci_maintain" {
		t.Fatalf("a review posture must keep the stop: status=%s next=%s review=%#v", maintain.Status, maintain.NextAction, maintain.ObserveReview)
	}
}

func TestObserveReviewStaleSurvivesAlignmentTruncation(t *testing.T) {
	t.Run("optimization_six_observe_files_drift", func(t *testing.T) {
		root := buildManagedScopeCognitionOptimizationRepo(t, 3)
		cfg, err := config.LoadBase(root)
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.SetAutomationMode(config.AutomationModeAuto); err != nil {
			t.Fatal(err)
		}
		if err := config.Save(root, cfg); err != nil {
			t.Fatal(err)
		}
		session := connectMCPClient(t, root)
		optMaintain := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(3))
		if optMaintain.CodePlan == nil || len(optMaintain.Candidates) != 3 {
			t.Fatalf("expected 3 optimization candidates: %#v", optMaintain)
		}
		// Six Observe files drift after the optimization batch is issued (rv92-R2 repro).
		for i := 1; i <= 6; i++ {
			writeVolumeTestFile(t, root, fmt.Sprintf("optimized/obs_%d_test.go", i), fmt.Sprintf("package optimized\n// v1 observe %d\n", i))
		}
		ordinary := maintainResultOf(t, root)
		if ordinary.ObserveReview == nil || ordinary.ObserveReview.Total != 6 {
			t.Fatalf("expected 6 pending Observe files, got %#v", ordinary.ObserveReview)
		}
		initialDigest := ordinary.ObserveReview.ReviewDigest

		args := optimizationUpdateArguments(optMaintain, func(position int, candidate optimizationCandidatePayload) string {
			if position == 0 {
				return refinedOptimizationEntry(t, candidate.ExistingEntry)
			}
			return candidate.ExistingEntry
		})
		args["observe_review"] = map[string]any{"review_digest": initialDigest, "reviewed_by": "agy-agent"}

		// All six Observe files drift again after Entries commit/archive and before Observe acknowledgement.
		previous := beforeVolumeBatchCommitLocked
		beforeVolumeBatchCommitLocked = func(r string) {
			for i := 1; i <= 6; i++ {
				writeVolumeTestFile(t, r, fmt.Sprintf("optimized/obs_%d_test.go", i), fmt.Sprintf("package optimized\n// v2 observe %d\n", i))
			}
		}
		t.Cleanup(func() { beforeVolumeBatchCommitLocked = previous })

		stopped := applyVolumeBatch(t, session, args)
		beforeVolumeBatchCommitLocked = previous

		if stopped.Status != autoStatusStopped || stopped.Aligned || !stopped.FormalWritesStarted ||
			stopped.ObserveReview != nil || stopped.ObserveReviewCurrent == nil ||
			stopped.ObserveReviewCurrent.Total != 6 || stopped.ObserveReviewCurrent.ReviewDigest == initialDigest ||
			stopped.Optimization == nil || stopped.Optimization.State != "checkpoint_recovery_required" {
			t.Fatalf("six-file mid-commit Observe drift must stop with fresh 6-item listing: %#v", stopped)
		}
		if stopped.NextAction != machinecontract.ObserveReviewActionReviewCurrent {
			t.Fatalf("next_action must be %q (not retry_same_cognition_optimization_batch), got %q",
				machinecontract.ObserveReviewActionReviewCurrent, stopped.NextAction)
		}
		if !slices.ContainsFunc([]cognition.RepairFinding(stopped.Findings), func(finding cognition.RepairFinding) bool {
			return finding.RuleCode == "observe_review_stale" &&
				finding.Field == "observe_review.review_digest" &&
				finding.Expected == stopped.ObserveReviewCurrent.ReviewDigest &&
				finding.Actual == initialDigest
		}) {
			t.Fatalf("structured observe_review_stale finding was truncated away under 6-file drift: %+v", stopped.Findings)
		}
		codeAfterFirst := volumeFileText(t, root, "aoci.code.txt")
		assertNoActiveOptimizationRecovery(t, root)

		args["observe_review"] = map[string]any{
			"review_digest": stopped.ObserveReviewCurrent.ReviewDigest,
			"reviewed_by":   "agy-agent",
		}
		recovered := applyVolumeBatch(t, session, args)
		if recovered.Status != autoStatusApplied || !recovered.Aligned || recovered.Applied != 0 ||
			recovered.ObserveReview == nil || recovered.ObserveReview.Status != machinecontract.ObserveReviewStatusAcknowledged ||
			recovered.ObserveReview.Acknowledged != 6 ||
			recovered.Optimization == nil || recovered.Optimization.State != "complete" || recovered.Optimization.Replaced != 1 {
			t.Fatalf("retry with fresh 6-file digest must complete without rewriting Code Volume: %#v review=%#v opt=%#v",
				recovered, recovered.ObserveReview, recovered.Optimization)
		}
		if volumeFileText(t, root, "aoci.code.txt") != codeAfterFirst {
			t.Fatal("retry with fresh digest rewrote aoci.code.txt")
		}
		assertNoActiveOptimizationRecovery(t, root)
		assertOrdinaryVolumeGovernanceAligned(t, root)
	})

	t.Run("ordinary_batch_truncated_alignment_keeps_structured_observe_review_stale", func(t *testing.T) {
		root := pendingObserveRepoWithWork(t, config.AutomationModeAuto)
		maintain := maintainResultOf(t, root)
		initialDigest := maintain.ObserveReview.ReviewDigest
		arguments := codeBatchArguments(wireCodePlan(maintain))
		arguments["observe_review"] = map[string]any{"review_digest": initialDigest, "reviewed_by": "agy-agent"}

		// Exceed MaintainTransportListLimit (20) with 22 pending Observe files so alignment findings truncate.
		previous := beforeVolumeBatchCommitLocked
		beforeVolumeBatchCommitLocked = func(r string) {
			writeVolumeTestFile(t, r, "notes.txt", "changed notes during ordinary commit\n")
			for i := 1; i <= machinecontract.MaintainTransportListLimit+1; i++ {
				writeVolumeTestFile(t, r, fmt.Sprintf("obs_%02d_test.go", i), fmt.Sprintf("package sample\n// obs %d\n", i))
			}
		}
		t.Cleanup(func() { beforeVolumeBatchCommitLocked = previous })

		result := applyVolumeBatch(t, connectMCPClient(t, root), arguments)
		beforeVolumeBatchCommitLocked = previous

		if result.Status != autoStatusApplied || result.Aligned || result.Applied != 1 || !result.FormalWritesStarted ||
			result.ObserveReview != nil || result.ObserveReviewCurrent == nil ||
			result.ObserveReviewCurrent.ReviewDigest == initialDigest {
			t.Fatalf("ordinary batch with mid-commit >20 Observe drift must report committed entry and fresh listing: %#v", result)
		}
		if result.NextAction != machinecontract.ObserveReviewActionReviewCurrent {
			t.Fatalf("ordinary mid-commit drift next_action must be %q, got %q",
				machinecontract.ObserveReviewActionReviewCurrent, result.NextAction)
		}
		if result.FindingsTruncated == nil {
			t.Fatalf("fixture must exercise findings_truncated: finding_count=%d findings=%d", result.FindingCount, len(result.Findings))
		}
		if len(result.Findings) == 0 || result.Findings[0].RuleCode != "observe_review_stale" ||
			result.Findings[0].Field != "observe_review.review_digest" ||
			result.Findings[0].Expected != result.ObserveReviewCurrent.ReviewDigest ||
			result.Findings[0].Actual != initialDigest {
			t.Fatalf("structured observe_review_stale must stay pinned outside alignment truncation: %+v", result.Findings)
		}
	})
}

func TestObserveReviewScopeFailureAfterIntentRoutesToScopeRecovery(t *testing.T) {
	t.Run("optimization_batch_scope_fault_after_intent", func(t *testing.T) {
		root := buildManagedScopeCognitionOptimizationRepo(t, 3)
		cfg, err := config.LoadBase(root)
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.SetAutomationMode(config.AutomationModeAuto); err != nil {
			t.Fatal(err)
		}
		if err := config.Save(root, cfg); err != nil {
			t.Fatal(err)
		}
		session := connectMCPClient(t, root)
		optMaintain := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(3))
		writeVolumeTestFile(t, root, "optimized/optimization_test.go", "package optimized\n// pending observe for scope fault\n")
		ordinary := maintainResultOf(t, root)
		if ordinary.ObserveReview == nil || ordinary.ObserveReview.Total != 1 {
			t.Fatalf("expected 1 pending Observe review, got %#v", ordinary.ObserveReview)
		}
		args := optimizationUpdateArguments(optMaintain, func(position int, candidate optimizationCandidatePayload) string {
			if position == 0 {
				return refinedOptimizationEntry(t, candidate.ExistingEntry)
			}
			return candidate.ExistingEntry
		})
		args["observe_review"] = map[string]any{
			"review_digest": ordinary.ObserveReview.ReviewDigest,
			"reviewed_by":   "agy-agent",
		}

		// rv92-R3 injection point: fail immediately after Scope Intent persistence
		// and before publishing .aoci/baseline.json.
		restoreFault := scopechange.SetTransactionFaultForTest(func(point string) error {
			if point == "after_intent" {
				return errors.New("injected_scope_failure_after_intent")
			}
			return nil
		})
		t.Cleanup(restoreFault)

		stopped := applyVolumeBatch(t, session, args)
		restoreFault()

		if stopped.Status != autoStatusStopped || stopped.Aligned || !stopped.FormalWritesStarted ||
			stopped.ObserveReview != nil || stopped.Optimization == nil ||
			stopped.Optimization.State != "checkpoint_recovery_required" {
			t.Fatalf("scope fault after intent must stop with checkpoint_recovery_required: %#v", stopped)
		}
		if !slices.ContainsFunc([]cognition.RepairFinding(stopped.Findings), func(finding cognition.RepairFinding) bool {
			return strings.Contains(finding.Cause, "injected_scope_failure_after_intent")
		}) {
			t.Fatalf("Apply response must preserve the Scope failure reason in findings: %+v", stopped.Findings)
		}
		scopeIDs, err := cognitiontxn.PendingForOperation(root, scopechange.Operation)
		if err != nil || len(scopeIDs) != 1 {
			t.Fatalf("expected exactly one pending Scope transaction receipt, got ids=%v err=%v", scopeIDs, err)
		}
		txID := scopeIDs[0]
		if stopped.NextAction != machinecontract.MaintainActionClosePendingRecovery {
			t.Fatalf("next_action must be %q (not retry_same_cognition_optimization_batch), got %q",
				machinecontract.MaintainActionClosePendingRecovery, stopped.NextAction)
		}
		joinedCommands := strings.Join(stopped.NextCommands, "\n")
		for _, want := range []string{
			machinecontract.RemediationCommandScopeStatus,
			"scope resume --transaction " + txID + " --json",
			machinecontract.RemediationCommandAgentGuide,
		} {
			if !strings.Contains(joinedCommands, want) {
				t.Fatalf("next_commands must point to Scope recovery (%q): %v", want, stopped.NextCommands)
			}
		}

		codeAfterFirst := volumeFileText(t, root, "aoci.code.txt")
		resumed, err := scopechange.Resume(root, txID)
		if err != nil || resumed == nil || resumed.Status != "applied" {
			t.Fatalf("scopechange.Resume(%s) failed: result=%#v err=%v", txID, resumed, err)
		}
		recovered := applyVolumeBatch(t, session, args)
		if recovered.Status != autoStatusApplied || !recovered.Aligned || recovered.Applied != 0 ||
			recovered.ObserveReview == nil || recovered.ObserveReview.Status != machinecontract.ObserveReviewStatusNotPending ||
			recovered.Optimization == nil || recovered.Optimization.State != "complete" || recovered.Optimization.Replaced != 1 {
			t.Fatalf("retrying original optimization batch after Scope resume must complete with replaced=1: %#v review=%#v opt=%#v",
				recovered, recovered.ObserveReview, recovered.Optimization)
		}
		if volumeFileText(t, root, "aoci.code.txt") != codeAfterFirst {
			t.Fatal("retrying after Scope resume wrote aoci.code.txt a second time")
		}
		assertNoActiveOptimizationRecovery(t, root)
		assertOrdinaryVolumeGovernanceAligned(t, root)
	})

	t.Run("ordinary_batch_scope_fault_after_intent", func(t *testing.T) {
		root := pendingObserveRepoWithWork(t, config.AutomationModeAuto)
		maintain := maintainResultOf(t, root)
		arguments := codeBatchArguments(wireCodePlan(maintain))
		arguments["observe_review"] = map[string]any{
			"review_digest": maintain.ObserveReview.ReviewDigest,
			"reviewed_by":   "agy-agent",
		}
		restoreFault := scopechange.SetTransactionFaultForTest(func(point string) error {
			if point == "after_intent" {
				return errors.New("injected_ordinary_scope_failure_after_intent")
			}
			return nil
		})
		t.Cleanup(restoreFault)

		result := applyVolumeBatch(t, connectMCPClient(t, root), arguments)
		restoreFault()

		if result.Status != autoStatusApplied || result.Aligned || result.Applied != 1 || !result.FormalWritesStarted {
			t.Fatalf("ordinary batch with Scope fault after Entries commit must report committed entry and unaligned state: %#v", result)
		}
		if !slices.ContainsFunc([]cognition.RepairFinding(result.Findings), func(finding cognition.RepairFinding) bool {
			return strings.Contains(finding.Cause, "injected_ordinary_scope_failure_after_intent")
		}) {
			t.Fatalf("ordinary batch must preserve Scope failure reason in findings: %+v", result.Findings)
		}
		scopeIDs, err := cognitiontxn.PendingForOperation(root, scopechange.Operation)
		if err != nil || len(scopeIDs) != 1 {
			t.Fatalf("expected 1 pending Scope receipt, got %v err=%v", scopeIDs, err)
		}
		if result.NextAction != machinecontract.MaintainActionClosePendingRecovery {
			t.Fatalf("ordinary batch next_action must be %q, got %q", machinecontract.MaintainActionClosePendingRecovery, result.NextAction)
		}
		if !strings.Contains(strings.Join(result.NextCommands, "\n"), "scope resume --transaction "+scopeIDs[0]+" --json") {
			t.Fatalf("ordinary batch next_commands must include scope resume --transaction %s: %v", scopeIDs[0], result.NextCommands)
		}
	})
}

func TestOrdinaryBatchReplayWritingObserveAckOmitsZeroFormalWritesWording(t *testing.T) {
	root := pendingObserveRepoWithWork(t, config.AutomationModeAuto)
	maintain := maintainResultOf(t, root)
	if maintain.ObserveReview == nil || maintain.ObserveReview.Total != 1 {
		t.Fatalf("expected 1 pending Observe review, got %#v", maintain.ObserveReview)
	}
	session := connectMCPClient(t, root)

	// Simulate an ordinary batch interrupted between Entries commit and Observe
	// acknowledgement: Entries and its Baseline record commit, while the Observe
	// review remains pending.
	firstArgs := codeBatchArguments(wireCodePlan(maintain))
	first := applyVolumeBatch(t, session, firstArgs)
	if first.Status != autoStatusApplied || first.Aligned || first.Applied != 1 || !first.FormalWritesStarted {
		t.Fatalf("first Entries commit should succeed while Observe remains pending: %#v", first)
	}
	baselineBeforeAck := volumeFileText(t, root, ".aoci/baseline.json")

	// Resubmitting the identical batch with observe_review replays Entries
	// (applied=0, duplicate_applies=1) while acknowledging Observe into Baseline
	// (formal_writes_started=true). The closing wording must NOT claim zero formal writes.
	replayArgs := codeBatchArguments(wireCodePlan(maintain))
	replayArgs["observe_review"] = map[string]any{
		"review_digest": maintain.ObserveReview.ReviewDigest,
		"reviewed_by":   "agy-agent",
	}
	second := applyVolumeBatch(t, session, replayArgs)
	if second.Status != autoStatusApplied || !second.Aligned || second.Applied != 0 ||
		second.Metrics.DuplicateApplies != 1 || !second.FormalWritesStarted ||
		second.ObserveReview == nil || second.ObserveReview.Status != machinecontract.ObserveReviewStatusAcknowledged ||
		second.TerminalProof == nil || !second.TerminalProof.Aligned {
		t.Fatalf("replay finishing Observe acknowledgement must align with formal_writes_started=true: %#v review=%#v",
			second, second.ObserveReview)
	}
	if volumeFileText(t, root, ".aoci/baseline.json") == baselineBeforeAck {
		t.Fatal("Observe acknowledgement must update .aoci/baseline.json")
	}
	if strings.Contains(second.NextAction, "zero formal writes") || strings.Contains(second.NextAction, "正式写入为0") {
		t.Fatalf("replay that wrote Baseline for Observe acknowledgement must not claim zero formal writes: %q", second.NextAction)
	}
	if want := mcpContract(textassets.ContractMaintainActionApplyFinalProof); second.NextAction != want {
		t.Fatalf("expected final proof next_action %q, got %q", want, second.NextAction)
	}

	// A subsequent resubmission performs no formal writes (not_pending) and
	// still uses the zero-write duplicate wording.
	third := applyVolumeBatch(t, session, replayArgs)
	if third.Status != autoStatusApplied || !third.Aligned || third.Applied != 0 ||
		third.Metrics.DuplicateApplies != 1 || third.FormalWritesStarted ||
		third.ObserveReview == nil || third.ObserveReview.Status != machinecontract.ObserveReviewStatusNotPending {
		t.Fatalf("subsequent replay must report not_pending and formal_writes_started=false: %#v review=%#v",
			third, third.ObserveReview)
	}
	if want := mcpContract(textassets.ContractMaintainActionApplyDuplicateFinalProof); third.NextAction != want {
		t.Fatalf("true zero-write duplicate replay must keep duplicate wording %q, got %q", want, third.NextAction)
	}
}

// rv94 M1: Scope publishes the Baseline before it archives its receipt. A
// failure after that publication still left a formal write behind, so a
// replay that only confirms the Observe review must report it as started.
func TestObserveAckFailingAfterBaselinePublishReportsFormalWrites(t *testing.T) {
	root := pendingObserveRepoWithWork(t, config.AutomationModeAuto)
	maintain := maintainResultOf(t, root)
	if maintain.ObserveReview == nil || maintain.ObserveReview.Total != 1 {
		t.Fatalf("expected 1 pending Observe review, got %#v", maintain.ObserveReview)
	}
	session := connectMCPClient(t, root)
	if first := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(maintain))); first.Status != autoStatusApplied || first.Applied != 1 {
		t.Fatalf("first Entries commit should succeed while Observe remains pending: %#v", first)
	}
	baselineBefore := volumeFileText(t, root, ".aoci/baseline.json")
	replayArgs := codeBatchArguments(wireCodePlan(maintain))
	replayArgs["observe_review"] = map[string]any{
		"review_digest": maintain.ObserveReview.ReviewDigest,
		"reviewed_by":   "agy-agent",
	}
	restoreFault := scopechange.SetTransactionFaultForTest(func(point string) error {
		if point == "after_publish__aoci_baseline_json" {
			return errors.New("injected_scope_failure_after_baseline_publish")
		}
		return nil
	})
	t.Cleanup(restoreFault)
	result := applyVolumeBatch(t, session, replayArgs)
	restoreFault()
	if volumeFileText(t, root, ".aoci/baseline.json") == baselineBefore {
		t.Fatal("the injected failure must follow the Baseline publication")
	}
	if result.Applied != 0 || !result.FormalWritesStarted || result.NextAction != machinecontract.MaintainActionClosePendingRecovery {
		t.Fatalf("a Baseline published before the Scope failure must be reported: %#v", result)
	}
}

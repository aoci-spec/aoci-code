package codebatch

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOptimizationReceiptBindsTheIssuanceWithoutChangingOrdinaryPlans(t *testing.T) {
	root := t.TempDir()
	ids := ParallelIdentities{CompositeIdentity: strings.Repeat("a", 64), ScopePolicyIdentity: strings.Repeat("b", 64), CodeVolumePath: "aoci.code.txt", CodeVolumeSHA256: strings.Repeat("c", 64)}
	targets := codeCandidates(2)
	ordinary, publish, err := PrepareBatch(ids, "", targets, targets, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := publish(root); err != nil {
		t.Fatal(err)
	}
	if ordinary.BatchID != receiptHash("code-cognition-batch/v1", ordinary.PlanID, encodeTargets(targetsWithoutCandidateIDs(targets), false)) {
		t.Fatal("changed ordinary batch identity")
	}
	pass := strings.Repeat("d", 64)
	plan, publish, err := PrepareOptimizationBatch(ids, pass, targets, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if plan.PlanID != ordinary.PlanID || plan.BatchID == ordinary.BatchID || plan.Candidates[0].CandidateID == ordinary.Candidates[0].CandidateID {
		t.Fatal("wrong separation of plan, batch and candidate identities")
	}
	if err := publish(root); err != nil {
		t.Fatal(err)
	}
	receipt, err := LoadReceipt(root, plan.BatchID)
	if err != nil || receipt.OptimizationID != pass {
		t.Fatalf("lost pass: %v", err)
	}
	for _, changed := range []string{"", strings.Repeat("f", 64), "broken"} {
		mutated := receipt
		mutated.OptimizationID = changed
		if validateReceipt(mutated) == nil {
			t.Fatalf("accepted edited pass %q", changed)
		}
	}
	receipt.LogicalPlan = ids.CompositeIdentity
	if validateReceipt(receipt) == nil {
		t.Fatal("accepted a sibling as optimization")
	}
	if _, err := LoadReceipt(root, ordinary.BatchID); err != nil {
		t.Fatal(err)
	}
}

func TestLargeCodeCandidatePlansUseCompleteBoundedBatches(t *testing.T) {
	for _, test := range []struct {
		total int
		want  []int
	}{{199, []int{199}}, {200, []int{200}}, {201, []int{200, 1}},
		{394, []int{200, 194}}, {640, []int{200, 200, 200, 40}}} {
		t.Run(fmt.Sprint(test.total), func(t *testing.T) {
			root := t.TempDir()
			remaining := codeCandidates(test.total)
			got := []int{}
			for len(remaining) > 0 {
				plan, err := BuildPlan(root, strings.Repeat("a", 64), strings.Repeat("b", 64),
					"aoci.code.txt", strings.Repeat("c", 64), remaining, 200)
				if err != nil {
					t.Fatal(err)
				}
				if plan.Included > 200 || !plan.CompleteCandidateSetForBatch || plan.Remaining != len(remaining)-plan.Included ||
					plan.ContinuationRequired != (plan.Remaining > 0) {
					t.Fatalf("invalid batch facts: %#v", plan)
				}
				submissions := make([]Submission, 0, len(plan.Candidates))
				for _, candidate := range plan.Candidates {
					submissions = append(submissions, Submission{ObjectRef: candidate.ObjectRef,
						CandidateID: candidate.CandidateID, SourceSHA256: candidate.SourceSHA256})
				}
				if _, err := ValidateSubmission(root, plan.BatchID, plan.CompositeIdentity, plan.ScopePolicyIdentity,
					plan.CodeVolumePath, plan.CodeVolumeSHA256, submissions, false); err != nil {
					t.Fatal(err)
				}
				got = append(got, plan.Included)
				remaining = remaining[plan.Included:]
			}
			if fmt.Sprint(got) != fmt.Sprint(test.want) {
				t.Fatalf("batches=%v want=%v", got, test.want)
			}
		})
	}
}

func TestCodeCandidateReceiptRejectsPartialAndStaleSubmission(t *testing.T) {
	root := t.TempDir()
	candidates := materializeCodeCandidates(t, root, codeCandidates(201))
	plan, err := BuildPlan(root, strings.Repeat("a", 64), strings.Repeat("b", 64), "aoci.code.txt",
		strings.Repeat("c", 64), candidates, 200)
	if err != nil {
		t.Fatal(err)
	}
	submissions := make([]Submission, 0, len(plan.Candidates))
	for _, candidate := range plan.Candidates {
		submissions = append(submissions, Submission{ObjectRef: candidate.ObjectRef,
			CandidateID: candidate.CandidateID, SourceSHA256: candidate.SourceSHA256})
	}
	_, err = ValidateSubmission(root, plan.BatchID, plan.CompositeIdentity, plan.ScopePolicyIdentity,
		plan.CodeVolumePath, plan.CodeVolumeSHA256, submissions[:199], false)
	if err == nil {
		t.Fatal("partial current batch was accepted")
	}
	var submissionErr *SubmissionError
	if !errors.As(err, &submissionErr) || submissionErr.Code != "code_candidate_batch_incomplete" ||
		submissionErr.ExpectedCount != 200 || submissionErr.ActualCount != 199 ||
		len(submissionErr.MissingTargets) != 1 || submissionErr.MissingTargets[0].Path != plan.Candidates[199].Path {
		t.Fatalf("partial submission must return structured missing target evidence: err=%v structured=%+v", err, submissionErr)
	}
	if _, err := ValidateSubmission(root, plan.BatchID, strings.Repeat("d", 64), plan.ScopePolicyIdentity,
		plan.CodeVolumePath, plan.CodeVolumeSHA256, submissions, false); err == nil {
		t.Fatal("stale composite identity was accepted")
	}
	// Submitting an extra unissued target must keep code_candidate_batch_mismatch, never incomplete.
	extra := append(append([]Submission{}, submissions...), Submission{
		ObjectRef: "code:extra.go", CandidateID: strings.Repeat("e", 64), SourceSHA256: strings.Repeat("f", 64),
	})
	_, err = ValidateSubmission(root, plan.BatchID, plan.CompositeIdentity, plan.ScopePolicyIdentity,
		plan.CodeVolumePath, plan.CodeVolumeSHA256, extra, false)
	if err == nil || err.Error() != "code_candidate_batch_mismatch" {
		t.Fatalf("over-submitted batch with unissued target must return code_candidate_batch_mismatch, got %v", err)
	}
	// Modifying a source file on disk turns an incomplete submission into plan_stale.
	driftedPath := filepath.Join(root, filepath.FromSlash(plan.Candidates[199].Path))
	if err := os.WriteFile(driftedPath, []byte("package main\n// drifted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = ValidateSubmission(root, plan.BatchID, plan.CompositeIdentity, plan.ScopePolicyIdentity,
		plan.CodeVolumePath, plan.CodeVolumeSHA256, submissions[:199], false)
	if err == nil || err.Error() != "code_candidate_plan_stale" {
		t.Fatalf("drifted source with partial submission must return code_candidate_plan_stale, got %v", err)
	}
	// Replacing an omitted target with a symlink to an identical-bytes copy must still return plan_stale.
	symlinkRoot := t.TempDir()
	symlinkCandidates := materializeCodeCandidates(t, symlinkRoot, codeCandidates(4))
	symlinkPlan, err := BuildPlan(symlinkRoot, strings.Repeat("a", 64), strings.Repeat("b", 64), "aoci.code.txt",
		strings.Repeat("c", 64), symlinkCandidates, 200)
	if err != nil {
		t.Fatal(err)
	}
	omittedPath := filepath.Join(symlinkRoot, filepath.FromSlash(symlinkPlan.Candidates[3].Path))
	origBytes, err := os.ReadFile(omittedPath)
	if err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(t.TempDir(), "copy.go")
	if err := os.WriteFile(copyPath, origBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(omittedPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(copyPath, omittedPath); err == nil {
		symlinkSubs := make([]Submission, 0, 3)
		for _, candidate := range symlinkPlan.Candidates[:3] {
			symlinkSubs = append(symlinkSubs, Submission{ObjectRef: candidate.ObjectRef,
				CandidateID: candidate.CandidateID, SourceSHA256: candidate.SourceSHA256})
		}
		if _, err := ValidateSubmission(symlinkRoot, symlinkPlan.BatchID, symlinkPlan.CompositeIdentity,
			symlinkPlan.ScopePolicyIdentity, symlinkPlan.CodeVolumePath, symlinkPlan.CodeVolumeSHA256,
			symlinkSubs, false); err == nil || err.Error() != "code_candidate_plan_stale" {
			t.Fatalf("symlink replacing omitted source with identical bytes must return code_candidate_plan_stale, got %v", err)
		}
	}
}

// Packing looks only at deterministic order and the cap, not at entry semantics. Wherever the host points R in the previous batch, outside this batch
// or anywhere else, the makeup of the next batch does not change: relations are annotations the model writes for the model, not a machine scheduling
// constraint, so they can never stall the whole index build because "the relations do not close".
func TestCodeBatchesAreAPureOrderedPrefixIndependentOfEntrySemantics(t *testing.T) {
	root := t.TempDir()
	candidates := codeCandidates(201)
	candidates[0].ExistingEntry = "0000.go[XAA9T]: F:old | R:code:0200.go | A:- | S:-"
	plan, err := BuildPlan(root, strings.Repeat("a", 64), strings.Repeat("b", 64), "aoci.code.txt",
		strings.Repeat("c", 64), candidates, 200)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Included != 200 || plan.Remaining != 1 || !plan.ContinuationRequired {
		t.Fatalf("批次事实不对: %#v", plan)
	}
	for index, candidate := range plan.Candidates {
		if want := fmt.Sprintf("code:%04d.go", index); candidate.ObjectRef != want {
			t.Fatalf("批次不是确定序前缀: [%d]=%s want=%s", index, candidate.ObjectRef, want)
		}
	}
	// The raw text of existing entries is sent down with the batch as usual, for the host's incremental authoring.
	if plan.Candidates[0].ExistingEntry == "" {
		t.Fatal("既有条目原文丢失")
	}
	// The object a relation points at lands in the next batch: entirely legal, and this batch can be submitted and completed as usual.
	submissions := make([]Submission, 0, len(plan.Candidates))
	for _, candidate := range plan.Candidates {
		submissions = append(submissions, Submission{ObjectRef: candidate.ObjectRef,
			CandidateID: candidate.CandidateID, SourceSHA256: candidate.SourceSHA256})
	}
	if _, err := ValidateSubmission(root, plan.BatchID, plan.CompositeIdentity, plan.ScopePolicyIdentity,
		plan.CodeVolumePath, plan.CodeVolumeSHA256, submissions, false); err != nil {
		t.Fatalf("跨批关系不应影响提交: %v", err)
	}
}

func codeCandidates(count int) []Candidate {
	result := make([]Candidate, 0, count)
	for index := 0; index < count; index++ {
		path := fmt.Sprintf("%04d.go", index)
		result = append(result, Candidate{Target: Target{ObjectRef: "code:" + path, Path: path,
			Change: "create", SourceSHA256: fmt.Sprintf("%064x", index+1)}})
	}
	return result
}

func materializeCodeCandidates(t *testing.T, root string, candidates []Candidate) []Candidate {
	t.Helper()
	result := append([]Candidate{}, candidates...)
	for i := range result {
		content := []byte(fmt.Sprintf("package fixture\n// %s\n", result[i].Path))
		full := filepath.Join(root, filepath.FromSlash(result[i].Path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, content, 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(content)
		result[i].SourceSHA256 = hex.EncodeToString(sum[:])
	}
	return result
}

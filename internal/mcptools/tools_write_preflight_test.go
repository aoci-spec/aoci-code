package mcptools

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/codebatch"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/config"
)

func TestCreateBatchInventoryFailureLeavesBaselineUntouched(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"create", codebatch.ErrPlanStale.Error()},
		{"rebind", codebatch.ErrPlanStale.Error()},
		{"new-child-under-lock", "code_candidate_receipt_stale"},
		{"rebind-new-child-under-lock", "code_candidate_receipt_stale"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := buildVolumeRepo(t, true, false)
			writeVolumeTestFile(t, root, "pkg/util.go", "package pkg\n")
			enableProductionManagedScope(t, root)
			session := connectMCPClient(t, root)
			batch := codeBatchArguments(wireCodePlan(maintainVolumeBatch(t, session)))
			if strings.HasPrefix(tc.name, "rebind") {
				if got := applyVolumeBatch(t, session, batch); got.Status != autoStatusApplied {
					t.Fatal(got)
				}
				writeVolumeTestFile(t, root, "pkg/util.go", "package pkg\nfunc Changed() {}\n")
				batch = codeBatchArguments(wireCodePlan(maintainVolumeBatch(t, session)))
			}
			code := volumeFileText(t, root, "aoci.code.txt")
			bl := volumeFileText(t, root, ".aoci/baseline.json")
			if strings.HasSuffix(tc.name, "new-child-under-lock") {
				before := beforeVolumeBatchCommitLocked
				t.Cleanup(func() { beforeVolumeBatchCommitLocked = before })
				beforeVolumeBatchCommitLocked = func(path string) {
					if err := os.Mkdir(filepath.Join(path, "broken"), 0755); err != nil {
						t.Error(err)
						return
					}
					if err := os.WriteFile(filepath.Join(path, "broken", ".git"), []byte("gitdir: ./absent\n"), 0644); err != nil {
						t.Error(err)
					}
				}
			} else {
				writeVolumeTestFile(t, root, "broken/.git", "gitdir: ./absent\n")
			}
			got := applyVolumeBatch(t, session, batch)
			if got.Status != autoStatusStopped || got.FormalWritesStarted || len(got.Findings) == 0 ||
				!strings.Contains(got.Findings[0].Message, tc.want) {
				t.Fatalf("expected %s before publication: %+v", tc.want, got.Findings)
			}
			if volumeFileText(t, root, "aoci.code.txt") != code || volumeFileText(t, root, ".aoci/baseline.json") != bl {
				t.Fatal("a rejected batch changed Code or Baseline bytes")
			}
		})
	}
}

func TestCreateBatchDefersInventoryUntilCommit(t *testing.T) {
	root := buildVolumeRepo(t, true, false)
	writeVolumeTestFile(t, root, "pkg/util.go", "package pkg\n")
	if out, err := exec.Command("git", "init", "-q", filepath.Join(root, "pkg")).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	enableProductionManagedScope(t, root)
	session := connectMCPClient(t, root)
	batch := codeBatchArguments(wireCodePlan(maintainVolumeBatch(t, session)))
	trace := filepath.Join(t.TempDir(), "events")
	t.Setenv("GIT_TRACE2_EVENT", trace)
	scans := func() int {
		data, err := os.ReadFile(trace)
		if err != nil && !os.IsNotExist(err) {
			t.Error(err)
		}
		// Every git process writes one trace2 start event, whatever it runs.
		return strings.Count(string(data), `"event":"start"`)
	}
	before, after := beforeVolumeBatchCommitLocked, beforeAutoAlignmentSnapshot
	t.Cleanup(func() { beforeVolumeBatchCommitLocked, beforeAutoAlignmentSnapshot = before, after })
	pre, locked := -1, -1
	beforeVolumeBatchCommitLocked = func(string) { pre = scans() }
	beforeAutoAlignmentSnapshot = func(string) { locked = scans() }
	got := applyVolumeBatch(t, session, batch)
	if got.Status != autoStatusApplied || !got.Aligned || got.TerminalProof == nil || !got.TerminalProof.Aligned ||
		pre != 0 || locked <= 0 || scans() != locked {
		t.Fatalf("status=%s aligned=%t proof=%+v Git probes at lock=%d after commit=%d after alignment=%d",
			got.Status, got.Aligned, got.TerminalProof, pre, locked, scans())
	}
}

func TestParallelSiblingAdmitsDeferredInventory(t *testing.T) {
	createOnly := []codebatch.Target{{ObjectRef: "code:pkg/a.go", Change: cognition.ImpactChangeCreate}}
	updateOnly := []codebatch.Target{{ObjectRef: "code:pkg/b.go", Change: cognition.ImpactChangeUpdate}}
	mixedTargets := []codebatch.Target{
		{ObjectRef: "code:pkg/a.go", Change: cognition.ImpactChangeCreate},
		{ObjectRef: "code:pkg/b.go", Change: cognition.ImpactChangeUpdate},
	}
	deleteTargets := []codebatch.Target{
		{ObjectRef: "code:pkg/b.go", Change: cognition.ImpactChangeDelete},
	}
	sibling := codebatch.Receipt{LogicalPlan: "plan", Targets: createOnly}
	lone := codebatch.Receipt{Targets: createOnly}

	for _, tc := range []struct {
		name    string
		receipt codebatch.Receipt
	}{
		{"create-sibling", sibling},
		{"create-lone", lone},
		{"update-sibling", codebatch.Receipt{LogicalPlan: "plan", Targets: updateOnly}},
		{"update-lone", codebatch.Receipt{Targets: updateOnly}},
		{"mixed-create-update-sibling", codebatch.Receipt{LogicalPlan: "plan", Targets: mixedTargets}},
		{"mixed-create-update-lone", codebatch.Receipt{Targets: mixedTargets}},
	} {
		if !deferredInventoryAdmissible(tc.receipt, false, false, false, false, true) {
			t.Fatalf("%s should defer its pre-lock inventory", tc.name)
		}
	}
	for _, tc := range []struct {
		name                                        string
		receipt                                     codebatch.Receipt
		dryRun, underLock, recovering, db, codeOnly bool
	}{
		{"preview-sibling", sibling, true, false, false, false, true},
		{"under-lock-sibling", sibling, false, true, false, false, true},
		{"recovery-sibling", sibling, false, false, true, false, true},
		{"database-sibling", sibling, false, false, false, true, true},
		{"mixed-non-code-sibling", sibling, false, false, false, false, false},
		{"delete-sibling", codebatch.Receipt{LogicalPlan: "plan", Targets: deleteTargets}, false, false, false, false, true},
		{"empty-targets-sibling", codebatch.Receipt{LogicalPlan: "plan"}, false, false, false, false, true},
		{"preview-lone", lone, true, false, false, false, true},
		{"under-lock-lone", lone, false, true, false, false, true},
		{"recovery-lone", lone, false, false, true, false, true},
		{"database-lone", lone, false, false, false, true, true},
		{"mixed-non-code-lone", lone, false, false, false, false, false},
		{"delete-lone", codebatch.Receipt{Targets: deleteTargets}, false, false, false, false, true},
	} {
		if deferredInventoryAdmissible(tc.receipt, tc.dryRun, tc.underLock, tc.recovering, tc.db, tc.codeOnly) {
			t.Fatalf("%s must keep its pre-lock assessment", tc.name)
		}
	}
}

func buildCreateOnlyParallelSiblingFixture(t *testing.T, withChildGit bool) (string, volumeMaintainResult, volumeMaintainResult) {
	t.Helper()
	root := buildVolumeRepo(t, true, false)
	for i := 1; i <= 8; i++ {
		writeVolumeTestFile(t, root, fmt.Sprintf("pkg/f%03d.go", i), fmt.Sprintf("package pkg\nfunc F%03d() int { return %d }\n", i, i))
	}
	if withChildGit {
		if out, err := exec.Command("git", "init", "-q", filepath.Join(root, "pkg")).CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, out)
		}
	}
	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetCodeCognitionBatchEntries(3); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetCodeCognitionParallelBatches(3); err != nil {
		t.Fatal(err)
	}
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	enableProductionManagedScope(t, root)
	session := connectMCPClient(t, root)
	siblingA := maintainVolumeBatch(t, session)
	if siblingA.CodePlan == nil || siblingA.CodePlan.LogicalPlan == "" || len(siblingA.CodePlan.Siblings) == 0 {
		t.Fatalf("expected non-empty parallel logical plan with siblings, got: %#v", siblingA.CodePlan)
	}
	assertAllCreateCandidates := func(label string, res volumeMaintainResult) {
		if len(res.Candidates) == 0 {
			t.Fatalf("%s: expected create candidates, got none", label)
		}
		for _, c := range res.Candidates {
			if c.Change != cognition.ImpactChangeCreate {
				t.Fatalf("%s: expected create-only candidate, got %+v", label, c)
			}
		}
	}
	assertAllCreateCandidates("siblingA", siblingA)
	fetchedID := siblingA.CodePlan.Siblings[0].BatchID
	raw := callVolumeTool(t, session, "aoci_maintain", map[string]any{"batch_id": fetchedID})
	var siblingB volumeMaintainResult
	if err := json.Unmarshal([]byte(raw), &siblingB); err != nil {
		t.Fatalf("decode sibling B maintain: %v\n%s", err, raw)
	}
	if siblingB.Status != autoStatusRepairRequired || siblingB.CodePlan == nil || siblingB.CodePlan.LogicalPlan == "" || siblingB.CodePlan.BatchID != fetchedID {
		t.Fatalf("expected sibling B batch %s, got: %#v", fetchedID, siblingB)
	}
	assertAllCreateCandidates("siblingB", siblingB)
	return root, siblingA, siblingB
}

func TestParallelSiblingDefersInventoryUntilCommit(t *testing.T) {
	root, siblingA, siblingB := buildCreateOnlyParallelSiblingFixture(t, true)
	session := connectMCPClient(t, root)

	for _, tc := range []struct {
		name  string
		batch volumeMaintainResult
	}{
		{"first-sibling", siblingA},
		{"second-sibling", siblingB},
	} {
		trace := filepath.Join(t.TempDir(), tc.name+"-events")
		t.Setenv("GIT_TRACE2_EVENT", trace)
		scans := func() int {
			data, err := os.ReadFile(trace)
			if err != nil && !os.IsNotExist(err) {
				t.Error(err)
			}
			// Every git process writes one trace2 start event, whatever it runs.
			return strings.Count(string(data), `"event":"start"`)
		}
		before, after := beforeVolumeBatchCommitLocked, beforeAutoAlignmentSnapshot
		pre, locked := -1, -1
		beforeVolumeBatchCommitLocked = func(string) { pre = scans() }
		beforeAutoAlignmentSnapshot = func(string) { locked = scans() }
		got := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(tc.batch)))
		beforeVolumeBatchCommitLocked, beforeAutoAlignmentSnapshot = before, after
		if got.Status != autoStatusApplied || pre != 0 || locked <= 0 || scans() != locked {
			t.Fatalf("%s: status=%s Git probes at lock=%d after commit=%d after alignment=%d",
				tc.name, got.Status, pre, locked, scans())
		}
	}
}

func TestUpdateBatchDefersInventoryAndReusesLockedSnapshotForAlignmentAndProof(t *testing.T) {
	for _, tc := range []struct {
		name           string
		keepEntryBytes bool
	}{
		{"update-with-new-entry", false},
		{"update-baseline-only-rebind", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := buildVolumeRepo(t, true, false)
			writeVolumeTestFile(t, root, "pkg/util.go", "package pkg\n")
			if out, err := exec.Command("git", "init", "-q", filepath.Join(root, "pkg")).CombinedOutput(); err != nil {
				t.Fatalf("git init: %v: %s", err, out)
			}
			enableProductionManagedScope(t, root)
			session := connectMCPClient(t, root)
			firstBatch := codeBatchArguments(wireCodePlan(maintainVolumeBatch(t, session)))
			if got := applyVolumeBatch(t, session, firstBatch); got.Status != autoStatusApplied || !got.Aligned {
				t.Fatalf("initial build failed: %+v", got)
			}

			writeVolumeTestFile(t, root, "pkg/util.go", "package pkg\nfunc Updated() int { return 1 }\n")
			plan := wireCodePlan(maintainVolumeBatch(t, session))
			args := codeBatchArguments(plan)
			if !tc.keepEntryBytes {
				entries := args["entries"].([]map[string]any)
				entries[0]["new_entry"] = "util.go[CD7T]: F:Provides the updated package utility helper for preflight verification | R:- | A:Updated | S:-"
			}

			trace := filepath.Join(t.TempDir(), "events")
			t.Setenv("GIT_TRACE2_EVENT", trace)
			scans := func() int {
				data, err := os.ReadFile(trace)
				if err != nil && !os.IsNotExist(err) {
					t.Error(err)
				}
				return strings.Count(string(data), `"event":"start"`)
			}
			before, after := beforeVolumeBatchCommitLocked, beforeAutoAlignmentSnapshot
			t.Cleanup(func() { beforeVolumeBatchCommitLocked, beforeAutoAlignmentSnapshot = before, after })
			pre, locked := -1, -1
			beforeVolumeBatchCommitLocked = func(string) { pre = scans() }
			beforeAutoAlignmentSnapshot = func(string) { locked = scans() }

			got := applyVolumeBatch(t, session, args)
			if got.Status != autoStatusApplied || !got.Aligned || got.TerminalProof == nil || !got.TerminalProof.Aligned {
				t.Fatalf("expected aligned apply with terminal_proof, got %+v", got)
			}
			if pre != 0 || locked <= 0 || scans() != locked {
				t.Fatalf("expected single locked inventory pass with zero pre-lock and zero post-commit git probes: at lock=%d after commit=%d after alignment=%d",
					pre, locked, scans())
			}
		})
	}
}

func TestAlignmentSnapshotReuseFallsBackWhenConfigChangesBeforeLock(t *testing.T) {
	root := buildVolumeRepo(t, true, false)
	writeVolumeTestFile(t, root, "pkg/util.go", "package pkg\n")
	if out, err := exec.Command("git", "init", "-q", filepath.Join(root, "pkg")).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	enableProductionManagedScope(t, root)
	session := connectMCPClient(t, root)
	batch := codeBatchArguments(wireCodePlan(maintainVolumeBatch(t, session)))

	trace := filepath.Join(t.TempDir(), "events")
	t.Setenv("GIT_TRACE2_EVENT", trace)
	scans := func() int {
		data, err := os.ReadFile(trace)
		if err != nil && !os.IsNotExist(err) {
			t.Error(err)
		}
		return strings.Count(string(data), `"event":"start"`)
	}
	after := beforeAutoAlignmentSnapshot
	t.Cleanup(func() { beforeAutoAlignmentSnapshot = after })
	locked := -1
	beforeAutoAlignmentSnapshot = func(path string) {
		locked = scans()
		// Mutate team config between commit and alignment lock so the snapshot
		// guard must invalidate the committed snapshot and rescan.
		cfg, err := config.LoadBase(path)
		if err != nil {
			t.Error(err)
			return
		}
		cfg.ExcludeDirs = append(cfg.ExcludeDirs, "tmp-extra")
		if err := config.Save(path, cfg); err != nil {
			t.Error(err)
		}
	}

	got := applyVolumeBatch(t, session, batch)
	if got.Status != autoStatusApplied || got.Aligned || got.TerminalProof != nil {
		t.Fatalf("config mutation before alignment must surface unaligned scope change, got %+v", got)
	}
	if locked <= 0 || scans() <= locked {
		t.Fatalf("expected alignment to rescan after config change: after commit=%d after alignment=%d", locked, scans())
	}
}

func TestParallelSiblingInventoryFailureUnderLockLeavesBaselineUntouched(t *testing.T) {
	for _, tc := range []struct {
		name           string
		applyFirstWait bool
	}{
		{"first-sibling-new-child-under-lock", false},
		{"second-sibling-new-child-under-lock", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, siblingA, siblingB := buildCreateOnlyParallelSiblingFixture(t, false)
			session := connectMCPClient(t, root)
			target := siblingA
			if tc.applyFirstWait {
				if got := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(siblingA))); got.Status != autoStatusApplied {
					t.Fatalf("first sibling setup apply failed: %+v", got)
				}
				target = siblingB
			}
			code := volumeFileText(t, root, "aoci.code.txt")
			bl := volumeFileText(t, root, ".aoci/baseline.json")

			before := beforeVolumeBatchCommitLocked
			t.Cleanup(func() { beforeVolumeBatchCommitLocked = before })
			beforeVolumeBatchCommitLocked = func(path string) {
				if err := os.Mkdir(filepath.Join(path, "broken"), 0o755); err != nil {
					t.Error(err)
					return
				}
				if err := os.WriteFile(filepath.Join(path, "broken", ".git"), []byte("gitdir: ./absent\n"), 0o644); err != nil {
					t.Error(err)
				}
			}

			got := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(target)))
			if got.Status != autoStatusStopped || got.FormalWritesStarted || len(got.Findings) == 0 ||
				!strings.Contains(got.Findings[0].Message, "code_candidate_receipt_stale") {
				t.Fatalf("expected code_candidate_receipt_stale before publication: status=%s formal=%t findings=%+v",
					got.Status, got.FormalWritesStarted, got.Findings)
			}
			if volumeFileText(t, root, "aoci.code.txt") != code || volumeFileText(t, root, ".aoci/baseline.json") != bl {
				t.Fatal("a rejected parallel sibling changed Code or Baseline bytes")
			}
		})
	}
}

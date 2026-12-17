package mcptools

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/codebatch"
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
	if got.Status != autoStatusApplied || pre != 0 || locked <= 0 || scans() <= locked {
		t.Fatalf("status=%s Git probes at lock=%d after commit=%d after alignment=%d", got.Status, pre, locked, scans())
	}
}

func TestParallelSiblingKeepsPreLockAssessment(t *testing.T) {
	if deferredInventoryAdmissible(codebatch.Receipt{LogicalPlan: "plan"}, false, false, false, false, true) {
		t.Fatal("a parallel sibling must keep its pre-lock assessment")
	}
	if !deferredInventoryAdmissible(codebatch.Receipt{}, false, false, false, false, true) {
		t.Fatal("a lone create-only batch should defer its inventory")
	}
}

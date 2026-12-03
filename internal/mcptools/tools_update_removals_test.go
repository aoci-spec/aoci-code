package mcptools

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/volumegovernance"
)

// Orphans of 2026-11-01: a Code Entry whose file is gone no longer stops
// Maintain. It rides beside the batch as an orphan_remove_candidate, the
// batch drops it through removals in the same transaction, and the Apply's
// terminal proof reports aligned. Until then the Agent removed each orphan
// with its own aoci_remove_entry call and called Maintain again.
func TestUpdateBatchRemovesOrphansInTheSameTransaction(t *testing.T) {
	root := buildHeldSourcesVolumeRepo(t, true)
	session := connectMCPClient(t, root)
	maintain := maintainVolumeResult(t, root)
	if maintain.Status != autoStatusRepairRequired || maintain.Result != volumegovernance.ResultAuthoringRequired ||
		strings.Join(maintain.OrphanRemovals, ",") != "code:gone.go" || heldCandidatePaths(maintain) != "pkg/util.go" {
		t.Fatalf("an orphan beside authoring work must not block: status=%s result=%s orphans=%v candidates=%s",
			maintain.Status, maintain.Result, maintain.OrphanRemovals, heldCandidatePaths(maintain))
	}
	if !strings.Contains(strings.Join(maintain.Instructions, "\n"), "removals") {
		t.Fatalf("the instructions do not tell the model to drop the orphans in this batch: %v", maintain.Instructions)
	}
	arguments := codeBatchArguments(wireCodePlan(maintain))
	arguments["removals"] = []map[string]any{{"path": "code:gone.go"}}
	applied := applyVolumeBatch(t, session, arguments)
	if applied.Status != autoStatusApplied || !applied.Aligned || applied.Applied != 2 {
		t.Fatalf("the batch with a removal did not apply to aligned: %#v", applied)
	}
	if applied.TerminalProof == nil || !applied.TerminalProof.Aligned || applied.TerminalProof.GuideNextAction != "none" {
		t.Fatalf("the terminal proof does not close the task: %#v", applied.TerminalProof)
	}
	code, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(code), "gone.go[") || !strings.Contains(string(code), "util.go[") {
		t.Fatalf("the Code Volume after the batch:\n%s", code)
	}
	state, _, err := baseline.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint, err := baseline.HashFile(filepath.Join(root, "aoci.code.txt"))
	if err != nil || state.Files["aoci.code.txt"].SHA256 != fingerprint.SHA256 {
		t.Fatalf("the Baseline does not bind the Volume the batch wrote: %v", err)
	}
}

func TestExplicitCodeBatchCannotOmitAllEntriesBesideRemoval(t *testing.T) {
	root := buildHeldSourcesVolumeRepo(t, true)
	session := connectMCPClient(t, root)
	maintain := maintainVolumeResult(t, root)
	if maintain.CodePlan == nil || len(maintain.Candidates) == 0 || len(maintain.OrphanRemovals) != 1 {
		t.Fatal("fixture needs Code candidates and an orphan")
	}
	beforeBaseline := volumeFileText(t, root, ".aoci/baseline.json")
	beforeCode := volumeFileText(t, root, "aoci.code.txt")
	removals := []map[string]any{{"path": maintain.OrphanRemovals[0]}}
	result := applyVolumeBatch(t, session, map[string]any{"entries": []any{}, "removals": removals, "code_batch_id": maintain.CodePlan.BatchID})
	if result.Status == autoStatusApplied || result.Applied != 0 || result.FormalWritesStarted || len(result.Findings) != 1 ||
		(result.Findings[0].Code != "code_candidate_batch_incomplete" && !strings.Contains(result.Findings[0].Cause, "code_candidate_batch_incomplete")) ||
		beforeBaseline != volumeFileText(t, root, ".aoci/baseline.json") || beforeCode != volumeFileText(t, root, "aoci.code.txt") {
		t.Fatalf("omitting all issued Code entries must refuse the whole request: status=%s applied=%d findings=%+v", result.Status, result.Applied, result.Findings)
	}
	// Passing an explicit code_batch_id with empty entries and no removals must
	// also run receipt validation instead of falling through.
	emptyOnly := applyVolumeBatch(t, session, map[string]any{"entries": []any{}, "code_batch_id": maintain.CodePlan.BatchID})
	if emptyOnly.Status == autoStatusApplied || emptyOnly.Applied != 0 || emptyOnly.FormalWritesStarted || len(emptyOnly.Findings) != 1 ||
		(emptyOnly.Findings[0].Code != "code_candidate_batch_incomplete" && !strings.Contains(emptyOnly.Findings[0].Cause, "code_candidate_batch_incomplete")) ||
		beforeBaseline != volumeFileText(t, root, ".aoci/baseline.json") || beforeCode != volumeFileText(t, root, "aoci.code.txt") {
		t.Fatalf("explicit code_batch_id with empty entries must be refused: status=%s applied=%d findings=%+v", emptyOnly.Status, emptyOnly.Applied, emptyOnly.Findings)
	}
	// A bogus explicit code_batch_id beside a removal must still fail receipt
	// lookup rather than being misclassified as a valid incomplete batch.
	bogus := applyVolumeBatch(t, session, map[string]any{"entries": []any{}, "removals": removals, "code_batch_id": "not-a-valid-batch-id"})
	if bogus.Status != autoStatusStopped || bogus.Applied != 0 || bogus.FormalWritesStarted ||
		strings.Contains(bogus.Findings[0].Cause, "code_candidate_batch_incomplete") ||
		beforeBaseline != volumeFileText(t, root, ".aoci/baseline.json") || beforeCode != volumeFileText(t, root, "aoci.code.txt") {
		t.Fatalf("bogus code_batch_id beside removal must fail receipt lookup: status=%s findings=%+v", bogus.Status, bogus.Findings)
	}
	result = applyVolumeBatch(t, session, map[string]any{"removals": removals})
	if result.Status != autoStatusApplied || result.Applied != 1 || strings.Contains(volumeFileText(t, root, "aoci.code.txt"), "gone.go[") {
		t.Fatalf("standalone removal must still work: status=%s applied=%d", result.Status, result.Applied)
	}
}

// A removal is admitted only for an orphan the facts report. Naming a live
// Entry is a repair finding with zero writes, and the model drops it.
func TestRemovalOfALiveEntryIsRefusedWithZeroWrites(t *testing.T) {
	root := buildHeldSourcesVolumeRepo(t, true)
	session := connectMCPClient(t, root)
	before, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
	if err != nil {
		t.Fatal(err)
	}
	indexed := ""
	for _, line := range strings.Split(string(before), "\n") {
		if strings.Contains(line, "[") && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "===") {
			indexed = strings.SplitN(line, "[", 2)[0]
			break
		}
	}
	if indexed == "" {
		t.Fatalf("fixture has no live Entry to refuse:\n%s", before)
	}
	result := applyVolumeBatch(t, session, map[string]any{"removals": []map[string]any{{"path": indexed}}})
	if result.Status != autoStatusRepairRequired || result.Applied != 0 || result.FormalWritesStarted ||
		len(result.Findings) != 1 || result.Findings[0].RuleCode != "removal_target_not_orphan" ||
		result.Findings[0].Field != "removals[].path" {
		t.Fatalf("a live Entry's removal must be a zero-write repair finding: %#v", result)
	}
	after, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
	if err != nil || string(after) != string(before) {
		t.Fatalf("the refused removal touched the Volume: %v", err)
	}
	missing := applyVolumeBatch(t, session, map[string]any{"removals": []map[string]any{{"path": "never/indexed.go"}}})
	if missing.Status != autoStatusRepairRequired || len(missing.Findings) != 1 || missing.Findings[0].RuleCode != "removal_target_missing" {
		t.Fatalf("a removal of an unindexed path must name removal_target_missing: %#v", missing)
	}
}

// With nothing to author, Maintain still has orphans to drop: it answers
// remove_orphans_in_update_batch and one call with removals alone closes
// them.
func TestMaintainWithOnlyOrphansAsksForRemovalsInTheBatch(t *testing.T) {
	root := buildHeldSourcesVolumeRepo(t, true)
	session := connectMCPClient(t, root)
	maintain := maintainVolumeResult(t, root)
	arguments := codeBatchArguments(wireCodePlan(maintain))
	arguments["removals"] = []map[string]any{{"path": "gone.go"}}
	if applied := applyVolumeBatch(t, session, arguments); applied.Status != autoStatusApplied || !applied.Aligned {
		t.Fatalf("fixture did not reach aligned: %#v", applied)
	}
	codePath := filepath.Join(root, "aoci.code.txt")
	text, err := os.ReadFile(codePath)
	if err != nil {
		t.Fatal(err)
	}
	text = append(text, []byte("vanished.go[CD5T]: F:was removed from the tree too | R:- | A:- | S:-\n")...)
	if err := os.WriteFile(codePath, text, 0o644); err != nil {
		t.Fatal(err)
	}
	state, _, err := baseline.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint, err := baseline.HashFile(codePath)
	if err != nil {
		t.Fatal(err)
	}
	state.Files["aoci.code.txt"] = fingerprint
	if err := baseline.Save(root, state); err != nil {
		t.Fatal(err)
	}
	again := maintainVolumeResult(t, root)
	if again.Status != autoStatusRepairRequired || again.NextAction != machinecontract.MaintainActionRemoveOrphansInBatch ||
		again.Batch.NextAction != again.NextAction || len(again.Candidates) != 0 ||
		strings.Join(again.OrphanRemovals, ",") != "code:pkg/vanished.go" || len(again.Instructions) == 0 {
		t.Fatalf("orphans without authoring work must ask for removals in the batch: status=%s next=%s batch_next=%s orphans=%v instructions=%v",
			again.Status, again.NextAction, again.Batch.NextAction, again.OrphanRemovals, again.Instructions)
	}
	closed := applyVolumeBatch(t, session, map[string]any{"removals": []map[string]any{{"path": "code:pkg/vanished.go"}}})
	if closed.Status != autoStatusApplied || !closed.Aligned || closed.Applied != 1 || closed.TerminalProof == nil || !closed.TerminalProof.Aligned {
		t.Fatalf("removals alone did not close the orphans: %#v", closed)
	}
}

// Locks that pre-existing Entries whose paths match AOCI reserved atomic
// staging or CAS exchange filenames (e.g. authored by an older binary after a
// crash, or for a tracked file of that shape) surface as Orphans on upgrade,
// align in one removal batch with zero manual edits, and clear their
// index-role records from .aoci/baseline.json.
func TestUpgradePhantomStagingEntryBecomesOrphanAndClearsBaselineOnRemoval(t *testing.T) {
	root := buildHeldSourcesVolumeRepo(t, true)
	session := connectMCPClient(t, root)
	maintain := maintainVolumeResult(t, root)
	arguments := codeBatchArguments(wireCodePlan(maintain))
	arguments["removals"] = []map[string]any{{"path": "gone.go"}}
	if applied := applyVolumeBatch(t, session, arguments); applied.Status != autoStatusApplied || !applied.Aligned {
		t.Fatalf("fixture did not reach aligned: %#v", applied)
	}

	strayBase := ".aoci-tmp-2806959385"
	casIntentBase := "aoci.code.txt.aoci-cas.intent"
	stray := "pkg/" + strayBase
	casIntent := "pkg/" + casIntentBase
	for _, rel := range []string{stray, casIntent} {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(rel)), []byte("#AOCI-CODE-VOLUME: 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	codePath := filepath.Join(root, "aoci.code.txt")
	text, err := os.ReadFile(codePath)
	if err != nil {
		t.Fatal(err)
	}
	extraLines := strayBase + "[CD5T]: F:Phantom staging entry authored by older binary | R:- | A:- | S:-\n" +
		casIntentBase + "[CD5T]: F:Phantom CAS intent entry | R:- | A:- | S:-\n"
	updatedCode := string(text) + extraLines
	if err := os.WriteFile(codePath, []byte(updatedCode), 0o644); err != nil {
		t.Fatal(err)
	}
	state, _, err := baseline.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	codeFP, err := baseline.HashFile(codePath)
	if err != nil {
		t.Fatal(err)
	}
	state.Files["aoci.code.txt"] = asManagedIndexFingerprint(state, codeFP)
	for _, rel := range []string{stray, casIntent} {
		fp, fpErr := baseline.HashFile(filepath.Join(root, filepath.FromSlash(rel)))
		if fpErr != nil {
			t.Fatal(fpErr)
		}
		state.Files[rel] = asManagedIndexFingerprint(state, fp)
	}
	if err := baseline.Save(root, state); err != nil {
		t.Fatal(err)
	}

	again := maintainVolumeResult(t, root)
	if again.Status != autoStatusRepairRequired || again.NextAction != machinecontract.MaintainActionRemoveOrphansInBatch {
		t.Fatalf("expected remove_orphans_in_update_batch, got status=%s next=%s orphans=%v", again.Status, again.NextAction, again.OrphanRemovals)
	}
	closed := applyVolumeBatch(t, session, map[string]any{
		"removals": []map[string]any{{"path": "code:" + stray}, {"path": "code:" + casIntent}},
	})
	if closed.Status != autoStatusApplied || !closed.Aligned || closed.Applied != 2 {
		t.Fatalf("removal-only batch must align: %#v", closed)
	}
	afterCode := volumeFileText(t, root, "aoci.code.txt")
	if strings.Contains(afterCode, strayBase+"[") || strings.Contains(afterCode, casIntentBase+"[") {
		t.Fatalf("phantom entries survived in aoci.code.txt")
	}
	afterState, _, err := baseline.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{stray, casIntent} {
		if _, residual := afterState.Files[rel]; residual {
			t.Fatalf("residual Baseline record remained for removed orphan %q", rel)
		}
	}
}

// Removing a Code orphan in a batch whose Baseline record is observe-role must
// drop its Code Entry while keeping the observe-role Baseline record intact (locks N18).
func TestUpdateBatchRemovalPreservesObserveRoleBaselineRecord(t *testing.T) {
	root := buildHeldSourcesVolumeRepo(t, true)
	session := connectMCPClient(t, root)
	maintain := maintainVolumeResult(t, root)
	arguments := codeBatchArguments(wireCodePlan(maintain))
	arguments["removals"] = []map[string]any{{"path": "gone.go"}}
	if applied := applyVolumeBatch(t, session, arguments); applied.Status != autoStatusApplied || !applied.Aligned {
		t.Fatalf("fixture did not reach aligned: %#v", applied)
	}

	// Plant an orphan Code Entry whose Baseline record has observe role.
	obsRel := "pkg/observed.go"
	codePath := filepath.Join(root, "aoci.code.txt")
	codeRaw, err := os.ReadFile(codePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codePath, append(codeRaw, []byte("observed.go[CD5T]: F:reclassified observed file | R:- | A:- | S:-\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	state, _, err := baseline.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	codeFP, err := baseline.HashFile(codePath)
	if err != nil {
		t.Fatal(err)
	}
	state.Files["aoci.code.txt"] = asManagedIndexFingerprint(state, codeFP)
	obsFP := baseline.HashBytes(obsRel, []byte("package pkg\n"))
	obsFP.Role = machinecontract.ScopeRoleObserve
	state.Files[obsRel] = obsFP
	if err := baseline.Save(root, state); err != nil {
		t.Fatal(err)
	}

	closed := applyVolumeBatch(t, session, map[string]any{
		"removals": []map[string]any{{"path": "code:" + obsRel}},
	})
	if closed.Status != autoStatusApplied || closed.Applied != 1 {
		t.Fatalf("batch removal of observe-role orphan failed: %#v", closed)
	}
	if strings.Contains(volumeFileText(t, root, "aoci.code.txt"), "observed.go[") {
		t.Fatalf("orphan Entry survived batch removal")
	}
	afterState, _, err := baseline.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	got, preserved := afterState.Files[obsRel]
	if !preserved || baseline.EffectiveRole(got) != machinecontract.ScopeRoleObserve {
		t.Fatalf("batch removal must preserve observe-role Baseline record: preserved=%v rec=%+v", preserved, got)
	}
}

// When a batch containing removals is cut after the Code Volume exchange has
// landed (postimage on disk) and before .aoci/baseline.json is published,
// resubmitting the exact same batch must STILL remove the orphan's index-role
// Baseline record — matching an uninterrupted run for both mixed and
// removal-only batches.
func TestUpdateBatchRemovalResumeFromVolumePostimageClearsBaseline(t *testing.T) {
	for _, mode := range []string{"mixed", "removal_only"} {
		t.Run(mode, func(t *testing.T) {
			root := buildHeldSourcesVolumeRepo(t, true)
			session := connectMCPClient(t, root)
			var orphanRel string
			var arguments map[string]any

			if mode == "mixed" {
				// Seed gone.go in baseline.json as an index-role record so we prove
				// postimage resume removes it from baseline.json.
				orphanRel = "gone.go"
				state, _, err := baseline.Load(root)
				if err != nil {
					t.Fatal(err)
				}
				state.Files[orphanRel] = asManagedIndexFingerprint(state, baseline.HashBytes(orphanRel, []byte("package gone\n")))
				if err := baseline.Save(root, state); err != nil {
					t.Fatal(err)
				}
				maintain := maintainVolumeResult(t, root)
				arguments = codeBatchArguments(wireCodePlan(maintain))
				arguments["removals"] = []map[string]any{{"path": "code:" + orphanRel}}
			} else {
				// First align the repo, then add a single orphan with an index-role Baseline record.
				maintain := maintainVolumeResult(t, root)
				alignArgs := codeBatchArguments(wireCodePlan(maintain))
				alignArgs["removals"] = []map[string]any{{"path": "code:gone.go"}}
				if applied := applyVolumeBatch(t, session, alignArgs); applied.Status != autoStatusApplied || !applied.Aligned {
					t.Fatalf("align fixture failed: %#v", applied)
				}
				orphanRel = "pkg/vanished.go"
				codePath := filepath.Join(root, "aoci.code.txt")
				codeRaw, err := os.ReadFile(codePath)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(codePath, append(codeRaw, []byte("vanished.go[CD5T]: F:vanished file | R:- | A:- | S:-\n")...), 0o644); err != nil {
					t.Fatal(err)
				}
				state, _, err := baseline.Load(root)
				if err != nil {
					t.Fatal(err)
				}
				codeFP, err := baseline.HashFile(codePath)
				if err != nil {
					t.Fatal(err)
				}
				state.Files["aoci.code.txt"] = asManagedIndexFingerprint(state, codeFP)
				state.Files[orphanRel] = asManagedIndexFingerprint(state, baseline.HashBytes(orphanRel, []byte("package pkg\n")))
				if err := baseline.Save(root, state); err != nil {
					t.Fatal(err)
				}
				arguments = map[string]any{
					"removals": []map[string]any{{"path": "code:" + orphanRel}},
				}
			}

			// Interrupt right after Volume write lands and before Baseline publishes.
			originalSave := saveAtomicBaseline
			saveAtomicBaseline = func(string, *baseline.Baseline) error {
				return errors.New("simulated_cut_before_baseline_publish")
			}
			t.Cleanup(func() { saveAtomicBaseline = originalSave })

			cut := applyVolumeBatch(t, session, arguments)
			if cut.Status == autoStatusApplied {
				t.Fatalf("injected baseline failure should have stopped the batch: %#v", cut)
			}
			// Confirm the Code Volume already holds its postimage (Entry gone) while
			// the orphan's Baseline record is still present before resume.
			if strings.Contains(volumeFileText(t, root, "aoci.code.txt"), filepath.Base(orphanRel)+"[") {
				t.Fatalf("expected Code Volume postimage to have landed before cut")
			}
			midState, _, err := baseline.Load(root)
			if err != nil {
				t.Fatal(err)
			}
			if _, stillPresent := midState.Files[orphanRel]; !stillPresent {
				t.Fatalf("expected Baseline record for %q to remain before resume", orphanRel)
			}

			// Restore Baseline writer and resubmit exact same batch.
			saveAtomicBaseline = originalSave
			resumed := applyVolumeBatch(t, session, arguments)
			if resumed.Status != autoStatusApplied || !resumed.Aligned {
				t.Fatalf("resuming cut %s batch from Volume postimage did not align: %#v", mode, resumed)
			}
			afterState, _, err := baseline.Load(root)
			if err != nil {
				t.Fatal(err)
			}
			if _, residual := afterState.Files[orphanRel]; residual {
				t.Fatalf("residual Baseline record for %q remained after resuming cut %s batch from Volume postimage", orphanRel, mode)
			}
		})
	}
}

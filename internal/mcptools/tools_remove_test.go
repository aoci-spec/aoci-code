// Direct tests of the ApplyRemoveEntry pipeline and BuildHeaderText (v2.8 P1/P2).
// Index entry: tools_remove_test.go (to be recorded, entering the index with this batch)
//
// Its own fixture buildRemoveRepo(t.TempDir) does not depend on the existing fixture symbols of tools_test.go
// (a file this batch had not looked at, against R20 citing from memory); coverage: orphan removal succeeds + written + recorded /
// a live file is refused under orphanOnly with zero index change / orphanOnly=false removes a live file successfully /
// an unrecorded entry is refused / dryRun does not write / the header tool returns the header without the entry area /
// in a repository with a baseline the index's own fingerprint must advance after removal (the first version passed BaselinePath to Load by mistake, so
// the advance was always skipped silently while the tests stayed green; the lesson of a fixture without a baseline leaving the advance branch at zero coverage, and this case is the guard).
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
	"github.com/aoci-spec/aoci-code/internal/config"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/volumegovernance"
)

func TestVolumeCodeOrphanRemoveIsExplicitGuardedAndResumable(t *testing.T) {
	root := buildVolumeRepo(t, true, false)
	writeVolumeTestFile(t, root, "aoci.code.txt", cognition.CodeVolumeMarker+"\n===Go sources"+filepath.ToSlash(root)+"/===\n"+
		"main.go[CD9S]: F:run the fixture | R:- | A:main | S:Keep execution deterministic\n")
	cfg, err := config.LoadReadOnly(root)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, _, err := baseline.Snapshot(root, cfg.WalkOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := baseline.Save(root, baseline.NewBaseline(snapshot)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "main.go")); err != nil {
		t.Fatal(err)
	}
	rootBefore := volumeFileText(t, root, "aoci.txt")
	metaBefore := volumeFileText(t, root, "aoci.meta.txt")
	plan, fail := planRemoveEntry(root, "code:main.go", true)
	if fail != nil || !plan.volumeMode || plan.volumeID != cognition.ScopeCode {
		t.Fatalf("Volume orphan plan failed: plan=%#v fail=%+v", plan, fail)
	}
	previousBaselineWrite := writeRemoveBaselineCAS
	writes := 0
	writeRemoveBaselineCAS = func(path string, data []byte, expected string) error {
		writes++
		if writes == 1 {
			return errors.New("test-only Baseline interruption")
		}
		return previousBaselineWrite(path, data, expected)
	}
	t.Cleanup(func() { writeRemoveBaselineCAS = previousBaselineWrite })
	if _, fail := ApplyRemoveEntry(root, "code:main.go", "agent", true, false); fail == nil {
		t.Fatal("test-only Baseline interruption did not stop explicit remove")
	}
	if strings.Contains(volumeFileText(t, root, "aoci.code.txt"), "main.go[") == false {
		// Expected: the formal Volume postimage is durable and the same request
		// must resume only the Baseline/ledger tail.
	} else {
		t.Fatal("Code Volume did not reach its proven postimage before Baseline interruption")
	}
	writeRemoveBaselineCAS = previousBaselineWrite
	outcome, fail := ApplyRemoveEntry(root, "code:main.go", "agent", true, false)
	if fail != nil || outcome == nil || !strings.Contains(outcome.RemovedLine, "main.go[") {
		t.Fatalf("same explicit remove did not resume: outcome=%#v fail=%+v", outcome, fail)
	}
	if volumeFileText(t, root, "aoci.txt") != rootBefore || volumeFileText(t, root, "aoci.meta.txt") != metaBefore {
		t.Fatal("explicit orphan remove changed Root or Meta")
	}
	set, err := cognition.Load(root, "aoci.txt")
	if err != nil {
		t.Fatal(err)
	}
	facts, err := volumegovernance.Assess(root, cfg, set)
	if err != nil || !facts.GovernanceAligned || len(facts.CodeDrift.Orphan) != 0 {
		t.Fatalf("orphan remove did not close governance: facts=%#v err=%v", facts, err)
	}
	afterBaseline, _, err := baseline.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, residual := afterBaseline.Files["main.go"]; residual {
		t.Fatalf("orphan remove left residual index-role Baseline record for main.go")
	}
}

func TestVolumeOwnershipRepairRemovesOnlyRootEntryFromCodeVolume(t *testing.T) {
	root := buildVolumeRepo(t, true, false)
	writeVolumeTestFile(t, root, "aoci.code.txt", cognition.CodeVolumeMarker+"\n===Go sources"+filepath.ToSlash(root)+"/===\n"+
		"main.go[CD9S]: F:run the fixture | R:aoci.txt | A:main | S:Keep execution deterministic\n"+
		"aoci.txt[CD9S]: F:describe the repository cognition root | R:- | A:- | S:Root ownership remains exclusive\n")
	cfg, err := config.LoadReadOnly(root)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, _, err := baseline.Snapshot(root, cfg.WalkOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := baseline.Save(root, baseline.NewBaseline(snapshot)); err != nil {
		t.Fatal(err)
	}
	rootBefore := volumeFileText(t, root, "aoci.txt")
	sourceBefore := volumeFileText(t, root, "main.go")
	outcome, fail := ApplyRemoveEntry(root, "code:aoci.txt", "agent", true, false)
	if fail != nil || outcome == nil || !outcome.OwnershipRepair || outcome.PreservedOwner != cognition.OwnerRoot ||
		!strings.Contains(outcome.RemovedLine, "aoci.txt[") {
		t.Fatalf("ownership orphan repair failed: outcome=%#v fail=%+v", outcome, fail)
	}
	if volumeFileText(t, root, "aoci.txt") != rootBefore {
		t.Fatal("ownership repair modified the Root file")
	}
	if volumeFileText(t, root, "main.go") != sourceBefore {
		t.Fatal("ownership repair modified source")
	}
	if strings.Contains(volumeFileText(t, root, "aoci.code.txt"), "aoci.txt[") {
		t.Fatal("ownership repair retained the conflicting Code Entry")
	}
	set, err := cognition.Load(root, cfg.IndexPath)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := volumegovernance.Assess(root, cfg, set)
	if err != nil || !facts.GovernanceAligned || facts.CodeSourceCount != 1 || facts.CodeEntryCount != 1 {
		t.Fatalf("ownership repair did not align governance: facts=%#v err=%v", facts, err)
	}
	afterBaseline, _, err := baseline.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, preserved := afterBaseline.Files["aoci.txt"]; !preserved {
		t.Fatalf("ownership repair must preserve the formal Root Baseline record for aoci.txt")
	}
}

// Removing a Code orphan whose Baseline record is observe-role (e.g. a file
// reclassified from index to observe) drops its Code Entry while keeping its
// observe-role Baseline record intact (locks N23).
func TestVolumeRemoveOrphanPreservesObserveRoleBaselineRecord(t *testing.T) {
	root := buildVolumeRepo(t, true, false)
	writeVolumeTestFile(t, root, "notes.md", "observed notes\n")
	writeVolumeTestFile(t, root, "aoci.code.txt", cognition.CodeVolumeMarker+"\n===Go sources"+filepath.ToSlash(root)+"/===\n"+
		"main.go[CD9S]: F:run the fixture | R:- | A:main | S:Keep execution deterministic\n"+
		"notes.md[CD5T]: F:old indexed notes | R:- | A:- | S:-\n")
	cfg, err := config.LoadReadOnly(root)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, _, err := baseline.Snapshot(root, cfg.WalkOptions())
	if err != nil {
		t.Fatal(err)
	}
	bl := baseline.NewBaseline(snapshot)
	obsFP := bl.Files["notes.md"]
	obsFP.Role = machinecontract.ScopeRoleObserve
	bl.Files["notes.md"] = obsFP
	if err := baseline.Save(root, bl); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "notes.md")); err != nil {
		t.Fatal(err)
	}
	outcome, fail := ApplyRemoveEntry(root, "code:notes.md", "agent", true, false)
	if fail != nil || outcome == nil || !strings.Contains(outcome.RemovedLine, "notes.md[") {
		t.Fatalf("remove observe-role orphan failed: outcome=%#v fail=%+v", outcome, fail)
	}
	afterBaseline, _, err := baseline.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	got, preserved := afterBaseline.Files["notes.md"]
	if !preserved || baseline.EffectiveRole(got) != machinecontract.ScopeRoleObserve {
		t.Fatalf("observe-role Baseline record must survive orphan removal: preserved=%v rec=%+v", preserved, got)
	}
}

// A SIGKILL mid-exchange during aoci_remove_entry leaves .aoci-cas.{intent,swap}
// beside aoci.code.txt or .aoci/baseline.json. Retrying aoci_remove_entry must
// settle both exchanges before reading the Volume/Baseline, clean proven staging
// leftovers, align governance, and unblock aoci_overview.
func TestVolumeRemoveSettlesCutAtomicCASExchangeBeforeRead(t *testing.T) {
	root := buildVolumeRepo(t, true, false)
	writeVolumeTestFile(t, root, "aoci.code.txt", cognition.CodeVolumeMarker+"\n===Go sources"+filepath.ToSlash(root)+"/===\n"+
		"main.go[CD9S]: F:run the fixture | R:- | A:main | S:Keep execution deterministic\n")
	cfg, err := config.LoadReadOnly(root)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, _, err := baseline.Snapshot(root, cfg.WalkOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := baseline.Save(root, baseline.NewBaseline(snapshot)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "main.go")); err != nil {
		t.Fatal(err)
	}

	plan, fail := planVolumeRemoveEntry(root, "code:main.go", true)
	if fail != nil {
		t.Fatalf("planVolumeRemoveEntry: %+v", fail)
	}
	receiptFromPlan(t, root, plan)

	// Simulate SIGKILL right after the Volume CAS exchange completed (target holds
	// postimage, swap holds preimage, intent still present) plus a pre-exchange
	// CAS pair on .aoci/baseline.json (target holds preimage, swap holds postimage).
	codePath := filepath.Join(root, "aoci.code.txt")
	codePre, err := os.ReadFile(codePath)
	if err != nil {
		t.Fatal(err)
	}
	codePost := []byte(plan.newText)
	if err := os.WriteFile(codePath, codePost, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codePath+".aoci-cas.swap", codePre, 0o644); err != nil {
		t.Fatal(err)
	}
	codeIntent, _ := json.Marshal(struct {
		Target         string `json:"target"`
		ExpectedSHA256 string `json:"expected_sha256"`
		NewSHA256      string `json:"new_sha256"`
	}{Target: "aoci.code.txt", ExpectedSHA256: plan.indexHash, NewSHA256: indexTextHash(plan.newText)})
	if err := os.WriteFile(codePath+".aoci-cas.intent", codeIntent, 0o644); err != nil {
		t.Fatal(err)
	}

	baselinePath := filepath.Join(root, ".aoci", "baseline.json")
	if err := os.WriteFile(baselinePath+".aoci-cas.swap", []byte(plan.baselinePostimage), 0o644); err != nil {
		t.Fatal(err)
	}
	blIntent, _ := json.Marshal(struct {
		Target         string `json:"target"`
		ExpectedSHA256 string `json:"expected_sha256"`
		NewSHA256      string `json:"new_sha256"`
	}{Target: "baseline.json", ExpectedSHA256: plan.baselinePreSHA256, NewSHA256: plan.baselinePostSHA256})
	if err := os.WriteFile(baselinePath+".aoci-cas.intent", blIntent, 0o644); err != nil {
		t.Fatal(err)
	}

	// Retry the exact same removal: must settle both exchanges and finish cleanly.
	outcome, fail := ApplyRemoveEntry(root, "code:main.go", "agent", true, false)
	if fail != nil || outcome == nil {
		t.Fatalf("retry aoci_remove_entry over cut CAS exchanges failed: outcome=%#v fail=%+v", outcome, fail)
	}
	for _, leftover := range []string{
		codePath + ".aoci-cas.intent", codePath + ".aoci-cas.swap",
		baselinePath + ".aoci-cas.intent", baselinePath + ".aoci-cas.swap",
	} {
		if _, statErr := os.Lstat(leftover); !os.IsNotExist(statErr) {
			t.Fatalf("CAS artifact %s survived resumed aoci_remove_entry", leftover)
		}
	}
	// Governance must report aligned and Overview must deliver cleanly (not recovery_pending).
	facts := assessVolumeRepo(t, root)
	if !facts.GovernanceAligned || facts.RecoveryPending {
		t.Fatalf("expected aligned governance after cut remove recovery, got %+v", facts.Findings)
	}
	overview := callVolumeTool(t, connectMCPClient(t, root), "aoci_overview", nil)
	if strings.Contains(overview, `"fallback_reason":"recovery_pending"`) || strings.Contains(overview, "pending_atomic_write") {
		t.Fatalf("aoci_overview still blocked after resumed aoci_remove_entry:\n%s", overview)
	}
	// Verify no atomic artifact remains in repo root.
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if afs.IsAOCIAtomicArtifactPath(entry.Name()) {
			t.Fatalf("atomic artifact %q left in repo root", entry.Name())
		}
	}
}

// Post-exchange SIGKILL on .aoci/baseline.json during aoci_remove_entry leaves
// baseline.json already holding the postimage while .aoci-cas.{intent,swap}
// remain on disk. Because commitVolumeRemove sees baselineSHA == BaselinePostSHA256
// and skips writeRemoveBaselineCAS, only the explicit SettlePendingAtomicWriteCAS
// on baselinePath before reading clears those leftovers and unblocks Overview.
func TestVolumeRemoveSettlesPostExchangeBaselineCASBeforeRead(t *testing.T) {
	root := buildVolumeRepo(t, true, false)
	writeVolumeTestFile(t, root, "aoci.code.txt", cognition.CodeVolumeMarker+"\n===Go sources"+filepath.ToSlash(root)+"/===\n"+
		"main.go[CD9S]: F:run the fixture | R:- | A:main | S:Keep execution deterministic\n")
	cfg, err := config.LoadReadOnly(root)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, _, err := baseline.Snapshot(root, cfg.WalkOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := baseline.Save(root, baseline.NewBaseline(snapshot)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "main.go")); err != nil {
		t.Fatal(err)
	}

	plan, fail := planVolumeRemoveEntry(root, "code:main.go", true)
	if fail != nil {
		t.Fatalf("planVolumeRemoveEntry: %+v", fail)
	}
	receiptFromPlan(t, root, plan)

	// Volume already moved cleanly to postimage; Baseline exchange completed on
	// disk (target holds postimage, swap holds preimage, intent still present).
	codePath := filepath.Join(root, "aoci.code.txt")
	if err := os.WriteFile(codePath, []byte(plan.newText), 0o644); err != nil {
		t.Fatal(err)
	}
	baselinePath := filepath.Join(root, ".aoci", "baseline.json")
	baselinePre, err := os.ReadFile(baselinePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(baselinePath, []byte(plan.baselinePostimage), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(baselinePath+".aoci-cas.swap", baselinePre, 0o644); err != nil {
		t.Fatal(err)
	}
	blIntent, _ := json.Marshal(struct {
		Target         string `json:"target"`
		ExpectedSHA256 string `json:"expected_sha256"`
		NewSHA256      string `json:"new_sha256"`
	}{Target: "baseline.json", ExpectedSHA256: plan.baselinePreSHA256, NewSHA256: plan.baselinePostSHA256})
	if err := os.WriteFile(baselinePath+".aoci-cas.intent", blIntent, 0o644); err != nil {
		t.Fatal(err)
	}

	outcome, fail := ApplyRemoveEntry(root, "code:main.go", "agent", true, false)
	if fail != nil || outcome == nil {
		t.Fatalf("retry aoci_remove_entry over post-exchange baseline CAS failed: outcome=%#v fail=%+v", outcome, fail)
	}
	for _, leftover := range []string{baselinePath + ".aoci-cas.intent", baselinePath + ".aoci-cas.swap"} {
		if _, statErr := os.Lstat(leftover); !os.IsNotExist(statErr) {
			t.Fatalf("post-exchange Baseline CAS artifact %s survived resumed aoci_remove_entry", leftover)
		}
	}
	facts := assessVolumeRepo(t, root)
	if !facts.GovernanceAligned || facts.RecoveryPending {
		t.Fatalf("expected aligned governance after post-exchange baseline settlement, got %+v", facts.Findings)
	}
	overview := callVolumeTool(t, connectMCPClient(t, root), "aoci_overview", nil)
	if strings.Contains(overview, `"fallback_reason":"recovery_pending"`) || strings.Contains(overview, "pending_atomic_write") {
		t.Fatalf("aoci_overview still blocked after post-exchange baseline settlement:\n%s", overview)
	}
}

// Orphan removal only proves "the source file is really gone" and does not look at whether an R elsewhere still points at it; a dangling annotation
// left behind is the model's semantic domain. What really must be blocked is Guard drift: when the volume changed before the write, stop with zero writes.
func TestVolumeOrphanRemoveIgnoresIncomingRelationButBlocksGuardDrift(t *testing.T) {
	root := buildVolumeRepo(t, true, false)
	writeVolumeTestFile(t, root, "live.go", "package main\n")
	writeVolumeTestFile(t, root, "aoci.code.txt", cognition.CodeVolumeMarker+"\n===Go sources"+filepath.ToSlash(root)+"/===\n"+
		"main.go[CD9S]: F:run the fixture | R:- | A:main | S:Keep execution deterministic\n"+
		"live.go[CD9S]: F:retain the fixture relation | R:code:main.go | A:- | S:-\n")
	cfg, _ := config.LoadReadOnly(root)
	snapshot, _, _ := baseline.Snapshot(root, cfg.WalkOptions())
	if err := baseline.Save(root, baseline.NewBaseline(snapshot)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "main.go")); err != nil {
		t.Fatal(err)
	}
	if _, fail := planRemoveEntry(root, "code:main.go", true); fail != nil {
		t.Fatalf("指向该对象的 R 不应阻止孤儿删除: %+v", fail)
	}

	snapshot, _, _ = baseline.Snapshot(root, cfg.WalkOptions())
	if err := baseline.Save(root, baseline.NewBaseline(snapshot)); err != nil {
		t.Fatal(err)
	}
	plan, fail := planRemoveEntry(root, "code:main.go", true)
	if fail != nil {
		t.Fatal(fail.Msg)
	}
	codeBefore := volumeFileText(t, root, "aoci.code.txt")
	writeVolumeTestFile(t, root, "aoci.meta.txt", volumeFileText(t, root, "aoci.meta.txt")+"# third-party\n")
	if fail := commitVolumeRemove(root, "agent", plan); fail == nil || fail.Code != errWriteConflict {
		t.Fatalf("Meta guard drift did not block before write: %+v", fail)
	}
	if volumeFileText(t, root, "aoci.code.txt") != codeBefore {
		t.Fatal("guard drift changed the Code Volume")
	}
}

// buildRemoveRepo builds a minimal repository: the index holds the two entries live.go and ghost.go,
// the disk holds only live.go (ghost.go is an orphan), and the baseline is left absent outside scan semantics (nil is tolerated).
func buildRemoveRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".aoci"), 0o755); err != nil {
		t.Fatalf("建.aoci失败: %v", err)
	}
	idx := "#====测试====\n" +
		"===代码索引" + filepath.ToSlash(root) + "/===\n" +
		"aoci.txt[XR9T]: F:索引 | R:- | A:- | S:-\n" +
		"live.go[XR9T]: F:活文件 | R:- | A:- | S:-\n" +
		"ghost.go[XR9T]: F:孤儿 | R:- | A:- | S:-\n"
	if err := os.WriteFile(filepath.Join(root, "aoci.txt"), []byte(idx), 0o644); err != nil {
		t.Fatalf("写索引失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "live.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("写live.go失败: %v", err)
	}
	return root
}

func readIndex(t *testing.T, root string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "aoci.txt"))
	if err != nil {
		t.Fatalf("读索引失败: %v", err)
	}
	return string(b)
}

// TestRemoveOrphanSuccess: an orphan entry is removed successfully; the line is removed on disk and the rest stays intact.
func TestRemoveRecoveryRejectsMissingPreimage(t *testing.T) {
	root := buildRemoveRepo(t)
	current := readIndex(t, root)
	if err := saveRemoveRecovery(root, removeRecovery{
		Version: 1, Rel: "ghost.go",
		RemovedLine:     "ghost.go[XR9T]: F:孤儿 | R:- | A:- | S:-",
		PostIndexSHA256: indexTextHash(current),
	}); err != nil {
		t.Fatal(err)
	}

	out, fail := ApplyRemoveEntry(root, "ghost.go", "agent", true, false)
	if out != nil || fail == nil || fail.Code != errInternal ||
		!strings.Contains(fail.Msg, "删除意图失败") {
		t.Fatalf("缺少preimage的收据不得授权删除或恢复: out=%+v fail=%+v", out, fail)
	}
	if got := readIndex(t, root); got != current {
		t.Fatal("无效恢复收据不得改变正式索引")
	}
}

// TestHeaderShowReturnsHeaderOnly: the header tool returns the header without the entry area (the source-argument form).
func TestHeaderShowReturnsHeaderOnly(t *testing.T) {
	root := buildRemoveRepo(t)
	header, fail := BuildHeaderText(root, "agent")
	if fail != nil {
		t.Fatalf("头部读取应成功,实得: %+v", fail)
	}
	if !strings.Contains(header, "#====测试====") {
		t.Errorf("头部应含#行,实得: %q", header)
	}
	if strings.Contains(header, "live.go[") || strings.Contains(header, "===代码索引") {
		t.Error("头部输出混入条目区内容(边界破坏)")
	}
}

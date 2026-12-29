package mcptools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/codebatch"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/cognitionoptimization"
	"github.com/aoci-spec/aoci-code/internal/config"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/managedscope"
	"github.com/aoci-spec/aoci-code/internal/volumegovernance"
	"github.com/aoci-spec/aoci-code/textassets"
)

const optimizationCheckpointRelativePath = ".aoci/drafts/code-cognition/optimization-active.json"

type optimizationProgressPayload struct {
	Version              string `json:"version"`
	OptimizationID       string `json:"optimization_id"`
	State                string `json:"state"`
	CurrentBatchID       string `json:"current_batch_id"`
	TotalTargets         int    `json:"total_targets"`
	Included             int    `json:"included"`
	Reviewed             int    `json:"reviewed"`
	NoChange             int    `json:"no_change"`
	Replaced             int    `json:"replaced"`
	Remaining            int    `json:"remaining"`
	ContinuationRequired bool   `json:"continuation_required"`
}

type optimizationCandidatePayload struct {
	ObjectRef           string                     `json:"object_ref"`
	Path                string                     `json:"path"`
	ExistingEntry       string                     `json:"existing_entry"`
	ExistingEntrySHA256 string                     `json:"existing_entry_sha256"`
	SourceSHA256        string                     `json:"source_sha256"`
	CandidateID         string                     `json:"candidate_id"`
	BatchID             string                     `json:"batch_id"`
	Importance          int                        `json:"importance"`
	Cost                map[string]json.RawMessage `json:"cost"`
	SelectionReason     string                     `json:"selection_reason"`
}

type optimizationMaintainPayload struct {
	Version      int                            `json:"version"`
	Status       string                         `json:"status"`
	Aligned      bool                           `json:"aligned"`
	Candidates   []optimizationCandidatePayload `json:"candidates"`
	CodePlan     *codebatch.Plan                `json:"code_plan"`
	Batch        volumeAuthoringBatch           `json:"authoring_batch"`
	Governance   *volumegovernance.Facts        `json:"governance"`
	Optimization *optimizationProgressPayload   `json:"optimization"`
	Instructions []string                       `json:"instructions"`
}

type optimizationUpdatePayload struct {
	Version             int                          `json:"version"`
	Status              string                       `json:"status"`
	Aligned             bool                         `json:"aligned"`
	Attempted           int                          `json:"attempted"`
	Applied             int                          `json:"applied"`
	FormalWritesStarted bool                         `json:"formal_writes_started"`
	Optimization        *optimizationProgressPayload `json:"optimization"`
	NextAction          string                       `json:"next_action"`
	Findings            []json.RawMessage            `json:"findings"`
}

func TestCognitionOptimizationOrdinaryMaintainDoesNotCreateCheckpoint(t *testing.T) {
	root := buildCognitionOptimizationRepo(t, 3)
	checkpoint := filepath.Join(root, filepath.FromSlash(optimizationCheckpointRelativePath))

	ordinary := maintainVolumeBatch(t, connectMCPClient(t, root))
	if ordinary.Status != autoStatusApplied || !ordinary.Aligned || len(ordinary.Candidates) != 0 || ordinary.CodePlan != nil {
		t.Fatalf("ordinary aligned Maintain changed behavior: %#v", ordinary)
	}
	if _, err := os.Stat(checkpoint); !os.IsNotExist(err) {
		t.Fatalf("ordinary Maintain created an optimization checkpoint: %v", err)
	}
}

func TestCognitionOptimizationMaintainSelectsAlignedCandidatesDeterministicallyAndBoundsBatch(t *testing.T) {
	root := buildCognitionOptimizationRepo(t, 203)
	session := connectMCPClient(t, root)

	first := callCognitionOptimizationMaintain(t, session, nil)
	assertOptimizationReviewBatch(t, first, 203, 200, 3)
	firstRefs := optimizationCandidateRefs(first.Candidates)
	if !optimizationContainsString(firstRefs, "code:optimized/0201.go") || !optimizationContainsString(firstRefs, "code:optimized/0202.go") {
		t.Fatalf("C/token-prioritized candidates were lost at the 200 item boundary: %v", firstRefs[len(firstRefs)-5:])
	}
	for _, candidate := range first.Candidates {
		assertOptimizationCostContract(t, candidate)
	}

	second := callCognitionOptimizationMaintain(t, session, nil)
	assertOptimizationReviewBatch(t, second, 203, 200, 3)
	if got := optimizationCandidateRefs(second.Candidates); !reflect.DeepEqual(got, firstRefs) {
		t.Fatalf("active optimization batch selection is not deterministic:\nfirst=%v\nsecond=%v", firstRefs, got)
	}
	if second.Optimization.OptimizationID != first.Optimization.OptimizationID ||
		second.Optimization.CurrentBatchID != first.Optimization.CurrentBatchID {
		t.Fatalf("repeated Maintain changed active identities: first=%#v second=%#v", first.Optimization, second.Optimization)
	}
}

// One optimization pass reports one S maximum on every batch. The Meta's S
// quota floors it (#146) when the pass starts, and it must equally when the
// current batch is delivered again and on every later batch, which used to be
// measured without the quota and reported the machine default instead.
func TestCognitionOptimizationEveryBatchFloorsSMaxByMetaQuota(t *testing.T) {
	root := buildCognitionOptimizationRepo(t, 201)
	metaPath := filepath.Join(root, "aoci.meta.txt")
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	const admission = "#S-Admission: non-inferable-and-error-preventing\n"
	if !strings.Contains(string(raw), admission) {
		t.Fatalf("fixture Meta lacks %q", admission)
	}
	// C5 sits in C7-4: its S band maximum is 80 and the machine default quota
	// 200, so only the declared 300 can produce 300.
	looser := strings.Replace(string(raw), admission, admission+"#S quota: C9-8≤600 C7-4≤300 C3-1≤50\n", 1)
	if err := os.WriteFile(metaPath, []byte(looser), 0o644); err != nil {
		t.Fatal(err)
	}
	refreshVolumeBaseline(t, root)
	session := connectMCPClient(t, root)

	assertSMax := func(label string, payload optimizationMaintainPayload) {
		t.Helper()
		if len(payload.Candidates) == 0 {
			t.Fatalf("%s: no optimization candidates: %#v", label, payload)
		}
		for _, candidate := range payload.Candidates {
			if got := optimizationCostValue(t, candidate, "s_max_tokens"); got != 300 {
				t.Fatalf("%s: %s s_max_tokens=%d, want the declared C5 quota 300", label, candidate.ObjectRef, got)
			}
		}
	}
	first := callCognitionOptimizationMaintain(t, session, nil)
	assertSMax("first batch", first)
	again := callCognitionOptimizationMaintain(t, session, nil)
	assertSMax("current batch delivered again", again)
	update := callCognitionOptimizationUpdate(t, session, optimizationUpdateArguments(again, nil))
	if update.Status != autoStatusApplied {
		t.Fatalf("the unchanged review did not apply: %#v", update)
	}
	assertSMax("later batch", callCognitionOptimizationMaintain(t, session, nil))
}

func TestCognitionOptimizationAllNoChangeAdvancesCheckpointAndResumes201(t *testing.T) {
	root := buildCognitionOptimizationRepo(t, 201)
	session := connectMCPClient(t, root)
	refs := cognitionOptimizationObjectRefs(201)

	first := callCognitionOptimizationMaintain(t, session, reversedStrings(refs))
	assertOptimizationReviewBatch(t, first, 201, 200, 1)
	firstRefs := optimizationCandidateRefs(first.Candidates)
	firstUpdate := callCognitionOptimizationUpdate(t, session, optimizationUpdateArguments(first, func(position int, candidate optimizationCandidatePayload) string {
		if position != 0 {
			return candidate.ExistingEntry
		}
		filenameEnd := strings.Index(candidate.ExistingEntry, "[")
		if filenameEnd < 1 {
			t.Fatalf("invalid current optimization Entry: %q", candidate.ExistingEntry)
		}
		// Exercise the existing Update normalizer: fenced input with a
		// repository-relative filename is the same complete Entry postimage.
		return "```text\n" + candidate.Path + candidate.ExistingEntry[filenameEnd:] + "\n```"
	}))
	assertOptimizationProgress(t, firstUpdate.Optimization, "in_progress", 201, 200, 200, 0, 1, true)
	if firstUpdate.Status != autoStatusApplied || firstUpdate.Applied != 0 || firstUpdate.FormalWritesStarted {
		t.Fatalf("identical complete Entries were not recorded as no_change: %#v", firstUpdate)
	}
	if firstUpdate.NextAction != "call_aoci_maintain_with_cognition_optimization" {
		t.Fatalf("in-progress optimization lost its dedicated continuation action: %#v", firstUpdate)
	}

	second := callCognitionOptimizationMaintain(t, session, nil)
	assertOptimizationReviewBatch(t, second, 201, 1, 0)
	secondRefs := optimizationCandidateRefs(second.Candidates)
	if len(secondRefs) != 1 || optimizationContainsString(firstRefs, secondRefs[0]) {
		t.Fatalf("optimization repeated an already reviewed object: first=%v second=%v", firstRefs, secondRefs)
	}
	secondUpdate := callCognitionOptimizationUpdate(t, session, optimizationUpdateArguments(second, nil))
	assertOptimizationProgress(t, secondUpdate.Optimization, "complete", 201, 201, 201, 0, 0, false)
	if secondUpdate.Status != autoStatusApplied || secondUpdate.Applied != 0 || secondUpdate.FormalWritesStarted {
		t.Fatalf("final no_change batch did not close cleanly: %#v", secondUpdate)
	}
	if secondUpdate.NextAction != "none" {
		t.Fatalf("completed optimization changed its dedicated terminal action: %#v", secondUpdate)
	}

	assertOrdinaryVolumeGovernanceAligned(t, root)
}

func TestCognitionOptimizationManagedScopeAllNoChangeWritesOnlyCheckpoint(t *testing.T) {
	root := buildManagedScopeCognitionOptimizationRepo(t, 2)
	session := connectMCPClient(t, root)
	maintain := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(2))
	assertOptimizationReviewBatch(t, maintain, 2, 2, 0)
	assertManagedOptimizationRoleBehavior(t, root, maintain.Governance, 2)

	formalPaths := []string{"aoci.code.txt", ".aoci/baseline.json"}
	formalBefore := cognitionOptimizationFormalPreimages(t, root, formalPaths)
	checkpointPath := filepath.Join(root, filepath.FromSlash(optimizationCheckpointRelativePath))
	checkpointBefore := readOptimizationTestFile(t, checkpointPath)
	update := callCognitionOptimizationUpdate(t, session, optimizationUpdateArguments(maintain, nil))

	assertOptimizationProgress(t, update.Optimization, "complete", 2, 2, 2, 0, 0, false)
	if update.Status != autoStatusApplied || !update.Aligned || update.Applied != 0 || update.FormalWritesStarted {
		t.Fatalf("managed all-no-change batch reported a formal write: %#v", update)
	}
	assertCognitionOptimizationFormalPreimages(t, root, formalBefore)
	if checkpointAfter := readOptimizationTestFile(t, checkpointPath); reflect.DeepEqual(checkpointAfter, checkpointBefore) {
		t.Fatal("managed all-no-change batch did not advance its draft checkpoint")
	}
	assertOptimizationCheckpointCounts(t, root, 2, 2, 0, true)
	assertNoActiveOptimizationRecovery(t, root)
	assertManagedOptimizationRoleBehavior(t, root, nil, 2)
	assertOrdinaryVolumeGovernanceAligned(t, root)
}

func TestCognitionOptimizationCompletedNoChangeBatchRejectsAlteredReplay(t *testing.T) {
	root := buildCognitionOptimizationRepo(t, 2)
	session := connectMCPClient(t, root)
	maintain := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(2))
	original := optimizationUpdateArguments(maintain, nil)
	completed := callCognitionOptimizationUpdate(t, session, original)
	assertOptimizationProgress(t, completed.Optimization, "complete", 2, 2, 2, 0, 0, false)

	formalPaths := []string{"aoci.txt", "aoci.meta.txt", "aoci.code.txt", ".aoci/baseline.json", optimizationCheckpointRelativePath}
	before := make(map[string][]byte, len(formalPaths))
	for _, rel := range formalPaths {
		before[rel] = readOptimizationTestFile(t, filepath.Join(root, filepath.FromSlash(rel)))
	}
	altered := optimizationUpdateArguments(maintain, func(position int, candidate optimizationCandidatePayload) string {
		if position == 0 {
			return refinedOptimizationEntry(t, candidate.ExistingEntry)
		}
		return candidate.ExistingEntry
	})
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "aoci_update_entry", Arguments: altered})
	if err != nil {
		t.Fatal(err)
	}
	text := resText(t, result)
	if !strings.Contains(text, "cognition_optimization_completed_batch_payload_mismatch") ||
		!strings.Contains(text, `"applied":0`) || !strings.Contains(text, `"formal_writes_started":false`) {
		t.Fatalf("altered completed-batch replay did not fail before formal writes:\n%s", text)
	}
	for _, rel := range formalPaths {
		if after := readOptimizationTestFile(t, filepath.Join(root, filepath.FromSlash(rel))); !reflect.DeepEqual(after, before[rel]) {
			t.Fatalf("altered completed-batch replay changed %s", rel)
		}
	}

	replay := callCognitionOptimizationUpdate(t, session, original)
	assertOptimizationProgress(t, replay.Optimization, "complete", 2, 2, 2, 0, 0, false)
	if replay.Applied != 0 || replay.FormalWritesStarted {
		t.Fatalf("exact completed-batch replay was not idempotent: %#v", replay)
	}
}

func TestCognitionOptimizationMixedNoChangeAndReplacementReportsCounts(t *testing.T) {
	root := buildCognitionOptimizationRepo(t, 3)
	session := connectMCPClient(t, root)
	maintain := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(3))
	assertOptimizationReviewBatch(t, maintain, 3, 3, 0)

	replacement := refinedOptimizationEntry(t, maintain.Candidates[0].ExistingEntry)
	update := callCognitionOptimizationUpdate(t, session, optimizationUpdateArguments(maintain, func(index int, candidate optimizationCandidatePayload) string {
		if index == 0 {
			return replacement
		}
		return candidate.ExistingEntry
	}))
	assertOptimizationProgress(t, update.Optimization, "complete", 3, 3, 2, 1, 0, false)
	// The reused atomic Update transaction may count every complete submitted
	// Entry as applied when one item changes the shared Code Volume. The
	// optimization projection is the authoritative semantic classification.
	if update.Status != autoStatusApplied || update.Applied < 1 || !update.FormalWritesStarted {
		t.Fatalf("mixed optimization batch did not apply through the existing transaction: %#v", update)
	}
	if actual := volumeFileText(t, root, "aoci.code.txt"); !strings.Contains(actual, replacement) {
		t.Fatalf("model-authored complete replacement was not written\nreplacement=%q\nactual=%s", replacement, actual)
	}
	replay := callCognitionOptimizationUpdate(t, session, optimizationUpdateArguments(maintain, func(index int, candidate optimizationCandidatePayload) string {
		if index == 0 {
			return replacement
		}
		return candidate.ExistingEntry
	}))
	assertOptimizationProgress(t, replay.Optimization, "complete", 3, 3, 2, 1, 0, false)
	if replay.Applied != 0 || replay.FormalWritesStarted {
		t.Fatalf("lost-response replay repeated a formal optimization write: %#v", replay)
	}
	assertOrdinaryVolumeGovernanceAligned(t, root)
}

func TestCognitionOptimizationManagedScopeMixedBatchCompletesGovernedTransaction(t *testing.T) {
	root := buildManagedScopeCognitionOptimizationRepo(t, 2)
	session := connectMCPClient(t, root)
	maintain := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(2))
	assertOptimizationReviewBatch(t, maintain, 2, 2, 0)
	assertManagedOptimizationRoleBehavior(t, root, maintain.Governance, 2)

	formalPaths := []string{"aoci.txt", "aoci.meta.txt", "aoci.code.txt", ".aoci/baseline.json"}
	formalBefore := cognitionOptimizationFormalPreimages(t, root, formalPaths)
	checkpointPath := filepath.Join(root, filepath.FromSlash(optimizationCheckpointRelativePath))
	checkpointBefore := readOptimizationTestFile(t, checkpointPath)
	replacement := refinedOptimizationEntry(t, maintain.Candidates[0].ExistingEntry)
	update := callCognitionOptimizationUpdate(t, session, optimizationUpdateArguments(maintain, func(position int, candidate optimizationCandidatePayload) string {
		if position == 0 {
			return replacement
		}
		return candidate.ExistingEntry
	}))

	assertOptimizationProgress(t, update.Optimization, "complete", 2, 2, 1, 1, 0, false)
	if update.Status != autoStatusApplied || !update.Aligned || update.Applied != 1 || !update.FormalWritesStarted {
		t.Fatalf("managed mixed batch did not report its one formal replacement: %#v", update)
	}
	if actual := readOptimizationTestFile(t, filepath.Join(root, "aoci.txt")); !reflect.DeepEqual(actual, formalBefore["aoci.txt"]) {
		t.Fatal("managed mixed batch rewrote the Root manifest")
	}
	if actual := readOptimizationTestFile(t, filepath.Join(root, "aoci.meta.txt")); !reflect.DeepEqual(actual, formalBefore["aoci.meta.txt"]) {
		t.Fatal("managed mixed batch rewrote the Meta Volume")
	}
	if actual := readOptimizationTestFile(t, filepath.Join(root, "aoci.code.txt")); reflect.DeepEqual(actual, formalBefore["aoci.code.txt"]) || !strings.Contains(string(actual), replacement) {
		t.Fatal("managed mixed batch did not write the complete replacement to the Code Volume")
	}
	if actual := readOptimizationTestFile(t, filepath.Join(root, ".aoci", "baseline.json")); reflect.DeepEqual(actual, formalBefore[".aoci/baseline.json"]) {
		t.Fatal("managed mixed batch changed the Index without advancing its Baseline")
	}
	if checkpointAfter := readOptimizationTestFile(t, checkpointPath); reflect.DeepEqual(checkpointAfter, checkpointBefore) {
		t.Fatal("managed mixed batch did not advance its checkpoint after governed Apply")
	}
	assertOptimizationCheckpointCounts(t, root, 2, 1, 1, true)
	assertNoActiveOptimizationRecovery(t, root)
	assertManagedOptimizationRoleBehavior(t, root, nil, 2)
	assertOrdinaryVolumeGovernanceAligned(t, root)
}

func TestCognitionOptimizationManagedScopeBudgetPressureReducesTokensWithoutGeneratingSemantics(t *testing.T) {
	root := buildManagedScopeCognitionOptimizationRepo(t, 3)
	const lowEntropyS = "重复重复重复重复重复重复重复重复重复重复重复重复重复重复重复重复"
	const highEntropyS = "Preserve the exact external value and ordering because downstream recovery compares the complete postimage before advancing the draft checkpoint"
	codeBefore := cognition.CodeVolumeMarker + "\n===Optimization fixtures" + filepath.ToSlash(filepath.Join(root, "optimized")) + "/===\n" +
		"0000.go[CD3S]: F:represent the low-importance budget-pressure fixture | R:- | A:- | S:" + lowEntropyS + "\n" +
		"0001.go[CD7S]: F:represent the recovery-sensitive budget-pressure fixture | R:- | A:- | S:" + highEntropyS + "\n" +
		"0002.go[CD9S]: F:represent the high-importance fixture without hidden constraints | R:- | A:- | S:-\n"
	writeVolumeTestFile(t, root, "aoci.code.txt", codeBefore)
	refreshManagedCognitionOptimizationBaseline(t, root, 3)

	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	beforeReport, err := cognitionbudget.Build(root, []byte(codeBefore), cfg.EffectiveCognitionBudget())
	if err != nil {
		t.Fatal(err)
	}
	if beforeReport.WholeIndexTokens >= beforeReport.MaxTokens || len(beforeReport.Violations) != 0 {
		t.Fatalf("budget-pressure fixture is not hard-valid: %#v", beforeReport)
	}

	session := connectMCPClient(t, root)
	maintain := callCognitionOptimizationMaintain(t, session, nil)
	assertOptimizationReviewBatch(t, maintain, 3, 3, 0)
	assertManagedOptimizationRoleBehavior(t, root, maintain.Governance, 3)
	if maintain.Candidates[0].ObjectRef != "code:optimized/0000.go" ||
		maintain.Candidates[0].SelectionReason != "c_band_target_overage" ||
		optimizationCostValue(t, maintain.Candidates[0], "s_tokens") <= optimizationCostValue(t, maintain.Candidates[0], "s_target_tokens") {
		t.Fatalf("low-C target-overage object was not prioritized: %#v", maintain.Candidates)
	}
	byRef := optimizationCandidatesByRef(maintain.Candidates)
	if byRef["code:optimized/0000.go"].ExistingEntry != strings.Split(codeBefore, "\n")[2] ||
		byRef["code:optimized/0001.go"].ExistingEntry != strings.Split(codeBefore, "\n")[3] ||
		byRef["code:optimized/0002.go"].ExistingEntry != strings.Split(codeBefore, "\n")[4] {
		t.Fatal("selector generated, truncated, or retagged existing Entry semantics")
	}
	// The C9 Entry carries S:- and no budget pressure: it is reviewed right
	// after the two over-target Entries, says why, and the batch instructions
	// tell the model that returning it unchanged is a valid outcome.
	if maintain.Candidates[2].ObjectRef != "code:optimized/0002.go" ||
		byRef["code:optimized/0002.go"].SelectionReason != optimizationReasonSAbsentHighImportance ||
		byRef["code:optimized/0001.go"].SelectionReason == optimizationReasonSAbsentHighImportance {
		t.Fatalf("high-importance Entry without S was not surfaced with its reason: %#v", maintain.Candidates)
	}
	if !strings.Contains(strings.Join(maintain.Instructions, "\n"), optimizationReasonSAbsentHighImportance) {
		t.Fatalf("optimization instructions do not explain the s_absent_high_importance review: %#v", maintain.Instructions)
	}
	if !strings.HasSuffix(byRef["code:optimized/0002.go"].ExistingEntry, " | S:-") {
		t.Fatal("high C automatically gained an S field")
	}

	update := callCognitionOptimizationUpdate(t, session, optimizationUpdateArguments(maintain, func(_ int, candidate optimizationCandidatePayload) string {
		if candidate.ObjectRef != "code:optimized/0000.go" {
			return candidate.ExistingEntry
		}
		parsed, ok := index.ParseEntryLine(candidate.ExistingEntry, 1)
		if !ok {
			t.Fatalf("parse budget-pressure Entry: %q", candidate.ExistingEntry)
		}
		return fmt.Sprintf("%s[%s]: F:%s | R:%s | A:%s | S:-", parsed.Filename, parsed.TagsRaw, parsed.F, parsed.R, parsed.Api)
	}))
	assertOptimizationProgress(t, update.Optimization, "complete", 3, 3, 2, 1, 0, false)
	if update.Status != autoStatusApplied || !update.Aligned || update.Applied != 1 || !update.FormalWritesStarted {
		t.Fatalf("budget-pressure mixed batch did not reuse the formal Update transaction: %#v", update)
	}
	codeAfter := volumeFileText(t, root, "aoci.code.txt")
	afterReport, err := cognitionbudget.Build(root, []byte(codeAfter), cfg.EffectiveCognitionBudget())
	if err != nil {
		t.Fatal(err)
	}
	if afterReport.WholeIndexTokens >= beforeReport.WholeIndexTokens {
		t.Fatalf("model-authored budget-pressure update did not reduce Whole-Index tokens: before=%d after=%d", beforeReport.WholeIndexTokens, afterReport.WholeIndexTokens)
	}
	if strings.Contains(codeAfter, lowEntropyS) || !strings.Contains(codeAfter, "0000.go[CD3S]: F:represent the low-importance budget-pressure fixture | R:- | A:- | S:-") {
		t.Fatal("model-authored replacement did not remove only the repetitive low-entropy S")
	}
	if !strings.Contains(codeAfter, "0001.go[CD7S]: F:represent the recovery-sensitive budget-pressure fixture | R:- | A:- | S:"+highEntropyS) ||
		!strings.Contains(codeAfter, "0002.go[CD9S]: F:represent the high-importance fixture without hidden constraints | R:- | A:- | S:-") {
		t.Fatal("no_change review failed to preserve high-entropy S or high-C S omission")
	}
	assertOptimizationCheckpointCounts(t, root, 3, 2, 1, true)
	assertNoActiveOptimizationRecovery(t, root)
	assertManagedOptimizationRoleBehavior(t, root, nil, 3)
	assertOrdinaryVolumeGovernanceAligned(t, root)
}

func TestCognitionOptimizationSourceDriftBlocksWithoutAdvancingCheckpoint(t *testing.T) {
	root := buildCognitionOptimizationRepo(t, 3)
	session := connectMCPClient(t, root)
	maintain := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(3))
	checkpoint := filepath.Join(root, filepath.FromSlash(optimizationCheckpointRelativePath))
	checkpointBefore := readOptimizationTestFile(t, checkpoint)
	indexBefore := volumeFileText(t, root, "aoci.code.txt")

	driftPath := filepath.Join(root, filepath.FromSlash(maintain.Candidates[0].Path))
	sourceBefore := readOptimizationTestFile(t, driftPath)
	if err := os.WriteFile(driftPath, append(append([]byte{}, sourceBefore...), []byte("// source drift\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	drift := callCognitionOptimizationUpdate(t, session, optimizationUpdateArguments(maintain, nil))
	if drift.Status != autoStatusStopped || drift.Applied != 0 || drift.FormalWritesStarted {
		t.Fatalf("source drift did not fail before formal writes: %#v", drift)
	}
	if after := readOptimizationTestFile(t, checkpoint); !reflect.DeepEqual(after, checkpointBefore) {
		t.Fatal("failed source-drift update advanced the optimization checkpoint")
	}
	if volumeFileText(t, root, "aoci.code.txt") != indexBefore {
		t.Fatal("failed source-drift update changed the Code Volume")
	}

	if err := os.WriteFile(driftPath, sourceBefore, 0o644); err != nil {
		t.Fatal(err)
	}
	resumed := callCognitionOptimizationMaintain(t, session, nil)
	if !reflect.DeepEqual(optimizationCandidateRefs(resumed.Candidates), optimizationCandidateRefs(maintain.Candidates)) ||
		resumed.Optimization.CurrentBatchID != maintain.Optimization.CurrentBatchID {
		t.Fatalf("restored source did not resume the unchanged current batch: before=%#v after=%#v", maintain.Optimization, resumed.Optimization)
	}
}

func TestCognitionOptimizationRebindsStaleCurrentBatchAfterOrdinaryRealignment(t *testing.T) {
	root := buildCognitionOptimizationRepo(t, 3)
	session := connectMCPClient(t, root)
	initial := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(3))
	target := initial.Candidates[0]

	sourcePath := filepath.Join(root, filepath.FromSlash(target.Path))
	source := readOptimizationTestFile(t, sourcePath)
	if err := os.WriteFile(sourcePath, append(source, []byte("// maintained source change\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	codePath := filepath.Join(root, "aoci.code.txt")
	code := string(readOptimizationTestFile(t, codePath))
	maintainedEntry := refinedOptimizationEntry(t, target.ExistingEntry)
	code = strings.Replace(code, target.ExistingEntry, maintainedEntry, 1)
	if err := os.WriteFile(codePath, []byte(code), 0o644); err != nil {
		t.Fatal(err)
	}
	refreshVolumeBaseline(t, root)

	rebound := callCognitionOptimizationMaintain(t, session, nil)
	assertOptimizationReviewBatch(t, rebound, 3, 3, 0)
	if rebound.CodePlan.BatchID == initial.CodePlan.BatchID || rebound.Optimization.OptimizationID != initial.Optimization.OptimizationID {
		t.Fatalf("ordinary realignment did not safely rebind only the current batch: initial=%#v rebound=%#v", initial.Optimization, rebound.Optimization)
	}
	completed := callCognitionOptimizationUpdate(t, session, optimizationUpdateArguments(rebound, nil))
	assertOptimizationProgress(t, completed.Optimization, "complete", 3, 3, 3, 0, 0, false)
	assertOrdinaryVolumeGovernanceAligned(t, root)
}

func TestCognitionOptimizationCheckpointAdvanceFailureResumesExistingTransaction(t *testing.T) {
	root := buildManagedScopeCognitionOptimizationRepo(t, 2)
	session := connectMCPClient(t, root)
	maintain := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(2))
	arguments := optimizationUpdateArguments(maintain, func(position int, candidate optimizationCandidatePayload) string {
		if position == 0 {
			return refinedOptimizationEntry(t, candidate.ExistingEntry)
		}
		return candidate.ExistingEntry
	})
	checkpoint := filepath.Join(root, filepath.FromSlash(optimizationCheckpointRelativePath))
	checkpointBefore := readOptimizationTestFile(t, checkpoint)
	formalPaths := []string{"aoci.txt", "aoci.meta.txt", "aoci.code.txt", ".aoci/baseline.json"}
	formalBefore := cognitionOptimizationFormalPreimages(t, root, formalPaths)

	originalAdvance := advanceCognitionOptimizationCheckpoint
	failOnce := true
	advanceCognitionOptimizationCheckpoint = func(root, expectedSHA256 string, input cognitionoptimization.AdvanceInput) (cognitionoptimization.StoredCheckpoint, error) {
		if failOnce {
			failOnce = false
			return cognitionoptimization.StoredCheckpoint{}, errors.New("injected checkpoint CAS failure")
		}
		return originalAdvance(root, expectedSHA256, input)
	}
	defer func() { advanceCognitionOptimizationCheckpoint = originalAdvance }()

	first := callCognitionOptimizationUpdate(t, session, arguments)
	if first.Status != autoStatusStopped || first.Aligned || first.Optimization == nil ||
		first.Optimization.State != "checkpoint_recovery_required" || first.Applied != 1 || !first.FormalWritesStarted ||
		first.NextAction != "retry_same_cognition_optimization_batch" {
		t.Fatalf("checkpoint failure did not preserve an explicit retry boundary: %#v", first)
	}
	if after := readOptimizationTestFile(t, checkpoint); !reflect.DeepEqual(after, checkpointBefore) {
		t.Fatal("failed checkpoint CAS advanced draft progress")
	}
	assertOptimizationCheckpointCounts(t, root, 0, 0, 0, false)
	if actual := readOptimizationTestFile(t, filepath.Join(root, "aoci.code.txt")); reflect.DeepEqual(actual, formalBefore["aoci.code.txt"]) {
		t.Fatal("checkpoint failure was reported as a formal write without a durable Code postimage")
	}
	if actual := readOptimizationTestFile(t, filepath.Join(root, ".aoci", "baseline.json")); reflect.DeepEqual(actual, formalBefore[".aoci/baseline.json"]) {
		t.Fatal("checkpoint failure was reported after Apply without a durable Baseline postimage")
	}
	formalAfterFailure := cognitionOptimizationFormalPreimages(t, root, formalPaths)

	retry := callCognitionOptimizationUpdate(t, session, arguments)
	assertOptimizationProgress(t, retry.Optimization, "complete", 2, 2, 1, 1, 0, false)
	if retry.Status != autoStatusApplied || !retry.Aligned || retry.Applied != 0 || retry.FormalWritesStarted {
		t.Fatalf("same-batch postimage retry was not idempotent: %#v", retry)
	}
	assertCognitionOptimizationFormalPreimages(t, root, formalAfterFailure)
	assertOptimizationCheckpointCounts(t, root, 2, 1, 1, true)
	assertNoActiveOptimizationRecovery(t, root)
	assertManagedOptimizationRoleBehavior(t, root, nil, 2)
	assertOrdinaryVolumeGovernanceAligned(t, root)
}

func TestCognitionOptimizationOutsideEditMidBatchRoutesToOrdinaryMaintain(t *testing.T) {
	root := buildCognitionOptimizationRepo(t, 4)
	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg.CodeCognitionBatchEntries = 2
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}

	session := connectMCPClient(t, root)
	batch1 := callCognitionOptimizationMaintain(t, session, nil)
	if batch1.Status != autoStatusApplied || !batch1.Aligned || batch1.CodePlan == nil || len(batch1.Candidates) != 2 ||
		batch1.Optimization == nil || batch1.Optimization.TotalTargets != 4 || batch1.Optimization.Remaining != 2 {
		t.Fatalf("unexpected initial 2-item optimization batch: %#v", batch1)
	}

	// Pick a managed file outside batch1 and modify it before submitting batch1.
	inBatch1 := make(map[string]bool, len(batch1.Candidates))
	for _, candidate := range batch1.Candidates {
		inBatch1[candidate.Path] = true
	}
	var outsideRel string
	for i := 0; i < 4; i++ {
		rel := fmt.Sprintf("optimized/%04d.go", i)
		if !inBatch1[rel] {
			outsideRel = rel
			break
		}
	}
	if outsideRel == "" {
		t.Fatal("failed to pick a managed file outside batch1")
	}
	outsidePath := filepath.Join(root, filepath.FromSlash(outsideRel))
	outsideBytes := readOptimizationTestFile(t, outsidePath)
	if err := os.WriteFile(outsidePath, append(outsideBytes, []byte("// edited outside active optimization batch\n")...), 0o644); err != nil {
		t.Fatal(err)
	}

	arguments := optimizationUpdateArguments(batch1, func(_ int, candidate optimizationCandidatePayload) string {
		return refinedOptimizationEntry(t, candidate.ExistingEntry)
	})
	stopped := callCognitionOptimizationUpdate(t, session, arguments)
	if stopped.Status != autoStatusStopped || stopped.Aligned || stopped.Applied != 2 || !stopped.FormalWritesStarted ||
		stopped.Optimization == nil || stopped.Optimization.State != "checkpoint_recovery_required" {
		t.Fatalf("outside edit mid-batch did not stop with committed writes: %#v", stopped)
	}
	if stopped.NextAction != machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch {
		t.Fatalf("next_action = %q, want %q", stopped.NextAction, machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch)
	}
	assertNoActiveOptimizationRecovery(t, root)
	var findingTexts []string
	for _, rawFinding := range stopped.Findings {
		var text string
		if err := json.Unmarshal(rawFinding, &text); err == nil {
			findingTexts = append(findingTexts, text)
		} else {
			findingTexts = append(findingTexts, string(rawFinding))
		}
	}
	joinedFindings := strings.Join(findingTexts, "\n")
	for _, want := range []string{"stale: " + outsideRel, "aoci_maintain", "intent=cognition_optimization"} {
		if !strings.Contains(joinedFindings, want) {
			t.Fatalf("findings missing %q: %v", want, findingTexts)
		}
	}

	// Replaying the same batch while the outside file is still stale must keep
	// routing to ordinary Maintain with zero duplicate writes.
	replayed := callCognitionOptimizationUpdate(t, session, arguments)
	if replayed.Status != autoStatusStopped || replayed.Aligned || replayed.Applied != 0 || replayed.FormalWritesStarted ||
		replayed.NextAction != machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch {
		t.Fatalf("replayed batch under ordinary drift did not stay zero-write and route to ordinary Maintain: %#v", replayed)
	}
	assertNoActiveOptimizationRecovery(t, root)

	// Follow next_action: call no-argument aoci_maintain, align the stale outside file,
	// then resume the same optimization pass with intent=cognition_optimization.
	ordinary := maintainVolumeBatch(t, session)
	if ordinary.Status != autoStatusRepairRequired || ordinary.Aligned || len(ordinary.Candidates) != 1 || ordinary.Candidates[0].Path != outsideRel {
		t.Fatalf("ordinary Maintain did not issue the stale outside file: %#v", ordinary)
	}
	ordinaryUpdateRaw := callVolumeTool(t, session, "aoci_update_entry", map[string]any{
		"code_batch_id": ordinary.CodePlan.BatchID,
		"entries": []map[string]any{{
			"path":          ordinary.Candidates[0].Path,
			"source_sha256": ordinary.Candidates[0].SourceSHA256,
			"candidate_id":  ordinary.Candidates[0].CandidateID,
			"new_entry":     refinedOptimizationEntry(t, ordinary.Candidates[0].ExistingEntry),
		}},
	})
	var ordinaryUpdate optimizationUpdatePayload
	if err := json.Unmarshal([]byte(ordinaryUpdateRaw), &ordinaryUpdate); err != nil {
		t.Fatal(err)
	}
	if ordinaryUpdate.Status != autoStatusApplied || !ordinaryUpdate.Aligned {
		t.Fatalf("ordinary update did not realign repository: %#v", ordinaryUpdate)
	}

	resumed := callCognitionOptimizationMaintain(t, session, nil)
	if resumed.Optimization == nil || resumed.Optimization.OptimizationID != batch1.Optimization.OptimizationID {
		t.Fatalf("resumed pass did not continue the same optimization_id: before=%#v resumed=%#v", batch1.Optimization, resumed.Optimization)
	}
	for {
		updated := callCognitionOptimizationUpdate(t, session, optimizationUpdateArguments(resumed, nil))
		if updated.Status != autoStatusApplied || !updated.Aligned || updated.Optimization == nil {
			t.Fatalf("resumed optimization batch failed: %#v", updated)
		}
		if updated.Optimization.State == "complete" {
			break
		}
		resumed = callCognitionOptimizationMaintain(t, session, nil)
	}
	assertNoActiveOptimizationRecovery(t, root)
	assertOrdinaryVolumeGovernanceAligned(t, root)
}

func TestCognitionOptimizationSnapshotLockFailureKeepsRetryAction(t *testing.T) {
	root := buildCognitionOptimizationRepo(t, 2)
	session := connectMCPClient(t, root)
	maintain := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(2))
	arguments := optimizationUpdateArguments(maintain, func(position int, candidate optimizationCandidatePayload) string {
		if position == 0 {
			return refinedOptimizationEntry(t, candidate.ExistingEntry)
		}
		return candidate.ExistingEntry
	})

	originalAcquire := acquireAutoAlignmentLock
	failOnce := true
	acquireAutoAlignmentLock = func(lockRoot string) (*afs.Lock, error) {
		if lockRoot == root && failOnce {
			failOnce = false
			return nil, afs.ErrLockTimeout
		}
		return originalAcquire(lockRoot)
	}
	t.Cleanup(func() { acquireAutoAlignmentLock = originalAcquire })

	first := callCognitionOptimizationUpdate(t, session, arguments)
	if first.Status != autoStatusStopped || first.Aligned || first.Applied != 1 || !first.FormalWritesStarted ||
		first.Optimization == nil || first.Optimization.State != "checkpoint_recovery_required" {
		t.Fatalf("snapshot lock timeout did not stop with checkpoint_recovery_required: %#v", first)
	}
	if first.NextAction != "retry_same_cognition_optimization_batch" {
		t.Fatalf("snapshot lock timeout next_action = %q, want %q", first.NextAction, "retry_same_cognition_optimization_batch")
	}
	assertNoActiveOptimizationRecovery(t, root)

	// Once lock contention clears, retrying the exact same batch advances idempotently.
	retry := callCognitionOptimizationUpdate(t, session, arguments)
	assertOptimizationProgress(t, retry.Optimization, "complete", 2, 2, 1, 1, 0, false)
	if retry.Status != autoStatusApplied || !retry.Aligned || retry.Applied != 0 || retry.FormalWritesStarted {
		t.Fatalf("same-batch retry after lock contention was not idempotent: %#v", retry)
	}
	assertNoActiveOptimizationRecovery(t, root)
	assertOrdinaryVolumeGovernanceAligned(t, root)
}

func TestCognitionOptimizationBaselineFailureUsesExistingRecoveryBeforeCheckpoint(t *testing.T) {
	root := buildManagedScopeCognitionOptimizationRepo(t, 2)
	session := connectMCPClient(t, root)
	maintain := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(2))
	arguments := optimizationUpdateArguments(maintain, func(position int, candidate optimizationCandidatePayload) string {
		if position == 0 {
			return refinedOptimizationEntry(t, candidate.ExistingEntry)
		}
		return candidate.ExistingEntry
	})
	codeBefore := readOptimizationTestFile(t, filepath.Join(root, "aoci.code.txt"))
	baselineBefore := readOptimizationTestFile(t, filepath.Join(root, ".aoci", "baseline.json"))

	originalSave := saveAtomicBaseline
	failOnce := true
	saveAtomicBaseline = func(root string, value *baseline.Baseline) error {
		if failOnce {
			failOnce = false
			return errors.New("injected optimization Baseline failure")
		}
		return originalSave(root, value)
	}
	t.Cleanup(func() { saveAtomicBaseline = originalSave })
	first := callCognitionOptimizationUpdate(t, session, arguments)
	saveAtomicBaseline = originalSave
	if first.Status != autoStatusStopped || first.Aligned || first.Applied != 0 || !first.FormalWritesStarted {
		t.Fatalf("post-Index Baseline failure did not expose the formal recovery boundary: %#v", first)
	}
	if actual := readOptimizationTestFile(t, filepath.Join(root, "aoci.code.txt")); reflect.DeepEqual(actual, codeBefore) {
		t.Fatal("injected Baseline failure did not leave the proven Code postimage")
	}
	if actual := readOptimizationTestFile(t, filepath.Join(root, ".aoci", "baseline.json")); !reflect.DeepEqual(actual, baselineBefore) {
		t.Fatal("failed Baseline save changed durable Baseline bytes")
	}
	assertOptimizationCheckpointCounts(t, root, 0, 0, 0, false)
	assertActiveOptimizationRecovery(t, root)

	retry := callCognitionOptimizationUpdate(t, session, arguments)
	assertOptimizationProgress(t, retry.Optimization, "complete", 2, 2, 1, 1, 0, false)
	if retry.Status != autoStatusApplied || !retry.Aligned || retry.Applied != 0 || !retry.FormalWritesStarted {
		t.Fatalf("existing Recovery did not complete Baseline before checkpoint advance: %#v", retry)
	}
	assertOptimizationCheckpointCounts(t, root, 2, 1, 1, true)
	assertNoActiveOptimizationRecovery(t, root)
	assertManagedOptimizationRoleBehavior(t, root, nil, 2)
	assertOrdinaryVolumeGovernanceAligned(t, root)
}

// object_refs while a pass is open name what to review now: the open pass is
// dropped with no Entry changed, the answer counts what it had left, and the
// dropped pass's batch no longer applies. Nobody has to submit "unchanged"
// for Entries it never read to close a pass it no longer wants (scipy, C4).
func TestCognitionOptimizationObjectRefsReplaceAnOpenPass(t *testing.T) {
	root := buildCognitionOptimizationRepo(t, 3)
	session := connectMCPClient(t, root)
	first := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(3))
	indexBefore := volumeFileText(t, root, "aoci.code.txt")
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "aoci_maintain", Arguments: map[string]any{
		"intent": maintainIntentCognitionOptimization, "scope": cognition.ScopeCode,
		"object_refs": []string{"code:optimized/0000.go"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	text := resText(t, result)
	if result.IsError || !strings.Contains(text, `"dropped_open_pass":3`) {
		t.Fatalf("object_refs did not replace the open pass:\n%s", text)
	}
	if volumeFileText(t, root, "aoci.code.txt") != indexBefore {
		t.Fatal("replacing an open pass changed the Code Volume")
	}
	plan := first.CodePlan
	if plan == nil || plan.BatchID == "" {
		t.Fatalf("the first pass issued no batch: %#v", first.CodePlan)
	}
	entries := []map[string]any{}
	for _, candidate := range first.Candidates {
		entries = append(entries, map[string]any{"path": candidate.Path, "new_entry": candidate.ExistingEntry})
	}
	checkpointPath := filepath.Join(root, filepath.FromSlash(optimizationCheckpointRelativePath))
	checkpointBefore := readOptimizationTestFile(t, checkpointPath)
	// The dropped pass's batch is retired: rewritten Entries write nothing.
	for index := range entries {
		entries[index]["new_entry"] = strings.Replace(entries[index]["new_entry"].(string), "F:", "F:Rewritten after the pass was dropped; ", 1)
	}
	stale := applyVolumeBatch(t, session, map[string]any{"code_batch_id": plan.BatchID, "entries": entries})
	if stale.FormalWritesStarted || stale.Applied != 0 {
		t.Fatalf("a batch of the dropped pass wrote: %#v", stale)
	}
	if volumeFileText(t, root, "aoci.code.txt") != indexBefore {
		t.Fatal("a batch of the dropped pass changed the Code Volume")
	}
	if after := readOptimizationTestFile(t, checkpointPath); !reflect.DeepEqual(after, checkpointBefore) {
		t.Fatal("a batch of the dropped pass advanced the pass that replaced it")
	}
}

func TestCognitionOptimizationCorruptCheckpointFailsClosed(t *testing.T) {
	root := buildCognitionOptimizationRepo(t, 3)
	session := connectMCPClient(t, root)
	maintain := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(3))
	checkpoint := filepath.Join(root, filepath.FromSlash(optimizationCheckpointRelativePath))
	indexBefore := volumeFileText(t, root, "aoci.code.txt")
	if err := os.WriteFile(checkpoint, []byte("{not-json\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "aoci_maintain", Arguments: map[string]any{
			"intent": maintainIntentCognitionOptimization,
			"scope":  cognition.ScopeCode,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := resText(t, result)
	if !result.IsError || !strings.Contains(strings.ToLower(text), "checkpoint") {
		t.Fatalf("corrupt checkpoint did not fail closed: is_error=%v\n%s", result.IsError, text)
	}
	if volumeFileText(t, root, "aoci.code.txt") != indexBefore {
		t.Fatal("corrupt checkpoint handling changed the Code Volume")
	}
	update, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "aoci_update_entry", Arguments: optimizationUpdateArguments(maintain, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	updateText := resText(t, update)
	if !strings.Contains(updateText, "cognition_optimization_checkpoint_invalid") ||
		!strings.Contains(updateText, `"formal_writes_started":false`) {
		t.Fatalf("corrupt checkpoint allowed Optimization Update to fall through:\n%s", updateText)
	}
	if volumeFileText(t, root, "aoci.code.txt") != indexBefore {
		t.Fatal("corrupt checkpoint Update changed the Code Volume")
	}
}

func TestCognitionOptimizationIntentBoundariesFailClosedWithoutFormalWrites(t *testing.T) {
	tests := []struct {
		name      string
		buildRoot func(*testing.T) string
		arguments map[string]any
		formal    []string
	}{
		{
			name:      "legacy_layout",
			buildRoot: buildRepo,
			arguments: map[string]any{"intent": maintainIntentCognitionOptimization},
			formal:    []string{".aoci/index.txt", ".aoci/baseline.json"},
		},
		{
			name:      "database_scope",
			buildRoot: func(t *testing.T) string { return buildCognitionOptimizationRepo(t, 3) },
			arguments: map[string]any{"intent": maintainIntentCognitionOptimization, "scope": cognition.ScopeDatabase},
			formal:    []string{"aoci.txt", "aoci.meta.txt", "aoci.code.txt", ".aoci/baseline.json"},
		},
		{
			name:      "all_scope",
			buildRoot: func(t *testing.T) string { return buildCognitionOptimizationRepo(t, 3) },
			arguments: map[string]any{"intent": maintainIntentCognitionOptimization, "scope": cognition.ScopeAll},
			formal:    []string{"aoci.txt", "aoci.meta.txt", "aoci.code.txt", ".aoci/baseline.json"},
		},
		{
			name:      "unknown_intent",
			buildRoot: func(t *testing.T) string { return buildCognitionOptimizationRepo(t, 3) },
			arguments: map[string]any{"intent": "semantic_refresh"},
			formal:    []string{"aoci.txt", "aoci.meta.txt", "aoci.code.txt", ".aoci/baseline.json"},
		},
		{
			name:      "object_refs_without_intent",
			buildRoot: func(t *testing.T) string { return buildCognitionOptimizationRepo(t, 3) },
			arguments: map[string]any{"object_refs": []string{"code:optimized/0000.go"}},
			formal:    []string{"aoci.txt", "aoci.meta.txt", "aoci.code.txt", ".aoci/baseline.json"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := test.buildRoot(t)
			before := cognitionOptimizationFormalPreimages(t, root, test.formal)
			result, err := connectMCPClient(t, root).CallTool(context.Background(), &mcp.CallToolParams{
				Name: "aoci_maintain", Arguments: test.arguments,
			})
			if err != nil {
				t.Fatal(err)
			}
			if !result.IsError {
				t.Fatalf("out-of-bound optimization request was accepted:\n%s", resText(t, result))
			}
			assertCognitionOptimizationFormalPreimages(t, root, before)
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(optimizationCheckpointRelativePath))); !os.IsNotExist(err) {
				t.Fatalf("rejected request created an optimization checkpoint: %v", err)
			}
		})
	}
}

func buildCognitionOptimizationRepo(t *testing.T, count int) string {
	t.Helper()
	root := buildVolumeRepo(t, true, false)
	setTeamCodeBatchEntries(t, root, machinecontract.EntriesBatchMaxItems)
	if err := os.Remove(filepath.Join(root, "main.go")); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(root, "optimized")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	var body strings.Builder
	body.WriteString(cognition.CodeVolumeMarker + "\n===Optimization fixtures" + filepath.ToSlash(directory) + "/===\n")
	for position := 0; position < count; position++ {
		name := fmt.Sprintf("%04d.go", position)
		writeVolumeTestFile(t, root, filepath.ToSlash(filepath.Join("optimized", name)),
			fmt.Sprintf("package optimized\n\nconst Value%d = %d\n", position, position))
		importance := 5
		constraint := "Preserve this fixture's deterministic externally visible behavior"
		switch {
		case count > 201 && position == count-2:
			importance = 9
		case count > 201 && position == count-1:
			importance = 1
			// Multibyte evidence stays within the C1 50-rune authoring quota
			// while exceeding its 20-token S target under the shared byte/3
			// estimator. That makes this lexicographically late object a
			// deterministic priority candidate without making the fixture
			// formally invalid.
			constraint = strings.Repeat("约", 35)
		}
		fmt.Fprintf(&body, "%s[CD%dS]: F:represent optimization fixture %04d | R:- | A:- | S:%s\n",
			name, importance, position, constraint)
	}
	writeVolumeTestFile(t, root, "aoci.code.txt", body.String())
	refreshVolumeBaseline(t, root)
	return root
}

func buildManagedScopeCognitionOptimizationRepo(t *testing.T, count int) string {
	t.Helper()
	root := buildCognitionOptimizationRepo(t, count)
	refreshManagedCognitionOptimizationBaseline(t, root, count)
	return root
}

func refreshManagedCognitionOptimizationBaseline(t *testing.T, root string, count int) {
	t.Helper()
	const observePath = "optimized/optimization_test.go"
	const excludePath = "optimized/testdata/excluded-source.txt"
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(observePath))); os.IsNotExist(err) {
		writeVolumeTestFile(t, root, observePath, "package optimized\n\n// Observe-only optimization evidence.\n")
	} else if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(excludePath))); os.IsNotExist(err) {
		writeVolumeTestFile(t, root, excludePath, "excluded optimization evidence\n")
	} else if err != nil {
		t.Fatal(err)
	}

	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	policy := managedscope.DefaultPolicy(machinecontract.ScopeProfileProduction)
	policy, err = managedscope.Normalize(policy)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ManagedScope = &policy
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	evaluation, err := managedscope.Build(root, policy, managedscope.BuildOptions{WalkOptions: cfg.WalkOptions()})
	if err != nil {
		t.Fatal(err)
	}
	for rel, role := range map[string]string{
		"optimized/0000.go": machinecontract.ScopeRoleIndex,
		observePath:         machinecontract.ScopeRoleObserve,
		excludePath:         machinecontract.ScopeRoleExclude,
	} {
		if actual := managedOptimizationEvaluationRole(evaluation, rel); actual != role {
			t.Fatalf("production-like Managed Scope role for %s=%q, want %q", rel, actual, role)
		}
	}
	snapshot, err := managedscope.Snapshot(root, evaluation)
	if err != nil {
		t.Fatal(err)
	}
	// Formal Volumes are outside business Safe Inventory, but remain explicit
	// Index-role fingerprints in the production Baseline contract.
	for _, rel := range []string{"aoci.txt", "aoci.meta.txt", "aoci.code.txt"} {
		fingerprint, hashErr := baseline.HashFile(filepath.Join(root, rel))
		if hashErr != nil {
			t.Fatal(hashErr)
		}
		fingerprint.Role = machinecontract.ScopeRoleIndex
		snapshot[rel] = fingerprint
	}
	budgetIdentity, err := cognitionbudget.Identity(cfg.EffectiveCognitionBudget())
	if err != nil {
		t.Fatal(err)
	}
	value := baseline.NewBaseline(snapshot)
	value.ManagedScope = &baseline.ManagedScopeState{Version: machinecontract.ManagedScopeBaselineV1,
		PolicyIdentity: evaluation.PolicyIdentity, ObserveChangePolicy: policy.ObserveChangePolicy,
		BudgetPolicyIdentity: budgetIdentity}
	if err := baseline.Save(root, value); err != nil {
		t.Fatal(err)
	}
	assertManagedOptimizationRoleBehavior(t, root, nil, count)
}

func managedOptimizationEvaluationRole(evaluation *managedscope.Evaluation, rel string) string {
	for _, group := range [][]managedscope.PathEvaluation{evaluation.Index, evaluation.Observe, evaluation.Exclude} {
		for _, item := range group {
			if item.Path == rel {
				return item.Role
			}
		}
	}
	return ""
}

func assertManagedOptimizationRoleBehavior(t *testing.T, root string, supplied *volumegovernance.Facts, indexedTargets int) {
	t.Helper()
	facts := supplied
	if facts == nil {
		cfg, err := config.Load(root)
		if err != nil {
			t.Fatal(err)
		}
		set, err := cognition.Load(root, cfg.IndexPath)
		if err != nil {
			t.Fatal(err)
		}
		facts, err = volumegovernance.Assess(root, cfg, set)
		if err != nil {
			t.Fatal(err)
		}
	}
	if !facts.GovernanceAligned || facts.Result != volumegovernance.ResultAligned ||
		facts.CodeSourceCount != indexedTargets || facts.CodeEntryCount != indexedTargets ||
		facts.ManagedScope.IndexCount < indexedTargets || facts.ManagedScope.ObserveCount != 1 || facts.ManagedScope.ExcludeCount < 1 ||
		len(facts.CodeDrift.Missing) != 0 || len(facts.CodeDrift.Stale) != 0 ||
		len(facts.CodeDrift.Orphan) != 0 || len(facts.CodeDrift.Unbaselined) != 0 ||
		len(facts.CodeDrift.ObservedNew) != 0 || len(facts.CodeDrift.ObservedChanged) != 0 || len(facts.CodeDrift.ObservedRemoved) != 0 {
		t.Fatalf("production-like Managed Scope is not aligned: %#v", facts)
	}
	code := volumeFileText(t, root, "aoci.code.txt")
	if !strings.Contains(code, "0000.go[") || strings.Contains(code, "optimization_test.go[") || strings.Contains(code, "excluded-source.txt[") {
		t.Fatalf("Index/Observe/Exclude roles leaked into the Code Volume: %s", code)
	}
	state, exists, err := baseline.Load(root)
	if err != nil || !exists || state == nil {
		t.Fatalf("managed Baseline unavailable: exists=%v err=%v", exists, err)
	}
	if baseline.EffectiveRole(state.Files["optimized/0000.go"]) != machinecontract.ScopeRoleIndex ||
		baseline.EffectiveRole(state.Files["optimized/optimization_test.go"]) != machinecontract.ScopeRoleObserve {
		t.Fatalf("managed Baseline lost Index/Observe roles: %#v", state.Files)
	}
	if _, exists := state.Files["optimized/testdata/excluded-source.txt"]; exists {
		t.Fatal("Exclude object entered the formal Baseline")
	}
}

func assertNoActiveOptimizationRecovery(t *testing.T, root string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(root, ".aoci", "transactions", "entries-*.json"))
	if err != nil || len(matches) != 0 {
		t.Fatalf("optimization left an active retained transaction: matches=%v err=%v", matches, err)
	}
}

func assertActiveOptimizationRecovery(t *testing.T, root string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(root, ".aoci", "transactions", "entries-*.json"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("optimization did not retain exactly one active transaction: matches=%v err=%v", matches, err)
	}
}

func assertOptimizationCheckpointCounts(t *testing.T, root string, reviewed, noChange, replaced int, completed bool) {
	t.Helper()
	stored, err := cognitionoptimization.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	checkpoint := stored.Checkpoint
	if checkpoint.ReviewedCount != reviewed || checkpoint.NoChangeCount != noChange ||
		checkpoint.ReplacedCount != replaced || checkpoint.Completed != completed {
		t.Fatalf("unexpected durable optimization checkpoint: %#v", checkpoint)
	}
}

func cognitionOptimizationObjectRefs(count int) []string {
	refs := make([]string, 0, count)
	for position := 0; position < count; position++ {
		refs = append(refs, fmt.Sprintf("code:optimized/%04d.go", position))
	}
	return refs
}

func reversedStrings(values []string) []string {
	result := append([]string{}, values...)
	for left, right := 0, len(result)-1; left < right; left, right = left+1, right-1 {
		result[left], result[right] = result[right], result[left]
	}
	return result
}

func callCognitionOptimizationMaintain(t *testing.T, session *mcp.ClientSession, objectRefs []string) optimizationMaintainPayload {
	t.Helper()
	arguments := map[string]any{"intent": maintainIntentCognitionOptimization, "scope": cognition.ScopeCode}
	if objectRefs != nil {
		arguments["object_refs"] = objectRefs
	}
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "aoci_maintain", Arguments: arguments})
	if err != nil {
		t.Fatal(err)
	}
	text := resText(t, result)
	if result.IsError {
		t.Fatalf("optimization Maintain failed:\n%s", text)
	}
	var payload optimizationMaintainPayload
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("decode optimization Maintain: %v\n%s", err, text)
	}
	return payload
}

func callCognitionOptimizationUpdate(t *testing.T, session *mcp.ClientSession, arguments map[string]any) optimizationUpdatePayload {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "aoci_update_entry", Arguments: arguments})
	if err != nil {
		t.Fatal(err)
	}
	text := resText(t, result)
	if result.IsError {
		t.Fatalf("optimization Update returned an MCP error:\n%s", text)
	}
	var payload optimizationUpdatePayload
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("decode optimization Update: %v\n%s", err, text)
	}
	return payload
}

func optimizationUpdateArguments(maintain optimizationMaintainPayload, author func(int, optimizationCandidatePayload) string) map[string]any {
	entries := make([]map[string]any, 0, len(maintain.Candidates))
	for position, candidate := range maintain.Candidates {
		newEntry := candidate.ExistingEntry
		if author != nil {
			newEntry = author(position, candidate)
		}
		entries = append(entries, map[string]any{
			"path": candidate.Path, "source_sha256": candidate.SourceSHA256,
			"candidate_id": candidate.CandidateID, "new_entry": newEntry,
		})
	}
	return map[string]any{"code_batch_id": maintain.CodePlan.BatchID, "entries": entries}
}

func assertOptimizationReviewBatch(t *testing.T, payload optimizationMaintainPayload, total, included, remaining int) {
	t.Helper()
	if payload.Status != autoStatusApplied || !payload.Aligned || payload.CodePlan == nil || payload.Governance == nil ||
		!payload.Governance.GovernanceAligned || len(payload.Candidates) != included || payload.CodePlan.Included != included ||
		payload.CodePlan.Included > machinecontract.EntriesBatchMaxItems || payload.Batch.MaxEntries != machinecontract.EntriesBatchMaxItems || payload.Optimization == nil {
		t.Fatalf("invalid aligned optimization batch: %#v", payload)
	}
	assertOptimizationProgress(t, payload.Optimization, "review_required", total,
		payload.Optimization.Reviewed, payload.Optimization.NoChange, payload.Optimization.Replaced, remaining, remaining > 0)
	if payload.Optimization.Included != included || payload.Optimization.CurrentBatchID != payload.CodePlan.BatchID {
		t.Fatalf("optimization and Code batch identities diverged: optimization=%#v plan=%#v", payload.Optimization, payload.CodePlan)
	}
}

func assertOptimizationProgress(t *testing.T, progress *optimizationProgressPayload, state string, total, reviewed, noChange, replaced, remaining int, continuation bool) {
	t.Helper()
	if progress == nil || progress.Version != "cognition-optimization/v1" || progress.State != state ||
		progress.OptimizationID == "" || progress.TotalTargets != total || progress.Reviewed != reviewed ||
		progress.NoChange != noChange || progress.Replaced != replaced || progress.Remaining != remaining ||
		progress.ContinuationRequired != continuation {
		t.Fatalf("unexpected optimization progress: %#v", progress)
	}
}

func assertOptimizationCostContract(t *testing.T, candidate optimizationCandidatePayload) {
	t.Helper()
	for _, field := range []string{
		"f_tokens", "r_tokens", "a_tokens", "s_tokens", "total_tokens",
		"r_target_tokens", "r_max_tokens", "s_target_tokens", "s_max_tokens",
	} {
		raw, ok := candidate.Cost[field]
		var value int
		if !ok || json.Unmarshal(raw, &value) != nil || value < 0 {
			t.Fatalf("candidate %s lacks valid cost.%s: %#v", candidate.ObjectRef, field, candidate.Cost)
		}
	}
	sum := sha256.Sum256([]byte(candidate.ExistingEntry))
	if candidate.ExistingEntrySHA256 != hex.EncodeToString(sum[:]) || candidate.Importance < 1 || candidate.Importance > 9 ||
		candidate.SelectionReason == "" || candidate.SourceSHA256 == "" || candidate.CandidateID == "" {
		t.Fatalf("candidate identity/priority metadata is incomplete: %#v", candidate)
	}
}

func optimizationCostValue(t *testing.T, candidate optimizationCandidatePayload, field string) int {
	t.Helper()
	raw, ok := candidate.Cost[field]
	var value int
	if !ok || json.Unmarshal(raw, &value) != nil {
		t.Fatalf("candidate %s lacks integer cost.%s: %#v", candidate.ObjectRef, field, candidate.Cost)
	}
	return value
}

func optimizationCandidatesByRef(candidates []optimizationCandidatePayload) map[string]optimizationCandidatePayload {
	result := make(map[string]optimizationCandidatePayload, len(candidates))
	for _, candidate := range candidates {
		result[candidate.ObjectRef] = candidate
	}
	return result
}

func optimizationCandidateRefs(candidates []optimizationCandidatePayload) []string {
	refs := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		refs = append(refs, candidate.ObjectRef)
	}
	return refs
}

func optimizationContainsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func refinedOptimizationEntry(t *testing.T, current string) string {
	t.Helper()
	parsed, ok := index.ParseEntryLine(current, 1)
	if !ok {
		t.Fatalf("current optimization Entry is invalid: %q", current)
	}
	return fmt.Sprintf("%s[%s]: F:represent the semantically refined optimization fixture | R:%s | A:%s | S:%s",
		parsed.Filename, parsed.TagsRaw, parsed.R, parsed.Api, parsed.S)
}

func assertOrdinaryVolumeGovernanceAligned(t *testing.T, root string) {
	t.Helper()
	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	set, err := cognition.Load(root, "aoci.txt")
	if err != nil {
		t.Fatal(err)
	}
	facts, err := volumegovernance.Assess(root, cfg, set)
	if err != nil || !facts.GovernanceAligned || len(facts.CodeDrift.Missing) != 0 || len(facts.CodeDrift.Stale) != 0 ||
		len(facts.CodeDrift.Unbaselined) != 0 || len(facts.CodeDrift.Orphan) != 0 {
		t.Fatalf("ordinary Verify facts are not aligned after optimization: facts=%#v err=%v", facts, err)
	}
	ordinary := maintainVolumeBatch(t, connectMCPClient(t, root))
	if ordinary.Status != autoStatusApplied || !ordinary.Aligned || len(ordinary.Candidates) != 0 {
		t.Fatalf("ordinary Maintain/Check/Guide alignment changed after optimization: %#v", ordinary)
	}
}

func readOptimizationTestFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func cognitionOptimizationFormalPreimages(t *testing.T, root string, paths []string) map[string][]byte {
	t.Helper()
	result := make(map[string][]byte, len(paths))
	for _, path := range paths {
		result[path] = readOptimizationTestFile(t, filepath.Join(root, filepath.FromSlash(path)))
	}
	return result
}

func assertCognitionOptimizationFormalPreimages(t *testing.T, root string, before map[string][]byte) {
	t.Helper()
	for path, expected := range before {
		actual := readOptimizationTestFile(t, filepath.Join(root, filepath.FromSlash(path)))
		if !reflect.DeepEqual(actual, expected) {
			t.Fatalf("rejected optimization request changed formal asset %s", path)
		}
	}
}

// A batch delivered again is the same pass: the reason each candidate was
// issued with belongs to that pass, not to the request that redelivers it.
// Asking for the contract by include_instructions cannot repeat object_refs,
// and the redelivery used to fall back to the selector's default reason while
// the Host still held the original text (#168).
func TestCognitionOptimizationRedeliveryKeepsExplicitSelectionReason(t *testing.T) {
	root := buildCognitionOptimizationRepo(t, 3)
	session := connectMCPClient(t, root)
	first := callCognitionOptimizationMaintain(t, session, []string{"code:optimized/0002.go"})
	if len(first.Candidates) != 1 || first.Candidates[0].ObjectRef != "code:optimized/0002.go" ||
		first.Candidates[0].SelectionReason != "explicit_object_ref" {
		t.Fatalf("explicit selection not reported as such: %#v", first.Candidates)
	}
	again := callCognitionOptimizationMaintain(t, session, nil)
	if again.Optimization.OptimizationID != first.Optimization.OptimizationID ||
		again.Optimization.CurrentBatchID != first.Optimization.CurrentBatchID {
		t.Fatalf("redelivery changed the pass: first=%#v again=%#v", first.Optimization, again.Optimization)
	}
	if len(again.Candidates) != 1 || again.Candidates[0].SelectionReason != "explicit_object_ref" {
		t.Fatalf("redelivery must keep the opening reason: %#v", again.Candidates)
	}
}

// A replacement judged before the lock is judged again under it: with a cut
// write pending, the open pass is kept and its batch receipt stays, so the
// cut batch can still close.
func TestReplacingAPassWaitsForAPendingWrite(t *testing.T) {
	root := buildCognitionOptimizationRepo(t, 3)
	session := connectMCPClient(t, root)
	first := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(3))
	stored, err := cognitionoptimization.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	transactions := filepath.Join(root, ".aoci", "transactions")
	if err := os.MkdirAll(transactions, 0o755); err != nil {
		t.Fatal(err)
	}
	pending := filepath.Join(transactions, "entries-"+strings.Repeat("c", 64)+".json")
	if err := os.WriteFile(pending, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, fail := loadCognitionCtx(root)
	if fail != nil {
		t.Fatal(fail.Msg)
	}
	if _, err := replaceOpenOptimizationPass(root, loaded.set.Volumes[cognition.ScopeCode], stored,
		cognitionoptimization.CreateInput{OptimizationID: strings.Repeat("d", 64), RemainingObjectRefs: []string{"code:optimized/0000.go"}}); err == nil {
		t.Fatal("a pass was replaced while a cut write was pending")
	}
	if _, err := codebatch.LoadReceipt(root, first.CodePlan.BatchID); err != nil {
		t.Fatalf("the open pass's batch receipt was retired: %v", err)
	}
}

func TestCognitionOptimizationIncompleteBatchReturnsRepairRequiredNamingMissingPath(t *testing.T) {
	previousLocale := textassets.ActiveLocale()
	t.Cleanup(func() { _ = textassets.SetActiveLocale(previousLocale) })

	for _, tc := range []struct {
		locale               string
		wantActionSubstr     string
		wantNextActionSubstr string
		forbidSubstr         string
	}{
		{
			locale:               textassets.DefaultLocale,
			wantActionSubstr:     "Add the missing candidate(s) and resubmit the same complete batch",
			wantNextActionSubstr: "complete candidate list of the same issued batch",
			forbidSubstr:         "unlocalized",
		},
		{
			locale:               textassets.LegacyLocale,
			wantActionSubstr:     "补齐缺失候选后重交同一完整批次",
			wantNextActionSubstr: "用同一签发批次的完整候选清单补齐全部缺项",
			forbidSubstr:         "非本Locale",
		},
	} {
		t.Run(tc.locale+"/missing_candidate_and_resubmit", func(t *testing.T) {
			root := buildCognitionOptimizationRepo(t, 3)
			session := connectMCPClient(t, root)
			if err := textassets.SetActiveLocale(tc.locale); err != nil {
				t.Fatal(err)
			}
			maintain := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(3))
			if maintain.CodePlan == nil || len(maintain.Candidates) != 3 {
				t.Fatalf("expected 3 optimization candidates: %#v", maintain)
			}
			missing := maintain.Candidates[1]
			partialEntries := make([]map[string]any, 0, 2)
			fullEntries := make([]map[string]any, 0, 3)
			for i, candidate := range maintain.Candidates {
				entry := map[string]any{
					"path":          candidate.Path,
					"source_sha256": candidate.SourceSHA256,
					"candidate_id":  candidate.CandidateID,
					"new_entry":     candidate.ExistingEntry,
				}
				fullEntries = append(fullEntries, entry)
				if i != 1 {
					partialEntries = append(partialEntries, entry)
				}
			}
			codeBefore := readCodeBatchFormalAsset(t, root, "aoci.code.txt")
			baselineBefore := readCodeBatchFormalAsset(t, root, filepath.Join(".aoci", "baseline.json"))

			rawRejected := callVolumeTool(t, session, "aoci_update_entry", map[string]any{
				"code_batch_id": maintain.CodePlan.BatchID,
				"entries":       partialEntries,
			})
			if strings.Contains(rawRejected, `"candidate_index":0`) || strings.Contains(rawRejected, `"candidate_index": 0`) {
				t.Fatalf("optimization missing-candidate finding must omit candidate_index:\n%s", rawRejected)
			}
			var rejected autoResult
			if err := json.Unmarshal([]byte(rawRejected), &rejected); err != nil {
				t.Fatal(err)
			}
			if rejected.Status != autoStatusRepairRequired || rejected.Applied != 0 || rejected.FormalWritesStarted ||
				!rejected.PreserveOtherCandidates || len(rejected.Findings) != 1 {
				t.Fatalf("incomplete optimization batch must return zero-write repair_required: %#v", rejected)
			}
			if len(rejected.RetryScope) != 1 || rejected.RetryScope[0] != missing.ObjectRef {
				t.Fatalf("retry_scope = %v, want [%s]", rejected.RetryScope, missing.ObjectRef)
			}
			finding := rejected.Findings[0]
			if finding.RuleCode != "cognition_optimization_batch_incomplete" || finding.Field != "entries" ||
				finding.Path != missing.Path || finding.CanonicalObjectIdentity != missing.ObjectRef ||
				finding.Expected != "batch_entries=3" || finding.Actual != "submitted_entries=2; missing_count=1" ||
				!strings.Contains(finding.Cause, missing.Path) ||
				strings.Contains(finding.Cause, tc.forbidSubstr) ||
				!strings.Contains(finding.SafeRepairAction, tc.wantActionSubstr) ||
				!strings.Contains(rejected.NextAction, tc.wantNextActionSubstr) {
				t.Fatalf("optimization incomplete finding did not localize clearly: finding=%+v next=%q", finding, rejected.NextAction)
			}
			assertCodeBatchFormalAssetUnchanged(t, root, "aoci.code.txt", codeBefore)
			assertCodeBatchFormalAssetUnchanged(t, root, filepath.Join(".aoci", "baseline.json"), baselineBefore)

			// Adding the missing candidate back lets the original optimization batch apply cleanly.
			applied := applyVolumeBatch(t, session, map[string]any{
				"code_batch_id": maintain.CodePlan.BatchID,
				"entries":       fullEntries,
			})
			if applied.Status != autoStatusApplied || !applied.Aligned {
				t.Fatalf("complete optimization batch did not apply after repair: %#v", applied)
			}
		})
	}

	t.Run("drifted_source_keeps_incomplete_optimization_stopped", func(t *testing.T) {
		root := buildCognitionOptimizationRepo(t, 3)
		session := connectMCPClient(t, root)
		maintain := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(3))
		driftedPath := filepath.Join(root, filepath.FromSlash(maintain.Candidates[1].Path))
		data, err := os.ReadFile(driftedPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(driftedPath, append(data, []byte("// drift\n")...), 0o644); err != nil {
			t.Fatal(err)
		}
		partialEntries := []map[string]any{
			{"path": maintain.Candidates[0].Path, "source_sha256": maintain.Candidates[0].SourceSHA256,
				"candidate_id": maintain.Candidates[0].CandidateID, "new_entry": maintain.Candidates[0].ExistingEntry},
			{"path": maintain.Candidates[2].Path, "source_sha256": maintain.Candidates[2].SourceSHA256,
				"candidate_id": maintain.Candidates[2].CandidateID, "new_entry": maintain.Candidates[2].ExistingEntry},
		}
		rejectedRaw := callVolumeTool(t, session, "aoci_update_entry", map[string]any{
			"code_batch_id": maintain.CodePlan.BatchID,
			"entries":       partialEntries,
		})
		var rejected autoResult
		if err := json.Unmarshal([]byte(rejectedRaw), &rejected); err != nil {
			t.Fatal(err)
		}
		if rejected.Status != autoStatusStopped || rejected.Applied != 0 || rejected.FormalWritesStarted ||
			!strings.Contains(rejectedRaw, "code_candidate_plan_stale") {
			t.Fatalf("drifted optimization batch must stay stopped with code_candidate_plan_stale, got %#v\n%s", rejected, rejectedRaw)
		}
	})

	t.Run("locale_switch_keeps_incomplete_optimization_stopped_explicit_and_omitted_bindings", func(t *testing.T) {
		root := buildCognitionOptimizationRepo(t, 3)
		// Start the repository explicitly in en-US so switching to zh-CN
		// changes Root/CompositeIdentity while leaving aoci.code.txt and all
		// source files byte-for-byte identical.
		cfg, err := config.LoadBase(root)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Locale = textassets.DefaultLocale
		if err := config.Save(root, cfg); err != nil {
			t.Fatal(err)
		}
		rootText := volumeFileText(t, root, "aoci.txt")
		if strings.Contains(rootText, "#Locale: zh-CN") {
			rootText = strings.Replace(rootText, "#Locale: zh-CN", "#Locale: en-US", 1)
		} else if !strings.Contains(rootText, "#Locale:") {
			rootText = strings.Replace(rootText, "#AOCI:v1\n", "#AOCI:v1\n#Locale: en-US\n", 1)
		}
		writeVolumeTestFile(t, root, "aoci.txt", rootText)
		refreshVolumeBaseline(t, root)

		session := connectMCPClient(t, root)
		maintain := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(3))
		if maintain.CodePlan == nil || len(maintain.Candidates) != 3 {
			t.Fatalf("expected 3 optimization candidates: %#v", maintain)
		}

		// Switch repository Locale from en-US to zh-CN without modifying
		// aoci.code.txt or any source file.
		codeBefore := readCodeBatchFormalAsset(t, root, "aoci.code.txt")
		cfg, err = config.LoadBase(root)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Locale = textassets.LegacyLocale
		if err := config.Save(root, cfg); err != nil {
			t.Fatal(err)
		}
		switchedRoot := strings.Replace(volumeFileText(t, root, "aoci.txt"), "#Locale: en-US", "#Locale: zh-CN", 1)
		if switchedRoot == volumeFileText(t, root, "aoci.txt") {
			t.Fatalf("fixture aoci.txt did not contain #Locale: en-US:\n%s", switchedRoot)
		}
		writeVolumeTestFile(t, root, "aoci.txt", switchedRoot)
		refreshVolumeBaseline(t, root)
		assertCodeBatchFormalAssetUnchanged(t, root, "aoci.code.txt", codeBefore)
		baselineBefore := readCodeBatchFormalAsset(t, root, filepath.Join(".aoci", "baseline.json"))

		restarted := connectMCPClient(t, root)
		explicitPartial := []map[string]any{
			{"path": maintain.Candidates[0].Path, "source_sha256": maintain.Candidates[0].SourceSHA256,
				"candidate_id": maintain.Candidates[0].CandidateID, "new_entry": maintain.Candidates[0].ExistingEntry},
			{"path": maintain.Candidates[2].Path, "source_sha256": maintain.Candidates[2].SourceSHA256,
				"candidate_id": maintain.Candidates[2].CandidateID, "new_entry": maintain.Candidates[2].ExistingEntry},
		}
		omittedPartial := []map[string]any{
			{"path": maintain.Candidates[0].Path, "new_entry": maintain.Candidates[0].ExistingEntry},
			{"path": maintain.Candidates[2].Path, "new_entry": maintain.Candidates[2].ExistingEntry},
		}
		for label, entries := range map[string][]map[string]any{
			"explicit_bindings": explicitPartial,
			"omitted_bindings":  omittedPartial,
		} {
			raw := callVolumeTool(t, restarted, "aoci_update_entry", map[string]any{
				"code_batch_id": maintain.CodePlan.BatchID,
				"entries":       entries,
			})
			var rejected autoResult
			if err := json.Unmarshal([]byte(raw), &rejected); err != nil {
				t.Fatal(err)
			}
			if rejected.Status != autoStatusStopped || rejected.Applied != 0 || rejected.FormalWritesStarted ||
				!strings.Contains(raw, "code_candidate_plan_stale") {
				t.Fatalf("%s: locale-switched incomplete optimization batch must return stopped/code_candidate_plan_stale, got %#v\n%s",
					label, rejected, raw)
			}
			assertCodeBatchFormalAssetUnchanged(t, root, "aoci.code.txt", codeBefore)
			assertCodeBatchFormalAssetUnchanged(t, root, filepath.Join(".aoci", "baseline.json"), baselineBefore)
		}
	})

	t.Run("scope_policy_change_keeps_incomplete_optimization_stopped", func(t *testing.T) {
		root := buildManagedScopeCognitionOptimizationRepo(t, 3)
		session := connectMCPClient(t, root)
		maintain := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(3))
		codeBefore := readCodeBatchFormalAsset(t, root, "aoci.code.txt")

		cfg, err := config.LoadBase(root)
		if err != nil {
			t.Fatal(err)
		}
		policy := *cfg.ManagedScope
		policy.ApprovalThresholds.EntryRemovalCount++
		policy, err = managedscope.Normalize(policy)
		if err != nil {
			t.Fatal(err)
		}
		cfg.ManagedScope = &policy
		if err := config.Save(root, cfg); err != nil {
			t.Fatal(err)
		}
		assertCodeBatchFormalAssetUnchanged(t, root, "aoci.code.txt", codeBefore)

		partialEntries := []map[string]any{
			{"path": maintain.Candidates[0].Path, "source_sha256": maintain.Candidates[0].SourceSHA256,
				"candidate_id": maintain.Candidates[0].CandidateID, "new_entry": maintain.Candidates[0].ExistingEntry},
			{"path": maintain.Candidates[2].Path, "source_sha256": maintain.Candidates[2].SourceSHA256,
				"candidate_id": maintain.Candidates[2].CandidateID, "new_entry": maintain.Candidates[2].ExistingEntry},
		}
		raw := callVolumeTool(t, session, "aoci_update_entry", map[string]any{
			"code_batch_id": maintain.CodePlan.BatchID,
			"entries":       partialEntries,
		})
		var rejected autoResult
		if err := json.Unmarshal([]byte(raw), &rejected); err != nil {
			t.Fatal(err)
		}
		if rejected.Status != autoStatusStopped || rejected.Applied != 0 || rejected.FormalWritesStarted ||
			!strings.Contains(raw, "code_candidate_plan_stale") {
			t.Fatalf("scope-drifted incomplete optimization batch must stay stopped/code_candidate_plan_stale, got %#v\n%s", rejected, raw)
		}
		assertCodeBatchFormalAssetUnchanged(t, root, "aoci.code.txt", codeBefore)
	})
}

func TestCognitionOptimizationReapplyAfterRevert(t *testing.T) {
	for _, scenario := range []string{"apply", "resume"} {
		t.Run(scenario, func(t *testing.T) {
			root := buildManagedScopeCognitionOptimizationRepo(t, 1)
			session := connectMCPClient(t, root)
			plan := func() optimizationMaintainPayload {
				p := callCognitionOptimizationMaintain(t, session, cognitionOptimizationObjectRefs(1))
				assertOptimizationReviewBatch(t, p, 1, 1, 0)
				return p
			}
			edit := func(p optimizationMaintainPayload, entry string) map[string]any {
				return optimizationUpdateArguments(p, func(int, optimizationCandidatePayload) string { return entry })
			}
			first := plan()
			a := first.Candidates[0].ExistingEntry
			b := refinedOptimizationEntry(t, a)
			if result := callCognitionOptimizationUpdate(t, session, edit(first, b)); !result.Aligned || result.Applied != 1 {
				t.Fatalf("initial edit: %+v", result)
			}
			if undo := callCognitionOptimizationUpdate(t, session, edit(plan(), a)); !undo.Aligned || undo.Applied != 1 {
				t.Fatalf("undo: %+v", undo)
			}
			fresh := plan()
			if fresh.Candidates[0].ExistingEntry != a || fresh.CodePlan.BatchID != first.CodePlan.BatchID {
				t.Fatal("revert did not restore the original Entry and batch identity")
			}
			args := edit(fresh, b)
			wantApplied := 1
			if scenario == "resume" {
				save := saveAtomicBaseline
				t.Cleanup(func() { saveAtomicBaseline = save })
				saveAtomicBaseline = func(string, *baseline.Baseline) error { return errors.New("injected Baseline failure") }
				stopped := callCognitionOptimizationUpdate(t, session, args)
				saveAtomicBaseline = save
				if stopped.Status != autoStatusStopped || !stopped.FormalWritesStarted {
					t.Fatalf("expected interruption after Code write: %+v", stopped)
				}
				assertActiveOptimizationRecovery(t, root)
				wantApplied = 0
			}
			result := callCognitionOptimizationUpdate(t, session, args)
			if !result.Aligned || !result.FormalWritesStarted || result.Applied != wantApplied ||
				!strings.Contains(volumeFileText(t, root, "aoci.code.txt"), b) {
				t.Fatalf("reapply: %+v", result)
			}
			assertOptimizationProgress(t, result.Optimization, "complete", 1, 1, 0, 1, 0, false)
			assertNoActiveOptimizationRecovery(t, root)
			before := cognitionOptimizationFormalPreimages(t, root, []string{"aoci.code.txt", ".aoci/baseline.json"})
			retry := callCognitionOptimizationUpdate(t, session, args)
			if !retry.Aligned || retry.Applied != 0 || retry.FormalWritesStarted {
				t.Fatalf("lost-reply retry: %+v", retry)
			}
			assertCognitionOptimizationFormalPreimages(t, root, before)
		})
	}
}

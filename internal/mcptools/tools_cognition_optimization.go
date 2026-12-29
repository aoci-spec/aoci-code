package mcptools

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/codebatch"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/cognitionoptimization"
	"github.com/aoci-spec/aoci-code/internal/cognitiontxn"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/volumegovernance"
)

const cognitionOptimizationVersion = "cognition-optimization/v1"

var advanceCognitionOptimizationCheckpoint = cognitionoptimization.Advance

type cognitionOptimizationCost struct {
	FTokens       int `json:"f_tokens"`
	RTokens       int `json:"r_tokens"`
	ATokens       int `json:"a_tokens"`
	STokens       int `json:"s_tokens"`
	TotalTokens   int `json:"total_tokens"`
	RTargetTokens int `json:"r_target_tokens"`
	RMaxTokens    int `json:"r_max_tokens"`
	STargetTokens int `json:"s_target_tokens"`
	SMaxTokens    int `json:"s_max_tokens"`
}

type cognitionOptimizationStatus struct {
	Version              string `json:"version"`
	OptimizationID       string `json:"optimization_id,omitempty"`
	State                string `json:"state"`
	CurrentBatchID       string `json:"current_batch_id,omitempty"`
	TotalTargets         int    `json:"total_targets"`
	Included             int    `json:"included"`
	Reviewed             int    `json:"reviewed"`
	NoChange             int    `json:"no_change"`
	Replaced             int    `json:"replaced"`
	Remaining            int    `json:"remaining"`
	ContinuationRequired bool   `json:"continuation_required"`
	// DroppedOpenPass counts the Entries an open pass still had to review
	// when this request replaced it; none of them was changed.
	DroppedOpenPass int `json:"dropped_open_pass,omitempty"`
}

func handleCognitionOptimizationMaintain(
	root, serviceVersion string,
	input maintainIn,
	loaded *cognitionRepoCtx,
	refreshSession *cognitionRefreshSession,
) *mcp.CallToolResult {
	start := time.Now()
	facts, err := volumegovernance.Assess(root, loaded.cfg, loaded.set)
	if err != nil {
		return failResult(&Fail{Code: errInternal, Msg: "cognition_optimization_governance_invalid"})
	}
	// Decided once, before any batch is cut: a loaded current batch keeps the
	// cut its issuance made, so only an issuance reads this.
	if facts.Result != volumegovernance.ResultAligned || !facts.GovernanceAligned {
		return failResult(&Fail{Code: errCandidateInvalid, Msg: "cognition_optimization_requires_ordinary_alignment"})
	}
	if !facts.Code.Enabled || loaded.set.Volumes[cognition.ScopeCode] == nil {
		return failResult(&Fail{Code: errCandidateInvalid, Msg: "cognition_optimization_code_volume_absent"})
	}
	// Preserve v0.2.0 behavior on v1 repositories (including v1 observe): any
	// budget violation refuses cognition_optimization. Only v2 observe opens
	// cognition_optimization for compressing pre-existing over-limit entries
	// before activating v2 enforce.
	budgetPolicy := loaded.cfg.EffectiveCognitionBudget()
	allowObserveBudgetViolations := budgetPolicy.IsV2() && facts.Budget.Mode == machinecontract.BudgetModeObserve
	if len(facts.Budget.Violations) != 0 && !allowObserveBudgetViolations {
		return failResult(&Fail{Code: errCandidateInvalid, Msg: "cognition_optimization_requires_budget_repair_first"})
	}

	stored, loadErr := cognitionoptimization.Load(root)
	switch {
	case loadErr == nil && !stored.Checkpoint.Completed:
		// object_refs while a pass is open name what to review now: the open
		// pass is dropped, no Entry changes, and the answer says how much of
		// it was left. Nobody is made to submit "unchanged" for Entries it
		// never read just to close a pass it no longer wants (scipy, C4).
	case loadErr == nil && stored.Checkpoint.Completed:
		// A completed checkpoint is only a local anti-duplication boundary for
		// the preceding request. A later explicit intent deliberately starts a
		// fresh review without inventing a Policy or Capability epoch.
	case errors.Is(loadErr, cognitionoptimization.ErrCheckpointNotFound):
	case loadErr != nil:
		return failResult(&Fail{Code: errCandidateInvalid, Msg: "cognition_optimization_checkpoint_invalid"})
	}

	var selection cognitionoptimization.Selection
	var plan codebatch.Plan
	var checkpoint cognitionoptimization.Checkpoint
	delivered := false
	open := loadErr == nil && !stored.Checkpoint.Completed
	resuming := open && len(input.ObjectRefs) == 0
	replacedOpen := 0
	if resuming {
		checkpoint = stored.Checkpoint
		if checkpoint.CurrentBatchID != "" {
			plan, selection, err = loadOptimizationCurrentBatch(root, loaded, facts, checkpoint)
			delivered = err == nil
		}
		if !delivered {
			selection, err = selectOptimizationPrefix(root, loaded, checkpoint.RemainingObjectRefs)
		}
	} else {
		if open {
			replacedOpen = len(stored.Checkpoint.RemainingObjectRefs)
		}
		selection, err = selectOptimizationTargets(root, loaded, input.ObjectRefs)
		if err == nil && selection.TotalTargets > 0 {
			refs := optimizationSelectionRefs(selection)
			checkpoint.OptimizationID, err = cognitionOptimizationID(loaded, facts, refs)
			checkpoint.RemainingObjectRefs = refs
			checkpoint.ExplicitObjectRefs = len(input.ObjectRefs) != 0
		}
	}
	if err != nil {
		return failResult(&Fail{Code: errCandidateInvalid, Msg: "cognition_optimization_plan_invalid: " + err.Error()})
	}
	if selection.TotalTargets == 0 {
		return renderEmptyCognitionOptimization(root, serviceVersion, loaded, facts, start)
	}

	var result volumeMaintainResult
	var data []byte
	var publish func(string) error
	limit := codeBatchLimit(loaded.cfg)
	passID := checkpoint.OptimizationID
	for {
		batch := selection.Batch
		if !delivered {
			// Explicit object_refs can change the unissued tail while keeping
			// the exact open batch. Test the final prefix under the old ID
			// before replacing it. Neither preview publishes a receipt.
			checkpoint.OptimizationID = passID
			if replacedOpen > 0 && stored.Checkpoint.CurrentBatchID != "" {
				checkpoint.OptimizationID = stored.Checkpoint.OptimizationID
			}
			plan, publish, err = prepareOptimizationCodePlan(loaded, facts, checkpoint.OptimizationID, batch, limit)
			if err == nil && checkpoint.OptimizationID != passID && plan.BatchID != stored.Checkpoint.CurrentBatchID {
				checkpoint.OptimizationID = passID
				plan, publish, err = prepareOptimizationCodePlan(loaded, facts, passID, batch, limit)
			}
			if err != nil {
				return failResult(&Fail{Code: errCandidateInvalid, Msg: "cognition_optimization_plan_invalid: " + err.Error()})
			}
			batch = batch[:plan.Included]
		}
		checkpoint.CurrentBatchID = plan.BatchID
		result, err = optimizationMaintainResult(root, serviceVersion, input, loaded, facts, plan, batch, checkpoint, replacedOpen, refreshSession)
		if err != nil {
			return failResult(&Fail{Code: errInternal, Msg: err.Error()})
		}
		result.deliveredBatch = delivered
		result.Metrics.DeterministicMs = elapsedMilliseconds(start)
		result.Metrics.SemanticFiles = len(result.Candidates)
		var fits bool
		data, fits, err = maintainPayload(result, loaded.cfg)
		if err != nil {
			return failResult(&Fail{Code: errInternal, Msg: "volumes_maintain_result_invalid"})
		}
		if fits && !delivered && result.InstructionsRef != nil {
			full := input
			full.IncludeInstructions = true
			preview, err := optimizationMaintainResult(root, serviceVersion, full, loaded, facts, plan, batch, checkpoint, replacedOpen, refreshSession)
			if err != nil {
				return failResult(&Fail{Code: errInternal, Msg: err.Error()})
			}
			preview.Metrics = result.Metrics
			_, fits, err = maintainPayload(preview, loaded.cfg)
			if err != nil {
				return failResult(&Fail{Code: errInternal, Msg: "volumes_maintain_result_invalid"})
			}
		}
		if fits {
			break
		}
		limit = len(batch) - 1
	}
	if !delivered {
		if err := publish(root); err != nil {
			return failResult(&Fail{Code: errCandidateInvalid, Msg: "cognition_optimization_plan_invalid: " + err.Error()})
		}
		create := cognitionoptimization.CreateInput{OptimizationID: checkpoint.OptimizationID,
			CurrentBatchID: checkpoint.CurrentBatchID, RemainingObjectRefs: checkpoint.RemainingObjectRefs,
			ExplicitObjectRefs: checkpoint.ExplicitObjectRefs}
		switch {
		case resuming && stored.Checkpoint.CurrentBatchID != "":
			// A stale receipt can be replaced over the same ordered prefix.
			_, err = cognitionoptimization.RebindBatch(root, stored.SHA256, checkpoint.OptimizationID,
				stored.Checkpoint.CurrentBatchID, checkpoint.CurrentBatchID)
		case resuming:
			_, err = cognitionoptimization.BindBatch(root, stored.SHA256, checkpoint.OptimizationID, checkpoint.CurrentBatchID)
		case open:
			_, err = replaceOpenOptimizationPass(root, loaded.set.Volumes[cognition.ScopeCode], stored, create)
		case loadErr == nil:
			_, err = cognitionoptimization.RestartCompleted(root, stored.SHA256, create)
		default:
			_, err = cognitionoptimization.Create(root, create)
		}
		if err != nil {
			return failResult(&Fail{Code: errCandidateInvalid, Msg: "cognition_optimization_plan_invalid: " + err.Error()})
		}
	}
	response := maintainResponse(data, result, refreshSession)
	event := ledger.Event{Op: "maintain", Source: ledger.SourceAgent,
		Result: ledger.ResultOK, PathsCount: len(result.Candidates), DurationMs: result.Metrics.DeterministicMs,
		AOCIToolCalls: 1, SemanticFiles: len(result.Candidates),
		GovernanceResult: result.Result, NextAction: result.NextAction, FormalWritesStarted: ledgerFlag(false)}
	if response.IsError {
		event.Result = ledger.ResultError
	}
	if result.CodePlan != nil {
		event.BatchID = result.CodePlan.BatchID
	}
	ledger.Append(root, loaded.cfg.LedgerEnabled, event)
	return response
}

func optimizationMaintainResult(root, serviceVersion string, input maintainIn, loaded *cognitionRepoCtx, facts *volumegovernance.Facts,
	plan codebatch.Plan, batch []cognitionoptimization.Candidate, checkpoint cognitionoptimization.Checkpoint, replacedOpen int,
	refreshSession *cognitionRefreshSession) (volumeMaintainResult, error) {
	orderedPlan := reorderOptimizationPlan(plan, batch)
	result := volumeMaintainResult{
		Version: 1, Status: autoStatusApplied, Result: volumegovernance.ResultAligned, Aligned: true,
		RequestedScope: input.Scope, AffectedDomains: []string{}, Candidates: []volumeMaintainCandidate{},
		OrphanRemovals: []string{}, Sets: volumeMaintainSets{Review: []string{}, Write: []string{}, Guard: []string{"root", "meta", cognition.ScopeCode}},
		CodePlan: transportCodePlan(orderedPlan), Governance: &volumegovernance.TransportFacts{Facts: facts},
		Receipt: newVolumeCognitionReceipt(root, serviceVersion, loaded.set, mustVolumeScope(loaded.set)),
		Metrics: autoMetrics{AOCIToolCalls: 1}, SemanticGenerated: false, NetworkAccessed: false,
		NextAction: "review_complete_cognition_optimization_batch",
	}
	thresholds := optimizationEScaleThresholds(loaded.set)
	// The reason a candidate was issued with is part of the pass, not of this
	// request: a batch delivered again (the Host asking for the contract by
	// include_instructions, where object_refs may not be repeated) keeps the
	// explicit_object_ref the checkpoint recorded at the opening (#168).
	explicit := checkpoint.ExplicitObjectRefs
	for _, candidate := range batch {
		issued := optimizationPlanCandidate(orderedPlan, candidate.ObjectRef)
		if issued == nil {
			return volumeMaintainResult{}, fmt.Errorf("cognition_optimization_candidate_identity_missing")
		}
		item := optimizationMaintainCandidate(candidate, *issued, explicit)
		fillVolumeCandidateScale(root, thresholds, &item)
		result.Candidates = append(result.Candidates, item)
	}
	result.Sets.Write = candidateRefs(result.Candidates)
	result.Sets.Review = reviewClosure(loaded.set, result.Candidates)
	result.Batch = volumeAuthoringBatch{
		LogicalPlan: orderedPlan.PlanID, BatchIdentity: orderedPlan.BatchID,
		TotalTargets: checkpoint.ReviewedCount + len(checkpoint.RemainingObjectRefs),
		MaxEntries:   codeBatchLimit(loaded.cfg), TransportBudgetBytes: orderedPlan.TransportBudgetBytes, Included: len(batch),
		Remaining:            len(checkpoint.RemainingObjectRefs) - len(batch),
		CompleteCandidateSet: true,
		ContinuationRequired: len(checkpoint.RemainingObjectRefs) > len(batch),
		CompositeIdentity:    facts.CompositeIdentity, ScopePolicyIdentity: facts.ManagedScope.PolicyIdentity,
		NextAction: "review_complete_cognition_optimization_batch",
	}
	result.Optimization = optimizationStatus(checkpoint, len(batch), "review_required")
	result.Optimization.DroppedOpenPass = replacedOpen
	contract, contractErr := buildAuthoringContract(loaded.cfg, loaded.set.Meta.Raw, []string{cognition.ScopeCode})
	if contractErr != nil {
		return volumeMaintainResult{}, fmt.Errorf("cognition_optimization_authoring_contract_invalid: %w", contractErr)
	}
	var extra []string
	if optimizationBatchReviewsSAbsent(result.Candidates) {
		// The selector surfaced a high-importance Entry without S. The model
		// gets the same "look where the behaviour is decided" instruction the
		// authoring contract carries, plus the one fact specific to this
		// batch: returning the Entry unchanged is a valid outcome. It rides in
		// instructions even when the contract itself travels by reference.
		extra = []string{mcpMessage("volumes.optimization.review")}
	}
	attachAuthoringContract(&result, contract, extra, refreshSession, input.IncludeInstructions)
	return result, nil
}

func renderEmptyCognitionOptimization(root, serviceVersion string, loaded *cognitionRepoCtx, facts *volumegovernance.Facts, start time.Time) *mcp.CallToolResult {
	result := volumeMaintainResult{
		Version: 1, Status: autoStatusApplied, Result: volumegovernance.ResultAligned, Aligned: true,
		AffectedDomains: []string{}, Candidates: []volumeMaintainCandidate{}, OrphanRemovals: []string{},
		Sets:       volumeMaintainSets{Review: []string{}, Write: []string{}, Guard: []string{"root", "meta", cognition.ScopeCode}},
		Governance: &volumegovernance.TransportFacts{Facts: facts}, Receipt: newVolumeCognitionReceipt(root, serviceVersion, loaded.set, mustVolumeScope(loaded.set)),
		Metrics:           autoMetrics{AOCIToolCalls: 1, DeterministicMs: elapsedMilliseconds(start)},
		SemanticGenerated: false, NetworkAccessed: false, NextAction: "none",
		Optimization: &cognitionOptimizationStatus{Version: cognitionOptimizationVersion, State: "complete"},
	}
	return renderMaintainTransport(result, loaded.cfg, nil)
}

func selectOptimizationTargets(root string, loaded *cognitionRepoCtx, objectRefs []string) (cognitionoptimization.Selection, error) {
	entries, err := optimizationAlignedEntries(root, optimizationEScaleThresholds(loaded.set), loaded.set.Volumes[cognition.ScopeCode], objectRefs)
	if err != nil {
		return cognitionoptimization.Selection{}, err
	}
	return cognitionoptimization.Select(entries, loaded.cfg.EffectiveCognitionBudget(), cognitionoptimization.SelectOptions{
		ObjectRefs: objectRefs, MaxEntries: codeBatchLimit(loaded.cfg),
		SQuota: index.ExtractSQuotaThresholds(string(loaded.set.Meta.Raw)),
	})
}

// selectOptimizationPrefix measures just the prefix eligible for the next
// batch and retains the checkpoint's review order.
func selectOptimizationPrefix(root string, loaded *cognitionRepoCtx, remaining []string) (cognitionoptimization.Selection, error) {
	limit := min(codeBatchLimit(loaded.cfg), len(remaining))
	if limit == 0 {
		return cognitionoptimization.Selection{}, fmt.Errorf("optimization checkpoint has no remaining objects")
	}
	refs := remaining[:limit]
	entries, err := optimizationAlignedEntries(root, optimizationEScaleThresholds(loaded.set), loaded.set.Volumes[cognition.ScopeCode], refs)
	if err != nil {
		return cognitionoptimization.Selection{}, err
	}
	measured, err := cognitionoptimization.Select(entries, loaded.cfg.EffectiveCognitionBudget(), cognitionoptimization.SelectOptions{
		ObjectRefs: refs, MaxEntries: limit, SQuota: index.ExtractSQuotaThresholds(string(loaded.set.Meta.Raw)),
	})
	if err != nil {
		return cognitionoptimization.Selection{}, err
	}
	return reorderOptimizationSelection(measured, refs), nil
}

func loadOptimizationCurrentBatch(root string, loaded *cognitionRepoCtx, facts *volumegovernance.Facts, checkpoint cognitionoptimization.Checkpoint) (codebatch.Plan, cognitionoptimization.Selection, error) {
	receipt, err := codebatch.LoadReceipt(root, checkpoint.CurrentBatchID)
	if err != nil {
		return codebatch.Plan{}, cognitionoptimization.Selection{}, err
	}
	if receipt.BatchID != checkpoint.CurrentBatchID ||
		(receipt.OptimizationID != "" && receipt.OptimizationID != checkpoint.OptimizationID) ||
		receipt.CompositeIdentity != facts.CompositeIdentity || receipt.ScopePolicyIdentity != facts.ManagedScope.PolicyIdentity ||
		receipt.CodeVolumePath != facts.Code.Path || receipt.CodeVolumeSHA256 != facts.Code.SHA256 {
		return codebatch.Plan{}, cognitionoptimization.Selection{}, fmt.Errorf("optimization candidate receipt is stale")
	}
	if len(receipt.Targets) > len(checkpoint.RemainingObjectRefs) {
		return codebatch.Plan{}, cognitionoptimization.Selection{}, fmt.Errorf("optimization checkpoint batch exceeds remaining objects")
	}
	entries := make([]cognitionoptimization.AlignedEntry, 0, len(receipt.Targets))
	thresholds := optimizationEScaleThresholds(loaded.set)
	wanted := map[string]bool{}
	for _, ref := range checkpoint.RemainingObjectRefs[:len(receipt.Targets)] {
		wanted[ref] = true
	}
	for _, target := range receipt.Targets {
		if !wanted[target.ObjectRef] {
			return codebatch.Plan{}, cognitionoptimization.Selection{}, fmt.Errorf("optimization receipt does not match checkpoint prefix")
		}
		// Line-ending tolerance keeps governance aligned across an LF/CRLF
		// change, but the write binds raw bytes: a receipt replayed over them
		// was refused forever. A stale source makes the caller plan afresh
		// (audit G3-07).
		if live, hashErr := baseline.HashFile(filepath.Join(root, filepath.FromSlash(target.Path))); hashErr != nil || live.SHA256 != target.SourceSHA256 {
			return codebatch.Plan{}, cognitionoptimization.Selection{}, fmt.Errorf("optimization candidate source is stale: %s", target.Path)
		}
		entries = append(entries, cognitionoptimization.AlignedEntry{ObjectRef: target.ObjectRef, Path: target.Path,
			SourceSHA256: target.SourceSHA256, ExistingEntry: target.ExistingEntry,
			EScaleMismatch: optimizationEScaleMismatch(root, thresholds, target.Path, target.ExistingEntry)})
	}
	measured, err := cognitionoptimization.Select(entries, loaded.cfg.EffectiveCognitionBudget(), cognitionoptimization.SelectOptions{
		MaxEntries: len(entries), SQuota: index.ExtractSQuotaThresholds(string(loaded.set.Meta.Raw)),
	})
	if err != nil {
		return codebatch.Plan{}, cognitionoptimization.Selection{}, err
	}
	selection := reorderOptimizationSelection(measured, checkpoint.RemainingObjectRefs[:len(receipt.Targets)])
	plan := codebatch.Plan{Version: receipt.Version, PlanID: receipt.PlanID, BatchID: receipt.BatchID,
		CompositeIdentity: receipt.CompositeIdentity, ScopePolicyIdentity: receipt.ScopePolicyIdentity,
		CodeVolumePath: receipt.CodeVolumePath, CodeVolumeSHA256: receipt.CodeVolumeSHA256,
		TotalTargets: len(receipt.Targets), MaxEntries: codeBatchLimit(loaded.cfg),
		TransportBudgetBytes: maintainTransportBudget(loaded.cfg),
		Included:             len(receipt.Targets), CompleteCandidateSetForBatch: true,
		Candidates: make([]codebatch.Candidate, 0, len(receipt.Targets)), NextAction: "author_complete_current_machine_batch"}
	for _, target := range receipt.Targets {
		plan.Candidates = append(plan.Candidates, codebatch.Candidate{Target: target})
	}
	return reorderOptimizationPlan(plan, selection.Batch), selection, nil
}

func optimizationAlignedEntries(root string, thresholds *index.EScaleThresholds, asset *cognition.Asset, objectRefs []string) ([]cognitionoptimization.AlignedEntry, error) {
	if asset == nil {
		return nil, fmt.Errorf("code Volume is absent")
	}
	wanted := map[string]bool{}
	for _, ref := range objectRefs {
		wanted[strings.TrimSpace(ref)] = true
	}
	result := make([]cognitionoptimization.AlignedEntry, 0, len(asset.Objects))
	for _, object := range asset.Objects {
		if len(wanted) != 0 && !wanted[object.CanonicalRef] {
			continue
		}
		if object.Entry == nil || object.Entry.RelPath == "" {
			return nil, fmt.Errorf("code object %s has no repository path", object.CanonicalRef)
		}
		fingerprint, err := baseline.HashFile(filepath.Join(root, filepath.FromSlash(object.Entry.RelPath)))
		if err != nil {
			return nil, fmt.Errorf("hash %s: %w", object.CanonicalRef, err)
		}
		result = append(result, cognitionoptimization.AlignedEntry{ObjectRef: object.CanonicalRef,
			Path: object.Entry.RelPath, SourceSHA256: fingerprint.SHA256, ExistingEntry: object.CanonicalLine,
			EScaleMismatch: optimizationEScaleMismatch(root, thresholds, object.Entry.RelPath, object.CanonicalLine)})
	}
	return result, nil
}

// prepareOptimizationCodePlan sizes the selector's order before sorting
// the issued prefix for its receipt identity. Publication follows wire sizing.
func prepareOptimizationCodePlan(loaded *cognitionRepoCtx, facts *volumegovernance.Facts, pass string, candidates []cognitionoptimization.Candidate, limit int) (codebatch.Plan, func(string) error, error) {
	values := make([]codebatch.Candidate, 0, len(candidates))
	for _, candidate := range candidates {
		values = append(values, codebatch.Candidate{Target: codebatch.Target{Change: cognition.ImpactChangeUpdate,
			ObjectRef: candidate.ObjectRef, Path: candidate.Path, SourceSHA256: candidate.SourceSHA256,
			ExistingEntry: candidate.ExistingEntry}})
	}
	budget := optimizationCandidateBudget(loaded.cfg, loaded.set, values)
	issued := cutMaintainCodeBatch(values, limit, budget)
	ordered, _ := codebatch.Select(issued, 0)
	return codebatch.PrepareOptimizationBatch(parallelIdentitiesOf(facts, loaded.set), pass, ordered, codeBatchLimit(loaded.cfg), budget.Total)
}

// optimizationReasonSAbsentHighImportance names the selection reason for a
// C>=HighImportanceMinC Entry carrying S:-; budget overage and an explicit
// object_ref still take precedence, matching the selector's order.
const optimizationReasonSAbsentHighImportance = "s_absent_high_importance"

// optimizationReasonEScaleMismatch names the selection reason for an Entry
// whose E scale letter contradicts its source line count; S absence and
// budget overage still outrank it, matching the selector's order.
const optimizationReasonEScaleMismatch = "e_scale_mismatch"

// optimizationEScaleThresholds reads the Meta's code E scale bands once per
// request; nil means the Meta declares none and nothing is judged.
func optimizationEScaleThresholds(set *cognition.Set) *index.EScaleThresholds {
	if set == nil || len(set.Meta.Raw) == 0 {
		return nil
	}
	thresholds := index.ExtractEScaleThresholds(index.ScopedDictionaryText(string(set.Meta.Raw), "code"))
	if thresholds == nil || !thresholds.HasThresholds() {
		return nil
	}
	return thresholds
}

// optimizationEScaleMismatch is the same judgement Verify and Check report,
// made per aligned Entry so the selector can rank it; an unreadable source or
// a path outside the audit counts as no mismatch.
func optimizationEScaleMismatch(root string, thresholds *index.EScaleThresholds, rel, line string) bool {
	if thresholds == nil || rel == "" || !index.ShouldCheckEScalePath(rel) {
		return false
	}
	lines, _, err := afs.CountFileLinesInRoot(root, rel)
	if err != nil {
		return false
	}
	return index.CheckEScaleDetail(line, lines, thresholds) != nil
}

func optimizationBatchReviewsSAbsent(candidates []volumeMaintainCandidate) bool {
	for _, candidate := range candidates {
		if candidate.SelectionReason == optimizationReasonSAbsentHighImportance {
			return true
		}
	}
	return false
}

func optimizationMaintainCandidate(measured cognitionoptimization.Candidate, issued codebatch.Candidate, explicit bool) volumeMaintainCandidate {
	reason := "c_importance_and_entry_cost"
	if measured.EScaleMismatchFact {
		reason = optimizationReasonEScaleMismatch
	}
	if measured.SAbsentHighImportance {
		reason = optimizationReasonSAbsentHighImportance
	}
	if measured.TargetOverageTokens > 0 {
		reason = "c_band_target_overage"
	}
	if measured.MaxOverageTokens > 0 {
		reason = "c_band_max_overage"
	}
	if explicit {
		reason = "explicit_object_ref"
	}
	return volumeMaintainCandidate{Domain: cognition.ScopeCode, Change: cognition.ImpactChangeUpdate,
		ObjectRef: measured.ObjectRef, Path: measured.Path, ExistingEntry: measured.ExistingEntry,
		ExistingEntrySHA256: entrySHA256(measured.ExistingEntry), SourceSHA256: measured.SourceSHA256,
		CandidateID: issued.CandidateID, ModelAuthoringOnly: true,
		Importance: measured.Importance, SelectionReason: reason,
		Cost: &cognitionOptimizationCost{FTokens: measured.Cost.FTokens, RTokens: measured.Cost.RTokens,
			ATokens: measured.Cost.ATokens, STokens: measured.Cost.STokens, TotalTokens: measured.Cost.TotalTokens,
			RTargetTokens: measured.RTargetTokens, RMaxTokens: measured.RMaxTokens,
			STargetTokens: measured.STargetTokens, SMaxTokens: measured.SMaxTokens}}
}

func optimizationPlanCandidate(plan codebatch.Plan, objectRef string) *codebatch.Candidate {
	for index := range plan.Candidates {
		if plan.Candidates[index].ObjectRef == objectRef {
			return &plan.Candidates[index]
		}
	}
	return nil
}

func reorderOptimizationPlan(plan codebatch.Plan, ordered []cognitionoptimization.Candidate) codebatch.Plan {
	byRef := map[string]codebatch.Candidate{}
	for _, candidate := range plan.Candidates {
		byRef[candidate.ObjectRef] = candidate
	}
	plan.Candidates = plan.Candidates[:0]
	for _, candidate := range ordered {
		if value, ok := byRef[candidate.ObjectRef]; ok {
			plan.Candidates = append(plan.Candidates, value)
		}
	}
	return plan
}

func reorderOptimizationSelection(selection cognitionoptimization.Selection, refs []string) cognitionoptimization.Selection {
	byRef := map[string]cognitionoptimization.Candidate{}
	for _, candidate := range selection.Batch {
		byRef[candidate.ObjectRef] = candidate
	}
	ordered := make([]cognitionoptimization.Candidate, 0, len(refs))
	for _, ref := range refs {
		if candidate, ok := byRef[ref]; ok {
			ordered = append(ordered, candidate)
		}
	}
	selection.Batch = ordered
	selection.TotalTargets = len(ordered)
	selection.RemainingObjectRefs = []string{}
	return selection
}

func optimizationSelectionRefs(selection cognitionoptimization.Selection) []string {
	result := make([]string, 0, selection.TotalTargets)
	for _, candidate := range selection.Batch {
		result = append(result, candidate.ObjectRef)
	}
	return append(result, selection.RemainingObjectRefs...)
}

func cognitionOptimizationID(loaded *cognitionRepoCtx, facts *volumegovernance.Facts, refs []string) (string, error) {
	budgetID, err := cognitionbudget.Identity(loaded.cfg.EffectiveCognitionBudget())
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	// A completed A→B→A cycle restores every deterministic input. Bind the
	// review occurrence once, then reuse the checkpoint across deliveries,
	// process restarts and recovery. No clock or formal identity is changed.
	for _, value := range append([]string{cognitionOptimizationVersion, rand.Text(), facts.CompositeIdentity,
		facts.ManagedScope.PolicyIdentity, facts.Code.SHA256, budgetID}, refs...) {
		var length [8]byte
		binary.BigEndian.PutUint64(length[:], uint64(len(value)))
		_, _ = hash.Write(length[:])
		_, _ = hash.Write([]byte(value))
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func optimizationStatus(checkpoint cognitionoptimization.Checkpoint, included int, state string) *cognitionOptimizationStatus {
	remainingAfterBatch := len(checkpoint.RemainingObjectRefs) - included
	if remainingAfterBatch < 0 {
		remainingAfterBatch = 0
	}
	return &cognitionOptimizationStatus{Version: cognitionOptimizationVersion,
		OptimizationID: checkpoint.OptimizationID, State: state, CurrentBatchID: checkpoint.CurrentBatchID,
		TotalTargets: checkpoint.ReviewedCount + len(checkpoint.RemainingObjectRefs), Included: included,
		Reviewed: checkpoint.ReviewedCount, NoChange: checkpoint.NoChangeCount, Replaced: checkpoint.ReplacedCount,
		Remaining: remainingAfterBatch, ContinuationRequired: remainingAfterBatch > 0}
}

func entrySHA256(line string) string {
	digest := sha256.Sum256([]byte(line))
	return hex.EncodeToString(digest[:])
}

type cognitionOptimizationUpdateContext struct {
	Checkpoint       cognitionoptimization.StoredCheckpoint
	BatchID          string
	Reviewed         int
	NoChange         int
	Replaced         int
	SubmissionSHA256 string
	AlreadyAdvanced  bool
}

func cognitionOptimizationSubmissionIdentity(
	optimizationID string,
	receipt codebatch.Receipt,
	input []updateEntryItemIn,
) (string, int, int, error) {
	if receipt.OptimizationID != "" && receipt.OptimizationID != optimizationID {
		return "", 0, 0, fmt.Errorf("cognition_optimization_pass_stale")
	}
	if len(input) == 0 {
		return "", 0, 0, fmt.Errorf("cognition_optimization_batch_incomplete")
	}
	byPath := make(map[string]updateEntryItemIn, len(input))
	for _, item := range input {
		if strings.TrimSpace(item.ObjectRef) != "" || strings.TrimSpace(item.Path) == "" {
			return "", 0, 0, fmt.Errorf("cognition_optimization_batch_mismatch")
		}
		rel, err := afs.NormalizeRelPath(item.Path)
		if err != nil || byPath[rel].Path != "" {
			return "", 0, 0, fmt.Errorf("cognition_optimization_batch_mismatch")
		}
		item.Path = rel
		byPath[rel] = item
	}
	if len(input) != len(receipt.Targets) {
		issued := make(map[string]codebatch.Target, len(receipt.Targets))
		for _, target := range receipt.Targets {
			issued[target.Path] = target
		}
		for rel, item := range byPath {
			target, ok := issued[rel]
			if !ok || strings.ToLower(strings.TrimSpace(item.BatchID)) != receipt.BatchID ||
				strings.ToLower(strings.TrimSpace(item.SourceSHA256)) != target.SourceSHA256 ||
				strings.ToLower(strings.TrimSpace(item.CandidateID)) != target.CandidateID {
				return "", 0, 0, fmt.Errorf("cognition_optimization_batch_mismatch")
			}
		}
		missing := make([]codebatch.Target, 0, len(receipt.Targets)-len(byPath))
		for _, target := range receipt.Targets {
			if _, ok := byPath[target.Path]; !ok {
				missing = append(missing, target)
			}
		}
		return "", 0, 0, &codebatch.SubmissionError{
			Code:           "cognition_optimization_batch_incomplete",
			ExpectedCount:  len(receipt.Targets),
			ActualCount:    len(input),
			MissingTargets: missing,
		}
	}

	hash := sha256.New()
	writeValue := func(value string) {
		var length [8]byte
		binary.BigEndian.PutUint64(length[:], uint64(len(value)))
		_, _ = hash.Write(length[:])
		_, _ = hash.Write([]byte(value))
	}
	writeValue("cognition-optimization-submission/v1")
	writeValue(optimizationID)
	writeValue(receipt.BatchID)
	writeValue(fmt.Sprintf("%d", len(receipt.Targets)))
	noChange, replaced := 0, 0
	for _, target := range receipt.Targets {
		item, ok := byPath[target.Path]
		if !ok || strings.ToLower(strings.TrimSpace(item.BatchID)) != receipt.BatchID ||
			strings.ToLower(strings.TrimSpace(item.SourceSHA256)) != target.SourceSHA256 ||
			strings.ToLower(strings.TrimSpace(item.CandidateID)) != target.CandidateID {
			return "", 0, 0, fmt.Errorf("cognition_optimization_batch_mismatch")
		}
		entry, ok := index.ParseEntryLine(canonicalVolumeCandidateLine(target.Path, item.NewEntry), 1)
		if !ok {
			return "", 0, 0, fmt.Errorf("cognition_optimization_entry_invalid")
		}
		for _, value := range []string{target.ObjectRef, target.Path, target.Change, target.SourceSHA256, target.CandidateID, entry.FullLine} {
			writeValue(value)
		}
		if entry.FullLine == target.ExistingEntry {
			noChange++
		} else {
			replaced++
		}
	}
	return hex.EncodeToString(hash.Sum(nil)), noChange, replaced, nil
}

func prepareCognitionOptimizationUpdate(root string, input []updateEntryItemIn) (*cognitionOptimizationUpdateContext, error) {
	stored, err := cognitionoptimization.Load(root)
	if errors.Is(err, cognitionoptimization.ErrCheckpointNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cognition_optimization_checkpoint_invalid: %w", err)
	}
	checkpoint := stored.Checkpoint
	if len(input) == 0 {
		return nil, nil
	}
	currentMatches, previousMatches := 0, 0
	for _, item := range input {
		batchID := strings.ToLower(strings.TrimSpace(item.BatchID))
		if batchID == "" {
			// An item without a batch id is a direct or compatibility update.
			// It can never belong to an optimization batch, and it must not
			// match a checkpoint whose current id is empty because the
			// optimization completed or is between batches: that checkpoint
			// stays on disk for the life of the repository, and matching it
			// refused every later batch-less update as batch_mixed (#57).
			continue
		}
		if checkpoint.CurrentBatchID != "" && batchID == strings.ToLower(checkpoint.CurrentBatchID) {
			currentMatches++
		}
		if checkpoint.LastCompletedBatchID != "" && batchID == strings.ToLower(checkpoint.LastCompletedBatchID) {
			previousMatches++
		}
	}
	if previousMatches == len(input) && checkpoint.LastCompletedBatchID != "" {
		receipt, receiptErr := codebatch.LoadReceipt(root, checkpoint.LastCompletedBatchID)
		if receiptErr != nil {
			return nil, fmt.Errorf("cognition_optimization_completed_batch_receipt_invalid: %w", receiptErr)
		}
		submissionSHA256, noChange, replaced, identityErr := cognitionOptimizationSubmissionIdentity(
			checkpoint.OptimizationID, receipt, input,
		)
		if identityErr != nil || submissionSHA256 != checkpoint.LastSubmissionSHA256 ||
			len(input) != checkpoint.LastReviewedCount || noChange != checkpoint.LastNoChangeCount || replaced != checkpoint.LastReplacedCount {
			return nil, fmt.Errorf("cognition_optimization_completed_batch_payload_mismatch")
		}
		return &cognitionOptimizationUpdateContext{Checkpoint: stored, BatchID: checkpoint.LastCompletedBatchID,
			Reviewed: checkpoint.LastReviewedCount, NoChange: checkpoint.LastNoChangeCount,
			Replaced: checkpoint.LastReplacedCount, SubmissionSHA256: submissionSHA256, AlreadyAdvanced: true}, nil
	}
	if currentMatches == 0 && previousMatches == 0 {
		return nil, nil
	}
	if currentMatches != len(input) || checkpoint.Completed || checkpoint.CurrentBatchID == "" {
		return nil, fmt.Errorf("cognition_optimization_batch_mixed")
	}
	receipt, err := codebatch.LoadReceipt(root, checkpoint.CurrentBatchID)
	if err != nil {
		return nil, fmt.Errorf("cognition_optimization_receipt_invalid: %w", err)
	}
	submissionSHA256, noChange, replaced, identityErr := cognitionOptimizationSubmissionIdentity(
		checkpoint.OptimizationID, receipt, input,
	)
	if identityErr != nil {
		var submissionErr *codebatch.SubmissionError
		if errors.As(identityErr, &submissionErr) && submissionErr.Code == "cognition_optimization_batch_incomplete" {
			if !optimizationReceiptCurrent(root, receipt) {
				return nil, codebatch.ErrPlanStale
			}
		}
		return nil, identityErr
	}
	return &cognitionOptimizationUpdateContext{Checkpoint: stored, BatchID: checkpoint.CurrentBatchID,
		Reviewed: len(input), NoChange: noChange, Replaced: replaced, SubmissionSHA256: submissionSHA256}, nil
}

func optimizationReceiptCurrent(root string, receipt codebatch.Receipt) bool {
	loaded, fail := loadCognitionCtx(root)
	if fail != nil || loaded == nil || loaded.set == nil {
		return false
	}
	facts, err := volumegovernance.Assess(root, loaded.cfg, loaded.set)
	if err != nil || facts == nil {
		return false
	}
	return codebatch.ReceiptCurrent(root, receipt, facts.CompositeIdentity,
		facts.ManagedScope.PolicyIdentity, facts.Code.Path, facts.Code.SHA256)
}

// A superseded optimization batch must not fall through as an ordinary
// submission, even if an intervening edit restored its exact preimage.
// An active transaction uses its own durable recovery proof instead.
func checkOptimizationPass(root string, receipt codebatch.Receipt) *Fail {
	if receipt.OptimizationID == "" {
		return nil
	}
	stored, err := cognitionoptimization.Load(root)
	if err != nil || stored.Checkpoint.OptimizationID != receipt.OptimizationID ||
		stored.Checkpoint.CurrentBatchID != receipt.BatchID || stored.Checkpoint.Completed {
		return &Fail{Code: errWriteConflict, Msg: "cognition_optimization_pass_stale",
			Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
	}
	return nil
}

func advanceCognitionOptimizationUpdate(root string, current *cognitionOptimizationUpdateContext) (*cognitionOptimizationStatus, error) {
	if current == nil {
		return nil, nil
	}
	if current.AlreadyAdvanced {
		checkpoint := current.Checkpoint.Checkpoint
		state := "in_progress"
		if checkpoint.Completed {
			state = "complete"
		}
		return &cognitionOptimizationStatus{Version: cognitionOptimizationVersion,
			OptimizationID: checkpoint.OptimizationID, State: state, CurrentBatchID: checkpoint.CurrentBatchID,
			TotalTargets: checkpoint.ReviewedCount + len(checkpoint.RemainingObjectRefs), Included: current.Reviewed,
			Reviewed: checkpoint.ReviewedCount, NoChange: checkpoint.NoChangeCount, Replaced: checkpoint.ReplacedCount,
			Remaining: len(checkpoint.RemainingObjectRefs), ContinuationRequired: len(checkpoint.RemainingObjectRefs) > 0}, nil
	}
	if current.NoChange+current.Replaced != current.Reviewed {
		return nil, fmt.Errorf("cognition_optimization_batch_classification_incomplete")
	}
	advanced, err := advanceCognitionOptimizationCheckpoint(root, current.Checkpoint.SHA256, cognitionoptimization.AdvanceInput{
		OptimizationID:   current.Checkpoint.Checkpoint.OptimizationID,
		CurrentBatchID:   current.BatchID,
		SubmissionSHA256: current.SubmissionSHA256,
		ReviewedDelta:    current.Reviewed,
		NoChangeDelta:    current.NoChange,
		ReplacedDelta:    current.Replaced,
	})
	if err != nil {
		return nil, err
	}
	checkpoint := advanced.Checkpoint
	state := "in_progress"
	if checkpoint.Completed {
		state = "complete"
	}
	return &cognitionOptimizationStatus{Version: cognitionOptimizationVersion,
		OptimizationID: checkpoint.OptimizationID, State: state, CurrentBatchID: checkpoint.CurrentBatchID,
		TotalTargets: checkpoint.ReviewedCount + len(checkpoint.RemainingObjectRefs), Included: current.Reviewed,
		Reviewed: checkpoint.ReviewedCount, NoChange: checkpoint.NoChangeCount, Replaced: checkpoint.ReplacedCount,
		Remaining: len(checkpoint.RemainingObjectRefs), ContinuationRequired: len(checkpoint.RemainingObjectRefs) > 0}, nil
}

// replaceOpenOptimizationPass drops an open pass for a new one under the
// index lock, so no batch of the dropped pass is between its checks and its
// write while it happens, and retires the dropped pass's issued batch: its
// receipt is removed, so a later or waiting submission of it writes nothing.
// A batch the new pass issues again under the same identity is the same
// batch and stays.
func replaceOpenOptimizationPass(root string, code *cognition.Asset, stored cognitionoptimization.StoredCheckpoint, create cognitionoptimization.CreateInput) (cognitionoptimization.StoredCheckpoint, error) {
	lock, err := afs.AcquireIndexLock(root)
	if err != nil {
		return cognitionoptimization.StoredCheckpoint{}, err
	}
	defer func() { _ = lock.Release() }()
	// What was judged before the lock is judged again under it: a write cut
	// while this request waited needs its receipt to close, and a Volume that
	// moved is not the one the new pass was planned on.
	if pending, pendingErr := cognitiontxn.Pending(root); pendingErr != nil || len(pending) != 0 {
		return cognitionoptimization.StoredCheckpoint{}, fmt.Errorf("cognition_optimization_transaction_pending")
	}
	if current, readErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(code.Descriptor.Path))); readErr != nil || codebatch.BytesSHA256(current) != code.SHA256 {
		return cognitionoptimization.StoredCheckpoint{}, fmt.Errorf("cognition_optimization_volume_moved")
	}
	replaced, err := cognitionoptimization.ReplaceOpen(root, stored.SHA256, create)
	if err != nil {
		return cognitionoptimization.StoredCheckpoint{}, err
	}
	if retired := stored.Checkpoint.CurrentBatchID; retired != "" && retired != create.CurrentBatchID {
		if err := codebatch.RetireReceipt(root, retired); err != nil {
			return cognitionoptimization.StoredCheckpoint{}, err
		}
	}
	return replaced, nil
}

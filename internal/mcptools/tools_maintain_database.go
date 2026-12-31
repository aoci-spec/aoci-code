package mcptools

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/codebatch"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitiontxn"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/dbcognition"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/volumegovernance"
)

type maintainIn struct {
	Scope           string                `json:"scope,omitempty"`
	Intent          string                `json:"intent,omitempty"`
	ObjectRefs      []string              `json:"object_refs,omitempty"`
	Filter          string                `json:"filter,omitempty"`
	ApprovalRequest *humanApprovalRequest `json:"approval_request,omitempty"`
	ObserveReview   *observeReviewRequest `json:"observe_review,omitempty"`
	// IncludeInstructions asks for the complete authoring contract on this
	// response even when this process already sent it (maintain_contract.go).
	IncludeInstructions bool `json:"include_instructions,omitempty"`
	// BatchID asks for one issued sibling of the current parallel plan as the
	// complete current batch (L4); only while a parallel plan is outstanding.
	BatchID string `json:"batch_id,omitempty"`
}

const maintainIntentCognitionOptimization = "cognition_optimization"

type databaseMaintainResult struct {
	Version                 int                              `json:"version"`
	Status                  string                           `json:"status"`
	Aligned                 bool                             `json:"aligned"`
	RequestedScope          string                           `json:"requested_scope"`
	EffectiveScope          string                           `json:"effective_scope"`
	Assessment              dbcognition.Assessment           `json:"database_cognition"`
	Plan                    *dbcognition.Plan                `json:"candidate_plan,omitempty"`
	TransportBudgetBytes    int                              `json:"transport_budget_bytes,omitempty"`
	TransportBudgetExceeded bool                             `json:"transport_budget_exceeded,omitempty"`
	ListTruncation          *volumegovernance.ListTruncation `json:"list_truncation,omitempty"`
	AuthoringContract       string                           `json:"authoring_contract,omitempty"`
	Receipt                 cognitionReceipt                 `json:"cognition_receipt"`
	Metrics                 autoMetrics                      `json:"metrics"`
	Findings                []string                         `json:"findings,omitempty"`
	NextAction              string                           `json:"next_action"`
}

// boundDatabaseMaintainTransport mirrors volumegovernance.BoundListsForTransport
// for explicit scope="database" Maintain responses: current items are folded out
// (Summary keeps their count), actionable items and findings are capped to limit
// with complete totals recorded in list_truncation, and the issued page's Plan
// and Table Evidence stay untouched.
func boundDatabaseMaintainTransport(result *databaseMaintainResult, limit int) {
	if result == nil || limit < 0 {
		return
	}
	totals := map[string]int{}
	originalItems := result.Assessment.Items
	actionable := make([]dbcognition.Item, 0, len(originalItems))
	for _, item := range originalItems {
		if item.State == machinecontract.DatabaseCognitionCurrent {
			continue
		}
		actionable = append(actionable, item)
	}
	if len(actionable) < len(originalItems) || len(actionable) > limit {
		totals["database_cognition.items"] = len(originalItems)
	}
	if len(actionable) > limit {
		actionable = actionable[:limit]
	}
	if len(actionable) != len(originalItems) {
		result.Assessment.Items = actionable
	}
	if len(result.Findings) > limit {
		totals["findings"] = len(result.Findings)
		result.Findings = append([]string{}, result.Findings[:limit]...)
	}
	if len(totals) > 0 {
		result.ListTruncation = &volumegovernance.ListTruncation{Limit: limit, Totals: totals}
	}
}

func databaseMaintainPayload(result databaseMaintainResult, budget int) (databaseMaintainResult, []byte, bool, error) {
	limit := machinecontract.MaintainTransportListLimit
	if result.Plan != nil && result.Plan.TargetCount > 0 {
		limit = maintainCandidateSampleLimit
	}
	for {
		wire := result
		boundDatabaseMaintainTransport(&wire, limit)
		data, err := json.Marshal(wire)
		if err != nil {
			return wire, nil, false, err
		}
		if len(data)+1 <= budget {
			return wire, data, true, nil
		}
		if limit > 0 {
			limit /= 2
			continue
		}
		if result.Plan != nil && result.Plan.TargetCount > 1 {
			return wire, data, false, nil
		}
		wire.TransportBudgetBytes = budget
		wire.TransportBudgetExceeded = true
		data, err = json.Marshal(wire)
		return wire, data, err == nil, err
	}
}

func handleMaintainInput(root, mcpServiceVersion string, input maintainIn, refreshSession *cognitionRefreshSession) *mcp.CallToolResult {
	return handleMaintainInputFor(root, mcpServiceVersion, input, refreshSession, volumeDeliveryOwner{direct: "direct"})
}

func handleMaintainInputFor(root, mcpServiceVersion string, input maintainIn, refreshSession *cognitionRefreshSession, owner volumeDeliveryOwner) *mcp.CallToolResult {
	var rolled rootOverviewProgress
	return withRootOverviewProgress(maintainInput(root, mcpServiceVersion, input, refreshSession, owner, &rolled), rolled)
}

// maintainInput is the Maintain request proper; rolled reports a Root
// overview write this call rolled forward before it answered.
func maintainInput(root, mcpServiceVersion string, input maintainIn, refreshSession *cognitionRefreshSession, owner volumeDeliveryOwner, rolled *rootOverviewProgress) *mcp.CallToolResult {
	// human_approval opens a host dialog, so it is served where the MCP
	// session is in hand (registerMaintainTool); reaching here means there is
	// no session to ask through.
	if input.Intent == machinecontract.MaintainIntentHumanApproval {
		return failResult(&Fail{Code: errBadArgs, Msg: "human_approval_requires_mcp_session"})
	}
	if input.ApprovalRequest != nil {
		return failResult(&Fail{Code: errBadArgs, Msg: "maintain_approval_request_requires_human_approval"})
	}
	if input.Intent == machinecontract.MaintainIntentObserveReview {
		return handleObserveReviewFor(root, input, refreshSession, owner)
	}
	if input.ObserveReview != nil {
		return failResult(&Fail{Code: errBadArgs, Msg: "maintain_observe_review_requires_observe_review_intent"})
	}
	// A Root overview write cut short is rolled forward here, so it never
	// stands in the way as a pending receipt.
	progress, recoveryFail := completeRootOverviewRecovery(root, ledger.SourceAgent)
	*rolled = progress
	if recoveryFail != nil {
		return failResult(recoveryFail)
	}
	loaded, fail := loadCognitionCtx(root)
	if input.Intent != "" {
		if input.Intent != maintainIntentCognitionOptimization {
			return failResult(&Fail{Code: errBadArgs, Msg: "maintain_intent_invalid"})
		}
		if fail != nil {
			return failResult(fail)
		}
		if loaded.set.LayoutMode != cognition.LayoutVolumesV1 {
			return failResult(&Fail{Code: errBadArgs, Msg: "cognition_optimization_requires_volumes_v1"})
		}
		if input.Scope != "" && input.Scope != cognition.ScopeCode {
			return failResult(&Fail{Code: errBadArgs, Msg: "cognition_optimization_scope_must_be_code"})
		}
		return handleCognitionOptimizationMaintain(root, mcpServiceVersion, input, loaded, refreshSession)
	}
	if len(input.ObjectRefs) != 0 {
		return failResult(&Fail{Code: errBadArgs, Msg: "maintain_object_refs_require_cognition_optimization"})
	}
	if input.Filter != "" {
		return failResult(&Fail{Code: errBadArgs, Msg: "maintain_filter_requires_cognition_optimization"})
	}
	if input.BatchID != "" {
		if input.Scope != "" {
			return failResult(&Fail{Code: errBadArgs, Msg: "maintain_batch_id_takes_no_scope"})
		}
		if fail != nil {
			return failResult(fail)
		}
		if loaded.set.LayoutMode != cognition.LayoutVolumesV1 {
			return handleLegacyReadOnlyMaintain(root, mcpServiceVersion)
		}
		return handleParallelSiblingDelivery(root, mcpServiceVersion, input.BatchID, input.IncludeInstructions, loaded, refreshSession)
	}
	if fail == nil && loaded.set.LayoutMode == cognition.LayoutVolumesV1 {
		switch input.Scope {
		case "", cognition.ScopeCode, cognition.ScopeAll:
			if settleReceiptlessAtomicExchanges(root, loaded.cfg, loaded.set) {
				loaded, fail = loadCognitionCtx(root)
				if fail != nil {
					return failResult(fail)
				}
			}
			return handleVolumeMaintainFor(root, mcpServiceVersion, input.Scope, input.IncludeInstructions, loaded, refreshSession, owner)
		case cognition.ScopeDatabase:
			return handleDatabaseMaintainWithSession(root, mcpServiceVersion, input.Scope, refreshSession)
		default:
			return failResult(&Fail{Code: errBadArgs, Msg: "maintain_scope_invalid"})
		}
	}
	// A Volumes v1 Root whose assets do not load (a Volume holding merge
	// conflict markers, say) is a damaged Volumes repository, never a Legacy
	// one: the load failure is the answer, not the migration.
	if fail != nil && cognition.RootLayout(root) == cognition.LayoutVolumesV1 {
		return failResult(fail)
	}
	// Not a Volumes v1 layout: a Legacy single-file index, or none. Legacy is
	// read-only since 0.2.0, so Code maintenance answers the migration; the
	// Database scope still reads its saved Evidence.
	switch input.Scope {
	case "", cognition.ScopeCode, cognition.ScopeAll:
		return handleLegacyReadOnlyMaintain(root, mcpServiceVersion)
	case cognition.ScopeDatabase:
		return handleDatabaseMaintainWithSession(root, mcpServiceVersion, input.Scope, refreshSession)
	default:
		return failResult(&Fail{Code: errBadArgs, Msg: "maintain_scope_invalid"})
	}
}

// acquireMaintainSettleLock lets tests substitute a shorter lock wait without
// changing production's standard index lock acquisition.
var acquireMaintainSettleLock = afs.AcquireIndexLock

// beforeMaintainSettleLock lets tests plant a pending receipt or exchange file
// in the window between the lock-free pre-check and index-lock acquisition.
var beforeMaintainSettleLock = func(string) {}

// beforeMaintainSettleCAS lets tests mutate an exchange file in the window
// between the under-lock read-only view and the delete-only CAS lock.
var beforeMaintainSettleCAS = func(string) {}

func hasSettleableAtomicWriteFiles(root string, paths []string) bool {
	for _, rel := range paths {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if settleable, pending := afs.CanSettleAtomicWriteCASWithoutContentChange(full); pending && settleable {
			return true
		}
	}
	return false
}

// settleReceiptlessAtomicExchanges clears content-proven AtomicWriteCAS
// exchange leftovers (.aoci-cas.intent / .aoci-cas.swap) beside guarded formal
// assets or .aoci/baseline.json when no transaction receipt is pending under
// .aoci/transactions. Every write happens strictly under the repository index
// lock after re-verifying that no receipt appeared, re-reading the guarded
// asset set, and proving via CanSettleAtomicWriteCASWithoutContentChange that
// settling only deletes exchange files and never modifies any guarded asset's
// bytes. Unprovable or content-changing leftovers are left untouched so
// Maintain stays blocked.
func settleReceiptlessAtomicExchanges(root string, cfg *config.Config, set *cognition.Set) bool {
	pending, err := cognitiontxn.Pending(root)
	if err != nil || len(pending) > 0 {
		return false
	}
	if !hasSettleableAtomicWriteFiles(root, volumegovernance.GuardedAtomicWritePaths(set)) {
		return false
	}
	beforeMaintainSettleLock(root)
	lock, lockErr := acquireMaintainSettleLock(root)
	if lockErr != nil {
		return false
	}
	defer lock.Release()

	// Re-check under the index lock so a receipted transaction or live writer
	// that entered between the fast pre-check and lock acquisition is respected.
	pending, err = cognitiontxn.Pending(root)
	if err != nil || len(pending) > 0 {
		return false
	}
	paths := volumegovernance.GuardedAtomicWritePaths(set)
	if current, loadFail := loadCognitionCtx(root); loadFail == nil && current != nil && current.set != nil {
		paths = volumegovernance.GuardedAtomicWritePaths(current.set)
	}
	removedFiles := 0
	for _, rel := range paths {
		full := filepath.Join(root, filepath.FromSlash(rel))
		settleable, isPending := afs.CanSettleAtomicWriteCASWithoutContentChange(full)
		if !isPending || !settleable {
			continue
		}
		beforeMaintainSettleCAS(full)
		if removed, settleErr := afs.SettlePendingAtomicWriteCASDeleteOnly(full); settleErr == nil && removed > 0 {
			removedFiles += removed
		}
	}
	if removedFiles > 0 && cfg != nil {
		ledger.Append(root, cfg.LedgerEnabled, ledger.Event{
			Op:         "maintain_settle_atomic_exchange",
			Source:     ledger.SourceAgent,
			Result:     ledger.ResultOK,
			PathsCount: removedFiles,
		})
	}
	return removedFiles > 0
}

// databaseWaitsForCodeSiblings applies the sibling hold to the explicit
// Database scope; facts are assessed only when a parallel plan exists.
func databaseWaitsForCodeSiblings(root string, loaded *cognitionRepoCtx) bool {
	if plan, err := codebatch.LoadParallelPlan(root); err != nil || plan == nil {
		return false
	}
	facts, _, err := volumegovernance.AssessWithSnapshot(root, loaded.cfg, loaded.set)
	if err != nil {
		return false
	}
	return codeSiblingsOutstandingOnDisk(root, facts, loaded.set)
}

func handleDatabaseMaintain(root, mcpServiceVersion, requestedScope string) *mcp.CallToolResult {
	return handleDatabaseMaintainWithSession(root, mcpServiceVersion, requestedScope, nil)
}

func handleDatabaseMaintainWithSession(root, mcpServiceVersion, requestedScope string, refreshSession *cognitionRefreshSession) *mcp.CallToolResult {
	start := time.Now()
	loaded, fail := loadCognitionCtx(root)
	if fail != nil {
		return failResult(fail)
	}
	view, _ := loaded.set.Scope(cognition.ScopeDatabase)
	receipt := newVolumeCognitionReceipt(root, mcpServiceVersion, loaded.set, view)
	state, exists, err := baseline.Load(root)
	if err != nil {
		return failResult(&Fail{Code: errIndexInvalid, Msg: "database_cognition_baseline_invalid"})
	}
	if !exists || state == nil {
		state = baseline.NewBaseline(nil)
	}
	assessment := dbcognition.Assess(root, loaded.cfg.DatabaseSources, loaded.set, state)
	structuralFindings := volumegovernance.AssessStructuralFRASFindings(loaded.cfg, loaded.set)
	dbStructuralFindings := []string{}
	for _, finding := range structuralFindings {
		if finding.Domain == cognition.ScopeDatabase && volumegovernance.IsStructuralFRASFinding(finding.Code) {
			dbStructuralFindings = append(dbStructuralFindings, finding.Code+": "+finding.Target)
		}
	}
	dbBudget := volumegovernance.AssessProjectedBudget(loaded.cfg, loaded.set)
	dbStructuralRepairRefs := volumegovernance.DatabaseStructuralFRASRefs(&volumegovernance.Facts{
		DatabaseCognition: assessment,
		Findings:          structuralFindings,
		Budget:            dbBudget,
	})
	actionableCount := assessment.Summary.Missing + assessment.Summary.Stale + assessment.Summary.Unbaselined + len(dbStructuralRepairRefs)
	result := databaseMaintainResult{
		Version: 1, Status: autoStatusStopped, RequestedScope: requestedScope,
		EffectiveScope: cognition.ScopeDatabase, Assessment: assessment, Receipt: receipt,
		Metrics: autoMetrics{AOCIToolCalls: 1}, Findings: []string{}, NextAction: assessment.NextAction,
	}
	budget := maintainTransportBudget(loaded.cfg)
	var data []byte
	switch {
	case assessment.CognitionCurrent && len(dbStructuralFindings) == 0 && len(dbStructuralRepairRefs) == 0:
		result.Status = autoStatusApplied
		result.Aligned = true
	case assessment.DatabaseVolumeState == cognition.AssetAbsent:
		if loaded.set.LayoutMode == cognition.LayoutVolumesV1 {
			facts, err := volumegovernance.Assess(root, loaded.cfg, loaded.set)
			if err != nil {
				return failResult(&Fail{Code: errIndexInvalid, Msg: "volumes_governance_assess_failed"})
			}
			result.Assessment = facts.DatabaseCognitionReport()
			result.NextAction = result.Assessment.NextAction
		}
		result.Findings = append(result.Findings, result.NextAction)
	case assessment.BlockingSourceCount > 0 || assessment.Summary.Orphan+assessment.Summary.EvidenceUnavailable+assessment.Summary.EvidenceInvalid+assessment.Summary.SourceDisabled > 0:
		for _, source := range assessment.Sources {
			// A declared-only source blocks nothing, so it is no finding here.
			if source.State != machinecontract.DatabaseCognitionCurrent && source.State != machinecontract.DatabaseCognitionEngineNotImplemented &&
				source.State != machinecontract.DatabaseCognitionSourceDisabled {
				result.Findings = append(result.Findings, source.State+": "+source.SourceID)
			}
		}
		for _, item := range assessment.Items {
			switch item.State {
			case machinecontract.DatabaseCognitionOrphan, machinecontract.DatabaseCognitionEvidenceUnavailable, machinecontract.DatabaseCognitionEvidenceInvalid, machinecontract.DatabaseCognitionSourceDisabled:
				result.Findings = append(result.Findings, item.State+": "+item.ObjectRef)
			}
		}
		result.Findings = append(result.Findings, dbStructuralFindings...)
	case databaseWaitsForCodeSiblings(root, loaded):
		result.Findings = append(result.Findings, "code_siblings_outstanding")
		result.Findings = append(result.Findings, dbStructuralFindings...)
		result.NextAction = machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch
	case actionableCount == 0:
		result.Findings = append(result.Findings, dbStructuralFindings...)
		result.NextAction = machinecontract.DatabaseCognitionActionReviewFindings
	default:
		result.Findings = append(result.Findings, dbStructuralFindings...)
		assembled, contractErr := buildAuthoringContract(loaded.cfg, loaded.set.Meta.Raw, []string{cognition.ScopeDatabase})
		if contractErr != nil {
			return failResult(&Fail{Code: errInternal, Msg: "database_authoring_contract_invalid"})
		}
		authoringContract := strings.Join(assembled.Instructions[1:], "\n\n")
		objectLimit, evidenceLimit := loaded.cfg.DatabaseCognitionBatchLimits()
		plan, planErr := dbcognition.PreparePlanWithTargets(root, assessment, loaded.set, objectLimit, evidenceLimit, dbStructuralRepairRefs)
		if planErr != nil {
			result.Findings = append(result.Findings, planErr.Error())
			break
		}
		if len(plan.Candidates) == 0 {
			if len(result.Findings) == 0 {
				result.Findings = append(result.Findings, "database_cognition_candidates_empty")
			}
			result.NextAction = machinecontract.DatabaseCognitionActionReviewFindings
			break
		}
		result.Metrics.SemanticFiles = actionableCount
		measure := func(candidate dbcognition.Plan) (databaseMaintainResult, []byte, bool, error) {
			wire := result
			wire.Status = autoStatusRepairRequired
			wire.Plan = &candidate
			wire.TransportBudgetBytes = budget
			wire.AuthoringContract = authoringContract
			wire.NextAction = candidate.NextAction
			wire.Metrics.DeterministicMs = elapsedMilliseconds(start)
			return databaseMaintainPayload(wire, budget)
		}
		chosenResult, chosenData, fits, marshalErr := measure(plan)
		if marshalErr != nil {
			return errResult(errInternal, "database_maintain_result_invalid", "")
		}
		if !fits {
			lo, hi := 1, plan.TargetCount-1
			foundBest := false
			for lo <= hi {
				mid := lo + (hi-lo)/2
				cutPlan, cutErr := dbcognition.PreparePlanWithTargets(root, assessment, loaded.set, mid, evidenceLimit, dbStructuralRepairRefs)
				if cutErr != nil {
					return errResult(errInternal, "database_maintain_result_invalid", "")
				}
				candidateResult, candidateData, candidateFits, candidateErr := measure(cutPlan)
				if candidateErr != nil {
					return errResult(errInternal, "database_maintain_result_invalid", "")
				}
				if candidateFits && len(candidateData)+1 <= budget {
					chosenResult = candidateResult
					chosenData = candidateData
					foundBest = true
					lo = mid + 1
				} else {
					if mid == 1 && candidateFits && !foundBest {
						chosenResult = candidateResult
						chosenData = candidateData
						foundBest = true
					}
					hi = mid - 1
				}
			}
			if !foundBest {
				return errResult(errInternal, "database_maintain_result_invalid", "")
			}
		}
		if err := dbcognition.PublishPlan(root, *chosenResult.Plan); err != nil {
			return failResult(&Fail{Code: errInternal, Msg: "database_candidate_batch_issue_failed", Hint: writeMessage("entry.batch.hint.replan")})
		}
		result = chosenResult
		data = chosenData
	}
	if data == nil {
		result.Metrics.DeterministicMs = elapsedMilliseconds(start)
		result.Metrics.SemanticFiles = actionableCount
		boundedResult, boundedData, fits, marshalErr := databaseMaintainPayload(result, budget)
		if marshalErr != nil || !fits {
			return errResult(errInternal, "database_maintain_result_invalid", "")
		}
		result = boundedResult
		data = boundedData
	}
	ledgerResult := ledger.ResultOK
	if result.Status == autoStatusStopped {
		ledgerResult = ledger.ResultError
	} else if result.Status == autoStatusRepairRequired {
		ledgerResult = ledger.ResultRepairRequired
	}
	event := ledger.Event{
		Op: "maintain", Source: ledger.SourceAgent, Result: ledgerResult,
		PathsCount: result.Metrics.SemanticFiles, DurationMs: result.Metrics.DeterministicMs,
		AOCIToolCalls: 1, SemanticFiles: result.Metrics.SemanticFiles,
		GovernanceResult: volumegovernance.ResultBlocked, NextAction: result.NextAction, FormalWritesStarted: ledgerFlag(false),
	}
	switch {
	case result.Aligned:
		event.GovernanceResult = volumegovernance.ResultAligned
	case result.Plan != nil:
		event.GovernanceResult, event.BatchID = volumegovernance.ResultAuthoringRequired, result.Plan.BatchID
	case len(result.Findings) > 0:
		// A database finding is "<state>: <identity>" or a bare action token;
		// the Ledger keeps the token and never the source or table identity.
		event.Blocker = strings.TrimSpace(strings.SplitN(result.Findings[0], ":", 2)[0])
	}
	if refreshSession != nil {
		semanticCount := 0
		if loaded.set.LayoutMode == cognition.LayoutVolumesV1 {
			if facts, assessErr := volumegovernance.Assess(root, loaded.cfg, loaded.set); assessErr == nil && facts != nil {
				semanticCount = semanticFactsFromVolumeGovernance(loaded, facts).Count
			} else {
				_, _, _, ordered := countVolumeSemanticObjects(volumegovernance.Drift{}, assessment)
				semanticCount = len(ordered)
			}
		} else {
			_, _, _, ordered := countVolumeSemanticObjects(volumegovernance.Drift{}, assessment)
			semanticCount = len(ordered)
		}
		refreshSession.noteSemanticThreshold(semanticCount, loaded.cfg.CognitionRefreshThreshold)
	}
	ledger.Append(root, loaded.cfg.LedgerEnabled, event)
	return textResult(string(data) + "\n")
}
